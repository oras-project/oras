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
	"net/http/httptest"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"

	"oras.land/oras/cmd/oras/internal/display/status"

	"github.com/opencontainers/go-digest"
	ocispec "github.com/opencontainers/image-spec/specs-go/v1"
	"github.com/oras-project/oras-go/v3"
	"github.com/oras-project/oras-go/v3/content/memory"
	"github.com/oras-project/oras-go/v3/errdef"
	"github.com/oras-project/oras-go/v3/registry"
	"github.com/oras-project/oras-go/v3/registry/remote"
	"github.com/oras-project/oras-go/v3/registry/remote/errcode"
	"github.com/oras-project/oras-go/v3/registry/remote/policy"
	"github.com/oras-project/oras-go/v3/registry/remote/properties"
	"oras.land/oras/cmd/oras/internal/display/status/console"
	oerrors "oras.land/oras/cmd/oras/internal/errors"
	"oras.land/oras/cmd/oras/internal/output"
	"oras.land/oras/internal/testutils"
)

func Test_pushBlobOptions_doPush(t *testing.T) {
	// prepare
	reader, device, err := testutils.NewPipe()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = device.Close() }()
	src := memory.New()
	content := []byte("test")
	r := bytes.NewReader(content)
	desc := ocispec.Descriptor{
		MediaType: "application/octet-stream",
		Digest:    digest.FromBytes(content),
		Size:      int64(len(content)),
	}
	var opts pushBlobOptions
	opts.TTY = console.NewFileTerminal(device)
	// test
	err = doPush(context.Background(), status.NewTTYBlobPushHandler(opts.TTY, desc), src, desc, r)
	if err != nil {
		t.Fatal(err)
	}
	// validate
	if err = testutils.MatchPipe(reader, device, "Uploaded", desc.MediaType, "100.00%", desc.Digest.String()); err != nil {
		t.Fatal(err)
	}
}

// failingStatusHandler returns uploadingErr before the blob is uploaded and
// stopErr when tracking stops.
type failingStatusHandler struct {
	status.DiscardHandler
	uploadingErr error
	stopErr      error
}

func (h *failingStatusHandler) TrackTarget(gt oras.GraphTarget) (oras.GraphTarget, status.StopTrackTargetFunc, error) {
	return gt, func() error { return h.stopErr }, nil
}

func (h *failingStatusHandler) OnBlobUploading() error {
	return h.uploadingErr
}

func Test_doPush_stopTrackingError(t *testing.T) {
	content := []byte("test")
	desc := ocispec.Descriptor{
		MediaType: "application/octet-stream",
		Digest:    digest.FromBytes(content),
		Size:      int64(len(content)),
	}
	uploadingErr, stopErr := errors.New("uploading failed"), errors.New("stop failed")
	for _, tt := range []struct {
		name    string
		handler *failingStatusHandler
		wantErr error
	}{
		{"stop fails", &failingStatusHandler{stopErr: stopErr}, stopErr},
		{"push and stop fail", &failingStatusHandler{uploadingErr: uploadingErr, stopErr: stopErr}, uploadingErr},
	} {
		t.Run(tt.name, func(t *testing.T) {
			err := doPush(context.Background(), tt.handler, memory.New(), desc, bytes.NewReader(content))
			if !errors.Is(err, tt.wantErr) {
				t.Errorf("doPush() error = %v, want %v", err, tt.wantErr)
			}
		})
	}
}

// wrappingStatusHandler wraps the target like the progress output of a terminal
// does, which hides that it is a repository.
type wrappingStatusHandler struct {
	status.DiscardHandler
}

func (wrappingStatusHandler) TrackTarget(gt oras.GraphTarget) (oras.GraphTarget, status.StopTrackTargetFunc, error) {
	return struct{ oras.GraphTarget }{gt}, func() error { return nil }, nil
}

