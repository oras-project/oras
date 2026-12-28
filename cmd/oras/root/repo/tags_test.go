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

package repo

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/opencontainers/go-digest"
	ocispec "github.com/opencontainers/image-spec/specs-go/v1"
	"github.com/oras-project/oras-go/v3"
	"github.com/oras-project/oras-go/v3/content/oci"
	"github.com/oras-project/oras-go/v3/errdef"
	"oras.land/oras/cmd/oras/internal/display"
	"oras.land/oras/cmd/oras/internal/display/displaytest"
	"oras.land/oras/cmd/oras/internal/display/metadata"
	"oras.land/oras/cmd/oras/internal/option"
	"oras.land/oras/cmd/oras/internal/output"
)

func newTagsTestLayout(t *testing.T) *oci.Store {
	t.Helper()
	ctx := context.Background()
	store, err := oci.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	desc, err := oras.PackManifest(ctx, store, oras.PackManifestVersion1_1, "application/example", oras.PackManifestOptions{})
	if err != nil {
		t.Fatal(err)
	}
	for _, tag := range []string{"v1", "v2"} {
		if err := store.Tag(ctx, desc, tag); err != nil {
			t.Fatal(err)
		}
	}
	return store
}

func Test_doShowTags_handlerCalls(t *testing.T) {
	recorder := &displaytest.CallRecorder{}
	handler := &displaytest.RecordingRepoTagsHandler{Recorder: recorder}
	if err := doShowTags(context.Background(), newTagsTestLayout(t), &showTagsOptions{}, "", "", handler); err != nil {
		t.Fatal(err)
	}
	if got, want := recorder.Snapshot(), []string{"OnTagListed", "OnTagListed", "Render"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("handler calls = %v, want %v", got, want)
	}
}

func Test_doShowTags_handlerErrorSkipsRender(t *testing.T) {
	wantedErr := errors.New("tag listing failed")
	recorder := &displaytest.CallRecorder{}
	handler := &displaytest.RecordingRepoTagsHandler{Recorder: recorder, TagListedErr: wantedErr}
	if err := doShowTags(context.Background(), newTagsTestLayout(t), &showTagsOptions{}, "", "", handler); !errors.Is(err, wantedErr) {
		t.Fatalf("doShowTags() error = %v, want %v", err, wantedErr)
	}
	if got, want := recorder.Snapshot(), []string{"OnTagListed"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("handler calls = %v, want %v", got, want)
	}
}

func newScopedTagsTestLayout(t *testing.T) (root, digest string) {
	t.Helper()
	ctx := context.Background()
	root = t.TempDir()
	store, err := oci.New(root)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	desc, err := oras.PackManifest(ctx, store, oras.PackManifestVersion1_1, "application/vnd.test", oras.PackManifestOptions{})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	for _, ref := range []string{"example.com/repo:v1", "example.com/repo:v2", "other.com/other:v9"} {
		if err := store.Tag(ctx, desc, ref); err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
	}
	return root, desc.Digest.String()
}

func runShowTags(t *testing.T, args ...string) (string, error) {
	t.Helper()
	var out bytes.Buffer
	cmd := showTagsCmd()
	cmd.SetContext(context.Background())
	cmd.SetOut(&out)
	cmd.SetArgs(args)
	err := cmd.Execute()
	return out.String(), err
}

func Test_showTags_ociLayoutPathWithTagReference(t *testing.T) {
	root, _ := newScopedTagsTestLayout(t)
	out, err := runShowTags(t, "--oci-layout-path", root, "example.com/repo:v1")
	if err != nil {
		t.Fatalf("repo tags error = %v", err)
	}
	if got, want := out, "v1\nv2\n"; got != want {
		t.Errorf("repo tags output = %q, want %q", got, want)
	}
}

func Test_showTags_ociLayoutPathWithDigestReference(t *testing.T) {
	root, digest := newScopedTagsTestLayout(t)
	out, err := runShowTags(t, "--oci-layout-path", root, "example.com/repo@"+digest)
	if err != nil {
		t.Fatalf("repo tags error = %v", err)
	}
	if got, want := out, "v1\nv2\n"; got != want {
		t.Errorf("repo tags output = %q, want %q", got, want)
	}
}

