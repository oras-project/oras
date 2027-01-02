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

package root

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"regexp"
	"slices"
	"strings"
	"sync"

	"github.com/opencontainers/go-digest"
	"github.com/opencontainers/image-spec/specs-go"
	ocispec "github.com/opencontainers/image-spec/specs-go/v1"
	"github.com/oras-project/oras-go/v3"
	"github.com/oras-project/oras-go/v3/content"
	"github.com/oras-project/oras-go/v3/errdef"
	"github.com/oras-project/oras-go/v3/registry"
	"github.com/oras-project/oras-go/v3/registry/remote/properties"
	oerrors "oras.land/oras/cmd/oras/internal/errors"
	"oras.land/oras/cmd/oras/internal/option"
	"oras.land/oras/internal/descriptor"
	"oras.land/oras/internal/graph"
)

// skippedReferrersWarning is the recommendation shown when a backup contains
// referrers of a tag but the tag's repository has no referrer list. Backups
// from earlier versions have no lists; restoring them skips those referrers.
const skippedReferrersWarning = "the backup has referrers but no referrer list for this repository; create the backup again with the current version of oras"

// unnamedReferrersWarning is shown when a backup layout holds referrers that
// no referrer list names, such as referrers attached after the backup.
const unnamedReferrersWarning = "the layout has referrers not recorded in any referrer list"

// referrersTagEncodedLen is the maximum length of the encoded digest in a
// referrers tag. Shorter encodings are not referrers tags: sha256 uses all 64
// characters, and longer digests are truncated to 64.
// Reference: https://github.com/opencontainers/distribution-spec/blob/v1.1.0/spec.md#referrers-tag-schema
const referrersTagEncodedLen = 64

// annotationReplacedReferrers is the annotation of a referrer list that holds
// the digests of the referrers earlier versions of the list named, sorted and
// separated by commas. Those referrers are still in the layout.
const annotationReplacedReferrers = "org.oras.backup.referrers.replaced"

var (
	digestAlgorithmPattern = regexp.MustCompile(`^[a-z0-9]+(?:[.+_-][a-z0-9]+)*$`)
	digestEncodedPattern   = regexp.MustCompile(`^[a-f0-9]{64}$`)
)

// referrerListSet holds the referrer lists stored in a backup, keyed by
// repository and subject digest. An empty slice is a list that names no
// referrers.
type referrerListSet struct {
	lists map[string]map[digest.Digest][]ocispec.Descriptor
	// named holds the referrers that a list names or records as replaced.
	named map[digest.Digest]struct{}
}

// namesReferrer reports whether any repository's list names dgst, or named it
// before the list was replaced.
func (s referrerListSet) namesReferrer(dgst digest.Digest) bool {
	_, ok := s.named[dgst]
	return ok
}

// hasUnnamedReferrers reports whether the layout holds referrers of root that
// no list names. Referrers named by another repository's list are that
// repository's, so a shared manifest does not warn.
func (s referrerListSet) hasUnnamedReferrers(ctx context.Context, src oras.ReadOnlyGraphTarget, root ocispec.Descriptor) (bool, error) {
	return s.hasUnnamedReferrersOf(ctx, src, root, false)
}

// hasUnnamedReferrersOf reports whether the layout holds referrers of root
// that no list names. rootAbsent allows root itself to be missing from src.
func (s referrerListSet) hasUnnamedReferrersOf(ctx context.Context, src oras.ReadOnlyGraphTarget, root ocispec.Descriptor, rootAbsent bool) (bool, error) {
	referrers, err := tagReferrers(ctx, src, root, rootAbsent)
	if err != nil {
		return false, err
	}
	for _, ref := range referrers {
		if !s.namesReferrer(ref.Digest) {
			return true, nil
		}
	}
	return false, nil
}

// direct returns the referrers named by repository's list for subject.
func (s referrerListSet) direct(repository string, subject digest.Digest) ([]ocispec.Descriptor, bool) {
	bySubject, ok := s.lists[repository]
	if !ok {
		return nil, false
	}
	refs, ok := bySubject[subject]
	return refs, ok
}

// count returns the number of referrers reachable from root through
// repository's lists, including referrers of those referrers and referrers of
// the manifests listed by any index on the way.
func (s referrerListSet) count(ctx context.Context, fetcher content.Fetcher, repository string, root ocispec.Descriptor) (int, error) {
	return walkReferrerSubjects(ctx, fetcher, root, func(_ context.Context, desc ocispec.Descriptor) ([]ocispec.Descriptor, error) {
		refs, ok := s.direct(repository, desc.Digest)
		if !ok {
			return nil, nil
		}
		return refs, nil
	})
}

