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
	"archive/tar"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"sync"

	"github.com/opencontainers/go-digest"
	ocispec "github.com/opencontainers/image-spec/specs-go/v1"
	"github.com/oras-project/oras-go/v3"
	"github.com/oras-project/oras-go/v3/content"
	"github.com/oras-project/oras-go/v3/content/oci"
	"github.com/oras-project/oras-go/v3/errdef"
	"github.com/oras-project/oras-go/v3/registry/remote/properties"
	"github.com/spf13/cobra"
	"oras.land/oras/cmd/oras/internal/argument"
	"oras.land/oras/cmd/oras/internal/command"
	"oras.land/oras/cmd/oras/internal/display"
	"oras.land/oras/cmd/oras/internal/display/metadata"
	"oras.land/oras/cmd/oras/internal/display/metadata/model"
	"oras.land/oras/cmd/oras/internal/display/status"
	"oras.land/oras/cmd/oras/internal/display/status/track"
	oerrors "oras.land/oras/cmd/oras/internal/errors"
	"oras.land/oras/cmd/oras/internal/fileref"
	"oras.land/oras/cmd/oras/internal/option"
	"oras.land/oras/internal/docker"
	"oras.land/oras/internal/graph"
	"oras.land/oras/internal/progress"
)

// defaultCheckConcurrency is the number of blobs checked at the same time
// when --concurrency is not set to a positive value. It matches the default
// used by oras-go's VerifyGraph.
const defaultCheckConcurrency = 8

type checkOptions struct {
	option.Common
	option.Platform
	option.Target
	option.Format
	option.Terminal

	concurrency      int
	includeReferrers bool
	// extraTags are the tags after the first in a comma-separated reference.
	// A reference passed with --oci-layout-path is never split.
	extraTags []string
}

func checkCmd() *cobra.Command {
	var opts checkOptions

	cmd := &cobra.Command{
		Use:   "check [flags] [<name>[:<tag>[,<tag>...]|@<digest>]]",
		Short: "[Experimental] Verify that an artifact or OCI image layout is complete and intact",
		Long: fmt.Sprintf(`[Experimental] Verify that an artifact or OCI image layout is complete and intact

The check reads the manifest, config and every layer of the artifact, in a
registry or an OCI image layout, and proves that each one is present and
matches its digest and size. Every byte is downloaded or read. When an OCI
image layout is given without a tag or digest, the whole layout is checked, as
a directory or a tar archive. The check continues after a failure and reports
every problem it finds, and the command exits with a non-zero status if any
check fails.

Several tags of one repository or layout can be given, separated by commas.
Tags that resolve to the same manifest are checked once. A blob they share is
read once, and a missing, corrupt or invalid blob is reported for each tag
that uses it. A digest cannot be combined with other references. A name given
with --oci-layout-path is one reference, even when it contains a comma.

With --include-referrers, the artifact is checked first and then each referrer
is checked. Referrers of manifests nested in an index are included, whether
the index is the artifact, nested inside it, or itself a referrer, as are
referrers of referrers. The subject of each referrer must name the manifest
it was listed for. Referrers that cannot be listed are reported as unable to
check. The walk stops at %d levels or %d referrers, and that limit is reported as unable to
check rather than as a pass. --distribution-spec selects how a registry lists
referrers, as it does for cp and backup. The flag needs an artifact reference,
so a whole layout is still checked without it. With --platform, the check
follows the manifest for that platform. Referrers of the multi-platform index
and attestations inside it are left out, and the result says so when any are
left out.

The check only proves that content matches its digests. It does not detect that
a tag was moved to other content, and it does not prove who published the
content. A blob that a registry cut short may be reported as unable to check
rather than as corrupt. A backup made without its referrers still passes,
because a layout can only show the referrers it holds.

Example - Check an artifact in a registry:
  oras check localhost:5000/hello-world:v1

Example - Check several tags:
  oras check localhost:5000/hello-world:v1,v2,v3
  oras check --oci-layout ./layout-dir:v1,v2

Example - Check an artifact by digest:
  oras check localhost:5000/hello-world@sha256:0a4d6bd4e0a1a3a5a0f1e5c0b0c4e3d2a9b8c7d6e5f4a3b2c1d0e9f8a7b6c5d4

Example - Check an artifact in an OCI image layout:
  oras check --oci-layout ./layout-dir:v1

Example - Check an artifact and its referrers:
  oras check --include-referrers localhost:5000/hello-world:v1

Example - Check referrers using the Referrers Tag Schema:
  oras check --include-referrers --distribution-spec v1.1-referrers-tag localhost:5000/hello-world:v1

Example - Check a whole OCI image layout directory or tar archive:
  oras check --oci-layout ./layout-dir
  oras check --oci-layout ./layout.tar
  oras check --oci-layout-path ./layout-dir

Example - Check the image for one platform of a multi-platform artifact:
  oras check --platform linux/arm64 localhost:5000/hello-world:v1

Example - [Experimental] Check an artifact and print the result in JSON:
  oras check --format json localhost:5000/hello-world:v1

Example - [Experimental] Check an artifact and print whether it passed, using the given Go template:
  oras check --format go-template --template "{{.ok}}" localhost:5000/hello-world:v1
`, defaultMaxReferrerDepth, defaultMaxReferrerCount),
		Args: func(cmd *cobra.Command, args []string) error {
			if opts.Path != "" {
				return oerrors.CheckArgs(argument.AtMost(1), "the artifact reference to check")(cmd, args)
			}
			return oerrors.CheckArgs(argument.Exactly(1), "the artifact reference to check")(cmd, args)
		},
		PreRunE: func(cmd *cobra.Command, args []string) error {
			if len(args) > 0 {
				base, extras, err := splitCheckReference(args[0], opts.IsOCILayout, opts.Path != "")
				if err != nil {
					return err
				}
				opts.RawReference = base
				opts.extraTags = extras
			}
			if err := option.Parse(cmd, &opts); err != nil {
				return err
			}
			opts.DisableTTY(opts.Debug, false)
			return nil
		},
		RunE: func(cmd *cobra.Command, _ []string) error {
			opts.Printer.Verbose = true // most nodes have no title, and PrintStatus hides them otherwise
			return runCheck(cmd, &opts)
		},
	}

	cmd.Flags().IntVarP(&opts.concurrency, "concurrency", "", defaultCheckConcurrency, "number of blobs checked at the same time; 0 or less uses the default")
	cmd.Flags().BoolVar(&opts.includeReferrers, "include-referrers", false, "check the artifact together with its referrers (e.g., attestations, SBOMs)")
	opts.EnableDistributionSpecFlag()
	opts.SetTypes(option.FormatTypeText, option.FormatTypeJSON, option.FormatTypeGoTemplate)
	option.ApplyFlags(&opts, cmd.Flags())
	return oerrors.Command(cmd, &opts.Target)
}

func runCheck(cmd *cobra.Command, opts *checkOptions) error {
	ctx, logger := command.GetLogger(cmd, &opts.Common)
	handler, err := display.NewCheckHandler(opts.Printer, opts.Format)
	if err != nil {
		return err
	}
	out := checkOutput{handler: handler, tty: opts.TTY}
	if opts.Format.Type == option.FormatTypeText.Name && opts.TTY == nil {
		out.status = opts.Printer.PrintStatus
	}
	isLayout := opts.Target.Type == option.TargetTypeOCILayout
	if isLayout && opts.Reference == "" && (!opts.IsOCILayout || opts.Path == opts.RawReference) {
		if opts.includeReferrers {
			return errors.New("--include-referrers needs an artifact reference")
		}
		if opts.Platform.Platform != nil {
			return errors.New("--platform cannot be used when checking a whole OCI image layout")
		}
		return doCheckWholeLayout(ctx, opts.Path, opts.concurrency, out)
	}
	if err := opts.EnsureReferenceNotEmpty(cmd, true); err != nil {
		return err
	}

	var src oras.ReadOnlyTarget
	var layout *checkLayout
	if isLayout {
		var err error
		layout, err = newCheckLayout(opts.Path)
		if err != nil {
			return fmt.Errorf("invalid argument %q: %w", opts.RawReference, err)
		}
		src = layout
	} else {
		repo, err := opts.NewReadonlyTarget(ctx, opts.Common, logger)
		if err != nil {
			return err
		}
		src = repo
	}

	var referrers *referrerCheck
	if opts.includeReferrers {
		lister, err := newReferrerLister(src, layout)
		if err != nil {
			return err
		}
		referrers = &referrerCheck{lister: lister}
	}

	resolveOpts := oras.DefaultResolveOptions
	resolveOpts.TargetPlatform = opts.Platform.Platform
	references := append([]string{opts.Reference}, opts.extraTags...)
	return runCheckSession(ctx, src, opts.Path, references, resolveOpts, isLayout, opts.concurrency, out, referrers)
}

