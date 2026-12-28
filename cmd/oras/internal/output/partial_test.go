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
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/opencontainers/go-digest"
	"oras.land/oras/internal/testutils"
)

func TestOpenPartial_location(t *testing.T) {
	cacheDir := testutils.SetUserCacheDir(t)
	dgst := digest.FromString("new")
	p, err := OpenPartial(dgst)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = p.Close() }()
	want := filepath.Join(cacheDir, "oras", "partial", "sha256-"+dgst.Encoded()+".partial")
	if p.Name() != want {
		t.Errorf("partial file = %s, want %s", p.Name(), want)
	}
	if runtime.GOOS != "windows" {
		info, err := os.Stat(filepath.Dir(want))
		if err != nil {
			t.Fatal(err)
		}
		if perm := info.Mode().Perm(); perm != 0700 {
			t.Errorf("partial directory mode = %v, want %v", perm, fs.FileMode(0700))
		}
	}
}

func TestOpenPartial_envDir(t *testing.T) {
	testutils.SetUserCacheDir(t)
	dir := filepath.Join(t.TempDir(), "volume", "partial")
	t.Setenv(PartialDirEnv, dir)
	dgst := digest.FromString("new")
	p, err := OpenPartial(dgst)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = p.Close() }()
	if want := filepath.Join(dir, "sha256-"+dgst.Encoded()+".partial"); p.Name() != want {
		t.Errorf("partial file = %s, want %s", p.Name(), want)
	}
}

func TestPartialDir_relativeEnv(t *testing.T) {
	t.Setenv(PartialDirEnv, "partial")
	if dir, err := PartialDir(); !errors.Is(err, ErrPartialDirUnusable) {
		t.Fatalf("PartialDir() = %s, %v, want %v", dir, err, ErrPartialDirUnusable)
	}
}

func TestPartialDir_noCacheDir(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("the user cache directory depends on other variables on " + runtime.GOOS)
	}
	t.Setenv(PartialDirEnv, "")
	t.Setenv("XDG_CACHE_HOME", "")
	t.Setenv("HOME", "")
	if _, err := PartialDir(); !errors.Is(err, ErrPartialDirUnusable) {
		t.Fatalf("PartialDir() error = %v, want %v", err, ErrPartialDirUnusable)
	}
}

func TestOpenPartial_prunesOld(t *testing.T) {
	cacheDir := testutils.SetUserCacheDir(t)
	dir := filepath.Join(cacheDir, "oras", "partial")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-PartialMaxAge - time.Hour)
	create := func(name string, mtime time.Time) string {
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte("x"), 0600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(path, mtime, mtime); err != nil {
			t.Fatal(err)
		}
		return path
	}
	name := func(content string) string {
		d := digest.FromString(content)
		return partialName(d)
	}
	// a run is still using an old partial file
	inUse, err := OpenPartial(digest.FromString("in use"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = inUse.Close() }()
	if err := os.Chtimes(inUse.Name(), old, old); err != nil {
		t.Fatal(err)
	}
	stale := create(name("stale"), old)
	fresh := create(name("fresh"), time.Now())
	other := create("notes.txt", old)
	resumed := create(name("resumed"), old)
	// a finished blob saved under its digest in the same directory
	finishedDigest := digest.FromString("finished")
	finished := create(finishedDigest.Algorithm().String()+"-"+finishedDigest.Encoded(), old)

	p, err := OpenPartial(digest.FromString("resumed"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = p.Close() }()
	if p.Size() != 1 {
		t.Errorf("Size() = %d, want the old partial file of the blob to be resumed", p.Size())
	}
	if _, err := os.Stat(stale); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("stale partial file was kept: %v", err)
	}
	for _, path := range []string{fresh, other, resumed, finished, inUse.Name()} {
		if _, err := os.Stat(path); err != nil {
			t.Errorf("%s was removed: %v", filepath.Base(path), err)
		}
	}
}

func TestOpenPartial_invalidDigest(t *testing.T) {
	testutils.SetUserCacheDir(t)
	if p, err := OpenPartial("invalid"); err == nil {
		_ = p.Close()
		t.Error("OpenPartial() accepted an invalid digest")
	}
}

