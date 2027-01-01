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

package option_test

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/opencontainers/go-digest"
	"github.com/opencontainers/image-spec/specs-go"
	ocispec "github.com/opencontainers/image-spec/specs-go/v1"
	"oras.land/oras/cmd/oras/internal/option"
	"oras.land/oras/cmd/oras/root"
)

// manifestRegistry serves the manifests of the repository "app". It answers
// that it already has any blob, and serves the empty JSON as its content.
type manifestRegistry struct {
	// lock serializes the requests, which push sends concurrently.
	lock      sync.Mutex
	manifests map[string][]byte // by tag and digest
	host      string
	reads     []string
	writes    []string
	// missingBlobs makes the registry have no blob until one is uploaded.
	missingBlobs bool
	uploaded     []string
}

func newManifestRegistry(t *testing.T) *manifestRegistry {
	t.Helper()
	r := &manifestRegistry{manifests: make(map[string][]byte)}
	server := httptest.NewServer(r)
	t.Cleanup(server.Close)
	r.host = strings.TrimPrefix(server.URL, "http://")
	return r
}

func (r *manifestRegistry) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	r.lock.Lock()
	defer r.lock.Unlock()
	reference, isManifest := strings.CutPrefix(req.URL.Path, "/v2/app/manifests/")
	switch {
	case isManifest && req.Method == http.MethodPut:
		manifest, err := io.ReadAll(req.Body)
		if err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		r.put(reference, manifest)
		r.writes = append(r.writes, reference)
		w.Header().Set("OCI-Subject", "supported")
		w.Header().Set("Docker-Content-Digest", digest.FromBytes(manifest).String())
		w.WriteHeader(http.StatusCreated)
	case isManifest && r.manifests[reference] != nil:
		manifest := r.manifests[reference]
		var parsed struct {
			MediaType string `json:"mediaType"`
		}
		_ = json.Unmarshal(manifest, &parsed)
		r.reads = append(r.reads, reference)
		w.Header().Set("Content-Type", parsed.MediaType)
		w.Header().Set("Content-Length", strconv.Itoa(len(manifest)))
		w.Header().Set("Docker-Content-Digest", digest.FromBytes(manifest).String())
		if req.Method == http.MethodGet {
			_, _ = w.Write(manifest)
		}
	case r.missingBlobs && req.Method == http.MethodPost && req.URL.Path == "/v2/app/blobs/uploads/":
		w.Header().Set("Location", "/v2/app/blobs/uploads/session")
		w.WriteHeader(http.StatusAccepted)
	case r.missingBlobs && req.Method == http.MethodPut && req.URL.Path == "/v2/app/blobs/uploads/session":
		dgst := req.URL.Query().Get("digest")
		r.uploaded = append(r.uploaded, dgst)
		w.Header().Set("Docker-Content-Digest", dgst)
		w.WriteHeader(http.StatusCreated)
	case r.missingBlobs:
		w.WriteHeader(http.StatusNotFound)
	case strings.HasPrefix(req.URL.Path, "/v2/app/blobs/") && (req.Method == http.MethodHead || req.Method == http.MethodGet):
		w.Header().Set("Content-Length", "2")
		if req.Method == http.MethodGet {
			_, _ = w.Write(ocispec.DescriptorEmptyJSON.Data)
		}
	default:
		w.WriteHeader(http.StatusNotFound)
	}
}

func (r *manifestRegistry) put(reference string, manifest []byte) {
	r.manifests[reference], r.manifests[digest.FromBytes(manifest).String()] = manifest, manifest
}