// checkOutput is where a check reports each node and its result.
type checkOutput struct {
	// status prints the status of each node as it is checked; nil prints none.
	status  func(desc ocispec.Descriptor, status string) error
	handler metadata.CheckHandler
	// tty is the progress display. Nil keeps the text status lines.
	tty *os.File
}

// checkClass is the kind of problem found in a node.
type checkClass int

// The classes are ordered by how the summary lists them.
const (
	classMissing checkClass = iota
	classCorrupt
	classInvalid
	classUnchecked
)

// modelName is the class as the formatted output names it.
func (c checkClass) modelName() string {
	switch c {
	case classMissing:
		return model.CheckClassMissing
	case classCorrupt:
		return model.CheckClassCorrupt
	case classInvalid:
		return model.CheckClassInvalid
	default:
		return model.CheckClassUnableToCheck
	}
}

func (c checkClass) String() string {
	switch c {
	case classMissing:
		return "Missing"
	case classCorrupt:
		return "Corrupt"
	case classInvalid:
		return "Invalid"
	default:
		return "Unable to check"
	}
}

// errCheckInvalid marks content that is present but not a valid artifact node.
var errCheckInvalid = errors.New("invalid content")

// checkFinding is one failed node or layout problem and the reason.
type checkFinding struct {
	desc  ocispec.Descriptor
	path  string
	class checkClass
	err   error
}

// checker holds the state shared by the concurrent callbacks of one check.
type checker struct {
	root     ocispec.Descriptor
	isLayout bool
	out      checkOutput
	// repository and reference name the artifact that was asked for; layoutPath
	// is set instead when a whole layout is checked.
	repository string
	reference  string
	layoutPath string

	mu sync.Mutex
	// bySubject and byOther record how each digest was reached: through a
	// subject edge, or through any other edge. They are written when the
	// parent is read, which always happens before the child is checked.
	bySubject map[digest.Digest]bool
	byOther   map[digest.Digest]bool
	// progress tracks node fetches when a terminal is attached.
	progress *track.Fetcher
	// foreign holds the digests of foreign layers, which oras-go drops from
	// the walk.
	foreign map[digest.Digest]bool
	// required are artifacts the user asked for. A missing one is a failure
	// even when a referrer reaches it only by its subject. Nil during the
	// artifact's own walk, which already treats its root as required.
	required map[digest.Digest]bool
	// skipSubjects are nodes that have already been checked. A subject edge
	// back to one of them is not walked again.
	skipSubjects map[digest.Digest]bool
}

// descKey identifies a node by the digest and size a manifest claims for it.
// The same digest with a different size is checked on its own.
type descKey struct {
	digest digest.Digest
	size   int64
}

func keyOf(desc ocispec.Descriptor) descKey {
	return descKey{digest: desc.Digest, size: desc.Size}
}

// resolvedRef is one artifact to check, or one tag that did not resolve.
// Tags that resolve to the same manifest share one resolvedRef.
type resolvedRef struct {
	desc ocispec.Descriptor
	tags []string
	// ref and err are set when the tag did not resolve.
	ref string
	err error
	// index is the multi-platform index that --platform replaced, when
	// --include-referrers is set. Its referrers are not part of the walk.
	index *ocispec.Descriptor
}

// artifactReport is the outcome of checking one artifact.
type artifactReport struct {
	root       ocispec.Descriptor
	tags       []string
	resolveRef string
	resolveErr error
	verified   int
	skipped    int
	failures   []checkFinding
	warnings   []checkFinding
	// referrers is set when --include-referrers was requested. It counts the
	// referrer manifests that were confirmed, not the nodes inside them.
	referrers *int
	// notes are remarks that do not fail the check, such as index referrers
	// left out by --platform.
	notes []string
	// finished is false when the walk stopped before this artifact was done.
	finished bool
}

// checkSession is the state shared by every tag of one check.
type checkSession struct {
	src         oras.ReadOnlyTarget
	repository  string
	isLayout    bool
	concurrency int
	out         checkOutput
	resolveOpts oras.ResolveOptions
	progress    *track.Fetcher

	mu          sync.Mutex
	verifiedSet *oras.VerifiedSet
	// remembered holds missing, corrupt and invalid nodes. A node that could
	// not be checked is left out, so a later tag can try it again.
	remembered map[descKey]checkFinding
	printed    map[digest.Digest]bool
	// referrers is set when --include-referrers was requested.
	referrers *referrerCheck
	// requested are the artifacts the user asked for, by manifest digest.
	requested map[digest.Digest]bool
}

func doCheck(ctx context.Context, src oras.ReadOnlyTarget, references []string, resolveOpts oras.ResolveOptions, isLayout bool, concurrency int, out checkOutput) error {
	return runCheckSession(ctx, src, "example", references, resolveOpts, isLayout, concurrency, out, nil)
}

func runCheckSession(ctx context.Context, src oras.ReadOnlyTarget, repository string, references []string, resolveOpts oras.ResolveOptions, isLayout bool, concurrency int, out checkOutput, referrers *referrerCheck) error {
	if concurrency <= 0 {
		concurrency = defaultCheckConcurrency
	}
	var fetcher *track.Fetcher
	if out.tty != nil {
		var err error
		fetcher, err = newCheckProgress(src, out.tty)
		if err != nil {
			return err
		}
	}
	defer func() {
		if fetcher != nil {
			_ = fetcher.Close()
		}
	}()
	session := &checkSession{
		src:         src,
		repository:  repository,
		isLayout:    isLayout,
		concurrency: concurrency,
		out:         out,
		resolveOpts: resolveOpts,
		progress:    fetcher,
		verifiedSet: oras.NewVerifiedSet(),
		remembered:  make(map[descKey]checkFinding),
		printed:     make(map[digest.Digest]bool),
		referrers:   referrers,
		requested:   make(map[digest.Digest]bool),
	}
	items, err := session.resolve(ctx, references)
	if err != nil {
		return err
	}
	for _, item := range items {
		if item.err == nil && item.desc.Digest != "" {
			session.requested[item.desc.Digest] = true
		}
	}
	var reports []artifactReport
	for _, item := range items {
		if item.err != nil {
			reports = append(reports, unresolvedReport(item))
			continue
		}
		report, verifyErr := session.verify(ctx, item)
		reports = append(reports, report)
		// A walk that stopped early is reported as incomplete and returns an
		// error, so it is never read as a pass. Later tags are not checked.
		if verifyErr != nil {
			if renderErr := session.render(false, reports); renderErr != nil {
				return renderErr
			}
			return fmt.Errorf("check stopped before it finished: %w", verifyErr)
		}
	}
	return session.render(true, reports)
}