func TestPartialFile_Commit(t *testing.T) {
	testutils.SetUserCacheDir(t)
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

	p, err := OpenPartial(digest.FromString("new"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := p.WriteString("new"); err != nil {
		t.Fatal(err)
	}
	if err := p.Commit(context.Background(), link); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(p.Name()); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("partial file was not removed: %v", err)
	}
	// the output is written as by WriteFile: the link and the mode are kept
	if got, err := os.ReadFile(target); err != nil || string(got) != "new" {
		t.Fatalf("target = %q, %v, want %q", got, err, "new")
	}
	if info, err := os.Lstat(link); err != nil || info.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("link was replaced: %v, %v", info, err)
	}
	if info, err := os.Stat(target); err != nil || info.Mode() != original.Mode() {
		t.Fatalf("target mode = %v, %v, want %v", info.Mode(), err, original.Mode())
	}
}

func TestPartialFile_Commit_failed(t *testing.T) {
	testutils.SetUserCacheDir(t)
	p, err := OpenPartial(digest.FromString("new"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = p.Close() }()
	if _, err := p.WriteString("new"); err != nil {
		t.Fatal(err)
	}
	if err := p.Commit(context.Background(), filepath.Join(t.TempDir(), "missing", "out")); err == nil {
		t.Fatal("Commit() succeeded with a missing output directory")
	}
	// the content is kept for the next run
	if got, err := os.ReadFile(p.Name()); err != nil || string(got) != "new" {
		t.Fatalf("partial file = %q, %v, want %q", got, err, "new")
	}
}

// Committing to the partial file itself would replace it with the output and
// then remove the output.
func TestPartialFile_Commit_toPartial(t *testing.T) {
	testutils.SetUserCacheDir(t)
	p, err := OpenPartial(digest.FromString("new"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = p.Close() }()
	if _, err := p.WriteString("new"); err != nil {
		t.Fatal(err)
	}
	if err := p.Commit(context.Background(), p.Name()); err == nil {
		t.Fatal("Commit() succeeded with the partial file as output")
	}
	if got, err := os.ReadFile(p.Name()); err != nil || string(got) != "new" {
		t.Fatalf("partial file = %q, %v, want %q", got, err, "new")
	}
}

func TestPartialFile_Commit_cancelled(t *testing.T) {
	testutils.SetUserCacheDir(t)
	p, err := OpenPartial(digest.FromString("new"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = p.Close() }()
	if _, err := p.WriteString("new"); err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(t.TempDir(), "out")
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := p.Commit(ctx, out); !errors.Is(err, context.Canceled) {
		t.Fatalf("Commit() error = %v, want %v", err, context.Canceled)
	}
	if _, err := os.Stat(out); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("output was written: %v", err)
	}
	if got, err := os.ReadFile(p.Name()); err != nil || string(got) != "new" {
		t.Fatalf("partial file = %q, %v, want %q", got, err, "new")
	}
}

func TestOpenPartial_inUse(t *testing.T) {
	testutils.SetUserCacheDir(t)
	dgst := digest.FromString("new")
	first, err := OpenPartial(dgst)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = first.Close() }()
	if _, err := first.WriteString("ne"); err != nil {
		t.Fatal(err)
	}
	if p, err := OpenPartial(dgst); !errors.Is(err, ErrPartialInUse) {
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
	other, err := OpenPartial(digest.FromString("other"))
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
	second, err := OpenPartial(dgst)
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

// A run can open the partial file right before another run removes it after
// committing. It must not use that file, which is no longer the partial file.
func Test_lockPartialFile_removed(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("an open file cannot be removed on Windows")
	}
	testutils.SetUserCacheDir(t)
	first, err := OpenPartial(digest.FromString("new"))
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
	if err := first.Commit(context.Background(), filepath.Join(t.TempDir(), "out")); err != nil {
		t.Fatal(err)
	}
	if err := lockPartialFile(late, first.Name()); !errors.Is(err, errPartialMoved) {
		t.Fatalf("lockPartialFile() error = %v after the commit, want %v", err, errPartialMoved)
	}
	// nor if a third run has started a new partial file since
	third, err := OpenPartial(digest.FromString("new"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = third.Close() }()
	if err := lockPartialFile(late, first.Name()); !errors.Is(err, errPartialMoved) {
		t.Fatalf("lockPartialFile() error = %v with a new partial file, want %v", err, errPartialMoved)
	}
}
