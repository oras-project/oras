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
	"testing"

	"github.com/oras-project/oras-go/v3"
	"github.com/oras-project/oras-go/v3/content/oci"
	"github.com/oras-project/oras-go/v3/errdef"
)

func TestTarget_ReferenceDigest(t *testing.T) {
	const d = "sha256:e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855"
	tests := []struct {
		name   string
		target Target
		want   string
	}{
		{"digest", Target{Type: TargetTypeRemote, Reference: d}, d},
		{"tag", Target{Type: TargetTypeRemote, Reference: "v1"}, ""},
		{"name@digest with --oci-layout-path", Target{Type: TargetTypeOCILayout, Reference: "example.com/foo@" + d}, d},
		{"name:tag@digest with --oci-layout-path", Target{Type: TargetTypeOCILayout, Reference: "example.com/foo:v1@" + d}, d},
		{"name with --oci-layout-path", Target{Type: TargetTypeOCILayout, Reference: "example.com/foo:v1"}, ""},
		{"not a digest after @", Target{Type: TargetTypeOCILayout, Reference: "example.com/foo@v1"}, ""},
		{"nothing before @", Target{Type: TargetTypeOCILayout, Reference: "@" + d}, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := tt.target.ReferenceDigest(); got != tt.want {
				t.Errorf("Target.ReferenceDigest() = %q, want %q", got, tt.want)
			}
		})
	}
}

func Test_digestCheckedStore_Tag(t *testing.T) {
	ctx := t.Context()
	store, err := oci.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	desc, err := oras.PackManifest(ctx, store, oras.PackManifestVersion1_1, "application/vnd.unknown.artifact.v1", oras.PackManifestOptions{})
	if err != nil {
		t.Fatal(err)
	}
	checked := digestCheckedStore{store}

	wrong := "example.com/foo@sha256:e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855"
	if err := checked.Tag(ctx, desc, wrong); !errors.Is(err, errdef.ErrInvalidReference) {
		t.Errorf("Tag(%q) error = %v, want %v", wrong, err, errdef.ErrInvalidReference)
	}
	for _, ref := range []string{"example.com/foo@" + desc.Digest.String(), "example.com/foo:v1"} {
		if err := checked.Tag(ctx, desc, ref); err != nil {
			t.Errorf("Tag(%q) error = %v", ref, err)
		}
	}
}
