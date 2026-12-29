/*
Copyright The ORAS Authors.
Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package command

import (
	"fmt"
	"strings"

	"github.com/spf13/cobra"
	oerrors "oras.land/oras/cmd/oras/internal/errors"
)

// Group configures cmd as a command group: invoking it without arguments
// prints its help, and an unknown subcommand is a usage error. Cobra otherwise
// treats an unknown subcommand as a help request and exits successfully.
func Group(cmd *cobra.Command) *cobra.Command {
	cmd.Args = cobra.ArbitraryArgs
	cmd.RunE = func(cmd *cobra.Command, args []string) error {
		if len(args) == 0 {
			return cmd.Help()
		}
		return unknownCommandError(cmd, args[0])
	}
	preserveUsageLine(cmd)
	return cmd
}

// PreserveUnknownHelpTopic restores Cobra's "Unknown help topic" report for a
// root command made runnable by [Group]. Cobra's default help command reports
// an unknown topic when Command.Find fails. A runnable root has Args set, so
// Find no longer fails and the help command would print the root help instead.
func PreserveUnknownHelpTopic(root *cobra.Command) {
	root.InitDefaultHelpCmd()
	for _, cmd := range root.Commands() {
		if cmd.Name() != "help" {
			continue
		}
		defaultRun := cmd.Run
		cmd.Run = func(cmd *cobra.Command, args []string) {
			found, remaining, _ := cmd.Root().Find(args)
			if found == cmd.Root() && len(remaining) > 0 {
				cmd.Printf("Unknown help topic %#q\n", args)
				cobra.CheckErr(cmd.Root().Usage())
				return
			}
			defaultRun(cmd, args)
		}
		return
	}
}

// preserveUsageLine keeps the usage line of a command with subcommands as it
// was before making the command runnable. Cobra prints both the runnable usage
// line and the subcommand usage line for a runnable command with subcommands,
// which would duplicate the group usage.
func preserveUsageLine(cmd *cobra.Command) {
	const (
		runnableCase = "{{if .Runnable}}"
		groupCase    = "{{if and .Runnable (not .HasAvailableSubCommands)}}"
	)
	tmpl := cmd.UsageTemplate()
	if strings.Contains(tmpl, runnableCase) {
		cmd.SetUsageTemplate(strings.Replace(tmpl, runnableCase, groupCase, 1))
	}
}

// unknownCommandError returns a usage error for an unknown subcommand, with
// the message Cobra uses for an unknown root command.
func unknownCommandError(cmd *cobra.Command, arg string) error {
	return &oerrors.Error{
		Err:            fmt.Errorf("unknown command %q for %q%s", arg, cmd.CommandPath(), suggestionHint(cmd, arg)),
		Recommendation: fmt.Sprintf("Run '%s --help' for usage.", cmd.CommandPath()),
		Code:           oerrors.ExitCodeUsage,
	}
}

// suggestionHint mirrors the suggestions Cobra appends to its unknown-command
// error.
func suggestionHint(cmd *cobra.Command, arg string) string {
	if cmd.DisableSuggestions {
		return ""
	}
	if cmd.SuggestionsMinimumDistance <= 0 {
		cmd.SuggestionsMinimumDistance = 2
	}
	var sb strings.Builder
	if suggestions := cmd.SuggestionsFor(arg); len(suggestions) > 0 {
		sb.WriteString("\n\nDid you mean this?\n")
		for _, suggestion := range suggestions {
			_, _ = fmt.Fprintf(&sb, "\t%v\n", suggestion)
		}
	}
	return sb.String()
}
