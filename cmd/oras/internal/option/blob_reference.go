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

	"github.com/opencontainers/go-digest"
	"oras.land/oras/internal/contentutil"
)

// ParseLayoutPathBlobReference reduces the reference of a blob in an
// --oci-layout-path target to its digest. A blob is stored by its digest alone,
// so a name is not used, like the path of an --oci-layout reference: the digest
// of <name>@<digest> is taken, and a name without a digest leaves the reference
// empty. A mistyped digest is left as it is, to be reported.
func (target *Target) ParseLayoutPathBlobReference() {
	if target.Type != TargetTypeOCILayout || target.IsOCILayout {
		return
	}
	if idx := strings.LastIndex(target.Reference, "@"); idx >= 0 {
		if d := target.Reference[idx+1:]; idx > 0 && contentutil.IsDigest(d) {
			target.Reference = d
		}
		return
	}
	if algorithm, _, ok := strings.Cut(target.Reference, ":"); ok && digest.Algorithm(algorithm).Available() {
		return // a digest, valid or not
	}
	target.Reference = ""
}
