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
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"

	"github.com/opencontainers/go-digest"
	ocispec "github.com/opencontainers/image-spec/specs-go/v1"
	"github.com/oras-project/oras-go/v3"
	"github.com/oras-project/oras-go/v3/content"
	"github.com/oras-project/oras-go/v3/registry"
)

// A referrer walk stops at these limits. A registry can report a cycle or a
// very large set, and either limit ends the walk as unable to check rather
// than as a pass.
const (
	defaultMaxReferrerDepth = 16
	defaultMaxReferrerCount = 4096
)

// referrerLister lists the referrers of one manifest. ListingFailures reports
// problems that make the listing incomplete, such as a layout manifest that
// could not be read. A non-nil error from either method stops the check.
type referrerLister interface {
	ListReferrers(ctx context.Context, desc ocispec.Descriptor) ([]ocispec.Descriptor, error)
	ListingFailures(ctx context.Context) ([]checkFinding, error)
}

// referrerCheck is how one check looks up referrers. Zero limits use the defaults.
type referrerCheck struct {
	lister   referrerLister
	maxDepth int
	maxCount int
}

func (r *referrerCheck) depth() int {
	if r.maxDepth > 0 {
		return r.maxDepth
	}
	return defaultMaxReferrerDepth
}

func (r *referrerCheck) count() int {
	if r.maxCount > 0 {
		return r.maxCount
	}
	return defaultMaxReferrerCount
}

// registryReferrerLister lists referrers from a registry. --distribution-spec
// is applied when the repository is opened, and registry.Referrers follows it.
type registryReferrerLister struct {
	src content.ReadOnlyGraphStorage
}

func (l registryReferrerLister) ListReferrers(ctx context.Context, desc ocispec.Descriptor) ([]ocispec.Descriptor, error) {
	return registry.Referrers(ctx, l.src, desc, "")
}

func (l registryReferrerLister) ListingFailures(context.Context) ([]checkFinding, error) {
	return []checkFinding{}, nil
}

// layoutReferrerLister finds referrers by reading the manifests named in
// index.json. oci.NewStorageFromFS has no predecessor lookup, and a manifest
// that cannot be read is reported because it might have been a referrer.
type layoutReferrerLister struct {
	src *checkLayout

	once      sync.Once
	bySubject map[digest.Digest][]ocispec.Descriptor
	failures  []checkFinding
	err       error
}

func newLayoutReferrerLister(src *checkLayout) *layoutReferrerLister {
	return &layoutReferrerLister{src: src}
}

func newReferrerLister(src oras.ReadOnlyTarget, layout *checkLayout) (referrerLister, error) {
	if layout != nil {
		return newLayoutReferrerLister(layout), nil
	}
	store, ok := src.(content.ReadOnlyGraphStorage)
	if !ok {
		return nil, errors.New("--include-referrers cannot list referrers for this target")
	}
	return registryReferrerLister{src: store}, nil
}

func (l *layoutReferrerLister) prepare(ctx context.Context) error {
	l.once.Do(func() { l.load(ctx) })
	return l.err
}

func (l *layoutReferrerLister) load(ctx context.Context) {
	l.bySubject = make(map[digest.Digest][]ocispec.Descriptor)
	seen := make(map[digest.Digest]bool)
	for _, desc := range l.src.manifests {
		if err := ctx.Err(); err != nil {
			l.err = err
			return
		}
		if desc.Digest == "" || seen[desc.Digest] || !isCheckManifest(desc.MediaType) {
			continue
		}
		seen[desc.Digest] = true
		if desc.Size > maxCheckManifestSize {
			l.failures = append(l.failures, checkFinding{
				desc:  desc,
				class: classUnchecked,
				err:   fmt.Errorf("a manifest of %d bytes is larger than the limit of %d bytes, so it was not read", desc.Size, maxCheckManifestSize),
			})
			continue
		}
		body, err := content.FetchAll(ctx, l.src, desc)
		if err != nil {
			if ctx.Err() != nil {
				l.err = ctx.Err()
				return
			}
			// The manifest may be unrelated to the artifact, so a read error is
			// not reported as missing or corrupt content of this artifact.
			l.failures = append(l.failures, checkFinding{desc: desc, class: classUnchecked, err: err})
			continue
		}
		subject, err := manifestSubject(body)
		if err != nil {
			l.failures = append(l.failures, checkFinding{
				desc:  desc,
				class: classInvalid,
				err:   fmt.Errorf("%w: %s is not a manifest: %w", errCheckInvalid, desc.Digest, err),
			})
			continue
		}
		if subject == nil || subject.Digest == "" {
			continue
		}
		l.bySubject[subject.Digest] = append(l.bySubject[subject.Digest], desc)
	}
}

