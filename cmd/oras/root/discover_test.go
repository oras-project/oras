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
	"path"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/opencontainers/go-digest"
	ocispec "github.com/opencontainers/image-spec/specs-go/v1"
	"github.com/oras-project/oras-go/v3"
	"github.com/oras-project/oras-go/v3/content"
	"github.com/oras-project/oras-go/v3/content/memory"
	"github.com/oras-project/oras-go/v3/content/oci"
	"github.com/oras-project/oras-go/v3/errdef"
	"github.com/spf13/cobra"
	"oras.land/oras/cmd/oras/internal/display/displaytest"
)

// cyclicReferrerTarget is a minimal ReadOnlyGraphTarget that serves a
// configurable referrer graph via the Referrers API. It lets tests model a
// malicious registry that returns a cyclic referrer graph.
type cyclicReferrerTarget struct {
	referrers map[digest.Digest][]ocispec.Descriptor
}

func (t *cyclicReferrerTarget) Referrers(_ context.Context, desc ocispec.Descriptor, _ string, fn func(referrers []ocispec.Descriptor) error) error {
	return fn(t.referrers[desc.Digest])
}

func (t *cyclicReferrerTarget) Fetch(context.Context, ocispec.Descriptor) (io.ReadCloser, error) {
	return nil, errors.New("not implemented")
}

func (t *cyclicReferrerTarget) Exists(context.Context, ocispec.Descriptor) (bool, error) {
	return false, nil
}

func (t *cyclicReferrerTarget) Predecessors(context.Context, ocispec.Descriptor) ([]ocispec.Descriptor, error) {
	return nil, nil
}

func (t *cyclicReferrerTarget) Resolve(context.Context, string) (ocispec.Descriptor, error) {
	return ocispec.Descriptor{}, errors.New("not implemented")
}

func TestFetchAllReferrers_CyclicGraphTerminates(t *testing.T) {
	descA := ocispec.Descriptor{MediaType: ocispec.MediaTypeImageManifest, Digest: digest.FromString("A"), Size: 1}
	descB := ocispec.Descriptor{MediaType: ocispec.MediaTypeImageManifest, Digest: digest.FromString("B"), Size: 1}
	// A -> B -> A, a cycle a malicious registry could craft.
	target := &cyclicReferrerTarget{referrers: map[digest.Digest][]ocispec.Descriptor{
		descA.Digest: {descB},
		descB.Digest: {descA},
	}}
	recorder := &displaytest.CallRecorder{}
	handler := &displaytest.RecordingDiscoverHandler{Recorder: recorder}

	// depth 0 means unlimited; without cycle detection this never returns.
	if err := fetchAllReferrers(context.Background(), target, descA, "", handler, 0, make(map[digest.Digest]bool)); err != nil {
		t.Fatalf("fetchAllReferrers() error = %v", err)
	}
	// Each edge (A->B and B->A) is reported exactly once.
	calls := recorder.Snapshot()
	if got, want := calls, []string{"OnDiscovered", "OnDiscovered"}; !reflect.DeepEqual(got, want) {
		t.Errorf("handler calls = %v, want %v", got, want)
	}
}

func TestFetchAllReferrers_HandlerErrorStopsTraversal(t *testing.T) {
	wantedErr := errors.New("discover handler failed")
	desc := ocispec.Descriptor{Digest: digest.FromString("root"), MediaType: ocispec.MediaTypeImageManifest}
	target := &cyclicReferrerTarget{referrers: map[digest.Digest][]ocispec.Descriptor{
		desc.Digest: {{Digest: digest.FromString("child"), MediaType: ocispec.MediaTypeImageManifest}},
	}}
	recorder := &displaytest.CallRecorder{}
	handler := &displaytest.RecordingDiscoverHandler{Recorder: recorder, Err: wantedErr}
	if err := fetchAllReferrers(context.Background(), target, desc, "", handler, 0, make(map[digest.Digest]bool)); !errors.Is(err, wantedErr) {
		t.Fatalf("fetchAllReferrers() error = %v, want %v", err, wantedErr)
	}
	if got, want := recorder.Snapshot(), []string{"OnDiscovered"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("handler calls = %v, want %v", got, want)
	}
}

