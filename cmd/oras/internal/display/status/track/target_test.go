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

package track

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/opencontainers/go-digest"
	ocispec "github.com/opencontainers/image-spec/specs-go/v1"
	"github.com/oras-project/oras-go/v3"
	"github.com/oras-project/oras-go/v3/content"
	"github.com/oras-project/oras-go/v3/content/memory"
	"github.com/oras-project/oras-go/v3/content/oci"
	"github.com/oras-project/oras-go/v3/errdef"
	"github.com/oras-project/oras-go/v3/registry"
	"github.com/oras-project/oras-go/v3/registry/remote"
	"oras.land/oras/cmd/oras/internal/display/status/console"
	"oras.land/oras/internal/contentutil"
	"oras.land/oras/internal/progress"
	"oras.land/oras/internal/testutils"
)

type testGraphTarget struct {
	oras.GraphTarget
}

type testReferenceGraphTarget struct {
	oras.GraphTarget
}

type testMounterGraphTarget struct {
	oras.GraphTarget
	registry.Mounter
}

type testReferenceMounterGraphTarget struct {
	*testReferenceGraphTarget
	registry.Mounter
}

type testUnsafePusherGraphTarget struct {
	oras.GraphTarget
	unsafePush func(ctx context.Context, expected ocispec.Descriptor, r io.Reader) (ocispec.Descriptor, error)
}

func (t *testUnsafePusherGraphTarget) UnsafePush(ctx context.Context, expected ocispec.Descriptor, r io.Reader) (ocispec.Descriptor, error) {
	if t.unsafePush != nil {
		return t.unsafePush(ctx, expected, r)
	}
	return t.GraphTarget.(content.UnsafePusher).UnsafePush(ctx, expected, r)
}

type testReferenceUnsafePusherGraphTarget struct {
	*testReferenceGraphTarget
	content.UnsafePusher
}

type testMounterUnsafePusherGraphTarget struct {
	*testMounterGraphTarget
	content.UnsafePusher
}

type testReferenceMounterUnsafePusherGraphTarget struct {
	*testReferenceMounterGraphTarget
	content.UnsafePusher
}

func (t *testReferenceGraphTarget) PushReference(ctx context.Context, expected ocispec.Descriptor, content io.Reader, reference string) error {
	err := t.Push(ctx, expected, content)
	if err != nil {
		return err
	}
	return t.Tag(ctx, expected, reference)
}

func Test_referenceGraphTarget_PushReference(t *testing.T) {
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
	// test
	tag := "tagged"
	donePrompt := "done"
	prompt := map[progress.State]string{
		progress.StateTransmitted: donePrompt,
	}
	target, err := NewTarget(&testReferenceGraphTarget{src}, prompt, console.NewFileTerminal(device))
	if err != nil {
		t.Fatal(err)
	}
	if rgt, ok := target.(*referenceGraphTarget); ok {
		if err := rgt.PushReference(context.Background(), desc, r, tag); err != nil {
			t.Fatal(err)
		}
		if err := rgt.manager.Close(); err != nil {
			t.Fatal(err)
		}
	} else {
		t.Fatal("not testing based on a referenceGraphTarget")
	}
	// validate
	if err = testutils.MatchPipe(reader, device, donePrompt, desc.MediaType, "100.00%", desc.Digest.String()); err != nil {
		t.Fatal(err)
	}
}