func Test_showTags_ociLayoutPathWithBareDigest(t *testing.T) {
	root, digest := newScopedTagsTestLayout(t)
	out, err := runShowTags(t, "--oci-layout-path", root, digest)
	if err != nil {
		t.Fatalf("repo tags error = %v", err)
	}
	if got, want := out, "example.com/repo:v1\nexample.com/repo:v2\nother.com/other:v9\n"; got != want {
		t.Errorf("repo tags output = %q, want %q", got, want)
	}
}

func Test_showTags_ociLayoutPathWithLast(t *testing.T) {
	root, digest := newScopedTagsTestLayout(t)
	tests := []struct {
		name string
		args []string
		want string
	}{
		{
			name: "repository",
			args: []string{"example.com/repo", "--last", "v1"},
			want: "v2\n",
		},
		{
			name: "tag reference",
			args: []string{"example.com/repo:v1", "--last", "v1"},
			want: "v2\n",
		},
		{
			name: "digest reference",
			args: []string{"example.com/repo@" + digest, "--last", "v1"},
			want: "v2\n",
		},
		{
			name: "bare digest",
			args: []string{digest, "--last", "example.com/repo:v1"},
			want: "example.com/repo:v2\nother.com/other:v9\n",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			out, err := runShowTags(t, append([]string{"--oci-layout-path", root}, tt.args...)...)
			if err != nil {
				t.Fatalf("repo tags error = %v", err)
			}
			if out != tt.want {
				t.Errorf("repo tags output = %q, want %q", out, tt.want)
			}
		})
	}
}

func Test_showTags_ociLayoutPathWithRepository(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	store, err := oci.New(root)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	desc, err := oras.PackManifest(ctx, store, oras.PackManifestVersion1_1, "application/vnd.test", oras.PackManifestOptions{})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	for _, ref := range []string{"localhost:5000/hello:v1", "localhost:5000/hello:v2", "localhost:5000/other:v3"} {
		if err := store.Tag(ctx, desc, ref); err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
	}

	var out bytes.Buffer
	cmd := showTagsCmd()
	cmd.SetContext(ctx)
	cmd.SetOut(&out)
	cmd.SetArgs([]string{"--oci-layout-path", root, "localhost:5000/hello"})
	if err := cmd.Execute(); err != nil {
		t.Fatalf("repo tags error = %v", err)
	}
	if got, want := out.String(), "v1\nv2\n"; got != want {
		t.Errorf("repo tags output = %q, want %q", got, want)
	}
}

func Test_showTags_ociLayoutPathWithMissingDigest(t *testing.T) {
	root, _ := newScopedTagsTestLayout(t)
	missing := "sha256:0000000000000000000000000000000000000000000000000000000000000000"
	for _, ref := range []string{"example.com/repo@" + missing, missing} {
		if _, err := runShowTags(t, "--oci-layout-path", root, ref); !errors.Is(err, errdef.ErrNotFound) {
			t.Errorf("repo tags %s error = %v, want %v", ref, err, errdef.ErrNotFound)
		}
	}
}

func Test_showTags_excludeDigestTagsWithFullReferences(t *testing.T) {
	ctx := context.Background()
	root, dgst := newScopedTagsTestLayout(t)
	store, err := oci.New(root)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	desc, err := store.Resolve(ctx, dgst)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	// oras backup --include-referrers stores referrers tags this way.
	if err := store.Tag(ctx, desc, "example.com/repo:sha256-"+desc.Digest.Encoded()); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	out, err := runShowTags(t, "--oci-layout", root, "--exclude-digest-tags")
	if err != nil {
		t.Fatalf("repo tags error = %v", err)
	}
	if want := "example.com/repo:v1\nexample.com/repo:v2\nother.com/other:v9\n"; out != want {
		t.Errorf("repo tags output = %q, want %q", out, want)
	}
}

func Test_isDigestTag(t *testing.T) {
	digestTag := "sha256-" + strings.Repeat("a", 64)
	tests := []struct {
		tag  string
		want bool
	}{
		{digestTag, true},
		{"localhost:5000/hello:" + digestTag, true},
		{"localhost:5000/hello:v1", false},
		{"localhost:5000/" + digestTag + ":v1", false},
	}
	for _, tt := range tests {
		if got := isDigestTag(tt.tag); got != tt.want {
			t.Errorf("isDigestTag(%q) = %v, want %v", tt.tag, got, tt.want)
		}
	}
}

type fakeTagFinder struct {
	option.ReadOnlyGraphTagFinderTarget
	pages     [][]string
	pageCalls atomic.Int32
	resolve   func(ctx context.Context, reference string) (ocispec.Descriptor, error)
}

