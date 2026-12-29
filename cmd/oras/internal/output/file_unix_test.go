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
	"strings"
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

func TestWriteOrOverwriteFile_notReplaceable(t *testing.T) {
	errWrite := errors.New("write failed")
	for _, tt := range []struct {
		name        string
		renameErr   error
		chmodErr    error // the directory is read-only if both are nil
		writeErr    error
		wantContent string
	}{
		{name: "read-only directory", wantContent: "new"},
		{name: "read-only directory and write fails", writeErr: errWrite, wantContent: "old content"},
		{name: "mount point", renameErr: syscall.EBUSY, wantContent: "new"},
		{name: "mount point and write fails", renameErr: syscall.EBUSY, writeErr: errWrite, wantContent: "old content"},
		{name: "file system without permissions", chmodErr: syscall.EPERM, wantContent: "new"},
		{name: "file system without permissions and write fails", chmodErr: syscall.EPERM, writeErr: errWrite, wantContent: "old content"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			tempDir := t.TempDir()
			t.Setenv("TMPDIR", tempDir)
			dir := t.TempDir()
			path := filepath.Join(dir, "out.tar")
			if err := os.WriteFile(path, []byte("old content"), 0600); err != nil {
				t.Fatal(err)
			}
			switch {
			case tt.renameErr != nil:
				rename = func(oldpath, newpath string) error {
					return &os.LinkError{Op: "rename", Old: oldpath, New: newpath, Err: tt.renameErr}
				}
				t.Cleanup(func() { rename = os.Rename })
			case tt.chmodErr != nil:
				chmod = func(f *os.File, _ fs.FileMode) error {
					return &fs.PathError{Op: "chmod", Path: f.Name(), Err: tt.chmodErr}
				}
				t.Cleanup(func() { chmod = (*os.File).Chmod })
			default:
				if os.Geteuid() == 0 {
					t.Skip("root ignores file permissions")
				}
				if err := os.Chmod(dir, 0500); err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { _ = os.Chmod(dir, 0700) })
			}

			calls := 0
			err := WriteOrOverwriteFile(path, func(w io.Writer) error {
				calls++
				if _, err := io.WriteString(w, "new"); err != nil {
					return err
				}
				return tt.writeErr
			})
			if !errors.Is(err, tt.writeErr) {
				t.Errorf("WriteOrOverwriteFile() error = %v, want %v", err, tt.writeErr)
			}
			if calls != 1 {
				t.Errorf("write called %d times, want once", calls)
			}
			if got, err := os.ReadFile(path); err != nil || string(got) != tt.wantContent {
				t.Errorf("content = %q, %v, want %q", got, err, tt.wantContent)
			}
			for d, want := range map[string]int{dir: 1, tempDir: 0} {
				if entries, err := os.ReadDir(d); err != nil || len(entries) != want {
					t.Errorf("%s holds %v, %v, want %d entries", d, entries, err, want)
				}
			}
		})
	}
}

func TestWriteOrOverwriteFile_keepsNewContent(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "out.tar")
	if err := os.WriteFile(path, []byte("old content"), 0600); err != nil {
		t.Fatal(err)
	}
	// a directory can be opened but not read, so the copy fails after the
	// existing file is truncated
	var tempFile string
	rename = func(oldpath, _ string) error {
		tempFile = oldpath
		if err := errors.Join(os.Remove(oldpath), os.Mkdir(oldpath, 0700)); err != nil {
			t.Fatal(err)
		}
		return syscall.EBUSY
	}
	t.Cleanup(func() { rename = os.Rename })

	err := WriteOrOverwriteFile(path, writeString("new"))
	if !errors.Is(err, syscall.EBUSY) || !errors.Is(err, syscall.EISDIR) {
		t.Errorf("WriteOrOverwriteFile() error = %v, want %v and %v", err, syscall.EBUSY, syscall.EISDIR)
	}
	if err == nil || !strings.HasSuffix(err.Error(), "kept in "+tempFile) {
		t.Errorf("WriteOrOverwriteFile() error = %v, want it to name %s", err, tempFile)
	}
	if _, err := os.Stat(tempFile); err != nil {
		t.Errorf("the temporary file is not kept: %v", err)
	}
	if got := readFile(t, path); got != "" {
		t.Errorf("content = %q, want none", got)
	}
}