func (l *layoutReferrerLister) ListReferrers(ctx context.Context, desc ocispec.Descriptor) ([]ocispec.Descriptor, error) {
	if err := l.prepare(ctx); err != nil {
		return nil, err
	}
	return l.bySubject[desc.Digest], nil
}

func (l *layoutReferrerLister) ListingFailures(ctx context.Context) ([]checkFinding, error) {
	if err := l.prepare(ctx); err != nil {
		return nil, err
	}
	return l.failures, nil
}

// referrerNode is one manifest whose referrers are still to be listed.
// depth is the number of referrer hops from the artifact. A child of an
// index keeps that index's depth.
type referrerNode struct {
	desc  ocispec.Descriptor
	depth int
}

// checkReferrers lists referrers and checks each confirmed one. seen is the
// set of digests the artifact walk already verified; referrer nodes are added
// to it. A listing error is recorded per node and the walk continues.
func (s *checkSession) checkReferrers(ctx context.Context, c *checker, root ocispec.Descriptor, seen map[digest.Digest]bool) (count int, failures, warnings []checkFinding, err error) {
	if err := ctx.Err(); err != nil {
		return 0, nil, nil, err
	}
	listing, err := s.referrers.lister.ListingFailures(ctx)
	if err != nil {
		return 0, nil, nil, err
	}
	failures = append(failures, listing...)

	depthLimit := s.referrers.depth()
	countLimit := s.referrers.count()
	visited := map[digest.Digest]bool{root.Digest: true}
	queue := []referrerNode{{desc: root, depth: 0}}

	var found []ocispec.Descriptor
	// considered counts every listed referrer that was accepted for a fetch,
	// including ones whose subject does not match. The list is untrusted, so
	// the count stops the walk before the next fetch.
	considered := 0
	limited := false
	for len(queue) > 0 && !limited {
		job := queue[0]
		queue = queue[1:]
		if err := ctx.Err(); err != nil {
			return len(found), failures, nil, err
		}
		// An index that cannot be read hides the referrers of its children, and
		// its own children can be reported as its referrers. Do not use the list.
		children, childErr := indexChildren(ctx, s.src, job.desc)
		if childErr != nil {
			if ctx.Err() != nil {
				return len(found), failures, nil, ctx.Err()
			}
			failures = append(failures, referrerIndexFinding(job.desc, childErr))
			continue
		}
		// Children of an index are not its referrers, but they can have referrers
		// of their own. Expand every index: one nested in the artifact, and one
		// that is itself a referrer. Depth counts referrer hops, so a child
		// keeps the index's depth.
		for _, child := range children {
			if !isCheckManifest(child.MediaType) || child.Digest == "" || visited[child.Digest] {
				continue
			}
			visited[child.Digest] = true
			queue = append(queue, referrerNode{desc: child, depth: job.depth})
		}
		refs, listErr := s.referrers.lister.ListReferrers(ctx, job.desc)
		if listErr != nil {
			if ctx.Err() != nil {
				return len(found), failures, nil, ctx.Err()
			}
			failures = append(failures, referrerListFinding(job.desc, listErr))
			continue
		}
		for _, ref := range dropPhantomReferrers(refs, children) {
			if ref.Digest == "" || visited[ref.Digest] {
				continue
			}
			// One referrer past either limit is enough to know the walk is incomplete.
			if job.depth+1 > depthLimit || considered >= countLimit {
				limited = true
				break
			}
			considered++
			visited[ref.Digest] = true
			finding, ok := confirmReferrer(ctx, s.src, c, ref, job.desc)
			if !ok {
				if ctx.Err() != nil {
					return len(found), failures, nil, ctx.Err()
				}
				failures = append(failures, finding)
				continue
			}
			found = append(found, ref)
			queue = append(queue, referrerNode{desc: ref, depth: job.depth + 1})
		}
	}
	if limited {
		failures = append(failures, referrerLimitFinding(depthLimit, countLimit))
	}

	for _, ref := range found {
		c.mu.Lock()
		c.byOther[ref.Digest] = true
		c.mu.Unlock()
		_, refFailures, refWarnings, refSeen, walkErr := s.walk(ctx, c, ref)
		if walkErr != nil {
			return len(found), append(failures, refFailures...), append(warnings, refWarnings...), walkErr
		}
		failures = append(failures, refFailures...)
		warnings = append(warnings, refWarnings...)
		for d := range refSeen {
			seen[d] = true
			c.skipSubjects[d] = true
		}
		for _, f := range refFailures {
			if f.desc.Digest != "" {
				c.skipSubjects[f.desc.Digest] = true
			}
		}
	}
	return len(found), failures, warnings, nil
}

