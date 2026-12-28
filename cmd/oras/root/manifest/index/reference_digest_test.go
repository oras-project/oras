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
	"context"
	"io"
	"path/filepath"
	"testing"

	ocispec "github.com/opencontainers/image-spec/specs-go/v1"
	"github.com/oras-project/oras-go/v3"
	"github.com/oras-project/oras-go/v3/content/oci"
	"github.com/spf13/cobra"
)

func Test_indexCmd_layoutPathDigestReference(t *testing.T) {
	ctx := context.Background()
	layout := filepath.Join(t.TempDir(), "layout")
	store, err := oci.New(layout)
	if err != nil {
		t.Fatal(err)
	}
	indexBytes := []byte(`{"schemaVersion":2,"mediaType":"application/vnd.oci.image.index.v1+json","manifests":[]}`)
	desc, err := oras.TagBytes(ctx, store, ocispec.MediaTypeImageIndex, indexBytes, "example.com/foo:v1")
	if err != nil {
		t.Fatal(err)
	}
	byDigest := "example.com/foo@" + desc.Digest.String()
	if err := store.Tag(ctx, desc, byDigest); err != nil {
		t.Fatal(err)
	}
	run := func(cmd *cobra.Command, args ...string) error {
		cmd.SetArgs(args)
		cmd.SetOut(io.Discard)
		cmd.SetErr(io.Discard)
		cmd.SetContext(ctx)
		return cmd.Execute()
	}

	t.Run("create with a wrong digest", func(t *testing.T) {
		wrong := "example.com/foo@sha256:0000000000000000000000000000000000000000000000000000000000000000"
		if err := run(createCmd(), "--oci-layout-path", layout, wrong, "example.com/foo:v1"); err == nil {
			t.Error("index create with a wrong digest succeeded")
		}
	})

	t.Run("update by digest keeps the digest name", func(t *testing.T) {
		if err := run(updateCmd(), "--oci-layout-path", layout, byDigest, "--annotation", "key=val"); err != nil {
			t.Fatalf("index update error = %v", err)
		}
		reopened, err := oci.New(layout)
		if err != nil {
			t.Fatal(err)
		}
		got, err := reopened.Resolve(ctx, byDigest)
		if err != nil {
			t.Fatal(err)
		}
		if got.Digest != desc.Digest {
			t.Errorf("%q resolves to %s", byDigest, got.Digest)
		}
	})
}
