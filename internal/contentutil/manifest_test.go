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

package contentutil

import (
	"testing"

	ocispec "github.com/opencontainers/image-spec/specs-go/v1"
	"oras.land/oras/internal/docker"
	"oras.land/oras/internal/graph"
)

func TestIsManifestMediaType(t *testing.T) {
	tests := []struct {
		mediaType string
		want      bool
	}{
		{ocispec.MediaTypeImageManifest, true},
		{ocispec.MediaTypeImageIndex, true},
		{docker.MediaTypeManifest, true},
		{docker.MediaTypeManifestList, true},
		{graph.MediaTypeArtifactManifest, true},
		{ocispec.MediaTypeImageLayer, false},
		{ocispec.MediaTypeImageLayerGzip, false},
		{"application/vnd.oci.image.config.v1+json", false},
		{"application/octet-stream", false},
		{"", false},
	}
	for _, tt := range tests {
		if got := IsManifestMediaType(tt.mediaType); got != tt.want {
			t.Errorf("IsManifestMediaType(%q) = %v, want %v", tt.mediaType, got, tt.want)
		}
	}
}
