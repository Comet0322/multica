// Package mcpserver serves the multica CLI as MCP tools at /api/mcp, for
// agents whose sandbox holds no Multica credential. Each runnable CLI command
// becomes one tool; a call runs the same CLI binary with the caller's task
// token against this server's own API, so what an agent may do is exactly
// what it may do with the CLI. Commands that read or write the sandbox's files
// cannot run here and are replaced by tools that record an intent for the
// bridge (intents.go).
package mcpserver

import (
	"encoding/json"
	"fmt"
	"sort"
	"strconv"
	"strings"

	"github.com/google/jsonschema-go/jsonschema"

	"github.com/multica-ai/multica/server/internal/cli"
)

// ExcludedCommands are the CLI commands (and their subcommands) that are not
// tools: they act on the machine the CLI runs on, which here is the server,
// not the agent's sandbox.
var ExcludedCommands = []string{
	"daemon", "login", "setup", "config", "update", "auth", "version",
	// Clones into the local working directory; agents clone with git through the git gateway.
	"repo checkout",
	// Talks to the local daemon's environments.
	"environment",
	// Only change the local CLI profile.
	"workspace switch", "runtime profile set-path", "runtime profile unset-path",
	// Its only input is a local image file.
	"agent avatar",
	// Replaced by the intent tool of the same name (intents.go).
	"attachment upload",
}

// argsProperty is the schema property that carries a command's positional arguments.
const argsProperty = "args"

// Tool is one CLI command served as an MCP tool.
type Tool struct {
	// Name is the command path joined with "_", e.g. issue_comment_add.
	Name    string
	Command cli.CommandDescriptor
	// Flags are the command's flags a caller may set, by name.
	Flags map[string]cli.FlagDescriptor
	// TakesArgs is true when the usage line names positional arguments.
	TakesArgs bool
	// JSONOutput is true when the command has --output, which the server sets to json.
	JSONOutput  bool
	Description string
	InputSchema *jsonschema.Schema
}

// BuildTools turns the CLI's command descriptors into tools, leaving out
// hidden commands, the excluded ones and flags that read local input.
func BuildTools(cmds []cli.CommandDescriptor) []Tool {
	var tools []Tool
	for _, c := range cmds {
		if c.Hidden || isExcluded(c.Path) {
			continue
		}
		tools = append(tools, buildTool(c))
	}
	return tools
}

func isExcluded(path []string) bool {
	joined := strings.Join(path, " ")
	for _, ex := range ExcludedCommands {
		if joined == ex || strings.HasPrefix(joined, ex+" ") {
			return true
		}
	}
	return false
}

// IsLocalInputFlag reports whether a flag makes the CLI read a local file,
// a directory or stdin. On the server these would read the server's own
// files, so they are never offered. The CLI names all of them this way;
// cmd/multica's tests fail when a flag that looks like local input does not.
func IsLocalInputFlag(name string) bool {
	switch name {
	case "file", "attachment", "output-dir":
		return true
	}
	return strings.HasSuffix(name, "-file") || strings.HasSuffix(name, "-stdin")
}

func buildTool(c cli.CommandDescriptor) Tool {
	t := Tool{
		Name:    strings.Join(c.Path, "_"),
		Command: c,
		Flags:   map[string]cli.FlagDescriptor{},
	}
	schema := &jsonschema.Schema{Type: "object", Properties: map[string]*jsonschema.Schema{}, AdditionalProperties: &jsonschema.Schema{Not: &jsonschema.Schema{}}}
	for _, f := range c.Flags {
		if f.Name == "output" {
			t.JSONOutput = true
			continue
		}
		if f.Hidden || f.Deprecated || IsLocalInputFlag(f.Name) {
			continue
		}
		t.Flags[f.Name] = f
		schema.Properties[f.Name] = flagSchema(f)
		if f.Required {
			schema.Required = append(schema.Required, f.Name)
		}
	}
	if argNames := usageArgs(c.Use); argNames != "" {
		t.TakesArgs = true
		schema.Properties[argsProperty] = &jsonschema.Schema{
			Type:        "array",
			Items:       &jsonschema.Schema{Type: "string"},
			Description: "Positional arguments, in order: " + argNames,
		}
	}
	sort.Strings(schema.Required)
	t.InputSchema = schema

	desc := c.Short
	if c.Long != "" {
		desc = c.Long
	}
	t.Description = fmt.Sprintf("%s\n\nRuns `multica %s`.", desc, strings.Join(c.Path, " "))
	return t
}

