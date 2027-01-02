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

package index

import (
	"bytes"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/opencontainers/go-digest"
	ocispec "github.com/opencontainers/image-spec/specs-go/v1"
	"github.com/oras-project/oras-go/v3"
	"github.com/oras-project/oras-go/v3/content/oci"
)

// unchangedIndex is not in the form that ORAS marshals, so that repacking it
// changes its digest.
const unchangedIndex = `{ "schemaVersion": 2, "mediaType": "application/vnd.oci.image.index.v1+json", "manifests": [], "unknown": "field" }`

// prepareUnchangedIndex tags unchangedIndex as v1 in a new OCI layout.
func prepareUnchangedIndex(t *testing.T) (string, ocispec.Descriptor) {
	t.Helper()
	layoutDir := filepath.Join(t.TempDir(), "layout")
	store, err := oci.New(layoutDir)
	if err != nil {
		t.Fatal(err)
	}
	desc, err := oras.TagBytes(t.Context(), store, ocispec.MediaTypeImageIndex, []byte(unchangedIndex), "v1")
	if err != nil {
		t.Fatal(err)
	}
	return layoutDir, desc
}

func Test_updateCmd_tagWithoutChange(t *testing.T) {
	for _, byDigest := range []bool{false, true} {
		t.Run(fmt.Sprintf("byDigest=%v", byDigest), func(t *testing.T) {
			layoutDir, desc := prepareUnchangedIndex(t)
			reference := layoutDir + ":v1"
			if byDigest {
				reference = layoutDir + "@" + desc.Digest.String()
			}
			if err := runUpdate([]string{"--oci-layout", reference, "--tag", "v2", "--tag", "latest"}); err != nil {
				t.Fatalf("updateCmd() error = %v", err)
			}
			store, err := oci.New(layoutDir)
			if err != nil {
				t.Fatal(err)
			}
			for _, tag := range []string{"v1", "v2", "latest"} {
				got, err := store.Resolve(t.Context(), tag)
				if err != nil {
					t.Fatalf("failed to resolve %s: %v", tag, err)
				}
				if got.Digest != desc.Digest {
					t.Errorf("%s digest = %s, want %s", tag, got.Digest, desc.Digest)
				}
			}
		})
	}
}

func Test_updateCmd_tagWithoutChange_missingIndex(t *testing.T) {
	layoutDir, _ := prepareUnchangedIndex(t)
	if err := runUpdate([]string{"--oci-layout", layoutDir + ":missing", "--tag", "v2"}); err == nil {
		t.Fatal("updateCmd() error = nil, want an error for a missing index")
	}
}

func Test_updateCmd_outputWithoutChange(t *testing.T) {
	layoutDir, _ := prepareUnchangedIndex(t)

	t.Run("file", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "index.json")
		if err := runUpdate([]string{"--oci-layout", layoutDir + ":v1", "--output", path}); err != nil {
			t.Fatalf("updateCmd() error = %v", err)
		}
		got, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if string(got) != unchangedIndex {
			t.Errorf("output = %s, want %s", got, unchangedIndex)
		}
	})
	t.Run("stdout", func(t *testing.T) {
		var out bytes.Buffer
		cmd := updateCmd()
		cmd.SetOut(&out)
		cmd.SetArgs([]string{"--oci-layout", layoutDir + ":v1", "--output", "-"})
		if err := cmd.Execute(); err != nil {
			t.Fatalf("updateCmd() error = %v", err)
		}
		if got := strings.TrimSpace(out.String()); got != unchangedIndex {
			t.Errorf("output = %s, want %s", got, unchangedIndex)
		}
	})
}

func Test_updateCmd_nothingToUpdate(t *testing.T) {
	var out bytes.Buffer
	cmd := updateCmd()
	cmd.SetOut(&out)
	cmd.SetArgs([]string{"localhost:5000/hello:v1"})
	if err := cmd.Execute(); err != nil {
		t.Fatalf("updateCmd() error = %v", err)
	}
	if want := "Nothing to update"; !strings.Contains(out.String(), want) {
		t.Errorf("output = %q, want it to contain %q", out.String(), want)
	}
}

// indentedIndex returns an index as "docker buildx imagetools create" writes
// it, so that repacking it changes its digest.
func indentedIndex(t *testing.T, tags ...string) string {
	t.Helper()
	entries := make([]string, 0, len(tags))
	for _, tag := range tags {
		entries = append(entries, fmt.Sprintf(`    {
      "mediaType": "application/vnd.oci.image.manifest.v1+json",
      "digest": "%s",
      "size": %d
    }`, resolveTag(t, tag).Digest, resolveTag(t, tag).Size))
	}
	return `{
  "schemaVersion": 2,
  "mediaType": "application/vnd.oci.image.index.v1+json",
  "artifactType": "application/vnd.example",
  "manifests": [
` + strings.Join(entries, ",\n") + `
  ],
  "annotations": {
    "version": "v1",
    "source": "ci"
  }
}`
}

