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

// blobFetchHandler handles descriptor output for blob fetch events.
type blobFetchHandler struct {
	pretty bool
	out    io.Writer
}

// NewBlobFetchHandler returns a handler that prints the descriptor of the
// fetched blob.
func NewBlobFetchHandler(out io.Writer, pretty bool) metadata.BlobFetchHandler {
	return &blobFetchHandler{
		pretty: pretty,
		out:    out,
	}
}

// OnBlobFetched implements metadata.BlobFetchHandler.
func (h *blobFetchHandler) OnBlobFetched(desc ocispec.Descriptor) error {
	return printDescriptor(h.out, desc, h.pretty)
}