// usageArgs returns the words after the command name in a cobra usage line.
func usageArgs(use string) string {
	_, rest, ok := strings.Cut(strings.TrimSpace(use), " ")
	if !ok {
		return ""
	}
	return strings.TrimSpace(rest)
}

func flagSchema(f cli.FlagDescriptor) *jsonschema.Schema {
	desc := f.Usage
	if d := f.Default; d != "" && d != "[]" && d != "false" && d != "0" {
		desc += fmt.Sprintf(" (default %s)", d)
	}
	s := &jsonschema.Schema{Description: desc}
	switch kind := flagKind(f.Type); kind {
	case kindBool:
		s.Type = "boolean"
	case kindInt:
		s.Type = "integer"
	case kindFloat:
		s.Type = "number"
	case kindList:
		s.Type = "array"
		s.Items = &jsonschema.Schema{Type: "string"}
	default:
		s.Type = "string"
	}
	return s
}

type valueKind int

const (
	kindString valueKind = iota
	kindBool
	kindInt
	kindFloat
	kindList
)

func flagKind(pflagType string) valueKind {
	switch {
	case pflagType == "bool":
		return kindBool
	case strings.HasSuffix(pflagType, "Slice") || strings.HasSuffix(pflagType, "Array"):
		return kindList
	case strings.HasPrefix(pflagType, "int") || strings.HasPrefix(pflagType, "uint") || pflagType == "count":
		return kindInt
	case strings.HasPrefix(pflagType, "float"):
		return kindFloat
	default:
		return kindString
	}
}

// Argv turns a tool call's arguments into the CLI's argument list. Only
// declared flags are accepted, each written as --name=value so no value is
// read as another flag, and positional arguments follow "--" so none is read
// as a flag either.
func (t Tool) Argv(raw json.RawMessage) ([]string, error) {
	var in map[string]json.RawMessage
	if len(raw) > 0 && string(raw) != "null" {
		if err := json.Unmarshal(raw, &in); err != nil {
			return nil, fmt.Errorf("arguments must be a JSON object: %w", err)
		}
	}
	argv := append([]string{}, t.Command.Path...)
	var positional []string
	names := make([]string, 0, len(in))
	for name := range in {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		value := in[name]
		if name == argsProperty && t.TakesArgs {
			if err := json.Unmarshal(value, &positional); err != nil {
				return nil, fmt.Errorf("%s must be an array of strings", argsProperty)
			}
			continue
		}
		f, ok := t.Flags[name]
		if !ok {
			return nil, fmt.Errorf("unknown argument %q", name)
		}
		values, err := flagValues(f, value)
		if err != nil {
			return nil, fmt.Errorf("argument %q: %w", name, err)
		}
		for _, v := range values {
			argv = append(argv, "--"+name+"="+v)
		}
	}
	if t.JSONOutput {
		argv = append(argv, "--output=json")
	}
	if len(positional) > 0 {
		argv = append(argv, "--")
		argv = append(argv, positional...)
	}
	return argv, nil
}

func flagValues(f cli.FlagDescriptor, value json.RawMessage) ([]string, error) {
	switch flagKind(f.Type) {
	case kindBool:
		var b bool
		if err := json.Unmarshal(value, &b); err != nil {
			return nil, fmt.Errorf("must be a boolean")
		}
		return []string{strconv.FormatBool(b)}, nil
	case kindInt:
		var n int64
		if err := json.Unmarshal(value, &n); err != nil {
			return nil, fmt.Errorf("must be an integer")
		}
		return []string{strconv.FormatInt(n, 10)}, nil
	case kindFloat:
		var n float64
		if err := json.Unmarshal(value, &n); err != nil {
			return nil, fmt.Errorf("must be a number")
		}
		return []string{strconv.FormatFloat(n, 'f', -1, 64)}, nil
	case kindList:
		var list []string
		if err := json.Unmarshal(value, &list); err != nil {
			return nil, fmt.Errorf("must be an array of strings")
		}
		return list, nil
	default:
		var s string
		if err := json.Unmarshal(value, &s); err != nil {
			return nil, fmt.Errorf("must be a string")
		}
		return []string{s}, nil
	}
}