func TestDiscoverCmd_OutputDeprecationMessage(t *testing.T) {
	for _, format := range []string{"tree", "table", "json"} {
		t.Run(format, func(t *testing.T) {
			cmd := discoverCmd()
			var stderr bytes.Buffer
			cmd.SetErr(&stderr)
			if err := cmd.ParseFlags([]string{"--output", format}); err != nil {
				t.Fatal(err)
			}
			if err := cmd.PreRunE(cmd, []string{"localhost:5000/hello:v1"}); err != nil {
				t.Fatal(err)
			}
			want := "[DEPRECATED] --output is deprecated, try `--format " + format + "` instead"
			if !strings.Contains(stderr.String(), want) {
				t.Errorf("stderr = %q, want it to contain %q", stderr.String(), want)
			}
		})
	}
}

func Test_doDiscover_handlerCalls(t *testing.T) {
	ctx := context.Background()
	store := memory.New()
	subject, err := oras.PackManifest(ctx, store, oras.PackManifestVersion1_1, "application/example", oras.PackManifestOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := oras.PackManifest(ctx, store, oras.PackManifestVersion1_1, "application/example.referrer", oras.PackManifestOptions{Subject: &subject}); err != nil {
		t.Fatal(err)
	}
	recorder := &displaytest.CallRecorder{}
	handler := &displaytest.RecordingDiscoverHandler{Recorder: recorder}

	if err := doDiscover(ctx, store, subject, "", 0, handler); err != nil {
		t.Fatal(err)
	}
	if got, want := recorder.Snapshot(), []string{"OnDiscovered", "Render"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("handler calls = %v, want %v", got, want)
	}
}

func Test_doDiscover_handlerErrorSkipsRender(t *testing.T) {
	ctx := context.Background()
	store := memory.New()
	subject, err := oras.PackManifest(ctx, store, oras.PackManifestVersion1_1, "application/example", oras.PackManifestOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := oras.PackManifest(ctx, store, oras.PackManifestVersion1_1, "application/example.referrer", oras.PackManifestOptions{Subject: &subject}); err != nil {
		t.Fatal(err)
	}
	wantErr := errors.New("discover handler failed")
	recorder := &displaytest.CallRecorder{}
	handler := &displaytest.RecordingDiscoverHandler{Recorder: recorder, Err: wantErr}

	if err := doDiscover(ctx, store, subject, "", 0, handler); !errors.Is(err, wantErr) {
		t.Fatalf("doDiscover() error = %v, want %v", err, wantErr)
	}
	if got, want := recorder.Snapshot(), []string{"OnDiscovered"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("handler calls = %v, want %v", got, want)
	}
}

// orderedDiscoverHandler records the digests of the discovered referrers.
type orderedDiscoverHandler struct {
	digests []digest.Digest
}

func (h *orderedDiscoverHandler) OnDiscovered(referrer, _ ocispec.Descriptor) error {
	h.digests = append(h.digests, referrer.Digest)
	return nil
}

func (h *orderedDiscoverHandler) Render() error {
	return nil
}

func Test_doDiscover_layoutOrder(t *testing.T) {
	ctx := t.Context()
	store, err := oci.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	pack := func(name string, subject *ocispec.Descriptor) ocispec.Descriptor {
		t.Helper()
		desc, err := oras.PackManifest(ctx, store, oras.PackManifestVersion1_1, "application/"+name, oras.PackManifestOptions{Subject: subject})
		if err != nil {
			t.Fatal(err)
		}
		return desc
	}
	byDigest := func(a, b ocispec.Descriptor) int {
		return strings.Compare(a.Digest.String(), b.Digest.String())
	}

	// Enough referrers at both levels that a random order is not sorted by chance.
	subject := pack("subject", nil)
	var direct []ocispec.Descriptor
	for i := range 8 {
		direct = append(direct, pack(fmt.Sprintf("direct.%d", i), &subject))
	}
	var nested []ocispec.Descriptor
	for i := range 8 {
		nested = append(nested, pack(fmt.Sprintf("nested.%d", i), &direct[0]))
	}
	slices.SortFunc(nested, byDigest)
	parent := direct[0].Digest
	slices.SortFunc(direct, byDigest)
	var want []digest.Digest
	for _, d := range direct {
		want = append(want, d.Digest)
		if d.Digest == parent {
			for _, n := range nested {
				want = append(want, n.Digest)
			}
		}
	}

	handler := &orderedDiscoverHandler{}
	if err := doDiscover(ctx, store, subject, "", 0, handler); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(handler.digests, want) {
		t.Errorf("referrers = %v, want them sorted by digest: %v", handler.digests, want)
	}
}

func Test_doDiscover_keepsListedOrder(t *testing.T) {
	subject := ocispec.Descriptor{MediaType: ocispec.MediaTypeImageManifest, Digest: digest.FromString("subject"), Size: 1}
	var listed []ocispec.Descriptor
	for _, name := range []string{"a", "b", "c", "d"} {
		listed = append(listed, ocispec.Descriptor{MediaType: ocispec.MediaTypeImageManifest, Digest: digest.FromString(name), Size: 1})
	}
	// The reverse of the digest order, which sorting would change.
	slices.SortFunc(listed, func(a, b ocispec.Descriptor) int {
		return strings.Compare(b.Digest.String(), a.Digest.String())
	})
	target := &cyclicReferrerTarget{referrers: map[digest.Digest][]ocispec.Descriptor{subject.Digest: listed}}

	handler := &orderedDiscoverHandler{}
	if err := doDiscover(t.Context(), target, subject, "", 0, handler); err != nil {
		t.Fatal(err)
	}
	var want []digest.Digest
	for _, d := range listed {
		want = append(want, d.Digest)
	}
	if !slices.Equal(handler.digests, want) {
		t.Errorf("referrers = %v, want the listed order %v", handler.digests, want)
	}
}

func Test_findAbsentSubject(t *testing.T) {
	ctx := context.Background()
	repo, err := oci.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	// The subject is never pushed, only its referrer, as after
	// oras cp --referrers-only.
	subject := ocispec.Descriptor{
		MediaType: ocispec.MediaTypeImageManifest,
		Digest:    digest.FromString("absent subject"),
		Size:      123,
	}
	pushReferrer(t, repo, subject, "application/vnd.test.signature")
	notFound := fmt.Errorf("%s: %w", subject.Digest, errdef.ErrNotFound)

	tests := []struct {
		name        string
		reference   string
		resolveOpts oras.ResolveOptions
		resolveErr  error
		want        bool
	}{
		{
			name:       "absent subject with a referrer",
			reference:  subject.Digest.String(),
			resolveErr: notFound,
			want:       true,
		},
		{
			name:       "absent subject without referrers",
			reference:  digest.FromString("mistyped").String(),
			resolveErr: notFound,
		},
		{
			name:       "tag reference",
			reference:  "v1",
			resolveErr: notFound,
		},
		{
			name:        "platform selected",
			reference:   subject.Digest.String(),
			resolveOpts: oras.ResolveOptions{TargetPlatform: &ocispec.Platform{OS: "linux", Architecture: "amd64"}},
			resolveErr:  notFound,
		},
		{
			name:       "other resolve error",
			reference:  subject.Digest.String(),
			resolveErr: errors.New("connection refused"),
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, _, err := findAbsentSubject(ctx, repo, tt.reference, tt.resolveOpts, tt.resolveErr, 0)
			if !tt.want {
				if !errors.Is(err, tt.resolveErr) {
					t.Fatalf("findAbsentSubject() error = %v, want %v", err, tt.resolveErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("findAbsentSubject() error = %v", err)
			}
			if !content.Equal(got, subject) {
				t.Errorf("findAbsentSubject() = %v, want %v", got, subject)
			}
		})
	}
}

// predecessorsTarget is a memory store that reports fixed predecessors, or
// fails to find them.
type predecessorsTarget struct {
	*memory.Store
	predecessors []ocispec.Descriptor
	err          error
}

func (t *predecessorsTarget) Predecessors(context.Context, ocispec.Descriptor) ([]ocispec.Descriptor, error) {
	return t.predecessors, t.err
}

func Test_findAbsentSubject_lookupFailures(t *testing.T) {
	ctx := context.Background()
	subject := ocispec.Descriptor{
		MediaType: ocispec.MediaTypeImageManifest,
		Digest:    digest.FromString("absent subject"),
		Size:      123,
	}
	notFound := fmt.Errorf("%s: %w", subject.Digest, errdef.ErrNotFound)
	store := memory.New()
	readable := pushReferrer(t, store, subject, "application/vnd.test.signature")
	missing := content.NewDescriptorFromBytes(ocispec.MediaTypeImageManifest, []byte("missing referrer"))
	malformedJSON := []byte("not a manifest")
	malformed := content.NewDescriptorFromBytes("application/vnd.test.manifest", malformedJSON)
	if err := store.Push(ctx, malformed, bytes.NewReader(malformedJSON)); err != nil {
		t.Fatal(err)
	}

	for _, tt := range []struct {
		name        string
		repo        *predecessorsTarget
		wantErr     string
		wantWarning string
	}{
		{
			name:    "referrers lookup fails",
			repo:    &predecessorsTarget{Store: store, err: errors.New("lookup failed")},
			wantErr: "not found, and failed to find its referrers: lookup failed",
		},
		{
			name:    "referrer cannot be fetched",
			repo:    &predecessorsTarget{Store: store, predecessors: []ocispec.Descriptor{missing}},
			wantErr: "not found, and failed to fetch its referrer " + missing.Digest.String(),
		},
		{
			name:    "referrer cannot be decoded",
			repo:    &predecessorsTarget{Store: store, predecessors: []ocispec.Descriptor{malformed}},
			wantErr: "not found, and failed to decode its referrer " + malformed.Digest.String(),
		},
		{
			name:        "another referrer names the subject",
			repo:        &predecessorsTarget{Store: store, predecessors: []ocispec.Descriptor{missing, malformed, readable}},
			wantWarning: "2 of the 3 referrers of " + subject.Digest.String() + " could not be read",
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			got, warning, err := findAbsentSubject(ctx, tt.repo, subject.Digest.String(), oras.DefaultResolveOptions, notFound, 0)
			if tt.wantErr == "" {
				if err != nil || !content.Equal(got, subject) {
					t.Fatalf("findAbsentSubject() = %v, %v, want %v", got, err, subject)
				}
				if !strings.HasPrefix(warning, tt.wantWarning) {
					t.Errorf("findAbsentSubject() warning = %q, want %q", warning, tt.wantWarning)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Errorf("findAbsentSubject() error = %v, want %q", err, tt.wantErr)
			}
		})
	}
}

func Test_findAbsentSubject_compareReferrers(t *testing.T) {
	ctx := context.Background()
	const mediaType, otherMediaType = ocispec.MediaTypeImageManifest, ocispec.MediaTypeImageIndex
	dgst := digest.FromString("absent subject")
	describe := func(mediaType string, size int64) ocispec.Descriptor {
		return ocispec.Descriptor{MediaType: mediaType, Digest: dgst, Size: size}
	}
	annotated := describe(mediaType, 123)
	annotated.ArtifactType = "application/vnd.test"
	annotated.Annotations = map[string]string{ocispec.AnnotationRefName: "v1"}
	anotherSubject := describe(otherMediaType, 456)
	anotherSubject.Digest = digest.FromString("another subject")
	notFound := fmt.Errorf("%s: %w", dgst, errdef.ErrNotFound)

	for _, tt := range []struct {
		name       string
		subjects   []ocispec.Descriptor // the subject field of each referrer
		unreadable bool                 // adds a referrer that cannot be fetched
		want       ocispec.Descriptor
		wantDiff   string
	}{
		{
			name:     "same descriptor",
			subjects: []ocispec.Descriptor{describe(mediaType, 123), describe(mediaType, 123), describe(mediaType, 123)},
			want:     describe(mediaType, 123),
		},
		{
			name:     "other fields differ",
			subjects: []ocispec.Descriptor{describe(mediaType, 123), annotated},
			want:     describe(mediaType, 123),
		},
		{
			name:     "another subject",
			subjects: []ocispec.Descriptor{describe(mediaType, 123), anotherSubject},
			want:     describe(mediaType, 123),
		},
		{
			name:     "size omitted by all",
			subjects: []ocispec.Descriptor{describe(mediaType, 0), describe(mediaType, 0)},
			want:     describe(mediaType, 0),
		},
		{
			name:     "media types differ",
			subjects: []ocispec.Descriptor{describe(mediaType, 123), describe(otherMediaType, 123)},
			wantDiff: `media types ("application/vnd.oci.image.manifest.v1+json" and "application/vnd.oci.image.index.v1+json")`,
		},
		{
			name:     "sizes differ",
			subjects: []ocispec.Descriptor{describe(mediaType, 123), describe(mediaType, 456)},
			wantDiff: "sizes (123 and 456)",
		},
		{
			name:     "media types and sizes differ",
			subjects: []ocispec.Descriptor{describe(mediaType, 123), describe(otherMediaType, 456)},
			wantDiff: `media types ("application/vnd.oci.image.manifest.v1+json" and "application/vnd.oci.image.index.v1+json") and sizes (123 and 456)`,
		},
		{
			name:     "size omitted by one",
			subjects: []ocispec.Descriptor{describe(mediaType, 0), describe(mediaType, 456)},
			wantDiff: "sizes (456 and 0)",
		},
		{
			name:       "sizes differ next to an unreadable referrer",
			subjects:   []ocispec.Descriptor{describe(mediaType, 123), describe(mediaType, 456)},
			unreadable: true,
			wantDiff:   "sizes (123 and 456)",
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			store := memory.New()
			var referrers []ocispec.Descriptor
			for i, subject := range tt.subjects {
				referrers = append(referrers, pushReferrer(t, store, subject, fmt.Sprintf("application/vnd.test.%d", i)))
			}
			if tt.unreadable {
				referrers = append(referrers, content.NewDescriptorFromBytes(mediaType, []byte("missing referrer")))
			}
			reversed := slices.Clone(referrers)
			slices.Reverse(reversed)

			for _, predecessors := range [][]ocispec.Descriptor{referrers, reversed} {
				repo := &predecessorsTarget{Store: store, predecessors: predecessors}
				got, warning, err := findAbsentSubject(ctx, repo, dgst.String(), oras.DefaultResolveOptions, notFound, 0)
				if tt.wantDiff == "" {
					if err != nil || warning != "" || !reflect.DeepEqual(got, tt.want) {
						t.Errorf("findAbsentSubject() = %v, %q, %v, want %v", got, warning, err, tt.want)
					}
					continue
				}
				// The referrers are reported in the order of their digests.
				first, second := referrers[0].Digest, referrers[1].Digest
				if first > second {
					first, second = second, first
				}
				want := fmt.Sprintf("%s is not found, and its referrers %s and %s give it different %s", dgst, first, second, tt.wantDiff)
				if err == nil || err.Error() != want {
					t.Errorf("findAbsentSubject() error = %v, want %s", err, want)
				}
			}
		})
	}
}

// Test_findAbsentSubject_canceled checks that a canceled lookup is reported as
// such, and not as a missing subject or an unreadable referrer.
func Test_findAbsentSubject_canceled(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	store := memory.New()
	subject := content.NewDescriptorFromBytes(ocispec.MediaTypeImageManifest, []byte("absent subject"))
	referrer := pushReferrer(t, store, subject, "application/vnd.test.signature")
	repo := &cancelingTarget{
		predecessorsTarget: predecessorsTarget{Store: store, predecessors: []ocispec.Descriptor{
			referrer,
			content.NewDescriptorFromBytes(ocispec.MediaTypeImageManifest, []byte("another referrer")),
		}},
		cancel:   cancel,
		readable: referrer,
	}
	notFound := fmt.Errorf("%s: %w", subject.Digest, errdef.ErrNotFound)
	_, _, err := findAbsentSubject(ctx, repo, subject.Digest.String(), oras.DefaultResolveOptions, notFound, 0)
	if !errors.Is(err, context.Canceled) || errors.Is(err, errdef.ErrNotFound) {
		t.Errorf("findAbsentSubject() error = %v, want %v", err, context.Canceled)
	}
}

// cancelingTarget cancels the context when any content but readable is fetched.
type cancelingTarget struct {
	predecessorsTarget
	cancel   context.CancelFunc
	readable ocispec.Descriptor
}

func (t *cancelingTarget) Fetch(ctx context.Context, target ocispec.Descriptor) (io.ReadCloser, error) {
	if content.Equal(target, t.readable) {
		return t.predecessorsTarget.Fetch(ctx, target)
	}
	t.cancel()
	return nil, ctx.Err()
}

// Test_absentSubject_copyFetchesOnce checks that the referrers read to find the
// subject are not requested again to copy them.
func Test_absentSubject_copyFetchesOnce(t *testing.T) {
	ctx := context.Background()
	store := memory.New()
	subject := content.NewDescriptorFromBytes(ocispec.MediaTypeImageManifest, []byte("absent subject"))
	index := ocispec.Index{MediaType: ocispec.MediaTypeImageIndex}
	blobs := map[string][]byte{ocispec.DescriptorEmptyJSON.Digest.String(): ocispec.DescriptorEmptyJSON.Data}
	for i := range 3 {
		referrer := pushReferrer(t, store, subject, fmt.Sprintf("application/vnd.test.%d", i))
		manifest, err := content.FetchAll(ctx, store, referrer)
		if err != nil {
			t.Fatal(err)
		}
		blobs[referrer.Digest.String()] = manifest
		index.Manifests = append(index.Manifests, referrer)
	}
	var lock sync.Mutex
	requests := make(map[string]int)
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		reference := path.Base(r.URL.Path)
		if strings.HasPrefix(r.URL.Path, "/v2/test/referrers/") {
			w.Header().Set("Content-Type", ocispec.MediaTypeImageIndex)
			if reference == subject.Digest.String() {
				_ = json.NewEncoder(w).Encode(index)
			} else {
				_ = json.NewEncoder(w).Encode(ocispec.Index{MediaType: ocispec.MediaTypeImageIndex})
			}
			return
		}
		blob, ok := blobs[reference]
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		lock.Lock()
		requests[reference]++
		lock.Unlock()
		if strings.HasPrefix(r.URL.Path, "/v2/test/manifests/") {
			w.Header().Set("Content-Type", ocispec.MediaTypeImageManifest)
		}
		_, _ = w.Write(blob)
	}))
	defer ts.Close()

	dstPath := t.TempDir()
	cmd := copyCmd()
	cmd.SetContext(ctx)
	cmd.SetOut(io.Discard)
	cmd.SetErr(io.Discard)
	cmd.SetArgs([]string{"--referrers-only", "--from-plain-http", "--to-oci-layout", strings.TrimPrefix(ts.URL, "http://") + "/test@" + subject.Digest.String(), dstPath})
	if err := cmd.Execute(); err != nil {
		t.Fatal(err)
	}
	dst, err := oci.New(dstPath)
	if err != nil {
		t.Fatal(err)
	}
	for _, referrer := range index.Manifests {
		if exists, err := dst.Exists(ctx, referrer); err != nil || !exists {
			t.Errorf("Exists(%s) = %v, %v, want true", referrer.Digest, exists, err)
		}
		if got := requests[referrer.Digest.String()]; got != 1 {
			t.Errorf("%s is requested %d times, want 1", referrer.Digest, got)
		}
	}
}

