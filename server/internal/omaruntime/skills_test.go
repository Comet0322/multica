package omaruntime

import (
	"context"
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	skillpkg "github.com/multica-ai/multica/server/internal/skill"
)

func codeWordSkill(content string) ClaimedSkill {
	return ClaimedSkill{
		ID: "11111111-1111-4111-8111-111111111111", Name: "Code Word", Description: "Say the code word.",
		Content: content,
		Files:   []ClaimedSkillFile{{Path: "references/words.md", Content: "banana"}, {Path: "a.txt", Content: "a"}},
	}
}

func TestBuildSkillBundles(t *testing.T) {
	builtin := ClaimedSkill{Name: "multica-platform", Content: "---\nname: multica-platform\ndescription: \"Use for Multica actions.\"\nuser-invocable: false\n---\n\n# Operating Multica\n",
		Files: []ClaimedSkillFile{{Path: "references/issues.md", Content: "issues"}}}
	same := ClaimedSkill{ID: "22222222-2222-4222-8222-222222222222", Name: "code  word!", Content: "no frontmatter at all"}
	bundles, err := BuildSkillBundles([]ClaimedSkill{codeWordSkill("Answer BANANA-7."), builtin, same, codeWordSkill("Answer BANANA-7.")})
	if err != nil {
		t.Fatal(err)
	}
	if len(bundles) != 3 {
		t.Fatalf("bundles = %d, want the repeated skill dropped", len(bundles))
	}
	keys := []string{bundles[0].Key, bundles[1].Key, bundles[2].Key}
	if want := []string{"workspace:11111111-1111-4111-8111-111111111111", "builtin:multica-platform", "workspace:22222222-2222-4222-8222-222222222222"}; !reflect.DeepEqual(keys, want) {
		t.Fatalf("keys = %v", keys)
	}
	// Names that slug alike get distinct packages, so one session never holds two of a name.
	if bundles[0].Slug != "code-word" || bundles[2].Slug != "code-word-2" || bundles[1].Slug != "multica-platform" {
		t.Fatalf("slugs = %q %q %q", bundles[0].Slug, bundles[1].Slug, bundles[2].Slug)
	}
	for _, b := range bundles {
		md := b.Files[0]
		name, description := skillpkg.ParseSkillFrontmatter(md.Content)
		if md.Path != "SKILL.md" || name != b.Slug || strings.TrimSpace(description) == "" {
			t.Errorf("%s SKILL.md = %q (name %q, description %q)", b.Key, md.Content, name, description)
		}
	}
	// A skill with no description in its frontmatter still gets one: OMA refuses a package without.
	if _, d := skillpkg.ParseSkillFrontmatter(bundles[2].Files[0].Content); d != "Multica skill code  word!" {
		t.Errorf("fallback description = %q", d)
	}
	// Supporting files come after SKILL.md, in path order; the other frontmatter keys survive.
	var paths []string
	for _, f := range bundles[0].Files {
		paths = append(paths, f.Path)
	}
	if !reflect.DeepEqual(paths, []string{"SKILL.md", "a.txt", "references/words.md"}) {
		t.Errorf("paths = %v", paths)
	}
	if !strings.Contains(bundles[1].Files[0].Content, "user-invocable: false") || !strings.Contains(bundles[0].Files[0].Content, "Answer BANANA-7.") {
		t.Errorf("SKILL.md lost content:\n%s\n%s", bundles[1].Files[0].Content, bundles[0].Files[0].Content)
	}
}

func TestSkillDigest(t *testing.T) {
	digest := func(s ClaimedSkill) string {
		b, err := BuildSkillBundles([]ClaimedSkill{s})
		if err != nil {
			t.Fatal(err)
		}
		return b[0].Digest
	}
	base := digest(codeWordSkill("one"))
	if digest(codeWordSkill("one")) != base {
		t.Error("the same skill got two digests")
	}
	for name, s := range map[string]ClaimedSkill{
		"content":      codeWordSkill("two"),
		"file content": func() ClaimedSkill { s := codeWordSkill("one"); s.Files[0].Content = "cherry"; return s }(),
		"a new file": func() ClaimedSkill {
			s := codeWordSkill("one")
			s.Files = append(s.Files, ClaimedSkillFile{Path: "b", Content: ""})
			return s
		}(),
		"name":          func() ClaimedSkill { s := codeWordSkill("one"); s.Name = "Other"; return s }(),
		"a file's path": func() ClaimedSkill { s := codeWordSkill("one"); s.Files[0].Path = "references/other.md"; return s }(),
	} {
		if digest(s) == base {
			t.Errorf("changing the %s kept the digest", name)
		}
	}
	// File order in the claim does not matter; the content does.
	s := codeWordSkill("one")
	s.Files[0], s.Files[1] = s.Files[1], s.Files[0]
	if digest(s) != base {
		t.Error("file order changed the digest")
	}
}

