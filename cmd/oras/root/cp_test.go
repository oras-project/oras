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
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/opencontainers/go-digest"
	"github.com/opencontainers/image-spec/specs-go"
	ocispec "github.com/opencontainers/image-spec/specs-go/v1"
	"github.com/oras-project/oras-go/v3"
	"github.com/oras-project/oras-go/v3/content"
	"github.com/oras-project/oras-go/v3/content/memory"
	"github.com/oras-project/oras-go/v3/content/oci"
	"github.com/oras-project/oras-go/v3/errdef"
	"github.com/oras-project/oras-go/v3/registry"
	"github.com/oras-project/oras-go/v3/registry/remote"
	"github.com/sirupsen/logrus"
	logrustest "github.com/sirupsen/logrus/hooks/test"
	"oras.land/oras/cmd/oras/internal/display/displaytest"
	"oras.land/oras/cmd/oras/internal/display/metadata"
	"oras.land/oras/cmd/oras/internal/display/metadata/model"
	"oras.land/oras/cmd/oras/internal/display/status"
	oerrors "oras.land/oras/cmd/oras/internal/errors"
	"oras.land/oras/cmd/oras/internal/option"
	"oras.land/oras/internal/manifestutil"
	"oras.land/oras/internal/testutils"
)

var (
	memStore        *memory.Store
	memDesc         ocispec.Descriptor
	manifestContent = []byte(`{"schemaVersion":2,"mediaType":"application/vnd.oci.image.manifest.v1+json","artifactType":"application/vnd.unknown.artifact.v1","config":{"mediaType":"application/vnd.oci.empty.v1+json","digest":"sha256:44136fa355b3678a1146ad16f7e8649e94fb4fc21fe77e8310c060f61caaff8a","size":2,"data":"e30="},"layers":[{"mediaType":"application/vnd.oci.empty.v1+json","digest":"sha256:44136fa355b3678a1146ad16f7e8649e94fb4fc21fe77e8310c060f61caaff8a","size":2,"data":"e30="}]}`)
	manifestDigest  = "sha256:1bb053792feb8d8d590001c212f2defad9277e091d2aa868cde2879ff41abb1b"
	configContent   = []byte("{}")
	configDigest    = "sha256:44136fa355b3678a1146ad16f7e8649e94fb4fc21fe77e8310c060f61caaff8a"
	configMediaType = "application/vnd.oci.empty.v1+json"
	host            string
	repoFrom        = "from"
	repoTo          = "to"
)

func TestMain(m *testing.M) {
	// memory store for testing
	memStore = memory.New()
	content := []byte("test")
	r := bytes.NewReader(content)
	memDesc = ocispec.Descriptor{
		MediaType: "application/octet-stream",
		Digest:    digest.FromBytes(content),
		Size:      int64(len(content)),
	}
	if err := memStore.Push(context.Background(), memDesc, r); err != nil {
		fmt.Println("Setup failed:", err)
		os.Exit(1)
	}
	if err := memStore.Tag(context.Background(), memDesc, memDesc.Digest.String()); err != nil {
		fmt.Println("Setup failed:", err)
		os.Exit(1)
	}

	// test server
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == fmt.Sprintf("/v2/%s/manifests/%s", repoFrom, manifestDigest) &&
			r.Method == http.MethodHead:
			w.Header().Set("Content-Type", ocispec.MediaTypeImageManifest)
			w.Header().Set("Content-Length", fmt.Sprint(len(manifestContent)))
			w.WriteHeader(http.StatusOK)
		case r.URL.Path == fmt.Sprintf("/v2/%s/manifests/%s", repoFrom, manifestDigest) &&
			r.Method == http.MethodGet:
			w.Header().Set("Content-Type", ocispec.MediaTypeImageManifest)
			w.Header().Set("Content-Length", fmt.Sprint(len(manifestContent)))
			_, _ = w.Write(manifestContent)
			w.WriteHeader(http.StatusOK)
		case r.URL.Path == fmt.Sprintf("/v2/%s/blobs/%s", repoFrom, configDigest) &&
			r.Method == http.MethodGet:
			w.Header().Set("Content-Type", "application/octet-stream")
			w.Header().Set("Content-Length", fmt.Sprint(len(configContent)))
			_, _ = w.Write(configContent)
			w.WriteHeader(http.StatusOK)
		case r.URL.Path == fmt.Sprintf("/v2/%s/manifests/%s", repoTo, manifestDigest) &&
			r.Method == http.MethodHead:
			w.WriteHeader(http.StatusNotFound)
		case r.URL.Path == fmt.Sprintf("/v2/%s/blobs/%s", repoTo, configDigest) &&
			r.Method == http.MethodHead:
			w.WriteHeader(http.StatusNotFound)
		case r.URL.Path == fmt.Sprintf("/v2/%s/blobs/uploads/", repoTo) &&
			r.URL.Query().Get("mount") == configDigest &&
			r.URL.Query().Get("from") == repoFrom &&
			r.Method == http.MethodPost:
			w.Header().Set("Location", fmt.Sprintf("/v2/%s/blobs/%s", repoTo, configDigest))
			w.WriteHeader(http.StatusCreated)
		case r.URL.Path == fmt.Sprintf("/v2/%s/manifests/%s", repoTo, manifestDigest) &&
			r.Method == http.MethodPut:
			w.WriteHeader(http.StatusCreated)
		case r.URL.Path == fmt.Sprintf("/v2/%s/manifests/%s", repoTo, manifestDigest) &&
			r.Method == http.MethodGet:
			w.Header().Set("Content-Type", ocispec.MediaTypeImageManifest)
			w.Header().Set("Content-Length", fmt.Sprint(len(manifestContent)))
			_, _ = w.Write(manifestContent)
			w.WriteHeader(http.StatusOK)
		default:
			w.WriteHeader(http.StatusNotAcceptable)
		}
	}))
	defer ts.Close()
	uri, _ := url.Parse(ts.URL)
	host = "localhost:" + uri.Port()
	m.Run()
}

func Test_doCopy(t *testing.T) {
	// prepare
	var opts copyOptions
	opts.From.Reference = memDesc.Digest.String()
	dst := memory.New()
	recorder := &displaytest.CallRecorder{}
	handler := &displaytest.RecordingCopyStatusHandler{Recorder: recorder}
	// test
	_, _, err := doCopy(context.Background(), handler, memStore, dst, &opts)
	if err != nil {
		t.Fatal(err)
	}
	// validate
	if got, want := recorder.Snapshot(), []string{"PreCopy", "PostCopy"}; !slices.Equal(got, want) {
		t.Errorf("handler calls = %v, want %v", got, want)
	}
}

// failingStatusHandler returns preCopyErr before a node is copied and stopErr
// when tracking stops.
type failingStatusHandler struct {
	discardCopyHandler
	preCopyErr error
	stopErr    error
}

func (h *failingStatusHandler) TrackTarget(gt oras.GraphTarget) (oras.GraphTarget, status.StopTrackTargetFunc, error) {
	return gt, func() error { return h.stopErr }, nil
}

func (h *failingStatusHandler) PreCopy(context.Context, ocispec.Descriptor) error {
	return h.preCopyErr
}

func Test_stopTrackingError(t *testing.T) {
	ctx := context.Background()
	commands := map[string]func(t *testing.T, handler *failingStatusHandler) error{
		"cp": func(_ *testing.T, handler *failingStatusHandler) error {
			var opts copyOptions
			opts.From.Reference = memDesc.Digest.String()
			_, _, err := doCopy(ctx, handler, memStore, memory.New(), &opts)
			return err
		},
		"backup": func(t *testing.T, handler *failingStatusHandler) error {
			t.Helper()
			dstRoot := t.TempDir()
			dst, err := oci.New(dstRoot)
			if err != nil {
				t.Fatal(err)
			}
			opts := &backupOptions{output: dstRoot, outputFormat: outputFormatDir, sources: []backupSource{{repository: "example", tags: []string{"v1"}}}}
			return doBackup(ctx, opts, logrus.New(), backupTestSources(newBackupTestSource(t)), dst, dstRoot, time.Now(), handler, &displaytest.RecordingBackupMetadataHandler{Recorder: &displaytest.CallRecorder{}})
		},
		"restore": func(t *testing.T, handler *failingStatusHandler) error {
			t.Helper()
			opts := &restoreOptions{input: newRestoreTestTar(t), target: "localhost:5000/example"}
			newTarget, _ := newRestoreTestTargets()
			return doRestore(ctx, opts, logrus.New(), newTarget, time.Now(), handler, &displaytest.RecordingRestoreMetadataHandler{Recorder: &displaytest.CallRecorder{}})
		},
	}
	copyErr, stopErr := errors.New("copy failed"), errors.New("stop failed")
	for name, run := range commands {
		t.Run(name, func(t *testing.T) {
			if err := run(t, &failingStatusHandler{stopErr: stopErr}); !errors.Is(err, stopErr) {
				t.Errorf("error = %v, want %v", err, stopErr)
			}
			if err := run(t, &failingStatusHandler{preCopyErr: copyErr, stopErr: stopErr}); !errors.Is(err, copyErr) || errors.Is(err, stopErr) {
				t.Errorf("error = %v, want only %v", err, copyErr)
			}
		})
	}
}

func Test_doCopy_skipped(t *testing.T) {
	// prepare
	var opts copyOptions
	opts.From.Reference = memDesc.Digest.String()
	recorder := &displaytest.CallRecorder{}
	handler := &displaytest.RecordingCopyStatusHandler{Recorder: recorder}

	// test
	_, _, err := doCopy(context.Background(), handler, memStore, memStore, &opts)
	if err != nil {
		t.Fatal(err)
	}
	// validate
	if got, want := recorder.Snapshot(), []string{"OnCopySkipped"}; !slices.Equal(got, want) {
		t.Errorf("handler calls = %v, want %v", got, want)
	}
}

func Test_copyAndFinalize_handlerCalls(t *testing.T) {
	var opts copyOptions
	opts.From.Reference = memDesc.Digest.String()
	recorder := &displaytest.CallRecorder{}
	statusHandler := &displaytest.RecordingCopyStatusHandler{Recorder: recorder}
	metadataHandler := &displaytest.RecordingCopyMetadataHandler{Recorder: recorder}

	if err := copyAndFinalize(context.Background(), logrus.New(), statusHandler, metadataHandler, memStore, memory.New(), &opts, true); err != nil {
		t.Fatalf("copyAndFinalize() error = %v", err)
	}
	if got, want := recorder.Snapshot(), []string{"PreCopy", "PostCopy", "OnCopySummarized", "OnCopied", "Render"}; !slices.Equal(got, want) {
		t.Errorf("handler calls = %v, want %v", got, want)
	}
}

func Test_copyAndFinalize_referrersOnlyWarnsIgnoredTags(t *testing.T) {
	for _, tt := range []struct {
		name      string
		reference string
		extraRefs []string
		wantWarn  bool
	}{
		{name: "tag", reference: "v1", wantWarn: true},
		{name: "extra tags", extraRefs: []string{"v2", "v3"}, wantWarn: true},
		{name: "no tag"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			src, _, _ := newMultiPlatformSource(t)
			var opts copyOptions
			opts.referrersOnly = true
			opts.From.Reference = "source"
			opts.To.Reference = tt.reference
			opts.extraRefs = tt.extraRefs
			recorder := &displaytest.CallRecorder{}
			statusHandler := &displaytest.RecordingCopyStatusHandler{Recorder: recorder}
			metadataHandler := &displaytest.RecordingCopyMetadataHandler{Recorder: recorder}
			logger, hook := logrustest.NewNullLogger()

			if err := copyAndFinalize(context.Background(), logger, statusHandler, metadataHandler, src, memory.New(), &opts, true); err != nil {
				t.Fatalf("copyAndFinalize() error = %v", err)
			}
			var warned bool
			for _, entry := range hook.AllEntries() {
				if entry.Level == logrus.WarnLevel && strings.Contains(entry.Message, "the tags in the destination reference are ignored") {
					warned = true
				}
			}
			if warned != tt.wantWarn {
				t.Errorf("warned = %v, want %v", warned, tt.wantWarn)
			}
		})
	}
}

// tagFailTarget is an OCI store that fails to tag.
type tagFailTarget struct {
	*oci.Store
}

func (tagFailTarget) Tag(context.Context, ocispec.Descriptor, string) error {
	return errors.New("tag failed")
}

func Test_copyAndFinalize_extraTags(t *testing.T) {
	tests := []struct {
		name        string
		toReference string
		extraRefs   []string
		failTag     bool
		wantTags    []string
		wantErr     bool
	}{
		{
			name:        "without destination tag",
			toReference: "",
			extraRefs:   []string{"extra1", "extra2"},
			wantTags:    []string{"extra1", "extra2"},
		},
		{
			name:        "with destination tag",
			toReference: "main",
			extraRefs:   []string{"extra1", "extra2"},
			wantTags:    []string{"main", "extra1", "extra2"},
		},
		{
			name:        "extra tag cannot be applied",
			toReference: "",
			extraRefs:   []string{"extra1"},
			failTag:     true,
			wantErr:     true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var opts copyOptions
			opts.From.Reference = memDesc.Digest.String()
			opts.To.Reference = tt.toReference
			opts.extraRefs = tt.extraRefs
			recorder := &displaytest.CallRecorder{}
			statusHandler := &displaytest.RecordingCopyStatusHandler{Recorder: recorder}
			metadataHandler := &displaytest.RecordingCopyMetadataHandler{Recorder: recorder}
			// An OCI store resolves a digest reference, like a registry does.
			dst, err := oci.New(t.TempDir())
			if err != nil {
				t.Fatalf("oci.New() error = %v", err)
			}
			var target oras.GraphTarget = dst
			if tt.failTag {
				target = tagFailTarget{dst}
			}

			err = copyAndFinalize(context.Background(), logrus.New(), statusHandler, metadataHandler, memStore, target, &opts, true)
			if (err != nil) != tt.wantErr {
				t.Fatalf("copyAndFinalize() error = %v, wantErr %t", err, tt.wantErr)
			}
			for _, tag := range tt.wantTags {
				got, err := dst.Resolve(context.Background(), tag)
				if err != nil {
					t.Fatalf("dst.Resolve(%q) error = %v", tag, err)
				}
				if got.Digest != memDesc.Digest {
					t.Errorf("dst.Resolve(%q) digest = %s, want %s", tag, got.Digest, memDesc.Digest)
				}
			}
		})
	}
}

func Test_copyAndFinalize_onCopiedError(t *testing.T) {
	wantedErr := errors.New("metadata copy failed")
	var opts copyOptions
	opts.From.Reference = memDesc.Digest.String()
	recorder := &displaytest.CallRecorder{}
	statusHandler := &displaytest.RecordingCopyStatusHandler{Recorder: recorder}
	metadataHandler := &displaytest.RecordingCopyMetadataHandler{Recorder: recorder, CopiedErr: wantedErr}

	err := copyAndFinalize(context.Background(), logrus.New(), statusHandler, metadataHandler, memStore, memory.New(), &opts, true)
	if !errors.Is(err, wantedErr) {
		t.Fatalf("copyAndFinalize() error = %v, want %v", err, wantedErr)
	}
	if got, want := recorder.Snapshot(), []string{"PreCopy", "PostCopy", "OnCopySummarized", "OnCopied"}; !slices.Equal(got, want) {
		t.Errorf("handler calls = %v, want %v", got, want)
	}
}

func Test_doCopy_mounted(t *testing.T) {
	// prepare
	_, child, err := testutils.NewPipe()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = child.Close() }()
	var opts copyOptions
	opts.From.Reference = manifestDigest
	// mocked repositories
	from, err := remote.NewRepository(fmt.Sprintf("%s/%s", host, repoFrom))
	if err != nil {
		t.Fatal(err)
	}
	from.Registry.PlainHTTP = true
	to, err := remote.NewRepository(fmt.Sprintf("%s/%s", host, repoTo))
	if err != nil {
		t.Fatal(err)
	}
	to.Registry.PlainHTTP = true
	recorder := &displaytest.CallRecorder{}
	handler := &displaytest.RecordingCopyStatusHandler{Recorder: recorder}

	// test
	_, summary, err := doCopy(context.Background(), handler, from, to, &opts)
	if err != nil {
		t.Fatal(err)
	}
	// validate
	if got, want := recorder.Snapshot(), []string{"OnMounted", "PreCopy", "PostCopy"}; !slices.Equal(got, want) {
		t.Errorf("handler calls = %v, want %v", got, want)
	}
	summary.Duration = 0
	wantSummary := model.CopySummary{
		ArtifactRequested: true,
		Copied:            model.CopyCount{Manifests: 1, Bytes: int64(len(manifestContent))},
		Mounted:           model.CopyCount{Blobs: 1, Bytes: int64(len(configContent))},
	}
	if summary != wantSummary {
		t.Errorf("summary = %+v, want %+v", summary, wantSummary)
	}
}

