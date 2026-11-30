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
	"sync"
	"testing"
	"time"

	"github.com/opencontainers/go-digest"
	ocispec "github.com/opencontainers/image-spec/specs-go/v1"
	"github.com/oras-project/oras-go/v3/content"
	"github.com/oras-project/oras-go/v3/registry"
	"oras.land/oras/internal/progress"
)

func TestFetcher_oneTrackerForTwoFetches(t *testing.T) {
	body := []byte("index")
	desc := blobDesc(body)
	base := &blobStore{blobs: map[digest.Digest][]byte{desc.Digest: body}}
	mgr := newFakeManager()
	f := newFetcher(base, mgr)

	for range 2 {
		rc, err := f.Fetch(context.Background(), desc)
		if err != nil {
			t.Fatalf("Fetch() error = %v", err)
		}
		if _, err := io.Copy(io.Discard, rc); err != nil {
			t.Fatalf("Read() error = %v", err)
		}
		if err := rc.Close(); err != nil {
			t.Fatalf("Close() error = %v", err)
		}
	}
	if got := len(mgr.trackers); got != 1 {
		t.Fatalf("trackers = %d, want 1", got)
	}
	if err := f.Finish(desc, nil); err != nil {
		t.Fatalf("Finish() error = %v", err)
	}
	if err := f.Close(); err != nil {
		t.Fatalf("Close() error = %v", err)
	}
	if !mgr.trackers[0].markedDone {
		t.Fatal("a passed node was not marked done")
	}
}

func TestFetcher_retryAfterFailureIsShown(t *testing.T) {
	body := []byte("layer")
	desc := blobDesc(body)
	base := &blobStore{blobs: map[digest.Digest][]byte{desc.Digest: body}}
	mgr := newFakeManager()
	f := newFetcher(base, mgr)
	read := func() {
		t.Helper()
		rc, err := f.Fetch(context.Background(), desc)
		if err != nil {
			t.Fatalf("Fetch() error = %v", err)
		}
		if _, err := io.Copy(io.Discard, rc); err != nil {
			t.Fatalf("Read() error = %v", err)
		}
		if err := rc.Close(); err != nil {
			t.Fatalf("Close() error = %v", err)
		}
	}

	read()
	unable := errors.New("unable to check")
	if err := f.Finish(desc, unable); err != nil {
		t.Fatalf("Finish(unable) error = %v", err)
	}
	read()
	if err := f.Finish(desc, nil); err != nil {
		t.Fatalf("Finish(nil) error = %v", err)
	}
	if err := f.Close(); err != nil {
		t.Fatalf("Close() error = %v", err)
	}
	if len(mgr.trackers) != 2 {
		t.Fatalf("trackers = %d, want 2", len(mgr.trackers))
	}
	if mgr.trackers[0].markedDone || !errors.Is(mgr.trackers[0].failErr, unable) {
		t.Fatalf("first attempt = failed %v done %v, want the first error and not done", mgr.trackers[0].failErr, mgr.trackers[0].markedDone)
	}
	if !mgr.trackers[1].markedDone || mgr.trackers[1].failErr != nil {
		t.Fatalf("retry = failed %v done %v, want done", mgr.trackers[1].failErr, mgr.trackers[1].markedDone)
	}
}

func TestFetcher_mismatchAfterFullReadIsFailed(t *testing.T) {
	body := []byte("layer")
	desc := blobDesc(body)
	base := &blobStore{blobs: map[digest.Digest][]byte{desc.Digest: body}}
	mgr := newFakeManager()
	f := newFetcher(base, mgr)

	rc, err := f.Fetch(context.Background(), desc)
	if err != nil {
		t.Fatalf("Fetch() error = %v", err)
	}
	got, err := io.ReadAll(rc)
	if err != nil {
		t.Fatalf("ReadAll() error = %v", err)
	}
	if !bytes.Equal(got, body) {
		t.Fatalf("ReadAll() = %q, want %q", got, body)
	}
	_ = rc.Close()

	mismatch := errors.New("mismatched digest")
	if err := f.Finish(desc, mismatch); err != nil {
		t.Fatalf("Finish() error = %v", err)
	}
	// A repeated result without another fetch must not add a row.
	if err := f.Finish(desc, mismatch); err != nil {
		t.Fatalf("Finish() again error = %v", err)
	}
	if got := len(mgr.trackers); got != 1 {
		t.Fatalf("trackers = %d, want 1", got)
	}
	if err := f.Close(); err != nil {
		t.Fatalf("Close() error = %v", err)
	}
	tr := mgr.trackers[0]
	if !errors.Is(tr.failErr, mismatch) {
		t.Fatalf("Fail() error = %v, want %v", tr.failErr, mismatch)
	}
	if tr.markedDone {
		t.Fatal("a mismatched node was marked done")
	}
}