// Test_absentSubject_compared checks oras discover and oras cp --referrers-only
// on an absent subject whose referrers may describe it differently.
func Test_absentSubject_compared(t *testing.T) {
	const signatureType = "application/vnd.test.signature"
	layoutPath := t.TempDir()
	store, err := oci.New(layoutPath)
	if err != nil {
		t.Fatal(err)
	}
	subject := content.NewDescriptorFromBytes(ocispec.MediaTypeImageManifest, []byte("absent subject"))
	resized := subject
	resized.Size++
	signature := pushReferrer(t, store, subject, signatureType)
	signature.ArtifactType = signatureType
	sbom := pushReferrer(t, store, subject, "application/vnd.test.sbom")
	conflicting := pushReferrer(t, store, resized, "application/vnd.test.sbom")
	denied := content.NewDescriptorFromBytes(ocispec.MediaTypeImageManifest, []byte("denied referrer"))
	blobs := make(map[string][]byte)
	for _, desc := range []ocispec.Descriptor{ocispec.DescriptorEmptyJSON, signature, sbom, conflicting} {
		if blobs[desc.Digest.String()], err = content.FetchAll(context.Background(), store, desc); err != nil {
			t.Fatal(err)
		}
	}

	const conflict = "give it different sizes ("
	const warning = "1 of the 2 referrers of "
	run := func(t *testing.T, cmd *cobra.Command, args []string, wantErr, wantWarning string) {
		t.Helper()
		var stderr bytes.Buffer
		cmd.SetContext(context.Background())
		cmd.SetOut(io.Discard)
		cmd.SetErr(&stderr)
		cmd.SetArgs(args)
		err := cmd.Execute()
		if wantErr == "" {
			if err != nil {
				t.Errorf("%s error = %v", cmd.Name(), err)
			}
		} else if err == nil || !strings.Contains(err.Error(), wantErr) {
			t.Errorf("%s error = %v, want %q", cmd.Name(), err, wantErr)
		} else if prefix := cmd.ErrPrefix(); prefix != "Error:" {
			// The registry did not report the conflict.
			t.Errorf("%s error prefix = %q, want %q", cmd.Name(), prefix, "Error:")
		}
		if got := stderr.String(); wantWarning == "" && strings.Contains(got, "WARNING") || !strings.Contains(got, wantWarning) {
			t.Errorf("%s stderr = %q, want the warning %q", cmd.Name(), got, wantWarning)
		}
	}

	for _, tt := range []struct {
		name        string
		referrers   []ocispec.Descriptor
		wantErr     string
		wantWarning string
	}{
		{name: "same descriptor", referrers: []ocispec.Descriptor{signature, sbom}},
		{name: "conflict", referrers: []ocispec.Descriptor{signature, conflicting}, wantErr: conflict},
		{name: "conflict in reverse order", referrers: []ocispec.Descriptor{conflicting, signature}, wantErr: conflict},
		{name: "conflict and denied referrer", referrers: []ocispec.Descriptor{denied, signature, conflicting}, wantErr: conflict},
		{name: "denied referrer", referrers: []ocispec.Descriptor{signature, denied}, wantWarning: warning},
	} {
		t.Run(tt.name, func(t *testing.T) {
			ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				reference := path.Base(r.URL.Path)
				if strings.HasPrefix(r.URL.Path, "/v2/test/referrers/") {
					index := ocispec.Index{MediaType: ocispec.MediaTypeImageIndex}
					if reference == subject.Digest.String() {
						index.Manifests = tt.referrers
					}
					w.Header().Set("Content-Type", ocispec.MediaTypeImageIndex)
					_ = json.NewEncoder(w).Encode(index)
					return
				}
				if reference == denied.Digest.String() {
					w.WriteHeader(http.StatusForbidden)
					return
				}
				blob, ok := blobs[reference]
				if !ok {
					w.WriteHeader(http.StatusNotFound)
					return
				}
				if strings.HasPrefix(r.URL.Path, "/v2/test/manifests/") {
					w.Header().Set("Content-Type", ocispec.MediaTypeImageManifest)
				}
				_, _ = w.Write(blob)
			}))
			defer ts.Close()
			reference := strings.TrimPrefix(ts.URL, "http://") + "/test@" + subject.Digest.String()
			run(t, discoverCmd(), []string{"--plain-http", reference}, tt.wantErr, tt.wantWarning)
			// The denied referrer is not copied, as it is of another type.
			run(t, copyCmd(), []string{"--referrers-only", "--artifact-type", signatureType, "--from-plain-http", "--to-oci-layout", reference, t.TempDir()}, tt.wantErr, tt.wantWarning)
		})
	}

	t.Run("conflict in an OCI image layout", func(t *testing.T) {
		reference := layoutPath + "@" + subject.Digest.String()
		run(t, discoverCmd(), []string{"--oci-layout", reference}, conflict, "")
		run(t, copyCmd(), []string{"--referrers-only", "--from-oci-layout", "--to-oci-layout", reference, t.TempDir()}, conflict, "")
	})
}