func Test_doCopy_mountFallback(t *testing.T) {
	// Test that copy falls back to regular upload when mount fails with 401/403
	repoFromFallback := "from-fallback"
	repoToFallback := "to-fallback"

	var uploadSessionStarted atomic.Bool
	var blobUploaded atomic.Bool

	// test server that returns 401 for mount but allows regular upload
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == fmt.Sprintf("/v2/%s/manifests/%s", repoFromFallback, manifestDigest) &&
			r.Method == http.MethodHead:
			w.Header().Set("Content-Type", ocispec.MediaTypeImageManifest)
			w.Header().Set("Content-Length", fmt.Sprint(len(manifestContent)))
			w.WriteHeader(http.StatusOK)
		case r.URL.Path == fmt.Sprintf("/v2/%s/manifests/%s", repoFromFallback, manifestDigest) &&
			r.Method == http.MethodGet:
			w.Header().Set("Content-Type", ocispec.MediaTypeImageManifest)
			w.Header().Set("Content-Length", fmt.Sprint(len(manifestContent)))
			_, _ = w.Write(manifestContent)
		case r.URL.Path == fmt.Sprintf("/v2/%s/blobs/%s", repoFromFallback, configDigest) &&
			r.Method == http.MethodGet:
			w.Header().Set("Content-Type", "application/octet-stream")
			w.Header().Set("Content-Length", fmt.Sprint(len(configContent)))
			_, _ = w.Write(configContent)
		case r.URL.Path == fmt.Sprintf("/v2/%s/manifests/%s", repoToFallback, manifestDigest) &&
			r.Method == http.MethodHead:
			w.WriteHeader(http.StatusNotFound)
		case r.URL.Path == fmt.Sprintf("/v2/%s/blobs/%s", repoToFallback, configDigest) &&
			r.Method == http.MethodHead:
			// check if blob exists before upload - not found initially
			if blobUploaded.Load() {
				w.Header().Set("Content-Type", "application/octet-stream")
				w.Header().Set("Content-Length", fmt.Sprint(len(configContent)))
				w.WriteHeader(http.StatusOK)
			} else {
				w.WriteHeader(http.StatusNotFound)
			}
		case r.URL.Path == fmt.Sprintf("/v2/%s/blobs/uploads/", repoToFallback) &&
			r.URL.Query().Get("mount") != "" &&
			r.Method == http.MethodPost:
			// Return 401 Unauthorized for mount requests to simulate permission denial
			w.WriteHeader(http.StatusUnauthorized)
		case r.URL.Path == fmt.Sprintf("/v2/%s/blobs/uploads/", repoToFallback) &&
			r.URL.Query().Get("mount") == "" &&
			r.Method == http.MethodPost:
			// Regular blob upload initiation - allow this
			uploadSessionStarted.Store(true)
			w.Header().Set("Location", fmt.Sprintf("/v2/%s/blobs/uploads/session123", repoToFallback))
			w.WriteHeader(http.StatusAccepted)
		case strings.HasPrefix(r.URL.Path, fmt.Sprintf("/v2/%s/blobs/uploads/", repoToFallback)) &&
			r.Method == http.MethodPut:
			// Blob upload completion
			blobUploaded.Store(true)
			w.Header().Set("Docker-Content-Digest", configDigest)
			w.WriteHeader(http.StatusCreated)
		case r.URL.Path == fmt.Sprintf("/v2/%s/manifests/%s", repoToFallback, manifestDigest) &&
			r.Method == http.MethodPut:
			w.WriteHeader(http.StatusCreated)
		case r.URL.Path == fmt.Sprintf("/v2/%s/manifests/%s", repoToFallback, manifestDigest) &&
			r.Method == http.MethodGet:
			w.Header().Set("Content-Type", ocispec.MediaTypeImageManifest)
			w.Header().Set("Content-Length", fmt.Sprint(len(manifestContent)))
			_, _ = w.Write(manifestContent)
		default:
			w.WriteHeader(http.StatusNotAcceptable)
		}
	}))
	defer ts.Close()

	uri, _ := url.Parse(ts.URL)
	testHost := "localhost:" + uri.Port()

	// prepare
	_, child, err := testutils.NewPipe()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = child.Close() }()
	var opts copyOptions
	opts.From.Reference = manifestDigest
	// mocked repositories
	from, err := remote.NewRepository(fmt.Sprintf("%s/%s", testHost, repoFromFallback))
	if err != nil {
		t.Fatal(err)
	}
	from.Registry.PlainHTTP = true
	to, err := remote.NewRepository(fmt.Sprintf("%s/%s", testHost, repoToFallback))
	if err != nil {
		t.Fatal(err)
	}
	to.Registry.PlainHTTP = true
	recorder := &displaytest.CallRecorder{}
	handler := &displaytest.RecordingCopyStatusHandler{Recorder: recorder}

	// test
	_, summary, err := doCopy(context.Background(), handler, from, to, &opts)
	if err != nil {
		t.Fatal(err)
	}

	// validate that regular upload was used (fallback succeeded)
	if !uploadSessionStarted.Load() {
		t.Error("expected regular upload session to be started after mount failure")
	}
	if !blobUploaded.Load() {
		t.Error("expected blob to be uploaded via regular upload after mount failure")
	}
	// validate output shows "Copied" instead of "Mounted"
	if got, want := recorder.Snapshot(), []string{"PreCopy", "PostCopy", "PreCopy", "PostCopy"}; !slices.Equal(got, want) {
		t.Errorf("handler calls = %v, want %v", got, want)
	}
	summary.Duration = 0
	wantSummary := model.CopySummary{
		ArtifactRequested: true,
		Copied:            model.CopyCount{Manifests: 1, Blobs: 1, Bytes: int64(len(manifestContent) + len(configContent))},
	}
	if summary != wantSummary {
		t.Errorf("summary = %+v, want %+v", summary, wantSummary)
	}
}

func Test_prepareCopyOption_nonIndex(t *testing.T) {
	ctx := context.Background()
	root := ocispec.Descriptor{
		MediaType: ocispec.MediaTypeImageManifest,
	}
	if _, _, err := prepareCopyOption(ctx, memory.New(), nil, root, oras.ExtendedCopyGraphOptions{}); err != nil {
		t.Errorf("prepareCopyOption() error = %v, wantErr false", err)
	}
}

var errMockedFetch = fmt.Errorf("fetch error")

// fetchFailingReadOnlyGraphTarget is a mock implementation of oras.ReadOnlyGraphTarget
type fetchFailingReadOnlyGraphTarget struct {
	oras.ReadOnlyGraphTarget
}

// Fetch simulates a failure when fetching content from the source.
func (m *fetchFailingReadOnlyGraphTarget) Fetch(_ context.Context, _ ocispec.Descriptor) (io.ReadCloser, error) {
	return nil, errMockedFetch
}

func Test_prepareCopyOption_fetchFailure(t *testing.T) {
	ctx := context.Background()
	src := &fetchFailingReadOnlyGraphTarget{}
	dst := memory.New()
	root := ocispec.Descriptor{
		MediaType: ocispec.MediaTypeImageIndex,
		Digest:    digest.FromString("nonexistent"),
		Size:      int64(len("nonexistent")),
	}

	if _, _, err := prepareCopyOption(ctx, src, dst, root, oras.ExtendedCopyGraphOptions{}); !errors.Is(err, errMockedFetch) {
		t.Errorf("prepareCopyOption() error = %v, want %v", err, errMockedFetch)
	}
}

func Test_recursiveCopy_prepareCopyOptionFailure(t *testing.T) {
	ctx := context.Background()
	src := &fetchFailingReadOnlyGraphTarget{}
	dst := memory.New()
	root := ocispec.Descriptor{
		MediaType: ocispec.MediaTypeImageIndex,
		Digest:    digest.FromString("nonexistent"),
		Size:      int64(len("nonexistent")),
	}

	if _, _, err := prepareCopyOption(ctx, src, dst, root, oras.ExtendedCopyGraphOptions{}); !errors.Is(err, errMockedFetch) {
		t.Errorf("prepareCopyOption() error = %v, want %v", err, errMockedFetch)
	}
}

// invalidJSONReadOnlyGraphTarget is a mock implementation of oras.ReadOnlyGraphTarget
// that returns invalid JSON data to simulate a JSON unmarshalling failure.
type invalidJSONReadOnlyGraphTarget struct {
	oras.ReadOnlyGraphTarget
}

// Fetch simulates a successful fetch of invalid JSON data.
func (m *invalidJSONReadOnlyGraphTarget) Fetch(_ context.Context, _ ocispec.Descriptor) (io.ReadCloser, error) {
	// Return invalid JSON data
	return io.NopCloser(strings.NewReader("invalid-json")), nil
}

func Test_prepareCopyOption_jsonUnmarshalFailure(t *testing.T) {
	ctx := context.Background()
	src := &invalidJSONReadOnlyGraphTarget{}
	dst := memory.New()
	root := ocispec.Descriptor{
		MediaType: ocispec.MediaTypeImageIndex,
		Digest:    digest.FromString("invalid-json"),
		Size:      int64(len("invalid-json")),
	}
	_, _, err := prepareCopyOption(ctx, src, dst, root, oras.ExtendedCopyGraphOptions{})
	var syntaxErr *json.SyntaxError
	if !errors.As(err, &syntaxErr) {
		t.Errorf("prepareCopyOption() error = %v, want json.SyntaxError", err)
	}
}

// mockReferrersFailingSource is a mock implementation of oras.ReadOnlyGraphTarget
// that simulates a failure when fetching referrers.
type mockReferrersFailingSource struct {
	oras.ReadOnlyGraphTarget
	indexContent string
}

// Fetch simulates successful fetching of index content.
func (m *mockReferrersFailingSource) Fetch(_ context.Context, _ ocispec.Descriptor) (io.ReadCloser, error) {
	// Return valid JSON data to pass the fetch step
	return io.NopCloser(strings.NewReader(m.indexContent)), nil
}

func Test_prepareCopyOption_referrersFailure(t *testing.T) {
	ctx := context.Background()
	mockedIndex := `{"schemaVersion":2,"manifests":[{"mediaType":"application/vnd.oci.image.manifest.v1+json","digest":"sha256:44136fa355b3678a1146ad16f7e8649e94fb4fc21fe77e8310c060f61caaff8a","size":2}]}`
	src := &mockReferrersFailingSource{indexContent: mockedIndex}
	dst := memory.New()
	root := ocispec.Descriptor{
		MediaType: ocispec.MediaTypeImageIndex,
		Digest:    digest.FromString(mockedIndex),
		Size:      int64(len(mockedIndex)),
	}
	errMockedReferrers := fmt.Errorf("failed to get referrers")
	opts := oras.ExtendedCopyGraphOptions{
		FindPredecessors: func(_ context.Context, _ content.ReadOnlyGraphStorage, _ ocispec.Descriptor) ([]ocispec.Descriptor, error) {
			return nil, errMockedReferrers
		},
	}

	if _, _, err := prepareCopyOption(ctx, src, dst, root, opts); !errors.Is(err, errMockedReferrers) {
		t.Errorf("prepareCopyOption() error = %v, wantErr %v", err, errMockedReferrers)
	}
}

func Test_prepareCopyOption_referrersFailureOnIndex(t *testing.T) {
	ctx := context.Background()
	mockedIndex := `{"schemaVersion":2,"manifests":[{"mediaType":"application/vnd.oci.image.manifest.v1+json","digest":"sha256:44136fa355b3678a1146ad16f7e8649e94fb4fc21fe77e8310c060f61caaff8a","size":2}]}`
	src := &mockReferrersFailingSource{indexContent: mockedIndex}
	dst := memory.New()
	root := ocispec.Descriptor{
		MediaType: ocispec.MediaTypeImageIndex,
		Digest:    digest.FromString(mockedIndex),
		Size:      int64(len(mockedIndex)),
	}
	errMockedReferrers := fmt.Errorf("failed to get referrers")
	opts := oras.ExtendedCopyGraphOptions{
		FindPredecessors: func(_ context.Context, _ content.ReadOnlyGraphStorage, desc ocispec.Descriptor) ([]ocispec.Descriptor, error) {
			if desc.MediaType == ocispec.MediaTypeImageIndex {
				return nil, errMockedReferrers
			}
			entry := ocispec.Descriptor{}
			return []ocispec.Descriptor{entry}, nil
		},
	}

	if _, _, err := prepareCopyOption(ctx, src, dst, root, opts); !errors.Is(err, errMockedReferrers) {
		t.Errorf("prepareCopyOption() error = %v, wantErr %v", err, errMockedReferrers)
	}
}

func Test_prepareCopyOption_noReferrers(t *testing.T) {
	ctx := context.Background()
	mockedIndex := `{"schemaVersion":2,"manifests":[{"mediaType":"application/vnd.oci.image.manifest.v1+json","digest":"sha256:44136fa355b3678a1146ad16f7e8649e94fb4fc21fe77e8310c060f61caaff8a","size":2}]}`
	src := &mockReferrersFailingSource{indexContent: mockedIndex}
	dst := memory.New()
	root := ocispec.Descriptor{
		MediaType: ocispec.MediaTypeImageIndex,
		Digest:    digest.FromString(mockedIndex),
		Size:      int64(len(mockedIndex)),
	}
	opts := oras.ExtendedCopyGraphOptions{
		FindPredecessors: func(_ context.Context, _ content.ReadOnlyGraphStorage, _ ocispec.Descriptor) ([]ocispec.Descriptor, error) {
			return nil, nil
		},
	}

	if _, _, err := prepareCopyOption(ctx, src, dst, root, opts); err != nil {
		t.Errorf("prepareCopyOption() error = %v, wantErr false", err)
	}
}

func Test_getMountPoint(t *testing.T) {
	registry1Repo1, _ := remote.NewRepository("localhost:5000/repo1")
	registry1Repo2, _ := remote.NewRepository("localhost:5000/repo2")
	registry1Repo2PlainHTTP, _ := remote.NewRepository("localhost:5000/repo2")
	registry1Repo2PlainHTTP.Registry.PlainHTTP = true
	registry2Repo1, _ := remote.NewRepository("localhost:6000/repo1")

	tests := []struct {
		name         string
		src          oras.ReadOnlyGraphTarget
		dst          oras.GraphTarget
		fromUsername string
		fromPassword string
		toUsername   string
		toPassword   string
		fromConfigs  []string
		toConfigs    []string
		fromCert     string
		fromKey      string
		toCert       string
		toKey        string
		wantRepo     bool
		wantMount    string
	}{
		{
			name:         "should mount: both remote, same registry, same credentials",
			src:          registry1Repo1,
			dst:          registry1Repo2,
			fromUsername: "user1",
			fromPassword: "pass1",
			toUsername:   "user1",
			toPassword:   "pass1",
			wantRepo:     true,
			wantMount:    "repo1",
		},
		{
			name:        "should mount: both remote, same registry, same registry configs",
			src:         registry1Repo1,
			dst:         registry1Repo2,
			fromConfigs: []string{"/tmp/config.json"},
			toConfigs:   []string{"/tmp/config.json"},
			wantRepo:    true,
			wantMount:   "repo1",
		},
		{
			name:         "should not mount: both remote, same registry, different credentials",
			src:          registry1Repo1,
			dst:          registry1Repo2,
			fromUsername: "user1",
			fromPassword: "pass1",
			toUsername:   "user2",
			toPassword:   "pass2",
			wantRepo:     false,
			wantMount:    "",
		},
		{
			name:        "should not mount: both remote, same registry, different registry configs",
			src:         registry1Repo1,
			dst:         registry1Repo2,
			fromConfigs: []string{"/tmp/from-config.json"},
			toConfigs:   []string{"/tmp/to-config.json"},
			wantRepo:    false,
			wantMount:   "",
		},
		{
			name:        "should not mount: only source specifies registry config",
			src:         registry1Repo1,
			dst:         registry1Repo2,
			fromConfigs: []string{"/tmp/from-config.json"},
			wantRepo:    false,
			wantMount:   "",
		},
		{
			name:      "should not mount: different client certificates",
			src:       registry1Repo1,
			dst:       registry1Repo2,
			fromCert:  "/tmp/from.crt",
			fromKey:   "/tmp/from.key",
			toCert:    "/tmp/to.crt",
			toKey:     "/tmp/to.key",
			wantRepo:  false,
			wantMount: "",
		},
		{
			name:      "should not mount: different plain HTTP scheme",
			src:       registry1Repo1,
			dst:       registry1Repo2PlainHTTP,
			wantRepo:  false,
			wantMount: "",
		},
		{
			name:         "should not mount: both remote, different registries",
			src:          registry1Repo1,
			dst:          registry2Repo1,
			fromUsername: "user1",
			fromPassword: "pass1",
			toUsername:   "user3",
			toPassword:   "pass3",
			wantRepo:     false,
			wantMount:    "",
		},
		{
			name:       "should not mount: source is not remote",
			src:        memStore,
			dst:        registry1Repo1,
			toUsername: "user1",
			toPassword: "pass1",
			wantRepo:   false,
			wantMount:  "",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			opts := &copyOptions{}
			opts.From.Username = tt.fromUsername
			opts.From.Secret = tt.fromPassword
			opts.From.Configs = tt.fromConfigs
			opts.From.CertFilePath = tt.fromCert
			opts.From.KeyFilePath = tt.fromKey
			opts.To.Username = tt.toUsername
			opts.To.Secret = tt.toPassword
			opts.To.Configs = tt.toConfigs
			opts.To.CertFilePath = tt.toCert
			opts.To.KeyFilePath = tt.toKey

			gotMount, gotRepo := getMountPoint(tt.src, tt.dst, opts)
			if gotRepo != tt.wantRepo {
				t.Errorf("checkMount() gotRepo = %v, want %v", gotRepo, tt.wantRepo)
			}
			if gotMount != tt.wantMount {
				t.Errorf("checkMount() gotRepo = %v, want %v", gotMount, tt.wantMount)
			}
		})
	}

	filtered := manifestutil.NewFilteredIndexSource(registry1Repo1)
	gotMount, gotRepo := getMountPoint(filtered, registry1Repo2, &copyOptions{})
	if !gotRepo || gotMount != "repo1" {
		t.Fatalf("getMountPoint() through filtered source = (%q, %v), want (%q, true)", gotMount, gotRepo, "repo1")
	}
}

// tagFailingTarget is a mock implementation of oras.Target whose Tag always
// fails, simulating a destination registry that rejects the root tag.
type tagFailingTarget struct {
	oras.Target
}

// Tag simulates a not found failure at the destination.
func (t *tagFailingTarget) Tag(_ context.Context, _ ocispec.Descriptor, _ string) error {
	return errdef.ErrNotFound
}