func referrerListFinding(desc ocispec.Descriptor, err error) checkFinding {
	return checkFinding{
		path:  "referrers",
		class: classUnchecked,
		err:   fmt.Errorf("failed to list referrers of %s: %w", desc.Digest, err),
	}
}

func referrerLimitFinding(depth, count int) checkFinding {
	return checkFinding{
		path:  "referrers",
		class: classUnchecked,
		err:   fmt.Errorf("stopped at the limit of depth %d or %d referrers, so this check cannot show that every referrer was checked", depth, count),
	}
}

func referrerIndexFinding(desc ocispec.Descriptor, err error) checkFinding {
	return checkFinding{
		desc:  desc,
		class: classUnchecked,
		err:   fmt.Errorf("failed to read index %s, so its referrers cannot be listed: %w", desc.Digest, err),
	}
}

// platformReferrerGap reports referrers and attestations of a multi-platform
// index that --platform replaced with one manifest. A note does not fail the
// check. A failure to read or list the index does, because the check cannot
// show what it left out.
func (s *checkSession) platformReferrerGap(ctx context.Context, index ocispec.Descriptor) (note string, finding *checkFinding, err error) {
	if err := ctx.Err(); err != nil {
		return "", nil, err
	}
	refs, listErr := s.referrers.lister.ListReferrers(ctx, index)
	if listErr != nil {
		if ctx.Err() != nil {
			return "", nil, ctx.Err()
		}
		f := referrerListFinding(index, listErr)
		return "", &f, nil
	}
	children, childErr := indexChildren(ctx, s.src, index)
	if childErr != nil {
		if ctx.Err() != nil {
			return "", nil, ctx.Err()
		}
		f := referrerIndexFinding(index, childErr)
		return "", &f, nil
	}
	n := 0
	for _, ref := range dropPhantomReferrers(refs, children) {
		if ref.Digest != "" {
			n++
		}
	}
	attestations := countAttestationManifests(ocispec.Index{Manifests: children})
	if n == 0 && attestations == 0 {
		return "", nil, nil
	}
	var parts []string
	if n == 1 {
		parts = append(parts, "1 referrer")
	} else if n > 1 {
		parts = append(parts, fmt.Sprintf("%d referrers", n))
	}
	if attestations == 1 {
		parts = append(parts, "1 attestation manifest")
	} else if attestations > 1 {
		parts = append(parts, fmt.Sprintf("%d attestation manifests", attestations))
	}
	verb := "are"
	if n+attestations == 1 {
		verb = "is"
	}
	return strings.Join(parts, " and ") + " of the multi-platform index " + verb + " not checked with --platform", nil, nil
}

// indexChildren returns the manifests of an index. A node that is not an index
// has none. An error means the index could not be read, so referrers that
// depend on that list must not be treated as checked.
func indexChildren(ctx context.Context, fetcher content.Fetcher, desc ocispec.Descriptor) ([]ocispec.Descriptor, error) {
	if !isCheckIndex(desc.MediaType) {
		return []ocispec.Descriptor{}, nil
	}
	if desc.Size > maxCheckManifestSize {
		return nil, fmt.Errorf("a manifest of %d bytes is larger than the limit of %d bytes, so it was not read", desc.Size, maxCheckManifestSize)
	}
	body, err := content.FetchAll(ctx, fetcher, desc)
	if err != nil {
		return nil, err
	}
	var index ocispec.Index
	if err := json.Unmarshal(body, &index); err != nil {
		return nil, err
	}
	return index.Manifests, nil
}

