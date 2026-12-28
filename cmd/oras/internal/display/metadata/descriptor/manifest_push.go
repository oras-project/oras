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

package descriptor

import (
	"io"

	ocispec "github.com/opencontainers/image-spec/specs-go/v1"
	"oras.land/oras/cmd/oras/internal/display/metadata"
)

// manifestPushHandler handles descriptor output for manifest push events.
type manifestPushHandler struct {
	pretty bool
	out    io.Writer
	desc   ocispec.Descriptor
}

// NewManifestPushHandler returns a handler that prints the descriptor of the
// pushed manifest.
func NewManifestPushHandler(out io.Writer, pretty bool) metadata.ManifestPushHandler {
	return &manifestPushHandler{
		pretty: pretty,
		out:    out,
	}
}

// OnManifestPushed implements metadata.ManifestPushHandler.
func (h *manifestPushHandler) OnManifestPushed(desc ocispec.Descriptor) error {
	h.desc = desc
	return nil
}

// OnTagged implements metadata.TaggedHandler.
func (h *manifestPushHandler) OnTagged(ocispec.Descriptor, string) error {
	return nil
}

// Render implements metadata.Renderer. The descriptor is printed here, after
// all tags are pushed.
func (h *manifestPushHandler) Render() error {
	return printDescriptor(h.out, h.desc, h.pretty)
}
