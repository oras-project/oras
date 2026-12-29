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

package manifest

import (
	"bytes"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/opencontainers/go-digest"
	ocispec "github.com/opencontainers/image-spec/specs-go/v1"
	"github.com/oras-project/oras-go/v3"
	"github.com/oras-project/oras-go/v3/content/oci"
	"oras.land/oras/internal/docker"
)

const (
	testManifestHead = `{ "schemaVersion": 2, "unknown": {"size": 12345678901234567890, "html": "<&>"}, `
	testManifestTail = `"config": {"mediaType":"application/vnd.oci.empty.v1+json","digest":"sha256:44136fa355b3678a1146ad16f7e8649e94fb4fc21fe77e8310c060f61caaff8a","size":2}, "layers": [] }`
	testManifest     = testManifestHead + `"annotations": {"version":"v1","source":"ci"}, ` + testManifestTail
)

// updateRegistry serves the manifests of one repository and records the writes.
type updateRegistry struct {
	manifests map[string][]byte // by tag and digest
	mediaType string
	writes    []string
}

func newUpdateRegistry(t *testing.T, mediaType, manifest string) (*updateRegistry, string) {
	t.Helper()
	registry := &updateRegistry{
		mediaType: mediaType,
		manifests: map[string][]byte{
			"v1":                                 []byte(manifest),
			digest.FromString(manifest).String(): []byte(manifest),
		},
	}
	server := httptest.NewServer(registry)
	t.Cleanup(server.Close)
	return registry, strings.TrimPrefix(server.URL, "http://") + "/hello"
}

func (r *updateRegistry) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	reference, ok := strings.CutPrefix(req.URL.Path, "/v2/hello/manifests/")
	if !ok {
		w.WriteHeader(http.StatusNotFound)
		return
	}
	switch req.Method {
	case http.MethodGet, http.MethodHead:
		manifest, ok := r.manifests[reference]
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		w.Header().Set("Content-Type", r.mediaType)
		w.Header().Set("Docker-Content-Digest", digest.FromBytes(manifest).String())
		http.ServeContent(w, req, "", time.Time{}, bytes.NewReader(manifest))
	case http.MethodPut:
		manifest, err := io.ReadAll(req.Body)
		if err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		dgst := digest.FromBytes(manifest).String()
		r.manifests[reference], r.manifests[dgst] = manifest, manifest
		r.writes = append(r.writes, "PUT "+reference)
		w.Header().Set("Docker-Content-Digest", dgst)
		w.WriteHeader(http.StatusCreated)
	default:
		r.writes = append(r.writes, req.Method+" "+reference)
		w.WriteHeader(http.StatusMethodNotAllowed)
	}
}

func runUpdate(args ...string) (string, error) {
	var out, status bytes.Buffer
	cmd := updateCmd()
	cmd.SetOut(&out)
	cmd.SetErr(&status)
	cmd.SetArgs(args)
	err := cmd.Execute()
	return out.String() + status.String(), err
}