func Test_recursiveCopy_tagFailure(t *testing.T) {
	ctx := context.Background()
	dst := &tagFailingTarget{Target: memory.New()}

	// memDesc is a blob, so its referrers cannot be listed.
	opts := oras.DefaultExtendedCopyGraphOptions
	opts.FindPredecessors = func(context.Context, content.ReadOnlyGraphStorage, ocispec.Descriptor) ([]ocispec.Descriptor, error) {
		return nil, nil
	}
	err := recursiveCopy(ctx, memStore, dst, "v1", memDesc, opts)
	if err == nil {
		t.Fatal("recursiveCopy() error = nil, wantErr true")
	}
	var copyErr *oras.CopyError
	if !errors.As(err, &copyErr) {
		t.Fatalf("recursiveCopy() error = %v, want *oras.CopyError", err)
	}
	if copyErr.Op != "Tag" {
		t.Errorf("recursiveCopy() error Op = %q, want %q", copyErr.Op, "Tag")
	}
	if copyErr.Origin != oras.CopyErrorOriginDestination {
		t.Errorf("recursiveCopy() error Origin = %v, want %v", copyErr.Origin, oras.CopyErrorOriginDestination)
	}
	if !errors.Is(err, errdef.ErrNotFound) {
		t.Errorf("recursiveCopy() error = %v, want to wrap %v", err, errdef.ErrNotFound)
	}
}

// newStrandedRootSource builds a source holding an index with a single child
// manifest, together with the FindPredecessors that a registry without
// Referrers API support produces for it: resolving the referrers tag
// `sha256-<hex>` as the digest `sha256:<hex>` answers with the index itself,
// so the index's own child comes back as its referrer.
func newStrandedRootSource(t *testing.T) (*memory.Store, ocispec.Descriptor, oras.ExtendedCopyGraphOptions) {
	t.Helper()
	ctx := context.Background()
	src := memory.New()

	configDesc := ocispec.Descriptor{
		MediaType: configMediaType,
		Digest:    digest.FromBytes(configContent),
		Size:      int64(len(configContent)),
	}
	if err := src.Push(ctx, configDesc, bytes.NewReader(configContent)); err != nil {
		t.Fatal(err)
	}

	child := []byte(fmt.Sprintf(`{"schemaVersion":2,"mediaType":%q,"config":{"mediaType":%q,"digest":%q,"size":%d},"layers":[]}`,
		ocispec.MediaTypeImageManifest, configDesc.MediaType, configDesc.Digest, configDesc.Size))
	childDesc := ocispec.Descriptor{
		MediaType: ocispec.MediaTypeImageManifest,
		Digest:    digest.FromBytes(child),
		Size:      int64(len(child)),
	}
	if err := src.Push(ctx, childDesc, bytes.NewReader(child)); err != nil {
		t.Fatal(err)
	}

	index := []byte(fmt.Sprintf(`{"schemaVersion":2,"mediaType":%q,"manifests":[{"mediaType":%q,"digest":%q,"size":%d}]}`,
		ocispec.MediaTypeImageIndex, childDesc.MediaType, childDesc.Digest, childDesc.Size))
	indexDesc := ocispec.Descriptor{
		MediaType: ocispec.MediaTypeImageIndex,
		Digest:    digest.FromBytes(index),
		Size:      int64(len(index)),
	}
	if err := src.Push(ctx, indexDesc, bytes.NewReader(index)); err != nil {
		t.Fatal(err)
	}

	opts := oras.DefaultExtendedCopyGraphOptions
	opts.FindPredecessors = func(_ context.Context, _ content.ReadOnlyGraphStorage, desc ocispec.Descriptor) ([]ocispec.Descriptor, error) {
		if content.Equal(desc, indexDesc) {
			return []ocispec.Descriptor{childDesc}, nil
		}
		return nil, nil
	}
	return src, indexDesc, opts
}

// Test_recursiveCopy_strandedRoot covers the copy failure reported in
// https://github.com/oras-project/oras/issues/2148. Extended copy walks up to
// the bogus referrers, treats the child as the graph root and never copies the
// index, which used to leave the final tagging with nothing to tag.
func Test_recursiveCopy_strandedRoot(t *testing.T) {
	ctx := context.Background()
	src, indexDesc, opts := newStrandedRootSource(t)
	dst := memory.New()

	if err := recursiveCopy(ctx, src, dst, "v1", indexDesc, opts); err != nil {
		t.Fatalf("recursiveCopy() error = %v, wantErr false", err)
	}

	exists, err := dst.Exists(ctx, indexDesc)
	if err != nil {
		t.Fatal(err)
	}
	if !exists {
		t.Error("recursiveCopy() left the root index out of the destination")
	}
	got, err := dst.Resolve(ctx, "v1")
	if err != nil {
		t.Fatalf("Resolve() error = %v, wantErr false", err)
	}
	if !content.Equal(got, indexDesc) {
		t.Errorf("Resolve() = %v, want %v", got, indexDesc)
	}
}

var errMockedPush = errors.New("push error")

// pushFailingTarget is a mock implementation of oras.Target that rejects one
// descriptor, simulating a destination that cannot accept the root.
type pushFailingTarget struct {
	oras.Target
	failOn ocispec.Descriptor
}

// Push simulates a failure for the tracked descriptor.
func (t *pushFailingTarget) Push(ctx context.Context, desc ocispec.Descriptor, r io.Reader) error {
	if content.Equal(desc, t.failOn) {
		return errMockedPush
	}
	return t.Target.Push(ctx, desc, r)
}

func Test_recursiveCopy_rootPushFailure(t *testing.T) {
	ctx := context.Background()
	src, indexDesc, opts := newStrandedRootSource(t)
	dst := &pushFailingTarget{Target: memory.New(), failOn: indexDesc}

	err := recursiveCopy(ctx, src, dst, "v1", indexDesc, opts)
	if !errors.Is(err, errMockedPush) {
		t.Fatalf("recursiveCopy() error = %v, want to wrap %v", err, errMockedPush)
	}
	var copyErr *oras.CopyError
	if !errors.As(err, &copyErr) {
		t.Fatalf("recursiveCopy() error = %v, want *oras.CopyError", err)
	}
	if copyErr.Op != "Push" {
		t.Errorf("recursiveCopy() error Op = %q, want %q", copyErr.Op, "Push")
	}
	if copyErr.Origin != oras.CopyErrorOriginDestination {
		t.Errorf("recursiveCopy() error Origin = %v, want %v", copyErr.Origin, oras.CopyErrorOriginDestination)
	}
}

// Test_recursiveCopy_genuineRootReferrerSurvives guards the filter above
// against over-filtering: a real referrer of the root must still be copied
// even when the same FindPredecessors call also reports the index's own
// children as referrers.
func Test_recursiveCopy_genuineRootReferrerSurvives(t *testing.T) {
	ctx := context.Background()
	src := memory.New()
	push := func(blob []byte, mediaType string) ocispec.Descriptor {
		desc := ocispec.Descriptor{
			MediaType: mediaType,
			Digest:    digest.FromBytes(blob),
			Size:      int64(len(blob)),
		}
		if err := src.Push(ctx, desc, bytes.NewReader(blob)); err != nil {
			t.Fatal(err)
		}
		return desc
	}

	configDesc := push(configContent, configMediaType)
	childDesc := push([]byte(fmt.Sprintf(`{"schemaVersion":2,"mediaType":%q,"config":{"mediaType":%q,"digest":%q,"size":%d},"layers":[]}`,
		ocispec.MediaTypeImageManifest, configDesc.MediaType, configDesc.Digest, configDesc.Size)), ocispec.MediaTypeImageManifest)
	indexDesc := push([]byte(fmt.Sprintf(`{"schemaVersion":2,"mediaType":%q,"manifests":[{"mediaType":%q,"digest":%q,"size":%d}]}`,
		ocispec.MediaTypeImageIndex, childDesc.MediaType, childDesc.Digest, childDesc.Size)), ocispec.MediaTypeImageIndex)
	// A genuine referrer of the index, i.e. a manifest declaring it as subject.
	referrerDesc := push([]byte(fmt.Sprintf(`{"schemaVersion":2,"mediaType":%q,"artifactType":"application/vnd.test.referrer","config":{"mediaType":%q,"digest":%q,"size":%d},"layers":[],"subject":{"mediaType":%q,"digest":%q,"size":%d}}`,
		ocispec.MediaTypeImageManifest, configDesc.MediaType, configDesc.Digest, configDesc.Size,
		indexDesc.MediaType, indexDesc.Digest, indexDesc.Size)), ocispec.MediaTypeImageManifest)

	opts := oras.DefaultExtendedCopyGraphOptions
	opts.FindPredecessors = func(_ context.Context, _ content.ReadOnlyGraphStorage, desc ocispec.Descriptor) ([]ocispec.Descriptor, error) {
		if content.Equal(desc, indexDesc) {
			// The phantom child and the genuine referrer, reported together.
			return []ocispec.Descriptor{childDesc, referrerDesc}, nil
		}
		return nil, nil
	}

	dst := memory.New()
	if err := recursiveCopy(ctx, src, dst, "v1", indexDesc, opts); err != nil {
		t.Fatalf("recursiveCopy() error = %v, wantErr false", err)
	}
	for name, desc := range map[string]ocispec.Descriptor{
		"index":    indexDesc,
		"child":    childDesc,
		"referrer": referrerDesc,
	} {
		exists, err := dst.Exists(ctx, desc)
		if err != nil {
			t.Fatal(err)
		}
		if !exists {
			t.Errorf("recursiveCopy() left the %s out of the destination", name)
		}
	}
}

// Test_recursiveCopy_strandedRootWithChildReferrer covers the #1728 shape of
// https://github.com/oras-project/oras/issues/2148: the index has no referrer
// of its own, but a child does, so FindPredecessors reports the phantom
// referrers on the path where the child referrer list is non-empty.
func Test_recursiveCopy_strandedRootWithChildReferrer(t *testing.T) {
	ctx := context.Background()
	src := memory.New()
	push := func(blob []byte, mediaType string) ocispec.Descriptor {
		desc := ocispec.Descriptor{
			MediaType: mediaType,
			Digest:    digest.FromBytes(blob),
			Size:      int64(len(blob)),
		}
		if err := src.Push(ctx, desc, bytes.NewReader(blob)); err != nil {
			t.Fatal(err)
		}
		return desc
	}

	configDesc := push(configContent, configMediaType)
	childDesc := push([]byte(fmt.Sprintf(`{"schemaVersion":2,"mediaType":%q,"config":{"mediaType":%q,"digest":%q,"size":%d},"layers":[]}`,
		ocispec.MediaTypeImageManifest, configDesc.MediaType, configDesc.Digest, configDesc.Size)), ocispec.MediaTypeImageManifest)
	indexDesc := push([]byte(fmt.Sprintf(`{"schemaVersion":2,"mediaType":%q,"manifests":[{"mediaType":%q,"digest":%q,"size":%d}]}`,
		ocispec.MediaTypeImageIndex, childDesc.MediaType, childDesc.Digest, childDesc.Size)), ocispec.MediaTypeImageIndex)
	// A genuine referrer of the child, not of the index.
	referrerDesc := push([]byte(fmt.Sprintf(`{"schemaVersion":2,"mediaType":%q,"artifactType":"application/vnd.test.referrer","config":{"mediaType":%q,"digest":%q,"size":%d},"layers":[],"subject":{"mediaType":%q,"digest":%q,"size":%d}}`,
		ocispec.MediaTypeImageManifest, configDesc.MediaType, configDesc.Digest, configDesc.Size,
		childDesc.MediaType, childDesc.Digest, childDesc.Size)), ocispec.MediaTypeImageManifest)

	opts := oras.DefaultExtendedCopyGraphOptions
	opts.FindPredecessors = func(_ context.Context, _ content.ReadOnlyGraphStorage, desc ocispec.Descriptor) ([]ocispec.Descriptor, error) {
		switch {
		case content.Equal(desc, indexDesc):
			// Phantom: the index's own child, reported as its referrer.
			return []ocispec.Descriptor{childDesc}, nil
		case content.Equal(desc, childDesc):
			return []ocispec.Descriptor{referrerDesc}, nil
		}
		return nil, nil
	}

	dst := memory.New()
	if err := recursiveCopy(ctx, src, dst, "v1", indexDesc, opts); err != nil {
		t.Fatalf("recursiveCopy() error = %v, wantErr false", err)
	}
	for name, desc := range map[string]ocispec.Descriptor{
		"index":    indexDesc,
		"child":    childDesc,
		"referrer": referrerDesc,
	} {
		exists, err := dst.Exists(ctx, desc)
		if err != nil {
			t.Fatal(err)
		}
		if !exists {
			t.Errorf("recursiveCopy() left the %s out of the destination", name)
		}
	}
}

// pushReferrerIndex pushes an index of manifests that refers to subject.
func pushReferrerIndex(t *testing.T, src content.Pusher, subject ocispec.Descriptor, manifests ...ocispec.Descriptor) ocispec.Descriptor {
	t.Helper()
	indexBytes, err := json.Marshal(ocispec.Index{
		Versioned:    specs.Versioned{SchemaVersion: 2},
		MediaType:    ocispec.MediaTypeImageIndex,
		ArtifactType: "application/vnd.test.bundle",
		Manifests:    manifests,
		Subject:      &subject,
	})
	if err != nil {
		t.Fatal(err)
	}
	desc := content.NewDescriptorFromBytes(ocispec.MediaTypeImageIndex, indexBytes)
	if err := src.Push(context.Background(), desc, bytes.NewReader(indexBytes)); err != nil {
		t.Fatal(err)
	}
	return desc
}

type findPredecessorsFunc = func(context.Context, content.ReadOnlyGraphStorage, ocispec.Descriptor) ([]ocispec.Descriptor, error)

func listReferrers(ctx context.Context, src content.ReadOnlyGraphStorage, desc ocispec.Descriptor) ([]ocispec.Descriptor, error) {
	return registry.Referrers(ctx, src, desc, "")
}

// listReferrersAndChildren lists referrers as a registry without Referrers API
// support may do: with the manifests of an index among those of the index.
func listReferrersAndChildren(ctx context.Context, src content.ReadOnlyGraphStorage, desc ocispec.Descriptor) ([]ocispec.Descriptor, error) {
	referrers, err := registry.Referrers(ctx, src, desc, "")
	if err != nil || desc.MediaType != ocispec.MediaTypeImageIndex {
		return referrers, err
	}
	children, err := indexManifests(ctx, src, desc)
	return append(children, referrers...), err
}

// Test_recursiveCopy_nestedIndexes covers referrers of manifests that are
// listed by a nested index or by a referrer.
func Test_recursiveCopy_nestedIndexes(t *testing.T) {
	ctx := context.Background()
	src := memory.New()
	amd64 := packTestManifest(t, src, "application/vnd.test.amd64", nil)
	arm64 := packTestManifest(t, src, "application/vnd.test.arm64", nil)
	inner := pushTestIndex(t, src, amd64, arm64)
	// amd64 and inner are listed more than once.
	root := pushTestIndex(t, src, pushTestIndex(t, src, inner, amd64), inner)
	bundled := packTestManifest(t, src, "application/vnd.test.bundled", nil)
	want := map[string]ocispec.Descriptor{
		"index":                         root,
		"referrer index":                pushReferrerIndex(t, src, root, bundled),
		"referrer of amd64":             pushReferrer(t, src, amd64, "application/vnd.test.signature"),
		"referrer of arm64":             pushReferrer(t, src, arm64, "application/vnd.test.signature"),
		"referrer of the nested index":  pushReferrer(t, src, inner, "application/vnd.test.signature"),
		"referrer of a bundle manifest": pushReferrer(t, src, bundled, "application/vnd.test.signature"),
	}

	for name, find := range map[string]findPredecessorsFunc{
		"referrers":              listReferrers,
		"referrers and children": listReferrersAndChildren,
	} {
		t.Run(name, func(t *testing.T) {
			var lock sync.Mutex
			lookups := make(map[digest.Digest]int)
			opts := oras.DefaultExtendedCopyGraphOptions
			opts.FindPredecessors = func(ctx context.Context, src content.ReadOnlyGraphStorage, desc ocispec.Descriptor) ([]ocispec.Descriptor, error) {
				lock.Lock()
				lookups[desc.Digest]++
				lock.Unlock()
				return find(ctx, src, desc)
			}
			dst := memory.New()
			if err := recursiveCopy(ctx, src, dst, "v1", root, opts); err != nil {
				t.Fatalf("recursiveCopy() error = %v", err)
			}
			assertExists(t, dst, true, want)
			if got, err := dst.Resolve(ctx, "v1"); err != nil || !content.Equal(got, root) {
				t.Errorf("Resolve() = %v, %v, want %v", got, err, root)
			}
			for dgst, n := range lookups {
				if n != 1 {
					t.Errorf("referrers of %s were listed %d times, want once", dgst, n)
				}
			}
		})
	}
}

// Test_recursiveCopy_nestedIndexOfBlobs guards an index nested in the artifact
// that lists blobs, such as a build cache. A blob cannot have referrers, and
// looking them up fails.
func Test_recursiveCopy_nestedIndexOfBlobs(t *testing.T) {
	ctx := context.Background()
	src := memory.New()
	layer, err := oras.PushBytes(ctx, src, ocispec.MediaTypeImageLayerGzip, []byte("cached layer"))
	if err != nil {
		t.Fatal(err)
	}
	cache := pushTestIndex(t, src, layer)
	root := pushTestIndex(t, src, cache)
	referrer := pushReferrer(t, src, cache, "application/vnd.test.signature")

	dst := memory.New()
	if err := recursiveCopy(ctx, src, dst, "v1", root, oras.ExtendedCopyGraphOptions{FindPredecessors: listReferrers}); err != nil {
		t.Fatalf("recursiveCopy() error = %v", err)
	}
	assertExists(t, dst, true, map[string]ocispec.Descriptor{"index": root, "layer": layer, "referrer": referrer})
}

