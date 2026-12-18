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
