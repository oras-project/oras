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
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"

	"github.com/opencontainers/go-digest"
)

func TestOpenPartial_keepsLinkAndMode(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "target")
	if err := os.WriteFile(target, []byte("old"), 0600); err != nil {
		t.Fatal(err)
	}
	// Windows does not keep the permission bits, so compare with the actual mode
	original, err := os.Stat(target)
	if err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "link")
	if err := os.Symlink(target, link); err != nil {
		t.Skipf("cannot create symbolic links: %v", err)
	}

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
	if got, err := os.ReadFile(target); err != nil || string(got) != "new" {
		t.Fatalf("target = %q, %v, want %q", got, err, "new")
	}
	if info, err := os.Lstat(link); err != nil || info.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("link was replaced: %v, %v", info, err)
	}
	info, err := os.Stat(target)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode() != original.Mode() {
		t.Fatalf("target mode = %v, want %v", info.Mode(), original.Mode())
	}
}

func TestOpenPartial_longName(t *testing.T) {
	// 255 bytes is the usual limit of a file name
	for _, length := range []int{234, 235, 255} {
		t.Run(strconv.Itoa(length), func(t *testing.T) {
			path := filepath.Join(t.TempDir(), strings.Repeat("a", length))
			p, err := OpenPartial(path, digest.FromString("new"))
			if err != nil {
				t.Fatal(err)
			}
			if _, err := p.WriteString("new"); err != nil {
				t.Fatal(err)
			}
			if err := p.Commit(); err != nil {
				t.Fatal(err)
			}
			if got, err := os.ReadFile(path); err != nil || string(got) != "new" {
				t.Fatalf("output = %q, %v, want %q", got, err, "new")
			}
		})
	}
}

func Test_partialPath(t *testing.T) {
	dir := t.TempDir()
	dgst := digest.FromString("blob")
	path := partialPath(filepath.Join(dir, "out"), dgst)
	if filepath.Dir(path) != dir {
		t.Errorf("partialPath() = %s, want it in %s", path, dir)
	}
	if again := partialPath(filepath.Join(dir, "out"), dgst); again != path {
		t.Errorf("partialPath() = %s, then %s, want the same path", path, again)
	}
	if other := partialPath(filepath.Join(dir, "other"), dgst); other == path {
		t.Error("partialPath() is the same for different output files")
	}
	if other := partialPath(filepath.Join(dir, "out"), digest.FromString("other")); other == path {
		t.Error("partialPath() is the same for different blobs")
	}
}

func Test_openPartialFile_link(t *testing.T) {
	dir := t.TempDir()
	victim := filepath.Join(dir, "victim")
	if err := os.WriteFile(victim, []byte("victim"), 0600); err != nil {
		t.Fatal(err)
	}
	missing := filepath.Join(dir, "missing")
	for name, target := range map[string]string{"existing target": victim, "dangling": missing} {
		t.Run(name, func(t *testing.T) {
			link := filepath.Join(t.TempDir(), "link")
			if err := os.Symlink(target, link); err != nil {
				t.Skipf("cannot create symbolic links: %v", err)
			}
			if file, err := openPartialFile(link, link); err == nil {
				_ = file.Close()
				t.Error("openPartialFile() followed a symbolic link")
			}
		})
	}
	if _, err := os.Lstat(missing); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("target of the dangling link was created: %v", err)
	}
}

func TestPartialFile_Commit_replaced(t *testing.T) {
	tests := []struct {
		name    string
		replace func(name, other string) error
	}{
		{name: "another file", replace: func(name, other string) error { return os.Rename(other, name) }},
		{name: "symbolic link", replace: func(name, other string) error { return os.Symlink(other, name) }},
		{name: "removed", replace: func(string, string) error { return nil }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			out := filepath.Join(dir, "out")
			other := filepath.Join(dir, "other")
			for path, data := range map[string]string{out: "original", other: "unverified"} {
				if err := os.WriteFile(path, []byte(data), 0600); err != nil {
					t.Fatal(err)
				}
			}
			p, err := OpenPartial(out, digest.FromString("new"))
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = p.Close() }()
			// moving an open file away can fail on Windows
			if err := os.Rename(p.Name(), filepath.Join(dir, "moved")); err != nil {
				t.Skipf("cannot move the open partial file: %v", err)
			}
			if err := tt.replace(p.Name(), other); err != nil {
				t.Skipf("cannot replace the partial file: %v", err)
			}
			if err := p.Commit(); err == nil {
				t.Error("Commit() succeeded with a replaced partial file")
			}
			if got, err := os.ReadFile(out); err != nil || string(got) != "original" {
				t.Errorf("output = %q, %v, want it unchanged", got, err)
			}
		})
	}
}

