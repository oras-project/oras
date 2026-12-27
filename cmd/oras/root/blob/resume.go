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

package blob

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"

	ocispec "github.com/opencontainers/image-spec/specs-go/v1"
	"github.com/oras-project/oras-go/v3"
	"github.com/oras-project/oras-go/v3/content"
	"github.com/oras-project/oras-go/v3/errdef"
	"github.com/oras-project/oras-go/v3/registry"
	"github.com/oras-project/oras-go/v3/registry/remote/errcode"
	"github.com/sirupsen/logrus"
	oerrors "oras.land/oras/cmd/oras/internal/errors"
	"oras.land/oras/cmd/oras/internal/output"
)

// fsGroupHint explains why a directory on a Kubernetes volume can become
// writable by its group when a pod starts.
const fsGroupHint = "On a Kubernetes volume with `fsGroup`, Kubernetes makes the directory writable by the group whenever a pod mounts the volume, unless the pod sets `fsGroupChangePolicy: OnRootMismatch`."

// doResumableFetch fetches a blob to the output path, continuing from the
// partial file left by an interrupted run if there is one. src may be cached,
// while origin is the target behind the cache.
func (opts *fetchBlobOptions) doResumableFetch(ctx context.Context, src, origin oras.ReadOnlyTarget, logger logrus.FieldLogger) (ocispec.Descriptor, error) {
	desc, err := oras.Resolve(ctx, src, opts.Reference, oras.DefaultResolveOptions)
	if err != nil {
		return ocispec.Descriptor{}, err
	}
	partial, err := output.OpenPartial(desc.Digest)
	if errors.Is(err, output.ErrPartialInUse) {
		return ocispec.Descriptor{}, &oerrors.Error{
			Err:            fmt.Errorf("another run is already downloading %s", desc.Digest),
			Recommendation: "Wait for it to finish, or run the command without `--resume`.",
		}
	}
	if errors.Is(err, output.ErrPartialDirUnusable) {
		recommendation := fmt.Sprintf("Set %s to the absolute path of a directory that belongs to you and that other users cannot write to, or run the command without `--resume`.", output.PartialDirEnv)
		if errors.Is(err, output.ErrPartialDirShared) {
			recommendation += " " + fsGroupHint
		}
		return ocispec.Descriptor{}, &oerrors.Error{
			Err:            err,
			Recommendation: recommendation,
		}
	}
	if err != nil {
		return ocispec.Descriptor{}, err
	}
	defer func() { _ = partial.Close() }()

	offset := partial.Size()
	if offset > desc.Size {
		// not something a previous run could have left
		if err := partial.Truncate(0); err != nil {
			return ocispec.Descriptor{}, err
		}
		offset = 0
	}
	if _, err := partial.Seek(offset, io.SeekStart); err != nil {
		return ocispec.Descriptor{}, err
	}

	warn := func(err error) {
		logger.Warnf("cannot resume from byte %d, downloading the whole blob again: %v", offset, err)
	}
	var rangeErr error
	onFallback := warn
	if opts.TTY != nil {
		// the progress bar would overwrite the warning, so print it afterwards
		onFallback = func(err error) { rangeErr = err }
	}

	// open the remainder only after the existing content is hashed, so that the
	// connection does not sit idle meanwhile
	remainder := &lazyReader{open: func() (io.ReadCloser, error) {
		switch offset {
		case 0:
			return src.Fetch(ctx, desc)
		case desc.Size:
			return io.NopCloser(bytes.NewReader(nil)), nil
		default:
			return opts.fetchRemainder(ctx, src, origin, desc, offset, onFallback)
		}
	}}
	defer func() { _ = remainder.Close() }()

	reader := io.MultiReader(io.NewSectionReader(partial, 0, offset), remainder)
	err = opts.copyBlob(&skipWriter{w: partial, n: offset}, reader, desc)
	if rangeErr != nil {
		warn(rangeErr)
	}
	if err != nil {
		return ocispec.Descriptor{}, keepOrDiscard(partial, err)
	}
	if err := partial.Commit(ctx, opts.outputPath); err != nil {
		return ocispec.Descriptor{}, err
	}
	return desc, nil
}

