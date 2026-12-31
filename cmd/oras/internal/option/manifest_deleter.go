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
package option

import (
	"context"
	"errors"

	"github.com/opencontainers/go-digest"
	ocispec "github.com/opencontainers/image-spec/specs-go/v1"
	"github.com/oras-project/oras-go/v3/errdef"
)

// layoutPathManifestDeleter deletes manifests from an --oci-layout-path target,
// where a <name>@<digest> reference is not split when it is parsed.
type layoutPathManifestDeleter struct {
	ResolvableDeleter
}

// Resolve resolves a <name>@<digest> reference by its digest. The layout may
// store that name for another manifest, which must not be deleted instead.
func (d layoutPathManifestDeleter) Resolve(ctx context.Context, reference string) (ocispec.Descriptor, error) {
	named, ok := nameDigest(reference)
	if !ok {
		return d.ResolvableDeleter.Resolve(ctx, reference)
	}
	desc, err := d.ResolvableDeleter.Resolve(ctx, named)
	if errors.Is(err, errdef.ErrNotFound) && digest.Digest(named).Algorithm() != digest.Canonical {
		// the layout lists manifests by their canonical digest, so one named by
		// another algorithm can only be found by the name it is stored under
		return d.ResolvableDeleter.Resolve(ctx, reference)
	}
	return desc, err
}