func newMultiPlatformSource(t *testing.T) (*memory.Store, ocispec.Descriptor, ocispec.Index) {
	t.Helper()
	ctx := context.Background()
	src := memory.New()
	config := []byte(`{}`)
	configDesc := ocispec.Descriptor{
		MediaType: ocispec.MediaTypeImageConfig,
		Digest:    digest.FromBytes(config),
		Size:      int64(len(config)),
	}
	if err := src.Push(ctx, configDesc, bytes.NewReader(config)); err != nil {
		t.Fatal(err)
	}

	platforms := []*ocispec.Platform{
		{OS: "linux", Architecture: "amd64"},
		{OS: "linux", Architecture: "arm", Variant: "v6"},
		{OS: "linux", Architecture: "arm", Variant: "v7"},
	}
	manifests := make([]ocispec.Descriptor, 0, len(platforms))
	for _, platform := range platforms {
		manifest := ocispec.Manifest{
			Versioned: specs.Versioned{SchemaVersion: 2},
			MediaType: ocispec.MediaTypeImageManifest,
			Annotations: map[string]string{
				"test.platform": manifestutil.FormatPlatform(platform),
			},
			Config: configDesc,
			Layers: []ocispec.Descriptor{},
		}
		contentBytes, err := json.Marshal(manifest)
		if err != nil {
			t.Fatal(err)
		}
		desc := ocispec.Descriptor{
			MediaType: ocispec.MediaTypeImageManifest,
			Digest:    digest.FromBytes(contentBytes),
			Size:      int64(len(contentBytes)),
			Platform:  platform,
		}
		if err := src.Push(ctx, desc, bytes.NewReader(contentBytes)); err != nil {
			t.Fatal(err)
		}
		manifests = append(manifests, desc)
	}
	index := ocispec.Index{
		Versioned: specs.Versioned{SchemaVersion: 2},
		MediaType: ocispec.MediaTypeImageIndex,
		Manifests: manifests,
	}
	indexBytes, err := json.Marshal(index)
	if err != nil {
		t.Fatal(err)
	}
	root := ocispec.Descriptor{
		MediaType: ocispec.MediaTypeImageIndex,
		Digest:    digest.FromBytes(indexBytes),
		Size:      int64(len(indexBytes)),
	}
	if err := src.Push(ctx, root, bytes.NewReader(indexBytes)); err != nil {
		t.Fatal(err)
	}
	if err := src.Tag(ctx, root, "source"); err != nil {
		t.Fatal(err)
	}
	return src, root, index
}

func newBuildxMultiPlatformSource(t *testing.T) (*memory.Store, ocispec.Descriptor, ocispec.Index) {
	t.Helper()
	ctx := context.Background()
	src, _, index := newMultiPlatformSource(t)
	for _, manifest := range index.Manifests {
		attestation := ocispec.Manifest{
			Versioned:    specs.Versioned{SchemaVersion: 2},
			MediaType:    ocispec.MediaTypeImageManifest,
			ArtifactType: "application/vnd.in-toto+json",
			Config: ocispec.Descriptor{
				MediaType: ocispec.MediaTypeImageConfig,
				Digest:    digest.FromBytes([]byte(`{}`)),
				Size:      2,
			},
			Layers: []ocispec.Descriptor{},
		}
		attestation.Annotations = map[string]string{"test.subject": manifest.Digest.String()}
		contentBytes, err := json.Marshal(attestation)
		if err != nil {
			t.Fatal(err)
		}
		desc := ocispec.Descriptor{
			MediaType: ocispec.MediaTypeImageManifest,
			Digest:    digest.FromBytes(contentBytes),
			Size:      int64(len(contentBytes)),
			Platform:  &ocispec.Platform{OS: "unknown", Architecture: "unknown"},
			Annotations: map[string]string{
				manifestutil.DockerReferenceDigestAnnotation: manifest.Digest.String(),
			},
		}
		if err := src.Push(ctx, desc, bytes.NewReader(contentBytes)); err != nil {
			t.Fatal(err)
		}
		index.Manifests = append(index.Manifests, desc)
	}
	indexBytes, err := json.Marshal(index)
	if err != nil {
		t.Fatal(err)
	}
	root := ocispec.Descriptor{
		MediaType: ocispec.MediaTypeImageIndex,
		Digest:    digest.FromBytes(indexBytes),
		Size:      int64(len(indexBytes)),
	}
	if err := src.Push(ctx, root, bytes.NewReader(indexBytes)); err != nil {
		t.Fatal(err)
	}
	if err := src.Tag(ctx, root, "buildx-source"); err != nil {
		t.Fatal(err)
	}
	if err := src.Tag(ctx, root, root.Digest.String()); err != nil {
		t.Fatal(err)
	}
	return src, root, index
}

type fetchCountingTarget struct {
	oras.ReadOnlyGraphTarget
	root        ocispec.Descriptor
	rootFetches int
}

type fetchOverrideTarget struct {
	oras.ReadOnlyGraphTarget
	root ocispec.Descriptor
	data []byte
	err  error
}

func (s *fetchOverrideTarget) Resolve(ctx context.Context, reference string) (ocispec.Descriptor, error) {
	if reference == "source" {
		return s.root, nil
	}
	return s.ReadOnlyGraphTarget.Resolve(ctx, reference)
}

func (s *fetchOverrideTarget) Fetch(ctx context.Context, desc ocispec.Descriptor) (io.ReadCloser, error) {
	if content.Equal(desc, s.root) {
		if s.err != nil {
			return nil, s.err
		}
		return io.NopCloser(bytes.NewReader(s.data)), nil
	}
	return s.ReadOnlyGraphTarget.Fetch(ctx, desc)
}

func (s *fetchCountingTarget) Fetch(ctx context.Context, desc ocispec.Descriptor) (io.ReadCloser, error) {
	if content.Equal(desc, s.root) {
		s.rootFetches++
	}
	return s.ReadOnlyGraphTarget.Fetch(ctx, desc)
}

type discardCopyHandler struct {
	status.DiscardHandler
}

func (discardCopyHandler) OnMounted(context.Context, ocispec.Descriptor) error {
	return nil
}

type discardMetadataHandler struct {
	metadata.Discard
}

func (discardMetadataHandler) OnCopied(*option.BinaryTarget, ocispec.Descriptor) error {
	return nil
}

func Test_filterManifestsByPlatform(t *testing.T) {
	src, root, _ := newMultiPlatformSource(t)
	platforms := option.Platforms{Platforms: []*ocispec.Platform{{OS: "linux", Architecture: "arm"}}}
	opts := &copyOptions{Platforms: platforms}
	_, index, selected, err := filterManifestByPlatform(context.Background(), src, root, opts)
	if err != nil {
		t.Fatal(err)
	}
	if len(selected) != 2 {
		t.Fatalf("selected %d manifests, want 2", len(selected))
	}

	opts.Platforms.Platforms = []*ocispec.Platform{{OS: "linux", Architecture: "arm", Variant: "v7"}}
	_, _, selected, err = filterManifestByPlatform(context.Background(), src, root, opts)
	if err != nil {
		t.Fatal(err)
	}
	if len(selected) != 1 || index.Manifests[selected[0]].Platform.Variant != "v7" {
		t.Fatalf("selected %#v, want only arm/v7", selected)
	}

	opts.Platforms.Platforms = []*ocispec.Platform{{OS: "windows", Architecture: "amd64"}}
	if _, _, _, err = filterManifestByPlatform(context.Background(), src, root, opts); err == nil || !strings.Contains(err.Error(), "linux/amd64") {
		t.Fatalf("filterManifestsByPlatform() error = %v, want available platforms", err)
	}
}

func Test_filterManifestByPlatform_attributesSourceFailures(t *testing.T) {
	root := ocispec.Descriptor{
		MediaType: ocispec.MediaTypeImageIndex,
		Digest:    digest.FromString("source-index"),
		Size:      12,
	}
	opts := &copyOptions{Platforms: option.Platforms{Platforms: []*ocispec.Platform{{OS: "linux", Architecture: "amd64"}}}}
	tests := []struct {
		name string
		src  oras.ReadOnlyGraphTarget
	}{
		{name: "fetch", src: &fetchFailingReadOnlyGraphTarget{}},
		{name: "parse", src: &invalidJSONReadOnlyGraphTarget{}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, _, _, err := filterManifestByPlatform(context.Background(), tt.src, root, opts)
			var copyErr *oras.CopyError
			if !errors.As(err, &copyErr) {
				t.Fatalf("filterManifestByPlatform() error = %v, want *oras.CopyError", err)
			}
			if copyErr.Origin != oras.CopyErrorOriginSource {
				t.Fatalf("copy error origin = %v, want source", copyErr.Origin)
			}
		})
	}
}

func Test_filterManifestByPlatform_recommendsUniqueImagePlatforms(t *testing.T) {
	ctx := context.Background()
	src := memory.New()
	amd64 := ocispec.Descriptor{
		MediaType: ocispec.MediaTypeImageManifest,
		Digest:    digest.FromString("amd64"),
		Size:      10,
		Platform:  &ocispec.Platform{OS: "linux", Architecture: "amd64"},
	}
	attestation := ocispec.Descriptor{
		MediaType: ocispec.MediaTypeImageManifest,
		Digest:    digest.FromString("attestation"),
		Size:      10,
		Platform:  &ocispec.Platform{OS: "unknown", Architecture: "unknown"},
		Annotations: map[string]string{
			manifestutil.DockerReferenceDigestAnnotation: amd64.Digest.String(),
		},
	}
	index := ocispec.Index{
		Versioned: specs.Versioned{SchemaVersion: 2},
		MediaType: ocispec.MediaTypeImageIndex,
		Manifests: []ocispec.Descriptor{amd64, amd64, attestation},
	}
	indexContent, err := json.Marshal(index)
	if err != nil {
		t.Fatal(err)
	}
	root := content.NewDescriptorFromBytes(ocispec.MediaTypeImageIndex, indexContent)
	if err := src.Push(ctx, root, bytes.NewReader(indexContent)); err != nil {
		t.Fatal(err)
	}
	opts := &copyOptions{Platforms: option.Platforms{Platforms: []*ocispec.Platform{{OS: "windows", Architecture: "amd64"}}}}

	_, _, _, err = filterManifestByPlatform(ctx, src, root, opts)
	if err == nil {
		t.Fatal("filterManifestByPlatform() error = nil, want unmatched platform error")
	}
	if got := err.Error(); !strings.Contains(got, "available platforms in index: [linux/amd64]") || strings.Contains(got, "unknown/unknown") {
		t.Fatalf("filterManifestByPlatform() error = %q, want one image platform and no attestation platform", got)
	}
}

func Test_filterManifestByPlatform_selectsSharedDigestByPosition(t *testing.T) {
	ctx := context.Background()
	src := memory.New()
	sharedDigest := digest.FromString("shared-arm-manifest")
	index := ocispec.Index{
		Versioned: specs.Versioned{SchemaVersion: 2},
		MediaType: ocispec.MediaTypeImageIndex,
		Manifests: []ocispec.Descriptor{
			{MediaType: ocispec.MediaTypeImageManifest, Digest: digest.FromString("amd64"), Size: 10, Platform: &ocispec.Platform{OS: "linux", Architecture: "amd64"}},
			{MediaType: ocispec.MediaTypeImageManifest, Digest: sharedDigest, Size: 20, Platform: &ocispec.Platform{OS: "linux", Architecture: "arm", Variant: "v6"}},
			{MediaType: ocispec.MediaTypeImageManifest, Digest: sharedDigest, Size: 20, Platform: &ocispec.Platform{OS: "linux", Architecture: "arm", Variant: "v7"}},
		},
	}
	indexContent, err := json.Marshal(index)
	if err != nil {
		t.Fatal(err)
	}
	root := content.NewDescriptorFromBytes(ocispec.MediaTypeImageIndex, indexContent)
	if err := src.Push(ctx, root, bytes.NewReader(indexContent)); err != nil {
		t.Fatal(err)
	}
	opts := &copyOptions{Platforms: option.Platforms{Platforms: []*ocispec.Platform{
		{OS: "linux", Architecture: "amd64"},
		{OS: "linux", Architecture: "arm", Variant: "v7"},
	}}}

	_, _, kept, err := filterManifestByPlatform(ctx, src, root, opts)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(kept, []int{0, 2}) {
		t.Fatalf("kept positions = %v, want [0 2]", kept)
	}
}

func Test_doMultipleCopy_copiesFilteredIndex(t *testing.T) {
	ctx := context.Background()
	src, root, index := newMultiPlatformSource(t)
	dst := memory.New()
	opts := &copyOptions{
		Platforms: option.Platforms{Platforms: []*ocispec.Platform{
			{OS: "linux", Architecture: "amd64"},
			{OS: "linux", Architecture: "arm", Variant: "v7"},
		}},
	}
	opts.From.Reference = "source"
	opts.To.Reference = "destination"
	indexContent, _, selected, err := filterManifestByPlatform(ctx, src, root, opts)
	if err != nil {
		t.Fatal(err)
	}
	statusHandler := discardCopyHandler{DiscardHandler: status.NewDiscardHandler()}
	metadataHandler := discardMetadataHandler{Discard: metadata.NewDiscardHandler()}
	if err := doMultipleCopy(ctx, logrus.New(), statusHandler, metadataHandler, src, dst, opts, root, indexContent, selected); err != nil {
		t.Fatal(err)
	}

	gotRoot, err := dst.Resolve(ctx, "destination")
	if err != nil {
		t.Fatal(err)
	}
	if content.Equal(gotRoot, root) {
		t.Fatal("filtered copy retained the original root digest")
	}
	filteredBytes, err := content.FetchAll(ctx, dst, gotRoot)
	if err != nil {
		t.Fatal(err)
	}
	var filtered ocispec.Index
	if err := json.Unmarshal(filteredBytes, &filtered); err != nil {
		t.Fatal(err)
	}
	if len(filtered.Manifests) != 2 {
		t.Fatalf("filtered index contains %d manifests, want 2", len(filtered.Manifests))
	}
	if filtered.Manifests[1].Platform.Variant != "v7" {
		t.Fatalf("filtered index contains %#v, want arm/v7", filtered.Manifests[1].Platform)
	}
	if exists, err := dst.Exists(ctx, index.Manifests[1]); err != nil {
		t.Fatal(err)
	} else if exists {
		t.Fatal("filtered copy included the unselected arm/v6 manifest")
	}
}

func Test_copyMultiplePlatforms_allSelectionPreservesRoot(t *testing.T) {
	ctx := context.Background()
	src, root, _ := newMultiPlatformSource(t)
	dst := memory.New()
	opts := &copyOptions{
		Platforms: option.Platforms{Platforms: []*ocispec.Platform{
			{OS: "linux", Architecture: "amd64"},
			{OS: "linux", Architecture: "arm"},
		}},
	}
	opts.From.Reference = "source"
	opts.To.Reference = "destination"
	statusHandler := discardCopyHandler{DiscardHandler: status.NewDiscardHandler()}
	metadataHandler := discardMetadataHandler{Discard: metadata.NewDiscardHandler()}
	if err := copyMultiplePlatforms(ctx, logrus.New(), statusHandler, metadataHandler, src, dst, opts); err != nil {
		t.Fatal(err)
	}
	got, err := dst.Resolve(ctx, "destination")
	if err != nil {
		t.Fatal(err)
	}
	if !content.Equal(got, root) {
		t.Fatalf("destination root = %v, want original root %v", got.Digest, root.Digest)
	}
}

func Test_copyMultiplePlatforms_equivalentSelectorsCopyManifest(t *testing.T) {
	ctx := context.Background()
	src, _, index := newMultiPlatformSource(t)
	index.Manifests = []ocispec.Descriptor{index.Manifests[0], index.Manifests[2]}
	indexContent, err := json.Marshal(index)
	if err != nil {
		t.Fatal(err)
	}
	root := content.NewDescriptorFromBytes(ocispec.MediaTypeImageIndex, indexContent)
	if err := src.Push(ctx, root, bytes.NewReader(indexContent)); err != nil {
		t.Fatal(err)
	}
	if err := src.Tag(ctx, root, "source"); err != nil {
		t.Fatal(err)
	}
	dst := memory.New()
	opts := &copyOptions{Platforms: option.Platforms{Platforms: []*ocispec.Platform{
		{OS: "linux", Architecture: "arm"},
		{OS: "linux", Architecture: "arm", Variant: "v7"},
	}}}
	opts.From.Reference = "source"
	opts.To.Reference = "destination"
	statusHandler := discardCopyHandler{DiscardHandler: status.NewDiscardHandler()}
	metadataHandler := discardMetadataHandler{Discard: metadata.NewDiscardHandler()}
	if err := copyMultiplePlatforms(ctx, logrus.New(), statusHandler, metadataHandler, src, dst, opts); err != nil {
		t.Fatal(err)
	}
	got, err := dst.Resolve(ctx, "destination")
	if err != nil {
		t.Fatal(err)
	}
	if got.MediaType != ocispec.MediaTypeImageManifest {
		t.Fatalf("destination media type = %q, want image manifest", got.MediaType)
	}
	if got.Digest != index.Manifests[1].Digest {
		t.Fatalf("destination digest = %v, want selected arm/v7 manifest %v", got.Digest, index.Manifests[1].Digest)
	}
}

