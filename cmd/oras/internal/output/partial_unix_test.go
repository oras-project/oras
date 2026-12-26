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
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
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

func TestOpenPartial_danglingSymlink(t *testing.T) {
	tests := []struct {
		name  string
		links [][2]string // target and name of each link
		want  string
	}{
		{name: "relative", links: [][2]string{{"missing", "link"}}, want: "missing"},
		{name: "chain", links: [][2]string{{"sub/next", "link"}, {"missing", "sub/next"}}, want: "sub/missing"},
		{name: "parent of a linked directory", links: [][2]string{{"sub/deep", "dir"}, {"dir/../missing", "link"}}, want: "sub/missing"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			if err := os.MkdirAll(filepath.Join(dir, "sub", "deep"), 0777); err != nil {
				t.Fatal(err)
			}
			for _, l := range tt.links {
				if err := os.Symlink(l[0], filepath.Join(dir, l[1])); err != nil {
					t.Fatal(err)
				}
			}
			link := filepath.Join(dir, "link")
			p, err := OpenPartial(link, digest.FromString("new"))
			if err != nil {
				t.Fatal(err)
			}
			if _, err := p.WriteString("new"); err != nil {
				t.Fatal(err)
			}
			if err := p.Commit(); err != nil {
				t.Fatal(err)
			}
			if got, err := os.ReadFile(filepath.Join(dir, tt.want)); err != nil || string(got) != "new" {
				t.Errorf("target = %q, %v, want %q", got, err, "new")
			}
			if info, err := os.Lstat(link); err != nil || info.Mode()&os.ModeSymlink == 0 {
				t.Errorf("link was replaced: %v, %v", info, err)
			}
		})
	}
}

func TestOpenPartial_danglingSymlinkRejected(t *testing.T) {
	for name, target := range map[string]string{
		"missing directory": "missing/file",
		"trailing slash":    "missing/",
		"loop":              "link",
	} {
		t.Run(name, func(t *testing.T) {
			link := filepath.Join(t.TempDir(), "link")
			if err := os.Symlink(target, link); err != nil {
				t.Fatal(err)
			}
			if p, err := OpenPartial(link, digest.FromString("new")); err == nil {
				_ = p.Close()
				t.Error("OpenPartial() error = nil, want an error")
			}
		})
	}
}

func TestOpenPartial_hardLink(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "out")
	dgst := digest.FromString("new")
	other := filepath.Join(dir, "other")
	if err := os.WriteFile(other, []byte("other"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(other, partialPath(path, dgst)); err != nil {
		t.Skipf("cannot create hard links: %v", err)
	}
	if p, err := OpenPartial(path, dgst); err == nil {
		_ = p.Close()
		t.Fatal("OpenPartial() used a hard link to another file")
	} else if !strings.Contains(err.Error(), "hard link") {
		t.Fatalf("OpenPartial() error = %v, want it to mention the hard link", err)
	}
	if got, err := os.ReadFile(other); err != nil || string(got) != "other" {
		t.Fatalf("other file = %q, %v, want it unchanged", got, err)
	}
}

func Test_checkOwner(t *testing.T) {
	path := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(path, nil, 0600); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := checkOwner(info, os.Geteuid()); err != nil {
		t.Errorf("checkOwner() error = %v for the owner", err)
	}
	if err := checkOwner(info, os.Geteuid()+1); err == nil {
		t.Error("checkOwner() accepted the file of another user")
	}
}

func TestOpenPartial_parentOfLink(t *testing.T) {
	for _, exists := range []bool{false, true} {
		t.Run(fmt.Sprintf("exists=%v", exists), func(t *testing.T) {
			dir := t.TempDir()
			if err := os.MkdirAll(filepath.Join(dir, "real", "sub"), 0700); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(filepath.Join("real", "sub"), filepath.Join(dir, "link")); err != nil {
				t.Fatal(err)
			}
			want := filepath.Join(dir, "real", "out")
			if exists {
				if err := os.WriteFile(want, []byte("old"), 0600); err != nil {
					t.Fatal(err)
				}
			}

			// refers to real/out, while filepath.Join would return out
			p, err := OpenPartial(dir+"/link/../out", digest.FromString("new"))
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = p.Close() }()
			if _, err := os.Stat(filepath.Join(dir, "real", filepath.Base(p.Name()))); err != nil {
				t.Fatalf("partial file %s is not next to the output file: %v", p.Name(), err)
			}
			if _, err := p.WriteString("new"); err != nil {
				t.Fatal(err)
			}
			if err := p.Commit(); err != nil {
				t.Fatal(err)
			}
			if got, err := os.ReadFile(want); err != nil || string(got) != "new" {
				t.Fatalf("output = %q, %v, want %q", got, err, "new")
			}
		})
	}
}

func TestOpenPartial_parentOfMissing(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)
	path := "missing/../out"
	_, err := OpenPartial(path, digest.FromString("new"))
	var pathErr *fs.PathError
	if !errors.As(err, &pathErr) || !errors.Is(err, fs.ErrNotExist) || pathErr.Path != path {
		t.Fatalf("OpenPartial() error = %v, want %s not to exist", err, path)
	}
	if entries, err := os.ReadDir(dir); err != nil || len(entries) != 0 {
		t.Fatalf("directory has %v, %v, want it empty", entries, err)
	}
}