func (f *fakeTagFinder) Tags(_ context.Context, _ string, fn func(tags []string) error) error {
	for _, page := range f.pages {
		f.pageCalls.Add(1)
		if err := fn(page); err != nil {
			return err
		}
	}
	return nil
}

func (f *fakeTagFinder) Resolve(ctx context.Context, reference string) (ocispec.Descriptor, error) {
	return f.resolve(ctx, reference)
}

type capturingTagsHandler struct {
	tags     []string
	rendered bool
}

func (h *capturingTagsHandler) OnTagListed(tag string) error {
	h.tags = append(h.tags, tag)
	return nil
}

func (h *capturingTagsHandler) Render() error {
	h.rendered = true
	return nil
}

var _ metadata.RepoTagsHandler = (*capturingTagsHandler)(nil)

func updateAtomicMax(dst *atomic.Int32, val int32) {
	for {
		cur := dst.Load()
		if val <= cur {
			return
		}
		if dst.CompareAndSwap(cur, val) {
			return
		}
	}
}

func Test_showTagsCmd_concurrencyFlag(t *testing.T) {
	cmd := showTagsCmd()
	f := cmd.Flags().Lookup("concurrency")
	if f == nil {
		t.Fatal("expected --concurrency flag to be registered")
	}
	if f.DefValue != "8" {
		t.Fatalf("--concurrency default = %q, want %q", f.DefValue, "8")
	}
	if !strings.Contains(f.Usage, "tag or digest") {
		t.Fatalf("--concurrency usage = %q, want note about tag or digest", f.Usage)
	}

	for _, val := range []string{"0", "-1"} {
		_, err := runShowTags(t, "--concurrency", val, "localhost:5000/hello:v1")
		if err == nil || err.Error() != "concurrency value should be at least 1" {
			t.Fatalf("--concurrency %s: got %v, want concurrency validation error", val, err)
		}
	}
}

func Test_doShowTags_concurrentPreservesOrder(t *testing.T) {
	matchDigest := digest.FromString("match")
	otherDigest := digest.FromString("other")

	formats := []struct {
		name    string
		format  option.Format
		wantOut string
	}{
		{
			name:    "text",
			format:  option.Format{Type: option.FormatTypeText.Name},
			wantOut: "t1\nt3\nt4\nt5\nt6\n",
		},
		{
			name:    "json",
			format:  option.Format{Type: option.FormatTypeJSON.Name},
			wantOut: "{\n  \"registry\": \"localhost:5000\",\n  \"repository\": \"hello\",\n  \"tags\": [\n    \"t1\",\n    \"t3\",\n    \"t4\",\n    \"t5\",\n    \"t6\"\n  ]\n}\n",
		},
		{
			name: "go-template",
			format: option.Format{
				Type:     option.FormatTypeGoTemplate.Name,
				Template: "{{range .tags}}{{.}},{{end}}",
			},
			wantOut: "t1,t3,t4,t5,t6,",
		},
	}

	for _, tt := range formats {
		t.Run(tt.name, func(t *testing.T) {
			t4Done := make(chan struct{})
			finder := &fakeTagFinder{
				pages: [][]string{
					{"t1", "t2", "t3", "t4"},
					{"t5", "t6"},
				},
				resolve: func(ctx context.Context, ref string) (ocispec.Descriptor, error) {
					switch ref {
					case "t1", "t3":
						// Force earlier tags to finish after t4.
						select {
						case <-t4Done:
						case <-ctx.Done():
							return ocispec.Descriptor{}, ctx.Err()
						}
						return ocispec.Descriptor{Digest: matchDigest}, nil
					case "t2":
						return ocispec.Descriptor{Digest: otherDigest}, nil
					case "t4":
						close(t4Done)
						return ocispec.Descriptor{Digest: matchDigest}, nil
					default:
						return ocispec.Descriptor{Digest: matchDigest}, nil
					}
				},
			}

			var out bytes.Buffer
			handler, err := display.NewRepoTagsHandler(output.NewPrinter(&out, &bytes.Buffer{}), tt.format, "localhost:5000", "hello")
			if err != nil {
				t.Fatalf("NewRepoTagsHandler() error = %v", err)
			}
			opts := &showTagsOptions{
				Concurrency: option.Concurrency{Concurrency: 4},
			}
			if err := doShowTags(t.Context(), finder, opts, "", matchDigest.String(), handler); err != nil {
				t.Fatalf("doShowTags() error = %v", err)
			}
			if got := out.String(); got != tt.wantOut {
				t.Fatalf("output = %q, want %q", got, tt.wantOut)
			}
		})
	}
}

