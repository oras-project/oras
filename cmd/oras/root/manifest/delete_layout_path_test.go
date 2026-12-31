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
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/opencontainers/go-digest"
	"github.com/opencontainers/image-spec/specs-go"
	ocispec "github.com/opencontainers/image-spec/specs-go/v1"
	"github.com/oras-project/oras-go/v3"
	"github.com/oras-project/oras-go/v3/content/oci"
	"github.com/oras-project/oras-go/v3/errdef"
)

func Test_deleteCmd_layoutPathDigestReference(t *testing.T) {
	const missing = "sha256:0000000000000000000000000000000000000000000000000000000000000000"
	ctx := context.Background()

	newLayout := func(t *testing.T) (string, ocispec.Descriptor) {
		t.Helper()
		layout := t.TempDir()
		store, err := oci.New(layout)
		if err != nil {
			t.Fatal(err)
		}
		desc, err := oras.PackManifest(ctx, store, oras.PackManifestVersion1_1, "application/vnd.unknown.artifact.v1", oras.PackManifestOptions{})
		if err != nil {
			t.Fatal(err)
		}
		if err := store.Tag(ctx, desc, "example.com/foo:v1"); err != nil {
			t.Fatal(err)
		}
		return layout, desc
	}
	runDelete := func(layout, reference string) (string, error) {
		var out bytes.Buffer
		cmd := deleteCmd()
		cmd.SetArgs([]string{"--force", "--oci-layout-path", layout, reference})
		cmd.SetOut(&out)
		cmd.SetErr(&out)
		cmd.SetContext(ctx)
		err := cmd.Execute()
		return out.String(), err
	}
	exists := func(t *testing.T, layout string, desc ocispec.Descriptor) bool {
		t.Helper()
		store, err := oci.New(layout)
		if err != nil {
			t.Fatal(err)
		}
		_, err = store.Resolve(ctx, desc.Digest.String())
		if err != nil && !errors.Is(err, errdef.ErrNotFound) {
			t.Fatal(err)
		}
		return err == nil
	}

	for _, name := range []string{"example.com/foo", "example.com/foo:v1", "foo"} {
		t.Run(name+"@digest", func(t *testing.T) {
			layout, desc := newLayout(t)
			out, err := runDelete(layout, name+"@"+desc.Digest.String())
			if err != nil {
				t.Fatalf("manifest delete error = %v", err)
			}
			if exists(t, layout, desc) {
				t.Errorf("manifest still exists, output = %q", out)
			}
		})
	}

	t.Run("digest that does not exist", func(t *testing.T) {
		layout, desc := newLayout(t)
		out, err := runDelete(layout, "example.com/foo@"+missing)
		if err != nil {
			t.Fatalf("manifest delete error = %v", err)
		}
		if !strings.Contains(out, "Missing") {
			t.Errorf("output = %q, want it to report a missing manifest", out)
		}
		if !exists(t, layout, desc) {
			t.Error("another manifest was deleted")
		}
	})

	// tagLayout stores reference for desc as is, whatever digest it names
	tagLayout := func(t *testing.T, layout string, desc ocispec.Descriptor, reference string) {
		t.Helper()
		store, err := oci.New(layout)
		if err != nil {
			t.Fatal(err)
		}
		if err := store.Tag(ctx, desc, reference); err != nil {
			t.Fatal(err)
		}
	}

	t.Run("name stored for another manifest", func(t *testing.T) {
		layout, desc := newLayout(t)
		store, err := oci.New(layout)
		if err != nil {
			t.Fatal(err)
		}
		other, err := oras.PackManifest(ctx, store, oras.PackManifestVersion1_1, "application/vnd.other.artifact.v1", oras.PackManifestOptions{})
		if err != nil {
			t.Fatal(err)
		}
		reference := "example.com/foo@" + desc.Digest.String()
		tagLayout(t, layout, other, reference)
		if _, err := runDelete(layout, reference); err != nil {
			t.Fatalf("manifest delete error = %v", err)
		}
		if exists(t, layout, desc) {
			t.Error("the manifest with the given digest still exists")
		}
		if !exists(t, layout, other) {
			t.Error("the manifest with another digest was deleted")
		}
		reopened, err := oci.New(layout)
		if err != nil {
			t.Fatal(err)
		}
		if got, err := reopened.Resolve(ctx, reference); err != nil || got.Digest != other.Digest {
			t.Errorf("Resolve(%q) = %s, %v, want %s", reference, got.Digest, err, other.Digest)
		}
	})

	t.Run("name stored with a sha512 digest", func(t *testing.T) {
		layout, desc := newLayout(t)
		reference := "example.com/foo@" + digest.SHA512.FromString("manifest").String()
		tagLayout(t, layout, desc, reference)
		if _, err := runDelete(layout, reference); err != nil {
			t.Fatalf("manifest delete error = %v", err)
		}
		if exists(t, layout, desc) {
			t.Error("manifest still exists")
		}
	})

	t.Run("tag", func(t *testing.T) {
		layout, desc := newLayout(t)
		if _, err := runDelete(layout, "example.com/foo:v1"); err != nil {
			t.Fatalf("manifest delete error = %v", err)
		}
		if exists(t, layout, desc) {
			t.Error("manifest still exists")
		}
	})
}

