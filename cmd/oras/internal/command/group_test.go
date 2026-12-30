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
	"bytes"
	"io"
	"strings"
	"testing"

	"github.com/spf13/cobra"
	oerrors "oras.land/oras/cmd/oras/internal/errors"
)

func newTestGroup() (*cobra.Command, *bool) {
	root := &cobra.Command{
		Use:           "tool [command]",
		SilenceErrors: true,
		SilenceUsage:  true,
	}
	root.CompletionOptions.DisableDefaultCmd = true
	childRan := false
	root.AddCommand(
		&cobra.Command{
			Use: "push",
			RunE: func(*cobra.Command, []string) error {
				childRan = true
				return nil
			},
		},
		&cobra.Command{
			Use: "cat",
			RunE: func(*cobra.Command, []string) error {
				childRan = true
				return nil
			},
		},
	)
	return Group(root), &childRan
}

func TestGroup(t *testing.T) {
	t.Run("no arguments prints help", func(t *testing.T) {
		cmd, _ := newTestGroup()
		var out bytes.Buffer
		cmd.SetOut(&out)
		cmd.SetErr(io.Discard)
		cmd.SetArgs([]string{})
		if err := cmd.Execute(); err != nil {
			t.Fatalf("Execute() error = %v", err)
		}
		if got := out.String(); !strings.Contains(got, "Usage:") || !strings.Contains(got, "Available Commands:") {
			t.Errorf("Execute() output = %q, want help", got)
		}
	})

	t.Run("known subcommand runs", func(t *testing.T) {
		cmd, childRan := newTestGroup()
		cmd.SetOut(io.Discard)
		cmd.SetErr(io.Discard)
		cmd.SetArgs([]string{"push"})
		if err := cmd.Execute(); err != nil {
			t.Fatalf("Execute() error = %v", err)
		}
		if !*childRan {
			t.Error("subcommand did not run")
		}
	})

	t.Run("unknown subcommand is a usage error", func(t *testing.T) {
		cmd, _ := newTestGroup()
		cmd.SetOut(io.Discard)
		cmd.SetErr(io.Discard)
		cmd.SetArgs([]string{"bogus"})
		err := cmd.Execute()
		if err == nil {
			t.Fatal("Execute() error = nil, want a usage error")
		}
		if got := oerrors.ExitCode(err); got != oerrors.ExitCodeUsage {
			t.Errorf("ExitCode(%v) = %d, want %d", err, got, oerrors.ExitCodeUsage)
		}
		for _, want := range []string{
			`unknown command "bogus" for "tool"`,
			"Run 'tool --help' for usage.",
		} {
			if !strings.Contains(err.Error(), want) {
				t.Errorf("error = %q, want it to contain %q", err, want)
			}
		}
	})

	t.Run("unknown subcommand suggests a close match", func(t *testing.T) {
		cmd, _ := newTestGroup()
		cmd.SetOut(io.Discard)
		cmd.SetErr(io.Discard)
		cmd.SetArgs([]string{"pus"})
		err := cmd.Execute()
		if err == nil {
			t.Fatal("Execute() error = nil, want a usage error")
		}
		for _, want := range []string{"Did you mean this?", "\tpush\n"} {
			if !strings.Contains(err.Error(), want) {
				t.Errorf("error = %q, want it to contain %q", err, want)
			}
		}
	})
}
