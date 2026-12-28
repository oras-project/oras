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

package root

import (
	"fmt"
	"text/tabwriter"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
	"oras.land/oras/cmd/oras/internal/option"
)

func stabilityCmd() *cobra.Command {
	return &cobra.Command{
		Use:    "stability",
		Short:  "List experimental and preview commands and flags",
		Hidden: true,
		Args:   cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			w := tabwriter.NewWriter(cmd.OutOrStdout(), 0, 0, 2, ' ', 0)
			_, _ = fmt.Fprintln(w, "NAME\tSTABILITY")
			writeStability(w, cmd.Root())
			return w.Flush()
		},
	}
}

func writeStability(w *tabwriter.Writer, cmd *cobra.Command) {
	path := cmd.CommandPath()
	if level := option.CommandStability(cmd); level != "" {
		_, _ = fmt.Fprintf(w, "%s\t%s\n", path, level)
	}
	cmd.LocalFlags().VisitAll(func(flag *pflag.Flag) {
		if level := option.FlagStability(flag); level != "" {
			_, _ = fmt.Fprintf(w, "%s --%s\t%s\n", path, flag.Name, level)
		}
	})
	for _, sub := range cmd.Commands() {
		writeStability(w, sub)
	}
}
