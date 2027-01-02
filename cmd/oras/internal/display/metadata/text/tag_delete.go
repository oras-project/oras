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

package text

import (
	ocispec "github.com/opencontainers/image-spec/specs-go/v1"
	"oras.land/oras/cmd/oras/internal/display/metadata"
	"oras.land/oras/cmd/oras/internal/option"
	"oras.land/oras/cmd/oras/internal/output"
)

// TagDeleteHandler handles text metadata output for tag delete events.
type TagDeleteHandler struct {
	printer *output.Printer
	target  *option.Target
}

// NewTagDeleteHandler returns a new handler for tag delete events.
func NewTagDeleteHandler(printer *output.Printer, target *option.Target) metadata.TagDeleteHandler {
	return &TagDeleteHandler{
		printer: printer,
		target:  target,
	}
}

// OnTagMissing implements TagDeleteHandler.
func (h *TagDeleteHandler) OnTagMissing() error {
	return h.printer.Println("Missing", h.target.RawReference)
}

// OnTagDeleted implements TagDeleteHandler. It prints the digest because the
// manifest can no longer be found by the deleted tag.
func (h *TagDeleteHandler) OnTagDeleted(desc ocispec.Descriptor) error {
	if err := h.printer.Println("Deleted tag", h.target.GetDisplayReference()); err != nil {
		return err
	}
	return h.printer.Println("Digest:", desc.Digest)
}
