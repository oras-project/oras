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

// Package copyutil holds the graph logic behind `oras cp` that does not depend
// on the command, so it can be tested without cobra or a registry.
package copyutil

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/opencontainers/go-digest"
	ocispec "github.com/opencontainers/image-spec/specs-go/v1"
	"github.com/oras-project/oras-go/v3"
	"github.com/oras-project/oras-go/v3/content"
	"oras.land/oras/internal/manifestutil"
)

// UnmatchedPlatformsError is returned when some requested platforms are not in
// the index.
type UnmatchedPlatformsError struct {
	// Unmatched lists the requested platforms no image in the index matches.
	Unmatched []string
	// Available lists the platforms the index offers.
	Available []string
}

// Error implements the error interface.
func (e *UnmatchedPlatformsError) Error() string {
	return fmt.Sprintf("unmatched platforms: [%s]", strings.Join(e.Unmatched, ", "))
}

// PlatformSelection is the outcome of selecting platforms from an index.
type PlatformSelection struct {
	// Content is the raw content of the original index.
	Content []byte
	// Index is the parsed original index.
	Index ocispec.Index
	// Kept holds the positions of the index entries that survive filtering.
	// Positions rather than descriptors, because an index may list the same
	// manifest under more than one platform and descriptors carry no way to
	// tell those entries apart.
	Kept []int
}

// CopyMode tells how a platform selection is copied.
type CopyMode int

const (
	// CopyRoot copies the original index: the selection retained every entry,
	// so the root digest, its referrers and all entries are kept.
	CopyRoot CopyMode = iota
	// CopySinglePlatform copies the one image the selection resolves to, as a
	// request for that single platform would.
	CopySinglePlatform
	// CopySubset copies a new index holding only the selected entries.
	CopySubset
)

// SelectPlatforms fetches the index root and selects the entries matching
// platforms. A failure to read the source is reported as a source
// *oras.CopyError, and platforms no entry matches as *UnmatchedPlatformsError.
func SelectPlatforms(ctx context.Context, src content.Fetcher, root ocispec.Descriptor, platforms []*ocispec.Platform) (PlatformSelection, error) {
	indexContent, err := content.FetchAll(ctx, src, root)
	if err != nil {
		return PlatformSelection{}, &oras.CopyError{
			Origin: oras.CopyErrorOriginSource,
			Err:    fmt.Errorf("failed to fetch index: %w", err),
		}
	}

	var index ocispec.Index
	if err = json.Unmarshal(indexContent, &index); err != nil {
		return PlatformSelection{}, &oras.CopyError{
			Origin: oras.CopyErrorOriginSource,
			Err:    fmt.Errorf("failed to parse index: %w", err),
		}
	}

	kept, unmatched := manifestutil.FilterIndex(index, platforms)
	if len(unmatched) > 0 {
		return PlatformSelection{}, &UnmatchedPlatformsError{
			Unmatched: unmatched,
			Available: manifestutil.AvailablePlatforms(index),
		}
	}
	return PlatformSelection{Content: indexContent, Index: index, Kept: kept}, nil
}

// Mode returns how the selection is copied. For CopySinglePlatform it also
// returns the platform of the one image to copy.
func (s PlatformSelection) Mode() (CopyMode, *ocispec.Platform) {
	// If filtering retained every index entry, preserve the original root.
	if len(s.Kept) == len(s.Index.Manifests) {
		return CopyRoot, nil
	}
	// Equivalent platform selectors can resolve to a single manifest. Keep the
	// established single-platform result instead of wrapping it in a one-entry
	// index merely because the request used more than one spelling.
	if len(s.Kept) == 1 && s.Index.Manifests[s.Kept[0]].Platform != nil {
		return CopySinglePlatform, s.Index.Manifests[s.Kept[0]].Platform
	}
	return CopySubset, nil
}

// SubsetSource returns a source that serves, next to the content of src, the
// index root restricted to the entries at the positions kept. It also returns
// the reference to copy that index by.
//
// oras-go rejects a digest reference that resolves to a different digest. A
// subset index has a new digest, so a digest reference is replaced by the
// digest of the subset index. A tag still names the subset index, so it is
// returned unchanged.
func SubsetSource(src oras.ReadOnlyGraphTarget, root ocispec.Descriptor, originalIndexContent []byte, kept []int, reference string) (oras.ReadOnlyGraphTarget, string, error) {
	indexContent, err := manifestutil.FilterIndexContent(originalIndexContent, kept)
	if err != nil {
		return nil, "", fmt.Errorf("failed to filter index: %w", err)
	}

	filteredSource := manifestutil.NewFilteredIndexSource(src)
	filteredDesc := content.NewDescriptorFromBytes(root.MediaType, indexContent)
	if _, err := digest.Parse(reference); err == nil {
		reference = filteredDesc.Digest.String()
	}
	filteredSource.Add(reference, filteredDesc, indexContent)
	return filteredSource.Target(), reference, nil
}
