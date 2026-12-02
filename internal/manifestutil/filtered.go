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

package manifestutil

import (
	"bytes"
	"context"
	"io"

	"github.com/opencontainers/go-digest"
	ocispec "github.com/opencontainers/image-spec/specs-go/v1"
	"github.com/oras-project/oras-go/v3"
	"github.com/oras-project/oras-go/v3/content"
	"github.com/oras-project/oras-go/v3/registry"
)

// FilteredIndexSource presents filtered indexes next to the source content
// while delegating all other content and predecessor lookups to the source
// target. This lets the normal copy machinery handle manifests, blobs,
// referrers, force traversal, status reporting, and tagging consistently.
type FilteredIndexSource struct {
	oras.ReadOnlyGraphTarget
	references map[string]ocispec.Descriptor
	roots      map[digest.Digest]filteredIndex
}

type filteredIndex struct {
	desc    ocispec.Descriptor
	content []byte
}

// NewFilteredIndexSource returns a FilteredIndexSource serving no filtered index yet.
func NewFilteredIndexSource(src oras.ReadOnlyGraphTarget) *FilteredIndexSource {
	return &FilteredIndexSource{
		ReadOnlyGraphTarget: src,
		references:          make(map[string]ocispec.Descriptor),
		roots:               make(map[digest.Digest]filteredIndex),
	}
}

// Add serves indexContent as root, and resolves reference to root unless reference is empty.
func (s *FilteredIndexSource) Add(reference string, root ocispec.Descriptor, indexContent []byte) {
	if reference != "" {
		s.references[reference] = root
	}
	s.roots[root.Digest] = filteredIndex{desc: root, content: indexContent}
}

// Target returns s, listing referrers through the source when it supports the Referrers API.
func (s *FilteredIndexSource) Target() oras.ReadOnlyGraphTarget {
	if referrerLister, ok := s.ReadOnlyGraphTarget.(registry.ReferrerLister); ok {
		return &filteredIndexReferrerSource{
			FilteredIndexSource: s,
			ReferrerLister:      referrerLister,
		}
	}
	return s
}

func (s *FilteredIndexSource) filtered(target ocispec.Descriptor) ([]byte, bool) {
	root, ok := s.roots[target.Digest]
	if !ok || !content.Equal(target, root.desc) {
		return nil, false
	}
	return root.content, true
}

func (s *FilteredIndexSource) Resolve(ctx context.Context, reference string) (ocispec.Descriptor, error) {
	if root, ok := s.references[reference]; ok {
		return root, nil
	}
	return s.ReadOnlyGraphTarget.Resolve(ctx, reference)
}

func (s *FilteredIndexSource) Fetch(ctx context.Context, target ocispec.Descriptor) (io.ReadCloser, error) {
	if indexContent, ok := s.filtered(target); ok {
		return io.NopCloser(bytes.NewReader(indexContent)), nil
	}
	return s.ReadOnlyGraphTarget.Fetch(ctx, target)
}

func (s *FilteredIndexSource) Exists(ctx context.Context, target ocispec.Descriptor) (bool, error) {
	if _, ok := s.filtered(target); ok {
		return true, nil
	}
	return s.ReadOnlyGraphTarget.Exists(ctx, target)
}

func (s *FilteredIndexSource) Predecessors(ctx context.Context, target ocispec.Descriptor) ([]ocispec.Descriptor, error) {
	if _, ok := s.filtered(target); ok {
		// The filtered root has a new digest, so referrers of the original root
		// cannot be attached to it without rewriting their subjects.
		return nil, nil
	}
	return s.ReadOnlyGraphTarget.Predecessors(ctx, target)
}

func (s *FilteredIndexSource) Unwrap() oras.ReadOnlyGraphTarget {
	return s.ReadOnlyGraphTarget
}

type filteredIndexReferrerSource struct {
	*FilteredIndexSource
	registry.ReferrerLister
}

func (s *filteredIndexReferrerSource) Referrers(ctx context.Context, desc ocispec.Descriptor, artifactType string, fn func([]ocispec.Descriptor) error) error {
	if _, ok := s.filtered(desc); ok {
		return nil
	}
	return s.ReferrerLister.Referrers(ctx, desc, artifactType, fn)
}
