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
var errPartialMoved = errors.New("partial file was moved, removed or replaced")

// PartialFile holds the content of an unfinished download next to its output
// path, so that a later run can continue it. It is locked until it is closed, so
// that no other run writes to it, even after it was moved to the output path.
type PartialFile struct {
	*os.File
	target string
	size   int64
	mode   *fs.FileMode // permissions of the existing output file, if any
}

// OpenPartial opens the partial file of the content identified by dgst for the
// output path, creating it if it does not exist. Its name is derived from the
// output file name and the digest, so content left by a different blob or for a
// different output file is never picked up.
//
// A symbolic link at path is resolved, so the link itself is kept on commit. If
// its target does not exist, the target is created on commit.
// It fails with [ErrPartialInUse] if another run has the partial file open.
//
// Unlike [WriteFile], path cannot be a non-regular file (e.g. a FIFO), since
// content written to it cannot be read back.
func OpenPartial(path string, dgst digest.Digest) (*PartialFile, error) {
	if err := dgst.Validate(); err != nil {
		return nil, err
	}
	target, info, err := resolveRegular(path)
	if err != nil {
		return nil, err
	}

	name := partialPath(target, dgst)
	file, err := openPartialFile(name, path)
	if err != nil {
		return nil, err
	}
	p := &PartialFile{File: file, target: target}
	partialInfo, err := file.Stat()
	if err == nil && info != nil {
		mode := info.Mode().Perm()
		p.mode = &mode
		// Do not expose the content to more users than the output file does,
		// but keep the owner able to reopen it, even if the output file is
		// read-only. Commit applies the exact mode.
		err = file.Chmod(mode | 0600)
	}
	if err != nil {
		_ = file.Close()
		return nil, err
	}
	p.size = partialInfo.Size()
	return p, nil
}

// openPartialFile opens and locks the regular file at name for reading and
// writing, creating it if it does not exist. The name is predictable, so a
// symbolic link planted at it is not followed, and an existing file is only used
// if it can be the one of a previous run of the same user.
//
// If the file cannot be created, the error mentions outputPath, since the user
// never asked for the partial file.
func openPartialFile(name, outputPath string) (*os.File, error) {
	var err error
	for range 3 {
		var file *os.File
		created := false
		file, err = os.OpenFile(name, os.O_RDWR|openNoFollowFlag, 0)
		if errors.Is(err, fs.ErrNotExist) {
			// O_EXCL never follows a symbolic link, not even a dangling one
			file, err = os.OpenFile(name, os.O_RDWR|os.O_CREATE|os.O_EXCL, 0666)
			if errors.Is(err, fs.ErrExist) {
				continue // created by another run in the meantime
			}
			var pathErr *fs.PathError
			if errors.As(err, &pathErr) {
				return nil, &fs.PathError{Op: pathErr.Op, Path: outputPath, Err: pathErr.Err}
			}
			created = true
		}
		if err != nil {
			return nil, err
		}
		err = lockPartialFile(file, name)
		if err == nil && !created {
			err = checkOwnFile(file, name)
		}
		if err == nil {
			return file, nil
		}
		_ = file.Close()
		if !errors.Is(err, errPartialMoved) {
			return nil, err
		}
	}
	return nil, err
}

// lockPartialFile locks file, which was opened from name.
//
// Another run may have finished between opening and locking, in which case file
// is now its output and must not be written to. checkSameFile detects this.
func lockPartialFile(file *os.File, name string) error {
	if err := tryLock(file); err != nil {
		if errors.Is(err, ErrPartialInUse) {
			return err
		}
		return fmt.Errorf("failed to lock partial file %s: %w", name, err)
	}
	return checkSameFile(file, name)
}

// checkOwnFile ensures that writing to the existing file, opened from name, does
// not change another file, and that no other user owns the output afterwards.
func checkOwnFile(file *os.File, name string) error {
	info, err := file.Stat()
	if err != nil {
		return err
	}
	if err := checkOwner(info, os.Geteuid()); err != nil {
		return fmt.Errorf("cannot use existing partial file %s: %w. Remove it or use a different output path", name, err)
	}
	return nil
}

// checkSameFile ensures that name still refers to file, which must be a regular
// file, and not to a symbolic link or another file. It returns errPartialMoved if
// the file is gone or is another regular file.
func checkSameFile(file *os.File, name string) error {
	opened, err := file.Stat()
	if err != nil {
		return err
	}
	current, err := os.Lstat(name)
	if errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("%w: %s", errPartialMoved, name)
	}
	if err != nil {
		return err
	}
	if !current.Mode().IsRegular() {
		return fmt.Errorf("partial file %s is not a regular file", name)
	}
	if !os.SameFile(opened, current) {
		return fmt.Errorf("%w: %s", errPartialMoved, name)
	}
	return nil
}