// fetchRemainder returns the content of desc starting at offset, where
// 0 < offset < desc.Size.
//
// A cached blob is used without requesting it from the registry. Otherwise, if
// the remainder cannot be requested on its own, e.g. since the registry
// ignores range requests, it fetches the whole blob and skips the first offset
// bytes, so that the content already on disk is kept either way. onFallback is
// called with the reason if a range request was tried first.
func (opts *fetchBlobOptions) fetchRemainder(ctx context.Context, src, origin oras.ReadOnlyTarget, desc ocispec.Descriptor, offset int64, onFallback func(error)) (io.ReadCloser, error) {
	if rc, err := opts.FetchCached(ctx, desc); err == nil {
		if seeker, ok := rc.(io.Seeker); ok {
			_, err = seeker.Seek(offset, io.SeekStart)
		} else {
			_, err = io.CopyN(io.Discard, rc, offset)
		}
		if err != nil {
			_ = rc.Close()
			return nil, err
		}
		return rc, nil
	}
	if ranged, ok := origin.(registry.BlobFetchAt); ok {
		rc, err := ranged.FetchAt(ctx, desc, offset)
		if err == nil {
			return rc, nil
		}
		if !canFetchWhole(ctx, err) {
			return nil, err
		}
		onFallback(err)
	}

	rc, err := src.Fetch(ctx, desc)
	if err != nil {
		return nil, err
	}
	// do not seek, since that would send another range request
	if _, err := io.CopyN(io.Discard, rc, offset); err != nil {
		_ = rc.Close()
		return nil, err
	}
	return rc, nil
}

// canFetchWhole reports whether fetching the whole blob is worth trying after a
// range request failed with err. It is not if the whole blob would likely fail
// as well, or if running the command again could still resume.
func canFetchWhole(ctx context.Context, err error) bool {
	if ctx.Err() != nil {
		return false
	}
	var respErr *errcode.ErrorResponse
	if errors.As(err, &respErr) {
		return respErr.StatusCode == http.StatusRequestedRangeNotSatisfiable
	}
	var urlErr *url.Error // no response, e.g. the connection failed
	if errors.As(err, &urlErr) {
		return false
	}
	// what is left are responses that do not honor the requested range, which
	// oras-go reports without a dedicated error. This includes a wrong digest
	// header on the range response: the whole blob is still verified on fetch,
	// and retrying the range request would fail the same way.
	return !errors.Is(err, errdef.ErrNotFound)
}

// errFetch marks an error from requesting the content, as opposed to
// verifying it, so the partial file is kept.
type errFetch struct{ err error }

func (e *errFetch) Error() string { return e.err.Error() }
func (e *errFetch) Unwrap() error { return e.err }

// keepOrDiscard handles the partial file of a fetch that failed with fetchErr.
// Content known to be wrong is removed, anything else is kept for the next run.
func keepOrDiscard(partial *output.PartialFile, fetchErr error) error {
	var fe *errFetch
	if !errors.As(fetchErr, &fe) &&
		(errors.Is(fetchErr, content.ErrMismatchedDigest) || errors.Is(fetchErr, content.ErrTrailingData)) {
		return errors.Join(fetchErr, partial.Discard())
	}
	info, err := partial.Stat()
	if err != nil {
		return errors.Join(fetchErr, err)
	}
	if info.Size() == 0 {
		return errors.Join(fetchErr, partial.Discard())
	}
	return &oerrors.Error{
		Err:            fetchErr,
		Recommendation: fmt.Sprintf("%d bytes are kept in %s. Run the same command again to resume.", info.Size(), partial.Name()),
	}
}

// lazyReader opens the underlying reader on the first read.
type lazyReader struct {
	open func() (io.ReadCloser, error)
	rc   io.ReadCloser
	err  error
}

func (r *lazyReader) Read(p []byte) (int, error) {
	if r.rc == nil && r.err == nil {
		r.rc, r.err = r.open()
		if r.err != nil {
			r.err = &errFetch{r.err}
		}
	}
	if r.err != nil {
		return 0, r.err
	}
	return r.rc.Read(p)
}

func (r *lazyReader) Close() error {
	if r.rc == nil {
		return nil
	}
	return r.rc.Close()
}

// skipWriter drops the first n bytes and writes the rest to w.
type skipWriter struct {
	w io.Writer
	n int64
}

func (s *skipWriter) Write(p []byte) (int, error) {
	skipped := int(min(s.n, int64(len(p))))
	s.n -= int64(skipped)
	if skipped == len(p) {
		return skipped, nil
	}
	written, err := s.w.Write(p[skipped:])
	return skipped + written, err
}
