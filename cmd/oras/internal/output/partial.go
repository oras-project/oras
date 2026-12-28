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
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/opencontainers/go-digest"
)

// ErrPartialInUse is returned when another run is using the partial file.
var ErrPartialInUse = errors.New("partial file is in use by another process")

// errPartialMoved is returned when the path of an open partial file no longer
// refers to it.
var errPartialMoved = errors.New("partial file was removed or replaced")

// ErrPartialDirUnusable is returned when the directory for partial downloads
// cannot be found, created or trusted.
var ErrPartialDirUnusable = errors.New("cannot keep partial downloads")

// ErrPartialDirShared is returned, along with [ErrPartialDirUnusable], when
// other users can write to the directory for partial downloads.
var ErrPartialDirShared = errors.New("it is writable by other users")

// partialSuffix ends the name of every partial file, so that a partial file is
// never mistaken for a finished blob, e.g. one saved to the same directory
// under its digest.
const partialSuffix = ".partial"

// commitChunkSize is how much [PartialFile.Commit] copies between checks for
// cancellation.
const commitChunkSize = 64 << 20

// PartialDirEnv is the environment variable that selects the directory for
// partial downloads, e.g. when the user cache directory is missing, too small
// or not kept across container restarts. It must be an absolute path, so that
// the directory does not depend on the working directory.
//
// On Unix the directory must belong to the user and must not be writable by
// other users. This is not checked on other platforms, so there it must not be
// a directory shared with other users.
const PartialDirEnv = "ORAS_EXPERIMENTAL_PARTIAL_DIR"

// PartialMaxAge is how long a partial file is kept without being written to.
// [OpenPartial] removes older ones.
const PartialMaxAge = 7 * 24 * time.Hour

// PartialDir returns the directory that keeps the content of unfinished
// downloads: the directory named by [PartialDirEnv] if it is set, otherwise
// oras/partial in the user cache directory.
func PartialDir() (string, error) {
	if dir := os.Getenv(PartialDirEnv); dir != "" {
		if !filepath.IsAbs(dir) {
			return "", fmt.Errorf("%w: %s must be an absolute path, got %q", ErrPartialDirUnusable, PartialDirEnv, dir)
		}
		return filepath.Clean(dir), nil
	}
	dir, err := os.UserCacheDir()
	if err != nil {
		return "", fmt.Errorf("%w: no user cache directory: %w", ErrPartialDirUnusable, err)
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
// creating it if it does not exist. Its name is derived from the digest only
// (<algorithm>-<encoded digest>.partial),
// so content of a different blob is never picked up, and a download can be
// continued whatever the output path is.
//
// It fails with [ErrPartialInUse] if another run has the partial file open, and
// with [ErrPartialDirUnusable] if there is no directory to keep it in. Partial
// files of other blobs older than [PartialMaxAge] are removed.
func OpenPartial(dgst digest.Digest) (*PartialFile, error) {
	if err := dgst.Validate(); err != nil {
		return nil, err
	}
	dir, err := PartialDir()
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(dir, 0700); err != nil {
		return nil, fmt.Errorf("%w: %w", ErrPartialDirUnusable, err)
	}
	// Open the directory once and check the opened directory, so that it
	// cannot be replaced between the check and opening the file in it.
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrPartialDirUnusable, err)
	}
	defer func() { _ = root.Close() }()
	info, err := root.Stat(".")
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrPartialDirUnusable, err)
	}
	if err := checkPrivateDir(info, os.Geteuid()); err != nil {
		return nil, fmt.Errorf("%w in %s: %w", ErrPartialDirUnusable, dir, err)
	}
	base := partialName(dgst)
	prunePartials(root, dir, base, time.Now().Add(-PartialMaxAge))
	name := filepath.Join(dir, base)
	for range 3 {
		file, err := root.OpenFile(base, os.O_RDWR|os.O_CREATE, 0600)
		if err != nil {
			// e.g. the directory is read-only
			return nil, fmt.Errorf("%w: %w", ErrPartialDirUnusable, err)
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

// prunePartials removes the partial files in root, which was opened from dir,
// that were last written to before cutoff and that no run is using, except the
// one named keep. Other files are left alone, since a directory chosen with
// [PartialDirEnv] may hold other content. Errors are ignored, since pruning
// only frees space.
func prunePartials(root *os.Root, dir, keep string, cutoff time.Time) {
	d, err := root.Open(".")
	if err != nil {
		return
	}
	entries, _ := d.ReadDir(-1)
	_ = d.Close()
	for _, entry := range entries {
		name := entry.Name()
		if name == keep || !entry.Type().IsRegular() || !isPartialName(name) {
			continue
		}
		if info, err := entry.Info(); err != nil || !info.ModTime().Before(cutoff) {
			continue
		}
		file, err := root.OpenFile(name, os.O_RDWR, 0)
		if err != nil {
			continue
		}
		// check the time again, since another run may have resumed the
		// download before the file was locked
		if lockPartialFile(file, filepath.Join(dir, name)) != nil {
			_ = file.Close()
			continue
		}
		if info, err := file.Stat(); err != nil || !info.ModTime().Before(cutoff) {
			_ = file.Close()
			continue
		}
		_ = (&PartialFile{File: file}).Discard()
	}
}

// partialName returns the name of the partial file of the content identified
// by dgst.
func partialName(dgst digest.Digest) string {
	return dgst.Algorithm().String() + "-" + dgst.Encoded() + partialSuffix
}

// isPartialName reports whether name is the name of a partial file, i.e.
// <algorithm>-<encoded digest>.partial.
func isPartialName(name string) bool {
	name, ok := strings.CutSuffix(name, partialSuffix)
	if !ok {
		return false
	}
	alg, encoded, ok := strings.Cut(name, "-")
	return ok && digest.NewDigestFromEncoded(digest.Algorithm(alg), encoded).Validate() == nil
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
// file. The caller must have verified the content. If ctx is cancelled before
// the copy is done, the output is left as it was and the partial file is kept.
func (p *PartialFile) Commit(ctx context.Context, path string) error {
	if err := p.checkNotOutput(path); err != nil {
		return err
	}
	if _, err := p.Seek(0, io.SeekStart); err != nil {
		return err
	}
	if err := WriteFile(path, func(w io.Writer) error {
		// copy in chunks to notice cancellation, e.g. Ctrl-C, during a
		// long copy; io.CopyN keeps the fast path of copying between files
		for {
			if err := ctx.Err(); err != nil {
				return err
			}
			if _, err := io.CopyN(w, p.File, commitChunkSize); err != nil {
				if errors.Is(err, io.EOF) {
					return nil
				}
				return err
			}
		}
	}); err != nil {
		return err
	}
	if err := p.Discard(); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("%s was written, but the partial file could not be removed: %w", path, err)
	}
	return nil
}

// checkNotOutput ensures that path is not the partial file itself, since
// committing would then replace the partial file with the output and remove it.
func (p *PartialFile) checkNotOutput(path string) error {
	opened, err := p.Stat()
	if err != nil {
		return err
	}
	current, err := os.Stat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if os.SameFile(opened, current) {
		return fmt.Errorf("output %s is the partial file of the download", path)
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
