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
	"fmt"
	"regexp"
	"slices"
	"strings"

	ocispec "github.com/opencontainers/image-spec/specs-go/v1"
	"github.com/oras-project/oras-go/v3"
	"github.com/oras-project/oras-go/v3/errdef"
	"github.com/oras-project/oras-go/v3/registry/remote/properties"
	oerrors "oras.land/oras/cmd/oras/internal/errors"
	"oras.land/oras/internal/repository"
)

func validateTag(tag string) error {
	ref := properties.Reference{Tag: tag}
	return ref.ValidateTag()
}

// ValidateOCILayoutTag validates an OCI layout tag.
func ValidateOCILayoutTag(tag string) error {
	return validateTag(tag)
}

// ValidateOCILayoutReference validates the target's tag or digest reference when
// targeting an OCI image layout before the layout directory or index is written.
func (target *Target) ValidateOCILayoutReference() error {
	if target.Type != TargetTypeOCILayout || target.Reference == "" {
		return nil
	}
	if target.IsOCILayout && ociLayoutDigestIndex(target.RawReference) != -1 {
		return oerrors.Usage(properties.Reference{Digest: target.Reference}.ValidateDigest())
	}
	return oerrors.Usage(validateOCILayoutRefName(target.Reference))
}

// ociRefNameRegexp mirrors the unexported refNameRegexp in oras-go's
// content/oci/oci.go (org.opencontainers.image.ref.name charset: alphanum
// A-Za-z0-9 and separators -._:@/+). Keep in sync with Store.Tag validation.
var ociRefNameRegexp = regexp.MustCompile(`^[A-Za-z0-9._:@/+-]+$`)

func validateOCILayoutRefName(raw string) error {
	if !ociRefNameRegexp.MatchString(raw) {
		return fmt.Errorf("%w: %q", errdef.ErrInvalidReference, raw)
	}
	return nil
}

// ValidateOCILayoutRefNames validates OCI layout reference names
// (org.opencontainers.image.ref.name values) before writing to an OCI layout.
func ValidateOCILayoutRefNames(refs []string) error {
	for _, ref := range refs {
		if err := validateOCILayoutRefName(ref); err != nil {
			return err
		}
	}
	return nil
}

// UniqueTags returns the tags in the order given without repeats. An empty tag
// is kept for validation to reject.
func UniqueTags(tags []string) []string {
	if len(tags) == 0 {
		return tags
	}
	seen := make(map[string]struct{}, len(tags))
	unique := make([]string, 0, len(tags))
	for _, tag := range tags {
		if _, ok := seen[tag]; ok {
			continue
		}
		seen[tag] = struct{}{}
		unique = append(unique, tag)
	}
	return unique
}

// UniqueExtraTags is UniqueTags without the tags that are stored under the
// reference of the target, which is tagged and reported already.
func (target *Target) UniqueExtraTags(tags []string) []string {
	unique := UniqueTags(tags)
	if target.Reference == "" {
		return unique
	}
	return slices.DeleteFunc(unique, func(tag string) bool {
		return target.ExtraTagReference(tag) == target.Reference
	})
}

// ValidateExtraTags validates additional destination tags.
func ValidateExtraTags(tags []string) error {
	for _, tag := range tags {
		if tag == "" {
			return oerrors.Usage(errors.New("empty extra tag"))
		}

		if err := validateTag(tag); err != nil {
			return oerrors.Usage(fmt.Errorf("invalid extra tag: %w", err))
		}
	}
	return nil
}

// extraTagPrefix returns the repository prefix ExtraTagTarget would apply to
// additional tags, and whether that prefixing applies. Prefixing happens only
// for a repository-qualified reference with --oci-layout-path, not for
// --oci-layout or a bare --oci-layout-path reference.
func (target *Target) extraTagPrefix() (string, bool) {
	if target.Type != TargetTypeOCILayout || target.IsOCILayout {
		return "", false
	}
	ref, err := repository.ParseReference(target.Reference)
	if err != nil || ref.Repository == "" {
		return "", false
	}

	// Layout references are stored verbatim. Preserve the repository spelling
	// from the primary reference, including any registry port.
	name, _, _ := strings.Cut(target.Reference, "@")
	name = strings.TrimSuffix(name, ":"+ref.Tag)
	return name + ":", true
}

// ScopesExtraTags reports whether ExtraTagTarget would prefix additional tags
// with the destination repository.
func (target *Target) ScopesExtraTags() bool {
	_, ok := target.extraTagPrefix()
	return ok
}

// ExtraTagTarget scopes validated additional tags to the destination repository
// when a repository-qualified reference is used with --oci-layout-path.
func (target *Target) ExtraTagTarget(dst oras.Target) oras.Target {
	prefix, ok := target.extraTagPrefix()
	if !ok {
		return dst
	}
	return &extraTagTarget{Target: dst, prefix: prefix}
}

// ExtraTagReference returns the reference ExtraTagTarget tags with for the
// additional tag, so that the tag can be resolved in the destination.
func (target *Target) ExtraTagReference(tag string) string {
	prefix, _ := target.extraTagPrefix()
	return prefix + tag
}

// OnExtraTagged wraps onTagged so that each additional tag is reported by the
// reference it is stored under, as returned by ExtraTagReference. With
// --oci-layout-path and a repository-qualified reference that is the tag
// scoped to the destination repository, like the main reference.
func (target *Target) OnExtraTagged(onTagged func(ocispec.Descriptor, string) error) func(ocispec.Descriptor, string) error {
	return func(desc ocispec.Descriptor, tag string) error {
		return onTagged(desc, target.ExtraTagReference(tag))
	}
}

type extraTagTarget struct {
	oras.Target
	prefix string
}

func (target *extraTagTarget) Tag(ctx context.Context, desc ocispec.Descriptor, tag string) error {
	return target.Target.Tag(ctx, desc, target.prefix+tag)
}

// SourceTagTarget resolves tags in the repository of the target first when a
// repository-qualified reference is used with --oci-layout-path. A tag that is
// not in that repository is resolved as given.
func (target *Target) SourceTagTarget(src oras.ReadOnlyTarget) oras.ReadOnlyTarget {
	prefix, ok := target.extraTagPrefix()
	if !ok {
		return src
	}
	return &sourceTagTarget{ReadOnlyTarget: src, prefix: prefix}
}

type sourceTagTarget struct {
	oras.ReadOnlyTarget
	prefix string
}

func (target *sourceTagTarget) Resolve(ctx context.Context, reference string) (ocispec.Descriptor, error) {
	if validateTag(reference) == nil {
		desc, err := target.ReadOnlyTarget.Resolve(ctx, target.prefix+reference)
		if !errors.Is(err, errdef.ErrNotFound) {
			return desc, err
		}
	}
	return target.ReadOnlyTarget.Resolve(ctx, reference)
}