func TestBuildSkillBundlesRefusesUnsafeFiles(t *testing.T) {
	for _, path := range []string{"../escape.md", "/abs.md", "a//b.md", "./x", `a\b`} {
		s := codeWordSkill("x")
		s.Files = []ClaimedSkillFile{{Path: path, Content: "x"}}
		if _, err := BuildSkillBundles([]ClaimedSkill{s}); err == nil || !strings.Contains(err.Error(), "Code Word") {
			t.Errorf("%q: err = %v", path, err)
		}
	}
	s := codeWordSkill("x")
	s.Files = []ClaimedSkillFile{{Path: "SKILL.md", Content: "shadow"}, {Path: "./skill.md", Content: "shadow"}}
	b, err := BuildSkillBundles([]ClaimedSkill{s})
	if err != nil || len(b[0].Files) != 1 || strings.Contains(b[0].Files[0].Content, "shadow") {
		t.Errorf("a file shadowing SKILL.md: %v, %+v", err, b)
	}
}

func syncFixture(t *testing.T) (*fakeOMA, func() *SkillSync) {
	t.Helper()
	oma, srv := newFakeOMA(t)
	return oma, func() *SkillSync {
		c, err := NewClient(srv.URL, "key")
		if err != nil {
			t.Fatal(err)
		}
		return newSkillSync(c)
	}
}

func oneBundle(t *testing.T, s ClaimedSkill) SkillBundle {
	t.Helper()
	b, err := BuildSkillBundles([]ClaimedSkill{s})
	if err != nil {
		t.Fatal(err)
	}
	return b[0]
}

// An unchanged skill is never sent again; a changed one is a new version of
// the same OMA skill, and the session is told which.
func TestSkillSyncUploadsOnlyWhatChanged(t *testing.T) {
	ctx := context.Background()
	oma, newSync := syncFixture(t)
	sync := newSync()

	first, err := sync.Ensure(ctx, oneBundle(t, codeWordSkill("Answer BANANA-7.")))
	if err != nil {
		t.Fatal(err)
	}
	if first.Type != "custom" || first.SkillID != "skill_1" || first.Version != "v1" {
		t.Fatalf("first = %+v", first)
	}
	if s := oma.skillByLabel("multica:workspace:11111111-1111-4111-8111-111111111111"); s == nil || !strings.Contains(s.versions[0]["SKILL.md"], "Answer BANANA-7.") || s.versions[0]["references/words.md"] != "banana" {
		t.Fatalf("OMA holds %+v", s)
	}
	again, err := sync.Ensure(ctx, oneBundle(t, codeWordSkill("Answer BANANA-7.")))
	if err != nil || again != first {
		t.Fatalf("again = %+v, %v", again, err)
	}
	if c, v := oma.skillUploads(); c != 1 || v != 0 {
		t.Fatalf("uploads after an unchanged skill: %d skills, %d versions", c, v)
	}

	changed, err := sync.Ensure(ctx, oneBundle(t, codeWordSkill("Answer CHERRY-9.")))
	if err != nil {
		t.Fatal(err)
	}
	if changed.SkillID != first.SkillID || changed.Version != "v2" {
		t.Fatalf("changed = %+v, want v2 of the same skill", changed)
	}
	if c, v := oma.skillUploads(); c != 1 || v != 1 {
		t.Fatalf("uploads after a change: %d skills, %d versions", c, v)
	}
	if back, _ := sync.Ensure(ctx, oneBundle(t, codeWordSkill("Answer CHERRY-9."))); back != changed {
		t.Fatalf("the new version was not remembered: %+v", back)
	}
}