func TestWriteOrOverwriteFile_errors(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root ignores file permissions")
	}

	t.Run("file is neither replaceable nor writable", func(t *testing.T) {
		dir := t.TempDir()
		path := filepath.Join(dir, "out.tar")
		if err := os.WriteFile(path, []byte("old content"), 0400); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(dir, 0500); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(dir, 0700) })

		tempDir := t.TempDir()
		t.Setenv("TMPDIR", tempDir)
		err := WriteOrOverwriteFile(path, writeString("new"))
		if !errors.Is(err, fs.ErrPermission) {
			t.Errorf("WriteOrOverwriteFile() error = %v, want %v", err, fs.ErrPermission)
		}
		if err != nil && strings.Contains(err.Error(), "oras-tmp-") {
			t.Errorf("WriteOrOverwriteFile() error = %v, want no temporary file name", err)
		}
		if got, err := os.ReadFile(path); err != nil || string(got) != "old content" {
			t.Errorf("content = %q, %v, want the original content", got, err)
		}
		assertNoTempFiles(t, tempDir, 0)

		// both reasons are reported if there is no temporary directory either
		missing := filepath.Join(tempDir, "missing")
		t.Setenv("TMPDIR", missing)
		err = WriteOrOverwriteFile(path, writeString("new"))
		if !errors.Is(err, fs.ErrPermission) || !errors.Is(err, fs.ErrNotExist) || !strings.Contains(err.Error(), missing) {
			t.Errorf("WriteOrOverwriteFile() error = %v, want %v and %v for %s", err, fs.ErrPermission, fs.ErrNotExist, missing)
		}
	})

	t.Run("new file in a read-only directory", func(t *testing.T) {
		dir := t.TempDir()
		if err := os.Chmod(dir, 0500); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(dir, 0700) })

		err := WriteOrOverwriteFile(filepath.Join(dir, "out.tar"), func(io.Writer) error {
			t.Error("write called for a file that cannot be created")
			return nil
		})
		if !errors.Is(err, fs.ErrPermission) {
			t.Errorf("WriteOrOverwriteFile() error = %v, want %v", err, fs.ErrPermission)
		}
	})

	t.Run("other rename errors are returned", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "out.tar")
		if err := os.WriteFile(path, []byte("old content"), 0600); err != nil {
			t.Fatal(err)
		}
		rename = func(string, string) error { return syscall.EIO }
		t.Cleanup(func() { rename = os.Rename })

		if err := WriteOrOverwriteFile(path, writeString("new")); !errors.Is(err, syscall.EIO) {
			t.Errorf("WriteOrOverwriteFile() error = %v, want %v", err, syscall.EIO)
		}
		if got, err := os.ReadFile(path); err != nil || string(got) != "old content" {
			t.Errorf("content = %q, %v, want the original content", got, err)
		}
	})
}

func Test_isNotReplaceable(t *testing.T) {
	for err, want := range map[error]bool{
		syscall.EACCES: true, // read-only directory
		syscall.EPERM:  true, // file of another user in a sticky directory
		syscall.EROFS:  true, // file bind-mounted into a read-only file system
		syscall.EBUSY:  true, // bind-mounted file
		syscall.ENOSPC: false,
		nil:            false,
	} {
		if got := isNotReplaceable(&fs.PathError{Op: "open", Path: "out.tar", Err: err}); got != want {
			t.Errorf("isNotReplaceable(%v) = %v, want %v", err, got, want)
		}
	}
}
