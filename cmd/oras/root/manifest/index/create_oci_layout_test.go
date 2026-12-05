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

package index

import (
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func Test_createCmd_doesNotCreateOCILayout(t *testing.T) {
	tests := []struct {
		name string
		args []string
	}{
		{
			name: "oci layout",
			args: []string{"--oci-layout", "layout:v1", "v2"},
		},
		{
			name: "oci layout path",
			args: []string{"--oci-layout-path", "layout", "v1", "v2"},
		},
		{
			name: "output to stdout",
			args: []string{"--oci-layout", "layout:v1", "v2", "--output", "-"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name+"/missing path", func(t *testing.T) {
			t.Chdir(t.TempDir())

			err := runCreate(tt.args)
			if !errors.Is(err, fs.ErrNotExist) {
				t.Errorf("createCmd() error = %v, want error wrapping fs.ErrNotExist", err)
			}
			if _, err := os.Stat("layout"); !errors.Is(err, fs.ErrNotExist) {
				t.Errorf("os.Stat(%q) error = %v, want fs.ErrNotExist", "layout", err)
			}
		})
		t.Run(tt.name+"/non-layout directory", func(t *testing.T) {
			t.Chdir(t.TempDir())
			if err := os.Mkdir("layout", 0700); err != nil {
				t.Fatalf("os.Mkdir() error = %v", err)
			}
			if err := os.WriteFile(filepath.Join("layout", "README.md"), []byte("hi"), 0600); err != nil {
				t.Fatalf("os.WriteFile() error = %v", err)
			}

			err := runCreate(tt.args)
			if err == nil || !strings.Contains(err.Error(), "not an OCI image layout") {
				t.Errorf("createCmd() error = %v, want invalid OCI layout error", err)
			}
			for _, name := range []string{"oci-layout", "index.json", "blobs"} {
				if _, err := os.Stat(filepath.Join("layout", name)); !errors.Is(err, fs.ErrNotExist) {
					t.Errorf("os.Stat(%q) error = %v, want fs.ErrNotExist", name, err)
				}
			}
		})
	}
}

func Test_createCmd_noSourcesCreatesOCILayout(t *testing.T) {
	tests := []struct {
		name string
		args []string
	}{
		{
			name: "oci layout",
			args: []string{"--oci-layout", "layout:v1"},
		},
		{
			name: "oci layout path",
			args: []string{"--oci-layout-path", "layout", "v1"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Chdir(t.TempDir())

			if err := runCreate(tt.args); err != nil {
				t.Fatalf("createCmd() error = %v", err)
			}
			for _, name := range []string{"oci-layout", "index.json", "blobs"} {
				if _, err := os.Stat(filepath.Join("layout", name)); err != nil {
					t.Errorf("os.Stat(%q) error = %v, want the file to exist", name, err)
				}
			}
		})
	}
}

func runCreate(args []string) error {
	cmd := createCmd()
	cmd.SetOut(io.Discard)
	cmd.SetErr(io.Discard)
	cmd.SetArgs(args)
	return cmd.Execute()
}
