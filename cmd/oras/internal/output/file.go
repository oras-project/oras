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
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"syscall"
)

// WriteFile writes the content produced by write to the file at path.
//
//   - A symbolic link is resolved and the content is written to its target,
//     so the link itself is kept.
//   - If the (resolved) path is an existing non-regular file (e.g.
//     /dev/stdout, a FIFO or a character device), the content is written
//     through it directly, since replacing it would break the stream.
//   - Otherwise the content is written to a temporary file in the same
//     directory which is then renamed to the target, so that a failed or
//     interrupted write never leaves a partially written file behind. The
//     permission bits of an existing file are preserved; a new file gets
//     0666 filtered by the process umask. If no temporary file can be created
//     (e.g. the directory is not writable), the error is returned and the
//     file is left untouched.
func WriteFile(path string, write func(io.Writer) error) error {
	return writeFile(context.Background(), path, write, fileOptions{})
}

// WriteOrOverwriteFile is like WriteFile, but an existing file that can be
// written and not replaced, e.g. in a read-only directory or when it is
// bind-mounted, is overwritten in place. The content is always written to a
// temporary file first, so write is called only once, and the existing file is
// left untouched if it fails. If overwriting the existing file fails halfway,
// the temporary file is kept and named in the error.
func WriteOrOverwriteFile(path string, write func(io.Writer) error) error {
	return writeFile(context.Background(), path, write, fileOptions{canOverwrite: true})
}

// WriteFileAtomic publishes a regular file only after write, sync and close
// succeed. With keepOld, even a file created during write is left untouched.
func WriteFileAtomic(ctx context.Context, path string, keepOld bool, write func(io.Writer) error) error {
	return writeFile(ctx, path, write, fileOptions{atomic: true, keepOld: keepOld})
}

type fileOptions struct {
	canOverwrite bool
	atomic       bool
	keepOld      bool
}

func writeFile(ctx context.Context, path string, write func(io.Writer) error, opts fileOptions) (retErr error) {
	target := path
	info, err := os.Lstat(path)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		info = nil
	case err != nil:
		return err
	case opts.keepOld:
		return &fs.PathError{Op: "create", Path: path, Err: fs.ErrExist}
	case info.Mode()&fs.ModeSymlink != 0:
		resolved, err := filepath.EvalSymlinks(path)
		if err != nil {
			if opts.atomic {
				return err
			}
			// dangling link or a link that cannot be resolved to a path,
			// e.g. /dev/stdout -> /proc/self/fd/1 -> pipe:[N]
			return writeInPlace(path, write)
		}
		target = resolved
		info, err = os.Stat(target)
		if err != nil {
			return err
		}
	}

	if info != nil && !info.Mode().IsRegular() {
		if opts.atomic {
			return fmt.Errorf("%q is not a regular file", path)
		}
		return writeInPlace(target, write)
	}

	// only an existing file can be overwritten
	canOverwrite := opts.canOverwrite && info != nil

	// the kernel applies the umask to the requested 0666 mode
	file, err := createTempFile(filepath.Dir(target))
	if err != nil {
		// report the output path given by the user, not the name of the
		// temporary file, which the user never asked for
		var pathErr *fs.PathError
		if errors.As(err, &pathErr) {
			err = &fs.PathError{Op: pathErr.Op, Path: path, Err: pathErr.Err}
		}
	}
	var replaceErr error // why the file cannot be replaced
	if canOverwrite && isNotReplaceable(err) {
		replaceErr = err
		if file, err = os.CreateTemp("", "oras-tmp-*"); err != nil {
			err = fmt.Errorf("failed to replace %s: %w; failed to create a temporary file: %w", path, replaceErr, err)
		}
	}
	if err != nil {
		return err
	}
	committed := false
	closed := false
	defer func() {
		if !closed {
			if err := file.Close(); opts.atomic && err != nil {
				retErr = errors.Join(retErr, err)
			}
		}
		if !committed {
			if err := os.Remove(file.Name()); opts.atomic && err != nil && !errors.Is(err, fs.ErrNotExist) {
				retErr = errors.Join(retErr, err)
			}
		}
	}()

	if info != nil && replaceErr == nil {
		if err := chmod(file, info.Mode().Perm()); err != nil {
			if !canOverwrite || !isNotReplaceable(err) {
				return err
			}
			// e.g. a file system that does not support permissions
			replaceErr = err
		}
	}
	if err := write(file); err != nil {
		return err
	}
	if replaceErr == nil {
		if err := file.Sync(); err != nil {
			return err
		}
	}
	closed = true
	if err := file.Close(); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if opts.keepOld {
		// Reserve the destination only once the temporary file is ready.
		// O_EXCL lets a concurrent creator win without requiring hard links.
		placeholder, err := os.OpenFile(target, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
		if err != nil {
			return err
		}
		defer func() {
			if !committed {
				if err := os.Remove(target); err != nil && !errors.Is(err, fs.ErrNotExist) {
					retErr = errors.Join(retErr, err)
				}
			}
		}()
		if err := placeholder.Close(); err != nil {
			return err
		}
		if err := ctx.Err(); err != nil {
			return err
		}
	}
	if replaceErr == nil {
		err := rename(file.Name(), target)
		if err == nil {
			committed = true
			return nil
		}
		if !canOverwrite || !isNotReplaceable(err) {
			return err
		}
		replaceErr = err
	}
	if truncated, err := overwriteFile(target, file.Name()); err != nil {
		err = fmt.Errorf("failed to replace %s: %w; failed to overwrite it: %w", path, replaceErr, err)
		if truncated {
			// the temporary file is the only complete content left
			committed = true
			err = fmt.Errorf("%w; the complete new content is kept in %s", err, file.Name())
		}
		return err
	}
	return nil
}