func Test_doShowTags_concurrentLimitsInFlight(t *testing.T) {
	matchDigest := digest.FromString("match")
	const limit = 2

	var inFlight, maxInFlight, reached atomic.Int32
	release := make(chan struct{})

	tags := []string{"t1", "t2", "t3", "t4", "t5", "t6"}
	finder := &fakeTagFinder{
		pages: [][]string{tags},
		resolve: func(ctx context.Context, _ string) (ocispec.Descriptor, error) {
			cur := inFlight.Add(1)
			defer inFlight.Add(-1)
			updateAtomicMax(&maxInFlight, cur)

			if reached.Add(1) == limit {
				close(release)
			}
			select {
			case <-release:
			case <-ctx.Done():
				return ocispec.Descriptor{}, ctx.Err()
			}
			return ocispec.Descriptor{Digest: matchDigest}, nil
		},
	}

	handler := &capturingTagsHandler{}
	opts := &showTagsOptions{
		Concurrency: option.Concurrency{Concurrency: limit},
	}
	if err := doShowTags(t.Context(), finder, opts, "", matchDigest.String(), handler); err != nil {
		t.Fatalf("doShowTags() error = %v", err)
	}
	if got := maxInFlight.Load(); got != limit {
		t.Fatalf("max in-flight resolves = %d, want %d", got, limit)
	}
	if !reflect.DeepEqual(handler.tags, tags) {
		t.Fatalf("tags = %v, want %v", handler.tags, tags)
	}
	if !handler.rendered {
		t.Fatal("expected Render to be called")
	}
}

func Test_doShowTags_concurrentResolveErrorSkipsRender(t *testing.T) {
	matchDigest := digest.FromString("match")
	wantedErr := errors.New("resolve failed")

	t1Started := make(chan struct{})
	var t1Canceled atomic.Bool

	finder := &fakeTagFinder{
		pages: [][]string{{"t1", "t2", "t3", "t4"}},
		resolve: func(ctx context.Context, ref string) (ocispec.Descriptor, error) {
			switch ref {
			case "t1":
				close(t1Started)
				<-ctx.Done()
				t1Canceled.Store(true)
				return ocispec.Descriptor{}, ctx.Err()
			case "t2":
				select {
				case <-t1Started:
				case <-ctx.Done():
					return ocispec.Descriptor{}, ctx.Err()
				}
				return ocispec.Descriptor{}, wantedErr
			default:
				return ocispec.Descriptor{Digest: matchDigest}, nil
			}
		},
	}

	handler := &capturingTagsHandler{}
	opts := &showTagsOptions{
		Concurrency: option.Concurrency{Concurrency: 2},
	}
	err := doShowTags(t.Context(), finder, opts, "", matchDigest.String(), handler)
	if !errors.Is(err, wantedErr) {
		t.Fatalf("doShowTags() error = %v, want %v", err, wantedErr)
	}
	if !t1Canceled.Load() {
		t.Fatal("expected sibling resolve context to be canceled")
	}
	if handler.rendered {
		t.Fatal("expected Render not to be called on resolve error")
	}
	if len(handler.tags) != 0 {
		t.Fatalf("expected no tags emitted for failed page, got %v", handler.tags)
	}
}

