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
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/opencontainers/go-digest"
	ocispec "github.com/opencontainers/image-spec/specs-go/v1"
	"github.com/oras-project/oras-go/v3"
	"github.com/oras-project/oras-go/v3/content/memory"
	"github.com/oras-project/oras-go/v3/content/oci"
	"github.com/oras-project/oras-go/v3/errdef"
	"github.com/spf13/cobra"
	"oras.land/oras/cmd/oras/internal/display/displaytest"
	"oras.land/oras/internal/listener"
)

func Test_tagManifest_remoteNotFound(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNotFound)
	}))
	defer ts.Close()
	uri, err := url.Parse(ts.URL)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	cmd := tagCmd()
	cmd.SetContext(context.Background())
	cmd.SetArgs([]string{"--plain-http", uri.Host + "/test:v1", "v2"})
	if err := cmd.Execute(); err == nil {
		t.Fatal("tag error = nil, want not found error")
	}
}

func Test_tagCmd_requiresSourceAndDestination(t *testing.T) {
	rootCmd := &cobra.Command{Use: "oras"}
	rootCmd.AddCommand(tagCmd())
	rootCmd.SetArgs([]string{"tag", "localhost:5000/hello:v1"})

	err := rootCmd.Execute()
	if err == nil {
		t.Fatal("expected an argument validation error")
	}
	if !strings.Contains(err.Error(), "at least 2 arguments") {
		t.Fatalf("expected an argument count error, got %v", err)
	}
}

func TestTagListener_handlerCallOrderAndError(t *testing.T) {
	target := memory.New()
	desc := ocispec.Descriptor{MediaType: ocispec.MediaTypeImageManifest}
	wantedErr := errors.New("tagging failed")
	recorder := &displaytest.CallRecorder{}
	handler := &displaytest.RecordingTagHandler{Recorder: recorder, TaggingErr: wantedErr}
	wrapped := listener.NewTagListener(target, handler.OnTagging, handler.OnTagged)
	if err := wrapped.Tag(context.Background(), desc, "v1"); !errors.Is(err, wantedErr) {
		t.Fatalf("Tag() error = %v, want %v", err, wantedErr)
	}
	if got, want := recorder.Snapshot(), []string{"OnTagging"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("handler calls = %v, want %v", got, want)
	}
}