// dropPhantomReferrers removes an index's own children from its referrer list.
// A registry without the Referrers API can answer the referrers tag with the
// index itself and report those children as referrers. A child cannot be a
// real referrer of its parent.
func dropPhantomReferrers(referrers, children []ocispec.Descriptor) []ocispec.Descriptor {
	if len(children) == 0 || len(referrers) == 0 {
		return referrers
	}
	child := make(map[digest.Digest]bool, len(children))
	for _, desc := range children {
		if desc.Digest != "" {
			child[desc.Digest] = true
		}
	}
	kept := make([]ocispec.Descriptor, 0, len(referrers))
	for _, desc := range referrers {
		if child[desc.Digest] {
			continue
		}
		kept = append(kept, desc)
	}
	return kept
}

// confirmReferrer reads a listed referrer and reports whether its subject names
// the manifest it was listed for. The list from a registry is not trusted.
func confirmReferrer(ctx context.Context, fetcher content.Fetcher, c *checker, referrer, listedFor ocispec.Descriptor) (checkFinding, bool) {
	if referrer.Size > maxCheckManifestSize {
		return checkFinding{
			desc:  referrer,
			class: classUnchecked,
			err:   fmt.Errorf("a referrer manifest of %d bytes is larger than the limit of %d bytes, so it was not read", referrer.Size, maxCheckManifestSize),
		}, false
	}
	body, err := content.FetchAll(ctx, fetcher, referrer)
	if err != nil {
		return checkFinding{desc: referrer, class: c.classify(err), err: err}, false
	}
	subject, err := manifestSubject(body)
	if err != nil {
		return checkFinding{
			desc:  referrer,
			class: classInvalid,
			err:   fmt.Errorf("%w: the referrer is not a manifest: %w", errCheckInvalid, err),
		}, false
	}
	if !subjectNames(subject, listedFor) {
		got := "nothing"
		if subject != nil && subject.Digest != "" {
			got = subject.Digest.String()
		}
		return checkFinding{
			desc:  referrer,
			class: classInvalid,
			err:   fmt.Errorf("%w: subject is %s, not %s", errCheckInvalid, got, listedFor.Digest),
		}, false
	}
	return checkFinding{}, true
}

// subjectNames reports whether subject is the descriptor the referrer was
// listed for. Digest identifies the node. Size and media type are compared
// when both sides carry them.
func subjectNames(subject *ocispec.Descriptor, node ocispec.Descriptor) bool {
	if subject == nil || subject.Digest != node.Digest {
		return false
	}
	if node.Size != 0 && subject.Size != 0 && subject.Size != node.Size {
		return false
	}
	if node.MediaType != "" && subject.MediaType != "" && subject.MediaType != node.MediaType {
		return false
	}
	return true
}

func manifestSubject(body []byte) (*ocispec.Descriptor, error) {
	var doc struct {
		Subject *ocispec.Descriptor `json:"subject"`
	}
	if err := json.Unmarshal(body, &doc); err != nil {
		return nil, err
	}
	return doc.Subject, nil
}

// checkedSubjects is the set of nodes a later referrer walk must not follow
// when they appear as a subject.
func checkedSubjects(root digest.Digest, seen map[digest.Digest]bool, groups ...[]checkFinding) map[digest.Digest]bool {
	skip := map[digest.Digest]bool{root: true}
	for d := range seen {
		skip[d] = true
	}
	for _, group := range groups {
		for _, finding := range group {
			if finding.desc.Digest != "" {
				skip[finding.desc.Digest] = true
			}
		}
	}
	return skip
}

// mergeFindings appends extra to base, keeping the first finding for a digest.
// A digest that fails is taken out of seen, so it is not also counted as verified.
func mergeFindings(seen map[digest.Digest]bool, base, extra []checkFinding) []checkFinding {
	have := make(map[digest.Digest]bool, len(base))
	for _, finding := range base {
		if finding.desc.Digest != "" {
			have[finding.desc.Digest] = true
		}
	}
	for _, finding := range extra {
		if finding.desc.Digest != "" {
			if have[finding.desc.Digest] {
				continue
			}
			have[finding.desc.Digest] = true
			delete(seen, finding.desc.Digest)
		}
		base = append(base, finding)
	}
	return base
}

// mergeWarnings appends warnings, keeping the first one for each digest.
func mergeWarnings(base, extra []checkFinding) []checkFinding {
	have := make(map[digest.Digest]bool, len(base))
	for _, finding := range base {
		if finding.desc.Digest != "" {
			have[finding.desc.Digest] = true
		}
	}
	for _, finding := range extra {
		if finding.desc.Digest != "" {
			if have[finding.desc.Digest] {
				continue
			}
			have[finding.desc.Digest] = true
		}
		base = append(base, finding)
	}
	return base
}
