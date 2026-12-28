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

	ocispec "github.com/opencontainers/image-spec/specs-go/v1"
	"github.com/oras-project/oras-go/v3/content/oci"
	"github.com/oras-project/oras-go/v3/errdef"
)

// digestFallbackStore is a read-only OCI image layout that also resolves a
// <name>@<digest> reference by its digest.
type digestFallbackStore struct {
	*oci.ReadOnlyStore
}

// Resolve resolves reference, then the digest it names. A name that is stored
// as given is preferred.
func (s digestFallbackStore) Resolve(ctx context.Context, reference string) (ocispec.Descriptor, error) {
	desc, err := s.ReadOnlyStore.Resolve(ctx, reference)
	d, ok := nameDigest(reference)
	if !ok || !errors.Is(err, errdef.ErrNotFound) {
		return desc, err
	}
	byDigest, digestErr := s.ReadOnlyStore.Resolve(ctx, d)
	if errors.Is(digestErr, errdef.ErrNotFound) {
		// report the reference as it was given
		return desc, err
	}
	return byDigest, digestErr
}

// readOnlyLayout returns store, resolving a <name>@<digest> reference of an
// --oci-layout-path target by its digest.
func (target *Target) readOnlyLayout(store *oci.ReadOnlyStore) ReadOnlyGraphTagFinderTarget {
	if target.IsOCILayout {
		return store
	}
	return digestFallbackStore{store}
}