// partialPath returns the path of the partial file for target. The name is a
// hash, so that it has a fixed length and cannot exceed the file name length
// limit however long the output file name is.
func partialPath(target string, dgst digest.Digest) string {
	id := digest.FromString(filepath.Base(target) + "\n" + dgst.String())
	return filepath.Join(filepath.Dir(target), ".oras-partial-"+id.Encoded())
}

// Size returns the number of bytes the file held when it was opened.
func (p *PartialFile) Size() int64 {
	return p.size
}

// Commit moves the file to the output path, with the permissions of the file it
// replaces, if any. The caller must have verified the
// content. It fails if the partial file was replaced since it was opened.
func (p *PartialFile) Commit() error {
	if err := p.Sync(); err != nil {
		return err
	}
	// check before closing, so that the identity of the file cannot be reused
	if err := checkSameFile(p.File, p.Name()); err != nil {
		return err
	}
	if p.mode != nil {
		if err := p.Chmod(*p.mode); err != nil {
			return err
		}
	}
	return p.release(func() error { return os.Rename(p.Name(), p.target) })
}

// Discard closes and removes the file.
func (p *PartialFile) Discard() error {
	return p.release(func() error { return os.Remove(p.Name()) })
}

// release closes the file and calls move, which moves or removes it. Closing
// also unlocks the file, so it is done last where an open file can be moved.
// Windows does not allow that, but there a run opening the file in between makes
// move fail, rather than sharing the file.
func (p *PartialFile) release(move func() error) error {
	if runtime.GOOS == "windows" {
		if err := p.Close(); err != nil {
			return err
		}
		return move()
	}
	return errors.Join(move(), p.Close())
}

// resolveRegular resolves symbolic links in path and ensures that it is either
// a regular file or missing, in which case the returned info is nil. The target
// of a dangling link counts as missing. The directory of the returned path does
// not contain symbolic links followed by "..", so that [filepath.Dir] is correct.
func resolveRegular(path string) (string, fs.FileInfo, error) {
	if runtime.GOOS == "windows" {
		// Windows removes ".." before following links, the same as Clean
		path = filepath.Clean(path)
	}
	if _, err := os.Lstat(path); err != nil {
		if !errors.Is(err, fs.ErrNotExist) {
			return "", nil, err
		}
		if runtime.GOOS == "windows" {
			return path, nil, nil
		}
		target, err := resolveDangling(path)
		var pathErr *fs.PathError
		if errors.As(err, &pathErr) {
			// report the output path rather than a part of it
			err = &fs.PathError{Op: "open", Path: path, Err: pathErr.Err}
		}
		return target, nil, err
	}
	target, err := filepath.EvalSymlinks(path)
	if errors.Is(err, fs.ErrNotExist) {
		target, err = resolveDangling(path)
		return target, nil, err
	}
	if err != nil {
		return "", nil, err
	}
	info, err := os.Stat(target)
	if err != nil {
		return "", nil, err
	}
	if !info.Mode().IsRegular() {
		return "", nil, fmt.Errorf("%s is not a regular file", path)
	}
	return target, info, nil
}

// maxLinks limits the symbolic links followed by resolveDangling.
const maxLinks = 40

// resolveDangling returns the missing file that path refers to, following path if
// it is a symbolic link. The directory of that file must exist.
func resolveDangling(path string) (string, error) {
	// A link such as /dev/stdout can be opened although it does not resolve to
	// a path, e.g. /proc/self/fd/1 -> pipe:[N].
	if _, err := os.Stat(path); err == nil {
		return "", fmt.Errorf("%s does not resolve to a regular file", path)
	} else if !errors.Is(err, fs.ErrNotExist) {
		return "", err
	}
	current := path
	for range maxLinks {
		// Split and concatenate rather than Dir and Join, which would remove
		// ".." without resolving the links before it.
		dir, name := filepath.Split(current)
		if name == "" || name == "." || name == ".." {
			return "", &fs.PathError{Op: "open", Path: path, Err: fs.ErrNotExist}
		}
		if dir == "" {
			dir = "."
		}
		dir, err := filepath.EvalSymlinks(dir)
		if err != nil {
			return "", err
		}
		current = filepath.Join(dir, name)
		info, err := os.Lstat(current)
		if errors.Is(err, fs.ErrNotExist) {
			return current, nil
		}
		if err != nil {
			return "", err
		}
		if info.Mode()&fs.ModeSymlink == 0 {
			return "", fmt.Errorf("%s changed while it was being resolved", path)
		}
		link, err := os.Readlink(current)
		if err != nil {
			return "", err
		}
		if !filepath.IsAbs(link) {
			link = dir + string(filepath.Separator) + link
		}
		current = link
	}
	return "", fmt.Errorf("too many symbolic links in %s", path)
}