func TestNewTarget_mountCapabilityMatchesUnderlyingTarget(t *testing.T) {
	store, err := oci.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	plainBase := &testGraphTarget{memory.New()}
	refBase := &testReferenceGraphTarget{plainBase}
	mountBase := &testMounterGraphTarget{GraphTarget: plainBase, Mounter: &remote.Repository{}}
	refMountBase := &testReferenceMounterGraphTarget{
		testReferenceGraphTarget: refBase,
		Mounter:                  &remote.Repository{},
	}
	memUnsafe := memory.New()

	for _, tc := range []struct {
		name             string
		underlying       oras.GraphTarget
		wantMount        bool
		wantReference    bool
		wantUnsafePusher bool
	}{
		{name: "plain", underlying: plainBase},
		{name: "memory", underlying: memUnsafe, wantUnsafePusher: true},
		{name: "OCI layout", underlying: store, wantUnsafePusher: true},
		{name: "remote", underlying: &remote.Repository{}, wantMount: true, wantReference: true, wantUnsafePusher: true},
		{name: "reference", underlying: refBase, wantReference: true},
		{name: "mounter", underlying: mountBase, wantMount: true},
		{name: "reference and mount", underlying: refMountBase, wantMount: true, wantReference: true},
		{name: "reference and unsafe pusher", underlying: &testReferenceUnsafePusherGraphTarget{
			testReferenceGraphTarget: refBase,
			UnsafePusher:             memUnsafe,
		}, wantReference: true, wantUnsafePusher: true},
		{name: "mounter and unsafe pusher", underlying: &testMounterUnsafePusherGraphTarget{
			testMounterGraphTarget: mountBase,
			UnsafePusher:           memUnsafe,
		}, wantMount: true, wantUnsafePusher: true},
		{name: "reference, mounter, and unsafe pusher", underlying: &testReferenceMounterUnsafePusherGraphTarget{
			testReferenceMounterGraphTarget: refMountBase,
			UnsafePusher:                    memUnsafe,
		}, wantMount: true, wantReference: true, wantUnsafePusher: true},
		{name: "traversing target over plain", underlying: contentutil.NewTraversingTarget(plainBase)},
		{name: "traversing target over memory", underlying: contentutil.NewTraversingTarget(memUnsafe), wantUnsafePusher: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, device, err := testutils.NewPipe()
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = device.Close() }()
			tracked, err := NewTarget(tc.underlying, nil, console.NewFileTerminal(device))
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = tracked.Close() }()
			_, mounted := tracked.(registry.Mounter)
			if mounted != tc.wantMount {
				t.Errorf("registry.Mounter supported = %v, want %v", mounted, tc.wantMount)
			}
			_, reference := tracked.(registry.ReferencePusher)
			if reference != tc.wantReference {
				t.Errorf("registry.ReferencePusher supported = %v, want %v", reference, tc.wantReference)
			}
			_, unsafe := tracked.(content.UnsafePusher)
			if unsafe != tc.wantUnsafePusher {
				t.Errorf("content.UnsafePusher supported = %v, want %v", unsafe, tc.wantUnsafePusher)
			}
		})
	}
}

func Test_graphTarget_Push_alreadyExists(t *testing.T) {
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
	if err := src.Push(context.Background(), desc, r); err != nil {
		t.Fatal("Failed to prepare test environment:", err)
	}
	// test
	donePrompt := "done"
	prompt := map[progress.State]string{
		progress.StateTransmitted: donePrompt,
	}
	target, err := NewTarget(&testGraphTarget{src}, prompt, console.NewFileTerminal(device))
	if err != nil {
		t.Fatal(err)
	}
	if gt, ok := target.(*graphTarget); ok {
		if err := gt.Push(context.Background(), desc, r); !errors.Is(err, errdef.ErrAlreadyExists) {
			t.Fatal("Expected ErrAlreadyExists, got:", err)
		}
		if err := gt.manager.Close(); err != nil {
			t.Fatal(err)
		}
	} else {
		t.Fatal("not testing based on a graphTarget")
	}
	// validate
	if err = testutils.MatchPipe(reader, device, donePrompt, desc.MediaType, "100.00%", desc.Digest.String()); err != nil {
		t.Fatal(err)
	}
}

