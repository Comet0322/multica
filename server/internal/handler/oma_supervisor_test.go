package handler

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/multica-ai/multica/server/pkg/dbid"
)

// testLeaseProvider keeps a test's lease row apart from every other's.
func testLeaseProvider(t *testing.T) string {
	t.Helper()
	if testPool == nil {
		t.Skip("database not available")
	}
	provider := "test-lease-" + dbid.NewV7().String()
	t.Cleanup(func() {
		_, _ = testPool.Exec(context.Background(), `DELETE FROM cloud_agent_supervisor_lease WHERE provider=$1`, provider)
	})
	return provider
}

func TestSupervisorLeaseAcquireRenewAndTakeover(t *testing.T) {
	provider := testLeaseProvider(t)
	ctx := context.Background()
	a := &supervisorLease{db: testPool, provider: provider, owner: "server-a", ttl: time.Hour}
	b := &supervisorLease{db: testPool, provider: provider, owner: "server-b", ttl: time.Hour}
	held := func(l *supervisorLease) bool {
		t.Helper()
		ok, err := l.acquire(ctx)
		if err != nil {
			t.Fatal(err)
		}
		return ok
	}
	if !held(a) || held(b) {
		t.Fatal("first acquire must win and the second lose")
	}
	if !held(a) {
		t.Fatal("the holder could not renew")
	}
	dbfx.Exec(t, `UPDATE cloud_agent_supervisor_lease SET lease_until=now()-interval '1 second' WHERE provider=$1`, provider)
	if !held(b) {
		t.Fatal("an expired lease was not taken over")
	}
	if held(a) {
		t.Fatal("the former holder renewed a lease it lost")
	}
	if err := b.release(ctx); err != nil {
		t.Fatal(err)
	}
	if !held(a) {
		t.Fatal("a released lease was not free")
	}
}

// cuttableDB stands for a server that lost its database: every call fails
// once cut.
type cuttableDB struct {
	dbExecutor
	cut atomic.Bool
}

var errCut = errors.New("database unreachable")

type cutRow struct{}

func (cutRow) Scan(...any) error { return errCut }

func (c *cuttableDB) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	if c.cut.Load() {
		return pgconn.CommandTag{}, errCut
	}
	return c.dbExecutor.Exec(ctx, sql, args...)
}

func (c *cuttableDB) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	if c.cut.Load() {
		return cutRow{}
	}
	return c.dbExecutor.QueryRow(ctx, sql, args...)
}

// leaders counts the servers running their bridges and remembers the most
// ever running at once.
type leaders struct {
	mu      sync.Mutex
	running map[string]bool
	most    int
}

func (l *leaders) run(owner string) func(context.Context) {
	return func(ctx context.Context) {
		l.mu.Lock()
		l.running[owner] = true
		l.most = max(l.most, len(l.running))
		l.mu.Unlock()
		<-ctx.Done()
		l.mu.Lock()
		delete(l.running, owner)
		l.mu.Unlock()
	}
}

func (l *leaders) now() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	var out []string
	for owner := range l.running {
		out = append(out, owner)
	}
	return out
}

func waitFor(t *testing.T, what string, within time.Duration, cond func() bool) time.Duration {
	t.Helper()
	start := time.Now()
	for !cond() {
		if time.Since(start) > within {
			t.Fatalf("timed out after %s waiting for %s", within, what)
		}
		time.Sleep(10 * time.Millisecond)
	}
	return time.Since(start)
}

func TestSupervisorLeaseOneOfTwoServersLeads(t *testing.T) {
	provider := testLeaseProvider(t)
	const ttl, renew = 900 * time.Millisecond, 150 * time.Millisecond
	l := &leaders{running: map[string]bool{}}
	servers := map[string]*cuttableDB{}
	cancels := map[string]context.CancelFunc{}
	var wg sync.WaitGroup
	for _, owner := range []string{"server-a", "server-b"} {
		db := &cuttableDB{dbExecutor: testPool}
		lease := &supervisorLease{db: db, provider: provider, owner: owner, ttl: ttl}
		ctx, cancel := context.WithCancel(context.Background())
		servers[owner], cancels[owner] = db, cancel
		wg.Add(1)
		go func() {
			defer wg.Done()
			lease.lead(ctx, renew, l.run(owner))
		}()
	}
	t.Cleanup(func() {
		for _, cancel := range cancels {
			cancel()
		}
		wg.Wait()
	})

	waitFor(t, "a leader", 5*time.Second, func() bool { return len(l.now()) == 1 })
	time.Sleep(3 * ttl)
	first := l.now()
	if len(first) != 1 {
		t.Fatalf("leaders after %s: %v", 3*ttl, first)
	}

	// The leader loses its database: it must stop its bridges before its
	// lease expires, and the other server takes over only after expiry.
	stale, other := first[0], map[string]string{"server-a": "server-b", "server-b": "server-a"}[first[0]]
	servers[stale].cut.Store(true)
	cutAt := time.Now()
	stopped := waitFor(t, "the stale leader to stop", ttl, func() bool { return len(l.now()) == 0 })
	took := waitFor(t, "the other server to take over", 5*time.Second, func() bool {
		now := l.now()
		return len(now) == 1 && now[0] == other
	})
	if since := time.Since(cutAt); since < ttl-renew {
		t.Fatalf("took over %s after the cut, before the lease could expire", since)
	}
	t.Logf("stale leader stopped %s after the cut; %s took over %s later", stopped, other, took)

	// The stale server reconnects and must not lead again while the other
	// renews.
	servers[stale].cut.Store(false)
	time.Sleep(3 * ttl)
	if now := l.now(); len(now) != 1 || now[0] != other {
		t.Fatalf("leaders after the stale server came back: %v", now)
	}

	// A graceful stop releases the lease at once.
	cancels[other]()
	waitFor(t, "takeover after a release", ttl, func() bool {
		now := l.now()
		return len(now) == 1 && now[0] == stale
	})
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.most != 1 {
		t.Fatalf("%d servers led at once", l.most)
	}
}