func TestFetcher_failureBeforeReadGetsATracker(t *testing.T) {
	desc := blobDesc([]byte("missing"))
	missing := errors.New("not found")
	base := &blobStore{err: missing}
	mgr := newFakeManager()
	f := newFetcher(base, mgr)

	if _, err := f.Fetch(context.Background(), desc); !errors.Is(err, missing) {
		t.Fatalf("Fetch() error = %v, want %v", err, missing)
	}
	if len(mgr.trackers) != 0 {
		t.Fatalf("trackers = %d, want 0 before Finish", len(mgr.trackers))
	}
	if err := f.Finish(desc, missing); err != nil {
		t.Fatalf("Finish() error = %v", err)
	}
	if err := f.Close(); err != nil {
		t.Fatalf("Close() error = %v", err)
	}
	if len(mgr.trackers) != 1 {
		t.Fatalf("trackers = %d, want 1", len(mgr.trackers))
	}
	if !errors.Is(mgr.trackers[0].failErr, missing) || mgr.trackers[0].markedDone {
		t.Fatalf("tracker = failed %v done %v, want the fetch error and not done", mgr.trackers[0].failErr, mgr.trackers[0].markedDone)
	}
}

func TestFetcher_closeDoesNotHangOrMarkCancelledDone(t *testing.T) {
	desc := blobDesc([]byte("slow"))
	pr, pw := io.Pipe()
	base := &blobStore{rc: pr}
	mgr := newFakeManager()
	f := newFetcher(base, mgr)

	rc, err := f.Fetch(context.Background(), desc)
	if err != nil {
		t.Fatalf("Fetch() error = %v", err)
	}
	readDone := make(chan struct{})
	go func() {
		defer close(readDone)
		_, _ = io.Copy(io.Discard, rc)
	}()
	_ = pw.CloseWithError(context.Canceled)
	<-readDone
	_ = rc.Close()

	done := make(chan error, 1)
	go func() { done <- f.Close() }()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Close() error = %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("Close hung while a tracker was open")
	}
	tr := mgr.trackers[0]
	if tr.failErr == nil || tr.markedDone || !tr.closed {
		t.Fatalf("tracker failed=%v done=%v closed=%v, want failed, closed, not done", tr.failErr, tr.markedDone, tr.closed)
	}
}

func TestFetcher_referrersStayOnTheOriginalTarget(t *testing.T) {
	body := []byte("subject")
	desc := blobDesc(body)
	desc.MediaType = ocispec.MediaTypeImageManifest
	referrer := blobDesc([]byte("referrer"))
	base := &blobStore{blobs: map[digest.Digest][]byte{desc.Digest: body}, referrers: []ocispec.Descriptor{referrer}}
	f := newFetcher(base, newFakeManager())

	if _, ok := any(f).(registry.ReferrerLister); ok {
		t.Fatal("tracked fetcher implements ReferrerLister")
	}
	var got []ocispec.Descriptor
	if err := base.Referrers(context.Background(), desc, "", func(referrers []ocispec.Descriptor) error {
		got = referrers
		return nil
	}); err != nil {
		t.Fatalf("Referrers() error = %v", err)
	}
	if len(got) != 1 || got[0].Digest != referrer.Digest {
		t.Fatalf("Referrers() = %v, want %v", got, referrer)
	}
}

