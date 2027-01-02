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
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func writeString(s string) func(io.Writer) error {
	return func(w io.Writer) error {
		_, err := io.WriteString(w, s)
		return err
	}
}

func readFile(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func assertNoTempFiles(t *testing.T, dir string, want int) {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != want {
		t.Errorf("directory has %d entries, want %d: %v", len(entries), want, entries)
	}
}

func TestWriteFile_newFile(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "out.json")
	if err := WriteFile(path, writeString("hello")); err != nil {
		t.Fatal(err)
	}
	if got := readFile(t, path); got != "hello" {
		t.Errorf("content = %q", got)
	}
	assertNoTempFiles(t, dir, 1)
}

func TestWriteFile_overwriteRegularFile(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "out.json")
	if err := os.WriteFile(path, []byte("old content that is longer"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, 0600); err != nil {
		t.Fatal(err)
	}
	if err := WriteFile(path, writeString("new")); err != nil {
		t.Fatal(err)
	}
	if got := readFile(t, path); got != "new" {
		t.Errorf("content = %q", got)
	}
	if runtime.GOOS != "windows" {
		info, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		if got := info.Mode().Perm(); got != 0600 {
			t.Errorf("mode = %o, want 600", got)
		}
	}
	assertNoTempFiles(t, dir, 1)
}

func TestWriteFile_failureKeepsOriginal(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "out.json")
	if err := os.WriteFile(path, []byte("original"), 0644); err != nil {
		t.Fatal(err)
	}
	wantErr := errors.New("boom")
	err := WriteFile(path, func(w io.Writer) error {
		_, _ = io.WriteString(w, "partial")
		return wantErr
	})
	if !errors.Is(err, wantErr) {
		t.Fatalf("error = %v, want %v", err, wantErr)
	}
	if got := readFile(t, path); got != "original" {
		t.Errorf("content = %q, want original", got)
	}
	assertNoTempFiles(t, dir, 1)
}

func TestWriteFile_longBasename(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, strings.Repeat("a", 250))
	if err := WriteFile(path, writeString("long")); err != nil {
		t.Fatal(err)
	}
	if got := readFile(t, path); got != "long" {
		t.Errorf("content = %q", got)
	}
	assertNoTempFiles(t, dir, 1)
}

func TestWriteFile_missingDirectoryReportsPath(t *testing.T) {
	path := filepath.Join(t.TempDir(), "missing", "out.json")
	err := WriteFile(path, func(w io.Writer) error {
		_, err := io.WriteString(w, "content")
		return err
	})
	if !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("error = %v, want fs.ErrNotExist", err)
	}
	var pathErr *fs.PathError
	if !errors.As(err, &pathErr) || pathErr.Path != path {
		t.Errorf("error = %v, want a path error for %q", err, path)
	}
	if strings.Contains(err.Error(), ".oras-tmp-") {
		t.Errorf("error = %v, want no temporary file name", err)
	}
}

func TestWriteFile_preservesWriteError(t *testing.T) {
	for _, tt := range []struct {
		name  string
		write func(string, func(io.Writer) error) error
	}{
		{"WriteFile", WriteFile},
		{"WriteOrOverwriteFile", WriteOrOverwriteFile},
	} {
		t.Run(tt.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "out")
			failed := errors.New("write failed")
			err := tt.write(path, func(w io.Writer) error {
				// Make both deferred cleanup operations fail.
				f := w.(*os.File)
				if err := f.Close(); err != nil {
					t.Fatal(err)
				}
				if err := os.Remove(f.Name()); err != nil {
					t.Fatal(err)
				}
				if err := os.MkdirAll(filepath.Join(f.Name(), "child"), 0700); err != nil {
					t.Fatal(err)
				}
				return failed
			})
			if !errors.Is(err, failed) || err.Error() != failed.Error() {
				t.Fatalf("got %v, want only %v", err, failed)
			}
		})
	}
}

