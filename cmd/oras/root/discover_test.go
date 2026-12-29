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
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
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
			got, err := findAbsentSubject(ctx, repo, tt.reference, tt.resolveOpts, tt.resolveErr)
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
		name    string
		repo    *predecessorsTarget
		wantErr string
	}{
		{
			name:    "referrers lookup fails",
			repo:    &predecessorsTarget{Store: store, err: errors.New("lookup failed")},
			wantErr: "not found, and failed to find its referrers: lookup failed",
		},
		{
			name:    "referrer cannot be fetched",
			repo:    &predecessorsTarget{Store: store, predecessors: []ocispec.Descriptor{missing, malformed}},
			wantErr: "not found, and failed to fetch its referrer " + missing.Digest.String(),
		},
		{
			name:    "referrer cannot be decoded",
			repo:    &predecessorsTarget{Store: store, predecessors: []ocispec.Descriptor{malformed, missing}},
			wantErr: "not found, and failed to decode its referrer " + malformed.Digest.String(),
		},
		{
			name: "another referrer names the subject",
			repo: &predecessorsTarget{Store: store, predecessors: []ocispec.Descriptor{missing, malformed, readable}},
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			got, err := findAbsentSubject(ctx, tt.repo, subject.Digest.String(), oras.DefaultResolveOptions, notFound)
			if tt.wantErr == "" {
				if err != nil || !content.Equal(got, subject) {
					t.Fatalf("findAbsentSubject() = %v, %v, want %v", got, err, subject)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Errorf("findAbsentSubject() error = %v, want %q", err, tt.wantErr)
			}
		})
	}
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