func Test_updateCmd_registry(t *testing.T) {
	original := digest.FromString(testManifest).String()
	overwritten := testManifestHead + `"annotations": {"version":"v2","source":"ci","new":"<a&b>"}, ` + testManifestTail
	removed := testManifestHead + `"annotations": {"version":"v1"}, ` + testManifestTail
	tests := []struct {
		name       string
		reference  string
		args       []string
		want       string // the updated manifest
		wantWrites []string
		wantOutput string
	}{
		{
			name:       "set and overwrite",
			reference:  ":v1",
			args:       []string{"--annotation", "version=v2", "--annotation", "new=<a&b>"},
			want:       overwritten,
			wantWrites: []string{"PUT v1"},
			wantOutput: "Pushed ",
		},
		{
			name:       "set an empty value",
			reference:  ":v1",
			args:       []string{"--annotation", "version="},
			want:       testManifestHead + `"annotations": {"version":"","source":"ci"}, ` + testManifestTail,
			wantWrites: []string{"PUT v1"},
			wantOutput: "Pushed ",
		},
		{
			name:       "remove",
			reference:  ":v1",
			args:       []string{"--remove-annotation", "source"},
			want:       removed,
			wantWrites: []string{"PUT v1"},
			wantOutput: "Pushed ",
		},
		{
			name:       "remove the last annotations",
			reference:  ":v1",
			args:       []string{"--remove-annotation", "source", "--remove-annotation", "version"},
			want:       testManifestHead[:len(testManifestHead)-2] + ", " + testManifestTail,
			wantWrites: []string{"PUT v1"},
			wantOutput: "Pushed ",
		},
		{
			name:       "by digest with tags",
			reference:  "@" + original,
			args:       []string{"--remove-annotation", "source", "--tag", "v2"},
			want:       removed,
			wantWrites: []string{"PUT " + digest.FromString(removed).String(), "PUT v2"},
			wantOutput: "Tagged v2",
		},
		{
			name:       "unchanged annotations",
			reference:  ":v1",
			args:       []string{"--annotation", "version=v1"},
			want:       testManifest,
			wantOutput: "Nothing to update as the annotations are unchanged",
		},
		{
			name:       "unchanged annotations with the current tag",
			reference:  ":v1",
			args:       []string{"--annotation", "version=v1", "--tag", "v1"},
			want:       testManifest,
			wantOutput: "Nothing to update as the annotations are unchanged",
		},
		{
			name:       "unchanged annotations with a new tag",
			reference:  ":v1",
			args:       []string{"--annotation", "version=v1", "--tag", "v2"},
			want:       testManifest,
			wantWrites: []string{"PUT v2"},
			wantOutput: "Tagged v2",
		},
		{
			name:       "tag only",
			reference:  ":v1",
			args:       []string{"--tag", "v2"},
			want:       testManifest,
			wantWrites: []string{"PUT v2"},
			wantOutput: "Tagged v2",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			registry, repo := newUpdateRegistry(t, ocispec.MediaTypeImageManifest, testManifest)
			out, err := runUpdate(append([]string{"--plain-http", repo + tt.reference}, tt.args...)...)
			if err != nil {
				t.Fatalf("updateCmd() error = %v", err)
			}
			if !slices.Equal(registry.writes, tt.wantWrites) {
				t.Errorf("writes = %q, want %q", registry.writes, tt.wantWrites)
			}
			want := digest.FromString(tt.want).String()
			if got := string(registry.manifests[want]); got != tt.want {
				t.Errorf("updated manifest %s = %q, want %q", want, got, tt.want)
			}
			if got := string(registry.manifests[original]); got != testManifest {
				t.Errorf("original manifest = %q, want %q", got, testManifest)
			}
			for _, s := range []string{tt.wantOutput, "Digest: " + want} {
				if !strings.Contains(out, s) {
					t.Errorf("output = %q, want it to contain %q", out, s)
				}
			}
		})
	}
}

func Test_updateCmd_rejected(t *testing.T) {
	tests := []struct {
		name      string
		mediaType string
		args      []string
		want      string
	}{
		{"missing annotation", ocispec.MediaTypeImageManifest, []string{"--annotation", "version=v2", "--remove-annotation", "missing"}, `annotation "missing" does not exist`},
		{"set and removed", ocispec.MediaTypeImageManifest, []string{"--annotation", "version=v2", "--remove-annotation", "version"}, `annotation "version" cannot be both set and removed`},
		{"tag and output", ocispec.MediaTypeImageManifest, []string{"--annotation", "version=v2", "--output", "-"}, "--tag, --output cannot be used at the same time"},
		{"invalid tag", ocispec.MediaTypeImageManifest, []string{"--tag", "in:valid"}, "invalid extra tag"},
		{"index", ocispec.MediaTypeImageIndex, []string{"--annotation", "version=v2"}, "oras manifest index update"},
		{"docker manifest", docker.MediaTypeManifest, []string{"--annotation", "version=v2"}, "does not support annotations"},
		{"docker manifest list", docker.MediaTypeManifestList, []string{"--annotation", "version=v2"}, "does not support annotations"},
		{"other manifest", "application/vnd.oci.artifact.manifest.v1+json", []string{"--annotation", "version=v2"}, "is not an OCI image manifest"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			registry, repo := newUpdateRegistry(t, tt.mediaType, testManifest)
			_, err := runUpdate(append([]string{"--plain-http", repo + ":v1", "--tag", "v2"}, tt.args...)...)
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Errorf("updateCmd() error = %v, want it to contain %q", err, tt.want)
			}
			if len(registry.writes) != 0 {
				t.Errorf("writes = %q, want none", registry.writes)
			}
		})
	}
}