// Test_doPush_mirror checks that content is pushed unless the registry itself
// has it, since a push does not go to the mirrors.
func Test_doPush_mirror(t *testing.T) {
	content := []byte("{}")
	dgst := digest.FromBytes(content)
	// serve starts a registry, which has content as kind ("blobs" or "manifests")
	// if hasContent is true, and returns its host and a function that reports
	// whether content was uploaded to it.
	serve := func(t *testing.T, kind string, hasContent bool) (string, func() bool) {
		t.Helper()
		var uploaded atomic.Bool
		ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Docker-Content-Digest", dgst.String())
			switch {
			case r.Method == http.MethodHead && hasContent && r.URL.Path == "/v2/test/"+kind+"/"+dgst.String():
				w.Header().Set("Content-Type", ocispec.MediaTypeImageManifest)
				w.Header().Set("Content-Length", strconv.Itoa(len(content)))
			case r.Method == http.MethodPost:
				w.Header().Set("Location", "/v2/test/blobs/uploads/session")
				w.WriteHeader(http.StatusAccepted)
			case r.Method == http.MethodPut:
				uploaded.Store(true)
				w.WriteHeader(http.StatusCreated)
			default:
				w.WriteHeader(http.StatusNotFound)
			}
		}))
		t.Cleanup(ts.Close)
		return strings.TrimPrefix(ts.URL, "http://"), uploaded.Load
	}

	for _, tt := range []struct {
		name       string
		mediaType  string
		kind       string
		inRegistry bool
		wantUpload bool
	}{
		{"blob only in the mirror", ocispec.MediaTypeImageLayer, "blobs", false, true},
		{"blob in both", ocispec.MediaTypeImageLayer, "blobs", true, false},
		{"manifest only in the mirror", ocispec.MediaTypeImageManifest, "manifests", false, true},
		{"manifest in both", ocispec.MediaTypeImageManifest, "manifests", true, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			host, uploaded := serve(t, tt.kind, tt.inRegistry)
			mirror, uploadedToMirror := serve(t, tt.kind, true)
			repo, err := remote.NewClientBuilder().NewRepository(&properties.Registry{
				Reference: properties.Reference{Registry: host, Repository: "test"},
				Transport: properties.Transport{PlainHTTP: true},
				Mirrors:   []properties.Mirror{{Location: mirror, Transport: properties.Transport{PlainHTTP: true}}},
			})
			if err != nil {
				t.Fatal(err)
			}
			desc := ocispec.Descriptor{MediaType: tt.mediaType, Digest: dgst, Size: int64(len(content))}
			if err := doPush(t.Context(), wrappingStatusHandler{}, repo, desc, bytes.NewReader(content)); err != nil {
				t.Fatalf("doPush() error = %v", err)
			}
			if got := uploaded(); got != tt.wantUpload {
				t.Errorf("uploaded to the registry = %v, want %v", got, tt.wantUpload)
			}
			if uploadedToMirror() {
				t.Error("uploaded to the mirror")
			}
		})
	}
}

func Test_doUnsafePush(t *testing.T) {
	ctx := context.Background()
	content := []byte("streamed from stdin")
	want := ocispec.Descriptor{
		MediaType: ocispec.MediaTypeImageLayer,
		Digest:    digest.FromBytes(content),
		Size:      int64(len(content)),
	}
	unknown := ocispec.Descriptor{MediaType: ocispec.MediaTypeImageLayer, Size: -1}

	// Unknown size and digest: both are computed while writing.
	store := memory.New()
	got, exists, err := doUnsafePush(ctx, store, unknown, bytes.NewReader(content))
	if err != nil {
		t.Fatal("doUnsafePush() error =", err)
	}
	if exists || got.Digest != want.Digest || got.Size != want.Size || got.MediaType != want.MediaType {
		t.Fatalf("doUnsafePush() = %v, %v, want %v, false", got, exists, want)
	}
	if ok, err := store.Exists(ctx, want); err != nil || !ok {
		t.Fatalf("pushed content not found in target: exists=%v err=%v", ok, err)
	}

	// The same content again: reported as existing, not as an error.
	got, exists, err = doUnsafePush(ctx, store, unknown, bytes.NewReader(content))
	if err != nil || !exists || got.Digest != want.Digest {
		t.Fatalf("doUnsafePush() of existing content = %v, %v, %v, want %v, true, nil", got, exists, err, want)
	}

	// A supplied digest or size is verified.
	for name, expected := range map[string]ocispec.Descriptor{
		"digest":       {MediaType: ocispec.MediaTypeImageLayer, Digest: digest.FromString("other"), Size: -1},
		"size":         {MediaType: ocispec.MediaTypeImageLayer, Size: int64(len(content)) + 1},
		"size (short)": {MediaType: ocispec.MediaTypeImageLayer, Size: int64(len(content)) - 1},
	} {
		name := strings.TrimSuffix(name, " (short)")
		_, _, err := doUnsafePush(ctx, memory.New(), expected, bytes.NewReader(content))
		if err == nil || !strings.Contains(err.Error(), "does not match the "+name) {
			t.Errorf("doUnsafePush() with a mismatched %s: error = %v, want one naming the %s", name, err, name)
		}
	}
}

