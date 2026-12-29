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

package root

import (
	"bytes"
	"errors"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"testing"

	orasio "oras.land/oras/internal/io"
)

func Test_checkBackupOutput_readOnly(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root ignores file permissions")
	}

	t.Run("tar archive in a read-only directory", func(t *testing.T) {
		dir := t.TempDir()
		if err := os.Chmod(dir, 0500); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(dir, 0700) })
		if err := checkBackupOutput(filepath.Join(dir, "backup.tar"), outputFormatTar); !errors.Is(err, fs.ErrPermission) {
			t.Fatalf("checkBackupOutput() error = %v, want %v", err, fs.ErrPermission)
		}
		entries, err := os.ReadDir(dir)
		if err != nil {
			t.Fatal(err)
		}
		if len(entries) != 0 {
			t.Errorf("checkBackupOutput() left %v in the directory", entries)
		}
	})

	t.Run("directory in a read-only directory", func(t *testing.T) {
		dir := t.TempDir()
		if err := os.Chmod(dir, 0500); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(dir, 0700) })
		if err := checkBackupOutput(filepath.Join(dir, "missing", "backup"), outputFormatDir); !errors.Is(err, fs.ErrPermission) {
			t.Fatalf("checkBackupOutput() error = %v, want %v", err, fs.ErrPermission)
		}
	})

	t.Run("read-only directory", func(t *testing.T) {
		dir := t.TempDir()
		if err := os.Chmod(dir, 0500); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(dir, 0700) })
		if err := checkBackupOutput(dir, outputFormatDir); !errors.Is(err, fs.ErrPermission) {
			t.Fatalf("checkBackupOutput() error = %v, want %v", err, fs.ErrPermission)
		}
	})

	t.Run("read-only tar archive", func(t *testing.T) {
		output := filepath.Join(t.TempDir(), "backup.tar")
		if err := os.WriteFile(output, []byte("old content"), 0400); err != nil {
			t.Fatal(err)
		}
		if err := checkBackupOutput(output, outputFormatTar); !errors.Is(err, fs.ErrPermission) {
			t.Fatalf("checkBackupOutput() error = %v, want %v", err, fs.ErrPermission)
		}
	})
}

func Test_finalizeBackupOutput_readOnlyDir(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root ignores file permissions")
	}

	dstRoot := t.TempDir()
	if err := os.WriteFile(filepath.Join(dstRoot, "blob"), []byte("blob"), 0600); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	opts := &backupOptions{
		outputFormat: outputFormatTar,
		output:       filepath.Join(dir, "backup.tar"),
	}
	if err := os.WriteFile(opts.output, []byte("old content"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, 0500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0700) })

	if _, err := finalizeBackupOutput(dstRoot, opts, slog.New(slog.DiscardHandler), &mockBackupHandler{}); err != nil {
		t.Fatalf("finalizeBackupOutput() error = %v", err)
	}
	var want bytes.Buffer
	if err := orasio.TarDirectory(&want, dstRoot); err != nil {
		t.Fatal(err)
	}
	if got, err := os.ReadFile(opts.output); err != nil || !bytes.Equal(got, want.Bytes()) {
		t.Errorf("backup.tar = %q, %v, want the new archive", got, err)
	}
}

func Test_finalizeBackupOutput_unreadableSource(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root ignores file permissions")
	}

	for name, dirMode := range map[string]fs.FileMode{
		"writable directory":  0700,
		"read-only directory": 0500,
	} {
		t.Run(name, func(t *testing.T) {
			dstRoot := t.TempDir()
			if err := os.WriteFile(filepath.Join(dstRoot, "blob"), []byte("blob"), 0600); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(dstRoot, "unreadable"), []byte("blob"), 0000); err != nil {
				t.Fatal(err)
			}
			dir := t.TempDir()
			opts := &backupOptions{
				outputFormat: outputFormatTar,
				output:       filepath.Join(dir, "backup.tar"),
			}
			if err := os.WriteFile(opts.output, []byte("old content"), 0600); err != nil {
				t.Fatal(err)
			}
			if err := os.Chmod(dir, dirMode); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = os.Chmod(dir, 0700) })

			if _, err := finalizeBackupOutput(dstRoot, opts, slog.New(slog.DiscardHandler), &mockBackupHandler{}); !errors.Is(err, fs.ErrPermission) {
				t.Errorf("finalizeBackupOutput() error = %v, want %v", err, fs.ErrPermission)
			}
			if got, err := os.ReadFile(opts.output); err != nil || string(got) != "old content" {
				t.Errorf("backup.tar = %q, %v, want the original content", got, err)
			}
		})
	}
}