func Test_doShowTags_concurrencyOneMatchesSequential(t *testing.T) {
	matchDigest := digest.FromString("match")
	otherDigest := digest.FromString("other")
	digestTag := "sha256-e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855"

	pages := [][]string{
		{"t1", "t2", digestTag, "t3"},
		{"t4", "t5"},
	}
	runWith := func(concurrency int) ([]string, int32) {
		t.Helper()
		var inFlight, maxInFlight atomic.Int32
		finder := &fakeTagFinder{
			pages: pages,
			resolve: func(_ context.Context, ref string) (ocispec.Descriptor, error) {
				cur := inFlight.Add(1)
				defer inFlight.Add(-1)
				updateAtomicMax(&maxInFlight, cur)
				if ref == "t2" || ref == "t4" {
					return ocispec.Descriptor{Digest: otherDigest}, nil
				}
				return ocispec.Descriptor{Digest: matchDigest}, nil
			},
		}
		handler := &capturingTagsHandler{}
		opts := &showTagsOptions{
			Concurrency:      option.Concurrency{Concurrency: concurrency},
			excludeDigestTag: true,
		}
		if err := doShowTags(t.Context(), finder, opts, "", matchDigest.String(), handler); err != nil {
			t.Fatalf("doShowTags(concurrency=%d) error = %v", concurrency, err)
		}
		if !handler.rendered {
			t.Fatalf("doShowTags(concurrency=%d): expected Render to be called", concurrency)
		}
		return handler.tags, maxInFlight.Load()
	}

	gotSeq, maxSeq := runWith(1)
	if maxSeq != 1 {
		t.Fatalf("max in-flight with --concurrency 1 = %d, want 1", maxSeq)
	}
	want := []string{"t1", "t3", "t5"}
	if !reflect.DeepEqual(gotSeq, want) {
		t.Fatalf("tags with --concurrency 1 = %v, want %v", gotSeq, want)
	}
	gotConc, _ := runWith(4)
	if !reflect.DeepEqual(gotConc, gotSeq) {
		t.Fatalf("tags with --concurrency 4 = %v, want %v", gotConc, gotSeq)
	}
}

func Test_doShowTags_directReferenceMatchSkipsResolveAndKeepsPosition(t *testing.T) {
	matchDigest := digest.FromString("match")

	t.Run("unprefixed reference", func(t *testing.T) {
		t3Done := make(chan struct{})
		finder := &fakeTagFinder{
			pages: [][]string{{"t1", "target", "t3"}},
			resolve: func(ctx context.Context, ref string) (ocispec.Descriptor, error) {
				switch ref {
				case "target":
					t.Error("expected Resolve not to be called for direct reference match")
				case "t1":
					select {
					case <-t3Done:
					case <-ctx.Done():
						return ocispec.Descriptor{}, ctx.Err()
					}
				case "t3":
					close(t3Done)
				}
				return ocispec.Descriptor{Digest: matchDigest}, nil
			},
		}
		handler := &capturingTagsHandler{}
		opts := &showTagsOptions{
			Target:      option.Target{Reference: "target"},
			Concurrency: option.Concurrency{Concurrency: 2},
		}
		if err := doShowTags(t.Context(), finder, opts, "", matchDigest.String(), handler); err != nil {
			t.Fatalf("doShowTags() error = %v", err)
		}
		if want := []string{"t1", "target", "t3"}; !reflect.DeepEqual(handler.tags, want) {
			t.Fatalf("tags = %v, want %v", handler.tags, want)
		}
	})

	t.Run("oci-layout-path prefixed reference", func(t *testing.T) {
		finder := &fakeTagFinder{
			pages: [][]string{{"example.com/repo:t1", "example.com/repo:target", "other.com/repo:t9", "example.com/repo:t3"}},
			resolve: func(_ context.Context, ref string) (ocispec.Descriptor, error) {
				if ref == "example.com/repo:target" {
					t.Error("expected Resolve not to be called for direct prefixed reference match")
				}
				return ocispec.Descriptor{Digest: matchDigest}, nil
			},
		}
		handler := &capturingTagsHandler{}
		opts := &showTagsOptions{
			Target:      option.Target{Reference: "example.com/repo:target"},
			Concurrency: option.Concurrency{Concurrency: 2},
		}
		if err := doShowTags(t.Context(), finder, opts, "example.com/repo:", matchDigest.String(), handler); err != nil {
			t.Fatalf("doShowTags() error = %v", err)
		}
		if want := []string{"t1", "target", "t3"}; !reflect.DeepEqual(handler.tags, want) {
			t.Fatalf("tags = %v, want %v", handler.tags, want)
		}
	})
}

func Test_doShowTags_plainListingSkipsResolve(t *testing.T) {
	finder := &fakeTagFinder{
		pages: [][]string{{"v1", "v2"}, {"v3"}},
		resolve: func(_ context.Context, ref string) (ocispec.Descriptor, error) {
			t.Errorf("unexpected Resolve(%q) during plain listing", ref)
			return ocispec.Descriptor{}, nil
		},
	}
	handler := &capturingTagsHandler{}
	opts := &showTagsOptions{
		Concurrency: option.Concurrency{Concurrency: 4},
	}
	if err := doShowTags(t.Context(), finder, opts, "", "", handler); err != nil {
		t.Fatalf("doShowTags() error = %v", err)
	}
	if want := []string{"v1", "v2", "v3"}; !reflect.DeepEqual(handler.tags, want) {
		t.Fatalf("tags = %v, want %v", handler.tags, want)
	}
	if !handler.rendered {
		t.Fatal("expected Render to be called")
	}
}