func TestOMAJournalWritesAreFencedByRevisionAndLease(t *testing.T) {
	if testHandler == nil {
		t.Skip("database not available")
	}
	withVCSBox(t)
	ctx := context.Background()
	tokenID := dbid.NewV7()
	dbfx.Exec(t, `INSERT INTO cloud_agent_connection (workspace_id, provider, owner_id, token_id, config_encrypted) VALUES ($1, 'open_managed_agents', $2, $3, 'test-only')`, testWorkspaceID, testUserID, tokenID)
	var priorLease *string
	_ = testPool.QueryRow(ctx, `SELECT owner_id FROM cloud_agent_supervisor_lease WHERE provider='open_managed_agents'`).Scan(&priorLease)
	if priorLease != nil {
		t.Skip("a supervisor holds the real OMA lease in this database")
	}
	t.Cleanup(func() {
		_, _ = testPool.Exec(context.Background(), `DELETE FROM cloud_agent_connection WHERE provider='open_managed_agents' AND workspace_id=$1`, testWorkspaceID)
		_, _ = testPool.Exec(context.Background(), `DELETE FROM cloud_agent_supervisor_lease WHERE provider='open_managed_agents'`)
	})
	lease := &supervisorLease{db: testPool, provider: "open_managed_agents", owner: "server-a", ttl: time.Hour}
	if ok, err := lease.acquire(ctx); err != nil || !ok {
		t.Fatalf("acquire: %v %v", ok, err)
	}
	var rev int64
	dbfx.QueryRow(t, `SELECT revision FROM cloud_agent_connection WHERE provider='open_managed_agents' AND workspace_id=$1`, testWorkspaceID).Scan(&rev)

	if err := testHandler.saveOMAJournal(ctx, testWorkspaceID, rev, "server-a", []byte(`{}`)); err != nil {
		t.Fatalf("the holder could not write: %v", err)
	}
	for name, write := range map[string]func() error{
		"another server":   func() error { return testHandler.saveOMAJournal(ctx, testWorkspaceID, rev, "server-b", []byte(`{}`)) },
		"an older bridge":  func() error { return testHandler.saveOMAJournal(ctx, testWorkspaceID, rev-1, "server-a", []byte(`{}`)) },
		"after the expiry": func() error { return testHandler.saveOMAJournal(ctx, testWorkspaceID, rev+1, "server-a", []byte(`{}`)) },
	} {
		if name == "after the expiry" {
			dbfx.Exec(t, `UPDATE cloud_agent_connection SET revision=revision+1 WHERE provider='open_managed_agents' AND workspace_id=$1`, testWorkspaceID)
			dbfx.Exec(t, `UPDATE cloud_agent_supervisor_lease SET lease_until=now()-interval '1 second' WHERE provider='open_managed_agents'`)
		}
		if err := write(); !errors.Is(err, errOMAJournalFenced) {
			t.Errorf("%s wrote the journal: %v", name, fmt.Sprint(err))
		}
	}
}

func TestOMAMulticaMCPURL(t *testing.T) {
	for in, want := range map[string]string{
		"":                            "",
		"  ":                          "",
		"https://multica.example.com": "https://multica.example.com/api/mcp",
		"http://10.0.0.5:8080/":       "http://10.0.0.5:8080/api/mcp",
	} {
		if got := omaMulticaMCPURL(in); got != want {
			t.Errorf("omaMulticaMCPURL(%q) = %q, want %q", in, got, want)
		}
	}
}

// After a streak of failures the wait is at its longest. A bridge that then
// ran healthily and ended must not keep it: the next restart is at once, and
// a failure after that starts the streak over at the base wait.
func TestOMARestartBackoffResetsAfterAHealthyRun(t *testing.T) {
	const ws = "workspace-1"
	restarts := newOMARestarts()
	now := time.Now()
	for range 7 {
		restarts.exited(ws, time.Second, now)
	}
	if want := now.Add(320 * time.Second); !restarts.retryAt[ws].Equal(want) {
		t.Fatalf("wait after 7 short runs = %s, want 320s", restarts.retryAt[ws].Sub(now))
	}

	restarts.exited(ws, 2*omaHealthyRun, now)
	if restarts.waiting(ws, now) {
		t.Fatalf("the restart after a healthy run waits %s", restarts.retryAt[ws].Sub(now))
	}
	restarts.exited(ws, time.Second, now)
	if got := restarts.retryAt[ws].Sub(now); got != omaRestartBase {
		t.Fatalf("wait after a failure that follows a healthy run = %s, want %s", got, omaRestartBase)
	}
}

// The context of a bridge that ended by itself is released, or each restart
// leaves one registered with the supervisor's context for good.
func TestOMAExitedBridgeReleasesItsContext(t *testing.T) {
	if testHandler == nil {
		t.Skip("database not available")
	}
	parent, stop := context.WithCancel(context.Background())
	defer stop()
	runCtx, cancel := context.WithCancel(parent)
	run := omaBridgeRun{revision: 1, startedAt: time.Now(), cancel: cancel, done: make(chan error, 1)}

	testHandler.reapExitedOMA(parent, testWorkspaceID, run, errors.New("bridge failed"), newOMARestarts())
	if runCtx.Err() == nil {
		t.Fatal("the context of an exited bridge was left running")
	}
}