func Test_copyMultiplePlatforms_buildxAttestationsPreserveRootAndSourceReference(t *testing.T) {
	ctx := context.Background()
	src, root, index := newBuildxMultiPlatformSource(t)
	dst := memory.New()
	opts := &copyOptions{
		Platforms: option.Platforms{Platforms: []*ocispec.Platform{
			{OS: "linux", Architecture: "amd64"},
			{OS: "linux", Architecture: "arm", Variant: "v6"},
			{OS: "linux", Architecture: "arm", Variant: "v7"},
		}},
	}
	opts.From.Reference = root.Digest.String()
	opts.From.Path = "registry.example/image"
	opts.From.RawReference = opts.From.Path + "@" + root.Digest.String()
	opts.To.Reference = "destination"
	statusHandler := discardCopyHandler{DiscardHandler: status.NewDiscardHandler()}
	metadataHandler := discardMetadataHandler{Discard: metadata.NewDiscardHandler()}
	if err := copyMultiplePlatforms(ctx, logrus.New(), statusHandler, metadataHandler, src, dst, opts); err != nil {
		t.Fatal(err)
	}
	got, err := dst.Resolve(ctx, "destination")
	if err != nil {
		t.Fatal(err)
	}
	if !content.Equal(got, root) {
		t.Fatalf("destination root = %v, want original root %v", got.Digest, root.Digest)
	}
	if opts.From.RawReference != "registry.example/image@"+root.Digest.String() {
		t.Fatalf("source reference = %q, want original source digest", opts.From.RawReference)
	}
	if len(index.Manifests) != 6 {
		t.Fatalf("buildx index has %d entries, want 6", len(index.Manifests))
	}
}

func Test_copyMultiplePlatforms_buildxSubsetKeepsOnlySelectedAttestations(t *testing.T) {
	ctx := context.Background()
	src, root, _ := newBuildxMultiPlatformSource(t)
	countingSrc := &fetchCountingTarget{ReadOnlyGraphTarget: src, root: root}
	dst := memory.New()
	opts := &copyOptions{
		Platforms: option.Platforms{Platforms: []*ocispec.Platform{
			{OS: "linux", Architecture: "amd64"},
			{OS: "linux", Architecture: "arm", Variant: "v7"},
		}},
	}
	opts.From.Reference = root.Digest.String()
	opts.From.Path = "registry.example/image"
	opts.From.RawReference = opts.From.Path + "@" + root.Digest.String()
	opts.To.Reference = "destination"
	statusHandler := discardCopyHandler{DiscardHandler: status.NewDiscardHandler()}
	metadataHandler := discardMetadataHandler{Discard: metadata.NewDiscardHandler()}
	if err := copyMultiplePlatforms(ctx, logrus.New(), statusHandler, metadataHandler, countingSrc, dst, opts); err != nil {
		t.Fatal(err)
	}
	if opts.From.RawReference != "registry.example/image@"+root.Digest.String() {
		t.Fatalf("source reference = %q, want original source digest", opts.From.RawReference)
	}
	if countingSrc.rootFetches != 1 {
		t.Fatalf("source index fetched %d times, want once", countingSrc.rootFetches)
	}
	gotRoot, err := dst.Resolve(ctx, "destination")
	if err != nil {
		t.Fatal(err)
	}
	if content.Equal(gotRoot, root) {
		t.Fatal("subset copy retained the original index digest")
	}
	filteredBytes, err := content.FetchAll(ctx, dst, gotRoot)
	if err != nil {
		t.Fatal(err)
	}
	var filtered ocispec.Index
	if err := json.Unmarshal(filteredBytes, &filtered); err != nil {
		t.Fatal(err)
	}
	if len(filtered.Manifests) != 4 {
		t.Fatalf("filtered index has %d entries, want two platforms and two attestations", len(filtered.Manifests))
	}
	for _, manifest := range filtered.Manifests {
		if manifest.Platform != nil && manifest.Platform.OS == "unknown" && manifest.Annotations[manifestutil.DockerReferenceDigestAnnotation] == "" {
			t.Fatal("retained buildx attestation has no subject reference")
		}
		if manifest.Platform != nil && manifest.Platform.Architecture == "arm" && manifest.Platform.Variant == "v6" {
			t.Fatal("filtered index contains unselected arm/v6 manifest")
		}
	}
}

func Test_doMultipleCopy_recursiveCopiesSelectedReferrer(t *testing.T) {
	ctx := context.Background()
	src, root, index := newMultiPlatformSource(t)
	referrer, err := oras.PackManifest(ctx, src, oras.PackManifestVersion1_1, "application/vnd.test.signature", oras.PackManifestOptions{Subject: &index.Manifests[0]})
	if err != nil {
		t.Fatal(err)
	}
	rootReferrer, err := oras.PackManifest(ctx, src, oras.PackManifestVersion1_1, "application/vnd.test.index-signature", oras.PackManifestOptions{Subject: &root})
	if err != nil {
		t.Fatal(err)
	}
	dst := memory.New()
	opts := &copyOptions{
		Platforms: option.Platforms{Platforms: []*ocispec.Platform{{OS: "linux", Architecture: "amd64"}}},
		recursive: true,
	}
	opts.From.Reference = "source"
	opts.To.Reference = "destination"
	var warning bytes.Buffer
	logger := logrus.New()
	logger.SetOutput(&warning)
	logger.SetFormatter(&logrus.TextFormatter{DisableTimestamp: true})
	indexContent, _, selected, err := filterManifestByPlatform(ctx, src, root, opts)
	if err != nil {
		t.Fatal(err)
	}
	statusHandler := discardCopyHandler{DiscardHandler: status.NewDiscardHandler()}
	metadataHandler := discardMetadataHandler{Discard: metadata.NewDiscardHandler()}
	if err := doMultipleCopy(ctx, logger, statusHandler, metadataHandler, src, dst, opts, root, indexContent, selected); err != nil {
		t.Fatal(err)
	}
	if exists, err := dst.Exists(ctx, referrer); err != nil {
		t.Fatal(err)
	} else if !exists {
		t.Fatal("recursive filtered copy did not include the selected manifest referrer")
	}
	if exists, err := dst.Exists(ctx, rootReferrer); err != nil {
		t.Fatal(err)
	} else if exists {
		t.Fatal("recursive filtered copy included a referrer of the original index")
	}
	if exists, err := dst.Exists(ctx, index.Manifests[1]); err != nil {
		t.Fatal(err)
	} else if exists {
		t.Fatal("recursive filtered copy included an unselected manifest")
	}
	if got := warning.String(); !strings.Contains(got, "level=warning") || !strings.Contains(got, "referrers of the source index are not copied") {
		t.Fatalf("warning = %q, want source-index referrer warning", got)
	}
}

func Test_doMultipleCopy_recursiveDoesNotWarnWithoutRootReferrers(t *testing.T) {
	ctx := context.Background()
	src, root, _ := newMultiPlatformSource(t)
	dst := memory.New()
	opts := &copyOptions{
		Platforms: option.Platforms{Platforms: []*ocispec.Platform{{OS: "linux", Architecture: "amd64"}}},
		recursive: true,
	}
	opts.From.Reference = "source"
	opts.To.Reference = "destination"
	var warning bytes.Buffer
	logger := logrus.New()
	logger.SetOutput(&warning)
	indexContent, _, selected, err := filterManifestByPlatform(ctx, src, root, opts)
	if err != nil {
		t.Fatal(err)
	}
	statusHandler := discardCopyHandler{DiscardHandler: status.NewDiscardHandler()}
	metadataHandler := discardMetadataHandler{Discard: metadata.NewDiscardHandler()}
	if err := doMultipleCopy(ctx, logger, statusHandler, metadataHandler, src, dst, opts, root, indexContent, selected); err != nil {
		t.Fatal(err)
	}
	if got := warning.String(); got != "" {
		t.Fatalf("warning = %q, want no warning for a referrer-free source index", got)
	}
}

type rootReferrersFailingSource struct {
	oras.ReadOnlyGraphTarget
	rootDigest digest.Digest
	err        error
}

func (s *rootReferrersFailingSource) Referrers(_ context.Context, desc ocispec.Descriptor, _ string, fn func([]ocispec.Descriptor) error) error {
	if desc.Digest == s.rootDigest {
		return s.err
	}
	return fn(nil)
}

func Test_doMultipleCopy_recursiveContinuesWhenRootReferrerProbeFails(t *testing.T) {
	ctx := context.Background()
	base, root, _ := newMultiPlatformSource(t)
	src := &rootReferrersFailingSource{ReadOnlyGraphTarget: base, rootDigest: root.Digest, err: errors.New("referrer lookup unavailable")}
	dst := memory.New()
	opts := &copyOptions{
		Platforms: option.Platforms{Platforms: []*ocispec.Platform{{OS: "linux", Architecture: "amd64"}}},
		recursive: true,
	}
	opts.From.Reference = "source"
	opts.To.Reference = "destination"
	indexContent, _, selected, err := filterManifestByPlatform(ctx, src, root, opts)
	if err != nil {
		t.Fatal(err)
	}
	root.Annotations = map[string]string{"stale": "annotation"}
	root.Data = []byte("stale descriptor data")
	var warning bytes.Buffer
	logger := logrus.New()
	logger.SetOutput(&warning)
	logger.SetFormatter(&logrus.TextFormatter{DisableTimestamp: true})
	statusHandler := discardCopyHandler{DiscardHandler: status.NewDiscardHandler()}
	metadataHandler := discardMetadataHandler{Discard: metadata.NewDiscardHandler()}
	if err := doMultipleCopy(ctx, logger, statusHandler, metadataHandler, src, dst, opts, root, indexContent, selected); err != nil {
		t.Fatalf("doMultipleCopy() error = %v, want copy to continue after warning probe failure", err)
	}
	if got := warning.String(); !strings.Contains(got, "level=warning") || !strings.Contains(got, "referrers of the source index are not copied") {
		t.Fatalf("warning = %q, want source-index referrer warning after probe failure", got)
	}
	gotRoot, err := dst.Resolve(ctx, "destination")
	if err != nil {
		t.Fatalf("destination was not copied: %v", err)
	}
	if gotRoot.Annotations != nil || len(gotRoot.Data) != 0 {
		t.Fatalf("filtered root retained source descriptor metadata: %#v", gotRoot)
	}
}

type testReferrerSource struct {
	*memory.Store
	called bool
}

func (s *testReferrerSource) Referrers(_ context.Context, _ ocispec.Descriptor, _ string, fn func([]ocispec.Descriptor) error) error {
	s.called = true
	return fn(nil)
}

func Test_doMultipleCopy_usesReferrerListerWrapper(t *testing.T) {
	ctx := context.Background()
	src := &testReferrerSource{Store: memory.New()}
	selectedContent := []byte("selected")
	unselectedContent := []byte("unselected")
	selected := content.NewDescriptorFromBytes("application/octet-stream", selectedContent)
	unselected := content.NewDescriptorFromBytes("application/octet-stream", unselectedContent)
	selected.Platform = &ocispec.Platform{OS: "linux", Architecture: "amd64"}
	unselected.Platform = &ocispec.Platform{OS: "linux", Architecture: "arm64"}
	for _, item := range []struct {
		desc ocispec.Descriptor
		data []byte
	}{
		{selected, selectedContent},
		{unselected, unselectedContent},
	} {
		if err := src.Push(ctx, item.desc, bytes.NewReader(item.data)); err != nil {
			t.Fatal(err)
		}
	}
	index := ocispec.Index{Versioned: specs.Versioned{SchemaVersion: 2}, MediaType: ocispec.MediaTypeImageIndex, Manifests: []ocispec.Descriptor{selected, unselected}}
	indexContent, err := json.Marshal(index)
	if err != nil {
		t.Fatal(err)
	}
	root := content.NewDescriptorFromBytes(ocispec.MediaTypeImageIndex, indexContent)
	if err := src.Push(ctx, root, bytes.NewReader(indexContent)); err != nil {
		t.Fatal(err)
	}
	if err := src.Tag(ctx, root, "source"); err != nil {
		t.Fatal(err)
	}
	dst := memory.New()
	opts := &copyOptions{
		Platforms: option.Platforms{Platforms: []*ocispec.Platform{{OS: "linux", Architecture: "amd64"}}},
	}
	opts.From.Reference = "source"
	opts.To.Reference = "destination"
	statusHandler := discardCopyHandler{DiscardHandler: status.NewDiscardHandler()}
	metadataHandler := discardMetadataHandler{Discard: metadata.NewDiscardHandler()}
	if err := doMultipleCopy(ctx, logrus.New(), statusHandler, metadataHandler, src, dst, opts, root, indexContent, []int{0}); err != nil {
		t.Fatal(err)
	}
	if got, err := dst.Resolve(ctx, "destination"); err != nil {
		t.Fatal(err)
	} else if got.Digest == root.Digest {
		t.Fatal("filtered copy retained the original root digest")
	}
}

func Test_filterManifestByPlatform_keepsAssociatedDescriptors(t *testing.T) {
	ctx := context.Background()
	src := memory.New()
	selected := ocispec.Descriptor{
		MediaType: ocispec.MediaTypeImageManifest,
		Digest:    digest.FromString("selected"),
		Size:      8,
		Platform:  &ocispec.Platform{OS: "linux", Architecture: "amd64"},
	}
	associated := ocispec.Descriptor{
		MediaType:   "application/vnd.in-toto+json",
		Digest:      digest.FromString("attestation"),
		Size:        10,
		Annotations: map[string]string{"vnd.docker.reference.digest": selected.Digest.String()},
	}
	unselected := ocispec.Descriptor{
		MediaType: ocispec.MediaTypeImageManifest,
		Digest:    digest.FromString("unselected"),
		Size:      10,
		Platform:  &ocispec.Platform{OS: "linux", Architecture: "arm64"},
	}
	index := ocispec.Index{Versioned: specs.Versioned{SchemaVersion: 2}, MediaType: ocispec.MediaTypeImageIndex, Manifests: []ocispec.Descriptor{selected, associated, unselected}}
	indexContent, err := json.Marshal(index)
	if err != nil {
		t.Fatal(err)
	}
	root := content.NewDescriptorFromBytes(ocispec.MediaTypeImageIndex, indexContent)
	if err := src.Push(ctx, root, bytes.NewReader(indexContent)); err != nil {
		t.Fatal(err)
	}
	opts := &copyOptions{Platforms: option.Platforms{Platforms: []*ocispec.Platform{{OS: "linux", Architecture: "amd64"}}}}
	_, _, filtered, err := filterManifestByPlatform(ctx, src, root, opts)
	if err != nil {
		t.Fatal(err)
	}
	if len(filtered) != 2 || filtered[0] != 0 || filtered[1] != 1 {
		t.Fatalf("filtered manifest positions = %#v, want [0 1]", filtered)
	}
}

func Test_copyMultiplePlatforms_plainManifestError(t *testing.T) {
	ctx := context.Background()
	src := memory.New()
	desc := content.NewDescriptorFromBytes(ocispec.MediaTypeImageManifest, manifestContent)
	if err := src.Push(ctx, desc, bytes.NewReader(manifestContent)); err != nil {
		t.Fatal(err)
	}
	if err := src.Tag(ctx, desc, "plain"); err != nil {
		t.Fatal(err)
	}
	for _, tt := range []struct {
		name          string
		rawReference  string
		wantReference string
	}{
		{name: "preserves input reference", rawReference: "src-layout:plain", wantReference: `"src-layout:plain"`},
		{name: "falls back to parsed reference", wantReference: `"plain"`},
	} {
		t.Run(tt.name, func(t *testing.T) {
			opts := &copyOptions{}
			opts.From.RawReference = tt.rawReference
			opts.From.Reference = "plain"
			err := copyMultiplePlatforms(ctx, logrus.New(), nil, nil, src, memory.New(), opts)
			if err == nil || !strings.Contains(err.Error(), tt.wantReference+" is not an image index or a manifest list") {
				t.Fatalf("copyMultiplePlatforms() error = %v, want source reference %s", err, tt.wantReference)
			}
			if !strings.Contains(err.Error(), "use a single --platform value") {
				t.Fatalf("copyMultiplePlatforms() error = %v, want recommendation", err)
			}
		})
	}
}

func Test_copyMultiplePlatforms_reportsIndexErrors(t *testing.T) {
	ctx := context.Background()
	t.Run("resolve failure", func(t *testing.T) {
		opts := &copyOptions{}
		opts.From.Reference = "missing"
		err := copyMultiplePlatforms(ctx, logrus.New(), nil, nil, memory.New(), memory.New(), opts)
		var copyErr *oras.CopyError
		if !errors.As(err, &copyErr) || copyErr.Origin != oras.CopyErrorOriginSource || !strings.Contains(err.Error(), "not found") {
			t.Fatalf("copyMultiplePlatforms() error = %v, want source resolve error", err)
		}
	})
	t.Run("malformed index", func(t *testing.T) {
		indexContent := []byte("{")
		root := content.NewDescriptorFromBytes(ocispec.MediaTypeImageIndex, indexContent)
		src := &fetchOverrideTarget{ReadOnlyGraphTarget: memory.New(), root: root, data: indexContent}
		opts := &copyOptions{}
		opts.From.Reference = "source"
		if err := copyMultiplePlatforms(ctx, logrus.New(), nil, nil, src, memory.New(), opts); err == nil || !strings.Contains(err.Error(), "failed to parse index") {
			t.Fatalf("copyMultiplePlatforms() error = %v, want index parse error", err)
		}
	})
	t.Run("index fetch failure", func(t *testing.T) {
		indexContent := []byte(`{"schemaVersion":2,"mediaType":"application/vnd.oci.image.index.v1+json","manifests":[]}`)
		root := content.NewDescriptorFromBytes(ocispec.MediaTypeImageIndex, indexContent)
		src := &fetchOverrideTarget{ReadOnlyGraphTarget: memory.New(), root: root, err: errors.New("fetch failed")}
		opts := &copyOptions{}
		opts.From.Reference = "source"
		if err := copyMultiplePlatforms(ctx, logrus.New(), nil, nil, src, memory.New(), opts); err == nil || !strings.Contains(err.Error(), "failed to fetch index") {
			t.Fatalf("copyMultiplePlatforms() error = %v, want fetch error", err)
		}
	})
	t.Run("unmatched requested platform", func(t *testing.T) {
		src, _, _ := newMultiPlatformSource(t)
		opts := &copyOptions{Platforms: option.Platforms{Platforms: []*ocispec.Platform{{OS: "windows", Architecture: "amd64"}}}}
		opts.From.Reference = "source"
		err := copyMultiplePlatforms(ctx, logrus.New(), nil, nil, src, memory.New(), opts)
		var platformError *oerrors.Error
		if !errors.As(err, &platformError) || !strings.Contains(err.Error(), "unmatched platforms") {
			t.Fatalf("copyMultiplePlatforms() error = %v, want unmatched platform error", err)
		}
	})
}

