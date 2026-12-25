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

	"github.com/opencontainers/go-digest"
)

// partialDigestLength is the number of digest characters in the name of a
// partial file. It only needs to tell blobs apart: the whole content is
// verified against the full digest before it is committed.
const partialDigestLength = 12

// PartialFile holds the content of an unfinished download next to its output
// path, so that a later run can continue it.
type PartialFile struct {
	*os.File
	target string
	size   int64
}

// OpenPartial opens the partial file of the content identified by dgst for the
// output path, creating it if it does not exist. The digest is part of the file
// name, so content left by a different blob is never picked up.
//
// A symbolic link at path is resolved, so the link itself is kept on commit.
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

	name := fmt.Sprintf("%s.%s.partial", target, dgst.Encoded()[:partialDigestLength])
	// the name is predictable, so do not follow a link planted at it
	if partialInfo, err := os.Lstat(name); err == nil && !partialInfo.Mode().IsRegular() {
		return nil, fmt.Errorf("partial file %s is not a regular file", name)
	} else if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}
	// no truncation or append mode: existing content is kept, and runs sharing
	// a partial file write the same bytes at the same offsets
	file, err := os.OpenFile(name, os.O_RDWR|os.O_CREATE, 0666)
	if err != nil {
		return nil, err
	}
	partialInfo, err := file.Stat()
	if err == nil && info != nil {
		err = file.Chmod(info.Mode().Perm())
	}
	if err != nil {
		_ = file.Close()
		return nil, err
	}
	return &PartialFile{File: file, target: target, size: partialInfo.Size()}, nil
}

// Size returns the number of bytes the file held when it was opened.
func (p *PartialFile) Size() int64 {
	return p.size
}

// Commit moves the file to the output path. The caller must have verified the
// content.
func (p *PartialFile) Commit() error {
	if err := p.Sync(); err != nil {
		return err
	}
	if err := p.Close(); err != nil {
		return err
	}
	return os.Rename(p.Name(), p.target)
}

// Discard closes and removes the file.
func (p *PartialFile) Discard() error {
	_ = p.Close()
	return os.Remove(p.Name())
}

// resolveRegular resolves symbolic links in path and ensures that it is either
// a regular file or missing, in which case the returned info is nil.
func resolveRegular(path string) (string, fs.FileInfo, error) {
	if _, err := os.Lstat(path); err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return path, nil, nil
		}
		return "", nil, err
	}
	target, err := filepath.EvalSymlinks(path)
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