func Test_unsafePusherGraphTarget_UnsafePush_liveProgress(t *testing.T) {
	reader, device, err := testutils.NewPipe()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = device.Close() }()

	var mu sync.Mutex
	var output bytes.Buffer
	drainDone := make(chan struct{})
	go func() {
		defer close(drainDone)
		buf := make([]byte, 4096)
		for {
			n, err := reader.Read(buf)
			if n > 0 {
				mu.Lock()
				_, _ = output.Write(buf[:n])
				mu.Unlock()
			}
			if err != nil {
				return
			}
		}
	}()

	src := memory.New()
	prompt := map[progress.State]string{
		progress.StateInitialized:  "Uploading",
		progress.StateTransmitting: "Uploading",
		progress.StateTransmitted:  "Uploaded",
		progress.StateExists:       "Exists",
	}
	target, err := NewTarget(src, prompt, console.NewFileTerminal(device))
	if err != nil {
		t.Fatal(err)
	}
	up, ok := target.(content.UnsafePusher)
	if !ok {
		t.Fatalf("NewTarget(%T) does not implement content.UnsafePusher", src)
	}

	pr, pw := io.Pipe()
	chunk := bytes.Repeat([]byte("a"), 1024)
	tail := bytes.Repeat([]byte("b"), 1024)
	var fullPayload bytes.Buffer

	type pushResult struct {
		desc ocispec.Descriptor
		err  error
	}
	resCh := make(chan pushResult, 1)
	go func() {
		defer func() { _ = pr.Close() }()
		desc, err := up.UnsafePush(context.Background(), ocispec.Descriptor{
			MediaType: ocispec.MediaTypeImageLayer,
			Size:      -1,
			Annotations: map[string]string{
				ocispec.AnnotationTitle: "stream.bin",
			},
		}, pr)
		resCh <- pushResult{desc: desc, err: err}
	}()

	const maxChunks = 256
	deadline := time.Now().Add(5 * time.Second)
	for i := 0; ; i++ {
		if i < maxChunks {
			if _, err := pw.Write(chunk); err != nil {
				t.Fatal(err)
			}
			fullPayload.Write(chunk)
		}
		time.Sleep(25 * time.Millisecond)

		mu.Lock()
		snap := output.String()
		mu.Unlock()
		if strings.Contains(snap, "Uploading") &&
			strings.Contains(snap, "stream.bin") &&
			strings.Contains(snap, " KB ") {
			if strings.Contains(snap, "Uploaded") {
				_ = pw.Close()
				t.Fatalf("unexpected Uploaded status before stream closed; output:\n%s", snap)
			}
			break
		}
		if time.Now().After(deadline) {
			_ = pw.Close()
			t.Fatalf("timed out waiting for live progress before stream closes; output so far:\n%s", snap)
		}
	}

	if _, err := pw.Write(tail); err != nil {
		t.Fatal(err)
	}
	fullPayload.Write(tail)
	if err := pw.Close(); err != nil {
		t.Fatal(err)
	}

	wantDigest := digest.FromBytes(fullPayload.Bytes())
	res := <-resCh
	if res.err != nil {
		t.Fatalf("UnsafePush() err = %v", res.err)
	}
	if res.desc.Digest != wantDigest || res.desc.Size != int64(fullPayload.Len()) {
		t.Fatalf("UnsafePush() desc = %+v, want digest %s and size %d", res.desc, wantDigest, fullPayload.Len())
	}
	if err := target.Close(); err != nil {
		t.Fatal(err)
	}
	_ = device.Close()
	<-drainDone

	mu.Lock()
	finalOut := output.String()
	mu.Unlock()
	if err := testutils.OrderedMatch(finalOut, "Uploading", "stream.bin", " KB ", "Uploaded", "stream.bin", "100.00%", wantDigest.String()); err != nil {
		t.Fatalf("final output mismatch: %v\noutput:\n%s", err, finalOut)
	}
}

func Test_unsafePusherGraphTarget_UnsafePush_alreadyExists(t *testing.T) {
	reader, device, err := testutils.NewPipe()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = device.Close() }()

	src := memory.New()
	payload := []byte("existing stream content")
	desc := ocispec.Descriptor{
		MediaType: ocispec.MediaTypeImageLayer,
		Digest:    digest.FromBytes(payload),
		Size:      int64(len(payload)),
		Annotations: map[string]string{
			ocispec.AnnotationTitle: "dup.bin",
		},
	}
	if err := src.Push(context.Background(), desc, bytes.NewReader(payload)); err != nil {
		t.Fatal(err)
	}

	prompt := map[progress.State]string{
		progress.StateInitialized:  "Uploading",
		progress.StateTransmitting: "Uploading",
		progress.StateTransmitted:  "Uploaded",
		progress.StateExists:       "Exists",
	}
	target, err := NewTarget(src, prompt, console.NewFileTerminal(device))
	if err != nil {
		t.Fatal(err)
	}
	up := target.(content.UnsafePusher)
	gotDesc, err := up.UnsafePush(context.Background(), ocispec.Descriptor{
		MediaType: ocispec.MediaTypeImageLayer,
		Size:      -1,
		Annotations: map[string]string{
			ocispec.AnnotationTitle: "dup.bin",
		},
	}, bytes.NewReader(payload))
	if !errors.Is(err, errdef.ErrAlreadyExists) {
		t.Fatalf("UnsafePush() err = %v, want ErrAlreadyExists", err)
	}
	if gotDesc.Digest != desc.Digest || gotDesc.Size != desc.Size {
		t.Fatalf("UnsafePush() desc = %+v, want %+v", gotDesc, desc)
	}
	if err := target.Close(); err != nil {
		t.Fatal(err)
	}
	if err = testutils.MatchPipe(reader, device, "Exists", "dup.bin", "100.00%", desc.Digest.String()); err != nil {
		t.Fatal(err)
	}
}