// A restarted bridge remembers nothing; it finds its skill by name and
// compares content, so what OMA holds is not uploaded again.
func TestSkillSyncAfterARestartAdoptsWhatOMAHolds(t *testing.T) {
	ctx := context.Background()
	oma, newSync := syncFixture(t)
	first, err := newSync().Ensure(ctx, oneBundle(t, codeWordSkill("Answer BANANA-7.")))
	if err != nil {
		t.Fatal(err)
	}

	again, err := newSync().Ensure(ctx, oneBundle(t, codeWordSkill("Answer BANANA-7.")))
	if err != nil || again != first {
		t.Fatalf("after a restart: %+v, %v; want %+v", again, err, first)
	}
	if c, v := oma.skillUploads(); c != 1 || v != 0 {
		t.Fatalf("a restart uploaded: %d skills, %d versions", c, v)
	}
	if oma.downloads != 1 {
		t.Fatalf("downloads = %d, want the one comparison", oma.downloads)
	}

	changed, err := newSync().Ensure(ctx, oneBundle(t, codeWordSkill("Answer CHERRY-9.")))
	if err != nil || changed.SkillID != first.SkillID || changed.Version != "v2" {
		t.Fatalf("changed after a restart: %+v, %v", changed, err)
	}
	if c, v := oma.skillUploads(); c != 1 || v != 1 {
		t.Fatalf("uploads: %d skills, %d versions", c, v)
	}
}

func TestSkillSyncRecreatesASkillDeletedInOMA(t *testing.T) {
	ctx := context.Background()
	oma, newSync := syncFixture(t)
	sync := newSync()
	if _, err := sync.Ensure(ctx, oneBundle(t, codeWordSkill("x"))); err != nil {
		t.Fatal(err)
	}
	oma.mu.Lock()
	oma.skills = map[string]*fakeSkill{}
	oma.mu.Unlock()
	ref, err := sync.Ensure(ctx, oneBundle(t, codeWordSkill("x")))
	if err != nil || ref.SkillID != "skill_1" || ref.Version != "v1" {
		t.Fatalf("ref = %+v, %v", ref, err)
	}
	if c, _ := oma.skillUploads(); c != 2 {
		t.Fatalf("skill creates = %d", c)
	}
}

func TestSkillSyncKeepsSkillsApart(t *testing.T) {
	ctx := context.Background()
	oma, newSync := syncFixture(t)
	sync := newSync()
	other := codeWordSkill("y")
	other.ID, other.Name = "33333333-3333-4333-8333-333333333333", "Other"
	a, _ := sync.Ensure(ctx, oneBundle(t, codeWordSkill("x")))
	b, _ := sync.Ensure(ctx, oneBundle(t, other))
	if a.SkillID == b.SkillID {
		t.Fatalf("two Multica skills share an OMA skill: %+v %+v", a, b)
	}
	if c, v := oma.skillUploads(); c != 2 || v != 0 {
		t.Fatalf("uploads: %d, %d", c, v)
	}
}

func TestSkillSyncNamesAFailingUpload(t *testing.T) {
	_, srv := newFakeOMA(t)
	c, _ := NewClient(srv.URL, "k")
	b := oneBundle(t, codeWordSkill("x"))
	b.Files = b.Files[1:] // no SKILL.md: the fake, like OMA, refuses it
	_, err := newSkillSync(c).Ensure(context.Background(), b)
	if err == nil || !strings.Contains(err.Error(), "code-word") || strings.Contains(err.Error(), "banana") {
		t.Fatalf("err = %v", err)
	}
}

// --- through the bridge ---

func skillTask(id, prior string, skills ...ClaimedSkill) ClaimedTask {
	t := bridgeTask(id, `{"oma_agent_id":"agent_1"}`)
	t.PriorSessionID = prior
	t.Agent.Skills = skills
	return t
}

func (e *turnEnv) createAgent(n int) map[string]any {
	e.oma.mu.Lock()
	defer e.oma.mu.Unlock()
	agent, _ := e.oma.creates[n]["agent"].(map[string]any)
	return agent
}

