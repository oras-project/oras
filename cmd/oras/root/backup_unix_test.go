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
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"testing"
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