// pushOnlyTarget is an oras.GraphTarget without content.UnsafePusher.
type pushOnlyTarget struct {
	oras.GraphTarget
}

func Test_doUnsafePush_unsupported(t *testing.T) {
	_, _, err := doUnsafePush(context.Background(), pushOnlyTarget{memory.New()},
		ocispec.Descriptor{MediaType: ocispec.MediaTypeImageLayer, Size: -1}, bytes.NewReader([]byte("x")))
	if !errors.Is(err, errUnsafePushUnsupported) {
		t.Fatalf("doUnsafePush() error = %v, want %v", err, errUnsafePushUnsupported)
	}
}

// failingUnsafePusher fails every UnsafePush with err.
type failingUnsafePusher struct {
	oras.GraphTarget
	err error
}

func (f failingUnsafePusher) UnsafePush(context.Context, ocispec.Descriptor, io.Reader) (ocispec.Descriptor, error) {
	return ocispec.Descriptor{}, f.err
}

func Test_doUnsafePush_failures(t *testing.T) {
	for name, tc := range map[string]struct {
		err            error
		recommendation string
	}{
		"size limit":       {fmt.Errorf("push: %w", errdef.ErrSizeExceedsLimit), "limited to 4 GiB"},
		"registry failure": {errors.New("chunked upload not supported"), "does not support chunked uploads"},
	} {
		t.Run(name, func(t *testing.T) {
			_, _, err := doUnsafePush(context.Background(), failingUnsafePusher{memory.New(), tc.err},
				ocispec.Descriptor{MediaType: ocispec.MediaTypeImageLayer, Size: -1}, bytes.NewReader([]byte("x")))
			var oerr *oerrors.Error
			if !errors.Is(err, tc.err) || !errors.As(err, &oerr) || !strings.Contains(oerr.Recommendation, tc.recommendation) {
				t.Fatalf("doUnsafePush() error = %v, want %v with a recommendation containing %q", err, tc.err, tc.recommendation)
			}
		})
	}
}

func Test_isStreamed(t *testing.T) {
	d := digest.FromString("x")
	for _, tc := range []struct {
		desc ocispec.Descriptor
		want bool
	}{
		{ocispec.Descriptor{Size: -1}, true},
		{ocispec.Descriptor{Size: -1, Digest: d}, true},
		{ocispec.Descriptor{Size: 1}, true},
		{ocispec.Descriptor{Size: 1, Digest: d}, false},
		{ocispec.Descriptor{Size: 0, Digest: d}, false},
	} {
		if got := isStreamed(tc.desc); got != tc.want {
			t.Errorf("isStreamed(%v) = %v, want %v", tc.desc, got, tc.want)
		}
	}
}

// fakeRepository is a remote-like target whose blob store only resolves.
type fakeRepository struct {
	*memory.Store
	blobs fakeBlobStore
}

func (r fakeRepository) Blobs() registry.BlobStore { return r.blobs }

func (r fakeRepository) Manifests() registry.ManifestStore { return nil }

type fakeBlobStore struct {
	registry.BlobStore
	existing ocispec.Descriptor
	err      error
}

func (b fakeBlobStore) Resolve(_ context.Context, reference string) (ocispec.Descriptor, error) {
	if b.err != nil {
		return ocispec.Descriptor{}, b.err
	}
	if reference == b.existing.Digest.String() {
		return b.existing, nil
	}
	return ocispec.Descriptor{}, errdef.ErrNotFound
}