func Test_unsafePusherGraphTarget_UnsafePush_error(t *testing.T) {
	reader, device, err := testutils.NewPipe()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = device.Close() }()

	wantErr := errors.New("stream upload failed")
	src := &testUnsafePusherGraphTarget{
		GraphTarget: memory.New(),
		unsafePush: func(_ context.Context, _ ocispec.Descriptor, _ io.Reader) (ocispec.Descriptor, error) {
			return ocispec.Descriptor{}, wantErr
		},
	}
	prompt := map[progress.State]string{
		progress.StateInitialized:  "Uploading",
		progress.StateTransmitting: "Uploading",
		progress.StateTransmitted:  "Uploaded",
	}
	target, err := NewTarget(src, prompt, console.NewFileTerminal(device))
	if err != nil {
		t.Fatal(err)
	}
	up := target.(content.UnsafePusher)
	_, err = up.UnsafePush(context.Background(), ocispec.Descriptor{
		MediaType: ocispec.MediaTypeImageLayer,
		Size:      -1,
		Annotations: map[string]string{
			ocispec.AnnotationTitle: "fail.bin",
		},
	}, strings.NewReader("payload"))
	if !errors.Is(err, wantErr) {
		t.Fatalf("UnsafePush() err = %v, want %v", err, wantErr)
	}
	if err := target.Close(); err != nil {
		t.Fatal(err)
	}
	if err = testutils.MatchPipe(reader, device, "✗", "fail.bin"); err != nil {
		t.Fatal(err)
	}
}

func Test_unsafePusherGraphTarget_UnsafePush_alreadyExistsZeroDescriptor(t *testing.T) {
	reader, device, err := testutils.NewPipe()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = device.Close() }()

	src := &testUnsafePusherGraphTarget{
		GraphTarget: memory.New(),
		unsafePush: func(_ context.Context, _ ocispec.Descriptor, r io.Reader) (ocispec.Descriptor, error) {
			if _, copyErr := io.Copy(io.Discard, r); copyErr != nil {
				return ocispec.Descriptor{}, copyErr
			}
			return ocispec.Descriptor{}, errdef.ErrAlreadyExists
		},
	}
	prompt := map[progress.State]string{
		progress.StateInitialized:  "Uploading",
		progress.StateTransmitting: "Uploading",
		progress.StateTransmitted:  "Uploaded",
		progress.StateExists:       "Exists",
	}
	target, err := NewTarget(src, prompt, console.NewFileTerminal(device))
	if err != nil {
		t.Fatal(err)
	}
	up := target.(content.UnsafePusher)
	payload := bytes.Repeat([]byte("x"), 2048)
	_, err = up.UnsafePush(context.Background(), ocispec.Descriptor{
		MediaType: ocispec.MediaTypeImageLayer,
		Size:      -1,
		Annotations: map[string]string{
			ocispec.AnnotationTitle: "dup.bin",
		},
	}, bytes.NewReader(payload))
	if !errors.Is(err, errdef.ErrAlreadyExists) {
		t.Fatalf("UnsafePush() err = %v, want ErrAlreadyExists", err)
	}
	if err := target.Close(); err != nil {
		t.Fatal(err)
	}

	var buf bytes.Buffer
	done := make(chan struct{})
	go func() {
		defer close(done)
		_, _ = io.Copy(&buf, reader)
	}()
	_ = device.Close()
	<-done

	out := buf.String()
	if err := testutils.OrderedMatch(out, "Exists", "dup.bin"); err != nil {
		t.Fatalf("output mismatch: %v\noutput:\n%s", err, out)
	}
	if strings.Contains(out, "0/0  B") {
		t.Fatalf("expected original descriptor to be preserved rather than overwritten with zero-value descriptor; output:\n%s", out)
	}
}

