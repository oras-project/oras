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
		// Parent commands (no Run) and hidden or deprecated commands have no
		// examples of their own.
		if !cmd.Runnable() || !cmd.IsAvailableCommand() {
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
		{"invalid limit", []string{"repo", "tags", "--limit", "-1", "localhost:5000/test"}},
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
