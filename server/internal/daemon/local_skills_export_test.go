package daemon

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestExportLocalSkills(t *testing.T) {
	home := t.TempDir()
	setTestUserHome(t, home)
	var out bytes.Buffer
	if err := ExportLocalSkills(&out, "claude"); err != nil || !strings.Contains(out.String(), `"skills":[]`) {
		t.Fatalf("empty export %s, %v", out.String(), err)
	}
	writeTestLocalSkill(t, home, ".claude/skills/example", map[string]string{"SKILL.md": "---\nname: example\ndescription: Sample\n---\nprivate body", "data": "private file"})
	writeTestLocalSkill(t, home, ".agents/skills/shared", map[string]string{"SKILL.md": "shared"})
	plugin := writeTestClaudePlugin(t, home, "tools@market", "tools", true)
	writeTestLocalSkill(t, plugin, "skills/check", map[string]string{"SKILL.md": "private plugin"})
	want, supported, err := listRuntimeLocalSkills("claude")
	if err != nil || !supported || len(want) != 3 {
		t.Fatalf("daemon inventory: %+v, %v", want, err)
	}
	out.Reset()
	if err := ExportLocalSkills(&out, "claude"); err != nil {
		t.Fatal(err)
	}
	var result struct {
		Supported bool
		Skills    []runtimeLocalSkillSummary
	}
	if err := json.Unmarshal(out.Bytes(), &result); err != nil || !result.Supported || !reflect.DeepEqual(result.Skills, want) || strings.Contains(out.String(), "private") {
		t.Fatalf("unexpected export %s: %v", out.String(), err)
	}
	if err := os.MkdirAll(filepath.Join(home, ".claude", "skills", "broken", "SKILL.md"), 0755); err != nil {
		t.Fatal(err)
	}
	for _, provider := range []string{"claude", "unknown", "omp"} {
		out.Reset()
		if err := ExportLocalSkills(&out, provider); err == nil || out.Len() != 0 {
			t.Fatalf("expected %s export to fail with no output", provider)
		}
	}
}

func TestExportLocalSkillsMcp(t *testing.T) {
	home := t.TempDir()
	setTestUserHome(t, home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	t.Setenv("CODEX_HOME", filepath.Join(home, ".codex"))
	selected := filepath.Join(home, "selected.json")
	t.Setenv("OPENCODE_CONFIG", selected)
	write := func(path, body string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
	}
	check := func(provider, want string) {
		t.Helper()
		var out bytes.Buffer
		err := ExportLocalSkills(&out, provider)
		if want == "" {
			if err == nil || out.Len() != 0 || strings.Contains(err.Error(), "private") || strings.Contains(err.Error(), home) {
				t.Fatal("expected redacted failure")
			}
			return
		}
		if err != nil || !strings.Contains(out.String(), want) || strings.Contains(out.String(), "private") || strings.Contains(out.String(), home) {
			t.Fatalf("unexpected %s inventory", provider)
		}
	}
	write(filepath.Join(home, ".config/opencode/opencode.json"), `{"mcp":{"private":{"command":"private"}}}`)
	check("opencode", "")
	for _, body := range []string{"null", "{private", `{"mcp":[]}`, `{"mcp":{"broken":null}}`, `{"mcp":{"broken":{"enabled":"private"}}}`, `{"mcp":{"https://private":{"url":"private"}}}`} {
		write(selected, body)
		check("opencode", "")
	}
	write(selected, `{"mcp":{"servers":{"remote":{"type":"remote","url":"https://private","headers":{"Authorization":"private"},"disabled":true},"runner":{"type":"local","command":["private","private"],"environment":{"private":"private"}}}}}`)
	check("opencode", `"mcp_servers":[{"name":"remote","transport":"http","source":"User config","enabled":false},{"name":"runner","transport":"stdio","source":"User config","enabled":true}],"mcp_supported":true`)
	write(selected, `{"mcp":{"servers":{"command":["private"]}}}`)
	check("opencode", `"name":"servers","transport":"stdio"`)
	write(filepath.Join(home, ".claude.json"), `{"mcpServers":{"test":{"command":"private","args":["private"],"env":{"private":"private"}}}}`)
	plugin := writeTestClaudePlugin(t, home, "tools@market", "tools", true)
	write(filepath.Join(plugin, "mcp.json"), `{"mcpServers":{"test":{"url":"private"},"extra":{"type":"sse","url":"private"}}}`)
	check("claude", `"mcp_servers":[{"name":"extra","transport":"sse","source":"Claude Plugin · tools","enabled":true},{"name":"test","transport":"stdio","source":"User config","enabled":true}]`)
	write(filepath.Join(plugin, "mcp.json"), "invalid private")
	check("claude", "")
	write(filepath.Join(home, ".claude/settings.json"), "invalid private")
	check("claude", "")
	write(filepath.Join(home, ".codex/config.toml"), "[mcp_servers.build]\ncommand='private'\nenabled=false")
	check("codex", `"name":"build","transport":"stdio","source":"User config","enabled":false`)
	check("amp", `"mcp_servers":[],"mcp_supported":false`)
	check("cursor", `"mcp_servers":[],"mcp_supported":true`)
}
