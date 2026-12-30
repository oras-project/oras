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
	"bytes"
	"errors"
	"io"
	"io/fs"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/iotest"

	"github.com/spf13/cobra"
	oerrors "oras.land/oras/cmd/oras/internal/errors"
)

// TestCommandExamples guards the help text layout that the generated CLI
// reference relies on: cobra/doc renders Long as prose and only Example as a
// code block, so usage examples must live in Example.
func TestCommandExamples(t *testing.T) {
	var walk func(cmd *cobra.Command)
	walk = func(cmd *cobra.Command) {
		for _, sub := range cmd.Commands() {
			walk(sub)
		}
		// Commands with subcommands are parents in the CLI tree, and hidden or
		// deprecated commands are not shown; none of them has examples of its
		// own. Cobra's generated help command is not an ORAS command either.
		if len(cmd.Commands()) > 0 || !cmd.IsAvailableCommand() || cmd.Name() == "help" {
			return
		}
		t.Run(cmd.CommandPath(), func(t *testing.T) {
			// an Example of only spaces or newlines counts as empty
			if strings.TrimSpace(cmd.Example) == "" {
				t.Errorf("%s: Example is empty", cmd.CommandPath())
			}
			if strings.Contains(cmd.Long, "Example - ") {
				t.Errorf("%s: Long contains examples; move them to Example", cmd.CommandPath())
			}
			if strings.HasSuffix(cmd.Example, "\n") {
				t.Errorf("%s: Example ends with a newline", cmd.CommandPath())
			}
			lines := strings.Split(cmd.Example, "\n")
			// the first line with text, skipping blank and whitespace-only lines;
			// an Example with no such line is reported as empty above
			if i := slices.IndexFunc(lines, func(line string) bool { return strings.TrimSpace(line) != "" }); i >= 0 && !strings.HasPrefix(lines[i], "  # ") {
				t.Errorf("%s: Example does not start with a comment: %q", cmd.CommandPath(), lines[i])
			}
			for i, line := range strings.Split(cmd.Example, "\n") {
				if line != "" && !strings.HasPrefix(line, "  ") {
					t.Errorf("%s: Example line %d is not indented by two spaces: %q", cmd.CommandPath(), i+1, line)
				}
			}
		})
	}
	walk(New())
}

func TestUsageErrorsExitWithCode2(t *testing.T) {
	tests := []struct {
		name string
		args []string
	}{
		{"unknown flag", []string{"push", "--no-such-flag"}},
		{"missing arguments", []string{"cp"}},
		{"invalid option value", []string{"pull", "--format", "bogus", "localhost:5000/test:v1"}},
		{"missing required output flag", []string{"backup", "localhost:5000/test:v1"}},
		{"missing required input flag", []string{"restore", "localhost:5000/test:v1"}},
		{"missing required artifact-type flag", []string{"attach", "localhost:5000/test:v1"}},
		{"invalid discover depth", []string{"discover", "--depth", "0", "localhost:5000/test:v1"}},
		{"blob fetch without output or descriptor", []string{"blob", "fetch", "localhost:5000/test:v1"}},
		{"mutually exclusive cp flags", []string{"cp", "--referrers-only", "--include-referrers", "localhost:5000/test:v1", "localhost:5000/test:v2"}},
		{"invalid maximum unpack size", []string{"pull", "--max-unpack-size", "nope", "localhost:5000/test:v1"}},
		{"pull stream conflicting flag", []string{"pull", "--output", "-", "--keep-old-files", "localhost:5000/test:v1"}},
		{"pull name without stream output", []string{"pull", "--name", "file.txt", "localhost:5000/test:v1"}},
		{"pull stream empty name", []string{"pull", "--output", "-", "--name", "", "localhost:5000/test:v1"}},
		{"check include-referrers on whole layout", []string{"check", "--include-referrers", "--oci-layout-path", "layout"}},
		{"check platform on whole layout", []string{"check", "--platform", "linux/amd64", "--oci-layout-path", "layout"}},
		{"login https scheme with plain http", []string{"login", "--plain-http", "https://localhost:5000"}},
		{"login http scheme with plain-http=false", []string{"login", "--plain-http=false", "http://localhost:5000"}},
		{"invalid limit", []string{"repo", "tags", "--limit", "-1", "localhost:5000/test"}},
		{"unknown subcommand", []string{"repo", "bogus"}},
		{"unknown nested subcommand", []string{"manifest", "index", "bogus"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cmd := New()
			cmd.SetArgs(tt.args)
			cmd.SetOut(io.Discard)
			cmd.SetErr(io.Discard)
			err := cmd.Execute()
			if err == nil {
				t.Fatal("Execute() error = nil, want a usage error")
			}
			if got := oerrors.ExitCode(err); got != oerrors.ExitCodeUsage {
				t.Errorf("ExitCode(%v) = %d, want %d", err, got, oerrors.ExitCodeUsage)
			}
		})
	}
}