// resolve turns each requested reference into an artifact. One reference that
// does not resolve is returned as an error, as it was before several tags were
// accepted. With several tags, a missing tag is recorded and the others are
// still checked. Any other failure, such as an authentication error, is
// returned so its registry hint is kept. Tags that resolve to one manifest are
// grouped, in the order they were given.
func (s *checkSession) resolve(ctx context.Context, references []string) ([]resolvedRef, error) {
	if len(references) == 1 {
		desc, index, err := s.resolveDescriptor(ctx, references[0])
		if err != nil {
			return nil, fmt.Errorf("failed to resolve %q: %w", references[0], err)
		}
		return []resolvedRef{{desc: desc, tags: checkTags(references[0]), index: index}}, nil
	}
	var items []resolvedRef
	byDigest := make(map[digest.Digest]int)
	for _, ref := range references {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		desc, index, err := s.resolveDescriptor(ctx, ref)
		if err != nil {
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			// Only a missing tag is a finding. An authentication or
			// transport error has to be returned, or the registry hint is lost.
			if !errors.Is(err, errdef.ErrNotFound) {
				return nil, fmt.Errorf("failed to resolve %q: %w", ref, err)
			}
			items = append(items, resolvedRef{ref: ref, err: err})
			continue
		}
		if i, ok := byDigest[desc.Digest]; ok {
			items[i].tags = addCheckTag(items[i].tags, ref)
			if items[i].index == nil {
				items[i].index = index
			}
			continue
		}
		byDigest[desc.Digest] = len(items)
		items = append(items, resolvedRef{desc: desc, tags: checkTags(ref), index: index})
	}
	return items, nil
}

// resolveDescriptor resolves one reference. When --platform and
// --include-referrers are both set and the tag names an index, index is that
// index so its referrers can be reported as left out. The returned descriptor
// is the manifest the check walks.
func (s *checkSession) resolveDescriptor(ctx context.Context, ref string) (ocispec.Descriptor, *ocispec.Descriptor, error) {
	if s.referrers == nil || s.resolveOpts.TargetPlatform == nil {
		desc, err := oras.Resolve(ctx, s.src, ref, s.resolveOpts)
		return desc, nil, err
	}
	plain := s.resolveOpts
	plain.TargetPlatform = nil
	original, err := oras.Resolve(ctx, s.src, ref, plain)
	if err != nil {
		return ocispec.Descriptor{}, nil, err
	}
	selected, err := oras.Resolve(ctx, s.src, ref, s.resolveOpts)
	if err != nil {
		return ocispec.Descriptor{}, nil, err
	}
	if !isCheckIndex(original.MediaType) || selected.Digest == original.Digest {
		return selected, nil, nil
	}
	index := original
	return selected, &index, nil
}

// checkTags is the tag to record for a reference. A digest has none.
func checkTags(ref string) []string {
	if _, err := digest.Parse(ref); err == nil {
		return []string{}
	}
	return []string{ref}
}

// addCheckTag appends ref when it is a tag that is not already listed.
func addCheckTag(tags []string, ref string) []string {
	if _, err := digest.Parse(ref); err == nil {
		return tags
	}
	for _, tag := range tags {
		if tag == ref {
			return tags
		}
	}
	return append(tags, ref)
}

func unresolvedReport(item resolvedRef) artifactReport {
	finding := checkFinding{
		path:  item.ref,
		class: classUnchecked,
		err:   fmt.Errorf("failed to resolve %q: %w", item.ref, item.err),
	}
	if errors.Is(item.err, errdef.ErrNotFound) {
		finding.class = classMissing
	}
	return artifactReport{
		tags:       []string{item.ref},
		resolveRef: item.ref,
		resolveErr: item.err,
		failures:   []checkFinding{finding},
		finished:   true,
	}
}

// verify checks one artifact. Tags run one after another: VerifyGraph is
// already concurrent inside a tag, and a shared VerifiedSet must not be used
// from two walks at once. A missing, corrupt or invalid node remembered from
// an earlier tag is not fetched again. Skipping it leaves it out of the
// report's failures, so those failures are added back here.
func (s *checkSession) verify(ctx context.Context, item resolvedRef) (artifactReport, error) {
	c := &checker{
		root:       item.desc,
		isLayout:   s.isLayout,
		out:        s.out,
		repository: s.repository,
		bySubject:  make(map[digest.Digest]bool),
		byOther:    map[digest.Digest]bool{item.desc.Digest: true},
		foreign:    make(map[digest.Digest]bool),
	}
	_, failures, warnings, seen, err := s.walk(ctx, c, item.desc)
	var referrerCount *int
	var notes []string
	// Referrers are checked only after the artifact walk has finished, so a
	// failure while listing them cannot change what the artifact's own walk found.
	if err == nil && s.referrers != nil {
		c.required = s.requested
		c.skipSubjects = checkedSubjects(item.desc.Digest, seen, failures, warnings)
		count, refFailures, refWarnings, refErr := s.checkReferrers(ctx, c, item.desc, seen)
		if item.index != nil && refErr == nil {
			note, finding, gapErr := s.platformReferrerGap(ctx, *item.index)
			if gapErr != nil {
				refErr = gapErr
			} else {
				if finding != nil {
					refFailures = append(refFailures, *finding)
				}
				if note != "" {
					notes = append(notes, note)
				}
			}
		}
		failures = mergeFindings(seen, failures, refFailures)
		warnings = mergeWarnings(warnings, refWarnings)
		sortFindings(failures)
		sortFindings(warnings)
		referrerCount = &count
		err = refErr
	}
	s.remember(failures, warnings)
	c.mu.Lock()
	skippedCount := len(c.foreign)
	c.mu.Unlock()
	return artifactReport{
		root:      item.desc,
		tags:      item.tags,
		verified:  len(seen),
		skipped:   skippedCount,
		failures:  failures,
		warnings:  warnings,
		referrers: referrerCount,
		notes:     notes,
		finished:  err == nil,
	}, err
}

// walk checks desc and the nodes it references. seen is the digests that passed.
func (s *checkSession) walk(ctx context.Context, c *checker, desc ocispec.Descriptor) (verified int, failures, warnings []checkFinding, seen map[digest.Digest]bool, err error) {
	var skipMu sync.Mutex
	skipped := make(map[descKey]checkFinding)
	graphSrc := content.ReadOnlyStorage(s.src)
	if s.progress != nil {
		graphSrc = s.progress
	}
	report, err := oras.VerifyGraph(ctx, graphSrc, desc, oras.VerifyGraphOptions{
		Concurrency:    s.concurrency,
		KnownVerified:  s.verifiedSet,
		FindSuccessors: c.findSuccessors,
		PreVerify: func(_ context.Context, node ocispec.Descriptor) error {
			s.mu.Lock()
			finding, ok := s.remembered[keyOf(node)]
			s.mu.Unlock()
			if !ok {
				return nil
			}
			skipMu.Lock()
			skipped[keyOf(node)] = finding
			skipMu.Unlock()
			if err := s.noteProgress(node, finding.err, false); err != nil {
				return err
			}
			return oras.SkipNode
		},
		PostVerify: func(_ context.Context, node ocispec.Descriptor, verifyErr error) error {
			if s.progress != nil {
				return s.noteProgress(node, verifyErr, false)
			}
			status := "Verified"
			if verifyErr != nil {
				status = "Failed"
			}
			return s.printOnce(node, status)
		},
		OnVerifySkipped: func(_ context.Context, node ocispec.Descriptor) error {
			if s.progress != nil {
				return s.noteProgress(node, nil, true)
			}
			return s.printOnce(node, "Verified")
		},
	})
	verified, failures, warnings, seen = c.collect(report, skipped)
	return verified, failures, warnings, seen, err
}