var platformSkill = ClaimedSkill{Name: "multica-platform", Content: "---\nname: multica-platform\ndescription: Multica contracts.\n---\n\nbody", Files: []ClaimedSkillFile{{Path: "references/issues.md", Content: "i"}}}

// The session is created with the OMA agent's own skills first, then the
// Multica agent's, each pinned to the version that was uploaded; a follow-up
// with the same skills continues the session and uploads nothing.
func TestBridgeSessionGetsTheAgentsSkills(t *testing.T) {
	e := newTurnEnv(t)
	e.oma.setAgent("agent_1", "agent-model", SkillRef{"anthropic", "pdf", "1"})
	e.ts.enqueue(skillTask("task-1", "", codeWordSkill("Answer BANANA-7."), platformSkill))
	e.stepUntil("the session", e.sessionCreated("sess_1"))

	agent := e.createAgent(0)
	want := []any{
		map[string]any{"type": "anthropic", "skill_id": "pdf", "version": "1"},
		map[string]any{"type": "custom", "skill_id": "skill_1", "version": "v1"},
		map[string]any{"type": "custom", "skill_id": "skill_2", "version": "v1"},
	}
	if agent["type"] != "agent_with_overrides" || agent["id"] != "agent_1" || !reflect.DeepEqual(agent["skills"], want) {
		t.Fatalf("agent = %v", agent)
	}
	if agent["model"] != nil || agent["tools"] != nil {
		t.Fatalf("agent overrides more than it should: %v", agent)
	}
	if c, v := e.oma.skillUploads(); c != 2 || v != 0 {
		t.Fatalf("uploads: %d, %d", c, v)
	}
	e.ts.mu.Lock()
	if caps := e.ts.claimCaps; len(caps) == 0 || caps[0] != "platform-skill-v1" {
		t.Fatalf("claim capabilities = %q", caps)
	}
	e.ts.mu.Unlock()
	e.reply("sess_1", "1", "BANANA-7")
	e.stepUntil("the run", e.status("task-1"))

	// Same skills: the same session, nothing uploaded.
	e.ts.enqueue(skillTask("task-2", "sess_1", codeWordSkill("Answer BANANA-7."), platformSkill))
	e.stepUntil("the follow-up message", func() bool { e.oma.mu.Lock(); defer e.oma.mu.Unlock(); return len(e.oma.sends) == 1 })
	if len(e.oma.creates) != 1 {
		t.Fatalf("creates = %d; an unchanged skill set must continue the session", len(e.oma.creates))
	}
	if c, v := e.oma.skillUploads(); c != 2 || v != 0 {
		t.Fatalf("uploads after the follow-up: %d, %d", c, v)
	}
	e.reply("sess_1", "2", "BANANA-7")
	e.stepUntil("the follow-up", e.status("task-2"))

	// An edited skill is a new version, and a new session pinned to it.
	e.ts.enqueue(skillTask("task-3", "sess_1", codeWordSkill("Answer CHERRY-9."), platformSkill))
	e.stepUntil("a new session", e.sessionCreated("sess_2"))
	if c, v := e.oma.skillUploads(); c != 2 || v != 1 {
		t.Fatalf("uploads after the edit: %d, %d", c, v)
	}
	if got := e.createAgent(1)["skills"].([]any)[1]; !reflect.DeepEqual(got, map[string]any{"type": "custom", "skill_id": "skill_1", "version": "v2"}) {
		t.Fatalf("second session's skills = %v", e.createAgent(1)["skills"])
	}
}

// A restart loses the bridge's memory, not OMA's: the same skills are found.
func TestBridgeRestartDoesNotUploadSkillsAgain(t *testing.T) {
	e := newTurnEnv(t)
	e.ts.enqueue(skillTask("task-1", "", codeWordSkill("x")))
	e.stepUntil("the session", e.sessionCreated("sess_1"))
	e.reply("sess_1", "1", "ok")
	e.stepUntil("the run", e.status("task-1"))

	e.restart()
	e.ts.enqueue(skillTask("task-2", "sess_1", codeWordSkill("x")))
	e.stepUntil("the follow-up message", func() bool { e.oma.mu.Lock(); defer e.oma.mu.Unlock(); return len(e.oma.sends) == 1 })
	if c, v := e.oma.skillUploads(); c != 1 || v != 0 {
		t.Fatalf("uploads after a restart: %d, %d", c, v)
	}
}