func Test_pushStreamed(t *testing.T) {
	ctx := context.Background()
	content := []byte("streamed from stdin")
	existing := ocispec.Descriptor{MediaType: "application/octet-stream", Digest: digest.FromBytes(content), Size: int64(len(content))}
	expected := ocispec.Descriptor{MediaType: ocispec.MediaTypeImageLayer, Digest: existing.Digest, Size: -1}

	// A blob already in the repository is reported without reading stdin.
	reader := bytes.NewReader(content)
	repo := fakeRepository{Store: memory.New(), blobs: fakeBlobStore{existing: existing}}
	got, exists, err := pushStreamed(ctx, repo, expected, reader)
	if err != nil || !exists || got.Size != existing.Size || got.MediaType != expected.MediaType {
		t.Fatalf("pushStreamed() = %v, %v, %v, want an existing blob of size %d with media type %s", got, exists, err, existing.Size, expected.MediaType)
	}
	if reader.Len() != len(content) {
		t.Fatal("pushStreamed() read stdin for an existing blob")
	}

	// A missing blob is pushed.
	repo.blobs = fakeBlobStore{existing: ocispec.Descriptor{Digest: digest.FromString("other")}}
	if got, exists, err = pushStreamed(ctx, repo, expected, bytes.NewReader(content)); err != nil || exists || got.Size != existing.Size {
		t.Fatalf("pushStreamed() of a new blob = %v, %v, %v", got, exists, err)
	}

	// A failing check is an error, not a push.
	repo.blobs = fakeBlobStore{err: errors.New("unauthorized")}
	if _, _, err = pushStreamed(ctx, repo, expected, bytes.NewReader(content)); err == nil || !strings.Contains(err.Error(), "unauthorized") {
		t.Fatalf("pushStreamed() with a failing check: error = %v, want unauthorized", err)
	}

	// Without a digest there is nothing to check.
	repo.blobs = fakeBlobStore{err: errors.New("must not be called")}
	if _, _, err = pushStreamed(ctx, repo, ocispec.Descriptor{MediaType: ocispec.MediaTypeImageLayer, Size: -1}, bytes.NewReader(content)); err != nil {
		t.Fatalf("pushStreamed() without a digest: error = %v", err)
	}
}

// Test_pushStreamed_manifest checks that a manifest is looked up where it is
// stored, apart from the blobs, and that a policy requiring signatures does not
// refuse a new one, which cannot be signed before it is pushed.
func Test_pushStreamed_manifest(t *testing.T) {
	content := []byte("{}")
	dgst := digest.FromBytes(content)
	evaluator, err := policy.NewEvaluator(&policy.Policy{
		Default: policy.PolicyRequirements{&policy.PRSignedBy{KeyType: "GPGKeys", KeyPath: "key.gpg"}},
	})
	if err != nil {
		t.Fatal(err)
	}

	for _, tt := range []struct {
		name       string
		kind       string
		wantExists bool
	}{
		{"only a blob", "blobs", false},
		{"only a manifest", "manifests", true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var pushed atomic.Bool
			ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Docker-Content-Digest", dgst.String())
				switch {
				case r.Method == http.MethodHead && r.URL.Path == "/v2/test/"+tt.kind+"/"+dgst.String():
					w.Header().Set("Content-Type", ocispec.MediaTypeImageManifest)
					w.Header().Set("Content-Length", strconv.Itoa(len(content)))
				case r.Method == http.MethodPut && r.URL.Path == "/v2/test/manifests/"+dgst.String():
					pushed.Store(true)
					w.WriteHeader(http.StatusCreated)
				default:
					w.WriteHeader(http.StatusNotFound)
				}
			}))
			defer ts.Close()
			builder := remote.NewClientBuilder()
			builder.PolicyEvaluator = evaluator
			repo, err := builder.NewRepository(&properties.Registry{
				Reference: properties.Reference{Registry: strings.TrimPrefix(ts.URL, "http://"), Repository: "test"},
				Transport: properties.Transport{PlainHTTP: true},
			})
			if err != nil {
				t.Fatal(err)
			}

			expected := ocispec.Descriptor{MediaType: ocispec.MediaTypeImageManifest, Digest: dgst, Size: -1}
			got, exists, err := pushStreamed(t.Context(), repo, expected, bytes.NewReader(content))
			if err != nil {
				t.Fatalf("pushStreamed() error = %v", err)
			}
			if exists != tt.wantExists || got.Digest != dgst || got.Size != int64(len(content)) {
				t.Errorf("pushStreamed() = %v, %v, want exists = %v", got, exists, tt.wantExists)
			}
			if pushed.Load() == tt.wantExists {
				t.Errorf("pushed = %v, want %v", pushed.Load(), !tt.wantExists)
			}
		})
	}
}

