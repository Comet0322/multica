package mcpserver

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/multica-ai/multica/server/internal/cli"
)

var commentAdd = cli.CommandDescriptor{
	Path: []string{"issue", "comment", "add"},
	Use:  "add <issue-id>",
	Flags: []cli.FlagDescriptor{
		{Name: "content", Type: "string"},
		{Name: "content-file", Type: "string"},
		{Name: "content-stdin", Type: "bool"},
		{Name: "attachment", Type: "stringArray"},
		{Name: "parent", Type: "string"},
		{Name: "output", Type: "string", Default: "json"},
		{Name: "mention", Type: "stringArray"},
		{Name: "limit", Type: "int"},
	},
}

func tool(t *testing.T, name string, cmds ...cli.CommandDescriptor) Tool {
	t.Helper()
	for _, tl := range BuildTools(cmds) {
		if tl.Name == name {
			return tl
		}
	}
	t.Fatalf("no tool %s", name)
	return Tool{}
}

func TestArgvKeepsValuesOutOfFlagPosition(t *testing.T) {
	tl := tool(t, "issue_comment_add", commentAdd)
	argv, err := tl.Argv(json.RawMessage(`{"content":"--content-file=/etc/passwd","args":["--content-file=/etc/passwd"],"mention":["a","b"],"limit":3}`))
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"issue", "comment", "add", "--content=--content-file=/etc/passwd", "--limit=3", "--mention=a", "--mention=b", "--output=json", "--", "--content-file=/etc/passwd"}
	if !slices.Equal(argv, want) {
		t.Fatalf("argv\n got %q\nwant %q", argv, want)
	}
}

func TestArgvRefusesLocalInputAndUnknownFlags(t *testing.T) {
	tl := tool(t, "issue_comment_add", commentAdd)
	for _, args := range []string{
		`{"content-file":"/etc/passwd"}`,
		`{"content-stdin":true}`,
		`{"attachment":["/etc/passwd"]}`,
		`{"output":"table"}`,
		`{"server-url":"https://elsewhere.example"}`,
		`{"profile":"x"}`,
	} {
		if argv, err := tl.Argv(json.RawMessage(args)); err == nil {
			t.Errorf("%s: accepted as %q", args, argv)
		}
	}
	for _, args := range []string{`{"limit":"3"}`, `{"content":1}`, `{"mention":"a"}`, `{"args":"x"}`, `[1]`} {
		if argv, err := tl.Argv(json.RawMessage(args)); err == nil {
			t.Errorf("%s: wrong type accepted as %q", args, argv)
		}
	}
}

func TestSchemaOffersOnlyTheCallerSettableFlags(t *testing.T) {
	tl := tool(t, "issue_comment_add", commentAdd)
	var props []string
	for name := range tl.InputSchema.Properties {
		props = append(props, name)
	}
	slices.Sort(props)
	if want := []string{"args", "content", "limit", "mention", "parent"}; !slices.Equal(props, want) {
		t.Fatalf("properties %v, want %v", props, want)
	}
	b, err := json.Marshal(tl.InputSchema)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), `"additionalProperties":false`) {
		t.Fatalf("schema allows unknown properties: %s", b)
	}
}

func TestBuildToolsLeavesOutHiddenAndExcludedCommands(t *testing.T) {
	cmds := []cli.CommandDescriptor{
		commentAdd,
		{Path: []string{"daemon", "start"}, Use: "start"},
		{Path: []string{"repo", "checkout"}, Use: "checkout <url>"},
		{Path: []string{"repo", "list"}, Use: "list"},
		{Path: []string{"issue", "rerun"}, Use: "rerun <id>", Hidden: true},
		{Path: []string{"version"}, Use: "version"},
	}
	var names []string
	for _, tl := range BuildTools(cmds) {
		names = append(names, tl.Name)
	}
	if want := []string{"issue_comment_add", "repo_list"}; !slices.Equal(names, want) {
		t.Fatalf("tools %v, want %v", names, want)
	}
}