func TestUnknownCommandError(t *testing.T) {
	tests := []struct {
		name string
		args []string
		want []string
		root bool
	}{
		{
			name: "root command",
			args: []string{"bogus"},
			root: true,
			want: []string{
				`unknown command "bogus" for "oras"`,
			},
		},
		{
			name: "root command with suggestion",
			args: []string{"pussh"},
			root: true,
			want: []string{
				`unknown command "pussh" for "oras"`,
				"Did you mean this?",
				"\tpush\n",
			},
		},
		{
			name: "subcommand",
			args: []string{"repo", "bogus"},
			want: []string{
				`unknown command "bogus" for "oras repo"`,
				"Run 'oras repo --help' for usage.",
			},
		},
		{
			name: "nested subcommand",
			args: []string{"manifest", "index", "bogus"},
			want: []string{
				`unknown command "bogus" for "oras manifest index"`,
				"Run 'oras manifest index --help' for usage.",
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cmd := New()
			var stderr bytes.Buffer
			cmd.SetOut(io.Discard)
			cmd.SetErr(&stderr)
			cmd.SetArgs(tt.args)
			err := cmd.Execute()
			if err == nil {
				t.Fatal("Execute() error = nil, want a usage error")
			}
			if tt.root {
				// The root command is not runnable, so Cobra reports an unknown
				// root command as a Find error. main maps it to the usage code.
				if _, _, findErr := cmd.Find(tt.args); findErr == nil {
					t.Errorf("Find(%v) error = nil, want an unknown command error", tt.args)
				}
			} else if got := oerrors.ExitCode(err); got != oerrors.ExitCodeUsage {
				t.Errorf("ExitCode(%v) = %d, want %d", err, got, oerrors.ExitCodeUsage)
			}
			for _, want := range tt.want {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("error = %q, want it to contain %q", err, want)
				}
			}
			if got := stderr.String(); !strings.Contains(got, "Error: "+tt.want[0]) {
				t.Errorf("stderr = %q, want it to contain %q", got, "Error: "+tt.want[0])
			}
		})
	}
}

func TestGroupHelp(t *testing.T) {
	tests := []struct {
		name string
		args []string
		want string
	}{
		{"root", []string{}, "Available Commands:"},
		{"root --help", []string{"--help"}, "Available Commands:"},
		{"repo", []string{"repo"}, "Repository operations"},
		{"repo --help", []string{"repo", "--help"}, "Repository operations"},
		{"blob", []string{"blob"}, "Blob operations"},
		{"manifest", []string{"manifest"}, "Manifest operations"},
		{"manifest index", []string{"manifest", "index"}, "Index operations"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cmd := New()
			var out bytes.Buffer
			cmd.SetOut(&out)
			cmd.SetErr(io.Discard)
			cmd.SetArgs(tt.args)
			if err := cmd.Execute(); err != nil {
				t.Fatalf("Execute() error = %v", err)
			}
			got := out.String()
			if !strings.Contains(got, tt.want) {
				t.Errorf("Execute() output = %q, want it to contain %q", got, tt.want)
			}
			if strings.Contains(got, " [command] [flags]") {
				t.Errorf("Execute() output = %q, want a single usage line", got)
			}
		})
	}
}

func TestHelpTopics(t *testing.T) {
	tests := []struct {
		name string
		args []string
		want []string
		dont []string
	}{
		{
			name: "unknown root topic",
			args: []string{"help", "pussh"},
			want: []string{"Unknown help topic [`pussh`]", "Available Commands:"},
			dont: []string{`unknown command "pussh"`},
		},
		{
			name: "known topic",
			args: []string{"help", "push"},
			want: []string{"Push files"},
			dont: []string{"Unknown help topic"},
		},
		{
			name: "root help",
			args: []string{"help"},
			want: []string{"Available Commands:"},
			dont: []string{"Unknown help topic"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cmd := New()
			var out bytes.Buffer
			cmd.SetOut(&out)
			cmd.SetErr(io.Discard)
			cmd.SetArgs(tt.args)
			if err := cmd.Execute(); err != nil {
				t.Fatalf("Execute() error = %v", err)
			}
			got := out.String()
			for _, want := range tt.want {
				if !strings.Contains(got, want) {
					t.Errorf("Execute() output = %q, want it to contain %q", got, want)
				}
			}
			for _, dont := range tt.dont {
				if strings.Contains(got, dont) {
					t.Errorf("Execute() output = %q, want it not to contain %q", got, dont)
				}
			}
		})
	}
}

func TestInputErrorsExitWithCode1(t *testing.T) {
	t.Run("stdin secret read failure", func(t *testing.T) {
		wantErr := errors.New("stdin read failed")
		cmd := New()
		cmd.SetIn(iotest.ErrReader(wantErr))
		cmd.SetOut(io.Discard)
		cmd.SetErr(io.Discard)
		cmd.SetArgs([]string{
			"login", "--plain-http", "-u", "alice", "--password-stdin",
			"--registry-config", filepath.Join(t.TempDir(), "config.json"),
			"localhost:5000",
		})
		err := cmd.Execute()
		if !errors.Is(err, wantErr) {
			t.Fatalf("Execute() error = %v, want %v", err, wantErr)
		}
		if got := oerrors.ExitCode(err); got != oerrors.ExitCodeError {
			t.Errorf("ExitCode(%v) = %d, want %d", err, got, oerrors.ExitCodeError)
		}
	})

	t.Run("unreadable annotation file", func(t *testing.T) {
		missing := filepath.Join(t.TempDir(), "missing.json")
		cmd := New()
		cmd.SetOut(io.Discard)
		cmd.SetErr(io.Discard)
		cmd.SetArgs([]string{
			"push", "--plain-http", "--annotation-file", missing,
			"localhost:5000/repo:v1", "file.txt",
		})
		err := cmd.Execute()
		if !errors.Is(err, fs.ErrNotExist) {
			t.Fatalf("Execute() error = %v, want %v", err, fs.ErrNotExist)
		}
		if got := oerrors.ExitCode(err); got != oerrors.ExitCodeError {
			t.Errorf("ExitCode(%v) = %d, want %d", err, got, oerrors.ExitCodeError)
		}
	})
}