func Test_updateCmd_output(t *testing.T) {
	registry, repo := newUpdateRegistry(t, ocispec.MediaTypeImageManifest, testManifest)
	path := filepath.Join(t.TempDir(), "manifest.json")
	updated := testManifestHead + `"annotations": {"version":"v2","source":"ci"}, ` + testManifestTail
	tests := []struct {
		name string
		args []string
		want string
	}{
		{"changed", []string{"--annotation", "version=v2"}, updated},
		{"unchanged", []string{"--annotation", "version=v1"}, testManifest},
		{"no annotation flags", nil, testManifest},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			args := append([]string{"--plain-http", repo + ":v1"}, tt.args...)
			out, err := runUpdate(append(args, "--output", "-")...)
			if err != nil {
				t.Fatalf("updateCmd() error = %v", err)
			}
			if out != tt.want {
				t.Errorf("stdout = %q, want %q", out, tt.want)
			}
			if _, err := runUpdate(append(args, "--output", path)...); err != nil {
				t.Fatalf("updateCmd() error = %v", err)
			}
			if got, err := os.ReadFile(path); err != nil || string(got) != tt.want {
				t.Errorf("file = %q, error = %v, want %q", got, err, tt.want)
			}
		})
	}
	if len(registry.writes) != 0 {
		t.Errorf("writes = %q, want none", registry.writes)
	}
}

func Test_updateCmd_ociLayout(t *testing.T) {
	layoutDir := filepath.Join(t.TempDir(), "layout")
	store, err := oci.New(layoutDir)
	if err != nil {
		t.Fatal(err)
	}
	original, err := oras.TagBytes(t.Context(), store, ocispec.MediaTypeImageManifest, []byte(testManifest), "v1")
	if err != nil {
		t.Fatal(err)
	}
	// the second update by digest creates a manifest that exists already
	for _, reference := range []string{layoutDir + ":v1", layoutDir + "@" + original.Digest.String()} {
		if _, err := runUpdate("--oci-layout", reference, "--annotation", "version=v2", "--tag", "v2"); err != nil {
			t.Fatalf("updateCmd() error = %v", err)
		}
	}
	if store, err = oci.New(layoutDir); err != nil {
		t.Fatal(err)
	}
	updated := testManifestHead + `"annotations": {"version":"v2","source":"ci"}, ` + testManifestTail
	for reference, want := range map[string]string{"v1": updated, "v2": updated, original.Digest.String(): testManifest} {
		_, got, err := oras.FetchBytes(t.Context(), store, reference, oras.DefaultFetchBytesOptions)
		if err != nil {
			t.Fatalf("failed to fetch %s: %v", reference, err)
		}
		if string(got) != want {
			t.Errorf("%s = %q, want %q", reference, got, want)
		}
	}
}

func Test_updateCmd_nothingToUpdate(t *testing.T) {
	out, err := runUpdate("localhost:5000/hello:v1")
	if err != nil {
		t.Fatalf("updateCmd() error = %v", err)
	}
	if want := "Nothing to update as no change is requested"; !strings.Contains(out, want) {
		t.Errorf("output = %q, want it to contain %q", out, want)
	}
}

func Test_updateCmd_missingReference(t *testing.T) {
	cmd := Cmd()
	cmd.SetOut(io.Discard)
	cmd.SetErr(io.Discard)
	cmd.SetArgs([]string{"update", "localhost:5000/hello", "--annotation", "a=b"})
	if err := cmd.Execute(); err == nil || !strings.Contains(err.Error(), "no tag or digest specified") {
		t.Errorf("updateCmd() error = %v, want an error for the missing reference", err)
	}
}
