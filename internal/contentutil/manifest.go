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
	ocispec "github.com/opencontainers/image-spec/specs-go/v1"
	"oras.land/oras/internal/docker"
	"oras.land/oras/internal/graph"
)

// IsManifestMediaType reports whether the given media type denotes a manifest.
func IsManifestMediaType(mediaType string) bool {
	switch mediaType {
	case ocispec.MediaTypeImageManifest,
		ocispec.MediaTypeImageIndex,
		docker.MediaTypeManifest,
		docker.MediaTypeManifestList,
		graph.MediaTypeArtifactManifest:
		return true
	}
	return false
}
