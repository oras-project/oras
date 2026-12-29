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

// manifestDeleteHandler handles descriptor output for manifest delete events.
type manifestDeleteHandler struct {
	pretty bool
	out    io.Writer
}

// NewManifestDeleteHandler returns a handler that prints the descriptor of the
// deleted manifest.
func NewManifestDeleteHandler(out io.Writer, pretty bool) metadata.ManifestDeleteHandler {
	return &manifestDeleteHandler{
		pretty: pretty,
		out:    out,
	}
}

// OnManifestMissing implements metadata.ManifestDeleteHandler. A missing manifest has no
// descriptor to print.
func (h *manifestDeleteHandler) OnManifestMissing() error {
	return nil
}

// OnManifestDeleted implements metadata.ManifestDeleteHandler.
func (h *manifestDeleteHandler) OnManifestDeleted(desc ocispec.Descriptor) error {
	return printDescriptor(h.out, desc, h.pretty)
}