// collect turns a walk into verified nodes, failures and warnings. Nodes
// skipped because they were already verified count as verified. Nodes skipped
// because they failed for an earlier tag count as failures.
func (c *checker) collect(report *oras.VerifyGraphReport, skipped map[descKey]checkFinding) (verified int, failures, warnings []checkFinding, seen map[digest.Digest]bool) {
	seen = make(map[digest.Digest]bool)
	if report != nil {
		for _, desc := range report.Verified {
			if desc.Digest != "" {
				seen[desc.Digest] = true
			}
		}
		for _, desc := range report.Skipped {
			if _, failed := skipped[keyOf(desc)]; failed {
				continue
			}
			if desc.Digest != "" {
				seen[desc.Digest] = true
			}
		}
		for _, failed := range report.Failed {
			finding := checkFinding{desc: failed.Descriptor, class: c.classify(failed.Err), err: failed.Err}
			if c.isAbsentSubject(finding) {
				warnings = append(warnings, finding)
				continue
			}
			failures = append(failures, finding)
			delete(seen, finding.desc.Digest)
		}
	}
	for _, finding := range skipped {
		if c.isAbsentSubject(finding) {
			warnings = append(warnings, finding)
			continue
		}
		failures = append(failures, finding)
		delete(seen, finding.desc.Digest)
	}
	sortFindings(failures)
	sortFindings(warnings)
	return len(seen), failures, warnings, seen
}

// remember keeps failures that will still be failures if another tag tries
// the same node. A node that could not be checked is not kept.
func (s *checkSession) remember(groups ...[]checkFinding) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, findings := range groups {
		for _, finding := range findings {
			if finding.desc.Digest == "" || finding.class == classUnchecked {
				continue
			}
			key := keyOf(finding.desc)
			if _, ok := s.remembered[key]; ok {
				continue
			}
			s.remembered[key] = finding
		}
	}
}

// noteProgress records a node on the progress display. A node the walk does
// not read again is finished as checked. A node that is checked again is
// finished again, so a later successful read gets its own row.
func (s *checkSession) noteProgress(desc ocispec.Descriptor, verifyErr error, skipped bool) error {
	if s.progress == nil {
		return nil
	}
	if skipped && !s.markPrinted(desc) {
		return nil
	}
	s.markPrinted(desc)
	return s.progress.Finish(desc, verifyErr)
}

