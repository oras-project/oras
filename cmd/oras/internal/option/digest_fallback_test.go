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

package option

import (
	"errors"
	"log/slog"
	"testing"

	"github.com/oras-project/oras-go/v3"
	"github.com/oras-project/oras-go/v3/content/oci"
	"github.com/oras-project/oras-go/v3/errdef"
)

func TestTarget_NewReadonlyTarget_nameAndDigest(t *testing.T) {
	ctx := t.Context()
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

	target := Target{Type: TargetTypeOCILayout, Path: layout}
	readonly, err := target.NewReadonlyTarget(ctx, Common{}, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	for _, ref := range []string{"example.com/foo@" + desc.Digest.String(), "example.com/foo:v1"} {
		got, err := readonly.Resolve(ctx, ref)
		if err != nil {
			t.Fatalf("Resolve(%q) error = %v", ref, err)
		}
		if got.Digest != desc.Digest {
			t.Errorf("Resolve(%q) = %s, want %s", ref, got.Digest, desc.Digest)
		}
	}
	missing := "example.com/foo@sha256:0000000000000000000000000000000000000000000000000000000000000000"
	if _, err := readonly.Resolve(ctx, missing); !errors.Is(err, errdef.ErrNotFound) {
		t.Errorf("Resolve(%q) error = %v, want %v", missing, err, errdef.ErrNotFound)
	}
}
