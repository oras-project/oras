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
	"strings"

	"oras.land/oras/internal/contentutil"
)

// SplitNameDigest splits a <name>@<digest> reference into its name and digest.
// An --oci-layout-path reference is not split when it is parsed, so it can
// still name a tag that is stored in the layout as is.
func SplitNameDigest(reference string) (name, dgst string, ok bool) {
	idx := strings.LastIndex(reference, "@")
	if idx <= 0 || !contentutil.IsDigest(reference[idx+1:]) {
		return "", "", false
	}
	return reference[:idx], reference[idx+1:], true
}

// nameDigest returns the digest of a <name>@<digest> reference.
func nameDigest(reference string) (string, bool) {
	_, dgst, ok := SplitNameDigest(reference)
	return dgst, ok
}

// HasDigestReference reports whether the reference of target is a digest. This
// includes <name>@<digest> with --oci-layout-path, which is not split when it is
// parsed.
func (target *Target) HasDigestReference() bool {
	if contentutil.IsDigest(target.Reference) {
		return true
	}
	_, ok := nameDigest(target.Reference)
	return ok
}
