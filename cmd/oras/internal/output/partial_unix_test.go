//go:build !windows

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

package output

import (
	"io/fs"
	"os"
	"path/filepath"
	"testing"

	"github.com/opencontainers/go-digest"
)

func TestOpenPartial_mode(t *testing.T) {
	tests := []struct {
		name    string
		output  fs.FileMode
		partial fs.FileMode
	}{
		{name: "read-only", output: 0444, partial: 0644},
		{name: "private", output: 0600, partial: 0600},
		{name: "private read-only", output: 0400, partial: 0600},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "out")
			if err := os.WriteFile(path, []byte("old"), 0600); err != nil {
				t.Fatal(err)
			}
			if err := os.Chmod(path, tt.output); err != nil {
				t.Fatal(err)
			}
			dgst := digest.FromString("new")

			// interrupted after the first byte
			p, err := OpenPartial(path, dgst)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := p.WriteString("n"); err != nil {
				t.Fatal(err)
			}
			info, err := p.Stat()
			if err != nil {
				t.Fatal(err)
			}
			if got := info.Mode().Perm(); got != tt.partial {
				t.Errorf("partial file mode = %v, want %v", got, tt.partial)
			}
			if err := p.Close(); err != nil {
				t.Fatal(err)
			}

			p, err = OpenPartial(path, dgst)
			if err != nil {
				t.Fatalf("cannot reopen the partial file: %v", err)
			}
			if p.Size() != 1 {
				t.Errorf("Size() = %d, want 1", p.Size())
			}
			if _, err := p.WriteAt([]byte("ew"), p.Size()); err != nil {
				t.Fatal(err)
			}
			if err := p.Commit(); err != nil {
				t.Fatal(err)
			}
			if got, err := os.ReadFile(path); err != nil || string(got) != "new" {
				t.Errorf("output = %q, %v, want %q", got, err, "new")
			}
			info, err = os.Stat(path)
			if err != nil {
				t.Fatal(err)
			}
			if got := info.Mode().Perm(); got != tt.output {
				t.Errorf("output mode = %v, want %v", got, tt.output)
			}
		})
	}
}