// A truncated registry response also wraps io.ErrUnexpectedEOF; without a
// supplied size it must not be reported as a size mismatch.
func Test_doUnsafePush_truncatedResponse(t *testing.T) {
	_, _, err := doUnsafePush(context.Background(), failingUnsafePusher{memory.New(), fmt.Errorf("PATCH: %w", io.ErrUnexpectedEOF)},
		ocispec.Descriptor{MediaType: ocispec.MediaTypeImageLayer, Size: -1}, bytes.NewReader([]byte("x")))
	if err == nil || strings.Contains(err.Error(), "does not match the size") || !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Fatalf("doUnsafePush() error = %v, want the registry error, not a size mismatch", err)
	}
}

// A registry failure is not reported as a stdin mismatch, even with a size.
func Test_doUnsafePush_registryFailureWithSize(t *testing.T) {
	for name, err := range map[string]error{
		"connection cut short": &url.Error{Op: "Patch", URL: "http://registry/v2/", Err: io.ErrUnexpectedEOF},
		"error response":       fmt.Errorf("push: %w", &errcode.ErrorResponse{Method: "PUT", StatusCode: 400, Errors: errcode.Errors{{Code: errcode.ErrorCodeDigestInvalid}}}),
	} {
		t.Run(name, func(t *testing.T) {
			_, _, got := doUnsafePush(context.Background(), failingUnsafePusher{memory.New(), err},
				ocispec.Descriptor{MediaType: ocispec.MediaTypeImageLayer, Size: 5}, bytes.NewReader([]byte("x")))
			if got == nil || strings.Contains(got.Error(), "does not match") || !strings.Contains(got.Error(), "failed to stream stdin to destination") {
				t.Fatalf("doUnsafePush() error = %v, want a registry failure", got)
			}
		})
	}
}

func Test_reportStreamed(t *testing.T) {
	desc := ocispec.Descriptor{MediaType: ocispec.MediaTypeImageLayer, Digest: digest.FromString("x"), Size: 1}
	for _, tc := range []struct {
		exists bool
		want   string
	}{{false, "Uploaded"}, {true, "Exists"}} {
		var statusOut bytes.Buffer
		printer := output.NewPrinter(io.Discard, &statusOut)
		printer.Verbose = true // as `oras blob push` sets it for unnamed blobs
		if _, err := reportStreamed(printer, false, false, desc, tc.exists); err != nil {
			t.Fatal(err)
		}
		if !strings.HasPrefix(statusOut.String(), tc.want) {
			t.Errorf("reportStreamed(exists=%v) printed status %q, want a line starting with %q", tc.exists, statusOut.String(), tc.want)
		}
	}
}

func Test_pushCmd_negativeSize(t *testing.T) {
	for _, tc := range []struct {
		name string
		args []string
	}{
		{"stdin", []string{"--size=-5", "localhost:5000/hello", "-"}},
		{"file", []string{"--size=-5", "localhost:5000/hello", "hi.txt"}},
		{"explicit -1", []string{"--size=-1", "localhost:5000/hello", "-"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cmd := pushCmd()
			cmd.SetArgs(tc.args)
			cmd.SetOut(io.Discard)
			cmd.SetErr(io.Discard)
			err := cmd.Execute()
			var oerr *oerrors.Error
			if !errors.As(err, &oerr) || !strings.Contains(err.Error(), "invalid --size") {
				t.Fatalf("Execute() error = %v, want an invalid --size error", err)
			}
		})
	}
}