func Test_doMultipleCopy_rejectsInvalidFilteredIndex(t *testing.T) {
	opts := &copyOptions{}
	err := doMultipleCopy(context.Background(), logrus.New(), nil, nil, memory.New(), memory.New(), opts,
		ocispec.Descriptor{MediaType: ocispec.MediaTypeImageIndex}, []byte(`[]`), nil)
	if err == nil || !strings.Contains(err.Error(), "failed to filter index") {
		t.Fatalf("doMultipleCopy() error = %v, want filtered-index error", err)
	}
}

func Test_copyCmd_rejectsInvalidPlatform(t *testing.T) {
	cmd := copyCmd()
	cmd.SilenceErrors = true
	cmd.SilenceUsage = true
	cmd.SetOut(io.Discard)
	cmd.SetErr(io.Discard)
	cmd.SetArgs([]string{"--platform", "linux/amd64/variant/extra", "source", "destination"})
	if err := cmd.Execute(); err == nil || !strings.Contains(err.Error(), "failed to parse platform") {
		t.Fatalf("copyCmd().Execute() error = %v, want invalid platform error", err)
	}
}

func Test_copyCmd_includeReferrersFlags(t *testing.T) {
	cmd := copyCmd()
	// The new flag is the primary, non-deprecated flag.
	includeReferrers := cmd.Flags().Lookup("include-referrers")
	if includeReferrers == nil {
		t.Fatal("--include-referrers flag is not registered")
	}
	if includeReferrers.Deprecated != "" {
		t.Errorf("--include-referrers flag is deprecated: %q", includeReferrers.Deprecated)
	}
	// The old flag remains as a deprecated alias with the -r shorthand.
	recursive := cmd.Flags().Lookup("recursive")
	if recursive == nil {
		t.Fatal("--recursive flag is not registered")
	}
	if recursive.Deprecated == "" {
		t.Error("--recursive flag is not deprecated")
	}
	if recursive.Shorthand != "r" {
		t.Errorf("--recursive shorthand = %q, want %q", recursive.Shorthand, "r")
	}
	// Both flags control the same option.
	if err := cmd.Flags().Parse([]string{"--include-referrers"}); err != nil {
		t.Fatalf("failed to parse --include-referrers: %v", err)
	}
	got, err := cmd.Flags().GetBool("include-referrers")
	if err != nil {
		t.Fatal(err)
	}
	if !got {
		t.Error("--include-referrers did not set the option")
	}
	recursiveGot, err := cmd.Flags().GetBool("recursive")
	if err != nil {
		t.Fatal(err)
	}
	if !recursiveGot {
		t.Error("--recursive does not share the option set by --include-referrers")
	}
}

func Test_copyCmd_platformSelection(t *testing.T) {
	for _, tt := range []struct {
		name              string
		platforms         string
		wantMediaType     string
		wantManifestCount int
	}{
		{name: "single platform keeps manifest output", platforms: "linux/amd64", wantMediaType: ocispec.MediaTypeImageManifest},
		{name: "multiple platforms produce filtered index", platforms: "linux/amd64,linux/arm/v7", wantMediaType: ocispec.MediaTypeImageIndex, wantManifestCount: 2},
	} {
		t.Run(tt.name, func(t *testing.T) {
			ctx := context.Background()
			source, _, _ := newMultiPlatformSource(t)
			sourcePath := filepath.Join(t.TempDir(), "source")
			sourceLayout, err := oci.New(sourcePath)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := oras.Copy(ctx, source, "source", sourceLayout, "source", oras.DefaultCopyOptions); err != nil {
				t.Fatalf("failed to prepare source layout: %v", err)
			}

			destinationPath := filepath.Join(t.TempDir(), "destination")
			cmd := copyCmd()
			cmd.SetContext(ctx)
			cmd.SetOut(io.Discard)
			cmd.SetErr(io.Discard)
			cmd.SetArgs([]string{
				"--from-oci-layout", "--to-oci-layout", "--platform", tt.platforms,
				sourcePath + ":source", destinationPath + ":destination",
			})
			if err := cmd.Execute(); err != nil {
				t.Fatalf("copy command failed: %v", err)
			}

			destination, err := oci.New(destinationPath)
			if err != nil {
				t.Fatal(err)
			}
			root, err := destination.Resolve(ctx, "destination")
			if err != nil {
				t.Fatal(err)
			}
			if root.MediaType != tt.wantMediaType {
				t.Fatalf("destination media type = %q, want %q", root.MediaType, tt.wantMediaType)
			}
			if tt.wantManifestCount > 0 {
				data, err := content.FetchAll(ctx, destination, root)
				if err != nil {
					t.Fatal(err)
				}
				var index ocispec.Index
				if err := json.Unmarshal(data, &index); err != nil {
					t.Fatal(err)
				}
				if len(index.Manifests) != tt.wantManifestCount || index.Manifests[1].Platform.Variant != "v7" {
					t.Fatalf("filtered manifests = %#v, want amd64 and arm/v7", index.Manifests)
				}
			}
		})
	}
}

