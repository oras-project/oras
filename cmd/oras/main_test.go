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

package main

import (
	"bytes"
	"strings"
	"testing"

	oerrors "oras.land/oras/cmd/oras/internal/errors"
	"oras.land/oras/cmd/oras/root"
)

func TestExitCode(t *testing.T) {
	tests := []struct {
		name    string
		args    []string
		want    int
		wantErr string
	}{
		{"unknown command", []string{"bogus"}, oerrors.ExitCodeUsage, `unknown command "bogus" for "oras"`},
		{"unknown command with help", []string{"bogus", "--help"}, oerrors.ExitCodeUsage, `unknown command "bogus" for "oras"`},
		{"unknown command with suggestion", []string{"pussh"}, oerrors.ExitCodeUsage, `unknown command "pussh" for "oras"`},
		{"unknown subcommand", []string{"repo", "bogus"}, oerrors.ExitCodeUsage, `unknown command "bogus" for "oras repo"`},
		{"flag error", []string{"push", "--no-such-flag"}, oerrors.ExitCodeUsage, "unknown flag: --no-such-flag"},
		{"help for unknown topic", []string{"help", "pussh"}, oerrors.ExitCodeOK, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cmd := root.New()
			var out, errOut bytes.Buffer
			cmd.SetOut(&out)
			cmd.SetErr(&errOut)
			cmd.SetArgs(tt.args)
			err := cmd.Execute()
			if got := exitCode(cmd, tt.args, err); got != tt.want {
				t.Errorf("exitCode(%v) = %d, want %d (err = %v)", tt.args, got, tt.want, err)
			}
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Errorf("Execute() error = %v, want it to contain %q", err, tt.wantErr)
				}
			}
		})
	}
}

func TestUnknownCommandWithHelp(t *testing.T) {
	cmd := root.New()
	var out, errOut bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetErr(&errOut)
	cmd.SetArgs([]string{"bogus", "--help"})

	err := cmd.Execute()
	if err == nil {
		t.Fatal("Execute() error = nil, want an unknown command error")
	}
	if !strings.Contains(err.Error(), `unknown command "bogus" for "oras"`) {
		t.Errorf("Execute() error = %v, want an unknown command error", err)
	}
	if strings.Contains(out.String(), "Available Commands:") {
		t.Errorf("stdout = %q, want no root help for an unknown command", out.String())
	}
	if got := exitCode(cmd, []string{"bogus", "--help"}, err); got != oerrors.ExitCodeUsage {
		t.Errorf("exitCode() = %d, want %d", got, oerrors.ExitCodeUsage)
	}
}