type failingGraphTarget struct {
	oras.GraphTarget
	pushErr error
}

func (t *failingGraphTarget) Push(context.Context, ocispec.Descriptor, io.Reader) error {
	return t.pushErr
}

type failingReferenceGraphTarget struct {
	oras.GraphTarget
	pushRefErr error
}

func (t *failingReferenceGraphTarget) PushReference(context.Context, ocispec.Descriptor, io.Reader, string) error {
	return t.pushRefErr
}

type mockCloseTracker struct {
	updateErr error
	closed    bool
}

func (m *mockCloseTracker) Update(progress.Status) error { return m.updateErr }
func (m *mockCloseTracker) Fail(error) error             { return nil }
func (m *mockCloseTracker) Close() error {
	m.closed = true
	return nil
}

type mockReportManager struct {
	tracker progress.Tracker
}

func (m *mockReportManager) Track(ocispec.Descriptor) (progress.Tracker, error) {
	return m.tracker, nil
}
func (m *mockReportManager) Close() error { return nil }

func Test_graphTarget_Push_errorReportsFailure(t *testing.T) {
	reader, device, err := testutils.NewPipe()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = device.Close() }()

	wantErr := errors.New("push failed")
	prompt := map[progress.State]string{
		progress.StateInitialized:  "Uploading",
		progress.StateTransmitting: "Uploading",
		progress.StateTransmitted:  "Uploaded",
	}
	target, err := NewTarget(&failingGraphTarget{GraphTarget: memory.New(), pushErr: wantErr}, prompt, console.NewFileTerminal(device))
	if err != nil {
		t.Fatal(err)
	}
	desc := ocispec.Descriptor{
		MediaType: ocispec.MediaTypeImageLayer,
		Digest:    digest.FromString("payload"),
		Size:      7,
		Annotations: map[string]string{
			ocispec.AnnotationTitle: "fail.bin",
		},
	}
	if err := target.Push(t.Context(), desc, strings.NewReader("payload")); !errors.Is(err, wantErr) {
		t.Fatalf("Push() err = %v, want %v", err, wantErr)
	}
	if err := target.Close(); err != nil {
		t.Fatal(err)
	}
	if err := testutils.MatchPipe(reader, device, "✗", "fail.bin"); err != nil {
		t.Fatal(err)
	}
}

func Test_referenceGraphTarget_PushReference_errorAndAlreadyExists(t *testing.T) {
	t.Run("error reports failure", func(t *testing.T) {
		reader, device, err := testutils.NewPipe()
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = device.Close() }()

		wantErr := errors.New("push reference failed")
		prompt := map[progress.State]string{
			progress.StateInitialized:  "Uploading",
			progress.StateTransmitting: "Uploading",
			progress.StateTransmitted:  "Uploaded",
		}
		target, err := NewTarget(&failingReferenceGraphTarget{GraphTarget: memory.New(), pushRefErr: wantErr}, prompt, console.NewFileTerminal(device))
		if err != nil {
			t.Fatal(err)
		}
		desc := ocispec.Descriptor{
			MediaType: ocispec.MediaTypeImageManifest,
			Digest:    digest.FromString("manifest"),
			Size:      8,
			Annotations: map[string]string{
				ocispec.AnnotationTitle: "manifest.json",
			},
		}
		rp := target.(registry.ReferencePusher)
		if err := rp.PushReference(t.Context(), desc, strings.NewReader("manifest"), "v1"); !errors.Is(err, wantErr) {
			t.Fatalf("PushReference() err = %v, want %v", err, wantErr)
		}
		if err := target.Close(); err != nil {
			t.Fatal(err)
		}
		if err := testutils.MatchPipe(reader, device, "✗", "manifest.json"); err != nil {
			t.Fatal(err)
		}
	})

	t.Run("already exists reports done", func(t *testing.T) {
		reader, device, err := testutils.NewPipe()
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = device.Close() }()

		prompt := map[progress.State]string{
			progress.StateInitialized:  "Uploading",
			progress.StateTransmitting: "Uploading",
			progress.StateTransmitted:  "Uploaded",
		}
		target, err := NewTarget(&failingReferenceGraphTarget{GraphTarget: memory.New(), pushRefErr: errdef.ErrAlreadyExists}, prompt, console.NewFileTerminal(device))
		if err != nil {
			t.Fatal(err)
		}
		desc := ocispec.Descriptor{
			MediaType: ocispec.MediaTypeImageManifest,
			Digest:    digest.FromString("manifest"),
			Size:      8,
		}
		rp := target.(registry.ReferencePusher)
		if err := rp.PushReference(t.Context(), desc, strings.NewReader("manifest"), "v1"); !errors.Is(err, errdef.ErrAlreadyExists) {
			t.Fatalf("PushReference() err = %v, want ErrAlreadyExists", err)
		}
		if err := target.Close(); err != nil {
			t.Fatal(err)
		}
		if err := testutils.MatchPipe(reader, device, "Uploaded", "100.00%", desc.Digest.String()); err != nil {
			t.Fatal(err)
		}
	})
}

