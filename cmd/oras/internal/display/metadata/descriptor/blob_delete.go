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

// blobDeleteHandler handles descriptor output for blob delete events.
type blobDeleteHandler struct {
	pretty bool
	out    io.Writer
}

// NewBlobDeleteHandler returns a handler that prints the descriptor of the
// deleted blob.
func NewBlobDeleteHandler(out io.Writer, pretty bool) metadata.BlobDeleteHandler {
	return &blobDeleteHandler{
		pretty: pretty,
		out:    out,
	}
}

// OnBlobMissing implements metadata.BlobDeleteHandler. A missing blob has no
// descriptor to print.
func (h *blobDeleteHandler) OnBlobMissing() error {
	return nil
}

// OnBlobDeleted implements metadata.BlobDeleteHandler.
func (h *blobDeleteHandler) OnBlobDeleted(desc ocispec.Descriptor) error {
	return printDescriptor(h.out, desc, h.pretty)
}