func Test_doShowTags_plainListingExcludesDigestTags(t *testing.T) {
	digestTag := "sha256-" + strings.Repeat("a", 64)
	finder := &fakeTagFinder{
		pages: [][]string{{"v1", digestTag}, {"v2"}},
		resolve: func(_ context.Context, ref string) (ocispec.Descriptor, error) {
			t.Errorf("unexpected Resolve(%q) during plain listing", ref)
			return ocispec.Descriptor{}, nil
		},
	}
	handler := &capturingTagsHandler{}
	opts := &showTagsOptions{
		Concurrency:      option.Concurrency{Concurrency: 1},
		excludeDigestTag: true,
	}
	if err := doShowTags(t.Context(), finder, opts, "", "", handler); err != nil {
		t.Fatalf("doShowTags() error = %v", err)
	}
	if want := []string{"v1", "v2"}; !reflect.DeepEqual(handler.tags, want) {
		t.Fatalf("tags = %v, want %v", handler.tags, want)
	}
}

func Test_doShowTags_canceledContextBeforeResolve(t *testing.T) {
	matchDigest := digest.FromString("match")
	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	var resolveCalls atomic.Int32
	finder := &fakeTagFinder{
		pages: [][]string{{"t1", "t2"}},
		resolve: func(_ context.Context, _ string) (ocispec.Descriptor, error) {
			resolveCalls.Add(1)
			return ocispec.Descriptor{Digest: matchDigest}, nil
		},
	}
	handler := &capturingTagsHandler{}
	opts := &showTagsOptions{
		Concurrency: option.Concurrency{Concurrency: 2},
	}
	err := doShowTags(ctx, finder, opts, "", matchDigest.String(), handler)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("doShowTags() error = %v, want %v", err, context.Canceled)
	}
	if got := resolveCalls.Load(); got != 0 {
		t.Fatalf("Resolve called %d times, want 0", got)
	}
	if handler.rendered {
		t.Fatal("expected Render not to be called when context is canceled")
	}
}

func Test_doShowTags_limitZeroUnlimited(t *testing.T) {
	finder := &fakeTagFinder{pages: [][]string{{"v1", "v2"}, {"v3"}}}
	handler := &capturingTagsHandler{}
	opts := &showTagsOptions{Concurrency: option.Concurrency{Concurrency: 1}}
	if err := doShowTags(t.Context(), finder, opts, "", "", handler); err != nil {
		t.Fatalf("doShowTags() error = %v", err)
	}
	if want := []string{"v1", "v2", "v3"}; !reflect.DeepEqual(handler.tags, want) {
		t.Fatalf("tags = %v, want %v", handler.tags, want)
	}
	if !handler.rendered {
		t.Fatal("expected Render to be called")
	}
}

func Test_doShowTags_limitPositive(t *testing.T) {
	tests := []struct {
		name  string
		limit int
		want  []string
	}{
		{"below", 2, []string{"a", "b"}},
		{"equal", 3, []string{"a", "b", "c"}},
		{"above", 10, []string{"a", "b", "c"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			finder := &fakeTagFinder{pages: [][]string{{"a", "b", "c"}}}
			handler := &capturingTagsHandler{}
			opts := &showTagsOptions{Concurrency: option.Concurrency{Concurrency: 1}, limit: tt.limit}
			if err := doShowTags(t.Context(), finder, opts, "", "", handler); err != nil {
				t.Fatalf("doShowTags() error = %v", err)
			}
			if !reflect.DeepEqual(handler.tags, tt.want) {
				t.Fatalf("tags = %v, want %v", handler.tags, tt.want)
			}
		})
	}
}

func Test_doShowTags_limitSpanningPages(t *testing.T) {
	finder := &fakeTagFinder{pages: [][]string{{"a", "b"}, {"c", "d"}}}
	handler := &capturingTagsHandler{}
	opts := &showTagsOptions{Concurrency: option.Concurrency{Concurrency: 1}, limit: 3}
	if err := doShowTags(t.Context(), finder, opts, "", "", handler); err != nil {
		t.Fatalf("doShowTags() error = %v", err)
	}
	if want := []string{"a", "b", "c"}; !reflect.DeepEqual(handler.tags, want) {
		t.Fatalf("tags = %v, want %v", handler.tags, want)
	}
}

