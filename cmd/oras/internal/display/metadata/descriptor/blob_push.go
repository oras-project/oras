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
	"oras.land/oras/cmd/oras/internal/option"
)

// blobPushHandler handles descriptor output for blob push events.
type blobPushHandler struct {
	pretty bool
	out    io.Writer
	desc   ocispec.Descriptor
}

// NewBlobPushHandler returns a handler that prints the descriptor of the pushed
// blob.
func NewBlobPushHandler(out io.Writer, pretty bool, desc ocispec.Descriptor) metadata.BlobPushHandler {
	return &blobPushHandler{
		pretty: pretty,
		out:    out,
		desc:   desc,
	}
}

// OnBlobPushed implements metadata.BlobPushHandler.
func (h *blobPushHandler) OnBlobPushed(*option.Target) error {
	return nil
}

// Render implements metadata.Renderer.
func (h *blobPushHandler) Render() error {
	return printDescriptor(h.out, h.desc, h.pretty)
}