func TestWriteFileAtomic_keepOldRenameFailure(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "archive")
	rename = func(src, dst string) error {
		if dst != path || readFile(t, dst) != "" || readFile(t, src) != "new" {
			t.Fatalf("expected a complete temporary file and an empty reservation at %q", path)
		}
		return fs.ErrPermission
	}
	t.Cleanup(func() { rename = os.Rename })
	err := WriteFileAtomic(t.Context(), path, true, func(w io.Writer) error {
		if _, err := os.Lstat(path); !errors.Is(err, fs.ErrNotExist) {
			t.Fatalf("destination reserved before write completed: %v", err)
		}
		return writeString("new")(w)
	})
	if !errors.Is(err, fs.ErrPermission) {
		t.Fatalf("rename error = %v", err)
	}
	assertNoTempFiles(t, dir, 0)
}

func TestWriteFileAtomic_failure(t *testing.T) {
	failed := errors.New("write failed")
	for _, tt := range []struct {
		name string
		want error
	}{
		{"write", failed},
		{"closed", fs.ErrClosed},
		{"cancel before rename", context.Canceled},
		{"rename", fs.ErrPermission},
		{"concurrent creator", fs.ErrExist},
	} {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			path := filepath.Join(dir, "archive")
			keep := tt.name == "concurrent creator"
			if !keep {
				if err := os.WriteFile(path, []byte("old"), 0600); err != nil {
					t.Fatal(err)
				}
			}
			if tt.name == "rename" {
				rename = func(string, string) error { return fs.ErrPermission }
				t.Cleanup(func() { rename = os.Rename })
			}
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			err := WriteFileAtomic(ctx, path, keep, func(w io.Writer) error {
				if _, err := io.WriteString(w, "new"); err != nil {
					return err
				}
				switch tt.name {
				case "write":
					return failed
				case "closed":
					return w.(*os.File).Close()
				case "cancel before rename":
					cancel()
				case "concurrent creator":
					return os.WriteFile(path, []byte("old"), 0600)
				}
				return nil
			})
			if !errors.Is(err, tt.want) {
				t.Fatalf("got %v, want %v", err, tt.want)
			}
			if got := readFile(t, path); got != "old" {
				t.Errorf("original replaced: %q", got)
			}
			assertNoTempFiles(t, dir, 1)
		})
	}
}

func TestWriteFileAtomic_permissions(t *testing.T) {
	dir := t.TempDir()
	reference := filepath.Join(dir, "reference")
	if err := os.WriteFile(reference, nil, 0666); err != nil {
		t.Fatal(err)
	}
	want, err := os.Stat(reference)
	if err != nil {
		t.Fatal(err)
	}
	for _, keep := range []bool{false, true} {
		name := filepath.Join(t.TempDir(), "archive")
		if err := WriteFileAtomic(t.Context(), name, keep, writeString("new")); err != nil {
			t.Fatal(err)
		}
		got, err := os.Stat(name)
		if err != nil || got.Mode().Perm() != want.Mode().Perm() {
			t.Errorf("keep = %v, got %v, %v, want mode %v", keep, got, err, want.Mode().Perm())
		}
		assertNoTempFiles(t, filepath.Dir(name), 1)
	}
}

func TestWriteFileAtomic_rejectsInPlaceWrites(t *testing.T) {
	dir := t.TempDir()
	write := func(io.Writer) error {
		t.Fatal("attempted to write in place")
		return nil
	}
	if err := WriteFileAtomic(t.Context(), dir, false, write); err == nil {
		t.Fatal("accepted directory output")
	}
	path := filepath.Join(dir, "existing")
	if err := os.WriteFile(path, []byte("old"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := WriteFileAtomic(t.Context(), path, true, write); !errors.Is(err, fs.ErrExist) {
		t.Errorf("existing file error = %v", err)
	}
	link := filepath.Join(dir, "link")
	if err := os.Symlink("missing", link); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	if err := WriteFileAtomic(t.Context(), link, false, write); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("dangling link error = %v", err)
	}
	assertNoTempFiles(t, dir, 2)
}