func Test_deleteCmd_layoutNotManifest(t *testing.T) {
	ctx := context.Background()

	// newLayout creates a layout whose index.json lists an index only. It
	// returns a manifest of that index, its layer, and an unlisted manifest.
	newLayout := func(t *testing.T) (layout string, nested, layer, unlisted digest.Digest) {
		t.Helper()
		layout = t.TempDir()
		store, err := oci.New(layout)
		if err != nil {
			t.Fatal(err)
		}
		layerDesc, err := oras.PushBytes(ctx, store, ocispec.MediaTypeImageLayer, []byte("layer"))
		if err != nil {
			t.Fatal(err)
		}
		pack := func(artifactType string) ocispec.Descriptor {
			desc, err := oras.PackManifest(ctx, store, oras.PackManifestVersion1_1, artifactType, oras.PackManifestOptions{Layers: []ocispec.Descriptor{layerDesc}})
			if err != nil {
				t.Fatal(err)
			}
			return desc
		}
		nestedDesc, unlistedDesc := pack("application/vnd.nested"), pack("application/vnd.unlisted")
		indexBytes, err := json.Marshal(ocispec.Index{
			Versioned: specs.Versioned{SchemaVersion: 2},
			MediaType: ocispec.MediaTypeImageIndex,
			Manifests: []ocispec.Descriptor{nestedDesc},
		})
		if err != nil {
			t.Fatal(err)
		}
		index, err := oras.PushBytes(ctx, store, ocispec.MediaTypeImageIndex, indexBytes)
		if err != nil {
			t.Fatal(err)
		}
		layoutIndex, err := json.Marshal(ocispec.Index{Versioned: specs.Versioned{SchemaVersion: 2}, Manifests: []ocispec.Descriptor{index}})
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(layout, "index.json"), layoutIndex, 0600); err != nil {
			t.Fatal(err)
		}
		return layout, nestedDesc.Digest, layerDesc.Digest, unlistedDesc.Digest
	}

	forms := map[string]func(layout, dgst string) []string{
		"--oci-layout":                  func(layout, dgst string) []string { return []string{"--oci-layout", layout + "@" + dgst} },
		"--oci-layout-path digest":      func(layout, dgst string) []string { return []string{"--oci-layout-path", layout, dgst} },
		"--oci-layout-path name@digest": func(layout, dgst string) []string { return []string{"--oci-layout-path", layout, "foo@" + dgst} },
	}
	for form, args := range forms {
		runDelete := func(layout string, dgst digest.Digest) error {
			cmd := deleteCmd()
			cmd.SetArgs(append([]string{"--force"}, args(layout, dgst.String())...))
			cmd.SetOut(io.Discard)
			cmd.SetErr(io.Discard)
			cmd.SetContext(ctx)
			return cmd.Execute()
		}
		blobExists := func(layout string, dgst digest.Digest) bool {
			_, err := os.Stat(filepath.Join(layout, "blobs", "sha256", dgst.Encoded()))
			return err == nil
		}

		t.Run(form, func(t *testing.T) {
			layout, nested, layer, unlisted := newLayout(t)
			for name, dgst := range map[string]digest.Digest{"layer": layer, "unlisted manifest": unlisted} {
				if err := runDelete(layout, dgst); err == nil || !strings.Contains(err.Error(), "is not listed as a manifest") {
					t.Errorf("manifest delete of %s error = %v", name, err)
				}
				if !blobExists(layout, dgst) {
					t.Errorf("%s was deleted", name)
				}
			}
			if err := runDelete(layout, nested); err != nil {
				t.Errorf("manifest delete of a manifest in an index error = %v", err)
			}
			if blobExists(layout, nested) {
				t.Error("the manifest in an index still exists")
			}
		})
	}
}