func TestBridgeFailsATaskWhoseSkillOMARefuses(t *testing.T) {
	e := newTurnEnv(t)
	bad := codeWordSkill("x")
	bad.Files = []ClaimedSkillFile{{Path: "../x", Content: "x"}}
	e.ts.enqueue(skillTask("task-1", "", bad))
	e.stepUntil("the refusal", e.status("task-1"))
	if fail := e.completion("task-1", "fail"); !strings.Contains(fail["error"].(string), "Code Word") {
		t.Fatalf("fail = %v", fail)
	}
	if len(e.oma.creates) != 0 {
		t.Fatal("a session was created")
	}
}

// Model and thinking level reach the create body; an effort alone keeps the
// OMA agent's model; neither changes anything when unset.
func TestBridgeSessionGetsTheModelOverride(t *testing.T) {
	for _, tc := range []struct {
		name         string
		model, level string
		want         any
	}{
		{"model", "claude-opus", "", map[string]any{"id": "claude-opus"}},
		{"model and effort", "claude-opus", "max", map[string]any{"id": "claude-opus", "effort": "max"}},
		{"effort alone", "", "low", map[string]any{"id": "agent-model", "effort": "low"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newTurnEnv(t)
			e.oma.setAgent("agent_1", "agent-model")
			task := skillTask("task-1", "")
			task.Agent.Model, task.Agent.ThinkingLevel = tc.model, tc.level
			e.ts.enqueue(task)
			e.stepUntil("the session", e.sessionCreated("sess_1"))
			if got := e.createAgent(0)["model"]; !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("model = %v, want %v", got, tc.want)
			}
		})
	}
}

// A model with no skills needs nothing from the OMA agent, and no override
// at all leaves the agent a bare ID.
func TestBridgeReadsTheOMAAgentOnlyWhenItMust(t *testing.T) {
	e := newTurnEnv(t)
	task := skillTask("task-1", "")
	task.Agent.Model = "claude-opus"
	e.ts.enqueue(task)
	e.stepUntil("the session", e.sessionCreated("sess_1"))
	e.oma.mu.Lock()
	for _, p := range e.oma.paths {
		if strings.HasPrefix(p, "GET /agents/") {
			t.Errorf("read the OMA agent for a model override: %v", e.oma.paths)
		}
	}
	e.oma.mu.Unlock()

	e = newTurnEnv(t)
	e.ts.enqueue(skillTask("task-1", ""))
	e.stepUntil("the session", e.sessionCreated("sess_1"))
	if agent := e.createAgent(0); agent["skills"] != nil || agent["model"] != nil {
		t.Fatalf("agent = %v", agent)
	}
}

func TestBridgeRefusesWhatOMACannotHonour(t *testing.T) {
	for name, tc := range map[string]struct {
		mutate func(*ClaimedAgent)
		want   string
	}{
		"env":  {func(a *ClaimedAgent) { a.CustomEnv = map[string]string{"A": "b"} }, "custom environment variables"},
		"args": {func(a *ClaimedAgent) { a.CustomArgs = []string{"--x"} }, "custom arguments"},
		"mcp":  {func(a *ClaimedAgent) { a.McpConfig = json.RawMessage(`{"mcpServers":{"x":{}}}`) }, "per-agent MCP configuration"},
		"tier": {func(a *ClaimedAgent) { a.ServiceTier = "fast" }, "service tier"},
	} {
		t.Run(name, func(t *testing.T) {
			e := newTurnEnv(t)
			task := skillTask("task-1", "", codeWordSkill("x"))
			tc.mutate(task.Agent)
			e.ts.enqueue(task)
			e.stepUntil("the refusal", e.status("task-1"))
			if fail := e.completion("task-1", "fail"); !strings.Contains(fail["error"].(string), tc.want) {
				t.Fatalf("fail = %v", fail)
			}
			if c, v := e.oma.skillUploads(); len(e.oma.creates) != 0 || c != 0 || v != 0 {
				t.Fatalf("a refused task reached OMA: %d creates, %d, %d uploads", len(e.oma.creates), c, v)
			}
		})
	}
}
