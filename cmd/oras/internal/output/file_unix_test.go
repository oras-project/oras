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
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"syscall"
	"testing"
)

func TestWriteFile_newFileHonorsUmask(t *testing.T) {
	// not parallel: umask is process wide
	old := syscall.Umask(0077)
	defer syscall.Umask(old)

	dir := t.TempDir()
	path := filepath.Join(dir, "out.json")
	if err := WriteFile(path, writeString("x")); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if got := info.Mode().Perm(); got != 0600 {
		t.Errorf("mode = %o, want 600", got)
	}
}

func TestWriteFile_symlinkIsKept(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "target.json")
	link := filepath.Join(dir, "link.json")
	if err := os.WriteFile(target, []byte("old"), 0640); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(target, 0640); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("target.json", link); err != nil {
		t.Fatal(err)
	}
	if err := WriteFile(link, writeString("new")); err != nil {
		t.Fatal(err)
	}
	info, err := os.Lstat(link)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode()&os.ModeSymlink == 0 {
		t.Error("symlink was replaced by a regular file")
	}
	if got := readFile(t, target); got != "new" {
		t.Errorf("target content = %q", got)
	}
	tinfo, err := os.Stat(target)
	if err != nil {
		t.Fatal(err)
	}
	if got := tinfo.Mode().Perm(); got != 0640 {
		t.Errorf("target mode = %o, want 640", got)
	}
	assertNoTempFiles(t, dir, 2)
}

func TestWriteFile_fifo(t *testing.T) {
	dir := t.TempDir()
	fifo := filepath.Join(dir, "fifo")
	if err := syscall.Mkfifo(fifo, 0600); err != nil {
		t.Skipf("cannot create FIFO: %v", err)
	}

	got := make(chan string, 1)
	go func() {
		// opening for read unblocks the writer's open
		f, err := os.Open(fifo)
		if err != nil {
			got <- "open error: " + err.Error()
			return
		}
		defer f.Close()
		b, _ := io.ReadAll(f)
		got <- string(b)
	}()

	if err := WriteFile(fifo, writeString("through fifo")); err != nil {
		t.Fatal(err)
	}
	if s := <-got; s != "through fifo" {
		t.Errorf("fifo received %q", s)
	}
	info, err := os.Lstat(fifo)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode()&os.ModeNamedPipe == 0 {
		t.Error("FIFO was replaced")
	}
	assertNoTempFiles(t, dir, 1)
}

func TestWriteFile_charDevice(t *testing.T) {
	if _, err := os.Stat("/dev/null"); err != nil {
		t.Skip("/dev/null not available")
	}
	if err := WriteFile("/dev/null", writeString("discarded")); err != nil {
		t.Fatal(err)
	}
	if info, err := os.Stat("/dev/null"); err != nil || info.Mode().IsRegular() {
		t.Errorf("/dev/null was damaged: %v, %v", info, err)
	}
}

func TestWriteFile_symlinkFailureKeepsTarget(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "target.json")
	link := filepath.Join(dir, "link.json")
	if err := os.WriteFile(target, []byte("original"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("target.json", link); err != nil {
		t.Fatal(err)
	}
	wantErr := errors.New("digest mismatch")
	err := WriteFile(link, func(w io.Writer) error {
		_, _ = io.WriteString(w, "partial")
		return wantErr
	})
	if !errors.Is(err, wantErr) {
		t.Fatalf("error = %v, want %v", err, wantErr)
	}
	if got := readFile(t, target); got != "original" {
		t.Errorf("target content = %q, want original", got)
	}
	assertNoTempFiles(t, dir, 2)
}

func TestWriteFile_danglingSymlink(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "target.json")
	link := filepath.Join(dir, "link.json")
	if err := os.Symlink("target.json", link); err != nil {
		t.Fatal(err)
	}
	if err := WriteFile(link, writeString("new")); err != nil {
		t.Fatal(err)
	}
	if got := readFile(t, target); got != "new" {
		t.Errorf("target content = %q", got)
	}
	assertNoTempFiles(t, dir, 2)
}

func TestWriteFile_readOnlyDir(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root ignores directory permissions")
	}
	dir := t.TempDir()
	path := filepath.Join(dir, "out.json")
	if err := os.WriteFile(path, []byte("old content"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, 0555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0755) })
	if err := WriteFile(path, writeString("new")); err == nil {
		t.Fatal("expected an error when no temporary file can be created")
	}
	if got := readFile(t, path); got != "old content" {
		t.Errorf("content = %q, want the original content", got)
	}
	assertNoTempFiles(t, dir, 1)
}

func TestWriteFile_readOnlyDirectoryReportsPath(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root can write to a read-only directory")
	}
	dir := t.TempDir()
	if err := os.Chmod(dir, 0500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0700) })
	path := filepath.Join(dir, "out.json")
	err := WriteFile(path, func(w io.Writer) error {
		_, err := io.WriteString(w, "content")
		return err
	})
	if !errors.Is(err, fs.ErrPermission) {
		t.Fatalf("error = %v, want fs.ErrPermission", err)
	}
	var pathErr *fs.PathError
	if !errors.As(err, &pathErr) || pathErr.Path != path {
		t.Errorf("error = %v, want a path error for %q", err, path)
	}
}