// Test_absentSubject_registryErrors checks the errors that oras discover and
// oras cp --referrers-only display for a digest the registry does not hold.
func Test_absentSubject_registryErrors(t *testing.T) {
	dgst := digest.FromString("absent subject").String()
	for _, tt := range []struct {
		name      string
		referrers http.HandlerFunc
		wantErr   string // follows "not found"
	}{
		{
			name: "no referrers",
			referrers: func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", ocispec.MediaTypeImageIndex)
				_, _ = io.WriteString(w, `{"schemaVersion":2,"manifests":[]}`)
			},
		},
		{
			name: "referrers denied",
			referrers: func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(http.StatusForbidden)
				_, _ = io.WriteString(w, `{"errors":[{"code":"DENIED","message":"no access"}]}`)
			},
			wantErr: "response status code 403: denied: no access",
		},
		{
			name: "connection dropped",
			referrers: func(http.ResponseWriter, *http.Request) {
				panic(http.ErrAbortHandler)
			},
			wantErr: "EOF",
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if strings.HasPrefix(r.URL.Path, "/v2/test/referrers/") {
					tt.referrers(w, r)
					return
				}
				w.WriteHeader(http.StatusNotFound)
			}))
			defer ts.Close()
			reference := strings.TrimPrefix(ts.URL, "http://") + "/test@" + dgst

			discover := discoverCmd()
			discover.SetArgs([]string{"--plain-http", reference})
			cp := copyCmd()
			cp.SetArgs([]string{"--referrers-only", "--from-plain-http", "--to-oci-layout", reference, t.TempDir()})
			for _, cmd := range []*cobra.Command{discover, cp} {
				cmd.SetContext(context.Background())
				cmd.SetOut(io.Discard)
				cmd.SetErr(io.Discard)
				err := cmd.Execute()
				if !errors.Is(err, errdef.ErrNotFound) {
					t.Fatalf("%s error = %v, want %v", cmd.Name(), err, errdef.ErrNotFound)
				}
				_, got, _ := strings.Cut(err.Error(), "not found")
				if tt.wantErr == "" {
					if got != "" {
						t.Errorf("%s error = %v, want only the not-found error", cmd.Name(), err)
					}
				} else if !strings.HasPrefix(got, ", and failed to find its referrers: ") || !strings.HasSuffix(got, tt.wantErr) {
					t.Errorf("%s error = %v, want the cause %q", cmd.Name(), err, tt.wantErr)
				}
			}
		})
	}
}