// Test_pushCmd_registryRejectsChunks checks that the recommendation for a
// registry without chunked upload support reaches the user when the registry
// rejects a PATCH, as Google Artifact Registry does for the second chunk.
func Test_pushCmd_registryRejectsChunks(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/v2/test/blobs/uploads/":
			w.Header().Set("Location", "/v2/test/blobs/uploads/session")
			w.WriteHeader(http.StatusAccepted)
		case r.Method == http.MethodPatch, r.Method == http.MethodDelete:
			_, _ = io.Copy(io.Discard, r.Body)
			w.WriteHeader(http.StatusMethodNotAllowed)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer ts.Close()
	u, err := url.Parse(ts.URL)
	if err != nil {
		t.Fatal(err)
	}

	// More than the default 8 MiB monolithic limit, so the push is chunked.
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	go func() {
		_, _ = io.Copy(w, io.LimitReader(zeroReader{}, 9<<20))
		_ = w.Close()
	}()
	oldStdin := os.Stdin
	os.Stdin = r
	defer func() {
		os.Stdin = oldStdin
		_ = r.Close()
	}()

	cmd := pushCmd()
	cmd.SetArgs([]string{"--plain-http", u.Host + "/test", "-"})
	cmd.SetOut(io.Discard)
	cmd.SetErr(io.Discard)
	err = cmd.Execute()
	if err == nil {
		t.Fatal("Execute() error = nil, want a registry error")
	}
	if !strings.Contains(err.Error(), "405") {
		t.Errorf("Execute() error = %v, want the 405 from the registry", err)
	}
	if want := "does not support chunked uploads"; !strings.Contains(err.Error(), want) {
		t.Errorf("Execute() error = %q, want it to contain the recommendation %q", err, want)
	}
}

// chunkMinRegistry serves blob uploads and advertises a minimum chunk size
// above the limit the registry client accepts by default.
func chunkMinRegistry(t *testing.T, minLength int64, patches *atomic.Int32) *url.URL {
	t.Helper()
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		const location = "/v2/test/blobs/uploads/session"
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/v2/test/blobs/uploads/":
			w.Header().Set("Location", location)
			w.Header().Set("OCI-Chunk-Min-Length", strconv.FormatInt(minLength, 10))
			w.WriteHeader(http.StatusAccepted)
		case r.Method == http.MethodPatch && r.URL.Path == location:
			patches.Add(1)
			n, _ := io.Copy(io.Discard, r.Body)
			start, _ := strconv.ParseInt(strings.TrimPrefix(strings.SplitN(r.Header.Get("Content-Range"), "-", 2)[0], "bytes "), 10, 64)
			w.Header().Set("Location", location)
			w.Header().Set("Range", fmt.Sprintf("0-%d", start+n-1))
			w.WriteHeader(http.StatusAccepted)
		case r.Method == http.MethodPut && r.URL.Path == location:
			_, _ = io.Copy(io.Discard, r.Body)
			w.Header().Set("Docker-Content-Digest", r.URL.Query().Get("digest"))
			w.WriteHeader(http.StatusCreated)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(ts.Close)
	u, err := url.Parse(ts.URL)
	if err != nil {
		t.Fatal(err)
	}
	return u
}

// stdinOf replaces os.Stdin with a pipe that supplies size zero bytes.
func stdinOf(t *testing.T, size int64) {
	t.Helper()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	go func() {
		_, _ = io.Copy(w, io.LimitReader(zeroReader{}, size))
		_ = w.Close()
	}()
	oldStdin := os.Stdin
	os.Stdin = r
	t.Cleanup(func() {
		os.Stdin = oldStdin
		_ = r.Close()
	})
}

