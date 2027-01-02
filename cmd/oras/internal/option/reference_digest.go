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
	"fmt"

	ocispec "github.com/opencontainers/image-spec/specs-go/v1"
	"github.com/oras-project/oras-go/v3/content/oci"
	"github.com/oras-project/oras-go/v3/errdef"
	"oras.land/oras/internal/contentutil"
)

// ReferenceDigest returns the digest that the reference of the target names,
// or "" if it names none.
func (target *Target) ReferenceDigest() string {
	if contentutil.IsDigest(target.Reference) {
		return target.Reference
	}
	if target.Type == TargetTypeOCILayout && !target.IsOCILayout {
		d, _ := nameDigest(target.Reference)
		return d
	}
	return ""
}

// digestCheckedStore is an OCI image layout that refuses to store content under
// a <name>@<digest> reference with another digest. The layout itself only does
// so for a reference that is nothing but a digest.
type digestCheckedStore struct {
	*oci.Store
}

// Tag tags desc with reference.
func (s digestCheckedStore) Tag(ctx context.Context, desc ocispec.Descriptor, reference string) error {
	if d, ok := nameDigest(reference); ok && d != desc.Digest.String() {
		return fmt.Errorf("%w: reference %q is a digest that does not match %s", errdef.ErrInvalidReference, d, desc.Digest)
	}
	return s.Store.Tag(ctx, desc, reference)
}
