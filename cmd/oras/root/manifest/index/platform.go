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

package index

import (
	"fmt"
	"reflect"

	"github.com/opencontainers/go-digest"
	ocispec "github.com/opencontainers/image-spec/specs-go/v1"
	oerrors "oras.land/oras/cmd/oras/internal/errors"
	"oras.land/oras/internal/manifestutil"
)

// platformResolver finds the platform the user set for each source manifest.
type platformResolver struct {
	bySource map[string]*ocispec.Platform
	byDigest map[digest.Digest]*ocispec.Platform
}

func newPlatformResolver(bySource map[string]*ocispec.Platform) *platformResolver {
	return &platformResolver{
		bySource: bySource,
		byDigest: make(map[digest.Digest]*ocispec.Platform),
	}
}

// resolve returns the platform set for source, or nil if there is none. It
// fails if another source with the same digest was given a different platform,
// for example when a manifest is given by both its tag and its digest.
func (r *platformResolver) resolve(source string, dgst digest.Digest) (*ocispec.Platform, error) {
	platform := r.bySource[source]
	if platform == nil {
		return nil, nil //nolint:nilnil
	}
	if existing, ok := r.byDigest[dgst]; ok && !reflect.DeepEqual(existing, platform) {
		return nil, fmt.Errorf("--artifact-platform sets both %s and %s for the manifest %s",
			manifestutil.FormatPlatform(existing), manifestutil.FormatPlatform(platform), dgst)
	}
	r.byDigest[dgst] = platform
	return platform, nil
}

// setEntryPlatform sets the platform of an entry that is already listed. Only
// the entries added by the current command can be changed.
func setEntryPlatform(entry *indexEntry, source string, platform *ocispec.Platform) error {
	if platform == nil || reflect.DeepEqual(entry.Platform, platform) {
		return nil
	}
	if entry.raw != nil {
		return &oerrors.Error{
			Err:            fmt.Errorf("cannot set the platform of %s: the manifest is already in the index", source),
			Recommendation: fmt.Sprintf("Use --remove %s together with --add to replace the entry", entry.Digest),
		}
	}
	entry.Platform = platform
	return nil
}
