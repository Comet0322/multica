package main

import (
	"slices"
	"strings"
	"testing"

	"github.com/spf13/cobra"

	"github.com/multica-ai/multica/server/internal/cli"
	"github.com/multica-ai/multica/server/internal/mcpserver"
)

// The commands Multica MCP does not serve. Changing the exclusions is a
// decision, so it changes this list too.
var wantExcluded = []string{
	"daemon", "login", "setup", "config", "update", "auth", "version",
	"repo checkout", "environment",
	"workspace switch", "runtime profile set-path", "runtime profile unset-path",
	"agent avatar", "attachment upload",
}

func TestMCPToolsAreEveryCommandButTheExclusions(t *testing.T) {
	if !slices.Equal(mcpserver.ExcludedCommands, wantExcluded) {
		t.Fatalf("mcpserver.ExcludedCommands = %q, want %q", mcpserver.ExcludedCommands, wantExcluded)
	}
	excluded := func(path []string) bool {
		joined := strings.Join(path, " ")
		for _, ex := range wantExcluded {
			if joined == ex || strings.HasPrefix(joined, ex+" ") {
				return true
			}
		}
		return false
	}
	want := map[string]bool{}
	var walk func(c *cobra.Command, path []string)
	walk = func(c *cobra.Command, path []string) {
		if c.Hidden {
			return
		}
		if c.Runnable() && len(path) > 0 && !excluded(path) {
			want[strings.Join(path, "_")] = true
		}
		for _, sub := range c.Commands() {
			walk(sub, append(slices.Clone(path), sub.Name()))
		}
	}
	walk(rootCmd, nil)

	got := map[string]bool{}
	for _, tool := range mcpserver.BuildTools(cli.DescribeCommands(rootCmd)) {
		if got[tool.Name] {
			t.Errorf("tool %s generated twice", tool.Name)
		}
		got[tool.Name] = true
	}
	for name := range want {
		if !got[name] {
			t.Errorf("command %s has no tool", name)
		}
	}
	for name := range got {
		if !want[name] {
			t.Errorf("tool %s is not a visible, non-excluded command", name)
		}
	}
	if len(want) < 150 {
		t.Fatalf("only %d commands found; the walk is broken", len(want))
	}
}

// valueNotLocal lists flags and positional arguments whose help mentions a
// file, path, directory or stdin but whose value is sent to the server as is;
// nothing is read on the machine the CLI runs on.
var valueNotLocal = map[string]bool{
	"issue comment list --compact":             true,
	"issue list --direction":                   true,
	"issue list --property":                    true,
	"issue reorder --after":                    true,
	"issue reorder --before":                   true,
	"issue rerun-task --fresh":                 true,
	"issue runs --active":                      true,
	"project list --direction":                 true,
	"project resource add --daemon-id":         true,
	"project resource add --execution-mode":    true,
	"project resource add --local-path":        true,
	"project resource add --ref-label":         true,
	"project resource add --type":              true,
	"project resource update --daemon-id":      true,
	"project resource update --execution-mode": true,
	"project resource update --local-path":     true,
	"project resource update --ref-label":      true,
	"runtime profile create --command-name":    true,
	"runtime profile create --daemon-id":       true,
	"runtime profile create --display-name":    true,
	"runtime profile update --daemon-id":       true,
	"runtime profile update --enabled":         true,
	"skill files list --with-content":          true,
	"skill files upsert --content":             true,
	"skill files upsert --path":                true,
	"skill get --with-content":                 true,
	"skill import --url":                       true,
	"user profile update --clear":              true,
	"view create --direction":                  true,
	"view duplicate --direction":               true,
	"view issues --today":                      true,
	"view update --direction":                  true,
	"workspace create --context":               true,
	"workspace create --description":           true,
	"workspace update --context":               true,
	"workspace update --description":           true,
	"agent create --service-tier":              true,
	"agent update --service-tier":              true,
	"agent copy --custom-env":                  true,
	"agent copy --mcp-config":                  true,
	"agent create --custom-env":                true,
	"agent create --mcp-config":                true,
	"agent env set --custom-env":               true,
	"agent update --mcp-config":                true,
	"issue comment add --content":              true,
	"issue comment update --content":           true,
	"issue create --description":               true,
	"issue update --description":               true,
	"user profile update --description":        true,
	"skill files delete <skill-id> <file-id>":  true,
	"runtime profile delete <profile-id>":      true,
	"runtime profile update <profile-id>":      true,
}

// A flag that reads local input must be named so mcpserver.IsLocalInputFlag
// drops it (--x-file, --x-stdin, --file, --attachment, --output-dir): served
// over MCP it would read the server's own files.
func TestMCPToolsOfferNoLocalInput(t *testing.T) {
	looksLocal := func(s string) bool {
		s = strings.ToLower(s)
		for _, w := range []string{"file", "path", "dir", "stdin", "local"} {
			if strings.Contains(s, w) {
				return true
			}
		}
		return false
	}
	seen := map[string]bool{}
	for _, tool := range mcpserver.BuildTools(cli.DescribeCommands(rootCmd)) {
		cmd := strings.Join(tool.Command.Path, " ")
		for name, f := range tool.Flags {
			key := cmd + " --" + name
			seen[key] = true
			if looksLocal(name+" "+f.Usage) && !valueNotLocal[key] {
				t.Errorf("%s looks like local input; rename it so IsLocalInputFlag drops it, or add it to valueNotLocal once you checked it reads nothing locally", key)
			}
		}
		args := strings.TrimPrefix(tool.Command.Use, tool.Command.Path[len(tool.Command.Path)-1])
		seen[cmd+args] = true
		if looksLocal(args) && !valueNotLocal[cmd+args] {
			t.Errorf("%q takes a positional argument that looks like a local path", cmd+args)
		}
	}
	for key := range valueNotLocal {
		if !seen[key] {
			t.Errorf("valueNotLocal lists %q, which no tool has", key)
		}
	}
}
