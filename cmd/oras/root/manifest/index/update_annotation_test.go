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
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"

	ocispec "github.com/opencontainers/image-spec/specs-go/v1"
	"github.com/oras-project/oras-go/v3"
	"github.com/oras-project/oras-go/v3/content/oci"
)

func prepareAnnotatedIndex(t *testing.T) (string, ocispec.Descriptor) {
	t.Helper()
	layoutDir := filepath.Join(t.TempDir(), "layout")
	store, err := oci.New(layoutDir)
	if err != nil {
		t.Fatal(err)
	}
	indexBytes := []byte(`{"schemaVersion":2,"mediaType":"application/vnd.oci.image.index.v1+json","manifests":[],"annotations":{"version":"v1"}}`)
	desc, err := oras.TagBytes(t.Context(), store, ocispec.MediaTypeImageIndex, indexBytes, "v1")
	if err != nil {
		t.Fatal(err)
	}
	return layoutDir, desc
}

func fetchTaggedIndex(t *testing.T, layoutDir string) (ocispec.Descriptor, []byte) {
	t.Helper()
	store, err := oci.New(layoutDir)
	if err != nil {
		t.Fatal(err)
	}
	desc, content, err := oras.FetchBytes(t.Context(), store, "v1", oras.DefaultFetchBytesOptions)
	if err != nil {
		t.Fatal(err)
	}
	return desc, content
}

func Test_updateCmd_removeLastAnnotation(t *testing.T) {
	layoutDir, _ := prepareAnnotatedIndex(t)
	if err := runUpdate([]string{"--oci-layout", layoutDir + ":v1", "--remove-annotation", "version"}); err != nil {
		t.Fatalf("updateCmd() error = %v", err)
	}
	_, content := fetchTaggedIndex(t, layoutDir)
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(content, &fields); err != nil {
		t.Fatal(err)
	}
	if got, ok := fields["annotations"]; ok {
		t.Errorf("annotations = %s, want no annotations field", got)
	}
}

func Test_updateCmd_removeAnnotation_invalid(t *testing.T) {
	tests := []struct {
		name string
		args []string
		want string
	}{
		{"missing annotation", []string{"--remove-annotation", "missing", "--annotation", "version=v2"}, `annotation "missing" does not exist`},
		{"set and removed", []string{"--remove-annotation", "version", "--annotation", "version=v2"}, `annotation "version" cannot be both set and removed`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			layoutDir, original := prepareAnnotatedIndex(t)
			err := runUpdate(append([]string{"--oci-layout", layoutDir + ":v1", "--tag", "v2"}, tt.args...))
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Errorf("updateCmd() error = %v, want it to contain %q", err, tt.want)
			}
			if got, _ := fetchTaggedIndex(t, layoutDir); got.Digest != original.Digest {
				t.Errorf("v1 digest = %s, want %s", got.Digest, original.Digest)
			}
		})
	}
}