// findPredecessors returns the referrers named by repository's lists.
// A subject with no list has no referrers in that repository.
func (s referrerListSet) findPredecessors(repository string) func(context.Context, content.ReadOnlyGraphStorage, ocispec.Descriptor) ([]ocispec.Descriptor, error) {
	return func(_ context.Context, _ content.ReadOnlyGraphStorage, desc ocispec.Descriptor) ([]ocispec.Descriptor, error) {
		refs, ok := s.direct(repository, desc.Digest)
		if !ok {
			return nil, nil
		}
		return refs, nil
	}
}

// referrers returns the direct referrers of subject in repository, filtered by
// artifactType when non-empty. A subject with no list has no referrers in that
// repository.
func (s referrerListSet) referrers(repository string, subject digest.Digest, artifactType string) []ocispec.Descriptor {
	refs, ok := s.direct(repository, subject)
	if !ok || len(refs) == 0 {
		return nil
	}
	if artifactType == "" {
		return slices.Clone(refs)
	}
	var filtered []ocispec.Descriptor
	for _, ref := range refs {
		if ref.ArtifactType == artifactType {
			filtered = append(filtered, ref)
		}
	}
	return filtered
}

// add records the direct referrers of subject in repository, and the ones its
// list no longer names.
func (s *referrerListSet) add(repository string, subject digest.Digest, refs []ocispec.Descriptor, replaced []digest.Digest) {
	if s.lists == nil {
		s.lists = make(map[string]map[digest.Digest][]ocispec.Descriptor)
	}
	bySubject, ok := s.lists[repository]
	if !ok {
		bySubject = make(map[digest.Digest][]ocispec.Descriptor)
		s.lists[repository] = bySubject
	}
	bySubject[subject] = refs
	if s.named == nil {
		s.named = make(map[digest.Digest]struct{})
	}
	for _, ref := range refs {
		s.named[ref.Digest] = struct{}{}
	}
	for _, dgst := range replaced {
		s.named[dgst] = struct{}{}
	}
}

// referrersTag returns the referrers tag schema tag for desc.
// The encoded digest is limited to 64 characters.
func referrersTag(desc ocispec.Descriptor) (string, error) {
	if err := desc.Digest.Validate(); err != nil {
		return "", fmt.Errorf("failed to build referrers tag for %s: %w", desc.Digest, err)
	}
	encoded := desc.Digest.Encoded()
	if len(encoded) > referrersTagEncodedLen {
		encoded = encoded[:referrersTagEncodedLen]
	}
	return desc.Digest.Algorithm().String() + "-" + encoded, nil
}

// splitReferrersTag splits a referrers tag into its algorithm and encoded
// digest. Tags that are not <algorithm>-<64 character encoding> are rejected
// so ordinary tags that contain a '-' are left alone.
func splitReferrersTag(tag string) (algorithm, encoded string, ok bool) {
	if len(tag) < referrersTagEncodedLen+2 || tag[len(tag)-referrersTagEncodedLen-1] != '-' {
		return "", "", false
	}
	encoded = tag[len(tag)-referrersTagEncodedLen:]
	algorithm = tag[:len(tag)-referrersTagEncodedLen-1]
	if algorithm == "" || !digestAlgorithmPattern.MatchString(algorithm) || !digestEncodedPattern.MatchString(encoded) {
		return "", "", false
	}
	return algorithm, encoded, true
}

// referrerSeen records the referrers reported for each subject while a copy is
// walking the graph. The first report is kept, so a later registry query cannot
// name a referrer the copy did not fetch.
type referrerSeen struct {
	mu       sync.Mutex
	byDigest map[digest.Digest][]ocispec.Descriptor
}

