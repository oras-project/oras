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
	"os"
	"path/filepath"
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
