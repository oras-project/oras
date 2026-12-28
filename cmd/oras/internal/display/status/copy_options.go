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

package status

import (
	"context"

	ocispec "github.com/opencontainers/image-spec/specs-go/v1"
	"github.com/oras-project/oras-go/v3"
)

// CopyGraphHandler handles status output for the nodes of a copied graph.
type CopyGraphHandler interface {
	OnCopySkipped(ctx context.Context, desc ocispec.Descriptor) error
	PreCopy(ctx context.Context, desc ocispec.Descriptor) error
	PostCopy(ctx context.Context, desc ocispec.Descriptor) error
}

// ApplyTo sets the callbacks of the handler on the copy options. OnMounted is
// set only if the handler implements it.
func ApplyTo(handler CopyGraphHandler, opts *oras.CopyGraphOptions) {
	opts.OnCopySkipped = handler.OnCopySkipped
	opts.PreCopy = handler.PreCopy
	opts.PostCopy = handler.PostCopy
	if h, ok := handler.(interface {
		OnMounted(ctx context.Context, desc ocispec.Descriptor) error
	}); ok {
		opts.OnMounted = h.OnMounted
	}
}