func Test_doShowTags_noAdditionalPageAfterLimit(t *testing.T) {
	finder := &fakeTagFinder{pages: [][]string{{"a", "b"}, {"c", "d"}}}
	handler := &capturingTagsHandler{}
	opts := &showTagsOptions{Concurrency: option.Concurrency{Concurrency: 1}, limit: 1}
	if err := doShowTags(t.Context(), finder, opts, "", "", handler); err != nil {
		t.Fatalf("doShowTags() error = %v", err)
	}
	if want := []string{"a"}; !reflect.DeepEqual(handler.tags, want) {
		t.Fatalf("tags = %v, want %v", handler.tags, want)
	}
	if got := finder.pageCalls.Load(); got != 1 {
		t.Fatalf("page calls = %d, want 1", got)
	}
}

func Test_doShowTags_limitFilteringBeforeCounting(t *testing.T) {
	digestTag := "sha256-" + strings.Repeat("a", 64)
	finder := &fakeTagFinder{pages: [][]string{{digestTag, "v1"}, {"v2"}}}
	handler := &capturingTagsHandler{}
	opts := &showTagsOptions{Concurrency: option.Concurrency{Concurrency: 1}, excludeDigestTag: true, limit: 1}
	if err := doShowTags(t.Context(), finder, opts, "", "", handler); err != nil {
		t.Fatalf("doShowTags() error = %v", err)
	}
	if want := []string{"v1"}; !reflect.DeepEqual(handler.tags, want) {
		t.Fatalf("tags = %v, want %v", handler.tags, want)
	}
}

func Test_doShowTags_limitHandlerErrorPropagates(t *testing.T) {
	wantedErr := errors.New("tag listing failed")
	recorder := &displaytest.CallRecorder{}
	handler := &displaytest.RecordingRepoTagsHandler{Recorder: recorder, TagListedErr: wantedErr}
	finder := &fakeTagFinder{pages: [][]string{{"v1", "v2"}}}
	opts := &showTagsOptions{Concurrency: option.Concurrency{Concurrency: 1}, limit: 2}
	if err := doShowTags(t.Context(), finder, opts, "", "", handler); !errors.Is(err, wantedErr) {
		t.Fatalf("doShowTags() error = %v, want %v", err, wantedErr)
	}
	if got, want := recorder.Snapshot(), []string{"OnTagListed"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("handler calls = %v, want %v", got, want)
	}
}

func Test_showTagsCmd_limitNegative(t *testing.T) {
	_, err := runShowTags(t, "localhost:5000/hello:v1", "--limit", "-1")
	if err == nil {
		t.Fatal("expected error for negative limit")
	}
	if !strings.Contains(err.Error(), "must be non-negative") {
		t.Fatalf("error = %q, want contains %q", err, "must be non-negative")
	}
}

func Test_showTags_ociLayoutPathWithLimit(t *testing.T) {
	root, _ := newScopedTagsTestLayout(t)
	out, err := runShowTags(t, "--oci-layout-path", root, "example.com/repo", "--limit", "1")
	if err != nil {
		t.Fatalf("repo tags error = %v", err)
	}
	if got, want := out, "v1\n"; got != want {
		t.Errorf("repo tags output = %q, want %q", got, want)
	}
}

func Test_showTags_ociLayoutPathWithLimitJSON(t *testing.T) {
	root, _ := newScopedTagsTestLayout(t)
	out, err := runShowTags(t, "--oci-layout-path", root, "example.com/repo", "--limit", "1", "--format", "json")
	if err != nil {
		t.Fatalf("repo tags error = %v", err)
	}
	var decoded struct {
		Tags []string `json:"tags"`
	}
	if err := json.Unmarshal([]byte(out), &decoded); err != nil {
		t.Fatalf("failed to unmarshal JSON: %v", err)
	}
	if !reflect.DeepEqual(decoded.Tags, []string{"v1"}) {
		t.Errorf("tags = %v, want [v1]", decoded.Tags)
	}
}

