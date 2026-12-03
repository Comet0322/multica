package cli

import (
	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
)

// CommandDescriptor is one runnable command of the CLI, as `multica
// describe-commands` prints it for the Multica MCP server, which turns each
// one into a tool.
type CommandDescriptor struct {
	// Path holds the words after the root command, e.g. ["issue", "comment", "add"].
	Path []string `json:"path"`
	// Use is cobra's usage line; the words after the name are the positional arguments.
	Use   string `json:"use"`
	Short string `json:"short,omitempty"`
	Long  string `json:"long,omitempty"`
	// Hidden is true when the command or one of its parents is hidden.
	Hidden bool             `json:"hidden,omitempty"`
	Flags  []FlagDescriptor `json:"flags,omitempty"`
}

// FlagDescriptor is one flag defined on the command itself; flags inherited
// from a parent (--server-url, --workspace-id, --profile, --debug) are left out.
type FlagDescriptor struct {
	Name string `json:"name"`
	// Type is the pflag value type: bool, string, int, stringArray, stringSlice, duration, ...
	Type       string `json:"type"`
	Usage      string `json:"usage,omitempty"`
	Default    string `json:"default,omitempty"`
	Required   bool   `json:"required,omitempty"`
	Hidden     bool   `json:"hidden,omitempty"`
	Deprecated bool   `json:"deprecated,omitempty"`
}

// DescribeCommands lists every runnable command below root, depth first in
// cobra's order. A parent that runs on its own (e.g. `issue pull-requests`)
// is listed as well as its subcommands.
func DescribeCommands(root *cobra.Command) []CommandDescriptor {
	var out []CommandDescriptor
	var walk func(c *cobra.Command, path []string, hidden bool)
	walk = func(c *cobra.Command, path []string, hidden bool) {
		hidden = hidden || c.Hidden
		if c.Runnable() && len(path) > 0 {
			out = append(out, describeCommand(c, path, hidden))
		}
		for _, sub := range c.Commands() {
			if sub.Name() == "help" || sub.Name() == "completion" {
				continue
			}
			walk(sub, append(append([]string{}, path...), sub.Name()), hidden)
		}
	}
	walk(root, nil, false)
	return out
}

func describeCommand(c *cobra.Command, path []string, hidden bool) CommandDescriptor {
	d := CommandDescriptor{Path: path, Use: c.Use, Short: c.Short, Long: c.Long, Hidden: hidden}
	c.NonInheritedFlags().VisitAll(func(f *pflag.Flag) {
		if f.Name == "help" {
			return
		}
		required := false
		if v, ok := f.Annotations[cobra.BashCompOneRequiredFlag]; ok && len(v) > 0 && v[0] == "true" {
			required = true
		}
		d.Flags = append(d.Flags, FlagDescriptor{
			Name:       f.Name,
			Type:       f.Value.Type(),
			Usage:      f.Usage,
			Default:    f.DefValue,
			Required:   required,
			Hidden:     f.Hidden,
			Deprecated: f.Deprecated != "",
		})
	})
	return d
}
