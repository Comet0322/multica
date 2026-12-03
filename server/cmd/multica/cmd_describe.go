package main

import (
	"os"

	"github.com/spf13/cobra"

	"github.com/multica-ai/multica/server/internal/cli"
)

// describeCommandsCmd prints the command tree as JSON. The Multica MCP server
// runs it once to generate one tool per command, so the tools follow the CLI
// this server ships with.
var describeCommandsCmd = &cobra.Command{
	Use:    "describe-commands",
	Short:  "Print every runnable command and its flags as JSON",
	Hidden: true,
	Args:   cobra.NoArgs,
	RunE: func(cmd *cobra.Command, args []string) error {
		return cli.PrintJSON(os.Stdout, cli.DescribeCommands(rootCmd))
	},
}
