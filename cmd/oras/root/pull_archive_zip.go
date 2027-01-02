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
	"archive/tar"
	"archive/zip"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"path"
	"strings"
	"time"

	"github.com/opencontainers/go-digest"
	"github.com/oras-project/oras-go/v3/content"
	"github.com/oras-project/oras-go/v3/errdef"
	"oras.land/oras/cmd/oras/internal/display/status"
)

// ZIP's DOS timestamp starts in 1980. January 2 stays in range even when
// midnight UTC is converted to local time west of UTC.
const zipEpoch = 315619200 // 1980-01-02 00:00:00 UTC

type pullZIP struct {
	ctx   context.Context
	w     *zip.Writer
	files map[string]digest.Digest
	dirs  map[string]bool // false for implicit parents, true for explicit entries
}

// writePullZIP streams items in name order. Within a packed directory the
// layer digest fixes the tar order, so its members can be written as read.
func writePullZIP(ctx context.Context, w io.Writer, src content.Fetcher, items []archiveItem, limit int64, handler status.PullHandler) (err error) {
	z := pullZIP{ctx: ctx, w: zip.NewWriter(w), files: make(map[string]digest.Digest), dirs: make(map[string]bool)}
	defer func() { err = errors.Join(err, z.w.Close()) }()
	for _, item := range items {
		if err := z.ctx.Err(); err != nil {
			return err
		}
		if dir, ok := strings.CutSuffix(item.name, "/"); ok {
			if err := z.add(dir, fs.ModeDir|0755, nil); err != nil {
				return err
			}
			continue
		}
		if err := handler.OnNodeDownloading(item.desc); err != nil {
			return err
		}
		if err := z.copy(src, item, limit); err != nil {
			return fmt.Errorf("archive %q: %w", item.name, err)
		}
		if err := handler.OnNodeDownloaded(item.desc); err != nil {
			return err
		}
	}
	return z.ctx.Err()
}

func (z *pullZIP) copy(src content.Fetcher, item archiveItem, limit int64) (err error) {
	rc, err := src.Fetch(z.ctx, item.desc)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, rc.Close()) }()
	r := content.NewVerifyReader(rc, item.desc)
	if item.unpack {
		if err := z.directory(item.name, item.checksum, r, limit); err != nil {
			return fmt.Errorf("failed to extract tar to %s: %w", item.name, err)
		}
	} else if err := z.add(item.name, 0644, r); err != nil {
		return err
	}
	return r.Verify()
}

func (z *pullZIP) add(name string, mode fs.FileMode, r io.Reader) error {
	if name == "." && mode.IsDir() {
		return nil
	}
	for parent := path.Dir(name); parent != "."; parent = path.Dir(parent) {
		if _, ok := z.files[parent]; ok {
			return fmt.Errorf("archive entry %q is below file %q", name, parent)
		}
		if _, ok := z.dirs[parent]; ok {
			break
		}
		z.dirs[parent] = false
	}
	previous, file := z.files[name]
	explicit, dir := z.dirs[name]
	if file && mode.IsDir() || dir && !mode.IsDir() {
		return fmt.Errorf("archive entry %q is both a file and a directory", name)
	}
	if explicit {
		return nil
	}
	header := &zip.FileHeader{Name: name, Method: zip.Deflate, Modified: time.Unix(zipEpoch, 0).UTC()}
	header.SetMode(mode)
	if mode.IsDir() {
		z.dirs[name] = true
		header.Name += "/"
		header.Method = zip.Store
		_, err := z.w.CreateHeader(header)
		return err
	}

	// Tar members have no individual digest. Compare their actual contents
	// with any earlier entry, including files from a different layer.
	d := digest.Canonical.Digester()
	var dst io.Writer = d.Hash()
	if !file {
		w, err := z.w.CreateHeader(header)
		if err != nil {
			return err
		}
		dst = io.MultiWriter(w, dst)
	}
	if _, err := io.Copy(dst, archiveReader{z.ctx, r}); err != nil {
		return err
	}
	if file && previous != d.Digest() {
		return fmt.Errorf("conflicting archive entries for %q", name)
	}
	z.files[name] = d.Digest()
	return nil
}

// Check cancellation even while expanding a sparse file without network I/O.
type archiveReader struct {
	ctx context.Context
	r   io.Reader
}

func (r archiveReader) Read(p []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	return r.r.Read(p)
}

func (z *pullZIP) directory(base, checksum string, r io.Reader, limit int64) (err error) {
	gz, err := gzip.NewReader(r)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, gz.Close()) }()
	var stream io.Reader = gz
	var verifier digest.Verifier
	if checksum != "" {
		d, err := digest.Parse(checksum)
		if err != nil {
			return err
		}
		verifier = d.Verifier()
		stream = io.TeeReader(stream, verifier)
	}
	// Count the tar stream (including headers and padding) separately from
	// logical sizes, which include holes that archive/tar fills with zeros.
	unpacked := &archiveTarReader{r: archiveReader{z.ctx, stream}, limit: limit}
	remaining := limit
	tr := tar.NewReader(unpacked)
	if err := z.add(base, fs.ModeDir|0755, nil); err != nil {
		return err
	}
	for {
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return err
		}
		if limit > 0 {
			if h.Size < 0 || h.Size > remaining {
				return errdef.ErrSizeExceedsLimit
			}
			remaining -= h.Size
		}
		name, err := archiveName(h.Name, h.Typeflag == tar.TypeDir)
		if err != nil {
			return err
		}
		if name == base && h.Typeflag != tar.TypeDir {
			return fmt.Errorf("entry %q replaces the extraction directory %q", h.Name, base)
		}
		if base != "." && name != base && !strings.HasPrefix(name, base+"/") {
			return fmt.Errorf("directory entry %q is outside %q", h.Name, base)
		}
		mode := fs.FileMode(0644)
		switch h.Typeflag {
		case tar.TypeDir:
			mode = fs.ModeDir | 0755
		case tar.TypeReg, tar.TypeGNUSparse:
			if h.Mode&0111 != 0 {
				mode = 0755
			}
		default:
			return fmt.Errorf("unsupported directory entry type %q for %q: ZIP output supports regular files and directories", h.Typeflag, h.Name)
		}
		if err := z.add(name, mode, tr); err != nil {
			return err
		}
	}
	// Ignore bytes after the tar end marker, but include them in the digest
	// and read through the gzip trailer even without a directory checksum.
	if _, err := io.Copy(io.Discard, unpacked); err != nil {
		return err
	}
	if verifier != nil && !verifier.Verified() {
		return errors.New("directory content digest mismatch")
	}
	return nil
}

type archiveTarReader struct {
	r     io.Reader
	limit int64
	read  int64
}

func (r *archiveTarReader) Read(p []byte) (int, error) {
	if r.limit > 0 && int64(len(p)) > r.limit-r.read {
		// Probe one byte past the limit to distinguish exact EOF.
		p = p[:r.limit-r.read+1]
	}
	n, err := r.r.Read(p)
	r.read += int64(n)
	if r.limit > 0 && r.read > r.limit {
		return 0, errdef.ErrSizeExceedsLimit
	}
	return n, err
}