func Test_copyCmd_usesDestinationCredentials(t *testing.T) {
	const (
		fromUser = "from-user"
		fromPass = "from-pass"
		toUser   = "to-user"
		toPass   = "to-pass"
	)
	var destinationAuthenticated atomic.Bool
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		user, pass, ok := r.BasicAuth()
		switch {
		case strings.HasPrefix(r.URL.Path, "/v2/from/"):
			if !ok {
				w.Header().Set("WWW-Authenticate", `Basic realm="from"`)
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			if user != fromUser || pass != fromPass {
				w.WriteHeader(http.StatusForbidden)
				return
			}
			switch {
			case strings.Contains(r.URL.Path, "/manifests/") && (r.Method == http.MethodHead || r.Method == http.MethodGet):
				w.Header().Set("Content-Type", ocispec.MediaTypeImageManifest)
				w.Header().Set("Content-Length", fmt.Sprint(len(manifestContent)))
				w.WriteHeader(http.StatusOK)
				if r.Method == http.MethodGet {
					_, _ = w.Write(manifestContent)
				}
			case strings.HasSuffix(r.URL.Path, "/blobs/"+configDigest) && (r.Method == http.MethodHead || r.Method == http.MethodGet):
				w.Header().Set("Content-Type", "application/octet-stream")
				w.Header().Set("Content-Length", fmt.Sprint(len(configContent)))
				w.WriteHeader(http.StatusOK)
				if r.Method == http.MethodGet {
					_, _ = w.Write(configContent)
				}
			default:
				w.WriteHeader(http.StatusNotFound)
			}
		case strings.HasPrefix(r.URL.Path, "/v2/to/"):
			if !ok {
				w.Header().Set("WWW-Authenticate", `Basic realm="to"`)
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			if user != toUser || pass != toPass {
				w.WriteHeader(http.StatusForbidden)
				return
			}
			destinationAuthenticated.Store(true)
			switch {
			case strings.HasSuffix(r.URL.Path, "/blobs/"+configDigest) && r.Method == http.MethodHead:
				w.WriteHeader(http.StatusNotFound)
			case strings.HasSuffix(r.URL.Path, "/blobs/uploads/") && r.Method == http.MethodPost:
				w.Header().Set("Location", "/v2/to/blobs/uploads/test-upload")
				w.WriteHeader(http.StatusAccepted)
			case strings.HasSuffix(r.URL.Path, "/blobs/uploads/test-upload") && r.Method == http.MethodPut:
				w.WriteHeader(http.StatusCreated)
			case strings.Contains(r.URL.Path, "/manifests/") && r.Method == http.MethodHead:
				w.WriteHeader(http.StatusNotFound)
			case strings.Contains(r.URL.Path, "/manifests/") && r.Method == http.MethodPut:
				w.WriteHeader(http.StatusCreated)
			case strings.Contains(r.URL.Path, "/manifests/") && r.Method == http.MethodGet:
				w.Header().Set("Content-Type", ocispec.MediaTypeImageManifest)
				w.Header().Set("Content-Length", fmt.Sprint(len(manifestContent)))
				_, _ = w.Write(manifestContent)
			default:
				w.WriteHeader(http.StatusNotFound)
			}
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer ts.Close()

	u, err := url.Parse(ts.URL)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	cmd := copyCmd()
	cmd.SetOut(io.Discard)
	cmd.SetErr(io.Discard)
	cmd.SetArgs([]string{
		"--from-plain-http", "--to-plain-http",
		"--from-username", fromUser, "--from-password", fromPass,
		"--to-username", toUser, "--to-password", toPass,
		u.Host + "/from@" + manifestDigest,
		u.Host + "/to:test-tag",
	})
	if err := cmd.Execute(); err != nil {
		t.Fatalf("copy command failed: %v", err)
	}
	if !destinationAuthenticated.Load() {
		t.Fatal("destination never authenticated with the configured credentials")
	}
}

func Test_copyCmd_invalidExtraTag(t *testing.T) {
	cmd := copyCmd()
	cmd.SetArgs([]string{
		"localhost:5000/source:v1",
		"localhost:5000/destination:v1,,invalid@@tag",
	})

	err := cmd.Execute()
	if err == nil || err.Error() != "empty extra tag" {
		t.Fatalf("got %v, want empty extra tag error", err)
	}
}

// newPlatformIndex pushes to store an index of one linux/amd64 manifest and
// returns the index and the manifest.
func newPlatformIndex(t *testing.T, store *memory.Store, annotation string) (ocispec.Descriptor, ocispec.Descriptor) {
	t.Helper()
	ctx := context.Background()
	manifest, err := oras.PackManifest(ctx, store, oras.PackManifestVersion1_1, "application/vnd.test", oras.PackManifestOptions{
		ManifestAnnotations: map[string]string{"test": annotation},
	})
	if err != nil {
		t.Fatal(err)
	}
	manifest.Platform = &ocispec.Platform{OS: "linux", Architecture: "amd64"}
	indexContent, err := json.Marshal(ocispec.Index{
		Versioned: specs.Versioned{SchemaVersion: 2},
		MediaType: ocispec.MediaTypeImageIndex,
		Manifests: []ocispec.Descriptor{manifest},
	})
	if err != nil {
		t.Fatal(err)
	}
	index, err := oras.PushBytes(ctx, store, ocispec.MediaTypeImageIndex, indexContent)
	if err != nil {
		t.Fatal(err)
	}
	manifest.Platform = nil
	return index, manifest
}

// resolveFailTarget is a memory store whose Resolve fails for any reference.
type resolveFailTarget struct {
	*memory.Store
}

func (resolveFailTarget) Resolve(context.Context, string) (ocispec.Descriptor, error) {
	return ocispec.Descriptor{}, errors.New("resolve failed")
}

func Test_copyAndFinalize_warnsWhenReplacingIndex(t *testing.T) {
	const indexWarning = "currently points to multi-platform index"
	amd64 := &ocispec.Platform{OS: "linux", Architecture: "amd64"}
	tests := []struct {
		name string
		// tagDst tags the destination before the copy.
		tagDst      func(t *testing.T, dst *memory.Store, srcIndex, srcManifest ocispec.Descriptor)
		platform    *ocispec.Platform
		extraRefs   []string
		wantWarned  []string
		wantMissing bool
	}{
		{
			name: "platform copy over an index",
			tagDst: func(t *testing.T, dst *memory.Store, _, _ ocispec.Descriptor) {
				t.Helper()
				index, _ := newPlatformIndex(t, dst, "dst")
				for _, tag := range []string{"v1", "v2"} {
					if err := dst.Tag(context.Background(), index, tag); err != nil {
						t.Fatal(err)
					}
				}
			},
			platform:   amd64,
			extraRefs:  []string{"v2"},
			wantWarned: []string{`tag \"v1\"`, `tag \"v2\"`},
		},
		{
			name:     "missing destination tag",
			tagDst:   func(*testing.T, *memory.Store, ocispec.Descriptor, ocispec.Descriptor) {},
			platform: amd64,
		},
		{
			name: "copying the whole index",
			tagDst: func(t *testing.T, dst *memory.Store, _, _ ocispec.Descriptor) {
				t.Helper()
				index, _ := newPlatformIndex(t, dst, "dst")
				if err := dst.Tag(context.Background(), index, "v1"); err != nil {
					t.Fatal(err)
				}
			},
		},
		{
			name: "destination tag already has the manifest",
			tagDst: func(t *testing.T, dst *memory.Store, _, srcManifest ocispec.Descriptor) {
				t.Helper()
				src := memory.New()
				_, manifest := newPlatformIndex(t, src, "src")
				if manifest.Digest != srcManifest.Digest {
					t.Fatalf("manifest digest = %s, want %s", manifest.Digest, srcManifest.Digest)
				}
				if err := oras.CopyGraph(context.Background(), src, dst, manifest, oras.DefaultCopyGraphOptions); err != nil {
					t.Fatal(err)
				}
				if err := dst.Tag(context.Background(), manifest, "v1"); err != nil {
					t.Fatal(err)
				}
			},
			platform: amd64,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctx := context.Background()
			src := memory.New()
			srcIndex, srcManifest := newPlatformIndex(t, src, "src")
			if err := src.Tag(ctx, srcIndex, "src"); err != nil {
				t.Fatal(err)
			}
			dst := memory.New()
			tt.tagDst(t, dst, srcIndex, srcManifest)

			var opts copyOptions
			opts.From.Reference = "src"
			opts.To.Reference = "v1"
			opts.extraRefs = tt.extraRefs
			if tt.platform != nil {
				opts.Platforms.Platforms = []*ocispec.Platform{tt.platform}
			}
			var logs bytes.Buffer
			logger := logrus.New()
			logger.SetOutput(&logs)
			recorder := &displaytest.CallRecorder{}
			statusHandler := &displaytest.RecordingCopyStatusHandler{Recorder: recorder}
			metadataHandler := &displaytest.RecordingCopyMetadataHandler{Recorder: recorder}

			if err := copyAndFinalize(ctx, logger, statusHandler, metadataHandler, src, dst, &opts, true); err != nil {
				t.Fatalf("copyAndFinalize() error = %v", err)
			}

			got := logs.String()
			if len(tt.wantWarned) == 0 && strings.Contains(got, indexWarning) {
				t.Errorf("logs = %q, want no index replacement warning", got)
			}
			for _, want := range tt.wantWarned {
				if !strings.Contains(got, want+" "+indexWarning) || !strings.Contains(got, "copying replaces it") {
					t.Errorf("logs = %q, want a warning for %s", got, want)
				}
			}
			want := srcIndex
			if tt.platform != nil {
				want = srcManifest
			}
			for _, tag := range append([]string{"v1"}, tt.extraRefs...) {
				desc, err := dst.Resolve(ctx, tag)
				if err != nil {
					t.Fatal(err)
				}
				if desc.Digest != want.Digest {
					t.Errorf("tag %s = %s, want %s", tag, desc.Digest, want.Digest)
				}
			}
		})
	}
}

func Test_copyAndFinalize_copiesWhenReplacementCheckFails(t *testing.T) {
	ctx := context.Background()
	src := memory.New()
	srcIndex, _ := newPlatformIndex(t, src, "src")
	if err := src.Tag(ctx, srcIndex, "src"); err != nil {
		t.Fatal(err)
	}

	var opts copyOptions
	opts.From.Reference = "src"
	opts.To.Reference = "v1"
	opts.Platforms.Platforms = []*ocispec.Platform{{OS: "linux", Architecture: "amd64"}}
	var logs bytes.Buffer
	logger := logrus.New()
	logger.SetOutput(&logs)
	logger.SetLevel(logrus.DebugLevel)
	recorder := &displaytest.CallRecorder{}
	statusHandler := &displaytest.RecordingCopyStatusHandler{Recorder: recorder}
	metadataHandler := &displaytest.RecordingCopyMetadataHandler{Recorder: recorder}

	dst := resolveFailTarget{Store: memory.New()}
	if err := copyAndFinalize(ctx, logger, statusHandler, metadataHandler, src, dst, &opts, true); err != nil {
		t.Fatalf("copyAndFinalize() error = %v", err)
	}
	if got := logs.String(); !strings.Contains(got, "level=debug") || !strings.Contains(got, `failed to resolve destination tag \"v1\"`) {
		t.Errorf("logs = %q, want the failed lookup at debug level", got)
	}
	if _, err := dst.Store.Resolve(ctx, "v1"); err != nil {
		t.Errorf("v1 not tagged after the copy: %v", err)
	}
}

func Test_copyCmd_invalidOCILayoutDestinationReference(t *testing.T) {
	ctx := t.Context()
	tempDir := t.TempDir()
	srcDir := filepath.Join(tempDir, "src")
	srcStore, err := oci.New(srcDir)
	if err != nil {
		t.Fatal(err)
	}
	blob := []byte("hello")
	blobDesc := content.NewDescriptorFromBytes("application/octet-stream", blob)
	if err := srcStore.Push(ctx, blobDesc, bytes.NewReader(blob)); err != nil {
		t.Fatal(err)
	}
	manifestDesc, err := oras.PackManifest(ctx, srcStore, oras.PackManifestVersion1_1, "application/vnd.unknown.artifact.v1", oras.PackManifestOptions{
		Layers: []ocispec.Descriptor{blobDesc},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := srcStore.Tag(ctx, manifestDesc, "v1"); err != nil {
		t.Fatal(err)
	}

	tests := []struct {
		name string
		args func(dstDir string) []string
	}{
		{
			name: "to-oci-layout invalid tag",
			args: func(dstDir string) []string {
				return []string{"--from-oci-layout", srcDir + ":v1", "--to-oci-layout", dstDir + ":BAD TAG"}
			},
		},
		{
			name: "to-oci-layout-path invalid bare tag",
			args: func(dstDir string) []string {
				return []string{"--from-oci-layout", srcDir + ":v1", "--to-oci-layout-path", dstDir, "BAD TAG"}
			},
		},
		{
			name: "to-oci-layout-path invalid repository tag",
			args: func(dstDir string) []string {
				return []string{"--from-oci-layout", srcDir + ":v1", "--to-oci-layout-path", dstDir, "example.com/repo:BAD TAG"}
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name+" new layout", func(t *testing.T) {
			dstDir := filepath.Join(t.TempDir(), "dst")
			cmd := copyCmd()
			cmd.SetArgs(tt.args(dstDir))
			err := cmd.Execute()
			if err == nil || !errors.Is(err, errdef.ErrInvalidReference) || !strings.Contains(err.Error(), "BAD TAG") {
				t.Fatalf("got error %v, want ErrInvalidReference for BAD TAG", err)
			}
			if _, statErr := os.Stat(dstDir); !os.IsNotExist(statErr) {
				t.Fatalf("destination layout directory %q should not exist, statErr=%v", dstDir, statErr)
			}
		})

		t.Run(tt.name+" existing layout", func(t *testing.T) {
			dstDir := filepath.Join(t.TempDir(), "dst")
			setupCmd := copyCmd()
			setupCmd.SetArgs([]string{"--from-oci-layout", srcDir + ":v1", "--to-oci-layout", dstDir + ":existing"})
			if err := setupCmd.Execute(); err != nil {
				t.Fatalf("setup copy failed: %v", err)
			}
			indexPath := filepath.Join(dstDir, "index.json")
			before, err := os.ReadFile(indexPath)
			if err != nil {
				t.Fatal(err)
			}

			cmd := copyCmd()
			cmd.SetArgs(tt.args(dstDir))
			if err := cmd.Execute(); err == nil || !errors.Is(err, errdef.ErrInvalidReference) || !strings.Contains(err.Error(), "BAD TAG") {
				t.Fatalf("got error %v, want ErrInvalidReference for BAD TAG", err)
			}
			after, err := os.ReadFile(indexPath)
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(before, after) {
				t.Fatalf("index.json modified on invalid tag:\nbefore: %s\nafter:  %s", before, after)
			}
		})
	}

	t.Run("to-oci-layout accepts oci.Store ref.name references", func(t *testing.T) {
		for _, ref := range []string{"v1.0.0+build", "-lead", "foo/bar"} {
			dstDir := filepath.Join(t.TempDir(), "dst")
			cmd := copyCmd()
			cmd.SetArgs([]string{"--from-oci-layout", srcDir + ":v1", "--to-oci-layout", dstDir + ":" + ref})
			if err := cmd.Execute(); err != nil {
				t.Fatalf("ref %q: unexpected error: %v", ref, err)
			}
			dstStore, err := oci.New(dstDir)
			if err != nil {
				t.Fatalf("ref %q: failed to open dst store: %v", ref, err)
			}
			if _, err := dstStore.Resolve(ctx, ref); err != nil {
				t.Fatalf("ref %q: expected reference to be resolvable, got %v", ref, err)
			}
		}
	})

	t.Run("to-oci-layout-path accepts oci.Store ref.name references", func(t *testing.T) {
		for _, ref := range []string{"v1.0.0+build", "Foo/Bar:v1"} {
			dstDir := filepath.Join(t.TempDir(), "dst")
			cmd := copyCmd()
			cmd.SetArgs([]string{"--from-oci-layout", srcDir + ":v1", "--to-oci-layout-path", dstDir, ref})
			if err := cmd.Execute(); err != nil {
				t.Fatalf("ref %q: unexpected error: %v", ref, err)
			}
			dstStore, err := oci.New(dstDir)
			if err != nil {
				t.Fatalf("ref %q: failed to open dst store: %v", ref, err)
			}
			if _, err := dstStore.Resolve(ctx, ref); err != nil {
				t.Fatalf("ref %q: expected reference to be resolvable, got %v", ref, err)
			}
		}
	})
}

// pushReferrer pushes to src a manifest that refers to subject.
func pushReferrer(t *testing.T, src content.Pusher, subject ocispec.Descriptor, artifactType string) ocispec.Descriptor {
	t.Helper()
	ctx := context.Background()
	config := ocispec.DescriptorEmptyJSON
	if err := src.Push(ctx, config, bytes.NewReader(config.Data)); err != nil && !errors.Is(err, errdef.ErrAlreadyExists) {
		t.Fatal(err)
	}
	manifestBytes, err := json.Marshal(ocispec.Manifest{
		Versioned:    specs.Versioned{SchemaVersion: 2},
		MediaType:    ocispec.MediaTypeImageManifest,
		ArtifactType: artifactType,
		Config:       config,
		Layers:       []ocispec.Descriptor{},
		Subject:      &subject,
	})
	if err != nil {
		t.Fatal(err)
	}
	desc := content.NewDescriptorFromBytes(ocispec.MediaTypeImageManifest, manifestBytes)
	if err := src.Push(ctx, desc, bytes.NewReader(manifestBytes)); err != nil {
		t.Fatal(err)
	}
	return desc
}

// copyToLayout copies the artifact tagged "source" in src, and its referrers,
// into a new OCI layout and returns the path of the layout.
func copyToLayout(t *testing.T, src oras.ReadOnlyGraphTarget) string {
	t.Helper()
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "source")
	layout, err := oci.New(path)
	if err != nil {
		t.Fatal(err)
	}
	root, err := src.Resolve(ctx, "source")
	if err != nil {
		t.Fatal(err)
	}
	if err := recursiveCopy(ctx, src, layout, "source", root, oras.DefaultExtendedCopyGraphOptions); err != nil {
		t.Fatalf("failed to prepare source layout: %v", err)
	}
	return path
}

// runReferrersOnlyCopy runs oras cp --referrers-only from the source layout
// to a new destination layout and returns the destination and the output.
func runReferrersOnlyCopy(t *testing.T, sourcePath, destination string, args ...string) (*oci.Store, string) {
	t.Helper()
	destinationPath := filepath.Join(t.TempDir(), "destination")
	cmd := copyCmd()
	cmd.SetContext(context.Background())
	var out bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetErr(io.Discard)
	cmd.SetArgs(append([]string{
		"--from-oci-layout", "--to-oci-layout", "--referrers-only",
		sourcePath + ":source", destinationPath + destination,
	}, args...))
	if err := cmd.Execute(); err != nil {
		t.Fatalf("copy command failed: %v", err)
	}
	store, err := oci.New(destinationPath)
	if err != nil {
		t.Fatal(err)
	}
	return store, out.String()
}

func assertExists(t *testing.T, target content.ReadOnlyStorage, want bool, descs map[string]ocispec.Descriptor) {
	t.Helper()
	for name, desc := range descs {
		exists, err := target.Exists(context.Background(), desc)
		if err != nil {
			t.Fatal(err)
		}
		if exists != want {
			t.Errorf("%s exists in the destination = %v, want %v", name, exists, want)
		}
	}
}

func Test_copyCmd_referrersOnly(t *testing.T) {
	ctx := context.Background()
	src := memory.New()
	push := func(mediaType string, blob []byte) ocispec.Descriptor {
		desc := content.NewDescriptorFromBytes(mediaType, blob)
		if err := src.Push(ctx, desc, bytes.NewReader(blob)); err != nil {
			t.Fatal(err)
		}
		return desc
	}
	layerDesc := push(ocispec.MediaTypeImageLayer, []byte("image layer"))
	imageConfigDesc := push(ocispec.MediaTypeImageConfig, []byte(`{"architecture":"amd64","os":"linux"}`))
	imageBytes, err := json.Marshal(ocispec.Manifest{
		Versioned: specs.Versioned{SchemaVersion: 2},
		MediaType: ocispec.MediaTypeImageManifest,
		Config:    imageConfigDesc,
		Layers:    []ocispec.Descriptor{layerDesc},
	})
	if err != nil {
		t.Fatal(err)
	}
	imageDesc := push(ocispec.MediaTypeImageManifest, imageBytes)
	if err := src.Tag(ctx, imageDesc, "source"); err != nil {
		t.Fatal(err)
	}
	sbomDesc := pushReferrer(t, src, imageDesc, "application/vnd.test.sbom")
	signatureDesc := pushReferrer(t, src, sbomDesc, "application/vnd.test.signature")
	sourcePath := copyToLayout(t, src)

	destination, out := runReferrersOnlyCopy(t, sourcePath, ":v1,v2")
	assertExists(t, destination, true, map[string]ocispec.Descriptor{
		"sbom":                  sbomDesc,
		"signature of the sbom": signatureDesc,
	})
	assertExists(t, destination, false, map[string]ocispec.Descriptor{
		"image":        imageDesc,
		"image config": imageConfigDesc,
		"image layer":  layerDesc,
	})
	for _, tag := range []string{"v1", "v2"} {
		if _, err := destination.Resolve(ctx, tag); !errors.Is(err, errdef.ErrNotFound) {
			t.Errorf("Resolve(%q) error = %v, want %v", tag, err, errdef.ErrNotFound)
		}
	}
	if !strings.Contains(out, "Copied ") || strings.Contains(out, ":v1") {
		t.Errorf("output = %q, want the destination displayed without the tag", out)
	}
	// The referrers can still be discovered although the image is absent.
	referrers, err := registry.Referrers(ctx, destination, imageDesc, "")
	if err != nil {
		t.Fatal(err)
	}
	if len(referrers) != 1 || !content.Equal(referrers[0], sbomDesc) {
		t.Errorf("referrers of the image = %v, want [%v]", referrers, sbomDesc)
	}
}

func Test_copyCmd_referrersOnlyIndex(t *testing.T) {
	src, root, index := newMultiPlatformSource(t)
	indexReferrer := pushReferrer(t, src, root, "application/vnd.test.signature")
	amd64Referrer := pushReferrer(t, src, index.Manifests[0], "application/vnd.test.signature")
	armReferrer := pushReferrer(t, src, index.Manifests[1], "application/vnd.test.signature")
	sourcePath := copyToLayout(t, src)

	for _, tt := range []struct {
		name        string
		args        []string
		wantCopied  map[string]ocispec.Descriptor
		wantSkipped map[string]ocispec.Descriptor
	}{
		{
			name: "all platforms",
			wantCopied: map[string]ocispec.Descriptor{
				"referrer of the index": indexReferrer,
				"referrer of amd64":     amd64Referrer,
				"referrer of arm/v6":    armReferrer,
			},
			wantSkipped: map[string]ocispec.Descriptor{
				"index":  root,
				"amd64":  index.Manifests[0],
				"arm/v6": index.Manifests[1],
			},
		},
		{
			name: "one platform",
			args: []string{"--platform", "linux/amd64"},
			wantCopied: map[string]ocispec.Descriptor{
				"referrer of amd64": amd64Referrer,
			},
			wantSkipped: map[string]ocispec.Descriptor{
				"index":                 root,
				"amd64":                 index.Manifests[0],
				"referrer of the index": indexReferrer,
				"referrer of arm/v6":    armReferrer,
			},
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			destination, _ := runReferrersOnlyCopy(t, sourcePath, "", tt.args...)
			assertExists(t, destination, true, tt.wantCopied)
			assertExists(t, destination, false, tt.wantSkipped)
		})
	}
}

func Test_copyCmd_referrersOnlyWithoutReferrers(t *testing.T) {
	src, root, _ := newMultiPlatformSource(t)
	sourcePath := copyToLayout(t, src)

	destination, _ := runReferrersOnlyCopy(t, sourcePath, "")
	assertExists(t, destination, false, map[string]ocispec.Descriptor{"index": root})
}

func Test_copyCmd_referrersOnlyInvalidFlags(t *testing.T) {
	for _, tt := range []struct {
		name    string
		args    []string
		wantErr string
	}{
		{
			name:    "with --include-referrers",
			args:    []string{"--include-referrers"},
			wantErr: "--referrers-only, --include-referrers cannot be used at the same time",
		},
		{
			name:    "with --recursive",
			args:    []string{"-r"},
			wantErr: "--referrers-only, --recursive cannot be used at the same time",
		},
		{
			name:    "with more than one platform",
			args:    []string{"--platform", "linux/amd64,linux/arm64"},
			wantErr: "--referrers-only cannot be used with more than one platform",
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			cmd := copyCmd()
			cmd.SetContext(context.Background())
			cmd.SetOut(io.Discard)
			cmd.SetErr(io.Discard)
			cmd.SetArgs(append([]string{"--referrers-only", "localhost:5000/from:v1", "localhost:5000/to"}, tt.args...))
			err := cmd.Execute()
			if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("copy command error = %v, want %q", err, tt.wantErr)
			}
		})
	}
}

func Test_copyCmd_recursiveWithIncludeReferrers(t *testing.T) {
	src, _, _ := newMultiPlatformSource(t)
	sourcePath := copyToLayout(t, src)

	// -r is a deprecated alias of --include-referrers, so both can be given.
	cmd := copyCmd()
	cmd.SetContext(context.Background())
	cmd.SetOut(io.Discard)
	cmd.SetErr(io.Discard)
	cmd.SetArgs([]string{"--from-oci-layout", "--to-oci-layout", "-r", "--include-referrers", sourcePath + ":source", filepath.Join(t.TempDir(), "destination") + ":copied"})
	if err := cmd.Execute(); err != nil {
		t.Fatalf("copy command failed: %v", err)
	}
}

func Test_copyCmd_referrersOnlySourceNotFound(t *testing.T) {
	src, _, _ := newMultiPlatformSource(t)
	sourcePath := copyToLayout(t, src)

	cmd := copyCmd()
	cmd.SetContext(context.Background())
	cmd.SetOut(io.Discard)
	cmd.SetErr(io.Discard)
	cmd.SetArgs([]string{"--from-oci-layout", "--to-oci-layout", "--referrers-only", sourcePath + ":missing", filepath.Join(t.TempDir(), "destination")})
	if err := cmd.Execute(); err == nil || !strings.Contains(err.Error(), "failed to resolve missing") {
		t.Fatalf("copy command error = %v, want a resolve error", err)
	}
}

// Test_copyCmd_referrersOnlyAbsentSubject copies from a layout written by
// oras cp --referrers-only, which holds the referrers but not their subject.
func Test_copyCmd_referrersOnlyAbsentSubject(t *testing.T) {
	src, root, index := newMultiPlatformSource(t)
	amd64 := index.Manifests[0]
	indexReferrer := pushReferrer(t, src, root, "application/vnd.test.signature")
	amd64Referrer := pushReferrer(t, src, amd64, "application/vnd.test.sbom")
	nestedReferrer := pushReferrer(t, src, amd64Referrer, "application/vnd.test.signature")
	sourcePath := filepath.Join(t.TempDir(), "source")
	run := func(args ...string) (string, error) {
		cmd := copyCmd()
		cmd.SetContext(context.Background())
		var stderr bytes.Buffer
		cmd.SetOut(io.Discard)
		cmd.SetErr(&stderr)
		cmd.SetArgs(append([]string{"--from-oci-layout", "--to-oci-layout"}, args...))
		err := cmd.Execute()
		return stderr.String(), err
	}
	const warning = "referrers of the manifests it lists are not copied"
	if stderr, err := run("--referrers-only", copyToLayout(t, src)+":source", sourcePath); err != nil || strings.Contains(stderr, warning) {
		t.Fatalf("failed to prepare source layout: error = %v, stderr = %q", err, stderr)
	}

	for _, tt := range []struct {
		name        string
		subject     ocispec.Descriptor
		wantWarning bool
		wantCopied  map[string]ocispec.Descriptor
		wantSkipped map[string]ocispec.Descriptor
	}{
		{
			name:    "image",
			subject: amd64,
			wantCopied: map[string]ocispec.Descriptor{
				"referrer of amd64":                 amd64Referrer,
				"referrer of the referrer of amd64": nestedReferrer,
			},
			wantSkipped: map[string]ocispec.Descriptor{"amd64": amd64, "referrer of the index": indexReferrer},
		},
		{
			// The manifests of an absent index are unknown.
			name:        "index",
			subject:     root,
			wantWarning: true,
			wantCopied:  map[string]ocispec.Descriptor{"referrer of the index": indexReferrer},
			wantSkipped: map[string]ocispec.Descriptor{"index": root, "referrer of amd64": amd64Referrer},
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			destinationPath := filepath.Join(t.TempDir(), "destination")
			stderr, err := run("--referrers-only", sourcePath+"@"+tt.subject.Digest.String(), destinationPath)
			if err != nil {
				t.Fatalf("copy command failed: %v", err)
			}
			if got := strings.Contains(stderr, warning); got != tt.wantWarning {
				t.Errorf("stderr = %q, want the warning = %v", stderr, tt.wantWarning)
			}
			destination, err := oci.New(destinationPath)
			if err != nil {
				t.Fatal(err)
			}
			assertExists(t, destination, true, tt.wantCopied)
			assertExists(t, destination, false, tt.wantSkipped)
		})
	}

	for _, tt := range []struct {
		name string
		flag string
		dgst digest.Digest
	}{
		{name: "with --include-referrers", flag: "--include-referrers", dgst: amd64.Digest},
		{name: "without referrers", flag: "--referrers-only", dgst: index.Manifests[1].Digest},
	} {
		t.Run(tt.name, func(t *testing.T) {
			want := fmt.Sprintf("failed to resolve %s: ", tt.dgst)
			if _, err := run(tt.flag, sourcePath+"@"+tt.dgst.String(), filepath.Join(t.TempDir(), "destination")); err == nil || !strings.Contains(err.Error(), want) {
				t.Fatalf("copy command error = %v, want %q", err, want)
			}
		})
	}
}