func TestFetcher_displayErrorDoesNotFailTheRead(t *testing.T) {
	body := []byte("layer-bytes")
	desc := blobDesc(body)
	displayErr := errors.New("display update failed")
	base := &blobStore{blobs: map[digest.Digest][]byte{desc.Digest: body}}
	mgr := newFakeManager()
	mgr.make = func(desc ocispec.Descriptor) *fakeTracker {
		return &fakeTracker{
			desc: desc,
			update: func(status progress.Status) error {
				if status.State == progress.StateTransmitting {
					return displayErr
				}
				return nil
			},
		}
	}
	f := newFetcher(base, mgr)

	rc, err := f.Fetch(context.Background(), desc)
	if err != nil {
		t.Fatalf("Fetch() error = %v", err)
	}
	got, err := io.ReadAll(rc)
	if err != nil {
		t.Fatalf("ReadAll() error = %v, want the bytes despite %v", err, displayErr)
	}
	if !bytes.Equal(got, body) {
		t.Fatalf("ReadAll() = %q, want %q", got, body)
	}
	if err := rc.Close(); err != nil {
		t.Fatalf("Close() error = %v", err)
	}
	if err := f.Finish(desc, nil); err != nil {
		t.Fatalf("Finish() error = %v", err)
	}
	if err := f.Close(); err != nil {
		t.Fatalf("Close() error = %v", err)
	}
	if !mgr.trackers[0].markedDone || mgr.trackers[0].failErr != nil {
		t.Fatalf("tracker failed %v done %v, want done", mgr.trackers[0].failErr, mgr.trackers[0].markedDone)
	}
}

type blobStore struct {
	content.ReadOnlyStorage
	blobs     map[digest.Digest][]byte
	referrers []ocispec.Descriptor
	err       error
	rc        io.ReadCloser
}

func (s *blobStore) Fetch(_ context.Context, desc ocispec.Descriptor) (io.ReadCloser, error) {
	if s.err != nil {
		return nil, s.err
	}
	if s.rc != nil {
		return s.rc, nil
	}
	return io.NopCloser(bytes.NewReader(s.blobs[desc.Digest])), nil
}

func (s *blobStore) Exists(context.Context, ocispec.Descriptor) (bool, error) {
	return s.err == nil, nil
}

func (s *blobStore) Referrers(_ context.Context, _ ocispec.Descriptor, _ string, fn func([]ocispec.Descriptor) error) error {
	return fn(s.referrers)
}

func blobDesc(body []byte) ocispec.Descriptor {
	return ocispec.Descriptor{
		MediaType: "application/octet-stream",
		Digest:    digest.FromBytes(body),
		Size:      int64(len(body)),
	}
}

type fakeManager struct {
	mu       sync.Mutex
	trackers []*fakeTracker
	closed   bool
	make     func(ocispec.Descriptor) *fakeTracker
}

func newFakeManager() *fakeManager {
	return &fakeManager{}
}

func (m *fakeManager) Track(desc ocispec.Descriptor) (progress.Tracker, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed {
		return nil, errors.New("manager stopped")
	}
	var tr *fakeTracker
	if m.make != nil {
		tr = m.make(desc)
	} else {
		tr = &fakeTracker{desc: desc}
	}
	m.trackers = append(m.trackers, tr)
	return tr, nil
}

func (m *fakeManager) Close() error {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, tr := range m.trackers {
		if !tr.closed {
			return errors.New("tracker still open")
		}
	}
	m.closed = true
	return nil
}

// fakeTracker follows the real status: Close marks the node done only when
// Fail was not called.
type fakeTracker struct {
	desc       ocispec.Descriptor
	failErr    error
	closed     bool
	markedDone bool
	update     func(progress.Status) error
}

func (t *fakeTracker) Update(status progress.Status) error {
	if t.update != nil {
		return t.update(status)
	}
	return nil
}

func (t *fakeTracker) Fail(err error) error {
	t.failErr = err
	return nil
}

func (t *fakeTracker) Close() error {
	t.closed = true
	if t.failErr == nil {
		t.markedDone = true
	}
	return nil
}