// markPrinted reports whether desc is being shown for the first time.
func (s *checkSession) markPrinted(desc ocispec.Descriptor) bool {
	if desc.Digest == "" {
		return true
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.printed[desc.Digest] {
		return false
	}
	s.printed[desc.Digest] = true
	return true
}

// printOnce prints the status of a digest the first time it is seen.
func (s *checkSession) printOnce(desc ocispec.Descriptor, status string) error {
	if !s.markPrinted(desc) {
		return nil
	}
	if s.out.status == nil {
		return nil
	}
	return s.out.status(desc, status)
}

// render writes the result of every artifact and returns an error when any
// check failed. One artifact keeps the node count in the error. Several
// artifacts name how many of them failed. The progress display is stopped
// first, so the summary is not drawn over it and still lists every failure.
func (s *checkSession) render(complete bool, reports []artifactReport) error {
	s.stopProgress()
	check := &model.Check{Complete: complete, Artifacts: make([]model.CheckedArtifact, 0, len(reports))}
	failed := 0
	for _, report := range reports {
		artifact := s.artifact(report)
		if !artifact.OK {
			failed++
		}
		check.Artifacts = append(check.Artifacts, artifact)
	}
	check.OK = complete && failed == 0
	if err := s.out.handler.OnChecked(check); err != nil {
		return err
	}
	if err := s.out.handler.Render(); err != nil {
		return err
	}
	if !complete || check.OK {
		return nil
	}
	if len(reports) == 1 && reports[0].resolveErr == nil {
		total := reports[0].verified + len(reports[0].failures)
		return fmt.Errorf("check failed: %d of %d nodes did not pass", len(reports[0].failures), total)
	}
	return fmt.Errorf("check failed: %d of %d artifacts did not pass", failed, len(reports))
}

func (s *checkSession) stopProgress() {
	if s.progress == nil {
		return
	}
	_ = s.progress.Close()
	s.progress = nil
}

func newCheckProgress(base content.ReadOnlyStorage, tty *os.File) (*track.Fetcher, error) {
	return track.NewFetcher(base, map[progress.State]string{
		progress.StateInitialized:  status.CheckPromptChecking,
		progress.StateTransmitting: status.CheckPromptChecking,
		progress.StateTransmitted:  status.CheckPromptChecked,
	}, tty)
}

func (s *checkSession) artifact(report artifactReport) model.CheckedArtifact {
	tags := report.tags
	if tags == nil {
		tags = []string{}
	}
	result := model.NewCheckResult()
	result.Verified = report.verified
	result.Skipped = report.skipped
	result.Failures = modelFindings(report.failures)
	result.Warnings = modelFindings(report.warnings)
	result.Referrers = report.referrers
	result.Notes = report.notes
	result.OK = report.finished && len(report.failures) == 0
	artifact := model.CheckedArtifact{Tags: tags, CheckResult: result}
	if report.resolveErr != nil {
		artifact.Reference = s.repository + ":" + report.resolveRef
		return artifact
	}
	artifact.Reference = s.repository + "@" + report.root.Digest.String()
	artifact.MediaType = report.root.MediaType
	artifact.Digest = report.root.Digest.String()
	artifact.Size = report.root.Size
	return artifact
}

// splitCheckReference separates a comma-separated list of tags from the
// reference passed to Target.Parse. A reference for --oci-layout-path is kept
// whole, because that name is stored as-is. A digest cannot be one of several
// references.
func splitCheckReference(raw string, ociLayout, ociLayoutPath bool) (base string, extra []string, err error) {
	if ociLayoutPath || !strings.Contains(raw, ",") {
		return raw, nil, nil
	}
	if ociLayout {
		return splitLayoutCheckReference(raw)
	}
	return splitRegistryCheckReference(raw)
}

func splitRegistryCheckReference(raw string) (string, []string, error) {
	parts := strings.Split(raw, ",")
	if strings.Contains(parts[0], "@") {
		return "", nil, fmt.Errorf("a digest cannot be given in a list of references: %q", raw)
	}
	for _, tag := range parts[1:] {
		if tag == "" {
			return "", nil, fmt.Errorf("empty tag in reference %q", raw)
		}
		if strings.Contains(tag, "@") || isDigestReference(tag) {
			return "", nil, fmt.Errorf("a digest cannot be given in a list of references: %q", raw)
		}
		if err := (properties.Reference{Tag: tag}).ValidateTag(); err != nil {
			return "", nil, fmt.Errorf("invalid tag %q in reference %q: %w", tag, raw, err)
		}
	}
	return parts[0], parts[1:], nil
}

func splitLayoutCheckReference(raw string) (string, []string, error) {
	if base, ok, err := layoutDigestReference(raw); ok || err != nil {
		return base, nil, err
	}
	path, ref, err := fileref.Parse(raw, "")
	if err != nil {
		return "", nil, err
	}
	if !strings.Contains(ref, ",") {
		return raw, nil, nil
	}
	tags := strings.Split(ref, ",")
	for _, tag := range tags {
		if tag == "" {
			return "", nil, fmt.Errorf("empty tag in reference %q", raw)
		}
		if strings.HasPrefix(tag, "@") || isDigestReference(tag) {
			return "", nil, fmt.Errorf("a digest cannot be given in a list of references: %q", raw)
		}
	}
	return path + ":" + tags[0], tags[1:], nil
}

// layoutDigestReference reports whether raw is one digest reference, including
// a path that itself contains a comma. A digest combined with other references
// is an error.
func layoutDigestReference(raw string) (string, bool, error) {
	idx := strings.LastIndex(raw, "@")
	if idx < 0 {
		return "", false, nil
	}
	after := raw[idx+1:]
	head, _, more := strings.Cut(after, ",")
	if _, err := digest.Parse(head); err != nil {
		// A path can contain @ without being a digest reference.
		return "", false, nil //nolint:nilerr // not a digest, so this is not an error
	}
	if more {
		return "", false, fmt.Errorf("a digest cannot be given in a list of references: %q", raw)
	}
	before := raw[:idx]
	if _, tag, err := fileref.Parse(before, ""); err == nil && strings.Contains(tag, ",") {
		return "", false, fmt.Errorf("a digest cannot be given in a list of references: %q", raw)
	}
	if strings.HasSuffix(before, ",") {
		return "", false, fmt.Errorf("a digest cannot be given in a list of references: %q", raw)
	}
	return raw, true, nil
}

func isDigestReference(ref string) bool {
	_, err := digest.Parse(strings.TrimPrefix(ref, "@"))
	return err == nil
}

// printStatus prints the status of a node, if the output shows it.
func (c *checker) printStatus(desc ocispec.Descriptor, state string) error {
	if c.progress != nil {
		if state == "Failed" {
			return c.progress.Finish(desc, errors.New(state))
		}
		return c.progress.Finish(desc, nil)
	}
	if c.out.status == nil {
		return nil
	}
	return c.out.status(desc, state)
}

func doCheckWholeLayout(ctx context.Context, layoutPath string, concurrency int, out checkOutput) error {
	info, err := os.Stat(layoutPath)
	if err != nil {
		return fmt.Errorf("invalid argument %q: %w", layoutPath, err)
	}
	if concurrency <= 0 {
		concurrency = defaultCheckConcurrency
	}
	c := &checker{
		isLayout:   true,
		out:        out,
		layoutPath: layoutPath,
		bySubject:  make(map[digest.Digest]bool),
		byOther:    make(map[digest.Digest]bool),
		foreign:    make(map[digest.Digest]bool),
	}
	defer func() {
		if c.progress != nil {
			_ = c.progress.Close()
		}
	}()
	if info.IsDir() {
		return c.checkLayoutDir(ctx, concurrency)
	}
	return c.checkLayoutTar(ctx, concurrency)
}

// checkLayoutDir verifies a whole OCI image layout directory by combining
// oci.Verify (which sweeps blobs/, layout files and reachability) with the
// manifest graph walk on every entry in index.json.
func (c *checker) checkLayoutDir(ctx context.Context, concurrency int) error {
	layoutPath := c.layoutPath
	fsys := os.DirFS(layoutPath)
	ociReport, err := oci.Verify(ctx, fsys, oci.VerifyOptions{Concurrency: concurrency})
	if err != nil {
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			return c.stopped(layoutWalkResult{}, err)
		}
		return fmt.Errorf("%q is not an OCI image layout: %w", layoutPath, err)
	}

	// Seed VerifiedSet from blobs oci.Verify already hashed, using their sizes
	// on disk so the manifest walk skips re-reading intact layers while still
	// catching descriptor size mismatches.
	verifiedSet := oras.NewVerifiedSet()
	verifiedDigests := make(map[digest.Digest]bool, len(ociReport.Verified))
	seeded := make(map[digest.Digest]ocispec.Descriptor, len(ociReport.Verified))
	for _, entry := range ociReport.Verified {
		dgst, ok := blobPathDigest(entry.Path)
		if !ok {
			continue
		}
		if info, err := fs.Stat(fsys, entry.Path); err == nil {
			desc := ocispec.Descriptor{Digest: dgst, Size: info.Size()}
			verifiedSet.Add(desc)
			seeded[dgst] = desc
		}
	}

	var (
		walkResult             layoutWalkResult
		walkInvalidIndexDigest bool
	)
	if raw, err := os.ReadFile(filepath.Join(layoutPath, ocispec.ImageIndexFile)); err == nil {
		var index ocispec.Index
		if err := json.Unmarshal(raw, &index); err == nil {
			for _, desc := range index.Manifests {
				if desc.Digest.Validate() != nil {
					walkInvalidIndexDigest = true
				}
			}
			storage := oci.NewStorageFromFS(fsys)
			walkResult, err = c.walkLayoutManifests(ctx, storage, index.Manifests, verifiedSet, concurrency)
			if err != nil {
				return c.stopped(walkResult, err)
			}
		}
	}

	failures := walkResult.failures
	warnings := walkResult.warnings
	failedDigests := walkResult.failedDigests
	if failedDigests == nil {
		failedDigests = make(map[digest.Digest]bool)
	}
	for dgst := range walkResult.verified {
		verifiedDigests[dgst] = true
	}

	for _, entry := range ociReport.Failed {
		if dgst, ok := blobPathDigest(entry.Path); ok {
			if failedDigests[dgst] {
				continue
			}
			failedDigests[dgst] = true
			failures = append(failures, checkFinding{
				desc:  ocispec.Descriptor{Digest: dgst},
				class: c.classify(entry.Reason),
				err:   entry.Reason,
			})
			if !walkResult.printedFailed[dgst] {
				if err := c.printStatus(ocispec.Descriptor{Digest: dgst}, "Failed"); err != nil {
					return err
				}
			}
		} else {
			failures = append(failures, checkFinding{
				path:  entry.Path,
				class: c.classify(entry.Reason),
				err:   entry.Reason,
			})
		}
	}

	seenUnverifiable := make(map[string]bool)
	for _, entry := range ociReport.Unverifiable {
		if dgst, ok := blobPathDigest(entry.Path); ok {
			if failedDigests[dgst] {
				continue
			}
			failedDigests[dgst] = true
			failures = append(failures, checkFinding{
				desc:  ocispec.Descriptor{Digest: dgst},
				class: classUnchecked,
				err:   entry.Reason,
			})
			continue
		}
		if entry.Path == ocispec.ImageIndexFile && errors.Is(entry.Reason, errdef.ErrInvalidDigest) && walkInvalidIndexDigest {
			continue
		}
		key := entry.Path + "\x00" + entry.Reason.Error()
		if seenUnverifiable[key] {
			continue
		}
		seenUnverifiable[key] = true
		failures = append(failures, checkFinding{
			path:  entry.Path,
			class: classUnchecked,
			err:   entry.Reason,
		})
	}

	var leftovers []oci.LayoutFinding
	for _, lf := range ociReport.Layout {
		if lf.ModTime.IsZero() {
			failures = append(failures, checkFinding{
				path:  lf.Path,
				class: classInvalid,
				err:   lf.Reason,
			})
		} else {
			leftovers = append(leftovers, lf)
		}
	}
	sort.Slice(leftovers, func(i, j int) bool {
		return leftovers[i].Path < leftovers[j].Path
	})

	// A blob that matched its path digest on disk may still have failed the
	// manifest walk (for example, wrong descriptor size or invalid manifest
	// shape), so remove any failed digest from the verified count.
	for dgst := range failedDigests {
		delete(verifiedDigests, dgst)
	}
	unprintedVerified := make([]digest.Digest, 0)
	for dgst := range verifiedDigests {
		if !walkResult.printedVerified[dgst] && !walkResult.printedFailed[dgst] {
			unprintedVerified = append(unprintedVerified, dgst)
		}
	}
	sort.Slice(unprintedVerified, func(i, j int) bool {
		return unprintedVerified[i] < unprintedVerified[j]
	})
	descriptorOf := func(dgst digest.Digest) ocispec.Descriptor {
		if desc, ok := seeded[dgst]; ok {
			return desc
		}
		return ocispec.Descriptor{Digest: dgst}
	}
	for _, dgst := range unprintedVerified {
		if err := c.printStatus(descriptorOf(dgst), "Verified"); err != nil {
			return err
		}
	}
	// Blobs oci.Verify hashed that the walk never printed, such as unreferenced
	// blobs, keep the size recorded at seed time. They are not part of the
	// verified count: the summary still reports them as not checked.
	if c.progress != nil {
		var leftovers []digest.Digest
		for dgst := range seeded {
			if verifiedDigests[dgst] || walkResult.printedVerified[dgst] || walkResult.printedFailed[dgst] || failedDigests[dgst] {
				continue
			}
			leftovers = append(leftovers, dgst)
		}
		sort.Slice(leftovers, func(i, j int) bool {
			return leftovers[i] < leftovers[j]
		})
		for _, dgst := range leftovers {
			if err := c.printStatus(descriptorOf(dgst), "Verified"); err != nil {
				return err
			}
		}
	}

	unreferenced := 0
	for _, entry := range ociReport.Unreferenced {
		if dgst, ok := blobPathDigest(entry.Path); ok && failedDigests[dgst] {
			continue
		}
		unreferenced++
	}

	sortFindings(failures)
	sortFindings(warnings)
	return c.finish(true, len(verifiedDigests), failures, warnings, leftovers, &unreferenced)
}

