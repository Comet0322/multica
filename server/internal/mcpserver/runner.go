package mcpserver

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"time"

	"github.com/multica-ai/multica/server/internal/cli"
)

const (
	callTimeout = 2 * time.Minute
	// maxOutput caps what one call may print; more is refused rather than cut.
	maxOutput = 1 << 20
)

// Caller is who a tool call runs as: the task token and the identity the auth
// middleware bound to it.
type Caller struct {
	Ticket      string
	WorkspaceID string
	AgentID     string
	TaskID      string
}

// Runner runs the multica CLI binary, one process per call, so no state is
// shared between callers.
type Runner struct {
	CLIPath string
	// ServerURL is this server's own API, which the CLI calls with the caller's token.
	ServerURL string
}

// Result is one finished CLI run.
type Result struct {
	Stdout   []byte
	Stderr   []byte
	ExitCode int
}

// Describe runs `multica describe-commands`.
func (r Runner) Describe(ctx context.Context) ([]cli.CommandDescriptor, error) {
	dir, err := os.MkdirTemp("", "multica-mcp-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(dir)
	res, err := r.run(ctx, []string{"describe-commands"}, dir, nil)
	if err != nil {
		return nil, err
	}
	if res.ExitCode != 0 {
		return nil, fmt.Errorf("describe-commands exited %d: %s", res.ExitCode, res.Stderr)
	}
	var cmds []cli.CommandDescriptor
	if err := json.Unmarshal(res.Stdout, &cmds); err != nil {
		return nil, fmt.Errorf("decode describe-commands: %w", err)
	}
	return cmds, nil
}

// Run runs the CLI as the caller, in dir, which is also its HOME: the CLI
// reads no configuration but what the environment gives it, and whatever it
// writes stays in dir.
func (r Runner) Run(ctx context.Context, c Caller, argv []string, dir string) (Result, error) {
	return r.run(ctx, argv, dir, []string{
		"MULTICA_SERVER_URL=" + r.ServerURL,
		"MULTICA_TOKEN=" + c.Ticket,
		"MULTICA_WORKSPACE_ID=" + c.WorkspaceID,
		"MULTICA_AGENT_ID=" + c.AgentID,
		"MULTICA_TASK_ID=" + c.TaskID,
	})
}

func (r Runner) run(ctx context.Context, argv []string, dir string, env []string) (Result, error) {
	ctx, cancel := context.WithTimeout(ctx, callTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, r.CLIPath, argv...)
	cmd.Dir = dir
	cmd.Env = append([]string{
		"HOME=" + dir,
		"TMPDIR=" + dir,
		cli.TaskConfigRootEnv + "=" + dir,
		"PATH=/usr/local/bin:/usr/bin:/bin",
	}, env...)
	stdout := &cappedBuffer{max: maxOutput}
	stderr := &cappedBuffer{max: maxOutput}
	cmd.Stdout = stdout
	cmd.Stderr = stderr
	cmd.WaitDelay = 5 * time.Second
	err := cmd.Run()
	res := Result{Stdout: stdout.buf, Stderr: stderr.buf}
	var exitErr *exec.ExitError
	switch {
	case ctx.Err() != nil:
		return res, fmt.Errorf("multica %v: %w", argv, ctx.Err())
	case errors.As(err, &exitErr):
		res.ExitCode = exitErr.ExitCode()
	case err != nil:
		return res, err
	}
	if stdout.over {
		return res, fmt.Errorf("output is larger than %d bytes; narrow the request (e.g. --limit)", maxOutput)
	}
	return res, nil
}

// cappedBuffer keeps the first max bytes and drops the rest without failing
// the write, so a chatty process is not blocked on a full pipe.
type cappedBuffer struct {
	buf  []byte
	max  int
	over bool
}

func (b *cappedBuffer) Write(p []byte) (int, error) {
	if room := b.max - len(b.buf); room < len(p) {
		b.over = true
		if room > 0 {
			b.buf = append(b.buf, p[:room]...)
		}
		return len(p), nil
	}
	b.buf = append(b.buf, p...)
	return len(p), nil
}