func Test_doTag_handlerCallOrderAndError(t *testing.T) {
	ctx := context.Background()
	target := memory.New()
	desc, err := oras.PackManifest(ctx, target, oras.PackManifestVersion1_1, "application/example", oras.PackManifestOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if err := target.Tag(ctx, desc, "source"); err != nil {
		t.Fatal(err)
	}
	wantedErr := errors.New("tagging failed")
	recorder := &displaytest.CallRecorder{}
	handler := &displaytest.RecordingTagHandler{Recorder: recorder, TaggingErr: wantedErr}
	opts := oras.DefaultTagNOptions
	err = doTag(ctx, target, "source", []string{"destination"}, opts, handler)
	if !errors.Is(err, wantedErr) {
		t.Fatalf("doTag() error = %v, want %v", err, wantedErr)
	}
	if got, want := recorder.Snapshot(), []string{"OnTagging"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("handler calls = %v, want %v", got, want)
	}
}

func Test_doTag_handlerCallOrder(t *testing.T) {
	ctx := context.Background()
	target := memory.New()
	desc, err := oras.PackManifest(ctx, target, oras.PackManifestVersion1_1, "application/example", oras.PackManifestOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if err := target.Tag(ctx, desc, "source"); err != nil {
		t.Fatal(err)
	}
	recorder := &displaytest.CallRecorder{}
	handler := &displaytest.RecordingTagHandler{Recorder: recorder}
	err = doTag(ctx, target, "source", []string{"destination"}, oras.DefaultTagNOptions, handler)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := recorder.Snapshot(), []string{"OnTagging", "OnTagged"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("handler calls = %v, want %v", got, want)
	}
}

func Test_tagCmd_invalidOCILayoutTargetRefsNoPartialWrite(t *testing.T) {
	ctx := t.Context()

	setupLayout := func(t *testing.T) string {
		t.Helper()
		layoutDir := filepath.Join(t.TempDir(), "layout")
		store, err := oci.New(layoutDir)
		if err != nil {
			t.Fatal(err)
		}
		desc, err := oras.PackManifest(ctx, store, oras.PackManifestVersion1_1, "application/vnd.unknown.artifact.v1", oras.PackManifestOptions{})
		if err != nil {
			t.Fatal(err)
		}
		if err := store.Tag(ctx, desc, "v1"); err != nil {
			t.Fatal(err)
		}
		return layoutDir
	}

	tests := []struct {
		name string
		args func(layoutDir string) []string
	}{
		{
			name: "oci-layout valid tag followed by invalid tag",
			args: func(layoutDir string) []string {
				return []string{"--oci-layout", layoutDir + ":v1", "v2", "BAD TAG"}
			},
		},
		{
			name: "oci-layout valid tag followed by empty tag",
			args: func(layoutDir string) []string {
				return []string{"--oci-layout", layoutDir + ":v1", "v2", ""}
			},
		},
		{
			name: "oci-layout-path bare source valid tag followed by invalid tag",
			args: func(layoutDir string) []string {
				return []string{"--oci-layout-path", layoutDir, "v1", "v2", "BAD TAG"}
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			layoutDir := setupLayout(t)
			indexPath := filepath.Join(layoutDir, "index.json")
			before, err := os.ReadFile(indexPath)
			if err != nil {
				t.Fatal(err)
			}

			cmd := tagCmd()
			cmd.SetContext(ctx)
			cmd.SetArgs(tt.args(layoutDir))
			err = cmd.Execute()
			if err == nil || !errors.Is(err, errdef.ErrInvalidReference) {
				t.Fatalf("got error %v, want ErrInvalidReference", err)
			}

			after, err := os.ReadFile(indexPath)
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(before, after) {
				t.Fatalf("index.json was partially modified on invalid target tag:\nbefore: %s\nafter:  %s", before, after)
			}

			store, err := oci.New(layoutDir)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := store.Resolve(ctx, "v2"); !errors.Is(err, errdef.ErrNotFound) {
				t.Fatalf("expected v2 not to be written on failure, got err=%v", err)
			}
		})
	}

	t.Run("oci-layout still accepts oci.Store ref.name tags", func(t *testing.T) {
		layoutDir := setupLayout(t)
		validRefs := []string{"example.registry.com/foo:latest", "v1.0.0+build", "-lead"}
		cmd := tagCmd()
		cmd.SetContext(ctx)
		cmd.SetArgs(append([]string{"--oci-layout", "--", layoutDir + ":v1"}, validRefs...))
		if err := cmd.Execute(); err != nil {
			t.Fatalf("unexpected error tagging valid OCI layout ref.name values: %v", err)
		}
		store, err := oci.New(layoutDir)
		if err != nil {
			t.Fatal(err)
		}
		for _, ref := range validRefs {
			if _, err := store.Resolve(ctx, ref); err != nil {
				t.Fatalf("ref %q: expected tag to be resolvable, got %v", ref, err)
			}
		}
	})
}

func Test_tagCmd_invalidRemoteTargetRefsNoPartialWrite(t *testing.T) {
	manifest := []byte(`{"schemaVersion":2,"mediaType":"application/vnd.oci.image.manifest.v1+json","config":{"mediaType":"application/vnd.oci.empty.v1+json","digest":"sha256:44136fa355b3678a1146ad16f7e8649e94fb4fc21fe77e8310c060f61caaff8a","size":2},"layers":[]}`)
	manifestDigest := digest.FromBytes(manifest)

	// newRegistry serves the manifest tagged v1 in repository test and
	// records the references of the manifests pushed to it.
	newRegistry := func(t *testing.T) (host string, pushed func() []string) {
		t.Helper()
		var mu sync.Mutex
		var refs []string
		ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch {
			case r.Method == http.MethodGet && r.URL.Path == "/v2/test/manifests/v1":
				w.Header().Set("Content-Type", ocispec.MediaTypeImageManifest)
				w.Header().Set("Docker-Content-Digest", manifestDigest.String())
				_, _ = w.Write(manifest)
			case r.Method == http.MethodPut && strings.HasPrefix(r.URL.Path, "/v2/test/manifests/"):
				mu.Lock()
				refs = append(refs, strings.TrimPrefix(r.URL.Path, "/v2/test/manifests/"))
				mu.Unlock()
				w.Header().Set("Docker-Content-Digest", manifestDigest.String())
				w.WriteHeader(http.StatusCreated)
			default:
				w.WriteHeader(http.StatusNotFound)
			}
		}))
		t.Cleanup(ts.Close)
		uri, err := url.Parse(ts.URL)
		if err != nil {
			t.Fatal(err)
		}
		return uri.Host, func() []string {
			mu.Lock()
			defer mu.Unlock()
			return slices.Sorted(slices.Values(refs))
		}
	}

	tests := []struct {
		name string
		refs func(host string) []string
	}{
		{
			name: "valid tag followed by invalid tag",
			refs: func(string) []string { return []string{"v2", "BAD TAG"} },
		},
		{
			name: "valid tag followed by empty tag",
			refs: func(string) []string { return []string{"v2", ""} },
		},
		{
			name: "valid tag followed by a reference to another repository",
			refs: func(host string) []string { return []string{"v2", host + "/other:v3"} },
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			host, pushed := newRegistry(t)
			cmd := tagCmd()
			cmd.SetContext(t.Context())
			// tag one reference at a time so that the valid tag is always
			// pushed before the invalid one is reached
			cmd.SetArgs(append([]string{"--plain-http", "--concurrency", "1", host + "/test:v1"}, tt.refs(host)...))
			err := cmd.Execute()
			if !errors.Is(err, errdef.ErrInvalidReference) {
				t.Fatalf("got error %v, want ErrInvalidReference", err)
			}
			if got := pushed(); len(got) != 0 {
				t.Fatalf("tags pushed before the invalid reference was rejected: %v", got)
			}
		})
	}

	t.Run("tags and references to the same repository are accepted", func(t *testing.T) {
		host, pushed := newRegistry(t)
		cmd := tagCmd()
		cmd.SetContext(t.Context())
		cmd.SetArgs([]string{"--plain-http", host + "/test:v1", "v2", host + "/test:v3"})
		if err := cmd.Execute(); err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if got, want := pushed(), []string{"v2", "v3"}; !reflect.DeepEqual(got, want) {
			t.Fatalf("pushed tags = %v, want %v", got, want)
		}
	})
}

func Test_tagCmd_repeatedTagListedOnce(t *testing.T) {
	ctx := t.Context()
	layoutDir := filepath.Join(t.TempDir(), "layout")
	store, err := oci.New(layoutDir)
	if err != nil {
		t.Fatal(err)
	}
	desc, err := oras.PackManifest(ctx, store, oras.PackManifestVersion1_1, "application/vnd.unknown.artifact.v1", oras.PackManifestOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Tag(ctx, desc, "v1"); err != nil {
		t.Fatal(err)
	}

	var out bytes.Buffer
	cmd := tagCmd()
	cmd.SetContext(ctx)
	cmd.SetOut(&out)
	// the source tag is still tagged and reported when it is asked for
	cmd.SetArgs([]string{"--oci-layout", layoutDir + ":v1", "v2", "v2", "v1"})
	if err := cmd.Execute(); err != nil {
		t.Fatalf("tag command error = %v", err)
	}
	for _, tag := range []string{"v1", "v2"} {
		if got := strings.Count(out.String(), "Tagged "+tag+"\n"); got != 1 {
			t.Errorf("tag %q reported %d times, want 1; output:\n%s", tag, got, out.String())
		}
	}
}