// checkLayoutTar verifies every entry in index.json of an OCI image layout
// tar archive without extracting it.
func (c *checker) checkLayoutTar(ctx context.Context, concurrency int) error {
	layout, err := newCheckLayout(c.layoutPath)
	if err != nil {
		return err
	}

	walkResult, err := c.walkLayoutManifests(ctx, layout, layout.manifests, oras.NewVerifiedSet(), concurrency)
	if err != nil {
		return c.stopped(walkResult, err)
	}
	if f := checkTarOCILayout(c.layoutPath); f != nil {
		walkResult.failures = append(walkResult.failures, *f)
	}

	sortFindings(walkResult.failures)
	sortFindings(walkResult.warnings)
	// Unreferenced blobs are not checked in a tar archive, so their count is nil.
	return c.finish(true, len(walkResult.verified), walkResult.failures, walkResult.warnings, nil, nil)
}

// stopped reports what a layout walk checked before it stopped, as an
// incomplete result, and returns why it stopped.
func (c *checker) stopped(walkResult layoutWalkResult, stopErr error) error {
	sortFindings(walkResult.failures)
	sortFindings(walkResult.warnings)
	if err := c.finish(false, len(walkResult.verified), walkResult.failures, walkResult.warnings, nil, nil); err != nil {
		return err
	}
	return fmt.Errorf("check stopped before it finished: %w", stopErr)
}

func checkTarOCILayout(layoutPath string) *checkFinding {
	data, err := readTarFile(layoutPath, ocispec.ImageLayoutFile)
	if err != nil {
		if errors.Is(err, errdef.ErrNotFound) {
			err = errdef.ErrNotFound
		}
		return &checkFinding{path: ocispec.ImageLayoutFile, class: classInvalid, err: err}
	}
	var layout ocispec.ImageLayout
	if err := json.Unmarshal(data, &layout); err != nil {
		return &checkFinding{path: ocispec.ImageLayoutFile, class: classInvalid, err: err}
	}
	if layout.Version != ocispec.ImageLayoutVersion {
		return &checkFinding{
			path:  ocispec.ImageLayoutFile,
			class: classInvalid,
			err:   fmt.Errorf("imageLayoutVersion %q: expected %q", layout.Version, ocispec.ImageLayoutVersion),
		}
	}
	return nil
}

type layoutWalkResult struct {
	verified        map[digest.Digest]bool
	failures        []checkFinding
	warnings        []checkFinding
	failedDigests   map[digest.Digest]bool
	printedVerified map[digest.Digest]bool
	printedFailed   map[digest.Digest]bool
}

// walkLayoutManifests walks every descriptor in manifests, sharing verifiedSet
// across calls so shared leaf blobs are not read more than once. A walk that
// stops early returns what it checked so far with the error.
func (c *checker) walkLayoutManifests(ctx context.Context, src content.ReadOnlyStorage, manifests []ocispec.Descriptor, verifiedSet *oras.VerifiedSet, concurrency int) (layoutWalkResult, error) {
	result := layoutWalkResult{
		verified:        make(map[digest.Digest]bool),
		failedDigests:   make(map[digest.Digest]bool),
		printedVerified: make(map[digest.Digest]bool),
		printedFailed:   make(map[digest.Digest]bool),
	}
	c.mu.Lock()
	for _, desc := range manifests {
		if desc.Digest != "" {
			// Every entry listed directly in index.json is required even if
			// another manifest also points to it as a subject.
			c.byOther[desc.Digest] = true
		}
	}
	c.mu.Unlock()

	var (
		printMu   sync.Mutex
		rawFailed []oras.FailedNode
	)
	printOnce := func(desc ocispec.Descriptor, verifyErr error, skipped bool) error {
		printMu.Lock()
		defer printMu.Unlock()
		failed := verifyErr != nil
		if failed {
			if desc.Digest != "" && result.printedFailed[desc.Digest] {
				return nil
			}
			if desc.Digest != "" {
				result.printedFailed[desc.Digest] = true
			}
			if c.progress != nil {
				return c.progress.Finish(desc, verifyErr)
			}
			return c.printStatus(desc, "Failed")
		}
		// A manifest listed twice is fetched again, which opens another row.
		// Finish that row as checked. A skipped node was not fetched, so it
		// has no new row.
		if desc.Digest != "" && result.printedVerified[desc.Digest] {
			if c.progress != nil && !skipped {
				return c.progress.Finish(desc, nil)
			}
			return nil
		}
		// A node that could not be checked may succeed on a later manifest.
		// The text line stays as it was; the progress row has to follow the new attempt.
		if desc.Digest != "" && result.printedFailed[desc.Digest] {
			if c.progress == nil || skipped {
				return nil
			}
			result.printedVerified[desc.Digest] = true
			return c.progress.Finish(desc, nil)
		}
		if desc.Digest != "" {
			result.printedVerified[desc.Digest] = true
		}
		if c.progress != nil {
			return c.progress.Finish(desc, nil)
		}
		return c.printStatus(desc, "Verified")
	}

	if c.out.tty != nil && c.progress == nil {
		fetcher, err := newCheckProgress(src, c.out.tty)
		if err != nil {
			return result, err
		}
		c.progress = fetcher
	}
	graphSrc := src
	if c.progress != nil {
		graphSrc = c.progress
	}
	var stopErr error
	for _, root := range manifests {
		report, err := oras.VerifyGraph(ctx, graphSrc, root, oras.VerifyGraphOptions{
			Concurrency:    concurrency,
			KnownVerified:  verifiedSet,
			FindSuccessors: c.findSuccessors,
			PostVerify: func(_ context.Context, desc ocispec.Descriptor, verifyErr error) error {
				return printOnce(desc, verifyErr, false)
			},
			OnVerifySkipped: func(_ context.Context, desc ocispec.Descriptor) error {
				return printOnce(desc, nil, true)
			},
		})
		if report != nil {
			for _, desc := range report.Verified {
				if desc.Digest != "" {
					result.verified[desc.Digest] = true
				}
			}
			for _, desc := range report.Skipped {
				if desc.Digest != "" {
					result.verified[desc.Digest] = true
				}
			}
			rawFailed = append(rawFailed, report.Failed...)
		}
		if err != nil {
			stopErr = err
			break
		}
	}

	seenWarnings := make(map[digest.Digest]bool)
	for _, failed := range rawFailed {
		finding := checkFinding{desc: failed.Descriptor, class: c.classify(failed.Err), err: failed.Err}
		if c.isAbsentSubject(finding) {
			if !seenWarnings[finding.desc.Digest] {
				seenWarnings[finding.desc.Digest] = true
				result.warnings = append(result.warnings, finding)
			}
			continue
		}
		if finding.desc.Digest != "" {
			if result.failedDigests[finding.desc.Digest] {
				continue
			}
			result.failedDigests[finding.desc.Digest] = true
		}
		result.failures = append(result.failures, finding)
	}
	for dgst := range result.failedDigests {
		delete(result.verified, dgst)
	}
	return result, stopErr
}