// resolveTag resolves a tag in the OCI layout "layout".
func resolveTag(t *testing.T, tag string) ocispec.Descriptor {
	t.Helper()
	store, err := oci.New("layout")
	if err != nil {
		t.Fatal(err)
	}
	desc, err := store.Resolve(t.Context(), tag)
	if err != nil {
		t.Fatalf("failed to resolve %s: %v", tag, err)
	}
	return desc
}

func Test_updateCmd_flagsWithoutEffect(t *testing.T) {
	tests := []struct {
		name  string
		flags []string
	}{
		{"same annotation", []string{"--annotation", "version=v1"}},
		{"same artifact type", []string{"--artifact-type", "application/vnd.example"}},
		{"add a listed manifest", []string{"--add", "amd"}},
		{"merge listed manifests", []string{"--merge", "other"}},
		{"all", []string{"--annotation", "source=ci", "--artifact-type", "application/vnd.example", "--add", "arm", "--merge", "other"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Chdir(t.TempDir())
			prepareManifests(t, "amd", "arm")
			source := indentedIndex(t, "amd", "arm")
			tagIndex(t, source, "v1")
			tagIndex(t, indentedIndex(t, "arm"), "other")
			want := digest.FromString(source)

			var out bytes.Buffer
			cmd := updateCmd()
			cmd.SetOut(&out)
			cmd.SetErr(&out)
			cmd.SetArgs(append([]string{"--oci-layout", "layout:v1"}, tt.flags...))
			if err := cmd.Execute(); err != nil {
				t.Fatalf("updateCmd() error = %v", err)
			}
			if got := resolveTag(t, "v1").Digest; got != want {
				t.Errorf("v1 digest = %s, want %s", got, want)
			}
			for _, text := range []string{"Nothing to update as the index is unchanged", "Digest: " + want.String()} {
				if !strings.Contains(out.String(), text) {
					t.Errorf("output = %q, want it to contain %q", out.String(), text)
				}
			}

			if err := runUpdate(append([]string{"--oci-layout", "layout:v1", "--tag", "v2"}, tt.flags...)); err != nil {
				t.Fatalf("updateCmd() with --tag error = %v", err)
			}
			if got := resolveTag(t, "v2").Digest; got != want {
				t.Errorf("v2 digest = %s, want %s", got, want)
			}
			if got := updatedIndex(t, tt.flags...); got != source {
				t.Errorf("output = %s, want %s", got, source)
			}
		})
	}
}

func Test_updateCmd_replacedManifestIsChange(t *testing.T) {
	t.Chdir(t.TempDir())
	d := prepareManifests(t, "amd", "arm")
	tagIndex(t, indentedIndex(t, "amd"), "v1")
	tagIndex(t, indentedIndex(t, "arm"), "other")
	// the number of manifests stays the same
	if err := runUpdate([]string{"--oci-layout", "layout:v1", "--remove", d["amd"].String(), "--merge", "other"}); err != nil {
		t.Fatalf("updateCmd() error = %v", err)
	}
	assertDigests(t, indexDigests(t, "v1"), d["arm"])
}

func Test_updateCmd_unchangedIndexIsNotPushed(t *testing.T) {
	const source = `{ "schemaVersion": 2, "mediaType": "application/vnd.oci.image.index.v1+json", "manifests": [], "annotations": { "version": "v1" } }`
	var writes []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			writes = append(writes, r.Method+" "+r.URL.Path)
			w.WriteHeader(http.StatusCreated)
			return
		}
		w.Header().Set("Content-Type", ocispec.MediaTypeImageIndex)
		w.Header().Set("Docker-Content-Digest", digest.FromString(source).String())
		w.Header().Set("Content-Length", fmt.Sprint(len(source)))
		if r.Method == http.MethodGet {
			_, _ = w.Write([]byte(source))
		}
	}))
	defer server.Close()

	reference := strings.TrimPrefix(server.URL, "http://") + "/test:v1"
	if err := runUpdate([]string{"--plain-http", reference, "--annotation", "version=v1"}); err != nil {
		t.Fatalf("updateCmd() error = %v", err)
	}
	if len(writes) != 0 {
		t.Errorf("registry writes = %q, want none", writes)
	}
}