// existsFailTarget is a memory store that fails to check whether content exists.
type existsFailTarget struct {
	*memory.Store
	err error
}

func (t existsFailTarget) Exists(context.Context, ocispec.Descriptor) (bool, error) {
	return false, t.err
}

func Test_copyAndFinalize_referrersOnlyExistsError(t *testing.T) {
	ctx := context.Background()
	src, root, _ := newMultiPlatformSource(t)
	if err := src.Tag(ctx, root, root.Digest.String()); err != nil {
		t.Fatal(err)
	}
	pushReferrer(t, src, root, "application/vnd.test.signature")

	var opts copyOptions
	opts.From.Reference = root.Digest.String()
	opts.referrersOnly = true
	recorder := &displaytest.CallRecorder{}
	statusHandler := &displaytest.RecordingCopyStatusHandler{Recorder: recorder}
	metadataHandler := &displaytest.RecordingCopyMetadataHandler{Recorder: recorder}

	wantErr := errors.New("connection refused")
	err := copyAndFinalize(ctx, logrus.New(), statusHandler, metadataHandler, existsFailTarget{Store: src, err: wantErr}, memory.New(), &opts, true)
	if !errors.Is(err, wantErr) {
		t.Fatalf("copyAndFinalize() error = %v, want %v", err, wantErr)
	}
	var copyErr *oras.CopyError
	if !errors.As(err, &copyErr) || copyErr.Origin != oras.CopyErrorOriginSource {
		t.Errorf("copyAndFinalize() error = %v, want an error from the source", err)
	}
}

// Test_copyReferrers_dropsOwnChildren covers a registry without Referrers API
// support that reports the children of an index as its referrers.
func Test_copyReferrers_dropsOwnChildren(t *testing.T) {
	ctx := context.Background()
	src, root, index := newMultiPlatformSource(t)
	referrer := pushReferrer(t, src, root, "application/vnd.test.signature")

	opts := oras.DefaultExtendedCopyGraphOptions
	opts.FindPredecessors = func(_ context.Context, _ content.ReadOnlyGraphStorage, desc ocispec.Descriptor) ([]ocispec.Descriptor, error) {
		if content.Equal(desc, root) {
			return append([]ocispec.Descriptor{referrer}, index.Manifests...), nil
		}
		return nil, nil
	}
	dst := memory.New()
	if err := copyReferrers(ctx, src, dst, root, false, opts); err != nil {
		t.Fatalf("copyReferrers() error = %v", err)
	}
	assertExists(t, dst, true, map[string]ocispec.Descriptor{"referrer": referrer})
	assertExists(t, dst, false, map[string]ocispec.Descriptor{
		"index":  root,
		"amd64":  index.Manifests[0],
		"arm/v6": index.Manifests[1],
		"arm/v7": index.Manifests[2],
	})
}

// Test_copyReferrers_nestedIndexes covers the nested shapes with a registry
// without Referrers API support that reports the children of every index as
// its referrers.
func Test_copyReferrers_nestedIndexes(t *testing.T) {
	ctx := context.Background()
	src := memory.New()
	amd64 := packTestManifest(t, src, "application/vnd.test.amd64", nil)
	inner := pushTestIndex(t, src, amd64)
	root := pushTestIndex(t, src, inner)
	bundled := packTestManifest(t, src, "application/vnd.test.bundled", nil)
	bundle := pushReferrerIndex(t, src, root, bundled)
	referrers := map[string]ocispec.Descriptor{
		"referrer of amd64":             pushReferrer(t, src, amd64, "application/vnd.test.signature"),
		"referrer of the nested index":  pushReferrer(t, src, inner, "application/vnd.test.signature"),
		"referrer index":                bundle,
		"manifest of the bundle":        bundled,
		"referrer of a bundle manifest": pushReferrer(t, src, bundled, "application/vnd.test.signature"),
	}

	opts := oras.DefaultExtendedCopyGraphOptions
	opts.FindPredecessors = listReferrersAndChildren
	dst := memory.New()
	if err := copyReferrers(ctx, src, dst, root, false, opts); err != nil {
		t.Fatalf("copyReferrers() error = %v", err)
	}
	assertExists(t, dst, true, referrers)
	assertExists(t, dst, false, map[string]ocispec.Descriptor{"index": root, "nested index": inner, "amd64": amd64})
}

// Test_copyReferrers_sparseNestedIndex guards an index that lists an index the
// source does not hold. Its manifests are not needed to copy the referrers.
func Test_copyReferrers_sparseNestedIndex(t *testing.T) {
	ctx := context.Background()
	src := memory.New()
	absent := content.NewDescriptorFromBytes(ocispec.MediaTypeImageIndex, []byte("absent"))
	root := pushTestIndex(t, src, absent)
	referrers := map[string]ocispec.Descriptor{
		"referrer of the index":        pushReferrer(t, src, root, "application/vnd.test.signature"),
		"referrer of the absent index": pushReferrer(t, src, absent, "application/vnd.test.signature"),
	}

	dst := memory.New()
	if err := copyReferrers(ctx, src, dst, root, false, oras.ExtendedCopyGraphOptions{FindPredecessors: listReferrers}); err != nil {
		t.Fatalf("copyReferrers() error = %v", err)
	}
	assertExists(t, dst, true, referrers)
}

// Test_copyReferrers_referrerInNestedIndex guards referrers that a nested index
// also lists, whether the index is found before or after the referrer.
func Test_copyReferrers_referrerInNestedIndex(t *testing.T) {
	ctx := context.Background()
	src := memory.New()
	amd64 := packTestManifest(t, src, "application/vnd.test.amd64", nil)
	arm64 := packTestManifest(t, src, "application/vnd.test.arm64", nil)
	amd64Signature := pushReferrer(t, src, amd64, "application/vnd.test.signature")
	arm64Signature := pushReferrer(t, src, arm64, "application/vnd.test.signature")
	// The signatures are subjects themselves, but still have to be copied.
	amd64Countersignature := pushReferrer(t, src, amd64Signature, "application/vnd.test.signature")
	arm64Countersignature := pushReferrer(t, src, arm64Signature, "application/vnd.test.signature")
	root := pushTestIndex(t, src,
		pushTestIndex(t, src, amd64Signature, arm64Signature),
		pushTestIndex(t, src, pushTestIndex(t, src, arm64)),
		amd64,
	)

	dst := memory.New()
	if err := copyReferrers(ctx, src, dst, root, false, oras.ExtendedCopyGraphOptions{FindPredecessors: listReferrers}); err != nil {
		t.Fatalf("copyReferrers() error = %v", err)
	}
	assertExists(t, dst, true, map[string]ocispec.Descriptor{
		"signature of amd64":        amd64Signature,
		"signature of arm64":        arm64Signature,
		"countersignature of amd64": amd64Countersignature,
		"countersignature of arm64": arm64Countersignature,
	})
	assertExists(t, dst, false, map[string]ocispec.Descriptor{"index": root, "amd64": amd64, "arm64": arm64})
}

// Test_copyReferrers_referrerIndexListsArtifactManifest guards a referrer index
// that lists manifests of the artifact. A registry may reject the index if they
// are left out.
func Test_copyReferrers_referrerIndexListsArtifactManifest(t *testing.T) {
	ctx := context.Background()
	src := memory.New()
	amd64 := packTestManifest(t, src, "application/vnd.test.amd64", nil)
	arm64 := packTestManifest(t, src, "application/vnd.test.arm64", nil)
	ppc64le := packTestManifest(t, src, "application/vnd.test.ppc64le", nil)
	inner := pushTestIndex(t, src, amd64, ppc64le)
	root := pushTestIndex(t, src, inner, arm64)
	rootBundle := pushReferrerIndex(t, src, root, amd64)
	innerBundle := pushReferrerIndex(t, src, inner, arm64)

	dst := memory.New()
	if err := copyReferrers(ctx, src, dst, root, false, oras.ExtendedCopyGraphOptions{FindPredecessors: listReferrers}); err != nil {
		t.Fatalf("copyReferrers() error = %v", err)
	}
	assertExists(t, dst, true, map[string]ocispec.Descriptor{"bundle of the index": rootBundle, "amd64": amd64, "bundle of the nested index": innerBundle, "arm64": arm64})
	assertExists(t, dst, false, map[string]ocispec.Descriptor{"index": root, "nested index": inner, "ppc64le": ppc64le})
}

// Test_copyReferrers_rootIsReferrer guards an index that refers to a referrer of
// a manifest it lists. The index itself is still not copied.
func Test_copyReferrers_rootIsReferrer(t *testing.T) {
	ctx := context.Background()
	src := memory.New()
	amd64 := packTestManifest(t, src, "application/vnd.test.amd64", nil)
	signature := pushReferrer(t, src, amd64, "application/vnd.test.signature")
	root := pushReferrerIndex(t, src, signature, amd64)

	dst := memory.New()
	if err := copyReferrers(ctx, src, dst, root, false, oras.ExtendedCopyGraphOptions{FindPredecessors: listReferrers}); err != nil {
		t.Fatalf("copyReferrers() error = %v", err)
	}
	assertExists(t, dst, true, map[string]ocispec.Descriptor{"signature": signature})
	assertExists(t, dst, false, map[string]ocispec.Descriptor{"index": root, "amd64": amd64})
}

// Test_copyReferrers_reportsContentOnce guards a referrer of a referrer, which
// must not be reported as copied and then as existing.
func Test_copyReferrers_reportsContentOnce(t *testing.T) {
	ctx := context.Background()
	src := memory.New()
	root := packTestManifest(t, src, "application/vnd.test.amd64", nil)
	sbom := pushReferrer(t, src, root, "application/vnd.test.sbom")
	signature := pushReferrer(t, src, sbom, "application/vnd.test.signature")

	opts := oras.ExtendedCopyGraphOptions{FindPredecessors: listReferrers}
	opts.OnCopySkipped = func(_ context.Context, desc ocispec.Descriptor) error {
		t.Errorf("%s was reported as existing", desc.Digest)
		return nil
	}
	dst := memory.New()
	if err := copyReferrers(ctx, src, dst, root, false, opts); err != nil {
		t.Fatalf("copyReferrers() error = %v", err)
	}
	assertExists(t, dst, true, map[string]ocispec.Descriptor{"sbom": sbom, "signature": signature})
}

func Test_copyCmd_referrersOfNestedIndex(t *testing.T) {
	ctx := context.Background()
	sourcePath := filepath.Join(t.TempDir(), "source")
	src, err := oci.New(sourcePath)
	if err != nil {
		t.Fatal(err)
	}
	amd64 := packTestManifest(t, src, "application/vnd.test.amd64", nil)
	root := pushTestIndex(t, src, pushTestIndex(t, src, amd64))
	if err := src.Tag(ctx, root, "source"); err != nil {
		t.Fatal(err)
	}
	referrer := pushReferrer(t, src, amd64, "application/vnd.test.signature")

	for _, flag := range []string{"--include-referrers", "--referrers-only"} {
		t.Run(flag, func(t *testing.T) {
			destinationPath := filepath.Join(t.TempDir(), "destination")
			cmd := copyCmd()
			cmd.SetContext(ctx)
			cmd.SetOut(io.Discard)
			cmd.SetErr(io.Discard)
			cmd.SetArgs([]string{"--from-oci-layout", "--to-oci-layout", flag, sourcePath + ":source", destinationPath})
			if err := cmd.Execute(); err != nil {
				t.Fatalf("copy command failed: %v", err)
			}
			destination, err := oci.New(destinationPath)
			if err != nil {
				t.Fatal(err)
			}
			assertExists(t, destination, true, map[string]ocispec.Descriptor{"referrer": referrer})
			assertExists(t, destination, flag == "--include-referrers", map[string]ocispec.Descriptor{"index": root, "amd64": amd64})
		})
	}
}

func Test_copyReferrers_defaultOptions(t *testing.T) {
	ctx := context.Background()
	src, root, index := newMultiPlatformSource(t)
	referrer := pushReferrer(t, src, index.Manifests[0], "application/vnd.test.signature")

	dst := memory.New()
	if err := copyReferrers(ctx, src, dst, root, false, oras.ExtendedCopyGraphOptions{}); err != nil {
		t.Fatalf("copyReferrers() error = %v", err)
	}
	assertExists(t, dst, true, map[string]ocispec.Descriptor{"referrer": referrer})
	assertExists(t, dst, false, map[string]ocispec.Descriptor{"index": root, "amd64": index.Manifests[0]})
}

func Test_copyReferrers_errors(t *testing.T) {
	ctx := context.Background()
	src, root, index := newMultiPlatformSource(t)
	pushReferrer(t, src, index.Manifests[0], "application/vnd.test.signature")
	// An OCI layout stores blobs by digest, so a blob that is not JSON can be
	// fetched as an index. The store rejects pushing it as one.
	invalidSrc, err := oci.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	invalidIndex := []byte("not json")
	invalidIndexDesc := content.NewDescriptorFromBytes(ocispec.MediaTypeImageLayer, invalidIndex)
	if err := invalidSrc.Push(ctx, invalidIndexDesc, bytes.NewReader(invalidIndex)); err != nil {
		t.Fatal(err)
	}
	invalidIndexDesc.MediaType = ocispec.MediaTypeImageIndex
	errFind := errors.New("find failed")
	var syntaxErr *json.SyntaxError

	tests := []struct {
		name    string
		src     oras.ReadOnlyGraphTarget
		root    ocispec.Descriptor
		opts    oras.ExtendedCopyGraphOptions
		wantErr func(error) bool
	}{
		{
			name:    "index not found",
			src:     src,
			root:    content.NewDescriptorFromBytes(ocispec.MediaTypeImageIndex, []byte("absent")),
			opts:    oras.DefaultExtendedCopyGraphOptions,
			wantErr: func(err error) bool { return errors.Is(err, errdef.ErrNotFound) },
		},
		{
			name:    "invalid index",
			src:     invalidSrc,
			root:    invalidIndexDesc,
			opts:    oras.DefaultExtendedCopyGraphOptions,
			wantErr: func(err error) bool { return errors.As(err, &syntaxErr) },
		},
		{
			name: "referrers lookup fails",
			src:  src,
			root: root,
			opts: oras.ExtendedCopyGraphOptions{
				FindPredecessors: func(context.Context, content.ReadOnlyGraphStorage, ocispec.Descriptor) ([]ocispec.Descriptor, error) {
					return nil, errFind
				},
			},
			wantErr: func(err error) bool { return errors.Is(err, errFind) },
		},
		{
			name: "successors lookup fails",
			src:  src,
			root: root,
			opts: oras.ExtendedCopyGraphOptions{
				CopyGraphOptions: oras.CopyGraphOptions{
					FindSuccessors: func(context.Context, content.Fetcher, ocispec.Descriptor) ([]ocispec.Descriptor, error) {
						return nil, errFind
					},
				},
			},
			wantErr: func(err error) bool { return errors.Is(err, errFind) },
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if err := copyReferrers(ctx, tt.src, memory.New(), tt.root, false, tt.opts); !tt.wantErr(err) {
				t.Errorf("copyReferrers() error = %v, want the %s error", err, tt.name)
			}
		})
	}
}

func Test_copyCmd_referrersOnlyArtifactType(t *testing.T) {
	const (
		sbomType      = "application/vnd.test.sbom"
		signatureType = "application/vnd.test.signature"
	)
	src, root, _ := newMultiPlatformSource(t)
	sbom := pushReferrer(t, src, root, sbomType)
	signature := pushReferrer(t, src, root, signatureType)
	sbomSignature := pushReferrer(t, src, sbom, signatureType)
	sourcePath := copyToLayout(t, src)

	for _, tt := range []struct {
		name         string
		artifactType string
		wantCopied   map[string]ocispec.Descriptor
		wantSkipped  map[string]ocispec.Descriptor
	}{
		{
			name:         "signatures",
			artifactType: signatureType,
			wantCopied:   map[string]ocispec.Descriptor{"signature": signature},
			// The signature of the SBOM is filtered in, but not reached
			// because the SBOM is filtered out.
			wantSkipped: map[string]ocispec.Descriptor{"index": root, "sbom": sbom, "signature of the sbom": sbomSignature},
		},
		{
			name:         "sboms",
			artifactType: sbomType,
			wantCopied:   map[string]ocispec.Descriptor{"sbom": sbom},
			wantSkipped:  map[string]ocispec.Descriptor{"index": root, "signature": signature, "signature of the sbom": sbomSignature},
		},
		{
			name:         "no match",
			artifactType: "application/vnd.test.unknown",
			wantSkipped:  map[string]ocispec.Descriptor{"index": root, "sbom": sbom, "signature": signature, "signature of the sbom": sbomSignature},
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			destination, _ := runReferrersOnlyCopy(t, sourcePath, "", "--artifact-type", tt.artifactType)
			assertExists(t, destination, true, tt.wantCopied)
			assertExists(t, destination, false, tt.wantSkipped)
		})
	}
}

func Test_copyCmd_artifactTypeRequiresReferrersOnly(t *testing.T) {
	cmd := copyCmd()
	cmd.SetContext(context.Background())
	cmd.SetOut(io.Discard)
	cmd.SetErr(io.Discard)
	cmd.SetArgs([]string{"--artifact-type", "application/vnd.test.signature", "localhost:5000/from:v1", "localhost:5000/to"})
	wantErr := "--artifact-type must be used in conjunction with --referrers-only"
	if err := cmd.Execute(); err == nil || !strings.Contains(err.Error(), wantErr) {
		t.Fatalf("copy command error = %v, want %q", err, wantErr)
	}
}