// blobPathDigest extracts the digest from a layout blob path of the form
// blobs/<algorithm>/<encoded>.
func blobPathDigest(p string) (digest.Digest, bool) {
	rest, ok := strings.CutPrefix(p, ocispec.ImageBlobsDir+"/")
	if !ok {
		return "", false
	}
	alg, encoded, ok := strings.Cut(rest, "/")
	if !ok || strings.Contains(encoded, "/") {
		return "", false
	}
	dgst := digest.NewDigestFromEncoded(digest.Algorithm(alg), encoded)
	if err := dgst.Validate(); err != nil {
		return "", false
	}
	return dgst, true
}

// findSuccessors reads a manifest or index, checks that its body matches the
// media type of the descriptor that points to it, and returns every node it
// references, including its config and its subject. Other nodes have no
// successors and are checked by reading them in full.
func (c *checker) findSuccessors(ctx context.Context, fetcher content.Fetcher, desc ocispec.Descriptor) ([]ocispec.Descriptor, error) {
	if !isCheckManifest(desc.MediaType) {
		return nil, nil
	}
	if desc.Size > maxCheckManifestSize {
		return nil, fmt.Errorf("a manifest of %d bytes is larger than the limit of %d bytes, so it was not read", desc.Size, maxCheckManifestSize)
	}
	body, err := content.FetchAll(ctx, fetcher, desc)
	if err != nil {
		return nil, err
	}
	if err := checkManifestShape(desc.MediaType, body); err != nil {
		return nil, err
	}
	nodes, subject, config, err := graph.Successors(ctx, fetcher, desc)
	if err != nil {
		return nil, err
	}

	successors := make([]ocispec.Descriptor, 0, len(nodes)+2)
	successors = append(successors, nodes...)
	if config != nil {
		successors = append(successors, *config)
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, node := range nodes {
		c.byOther[node.Digest] = true
		if isForeignLayer(node.MediaType) {
			c.foreign[node.Digest] = true
		}
	}
	if config != nil {
		c.byOther[config.Digest] = true
	}
	if subject != nil {
		c.bySubject[subject.Digest] = true
		// A referrer's subject points back at a node that was already checked.
		// Walking it again would let that node's result depend on the referrer.
		if !c.skipSubjects[subject.Digest] {
			successors = append(successors, *subject)
		}
	}
	return successors, nil
}

// finish renders the result of a check and returns an error if anything failed.
// A check that did not complete is rendered as such and returns nil, so that the
// caller returns why it stopped. unreferenced is nil when unreferenced blobs are
// not checked.
func (c *checker) finish(complete bool, verified int, failures, warnings []checkFinding, leftovers []oci.LayoutFinding, unreferenced *int) error {
	if c.progress != nil {
		_ = c.progress.Close()
		c.progress = nil
	}
	var nodeFailures, layoutProblems []checkFinding
	for _, f := range failures {
		if f.desc.Digest != "" {
			nodeFailures = append(nodeFailures, f)
		} else {
			layoutProblems = append(layoutProblems, f)
		}
	}
	c.mu.Lock()
	foreign := len(c.foreign)
	c.mu.Unlock()

	result := model.NewCheckResult()
	result.OK = complete && len(nodeFailures) == 0 && len(layoutProblems) == 0
	result.Verified = verified
	result.Skipped = foreign
	result.Failures = modelFindings(nodeFailures)
	result.Warnings = modelFindings(warnings)
	check := &model.Check{OK: result.OK, Complete: complete, Artifacts: []model.CheckedArtifact{}}
	if c.layoutPath != "" {
		layout := &model.CheckedLayout{
			Path:         c.layoutPath,
			CheckResult:  result,
			Problems:     modelFindings(layoutProblems),
			Leftovers:    []model.CheckLeftover{},
			Unreferenced: unreferenced,
		}
		for _, lf := range leftovers {
			layout.Leftovers = append(layout.Leftovers, model.CheckLeftover{Path: lf.Path, Modified: lf.ModTime})
		}
		check.Layout = layout
	} else {
		check.Artifacts = append(check.Artifacts, c.checkedArtifact(result))
	}
	if err := c.out.handler.OnChecked(check); err != nil {
		return err
	}
	if err := c.out.handler.Render(); err != nil {
		return err
	}
	if !complete || result.OK {
		return nil
	}

	// An absent subject is not a node of the target, so it is not counted.
	total := verified + len(nodeFailures)
	// A plain error: it must not wrap errdef.ErrNotFound or an
	// errcode.ErrorResponse, which Target.ModifyError would present as
	// a registry error.
	switch {
	case len(nodeFailures) > 0 && len(layoutProblems) > 0:
		return fmt.Errorf("check failed: %d of %d nodes did not pass; %d layout problems", len(nodeFailures), total, len(layoutProblems))
	case len(nodeFailures) > 0:
		return fmt.Errorf("check failed: %d of %d nodes did not pass", len(nodeFailures), total)
	case len(layoutProblems) == 1:
		return errors.New("check failed: 1 layout problem")
	default:
		return fmt.Errorf("check failed: %d layout problems", len(layoutProblems))
	}
}

// checkedArtifact describes the artifact that was asked for, with its result.
func (c *checker) checkedArtifact(result model.CheckResult) model.CheckedArtifact {
	tags := []string{}
	if _, err := digest.Parse(c.reference); err != nil {
		tags = append(tags, c.reference)
	}
	return model.CheckedArtifact{
		Reference:   c.repository + "@" + c.root.Digest.String(),
		Tags:        tags,
		MediaType:   c.root.MediaType,
		Digest:      c.root.Digest.String(),
		Size:        c.root.Size,
		CheckResult: result,
	}
}

// modelFindings converts findings for the formatted output, always as a list.
func modelFindings(findings []checkFinding) []model.CheckFinding {
	out := make([]model.CheckFinding, 0, len(findings))
	for _, f := range findings {
		finding := model.CheckFinding{
			Class:     f.class.modelName(),
			MediaType: f.desc.MediaType,
			Digest:    f.desc.Digest.String(),
			Size:      f.desc.Size,
			Path:      f.path,
		}
		if f.err != nil {
			finding.Message = f.err.Error()
		}
		out = append(out, finding)
	}
	return out
}

// isAbsentSubject reports whether a failed node is a subject that is simply
// not in the target. The OCI image spec allows that, so it is only a warning.
// A subject that is present but fails, a node that is also reached another way,
// and every artifact that was asked for are always failures.
func (c *checker) isAbsentSubject(f checkFinding) bool {
	if f.class != classMissing || f.desc.Digest == c.root.Digest || c.required[f.desc.Digest] {
		return false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.bySubject[f.desc.Digest] && !c.byOther[f.desc.Digest]
}

// classify names the problem behind an error. Only content that is proven
// wrong is called corrupt; anything uncertain is unable to check.
func (c *checker) classify(err error) checkClass {
	var syntaxErr *json.SyntaxError
	var typeErr *json.UnmarshalTypeError
	switch {
	case errors.Is(err, errdef.ErrNotFound):
		return classMissing
	case errors.Is(err, content.ErrMismatchedDigest), errors.Is(err, content.ErrTrailingData):
		return classCorrupt
	// A short read from a registry can be a dropped connection, so it is
	// proof of corruption only for a local layout.
	case errors.Is(err, io.ErrUnexpectedEOF) && c.isLayout:
		return classCorrupt
	case errors.Is(err, errCheckInvalid), errors.Is(err, errdef.ErrInvalidDigest),
		errors.As(err, &syntaxErr), errors.As(err, &typeErr),
		strings.Contains(err.Error(), "invalid successor descriptor"):
		return classInvalid
	default:
		return classUnchecked
	}
}

func sortFindings(findings []checkFinding) {
	sort.Slice(findings, func(i, j int) bool {
		a, b := findings[i], findings[j]
		if a.class != b.class {
			return a.class < b.class
		}
		if a.desc.MediaType != b.desc.MediaType {
			return a.desc.MediaType < b.desc.MediaType
		}
		if a.desc.Digest != b.desc.Digest {
			return a.desc.Digest < b.desc.Digest
		}
		return a.path < b.path
	})
}

func isCheckManifest(mediaType string) bool {
	return isCheckIndex(mediaType) || isCheckImageManifest(mediaType)
}

func isCheckIndex(mediaType string) bool {
	return mediaType == ocispec.MediaTypeImageIndex || mediaType == docker.MediaTypeManifestList
}

func isCheckImageManifest(mediaType string) bool {
	return mediaType == ocispec.MediaTypeImageManifest || mediaType == docker.MediaTypeManifest ||
		mediaType == graph.MediaTypeArtifactManifest
}

// isForeignLayer reports whether a layer is a foreign layer. These are the
// exact media types that oras-go drops from the walk; any other type is
// verified, not skipped.
func isForeignLayer(mediaType string) bool {
	switch mediaType {
	case "application/vnd.oci.image.layer.nondistributable.v1.tar",
		"application/vnd.oci.image.layer.nondistributable.v1.tar+gzip",
		"application/vnd.oci.image.layer.nondistributable.v1.tar+zstd",
		"application/vnd.docker.image.rootfs.foreign.diff.tar.gzip":
		return true
	}
	return false
}

// checkManifestShape compares the body of a manifest with the media type of the
// descriptor that points to it. The mediaType field of a manifest is optional,
// so when it is absent the shape of the body decides: an index has manifests,
// an image manifest has a config or blobs.
func checkManifestShape(mediaType string, body []byte) error {
	var fields struct {
		MediaType string          `json:"mediaType"`
		Manifests json.RawMessage `json:"manifests"`
		Config    json.RawMessage `json:"config"`
		Layers    json.RawMessage `json:"layers"`
		Blobs     json.RawMessage `json:"blobs"`
	}
	if err := json.Unmarshal(body, &fields); err != nil {
		return err
	}
	if fields.MediaType != "" && fields.MediaType != mediaType {
		return fmt.Errorf("%w: the body says its media type is %s, but it is described as %s", errCheckInvalid, fields.MediaType, mediaType)
	}
	hasIndexShape := fields.Manifests != nil
	hasImageShape := fields.Config != nil || fields.Layers != nil || fields.Blobs != nil
	switch {
	case isCheckIndex(mediaType) && (!hasIndexShape || hasImageShape):
		return fmt.Errorf("%w: it is described as %s but its body is not an index", errCheckInvalid, mediaType)
	case isCheckImageManifest(mediaType) && (hasIndexShape || (!hasImageShape && fields.MediaType == "")):
		return fmt.Errorf("%w: it is described as %s but its body is not a manifest", errCheckInvalid, mediaType)
	}
	return nil
}

// checkLayout reads an OCI image layout, in a directory or in a tar archive,
// without loading its graph. That way one corrupt manifest is reported as a
// failed node, and does not stop an intact tag next to it from being checked.
type checkLayout struct {
	content.ReadOnlyStorage
	manifests []ocispec.Descriptor
}

func newCheckLayout(layoutPath string) (*checkLayout, error) {
	info, err := os.Stat(layoutPath)
	if err != nil {
		return nil, fmt.Errorf("failed to find path %q: %w", layoutPath, err)
	}
	var (
		storage content.ReadOnlyStorage
		raw     []byte
	)
	if info.IsDir() {
		storage = oci.NewStorageFromFS(os.DirFS(layoutPath))
		raw, err = os.ReadFile(filepath.Join(layoutPath, ocispec.ImageIndexFile))
	} else {
		storage, err = oci.NewStorageFromTar(layoutPath)
		if err == nil {
			raw, err = readTarFile(layoutPath, ocispec.ImageIndexFile)
		}
	}
	if err != nil {
		return nil, fmt.Errorf("%q is not an OCI image layout: %w", layoutPath, err)
	}
	var index ocispec.Index
	if err := json.Unmarshal(raw, &index); err != nil {
		return nil, fmt.Errorf("%q has an %s that cannot be read: %w", layoutPath, ocispec.ImageIndexFile, err)
	}
	return &checkLayout{ReadOnlyStorage: storage, manifests: index.Manifests}, nil
}

// maxCheckManifestSize is the largest manifest or index that check reads into
// memory, and the most of a blob that is read to find out what a digest
// reference points to. It matches the default limit in oras-go.
const maxCheckManifestSize = 4 * 1024 * 1024

// Resolve finds a manifest in the top-level index by its tag, or by its digest.
// A digest that is not listed in the top-level index, such as a manifest nested
// in an index, is looked up in the blob storage.
func (l *checkLayout) Resolve(ctx context.Context, reference string) (ocispec.Descriptor, error) {
	// The last match wins, as it does when oras-go loads the index.
	for i := len(l.manifests) - 1; i >= 0; i-- {
		desc := l.manifests[i]
		if desc.Digest.String() == reference || desc.Annotations[ocispec.AnnotationRefName] == reference {
			return desc, nil
		}
	}
	if dgst, err := digest.Parse(reference); err == nil {
		return l.resolveBlob(ctx, dgst)
	}
	return ocispec.Descriptor{}, fmt.Errorf("%s: %w", reference, errdef.ErrNotFound)
}

// resolveBlob builds a descriptor for a blob that the top-level index does not
// list. The media type comes from the body of the manifest; a blob that is not
// a manifest is described as a plain blob, and is checked against its digest.
func (l *checkLayout) resolveBlob(ctx context.Context, dgst digest.Digest) (ocispec.Descriptor, error) {
	desc := ocispec.Descriptor{MediaType: "application/octet-stream", Digest: dgst}
	rc, err := l.Fetch(ctx, desc)
	if err != nil {
		return ocispec.Descriptor{}, err
	}
	defer rc.Close()
	body, err := io.ReadAll(io.LimitReader(rc, maxCheckManifestSize+1))
	if err != nil {
		return ocispec.Descriptor{}, err
	}
	desc.Size = int64(len(body))
	if desc.Size > maxCheckManifestSize {
		// Too big to read as a manifest. If it looks like JSON it may still be
		// one, and checking only its bytes would skip everything it references.
		if strings.HasPrefix(strings.TrimSpace(string(body)), "{") {
			return ocispec.Descriptor{}, fmt.Errorf("%s is larger than the limit of %d bytes and may be a manifest", dgst, maxCheckManifestSize)
		}
		// Not a manifest; count the rest to get the real size.
		rest, err := io.Copy(io.Discard, rc)
		if err != nil {
			return ocispec.Descriptor{}, err
		}
		desc.Size += rest
		return desc, nil
	}
	var fields struct {
		MediaType string          `json:"mediaType"`
		Manifests json.RawMessage `json:"manifests"`
		Config    json.RawMessage `json:"config"`
		Layers    json.RawMessage `json:"layers"`
		Blobs     json.RawMessage `json:"blobs"`
	}
	if err := json.Unmarshal(body, &fields); err != nil {
		return desc, nil
	}
	switch {
	case isCheckManifest(fields.MediaType):
		desc.MediaType = fields.MediaType
	case fields.Manifests != nil:
		desc.MediaType = ocispec.MediaTypeImageIndex
	case fields.Config != nil && fields.Layers != nil:
		desc.MediaType = ocispec.MediaTypeImageManifest
	}
	return desc, nil
}

// readTarFile reads one file from a tar archive. The tar file system of oras-go
// is internal, so the index has to be read here.
func readTarFile(archive, name string) ([]byte, error) {
	f, err := os.Open(archive)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	reader := tar.NewReader(f)
	for {
		header, err := reader.Next()
		if errors.Is(err, io.EOF) {
			return nil, fmt.Errorf("%s: %w", name, errdef.ErrNotFound)
		}
		if err != nil {
			return nil, err
		}
		if header.Typeflag == tar.TypeReg && path.Clean(header.Name) == name {
			return io.ReadAll(reader)
		}
	}
}
