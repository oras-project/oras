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
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"

	"github.com/opencontainers/go-digest"
)

// ErrPartialInUse is returned when another run is using the partial file.
var ErrPartialInUse = errors.New("partial file is in use by another process")

// errPartialMoved is returned when the path of an open partial file no longer
// refers to it.
var errPartialMoved = errors.New("partial file was removed or replaced")

// PartialDirEnv is the environment variable that selects the directory for
// partial downloads, e.g. when the user cache directory is missing, too small
// or not kept across container restarts.
const PartialDirEnv = "ORAS_PARTIAL_DIR"

// PartialDir returns the directory that keeps the content of unfinished
// downloads: the directory named by [PartialDirEnv] if it is set, otherwise
// oras/partial in the user cache directory.
func PartialDir() (string, error) {
	if dir := os.Getenv(PartialDirEnv); dir != "" {
		return filepath.Abs(dir)
	}
	dir, err := os.UserCacheDir()
	if err != nil {
		return "", fmt.Errorf("cannot find a directory for partial downloads: %w. Set %s to choose one", err, PartialDirEnv)
	}
	return filepath.Join(dir, "oras", "partial"), nil
}

// PartialFile holds the content of an unfinished download, so that a later run
// can continue it. It is kept in [PartialDir], which must belong to the user and
// not be writable by others, and is locked until it is closed, so that no other
// run writes to it.
type PartialFile struct {
	*os.File
	size int64
}

// OpenPartial opens the partial file of the content identified by dgst,
// creating it if it does not exist. Its name is derived from the digest only,
// so content of a different blob is never picked up, and a download can be
// continued whatever the output path is.
//
// It fails with [ErrPartialInUse] if another run has the partial file open.
func OpenPartial(dgst digest.Digest) (*PartialFile, error) {
	if err := dgst.Validate(); err != nil {
		return nil, err
	}
	dir, err := PartialDir()
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(dir, 0700); err != nil {
		return nil, fmt.Errorf("cannot create the directory for partial downloads: %w. Set %s to choose another one", err, PartialDirEnv)
	}
	// Open the directory once and check the opened directory, so that it
	// cannot be replaced between the check and opening the file in it.
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, err
	}
	defer func() { _ = root.Close() }()
	info, err := root.Stat(".")
	if err != nil {
		return nil, err
	}
	if err := checkPrivateDir(info, os.Geteuid()); err != nil {
		return nil, fmt.Errorf("cannot keep partial downloads in %s: %w, or set %s to another directory", dir, err, PartialDirEnv)
	}
	base := dgst.Algorithm().String() + "-" + dgst.Encoded()
	name := filepath.Join(dir, base)
	for range 3 {
		file, err := root.OpenFile(base, os.O_RDWR|os.O_CREATE, 0600)
		if err != nil {
			return nil, err
		}
		err = lockPartialFile(file, name)
		if err == nil {
			var info fs.FileInfo
			if info, err = file.Stat(); err == nil {
				return &PartialFile{File: file, size: info.Size()}, nil
			}
		}
		_ = file.Close()
		if !errors.Is(err, errPartialMoved) {
			return nil, err
		}
		// another run finished and removed the file in the meantime
	}
	return nil, fmt.Errorf("failed to open partial file %s: %w", name, errPartialMoved)
}

// lockPartialFile locks file, which was opened from name.
//
// Another run may have finished between opening and locking, in which case file
// was removed and is no longer the partial file. checkSameFile detects this.
func lockPartialFile(file *os.File, name string) error {
	if err := tryLock(file); err != nil {
		if errors.Is(err, ErrPartialInUse) {
			return err
		}
		return fmt.Errorf("failed to lock partial file %s: %w", name, err)
	}
	return checkSameFile(file, name)
}

// checkSameFile ensures that name still refers to file. It returns
// errPartialMoved if the file is gone or name refers to another file.
func checkSameFile(file *os.File, name string) error {
	opened, err := file.Stat()
	if err != nil {
		return err
	}
	current, err := os.Stat(name)
	if errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("%w: %s", errPartialMoved, name)
	}
	if err != nil {
		return err
	}
	if !os.SameFile(opened, current) {
		return fmt.Errorf("%w: %s", errPartialMoved, name)
	}
	return nil
}

// Size returns the number of bytes the file held when it was opened.
func (p *PartialFile) Size() int64 {
	return p.size
}

// Commit writes the content to the output path with [WriteFile], so the output
// is handled the same as without a partial file, and then removes the partial
// file. The caller must have verified the content.
func (p *PartialFile) Commit(path string) error {
	if _, err := p.Seek(0, io.SeekStart); err != nil {
		return err
	}
	if err := WriteFile(path, func(w io.Writer) error {
		_, err := io.Copy(w, p.File)
		return err
	}); err != nil {
		return err
	}
	if err := p.Discard(); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("%s was written, but the partial file could not be removed: %w", path, err)
	}
	return nil
}

// Discard closes and removes the file.
//
// Closing also unlocks the file, so it is done after removing it where an open
// file can be removed. Windows does not allow that, but there a run opening the
// file in between makes the removal fail, rather than sharing the file.
func (p *PartialFile) Discard() error {
	if runtime.GOOS == "windows" {
		if err := p.Close(); err != nil {
			return err
		}
		return os.Remove(p.Name())
	}
	return errors.Join(os.Remove(p.Name()), p.Close())
}