// Test_pushCmd_chunkSize checks that --chunk-size lets a stream from stdin go
// to a registry that requires chunks larger than the client's default limit.
func Test_pushCmd_chunkSize(t *testing.T) {
	const minLength = 64 << 20
	var patches atomic.Int32
	u := chunkMinRegistry(t, minLength, &patches)

	t.Run("without the flag the push fails", func(t *testing.T) {
		stdinOf(t, 9<<20)
		cmd := pushCmd()
		cmd.SetArgs([]string{"--plain-http", u.Host + "/test", "-"})
		cmd.SetOut(io.Discard)
		cmd.SetErr(io.Discard)
		err := cmd.Execute()
		if err == nil || !strings.Contains(err.Error(), "exceeds limit") {
			t.Fatalf("Execute() error = %v, want the advertised minimum chunk size to exceed the limit", err)
		}
		var oerr *oerrors.Error
		if !errors.As(err, &oerr) || !strings.Contains(oerr.Recommendation, "--chunk-size 64MiB") {
			t.Errorf("Execute() error = %v, want a recommendation of --chunk-size 64MiB", err)
		}
	})

	t.Run("with the flag the push succeeds", func(t *testing.T) {
		stdinOf(t, 9<<20)
		cmd := pushCmd()
		cmd.SetArgs([]string{"--plain-http", "--chunk-size", "64MiB", u.Host + "/test", "-"})
		cmd.SetOut(io.Discard)
		cmd.SetErr(io.Discard)
		if err := cmd.Execute(); err != nil {
			t.Fatalf("Execute() error = %v, want nil", err)
		}
	})
}

func Test_pushCmd_chunkSizeWithoutStdin(t *testing.T) {
	cmd := pushCmd()
	cmd.SetArgs([]string{"--chunk-size", "64MiB", "localhost:5000/hello", "hi.txt"})
	cmd.SetOut(io.Discard)
	cmd.SetErr(io.Discard)
	err := cmd.Execute()
	if err == nil || !strings.Contains(err.Error(), `--chunk-size requires "-" as the file argument`) {
		t.Fatalf("Execute() error = %v, want --chunk-size to require stdin", err)
	}
}

func Test_pushCmd_invalidChunkSize(t *testing.T) {
	for _, value := range []string{"0", "-1MiB", "64MB", "lots"} {
		t.Run(value, func(t *testing.T) {
			cmd := pushCmd()
			cmd.SetArgs([]string{"--chunk-size=" + value, "localhost:5000/hello", "-"})
			cmd.SetOut(io.Discard)
			cmd.SetErr(io.Discard)
			err := cmd.Execute()
			if err == nil || !strings.Contains(err.Error(), "chunk-size") {
				t.Fatalf("Execute() error = %v, want an invalid --chunk-size error", err)
			}
		})
	}
}

func Test_pushCmd_chunkSizeMoreThanOneChunk(t *testing.T) {
	const minLength = 64 << 20
	var patches atomic.Int32
	u := chunkMinRegistry(t, minLength, &patches)
	stdinOf(t, minLength+1<<20)
	cmd := pushCmd()
	cmd.SetArgs([]string{"--plain-http", "--chunk-size", "64MiB", u.Host + "/test", "-"})
	cmd.SetOut(io.Discard)
	cmd.SetErr(io.Discard)
	if err := cmd.Execute(); err != nil {
		t.Fatalf("Execute() error = %v, want nil", err)
	}
	if got := patches.Load(); got < 1 {
		t.Errorf("got %d PATCH requests, want the stream to be uploaded in chunks", got)
	}
}

func Test_pushCmd_chunkSizeWithOCILayout(t *testing.T) {
	cmd := pushCmd()
	cmd.SetArgs([]string{"--chunk-size", "64MiB", "--oci-layout", t.TempDir(), "-"})
	cmd.SetOut(io.Discard)
	cmd.SetErr(io.Discard)
	err := cmd.Execute()
	if err == nil || !strings.Contains(err.Error(), "--chunk-size cannot be used with an OCI image layout") {
		t.Fatalf("Execute() error = %v, want --chunk-size to be rejected", err)
	}
}

// zeroReader reads zeros.
type zeroReader struct{}

func (zeroReader) Read(p []byte) (int, error) {
	clear(p)
	return len(p), nil
}

func Test_pushCmd_invalidMediaType(t *testing.T) {
	cmd := pushCmd()
	cmd.SetArgs([]string{"--media-type", "notamediatype", "localhost:5000/hello", "hi.txt"})
	cmd.SetOut(io.Discard)
	cmd.SetErr(io.Discard)
	err := cmd.Execute()
	if err == nil || !strings.Contains(err.Error(), "invalid --media-type") {
		t.Fatalf("Execute() error = %v, want an invalid --media-type error", err)
	}
}