// Test_staleMirror checks that a command that writes to a registry reads the
// tags it starts from or replaces there, and not from a mirror that is behind.
func Test_staleMirror(t *testing.T) {
	marshal := func(t *testing.T, v any) []byte {
		t.Helper()
		b, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	image := func(t *testing.T, name string) []byte {
		t.Helper()
		return marshal(t, ocispec.Manifest{
			Versioned:    specs.Versioned{SchemaVersion: 2},
			MediaType:    ocispec.MediaTypeImageManifest,
			ArtifactType: "test/" + name,
			Config:       ocispec.DescriptorEmptyJSON,
			Layers:       []ocispec.Descriptor{ocispec.DescriptorEmptyJSON},
		})
	}
	index := func(t *testing.T, manifests ...[]byte) []byte {
		t.Helper()
		var descs []ocispec.Descriptor
		for _, m := range manifests {
			descs = append(descs, ocispec.Descriptor{MediaType: ocispec.MediaTypeImageManifest, Digest: digest.FromBytes(m), Size: int64(len(m))})
		}
		return marshal(t, ocispec.Index{Versioned: specs.Versioned{SchemaVersion: 2}, MediaType: ocispec.MediaTypeImageIndex, Manifests: descs})
	}
	older, newer, added := image(t, "old"), image(t, "new"), image(t, "added")

	setup := func(t *testing.T) (primary, mirror *manifestRegistry) {
		t.Helper()
		primary, mirror = newManifestRegistry(t), newManifestRegistry(t)
		mirror.put("v1", older)
		mirror.put("index", index(t, older))
		primary.put("older", older)
		primary.put("v1", newer)
		primary.put("index", index(t, older, newer))
		for _, r := range []*manifestRegistry{primary, mirror} {
			r.put("added", added)
		}

		option.UseContainersConfig(t, fmt.Sprintf("[[registry]]\nlocation = %q\ninsecure = true\n[[registry.mirror]]\nlocation = %q\ninsecure = true\n", primary.host, mirror.host))
		return primary, mirror
	}
	run := func(t *testing.T, args ...string) (stderr string) {
		t.Helper()
		var errOut strings.Builder
		cmd := root.New()
		cmd.SetArgs(args)
		cmd.SetOut(io.Discard)
		cmd.SetErr(&errOut)
		if err := cmd.ExecuteContext(t.Context()); err != nil {
			t.Fatalf("oras %s: %v", strings.Join(args, " "), err)
		}
		return errOut.String()
	}
	// written returns the manifest that the command pushed to the registry.
	written := func(t *testing.T, primary, mirror *manifestRegistry) []byte {
		t.Helper()
		if len(mirror.writes) != 0 {
			t.Errorf("written to the mirror: %v", mirror.writes)
		}
		if len(primary.writes) != 1 {
			t.Fatalf("written to the registry: %v, want one manifest", primary.writes)
		}
		return primary.manifests[primary.writes[0]]
	}
	entries := func(t *testing.T, manifest []byte) []digest.Digest {
		t.Helper()
		var parsed ocispec.Index
		if err := json.Unmarshal(manifest, &parsed); err != nil {
			t.Fatal(err)
		}
		var digests []digest.Digest
		for _, m := range parsed.Manifests {
			digests = append(digests, m.Digest)
		}
		return digests
	}

	t.Run("tag", func(t *testing.T) {
		primary, mirror := setup(t)
		run(t, "tag", primary.host+"/app:v1", "extra")
		if got := written(t, primary, mirror); !slices.Equal(got, newer) {
			t.Errorf("tagged manifest = %s, want the one in the registry %s", got, newer)
		}
	})

	t.Run("cp extra tags", func(t *testing.T) {
		primary, mirror := setup(t)
		backup := t.TempDir()
		run(t, "backup", "--output", backup, primary.host+"/app:added")
		run(t, "cp", "--from-oci-layout-path", backup, primary.host+"/app:added", primary.host+"/app:v1,extra")
		for _, tag := range []string{"v1", "extra"} {
			if got := primary.manifests[tag]; !slices.Equal(got, added) {
				t.Errorf("manifest of %s = %s, want the copied one %s", tag, got, added)
			}
		}
		if len(mirror.writes) != 0 {
			t.Errorf("written to the mirror: %v", mirror.writes)
		}
	})

	t.Run("push uploads the blobs only the mirror has", func(t *testing.T) {
		primary, mirror := setup(t)
		primary.missingBlobs = true
		file := filepath.Join(t.TempDir(), "hello.txt")
		if err := os.WriteFile(file, []byte("hello"), 0o600); err != nil {
			t.Fatal(err)
		}
		run(t, "push", "--disable-path-validation", primary.host+"/app:pushed", file)
		if want := digest.FromString("hello").String(); !slices.Contains(primary.uploaded, want) {
			t.Errorf("uploaded to the registry: %v, want %s", primary.uploaded, want)
		}
		if len(mirror.writes) != 0 {
			t.Errorf("written to the mirror: %v", mirror.writes)
		}
	})

	t.Run("manifest index update", func(t *testing.T) {
		primary, mirror := setup(t)
		run(t, "manifest", "index", "update", primary.host+"/app:index", "--add", "added")
		want := []digest.Digest{digest.FromBytes(older), digest.FromBytes(newer), digest.FromBytes(added)}
		if got := entries(t, written(t, primary, mirror)); !slices.Equal(got, want) {
			t.Errorf("manifests of the updated index = %v, want %v", got, want)
		}
	})

	for _, flag := range []string{"--add", "--merge"} {
		t.Run("manifest index update "+flag, func(t *testing.T) {
			primary, mirror := setup(t)
			base, source := "older-index", "v1"
			if flag == "--merge" {
				source = "index"
			}
			primary.put(base, index(t, older))
			run(t, "manifest", "index", "update", primary.host+"/app:"+base, flag, source)
			want := []digest.Digest{digest.FromBytes(older), digest.FromBytes(newer)}
			if got := entries(t, written(t, primary, mirror)); !slices.Equal(got, want) {
				t.Errorf("manifests of the updated index = %v, want %v", got, want)
			}
		})
	}

	t.Run("manifest index create", func(t *testing.T) {
		primary, mirror := setup(t)
		run(t, "manifest", "index", "create", primary.host+"/app:created", "v1")
		if got, want := entries(t, written(t, primary, mirror)), []digest.Digest{digest.FromBytes(newer)}; !slices.Equal(got, want) {
			t.Errorf("manifests of the created index = %v, want %v", got, want)
		}
	})

	t.Run("manifest update", func(t *testing.T) {
		primary, mirror := setup(t)
		run(t, "manifest", "update", primary.host+"/app:v1", "--annotation", "key=value")
		var got ocispec.Manifest
		if err := json.Unmarshal(written(t, primary, mirror), &got); err != nil {
			t.Fatal(err)
		}
		if got.ArtifactType != "test/new" || got.Annotations["key"] != "value" {
			t.Errorf("updated manifest = %+v, want the one in the registry with the annotation", got)
		}
	})

	attached := func(t *testing.T, reference string) (digest.Digest, *manifestRegistry) {
		t.Helper()
		primary, mirror := setup(t)
		run(t, "attach", primary.host+"/app"+reference, "--artifact-type", "test/sbom", "--annotation", "key=value")
		var got ocispec.Manifest
		if err := json.Unmarshal(written(t, primary, mirror), &got); err != nil {
			t.Fatal(err)
		}
		if got.Subject == nil {
			t.Fatal("the attached manifest has no subject")
		}
		return got.Subject.Digest, mirror
	}
	t.Run("attach", func(t *testing.T) {
		if got, _ := attached(t, ":v1"); got != digest.FromBytes(newer) {
			t.Errorf("subject = %s, want %s, the manifest in the registry", got, digest.FromBytes(newer))
		}
	})
	t.Run("a digest is still read from the mirror", func(t *testing.T) {
		want := digest.FromBytes(older)
		got, mirror := attached(t, "@"+want.String())
		if got != want {
			t.Errorf("subject = %s, want %s", got, want)
		}
		if !slices.Contains(mirror.reads, want.String()) {
			t.Errorf("read from the mirror: %v, want %s", mirror.reads, want)
		}
	})
	t.Run("a tag with a digest is still read from the mirror", func(t *testing.T) {
		primary, mirror := setup(t)
		onlyInMirror := image(t, "mirror")
		mirror.put("mirror", onlyInMirror)
		want := digest.FromBytes(onlyInMirror)
		run(t, "manifest", "index", "create", primary.host+"/app:created", "v1@"+want.String())
		if got := entries(t, written(t, primary, mirror)); !slices.Equal(got, []digest.Digest{want}) {
			t.Errorf("manifests of the created index = %v, want %v", got, want)
		}
	})

	for _, command := range []string{"cp", "restore"} {
		// replace writes a single manifest to a tag that holds inRegistry in the
		// registry and inMirror in the mirror.
		replace := func(t *testing.T, inRegistry, inMirror []byte) (stderr string) {
			t.Helper()
			primary, mirror := setup(t)
			backup := t.TempDir()
			run(t, "backup", "--output", backup, primary.host+"/app:added")
			primary.put("added", inRegistry)
			mirror.put("added", inMirror)
			if command == "restore" {
				return run(t, "restore", "--input", backup, primary.host)
			}
			return run(t, "cp", "--from-oci-layout-path", backup, primary.host+"/app:added", primary.host+"/app:added")
		}
		const warning = "currently points to multi-platform index"
		t.Run(command+" warns about replacing an index in the registry", func(t *testing.T) {
			want := index(t, older, newer)
			if got := replace(t, want, older); !strings.Contains(got, warning+" "+digest.FromBytes(want).String()) {
				t.Errorf("stderr = %q, want the warning about the index in the registry", got)
			}
		})
		t.Run(command+" does not warn about an index only in the mirror", func(t *testing.T) {
			if got := replace(t, newer, index(t, older)); strings.Contains(got, warning) {
				t.Errorf("stderr = %q, want no warning about an index", got)
			}
		})
	}
}
