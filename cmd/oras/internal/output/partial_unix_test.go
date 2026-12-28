//go:build unix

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
	"os"
	"path/filepath"
	"testing"

	"github.com/opencontainers/go-digest"
	"oras.land/oras/internal/testutils"
)

// Another user who can write to the partial directory, e.g. since the user
// cache directory is shared, must not be able to redirect a download.
func TestOpenPartial_sharedDir(t *testing.T) {
	cacheDir := testutils.SetUserCacheDir(t)
	dir := filepath.Join(cacheDir, "oras", "partial")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, 0777); err != nil {
		t.Fatal(err)
	}
	victim := filepath.Join(t.TempDir(), "victim")
	if err := os.WriteFile(victim, []byte("victim"), 0600); err != nil {
		t.Fatal(err)
	}
	dgst := digest.FromString("new")
	if err := os.Symlink(victim, filepath.Join(dir, "sha256-"+dgst.Encoded()+".partial")); err != nil {
		t.Fatal(err)
	}
	if p, err := OpenPartial(dgst); err == nil {
		_ = p.Close()
		t.Fatal("OpenPartial() used a directory writable by other users")
	}
	if got, err := os.ReadFile(victim); err != nil || string(got) != "victim" {
		t.Fatalf("victim = %q, %v, want it unchanged", got, err)
	}
}

// A symbolic link to another directory is not followed out of the partial
// directory, even if the directory itself is private.
func TestOpenPartial_linkOutOfDir(t *testing.T) {
	cacheDir := testutils.SetUserCacheDir(t)
	dir := filepath.Join(cacheDir, "oras", "partial")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	victim := filepath.Join(t.TempDir(), "victim")
	if err := os.WriteFile(victim, []byte("victim"), 0600); err != nil {
		t.Fatal(err)
	}
	dgst := digest.FromString("new")
	if err := os.Symlink(victim, filepath.Join(dir, "sha256-"+dgst.Encoded()+".partial")); err != nil {
		t.Fatal(err)
	}
	if p, err := OpenPartial(dgst); err == nil {
		_ = p.Close()
		t.Fatal("OpenPartial() followed a symbolic link out of the partial directory")
	}
}

func Test_checkPrivateDir(t *testing.T) {
	dir := t.TempDir()
	if err := os.Chmod(dir, 0700); err != nil {
		t.Fatal(err)
	}
	stat := func() os.FileInfo {
		info, err := os.Stat(dir)
		if err != nil {
			t.Fatal(err)
		}
		return info
	}
	if err := checkPrivateDir(stat(), os.Geteuid()); err != nil {
		t.Errorf("checkPrivateDir() error = %v for a private directory", err)
	}
	if err := checkPrivateDir(stat(), os.Geteuid()+1); err == nil {
		t.Error("checkPrivateDir() accepted the directory of another user")
	}
	for _, mode := range []os.FileMode{0720, 0702} {
		if err := os.Chmod(dir, mode); err != nil {
			t.Fatal(err)
		}
		if err := checkPrivateDir(stat(), os.Geteuid()); !errors.Is(err, ErrPartialDirShared) {
			t.Errorf("checkPrivateDir() error = %v for mode %v, want %v", err, mode, ErrPartialDirShared)
		}
	}
	file := filepath.Join(dir, "file")
	if err := os.WriteFile(file, nil, 0600); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(file)
	if err != nil {
		t.Fatal(err)
	}
	if err := checkPrivateDir(info, os.Geteuid()); err == nil {
		t.Error("checkPrivateDir() accepted a file")
	}
}

// Errors that a different directory would avoid are reported as
// ErrPartialDirUnusable, so that the user is told to choose one.
func TestOpenPartial_dirUnusable(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("permissions do not apply to root")
	}
	for name, mode := range map[string]os.FileMode{
		"unreadable": 0000, // cannot be opened
		"read-only":  0500, // the partial file cannot be created
	} {
		t.Run(name, func(t *testing.T) {
			dir := filepath.Join(t.TempDir(), "partial")
			if err := os.Mkdir(dir, 0700); err != nil {
				t.Fatal(err)
			}
			if err := os.Chmod(dir, mode); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = os.Chmod(dir, 0700) })
			t.Setenv(PartialDirEnv, dir)
			p, err := OpenPartial(digest.FromString("new"))
			if err == nil {
				_ = p.Close()
			}
			if !errors.Is(err, ErrPartialDirUnusable) {
				t.Fatalf("OpenPartial() error = %v, want %v", err, ErrPartialDirUnusable)
			}
		})
	}
}