func Test_graphTarget_Report_closesTrackerOnUpdateError(t *testing.T) {
	wantErr := errors.New("update failed")
	tracker := &mockCloseTracker{updateErr: wantErr}
	target := NewTargetWithManager(memory.New(), &mockReportManager{tracker: tracker})
	if err := target.Report(ocispec.Descriptor{Size: 10}, progress.StateExists); !errors.Is(err, wantErr) {
		t.Fatalf("Report() err = %v, want %v", err, wantErr)
	}
	if !tracker.closed {
		t.Error("expected Report() to close tracker even when Update fails")
	}
}

func Test_graphTarget_Push_retry(t *testing.T) {
	blob := []byte("hello world")
	desc := ocispec.Descriptor{
		MediaType: "application/octet-stream",
		Digest:    digest.FromBytes(blob),
		Size:      int64(len(blob)),
	}
	path := filepath.Join(t.TempDir(), "blob")
	if err := os.WriteFile(path, blob, 0600); err != nil {
		t.Fatal(err)
	}
	file, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = file.Close() }()

	tests := []struct {
		name      string
		content   io.Reader
		wantRetry bool
	}{
		{"file", file, true},
		{"in-memory content", io.NopCloser(bytes.NewReader(blob)), true},
		{"section of a file", io.NopCloser(io.NewSectionReader(file, 0, desc.Size)), true},
		{"seekable content without io.ReaderAt", struct{ io.ReadSeeker }{bytes.NewReader(blob)}, false},
		{"content that cannot be read again", struct{ io.Reader }{bytes.NewReader(blob)}, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// a registry that fails the first upload
			var uploads []string
			ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.Method {
				case http.MethodPost:
					w.Header().Set("Location", "/v2/test/blobs/uploads/1")
					w.WriteHeader(http.StatusAccepted)
				case http.MethodPut:
					body, err := io.ReadAll(r.Body)
					if err != nil {
						t.Errorf("failed to read the upload: %v", err)
					}
					uploads = append(uploads, string(body))
					if len(uploads) == 1 {
						w.WriteHeader(http.StatusInternalServerError)
						return
					}
					w.WriteHeader(http.StatusCreated)
				default:
					t.Errorf("unexpected request: %s %s", r.Method, r.URL)
					w.WriteHeader(http.StatusNotFound)
				}
			}))
			defer ts.Close()
			repo, err := remote.NewRepository(strings.TrimPrefix(ts.URL, "http://") + "/test")
			if err != nil {
				t.Fatal(err)
			}
			repo.Registry.PlainHTTP = true

			target := NewTargetWithManager(repo, &mockReportManager{tracker: &mockCloseTracker{}})
			err = target.Push(t.Context(), desc, tt.content)
			want := []string{string(blob)}
			if tt.wantRetry {
				want = append(want, string(blob))
			}
			if (err == nil) != tt.wantRetry {
				t.Errorf("Push() error = %v, want retry %v", err, tt.wantRetry)
			}
			if !slices.Equal(uploads, want) {
				t.Errorf("uploads = %q, want %q", uploads, want)
			}
		})
	}
}
