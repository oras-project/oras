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
	"context"
	"io"
	"os"
	"path/filepath"
	"testing"

	"github.com/oras-project/oras-go/v3"
	"github.com/oras-project/oras-go/v3/content/oci"
)

func Test_pushManifestCmd_layoutPathWrongDigest(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	manifestPath := filepath.Join(dir, "manifest.json")
	manifest := `{"schemaVersion":2,"mediaType":"application/vnd.oci.image.manifest.v1+json","config":{"mediaType":"application/vnd.oci.empty.v1+json","digest":"sha256:44136fa355b3678a1146ad16f7e8649e94fb4fc21fe77e8310c060f61caaff8a","size":2},"layers":[]}`
	if err := os.WriteFile(manifestPath, []byte(manifest), 0600); err != nil {
		t.Fatal(err)
	}
	layout := filepath.Join(dir, "layout")
	wrong := "example.com/foo@sha256:0000000000000000000000000000000000000000000000000000000000000000"

	cmd := pushCmd()
	cmd.SetArgs([]string{"--oci-layout-path", layout, wrong, manifestPath})
	cmd.SetOut(io.Discard)
	cmd.SetErr(io.Discard)
	cmd.SetContext(ctx)
	if err := cmd.Execute(); err == nil {
		t.Fatal("manifest push to a wrong digest succeeded")
	}
	store, err := oci.New(layout)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.Resolve(ctx, wrong); err == nil {
		t.Errorf("%q is stored in the layout", wrong)
	}
}

func Test_updateCmd_layoutPathDigestReference(t *testing.T) {
	ctx := context.Background()
	layout := t.TempDir()
	store, err := oci.New(layout)
	if err != nil {
		t.Fatal(err)
	}
	original, err := oras.PackManifest(ctx, store, oras.PackManifestVersion1_1, "application/vnd.unknown.artifact.v1", oras.PackManifestOptions{})
	if err != nil {
		t.Fatal(err)
	}
	reference := "example.com/foo@" + original.Digest.String()
	if err := store.Tag(ctx, original, reference); err != nil {
		t.Fatal(err)
	}

	cmd := updateCmd()
	cmd.SetArgs([]string{"--oci-layout-path", layout, reference, "--annotation", "k=v"})
	cmd.SetOut(io.Discard)
	cmd.SetErr(io.Discard)
	cmd.SetContext(ctx)
	if err := cmd.Execute(); err != nil {
		t.Fatalf("manifest update error = %v", err)
	}

	reopened, err := oci.New(layout)
	if err != nil {
		t.Fatal(err)
	}
	got, err := reopened.Resolve(ctx, reference)
	if err != nil {
		t.Fatal(err)
	}
	if got.Digest != original.Digest {
		t.Errorf("%s = %s, want %s", reference, got.Digest, original.Digest)
	}
}
