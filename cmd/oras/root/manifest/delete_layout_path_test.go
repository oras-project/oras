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
	"errors"
	"strings"
	"testing"

	"github.com/opencontainers/go-digest"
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