func Test_showTags_ociLayoutPathWithLimitGoTemplate(t *testing.T) {
	root, _ := newScopedTagsTestLayout(t)
	out, err := runShowTags(t, "--oci-layout-path", root, "example.com/repo", "--limit", "1", "--format", "go-template", "--template", "{{range .tags}}{{.}},{{end}}")
	if err != nil {
		t.Fatalf("repo tags error = %v", err)
	}
	if got, want := out, "v1,"; got != want {
		t.Errorf("repo tags output = %q, want %q", got, want)
	}
}

func Test_showTags_formatRepository(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v2/team/alpha/tags/list" {
			t.Errorf("unexpected request %s %s", r.Method, r.URL)
			w.WriteHeader(http.StatusNotFound)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"name":"team/alpha","tags":["v1"]}`)
	}))
	defer server.Close()
	host := strings.TrimPrefix(server.URL, "http://")
	root, digest := newScopedTagsTestLayout(t)

	tests := []struct {
		name       string
		args       []string
		registry   string
		repository string
	}{
		{"remote", []string{"--plain-http", host + "/team/alpha"}, host, "team/alpha"},
		{"layout with repository", []string{"--oci-layout-path", root, "example.com/repo"}, "example.com", "repo"},
		{"layout with tag", []string{"--oci-layout-path", root, "example.com/repo:v1"}, "example.com", "repo"},
		{"layout with digest", []string{"--oci-layout-path", root, "example.com/repo@" + digest}, "example.com", "repo"},
		{"layout without repository", []string{"--oci-layout", root}, "", ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			out, err := runShowTags(t, append(tt.args, "--format", "json")...)
			if err != nil {
				t.Fatalf("repo tags error = %v", err)
			}
			var got struct {
				Registry   *string  `json:"registry"`
				Repository *string  `json:"repository"`
				Tags       []string `json:"tags"`
			}
			if err := json.Unmarshal([]byte(out), &got); err != nil {
				t.Fatalf("failed to unmarshal JSON: %v", err)
			}
			if got.Registry == nil || *got.Registry != tt.registry {
				t.Errorf("registry in %s, want %q", out, tt.registry)
			}
			if got.Repository == nil || *got.Repository != tt.repository {
				t.Errorf("repository in %s, want %q", out, tt.repository)
			}
			if len(got.Tags) == 0 {
				t.Errorf("no tags in %s", out)
			}

			out, err = runShowTags(t, append(tt.args, "--format", "go-template", "--template", "{{.registry}}|{{.repository}}")...)
			if err != nil {
				t.Fatalf("repo tags error = %v", err)
			}
			if want := tt.registry + "|" + tt.repository; out != want {
				t.Errorf("template output = %q, want %q", out, want)
			}
		})
	}
}

func Test_doShowTags_limitAssociatedTags(t *testing.T) {
	matchDigest := digest.FromString("match")
	otherDigest := digest.FromString("other")
	finder := &fakeTagFinder{
		pages: [][]string{{"t1", "t2", "t3"}, {"t4"}},
		resolve: func(_ context.Context, ref string) (ocispec.Descriptor, error) {
			if ref == "t2" {
				return ocispec.Descriptor{Digest: otherDigest}, nil
			}
			return ocispec.Descriptor{Digest: matchDigest}, nil
		},
	}
	handler := &capturingTagsHandler{}
	opts := &showTagsOptions{Concurrency: option.Concurrency{Concurrency: 1}, limit: 2}
	if err := doShowTags(t.Context(), finder, opts, "", matchDigest.String(), handler); err != nil {
		t.Fatalf("doShowTags() error = %v", err)
	}
	if want := []string{"t1", "t3"}; !reflect.DeepEqual(handler.tags, want) {
		t.Fatalf("tags = %v, want %v", handler.tags, want)
	}
	// Reaching the limit must stop pagination immediately: only the first
	// page is fetched even though more pages and candidates remain.
	if got := finder.pageCalls.Load(); got != 1 {
		t.Fatalf("page calls = %d, want 1", got)
	}
}

func Test_showTags_ociLayoutPathWithLastAndLimit(t *testing.T) {
	root, _ := newScopedTagsTestLayout(t)
	out, err := runShowTags(t, "--oci-layout-path", root, "example.com/repo", "--last", "v1", "--limit", "1")
	if err != nil {
		t.Fatalf("repo tags error = %v", err)
	}
	if got, want := out, "v2\n"; got != want {
		t.Errorf("repo tags output = %q, want %q", got, want)
	}
}