// variables so that tests can make them fail
var (
	rename = os.Rename
	chmod  = (*os.File).Chmod
)

// isNotReplaceable reports whether err may come from a file that cannot be
// replaced, although it may be writable.
func isNotReplaceable(err error) bool {
	return errors.Is(err, fs.ErrPermission) || errors.Is(err, syscall.EROFS) || errors.Is(err, syscall.EBUSY)
}

// overwriteFile overwrites the content of the file at dst with the content of
// the file at src. dst is not changed unless both files can be opened, and
// truncated reports whether its old content is gone. If the copy fails, dst is
// left empty, so that partial content is not mistaken for the whole.
func overwriteFile(dst, src string) (truncated bool, err error) {
	srcFile, err := os.Open(src)
	if err != nil {
		return false, err
	}
	defer func() { _ = srcFile.Close() }()
	dstFile, err := os.OpenFile(dst, os.O_WRONLY, 0)
	if err != nil {
		return false, err
	}
	defer func() {
		if cerr := dstFile.Close(); err == nil {
			err = cerr
		}
	}()
	if err := dstFile.Truncate(0); err != nil {
		return false, err
	}
	if _, err := io.Copy(dstFile, srcFile); err != nil {
		return true, errors.Join(err, dstFile.Truncate(0))
	}
	if err := dstFile.Sync(); err != nil {
		return true, errors.Join(err, dstFile.Truncate(0))
	}
	return true, nil
}

// writeInPlace opens path for writing without replacing it and streams the
// content into it.
func writeInPlace(path string, write func(io.Writer) error) (err error) {
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0666)
	if err != nil {
		return err
	}
	defer func() {
		if cerr := file.Close(); err == nil {
			err = cerr
		}
	}()
	return write(file)
}

// createTempFile exclusively creates a new file in dir with mode 0666
// (before umask). The name does not depend on the output file name, so it
// cannot exceed the file name length limit.
func createTempFile(dir string) (*os.File, error) {
	for range 10000 {
		var b [6]byte
		if _, err := rand.Read(b[:]); err != nil {
			return nil, err
		}
		name := filepath.Join(dir, ".oras-tmp-"+hex.EncodeToString(b[:]))
		file, err := os.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0666)
		if errors.Is(err, fs.ErrExist) {
			continue
		}
		return file, err
	}
	return nil, errors.New("failed to create a temporary output file")
}