// find is a FindPredecessors callback. It lists referrers once per subject and
// returns that same slice on every later call, so the copy and the list cannot
// diverge when the registry answer changes.
func (s *referrerSeen) find(ctx context.Context, src content.ReadOnlyGraphStorage, desc ocispec.Descriptor) ([]ocispec.Descriptor, error) {
	s.mu.Lock()
	if refs, ok := s.byDigest[desc.Digest]; ok {
		s.mu.Unlock()
		return slices.Clone(refs), nil
	}
	s.mu.Unlock()

	refs, err := registry.Referrers(ctx, src, desc, "")
	if err != nil {
		return nil, err
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	if s.byDigest == nil {
		s.byDigest = make(map[digest.Digest][]ocispec.Descriptor)
	}
	// Another goroutine may have recorded this subject while we queried.
	recorded, ok := s.byDigest[desc.Digest]
	if !ok {
		recorded = cleanReferrers(refs)
		s.byDigest[desc.Digest] = recorded
	}
	return slices.Clone(recorded), nil
}

func (s *referrerSeen) direct(dgst digest.Digest) []ocispec.Descriptor {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.byDigest[dgst]
}

// writeRecordedReferrerLists writes an image index of each subject's direct
// referrers from seen and tags it repository:<algorithm>-<encoded digest>.
// A list is written only when the subject has referrers. When it has none, a
// list left by an earlier backup is cleared. tags are the tags being backed up
// from repository. The returned count is taken from the written lists.
// Manifests an index itself lists are not referrers.
func writeRecordedReferrerLists(ctx context.Context, dst oras.GraphTarget, repository string, tags []string, root ocispec.Descriptor, seen *referrerSeen) (int, error) {
	count, err := walkReferrerSubjects(ctx, dst, root, func(ctx context.Context, desc ocispec.Descriptor) ([]ocispec.Descriptor, error) {
		refs, err := recordedReferrers(ctx, dst, desc, seen.direct(desc.Digest))
		if err != nil {
			return nil, err
		}
		if len(refs) == 0 {
			return nil, clearReferrerList(ctx, dst, repository, tags, desc)
		}
		if err := putReferrerList(ctx, dst, repository, desc, refs); err != nil {
			return nil, err
		}
		return refs, nil
	})
	if err != nil {
		return 0, fmt.Errorf("failed to record referrer lists for %s: %w", repository, err)
	}
	return count, nil
}

// recordedReferrers returns the referrers of desc that a backup records in the
// list of desc: refs without the manifests desc lists when it is an index.
func recordedReferrers(ctx context.Context, fetcher content.Fetcher, desc ocispec.Descriptor, refs []ocispec.Descriptor) ([]ocispec.Descriptor, error) {
	if !descriptor.IsIndex(desc) {
		return refs, nil
	}
	children, err := indexManifests(ctx, fetcher, desc)
	if err != nil {
		return nil, err
	}
	return withoutDigests(refs, children), nil
}

// clearReferrerList replaces the list dst holds for subject in repository, if
// any, with an empty one. A list that is itself one of the tags being backed up
// is a copy of the source and is kept.
func clearReferrerList(ctx context.Context, dst oras.GraphTarget, repository string, tags []string, subject ocispec.Descriptor) error {
	tag, err := referrersTag(subject)
	if err != nil {
		return err
	}
	if slices.Contains(tags, tag) {
		return nil
	}
	list, err := dst.Resolve(ctx, repository+":"+tag)
	if err != nil {
		if errors.Is(err, errdef.ErrNotFound) {
			return nil
		}
		return fmt.Errorf("failed to resolve referrer list %s: %w", tag, err)
	}
	if list.MediaType != ocispec.MediaTypeImageIndex {
		return nil
	}
	return putReferrerList(ctx, dst, repository, subject, nil)
}

// skipReferrerListTags drops tags that use the referrers tag schema.
// A registry without the Referrers API stores each list as such a tag. Backup
// writes those lists itself, so copying the source tags would tag the same
// name twice. Only an image index tagged <algorithm>-<encoded digest> with a
// known algorithm is a list; other tags such as build-<64 hex> are kept.
func skipReferrerListTags(logger *slog.Logger, tags []string, roots []ocispec.Descriptor) ([]string, []ocispec.Descriptor) {
	keptTags := make([]string, 0, len(tags))
	keptRoots := make([]ocispec.Descriptor, 0, len(roots))
	for i, tag := range tags {
		algorithm, _, ok := splitReferrersTag(tag)
		if ok && roots[i].MediaType == ocispec.MediaTypeImageIndex && digest.Algorithm(algorithm).Available() {
			logger.Debug(fmt.Sprintf("skipping referrers tag %s", tag))
			continue
		}
		keptTags = append(keptTags, tag)
		keptRoots = append(keptRoots, roots[i])
	}
	return keptTags, keptRoots
}

// partitionReferrerLists separates referrer lists from the tags in a backup.
// An entry is a list when its tag is <algorithm>-<encoded digest>, its content
// is an image index, and the digest is that of a manifest in the backup.
// Tag-only names from backups created by earlier versions are never lists.
func partitionReferrerLists(ctx context.Context, src oras.ReadOnlyGraphTarget, refs []string, roots []ocispec.Descriptor) (keptRefs, keptTags []string, keptRoots []ocispec.Descriptor, lists referrerListSet, err error) {
	for i, ref := range refs {
		repository, tag, full, err := backupRefParts(ref)
		if err != nil {
			return nil, nil, nil, referrerListSet{}, err
		}
		subject, isList, err := referrerListSubject(ctx, src, tag, full, roots[i], roots)
		if err != nil {
			return nil, nil, nil, referrerListSet{}, fmt.Errorf("failed to read referrer list %q: %w", ref, err)
		}
		if !isList {
			keptRefs = append(keptRefs, ref)
			keptTags = append(keptTags, tag)
			keptRoots = append(keptRoots, roots[i])
			continue
		}
		index, err := fetchIndex(ctx, src, roots[i])
		if err != nil {
			return nil, nil, nil, referrerListSet{}, fmt.Errorf("failed to read referrer list %q: %w", ref, err)
		}
		lists.add(repository, subject, cleanReferrers(index.Manifests), replacedReferrers(index))
	}
	return keptRefs, keptTags, keptRoots, lists, nil
}

// backupRefParts splits a stored reference into its repository and tag.
// full is false for a tag-only name written by an earlier version.
func backupRefParts(name string) (repository, tag string, full bool, err error) {
	if isTagOnlyRefName(name) {
		tag, err = tagFromRefName(name)
		return "", tag, false, err
	}
	ref, err := properties.NewReference(name)
	if err != nil {
		return "", "", false, fmt.Errorf("invalid reference %q in the backup: %w", name, err)
	}
	if ref.Tag == "" || ref.Digest != "" {
		return "", "", false, fmt.Errorf("reference %q in the backup must have a tag and no digest: %w", name, errdef.ErrInvalidReference)
	}
	tag = ref.Tag
	ref.Tag = ""
	return ref.String(), tag, true, nil
}

// referrerListSubject reports the manifest a referrers tag names, when tag is
// a referrer list for root. Tag-only names and indexes whose digest names no
// manifest in the backup are not lists.
func referrerListSubject(ctx context.Context, src oras.ReadOnlyGraphTarget, tag string, full bool, root ocispec.Descriptor, seeds []ocispec.Descriptor) (digest.Digest, bool, error) {
	if !full || root.MediaType != ocispec.MediaTypeImageIndex {
		return "", false, nil
	}
	algorithm, encoded, ok := splitReferrersTag(tag)
	if !ok {
		return "", false, nil
	}
	if dgst, err := digest.Parse(algorithm + ":" + encoded); err == nil {
		isManifest, err := manifestInStore(ctx, src, dgst)
		if err != nil || !isManifest {
			return "", false, err
		}
		return dgst, true, nil
	}
	// A digest longer than 64 encoded characters is stored truncated, so the
	// tag does not parse as a digest. Match it against manifests in the backup.
	alg := digest.Algorithm(algorithm)
	if !alg.Available() || alg.Size()*2 <= referrersTagEncodedLen {
		return "", false, nil
	}
	return findTruncatedSubject(ctx, src, tag, seeds)
}

// manifestInStore reports whether dgst names a manifest in src.
func manifestInStore(ctx context.Context, src oras.ReadOnlyTarget, dgst digest.Digest) (bool, error) {
	desc, err := oras.Resolve(ctx, src, dgst.String(), oras.DefaultResolveOptions)
	if err != nil {
		if errors.Is(err, errdef.ErrNotFound) {
			return false, nil
		}
		return false, err
	}
	return isReferrerSubject(desc), nil
}

// findTruncatedSubject returns the manifest in seeds' graph whose referrers
// tag is tag.
func findTruncatedSubject(ctx context.Context, src oras.ReadOnlyGraphTarget, tag string, seeds []ocispec.Descriptor) (digest.Digest, bool, error) {
	seen := make(map[digest.Digest]struct{})
	queue := append([]ocispec.Descriptor(nil), seeds...)
	for len(queue) > 0 {
		desc := queue[0]
		queue = queue[1:]
		if desc.Digest == "" {
			continue
		}
		if _, ok := seen[desc.Digest]; ok {
			continue
		}
		seen[desc.Digest] = struct{}{}
		if !isReferrerSubject(desc) {
			continue
		}
		got, err := referrersTag(desc)
		if err != nil {
			return "", false, err
		}
		if got == tag {
			return desc.Digest, true, nil
		}
		refs, err := registry.Referrers(ctx, src, desc, "")
		if err != nil {
			return "", false, err
		}
		queue = append(queue, refs...)
		successors, err := content.Successors(ctx, src, desc)
		if err != nil {
			return "", false, err
		}
		queue = append(queue, successors...)
	}
	return "", false, nil
}

// walkReferrerSubjects visits root, the referrers direct reports, and the
// manifests listed by any index among them, including nested indexes, as
// findReferrers does for a copy. It returns how many distinct referrers direct
// reported.
func walkReferrerSubjects(ctx context.Context, fetcher content.Fetcher, root ocispec.Descriptor, direct func(context.Context, ocispec.Descriptor) ([]ocispec.Descriptor, error)) (int, error) {
	seenSubject := make(map[digest.Digest]struct{})
	seenReferrer := make(map[digest.Digest]struct{})
	queue := []ocispec.Descriptor{root}
	for len(queue) > 0 {
		cur := queue[0]
		queue = queue[1:]
		if cur.Digest == "" {
			continue
		}
		if _, ok := seenSubject[cur.Digest]; ok {
			continue
		}
		seenSubject[cur.Digest] = struct{}{}
		if !isReferrerSubject(cur) {
			continue
		}
		refs, err := direct(ctx, cur)
		if err != nil {
			return 0, err
		}
		for _, ref := range refs {
			seenReferrer[ref.Digest] = struct{}{}
		}
		children, err := listedManifests(ctx, fetcher, cur, root)
		if err != nil {
			return 0, err
		}
		queue = append(append(queue, refs...), children...)
	}
	return len(seenReferrer), nil
}

// putReferrerList pushes an image index of refs and tags it with the
// referrers tag of subject in repository. The referrers that the list it
// replaces named, and refs does not, are recorded as replaced.
func putReferrerList(ctx context.Context, dst oras.GraphTarget, repository string, subject ocispec.Descriptor, refs []ocispec.Descriptor) error {
	tag, err := referrersTag(subject)
	if err != nil {
		return err
	}
	reference := repository + ":" + tag
	replaced, err := referrersReplacedBy(ctx, dst, reference, refs)
	if err != nil {
		return fmt.Errorf("failed to read referrer list %s: %w", reference, err)
	}
	desc, raw, err := referrersIndex(refs, replaced)
	if err != nil {
		return err
	}
	if err := dst.Push(ctx, desc, bytes.NewReader(raw)); err != nil && !errors.Is(err, errdef.ErrAlreadyExists) {
		return fmt.Errorf("failed to push referrer list %s: %w", tag, err)
	}
	if err := dst.Tag(ctx, desc, reference); err != nil {
		return fmt.Errorf("failed to tag referrer list %s: %w", reference, err)
	}
	return nil
}

// referrersReplacedBy returns the digests of the referrers that the list tagged
// reference in dst names, or records as replaced, and refs does not name.
// Referrers that dst no longer holds are left out.
func referrersReplacedBy(ctx context.Context, dst oras.GraphTarget, reference string, refs []ocispec.Descriptor) ([]digest.Digest, error) {
	list, err := dst.Resolve(ctx, reference)
	if err != nil {
		if errors.Is(err, errdef.ErrNotFound) {
			return nil, nil
		}
		return nil, err
	}
	if list.MediaType != ocispec.MediaTypeImageIndex {
		return nil, nil
	}
	index, err := fetchIndex(ctx, dst, list)
	if err != nil {
		// Repeating the backup writes a list that is missing in the layout again.
		if errors.Is(err, errdef.ErrNotFound) {
			return nil, nil
		}
		return nil, err
	}
	replaced := replacedReferrers(index)
	for _, ref := range index.Manifests {
		replaced = append(replaced, ref.Digest)
	}
	replaced = slices.DeleteFunc(replaced, func(dgst digest.Digest) bool {
		return slices.ContainsFunc(refs, func(ref ocispec.Descriptor) bool { return ref.Digest == dgst })
	})
	slices.Sort(replaced)
	replaced = slices.Compact(replaced)
	held := replaced[:0]
	for _, dgst := range replaced {
		exists, err := digestExists(ctx, dst, dgst)
		if err != nil {
			return nil, err
		}
		if exists {
			held = append(held, dgst)
		}
	}
	return held, nil
}

// digestExists reports whether target holds the content of dgst.
func digestExists(ctx context.Context, target oras.ReadOnlyTarget, dgst digest.Digest) (bool, error) {
	desc, err := target.Resolve(ctx, dgst.String())
	if err != nil {
		if errors.Is(err, errdef.ErrNotFound) {
			return false, nil
		}
		return false, err
	}
	return target.Exists(ctx, desc)
}

// replacedReferrers returns the digests a referrer list records as replaced.
func replacedReferrers(list ocispec.Index) []digest.Digest {
	var replaced []digest.Digest
	for _, s := range strings.Split(list.Annotations[annotationReplacedReferrers], ",") {
		if dgst, err := digest.Parse(s); err == nil {
			replaced = append(replaced, dgst)
		}
	}
	return replaced
}

// referrersIndex returns an image index whose manifests are refs, annotated
// with the digests in replaced, if any.
func referrersIndex(refs []ocispec.Descriptor, replaced []digest.Digest) (ocispec.Descriptor, []byte, error) {
	if refs == nil {
		refs = []ocispec.Descriptor{}
	}
	index := ocispec.Index{
		Versioned: specs.Versioned{
			SchemaVersion: 2,
		},
		MediaType: ocispec.MediaTypeImageIndex,
		Manifests: refs,
	}
	if len(replaced) > 0 {
		digests := make([]string, len(replaced))
		for i, dgst := range replaced {
			digests[i] = dgst.String()
		}
		index.Annotations = map[string]string{annotationReplacedReferrers: strings.Join(digests, ",")}
	}
	raw, err := json.Marshal(index)
	if err != nil {
		return ocispec.Descriptor{}, nil, err
	}
	return ocispec.Descriptor{
		MediaType: index.MediaType,
		Digest:    digest.FromBytes(raw),
		Size:      int64(len(raw)),
	}, raw, nil
}

// fetchIndex fetches and decodes the index desc.
func fetchIndex(ctx context.Context, fetcher content.Fetcher, desc ocispec.Descriptor) (ocispec.Index, error) {
	raw, err := content.FetchAll(ctx, fetcher, desc)
	if err != nil {
		return ocispec.Index{}, fmt.Errorf("failed to fetch index %s: %w", desc.Digest, err)
	}
	var index ocispec.Index
	if err := json.Unmarshal(raw, &index); err != nil {
		return ocispec.Index{}, fmt.Errorf("failed to decode index %s: %w", desc.Digest, err)
	}
	return index, nil
}

// indexManifests fetches desc and returns the manifests it lists.
func indexManifests(ctx context.Context, fetcher content.Fetcher, desc ocispec.Descriptor) ([]ocispec.Descriptor, error) {
	index, err := fetchIndex(ctx, fetcher, desc)
	if err != nil {
		return nil, err
	}
	return index.Manifests, nil
}

// listedManifests returns the manifests desc lists, or none if desc is not an
// index. A sparse index may list an index that fetcher does not hold. That one
// lists none, and only an operation that has to copy it fails.
func listedManifests(ctx context.Context, fetcher content.Fetcher, desc, root ocispec.Descriptor) ([]ocispec.Descriptor, error) {
	if !descriptor.IsIndex(desc) {
		return nil, nil
	}
	manifests, err := indexManifests(ctx, fetcher, desc)
	if errors.Is(err, errdef.ErrNotFound) && desc.Digest != root.Digest {
		return nil, nil
	}
	return manifests, err
}

// cleanReferrers copies the fields a referrer list records and drops duplicates.
func cleanReferrers(refs []ocispec.Descriptor) []ocispec.Descriptor {
	if len(refs) == 0 {
		return []ocispec.Descriptor{}
	}
	cleaned := make([]ocispec.Descriptor, 0, len(refs))
	seen := make(map[digest.Digest]struct{}, len(refs))
	for _, ref := range refs {
		if _, ok := seen[ref.Digest]; ok {
			continue
		}
		seen[ref.Digest] = struct{}{}
		cleaned = append(cleaned, ocispec.Descriptor{
			MediaType:    ref.MediaType,
			Digest:       ref.Digest,
			Size:         ref.Size,
			Annotations:  ref.Annotations,
			ArtifactType: ref.ArtifactType,
			Platform:     ref.Platform,
		})
	}
	return cleaned
}

// withoutDigests returns refs whose digests are not in drop.
func withoutDigests(refs, drop []ocispec.Descriptor) []ocispec.Descriptor {
	if len(drop) == 0 {
		return refs
	}
	kept := make([]ocispec.Descriptor, 0, len(refs))
	for _, ref := range refs {
		skip := false
		for _, child := range drop {
			if child.Digest == ref.Digest {
				skip = true
				break
			}
		}
		if !skip {
			kept = append(kept, ref)
		}
	}
	return kept
}

// tagReferrers returns the referrers of root in src, including referrers of
// the manifests listed by an index, independent of which repository's list
// names them.
func tagReferrers(ctx context.Context, src oras.ReadOnlyGraphTarget, root ocispec.Descriptor, rootAbsent bool) ([]ocispec.Descriptor, error) {
	found, err := findReferrers(ctx, src, root, rootAbsent, oras.DefaultExtendedCopyGraphOptions)
	if err != nil {
		return nil, fmt.Errorf("failed to find referrers of %s: %w", root.Digest, oerrors.UnwrapCopyError(err))
	}
	return found.referrers, nil
}

// isReferrerSubject reports whether desc can be the subject of a referrer.
func isReferrerSubject(desc ocispec.Descriptor) bool {
	return descriptor.IsManifest(desc) || desc.MediaType == graph.MediaTypeArtifactManifest
}

// repositoryFromBackupRef returns the repository of a stored reference.
// A tag-only name has no repository.
func repositoryFromBackupRef(name string) (string, error) {
	repository, _, _, err := backupRefParts(name)
	return repository, err
}

// backupReferrerTarget wraps an OCI layout backup so that registry.Referrers
// reads the repository's referrer lists instead of scanning the layout by
// subject.
type backupReferrerTarget struct {
	oras.ReadOnlyGraphTarget
	repository string
	lists      referrerListSet
}

// Referrers implements registry.ReferrerLister using the backup's referrer
// lists for t.repository.
func (t *backupReferrerTarget) Referrers(_ context.Context, desc ocispec.Descriptor, artifactType string, fn func(referrers []ocispec.Descriptor) error) error {
	refs := t.lists.referrers(t.repository, desc.Digest, artifactType)
	if len(refs) == 0 {
		return nil
	}
	return fn(refs)
}

// Unwrap returns the underlying target.
func (t *backupReferrerTarget) Unwrap() oras.ReadOnlyGraphTarget {
	return t.ReadOnlyGraphTarget
}

// fullBackupRefRepository returns the repository of name when name is a full
// backup reference (<registry>/<repository>:<tag>).
func fullBackupRefRepository(name string) (string, bool) {
	repository, _, full, err := backupRefParts(name)
	if err != nil || !full {
		return "", false
	}
	return repository, true
}

// backupScopeRepository returns the repository to scope backup referrers to
// for targetOpt. A full tagged reference (<registry>/<repository>:<tag>) always
// names a repository; with --oci-layout-path, a repository-qualified digest
// reference (<registry>/<repository>[:<tag>]@<digest>) also returns the digest
// so the caller can verify that the repository's references in the layout reach
// it. Bare digests name no repository and stay unscoped.
func backupScopeRepository(targetOpt option.Target) (string, digest.Digest, bool) {
	if repo, ok := fullBackupRefRepository(targetOpt.Reference); ok {
		return repo, "", true
	}
	if targetOpt.IsOCILayout {
		return "", "", false
	}
	if _, _, ok := option.SplitNameDigest(targetOpt.Reference); !ok {
		return "", "", false
	}
	ref, err := properties.NewReference(targetOpt.Reference)
	if err != nil || ref.Registry == "" || ref.Repository == "" || ref.Digest == "" {
		return "", "", false
	}
	dgst, err := digest.Parse(ref.Digest)
	if err != nil {
		return "", "", false
	}
	return ref.Registry + "/" + ref.Repository, dgst, true
}

// repositoryReachesDigest reports whether any reference stored for repository
// in the backup reaches targetDigest through its root, index manifests, or
// recorded referrer lists.
func repositoryReachesDigest(ctx context.Context, fetcher content.Fetcher, repository string, targetDigest digest.Digest, keptRefs []string, keptRoots []ocispec.Descriptor, lists referrerListSet) (bool, error) {
	var queue []ocispec.Descriptor
	for i, ref := range keptRefs {
		if repo, ok := fullBackupRefRepository(ref); ok && repo == repository {
			queue = append(queue, keptRoots[i])
		}
	}
	if bySubject, ok := lists.lists[repository]; ok {
		if _, ok := bySubject[targetDigest]; ok {
			return true, nil
		}
		for _, refs := range bySubject {
			queue = append(queue, refs...)
		}
	}
	seen := make(map[digest.Digest]struct{}, len(queue))
	for len(queue) > 0 {
		if err := ctx.Err(); err != nil {
			return false, err
		}
		cur := queue[0]
		queue = queue[1:]
		if cur.Digest == "" {
			continue
		}
		if cur.Digest == targetDigest {
			return true, nil
		}
		if _, ok := seen[cur.Digest]; ok {
			continue
		}
		seen[cur.Digest] = struct{}{}
		if refs, ok := lists.direct(repository, cur.Digest); ok {
			queue = append(queue, refs...)
		}
		children, err := listedManifests(ctx, fetcher, cur, ocispec.Descriptor{})
		if err != nil {
			return false, err
		}
		queue = append(queue, children...)
	}
	return false, nil
}

// scopeBackupReferrers wraps target so that registry.Referrers uses the
// per-repository referrer lists when targetOpt names a repository in an OCI
// layout that holds at least one referrer list (as written by
// `oras backup --include-referrers`). For digest references, scoping applies
// only when that repository's references in the layout reach the digest.
// Tag-only names in the layout are ignored when looking for lists. Plain OCI
// layouts (including those with full references), layouts with no referrer
// lists, tag-only backups from earlier versions, bare digest lookups, and
// remote targets are returned unchanged. When the wrapped layout holds
// referrers of the target subject that no list names, a warning is logged.
func scopeBackupReferrers(ctx context.Context, logger *slog.Logger, target oras.ReadOnlyGraphTarget, targetOpt option.Target, targetPlatform *ocispec.Platform, allowAbsentSubject bool) (oras.ReadOnlyGraphTarget, error) {
	if targetOpt.Type != option.TargetTypeOCILayout {
		return target, nil
	}
	repository, dgst, ok := backupScopeRepository(targetOpt)
	if !ok {
		return target, nil
	}
	if _, ok := target.(registry.TagLister); !ok {
		return target, nil
	}
	refs, roots, err := resolveTags(ctx, target, nil)
	if err != nil {
		return nil, err
	}
	if len(refs) == 0 {
		return target, nil
	}
	// Only full references can name a referrer list. Tag-only names, such as
	// those written by `oras tag` or `oras cp --to-oci-layout` after the
	// backup, must not turn off the scoping for every repository.
	fullRefs := make([]string, 0, len(refs))
	fullRoots := make([]ocispec.Descriptor, 0, len(roots))
	for i, ref := range refs {
		if _, ok := fullBackupRefRepository(ref); ok {
			fullRefs = append(fullRefs, ref)
			fullRoots = append(fullRoots, roots[i])
		}
	}
	keptRefs, _, keptRoots, lists, err := partitionReferrerLists(ctx, target, fullRefs, fullRoots)
	if err != nil {
		return nil, err
	}
	if len(lists.lists) == 0 {
		return target, nil
	}
	if dgst != "" {
		reached, err := repositoryReachesDigest(ctx, target, repository, dgst, keptRefs, keptRoots, lists)
		if err != nil {
			return nil, err
		}
		if !reached {
			return target, nil
		}
	}
	if err := warnUnnamedBackupReferrers(ctx, logger, target, lists, targetOpt, targetPlatform, allowAbsentSubject); err != nil {
		return nil, err
	}
	return &backupReferrerTarget{
		ReadOnlyGraphTarget: target,
		repository:          repository,
		lists:               lists,
	}, nil
}

// warnUnnamedBackupReferrers warns when target holds referrers of targetOpt
// that no referrer list names, such as referrers attached after backup. When
// allowAbsentSubject is true, an absent subject referenced by digest is checked
// as well.
func warnUnnamedBackupReferrers(ctx context.Context, logger *slog.Logger, target oras.ReadOnlyGraphTarget, lists referrerListSet, targetOpt option.Target, targetPlatform *ocispec.Platform, allowAbsentSubject bool) error {
	resolveOpts := oras.DefaultResolveOptions
	resolveOpts.TargetPlatform = targetPlatform
	root, err := oras.Resolve(ctx, target, targetOpt.Reference, resolveOpts)
	rootAbsent := false
	if err != nil {
		if !errors.Is(err, errdef.ErrNotFound) {
			return err
		}
		if !allowAbsentSubject {
			return nil
		}
		var absentErr error
		root, _, absentErr = findAbsentSubject(ctx, target, absentSubjectReference(targetOpt), resolveOpts, err, 0)
		if absentErr != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			return nil
		}
		rootAbsent = true
	}
	unnamed, err := lists.hasUnnamedReferrersOf(ctx, target, root, rootAbsent)
	if err != nil {
		return err
	}
	if unnamed {
		logger.Warn(fmt.Sprintf("skipping referrers of %s: %s", targetOpt.Reference, unnamedReferrersWarning))
	}
	return nil
}