func TestOpenPartial_rejected(t *testing.T) {
	dir := t.TempDir()
	dgst := digest.FromString("new")
	if _, err := OpenPartial(filepath.Join(dir, "out"), "invalid"); err == nil {
		t.Error("OpenPartial() accepted an invalid digest")
	}
	if _, err := OpenPartial(dir, dgst); err == nil {
		t.Error("OpenPartial() accepted a directory")
	}

	// a link planted at the partial file name is not followed
	victim := filepath.Join(dir, "victim")
	if err := os.WriteFile(victim, []byte("victim"), 0600); err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(dir, "out")
	if err := os.Symlink(victim, partialPath(out, dgst)); err != nil {
		t.Skipf("cannot create symbolic links: %v", err)
	}
	if _, err := OpenPartial(out, dgst); err == nil {
		t.Error("OpenPartial() followed a symbolic link")
	}
}

func TestOpenPartial_inUse(t *testing.T) {
	path := filepath.Join(t.TempDir(), "out")
	dgst := digest.FromString("new")
	first, err := OpenPartial(path, dgst)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = first.Close() }()
	if _, err := first.WriteString("ne"); err != nil {
		t.Fatal(err)
	}
	if p, err := OpenPartial(path, dgst); !errors.Is(err, ErrPartialInUse) {
		if err == nil {
			_ = p.Close()
		}
		t.Fatalf("OpenPartial() error = %v, want %v", err, ErrPartialInUse)
	}
	// other programs can still read the content
	if got, err := os.ReadFile(first.Name()); err != nil || string(got) != "ne" {
		t.Fatalf("partial file = %q, %v, want %q", got, err, "ne")
	}
	// a different blob does not share the partial file
	other, err := OpenPartial(path, digest.FromString("other"))
	if err != nil {
		t.Fatal(err)
	}
	if err := other.Discard(); err != nil {
		t.Fatal(err)
	}

	// closing releases the lock and keeps the content
	if err := first.Close(); err != nil {
		t.Fatal(err)
	}
	second, err := OpenPartial(path, dgst)
	if err != nil {
		t.Fatal(err)
	}
	if second.Size() != 2 {
		t.Errorf("Size() = %d, want 2", second.Size())
	}
	if err := second.Discard(); err != nil {
		t.Fatal(err)
	}
}

// A run can open the partial file right before another run moves it to the
// output path. It must not use that file, which is no longer a partial file.
func Test_lockPartialFile_moved(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("an open file cannot be moved on Windows")
	}
	path := filepath.Join(t.TempDir(), "out")
	first, err := OpenPartial(path, digest.FromString("new"))
	if err != nil {
		t.Fatal(err)
	}
	late, err := os.OpenFile(first.Name(), os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = late.Close() }()
	if err := lockPartialFile(late, first.Name()); !errors.Is(err, ErrPartialInUse) {
		t.Fatalf("lockPartialFile() error = %v before the commit, want %v", err, ErrPartialInUse)
	}
	if err := first.Commit(); err != nil {
		t.Fatal(err)
	}
	if err := lockPartialFile(late, first.Name()); !errors.Is(err, errPartialMoved) {
		t.Fatalf("lockPartialFile() error = %v after the commit, want %v", err, errPartialMoved)
	}
	// nor if a third run has started a new partial file since
	third, err := OpenPartial(path, digest.FromString("new"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = third.Close() }()
	if err := lockPartialFile(late, first.Name()); !errors.Is(err, errPartialMoved) {
		t.Fatalf("lockPartialFile() error = %v with a new partial file, want %v", err, errPartialMoved)
	}
}

func TestOpenPartial_errorReportsOutputPath(t *testing.T) {
	path := filepath.Join(t.TempDir(), "missing", "out")
	_, err := OpenPartial(path, digest.FromString("new"))
	var pathErr *fs.PathError
	if !errors.As(err, &pathErr) || !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("OpenPartial() error = %v, want a path error for a missing directory", err)
	}
	if pathErr.Path != path {
		t.Errorf("OpenPartial() error path = %s, want %s", pathErr.Path, path)
	}
}
