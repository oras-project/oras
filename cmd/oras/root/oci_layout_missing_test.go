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
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/spf13/cobra"
)

func Test_ociLayoutCommands_doNotCreateLayout(t *testing.T) {
	tests := []struct {
		name string
		cmd  func() *cobra.Command
		args []string
	}{
		{
			name: "tag",
			cmd:  tagCmd,
			args: []string{"--oci-layout", "layout:v1", "v2"},
		},
		{
			name: "tag with layout path",
			cmd:  tagCmd,
			args: []string{"--oci-layout-path", "layout", "v1", "v2"},
		},
		{
			name: "attach",
			cmd:  attachCmd,
			args: []string{"--oci-layout", "--artifact-type", "doc/example", "layout:v1", "hi.txt"},
		},
		{
			name: "attach with layout path",
			cmd:  attachCmd,
			args: []string{"--oci-layout-path", "layout", "--artifact-type", "doc/example", "v1", "hi.txt"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name+"/missing path", func(t *testing.T) {
			t.Chdir(t.TempDir())
			writeOCILayoutTestFile(t, "hi.txt")

			err := runOCILayoutCommand(tt.cmd(), tt.args)
			if !errors.Is(err, fs.ErrNotExist) {
				t.Errorf("%s error = %v, want error wrapping fs.ErrNotExist", tt.name, err)
			}
			if _, err := os.Stat("layout"); !errors.Is(err, fs.ErrNotExist) {
				t.Errorf("os.Stat(%q) error = %v, want fs.ErrNotExist", "layout", err)
			}
		})
		t.Run(tt.name+"/non-layout directory", func(t *testing.T) {
			t.Chdir(t.TempDir())
			writeOCILayoutTestFile(t, "hi.txt")
			if err := os.Mkdir("layout", 0700); err != nil {
				t.Fatalf("os.Mkdir() error = %v", err)
			}
			writeOCILayoutTestFile(t, filepath.Join("layout", "README.md"))

			err := runOCILayoutCommand(tt.cmd(), tt.args)
			if err == nil || !strings.Contains(err.Error(), "not an OCI image layout") {
				t.Errorf("%s error = %v, want invalid OCI layout error", tt.name, err)
			}
			for _, name := range []string{"oci-layout", "index.json", "blobs"} {
				if _, err := os.Stat(filepath.Join("layout", name)); !errors.Is(err, fs.ErrNotExist) {
					t.Errorf("os.Stat(%q) error = %v, want fs.ErrNotExist", name, err)
				}
			}
		})
	}
}

func runOCILayoutCommand(cmd *cobra.Command, args []string) error {
	cmd.SetOut(io.Discard)
	cmd.SetErr(io.Discard)
	cmd.SetArgs(args)
	return cmd.Execute()
}

func writeOCILayoutTestFile(t *testing.T, path string) {
	t.Helper()
	if err := os.WriteFile(path, []byte("hi"), 0600); err != nil {
		t.Fatalf("os.WriteFile() error = %v", err)
	}
}
