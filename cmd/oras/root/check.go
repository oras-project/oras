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
	"slices"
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
	oerrors "oras.land/oras/cmd/oras/internal/errors"
	"oras.land/oras/cmd/oras/internal/fileref"
	"oras.land/oras/cmd/oras/internal/option"
	"oras.land/oras/internal/descriptor"
	"oras.land/oras/internal/docker"
	"oras.land/oras/internal/graph"
)

// defaultCheckConcurrency is the number of blobs checked at the same time
// when --concurrency is not set to a positive value. It matches the default
// used by oras-go's VerifyGraph.
const defaultCheckConcurrency = 8

// maxCheckManifestSize is the largest manifest or index that check reads into
// memory, and the most of a blob that is read to find out what a digest
// reference points to. It matches the default limit in oras-go.
const maxCheckManifestSize = 4 * 1024 * 1024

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
		Short: "Verify that an artifact or OCI image layout is complete and intact",
		Long: fmt.Sprintf(`Verify that an artifact or OCI image layout is complete and intact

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
because a layout can only show the referrers it holds.`, defaultMaxReferrerDepth, defaultMaxReferrerCount),
		Example: `  # Check an artifact in a registry
  oras check localhost:5000/hello-world:v1

  # Check several tags
  oras check localhost:5000/hello-world:v1,v2,v3
  oras check --oci-layout ./layout-dir:v1,v2

  # Check an artifact by digest
  oras check localhost:5000/hello-world@sha256:0a4d6bd4e0a1a3a5a0f1e5c0b0c4e3d2a9b8c7d6e5f4a3b2c1d0e9f8a7b6c5d4

  # Check an artifact in an OCI image layout
  oras check --oci-layout ./layout-dir:v1

  # Check an artifact and its referrers
  oras check --include-referrers localhost:5000/hello-world:v1

  # Check referrers using the Referrers Tag Schema
  oras check --include-referrers --distribution-spec v1.1-referrers-tag localhost:5000/hello-world:v1

  # Check a whole OCI image layout directory or tar archive
  oras check --oci-layout ./layout-dir
  oras check --oci-layout ./layout.tar
  oras check --oci-layout-path ./layout-dir

  # Check the image for one platform of a multi-platform artifact
  oras check --platform linux/arm64 localhost:5000/hello-world:v1

  # [Experimental] Check an artifact and print the result in JSON
  oras check --format json localhost:5000/hello-world:v1

  # [Experimental] Check an artifact and print whether it passed, using the given Go template
  oras check --format go-template --template "{{.ok}}" localhost:5000/hello-world:v1`,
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
	option.MarkCommandExperimental(cmd)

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
	out := checkOutput{handler: handler, status: display.NewCheckStatusHandler(opts.Printer, opts.TTY)}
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

func doCheck(ctx context.Context, src oras.ReadOnlyTarget, references []string, resolveOpts oras.ResolveOptions, isLayout bool, concurrency int, out checkOutput) error {
	return runCheckSession(ctx, src, "example", references, resolveOpts, isLayout, concurrency, out, nil)
}

func runCheckSession(ctx context.Context, src oras.ReadOnlyTarget, repository string, references []string, resolveOpts oras.ResolveOptions, isLayout bool, concurrency int, out checkOutput, referrers *referrerCheck) error {
	if concurrency <= 0 {
		concurrency = defaultCheckConcurrency
	}
	handler := out.statusHandler()
	tracked, stop, err := handler.TrackSource(src)
	if err != nil {
		return err
	}

	session := &checkSession{
		src:         src,
		repository:  repository,
		isLayout:    isLayout,
		out:         out,
		resolveOpts: resolveOpts,
		stop:        stop,
		remembered:  make(map[descKey]checkFinding),
		referrers:   referrers,
		requested:   make(map[digest.Digest]bool),
	}

	defer session.stopProgress()

	items, err := session.resolve(ctx, references)
	if err != nil {
		return err
	}

	session.verifier = &verifier{
		src:         tracked,
		status:      handler,
		concurrency: concurrency,
		known:       oras.NewVerifiedSet(),
		remembered:  session.lookup,
	}

	for _, item := range items {
		if item.err == nil && item.desc.Digest != "" {
			session.requested[item.desc.Digest] = true
		}
	}
	var artifacts []model.CheckedArtifact
	for _, item := range items {
		if item.err != nil {
			artifacts = append(artifacts, session.unresolved(item))
			continue
		}
		artifact, verifyErr := session.verify(ctx, item)
		artifacts = append(artifacts, artifact)
		// A walk that stopped early is reported as incomplete and returns an
		// error, so it is never read as a pass. Later tags are not checked.
		if verifyErr != nil {
			if err := session.render(false, artifacts); err != nil {
				return err
			}
			return stoppedError(verifyErr)
		}
	}
	return session.render(true, artifacts)
}

func doCheckWholeLayout(ctx context.Context, layoutPath string, concurrency int, out checkOutput) error {
	info, err := os.Stat(layoutPath)
	if err != nil {
		return fmt.Errorf("invalid argument %q: %w", layoutPath, err)
	}
	if concurrency <= 0 {
		concurrency = defaultCheckConcurrency
	}
	lc := &layoutChecker{path: layoutPath, concurrency: concurrency, status: out.statusHandler()}
	defer lc.stopProgress()

	var outcome layoutOutcome
	if info.IsDir() {
		outcome, err = lc.checkDir(ctx)
	} else {
		outcome, err = lc.checkTar(ctx)
	}
	if err != nil {
		return err
	}
	// The progress display stops before the result is rendered.
	lc.stopProgress()
	if err := out.report(outcome.check(layoutPath)); err != nil {
		return err
	}

	if outcome.stopped != nil {
		return stoppedError(outcome.stopped)
	}
	return nil
}

// checkOutput is where a check reports the progress of each node and its result.
type checkOutput struct {
	// status reports the progress of each node; nil reports none.
	status  status.CheckHandler
	handler metadata.CheckHandler
}

// statusHandler returns the status handler, or one that reports nothing.
func (o checkOutput) statusHandler() status.CheckHandler {
	if o.status == nil {
		return status.NewDiscardHandler()
	}
	return o.status
}

// report renders a check and returns an error when it did not pass. An
// incomplete check returns nil, so that the caller returns why it stopped. The
// errors are plain: they must not wrap errdef.ErrNotFound or an
// errcode.ErrorResponse, which Target.ModifyError would present as a registry
// error.
func (o checkOutput) report(check *model.Check) error {
	if err := o.handler.OnChecked(check); err != nil {
		return err
	}
	if err := o.handler.Render(); err != nil {
		return err
	}
	if !check.Complete || check.OK {
		return nil
	}
	if layout := check.Layout; layout != nil {
		nodes, problems := len(layout.Failures), len(layout.Problems)
		switch {
		case nodes > 0 && problems > 0:
			return fmt.Errorf("check failed: %d of %d nodes did not pass; %d layout problems", nodes, layout.Verified+nodes, problems)
		case nodes > 0:
			return fmt.Errorf("check failed: %d of %d nodes did not pass", nodes, layout.Verified+nodes)
		case problems == 1:
			return errors.New("check failed: 1 layout problem")
		default:
			return fmt.Errorf("check failed: %d layout problems", problems)
		}
	}
	if len(check.Artifacts) == 1 {
		artifact := check.Artifacts[0]
		return fmt.Errorf("check failed: %d of %d nodes did not pass", len(artifact.Failures), artifact.Verified+len(artifact.Failures))
	}
	failed := 0
	for _, artifact := range check.Artifacts {
		if !artifact.OK {
			failed++
		}
	}
	return fmt.Errorf("check failed: %d of %d artifacts did not pass", failed, len(check.Artifacts))
}

// descKey identifies a node by the media type, digest and size a manifest
// claims for it. The same digest with a different media type or size is checked
// on its own.
type descKey struct {
	mediaType string
	digest    digest.Digest
	size      int64
}

func keyOf(desc ocispec.Descriptor) descKey {
	return descKey{mediaType: desc.MediaType, digest: desc.Digest, size: desc.Size}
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

// checkClassNames are the classes as the formatted output names them.
var checkClassNames = [...]string{model.CheckClassMissing, model.CheckClassCorrupt, model.CheckClassInvalid, model.CheckClassUnableToCheck}

// errCheckInvalid marks content that is present but not a valid artifact node.
var errCheckInvalid = errors.New("invalid content")

// classify names the problem behind an error. Only content that is proven
// wrong is called corrupt; anything uncertain is unable to check. local tells
// that the content was read from a layout rather than from a registry.
func classify(err error, local bool) checkClass {
	var syntaxErr *json.SyntaxError
	var typeErr *json.UnmarshalTypeError
	switch {
	case errors.Is(err, errdef.ErrNotFound):
		return classMissing
	case errors.Is(err, content.ErrMismatchedDigest), errors.Is(err, content.ErrTrailingData):
		return classCorrupt
	// A short read from a registry can be a dropped connection, so it is
	// proof of corruption only for a local layout.
	case errors.Is(err, io.ErrUnexpectedEOF) && local:
		return classCorrupt
	case errors.Is(err, errCheckInvalid), errors.Is(err, errdef.ErrInvalidDigest),
		errors.As(err, &syntaxErr), errors.As(err, &typeErr),
		strings.Contains(err.Error(), "invalid successor descriptor"):
		return classInvalid
	default:
		return classUnchecked
	}
}

// checkFinding is one failed node or layout problem and the reason.
type checkFinding struct {
	desc  ocispec.Descriptor
	path  string
	class checkClass
	err   error
	// contextOnly marks a finding that depends on how the node was reached
	// (such as a referrer check) and must not be remembered across tags.
	contextOnly bool
}

// walkOutcome is what verifying one graph reported.
type walkOutcome struct {
	report *oras.VerifyGraphReport
	// remembered are the nodes that were skipped because they failed in an
	// earlier walk.
	remembered map[descKey]checkFinding
}

// checkOutcome is what the walks of one artifact, or of one layout, found.
type checkOutcome struct {
	// seen holds the digests that passed.
	seen     map[digest.Digest]bool
	failures []checkFinding
	warnings []checkFinding
}

// graphWalk records how the nodes of a graph are reached while it is checked.
// This tells a subject that is simply not in the target from a node that the
// artifact needs and is missing, and finds the layers that are not stored in
// the target.
type graphWalk struct {
	root digest.Digest

	mu sync.Mutex
	// bySubject and byOther record how each digest was reached: through a
	// subject edge, or through any other edge. They are written when the
	// parent is read, which always happens before the child is checked.
	bySubject map[digest.Digest]bool
	byOther   map[digest.Digest]bool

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

// newGraphWalk returns a walk of the graph under root. An empty root is for a
// layout, which has no single root.
func newGraphWalk(root digest.Digest) *graphWalk {
	w := &graphWalk{
		root:      root,
		bySubject: make(map[digest.Digest]bool),
		byOther:   make(map[digest.Digest]bool),
		foreign:   make(map[digest.Digest]bool),
	}
	if root != "" {
		w.byOther[root] = true
	}
	return w
}

// markRequired records digests that are reached by an edge other than a subject.
func (w *graphWalk) markRequired(digests ...digest.Digest) {
	w.mu.Lock()
	defer w.mu.Unlock()
	for _, d := range digests {
		if d != "" {
			w.byOther[d] = true
		}
	}
}

func (w *graphWalk) foreignCount() int {
	w.mu.Lock()
	defer w.mu.Unlock()
	return len(w.foreign)
}

// findSuccessors reads a manifest or index, checks that its body matches the
// media type of the descriptor that points to it, and returns every node it
// references, including its config and its subject. Other nodes have no
// successors and are checked by reading them in full.
func (w *graphWalk) findSuccessors(ctx context.Context, fetcher content.Fetcher, desc ocispec.Descriptor) ([]ocispec.Descriptor, error) {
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
	w.mu.Lock()
	defer w.mu.Unlock()
	for _, node := range successors {
		w.byOther[node.Digest] = true
		if descriptor.IsForeignLayer(node) {
			w.foreign[node.Digest] = true
		}
	}
	if subject != nil {
		w.bySubject[subject.Digest] = true
		// A referrer's subject points back at a node that was already checked.
		// Walking it again would let that node's result depend on the referrer.
		if !w.skipSubjects[subject.Digest] {
			successors = append(successors, *subject)
		}
	}
	return successors, nil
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

// checkManifestShape compares the body of a manifest with the media type of the
// descriptor that points to it. The mediaType field of a manifest is optional,
// so when it is absent the shape of the body decides: an index has manifests,
// an image manifest has a config or blobs.
func checkManifestShape(mediaType string, body []byte) error {
	var fields manifestFields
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

// isAbsentSubject reports whether a failed node is a subject that is simply
// not in the target. The OCI image spec allows that, so it is only a warning.
// A subject that is present but fails, a node that is also reached another way,
// and every artifact that was asked for are always failures.
func (w *graphWalk) isAbsentSubject(f checkFinding) bool {
	if f.class != classMissing || f.desc.Digest == w.root || w.required[f.desc.Digest] {
		return false
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.bySubject[f.desc.Digest] && !w.byOther[f.desc.Digest]
}

// outcome turns the results of walks into verified nodes, failures and
// warnings. Nodes skipped because they were already verified count as
// verified. Nodes skipped because they failed in an earlier walk count as
// failures. A subject that is absent is a warning. local tells that the nodes
// were read from a layout.
func (w *graphWalk) outcome(local bool, results ...walkOutcome) checkOutcome {
	out := checkOutcome{seen: make(map[digest.Digest]bool)}
	failed := make(map[descKey]bool)
	warned := make(map[digest.Digest]bool)
	add := func(finding checkFinding) {
		if w.isAbsentSubject(finding) {
			if !warned[finding.desc.Digest] {
				warned[finding.desc.Digest] = true
				out.warnings = append(out.warnings, finding)
			}
			return
		}
		if finding.desc.Digest != "" {
			if failed[keyOf(finding.desc)] {
				return
			}
			failed[keyOf(finding.desc)] = true
		}
		out.failures = append(out.failures, finding)
	}
	for _, result := range results {
		if report := result.report; report != nil {
			for _, desc := range report.Verified {
				if desc.Digest != "" {
					out.seen[desc.Digest] = true
				}
			}
			for _, desc := range report.Skipped {
				if _, remembered := result.remembered[keyOf(desc)]; !remembered && desc.Digest != "" {
					out.seen[desc.Digest] = true
				}
			}
			for _, node := range report.Failed {
				add(checkFinding{desc: node.Descriptor, class: classify(node.Err, local), err: node.Err})
			}
		}
		for _, finding := range result.remembered {
			add(finding)
		}
	}
	for _, finding := range out.failures {
		delete(out.seen, finding.desc.Digest)
	}
	sortFindings(out.failures)
	sortFindings(out.warnings)
	return out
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

// verifier walks graphs and reports the progress of each node to its status
// handler. It prints nothing itself.
type verifier struct {
	// src is the source, whose reads are reported as progress.
	src         content.ReadOnlyStorage
	status      status.CheckHandler
	concurrency int
	// known holds the blobs that are already verified, so that a blob shared by
	// several walks is read once.
	known *oras.VerifiedSet
	// remembered reports the finding of a node that already failed in an earlier
	// walk. Such a node is not read again. It may be nil.
	remembered func(node ocispec.Descriptor) (checkFinding, bool)
}

// walk verifies the graph under root. A failing node does not stop the walk, and
// the result is returned even when the walk stops with an error.
func (v *verifier) walk(ctx context.Context, w *graphWalk, root ocispec.Descriptor) (walkOutcome, error) {
	var mu sync.Mutex
	result := walkOutcome{remembered: make(map[descKey]checkFinding)}
	report, err := oras.VerifyGraph(ctx, v.src, root, oras.VerifyGraphOptions{
		Concurrency:    v.concurrency,
		KnownVerified:  v.known,
		FindSuccessors: w.findSuccessors,
		PreVerify: func(ctx context.Context, node ocispec.Descriptor) error {
			if v.remembered != nil {
				if finding, ok := v.remembered(node); ok {
					mu.Lock()
					result.remembered[keyOf(node)] = finding
					mu.Unlock()
					if err := v.status.PostCheck(ctx, node, finding.err); err != nil {
						return err
					}
					return oras.SkipNode
				}
			}
			return v.status.PreCheck(ctx, node)
		},
		PostVerify:      v.status.PostCheck,
		OnVerifySkipped: v.status.OnCheckSkipped,
	})
	result.report = report
	return result, err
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

// checkSession is the state shared by every tag of one check.
type checkSession struct {
	src         oras.ReadOnlyTarget
	repository  string
	isLayout    bool
	out         checkOutput
	resolveOpts oras.ResolveOptions

	verifier *verifier
	// stop stops the progress display; nil once it has been stopped.
	stop status.StopTrackSourceFunc

	mu sync.Mutex
	// remembered holds missing, corrupt and invalid nodes. A node that could
	// not be checked is left out, so a later tag can try it again.
	remembered map[descKey]checkFinding
	// referrers is set when --include-referrers was requested.
	referrers *referrerCheck
	// requested are the artifacts the user asked for, by manifest digest.
	requested map[digest.Digest]bool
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
	byDesc := make(map[descKey]int)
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
		key := keyOf(desc)
		if i, ok := byDesc[key]; ok {
			items[i].tags = addCheckTag(items[i].tags, ref)
			if items[i].index == nil {
				items[i].index = index
			}
			continue
		}
		byDesc[key] = len(items)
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

// unresolved is the result of a tag that does not resolve.
func (s *checkSession) unresolved(item resolvedRef) model.CheckedArtifact {
	finding := checkFinding{path: item.ref, class: classUnchecked, err: fmt.Errorf("failed to resolve %q: %w", item.ref, item.err)}
	if errors.Is(item.err, errdef.ErrNotFound) {
		finding.class = classMissing
	}

	return model.CheckedArtifact{
		Reference:   s.repository + ":" + item.ref,
		Tags:        []string{item.ref},
		CheckResult: newCheckResult(true, 0, 0, []checkFinding{finding}, nil),
	}
}

// verify checks one artifact. Tags run one after another: VerifyGraph is
// already concurrent inside a tag, and a shared VerifiedSet must not be used
// from two walks at once. A missing, corrupt or invalid node remembered from
// an earlier tag is not fetched again. Skipping it leaves it out of the
// report's failures, so those failures are added back by the outcome.
func (s *checkSession) verify(ctx context.Context, item resolvedRef) (model.CheckedArtifact, error) {
	w := newGraphWalk(item.desc.Digest)
	outcome, err := s.walk(ctx, w, item.desc)
	failures, warnings, seen := outcome.failures, outcome.warnings, outcome.seen
	var referrerCount *int
	var notes []string
	// Referrers are checked only after the artifact walk has finished, so a
	// failure while listing them cannot change what the artifact's own walk found.
	if err == nil && s.referrers != nil {
		w.required = s.requested
		w.skipSubjects = checkedSubjects(item.desc.Digest, seen, failures, warnings)
		count, refFailures, refWarnings, refErr := s.checkReferrers(ctx, w, item.desc, seen)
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
		warnings = mergeFindings(nil, warnings, refWarnings)
		sortFindings(failures)
		sortFindings(warnings)
		referrerCount = &count
		err = refErr
	}

	s.remember(failures, warnings)

	result := newCheckResult(err == nil, len(seen), w.foreignCount(), failures, warnings)
	result.Referrers, result.Notes = referrerCount, notes
	return model.CheckedArtifact{
		Reference:   s.repository + "@" + item.desc.Digest.String(),
		Tags:        item.tags,
		MediaType:   item.desc.MediaType,
		Digest:      item.desc.Digest.String(),
		Size:        item.desc.Size,
		CheckResult: result,
	}, err
}

// walk checks desc and the nodes it references.
func (s *checkSession) walk(ctx context.Context, w *graphWalk, desc ocispec.Descriptor) (checkOutcome, error) {
	result, err := s.verifier.walk(ctx, w, desc)
	return w.outcome(s.isLayout, result), err
}

// lookup returns the finding remembered for a node that failed in an earlier tag.
func (s *checkSession) lookup(node ocispec.Descriptor) (checkFinding, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	finding, ok := s.remembered[keyOf(node)]
	return finding, ok
}

// stopProgress stops the progress display, so that the result is not drawn over
// it. It is safe to call more than once.
func (s *checkSession) stopProgress() {
	if s.stop != nil {
		_ = s.stop()
		s.stop = nil
	}
}

// remember keeps failures that will still be failures if another tag tries
// the same node. A node that could not be checked is not kept.
func (s *checkSession) remember(groups ...[]checkFinding) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, findings := range groups {
		for _, finding := range findings {
			if finding.desc.Digest == "" || finding.class == classUnchecked || finding.contextOnly {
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

// render stops the progress display, so that the summary is not drawn over it,
// and reports the artifacts.
func (s *checkSession) render(complete bool, artifacts []model.CheckedArtifact) error {
	s.stopProgress()
	check := &model.Check{OK: complete, Complete: complete, Artifacts: artifacts}
	for _, artifact := range artifacts {
		check.OK = check.OK && artifact.OK
	}
	return s.out.report(check)
}

// stoppedError says that a check ended before it finished, and why. The result
// that was found so far has been rendered as incomplete.
func stoppedError(why error) error {
	return fmt.Errorf("check stopped before it finished: %w", why)
}

// checkTags is the tag to record for a reference. A digest has none.
func checkTags(ref string) []string {
	if isDigestReference(ref) {
		return []string{}
	}
	return []string{ref}
}

// addCheckTag appends ref when it is a tag that is not already listed.
func addCheckTag(tags []string, ref string) []string {
	if isDigestReference(ref) || slices.Contains(tags, ref) {
		return tags
	}
	return append(tags, ref)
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
		return "", nil, errDigestInList(raw)
	}
	for _, tag := range parts[1:] {
		if tag == "" {
			return "", nil, fmt.Errorf("empty tag in reference %q", raw)
		}
		if strings.Contains(tag, "@") || isDigestReference(tag) {
			return "", nil, errDigestInList(raw)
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
			return "", nil, errDigestInList(raw)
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
		return "", false, errDigestInList(raw)
	}
	before := raw[:idx]
	if _, tag, err := fileref.Parse(before, ""); err == nil && strings.Contains(tag, ",") {
		return "", false, errDigestInList(raw)
	}
	if strings.HasSuffix(before, ",") {
		return "", false, errDigestInList(raw)
	}
	return raw, true, nil
}

func errDigestInList(raw string) error {
	return fmt.Errorf("a digest cannot be given in a list of references: %q", raw)
}

func isDigestReference(ref string) bool {
	_, err := digest.Parse(strings.TrimPrefix(ref, "@"))
	return err == nil
}

// layoutOutcome is what checking a whole layout found.
type layoutOutcome struct {
	verified int
	// foreign is the number of foreign layers, which are not stored in the
	// layout and so are not checked.
	foreign int
	// failures are the failed nodes and the problems of the layout itself.
	failures  []checkFinding
	warnings  []checkFinding
	leftovers []oci.LayoutFinding
	// unreferenced is nil when unreferenced blobs are not checked.
	unreferenced *int
	// stopped is why the check ended before it finished, if it did.
	stopped error
}

// check is the output model of a whole layout. A check that stopped is
// incomplete.
func (o layoutOutcome) check(path string) *model.Check {
	var nodeFailures, layoutProblems []checkFinding
	for _, f := range o.failures {
		if f.desc.Digest != "" {
			nodeFailures = append(nodeFailures, f)
		} else {
			layoutProblems = append(layoutProblems, f)
		}
	}
	complete := o.stopped == nil
	result := newCheckResult(complete, o.verified, o.foreign, nodeFailures, o.warnings)
	result.OK = result.OK && len(layoutProblems) == 0
	layout := &model.CheckedLayout{
		Path:         path,
		CheckResult:  result,
		Problems:     modelFindings(layoutProblems),
		Leftovers:    []model.CheckLeftover{},
		Unreferenced: o.unreferenced,
	}
	for _, lf := range o.leftovers {
		layout.Leftovers = append(layout.Leftovers, model.CheckLeftover{Path: lf.Path, Modified: lf.ModTime})
	}
	return &model.Check{OK: result.OK, Complete: complete, Artifacts: []model.CheckedArtifact{}, Layout: layout}
}

// newCheckResult is the result of checking one artifact or one layout.
func newCheckResult(complete bool, verified, skipped int, failures, warnings []checkFinding) model.CheckResult {
	result := model.NewCheckResult()
	result.Verified = verified
	result.Skipped = skipped
	result.Failures = modelFindings(failures)
	result.Warnings = modelFindings(warnings)
	result.OK = complete && len(failures) == 0
	return result
}

// modelFindings converts findings for the formatted output, always as a list.
func modelFindings(findings []checkFinding) []model.CheckFinding {
	out := make([]model.CheckFinding, 0, len(findings))
	for _, f := range findings {
		finding := model.CheckFinding{
			Class:     checkClassNames[f.class],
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

// layoutChecker checks a whole OCI image layout, a directory or a tar archive.
type layoutChecker struct {
	path        string
	concurrency int
	status      status.CheckHandler
	// stop stops the progress display; nil before the walk starts and once it
	// has been stopped.
	stop status.StopTrackSourceFunc
}

func (lc *layoutChecker) stopProgress() {
	if lc.stop != nil {
		_ = lc.stop()
		lc.stop = nil
	}
}

// track starts the progress display for reads from src. It runs before
// anything reports a node, including when index.json is unusable and nothing
// is walked.
func (lc *layoutChecker) track(src content.ReadOnlyStorage) (content.ReadOnlyStorage, error) {
	tracked, stop, err := lc.status.TrackSource(src)
	if err != nil {
		return nil, err
	}
	lc.stop = stop
	return tracked, nil
}

// walk checks every manifest listed in index.json, sharing known across them so
// that a blob shared by several manifests is read once. A walk that stops early
// returns what it checked so far with the error.
func (lc *layoutChecker) walk(ctx context.Context, src content.ReadOnlyStorage, manifests []ocispec.Descriptor, known *oras.VerifiedSet) (checkOutcome, int, error) {
	v := &verifier{src: src, status: lc.status, concurrency: lc.concurrency, known: known}
	w := newGraphWalk("")
	// Every entry listed directly in index.json is required even if another
	// manifest also points to it as a subject.
	for _, desc := range manifests {
		w.markRequired(desc.Digest)
	}
	var (
		outcomes []walkOutcome
		stopErr  error
	)
	for _, root := range manifests {
		outcome, err := v.walk(ctx, w, root)
		outcomes = append(outcomes, outcome)
		if err != nil {
			stopErr = err
			break
		}
	}
	return w.outcome(true, outcomes...), w.foreignCount(), stopErr
}

// checkTar checks every entry in index.json of an OCI image layout tar archive
// without extracting it. Unreferenced blobs are not checked in an archive.
func (lc *layoutChecker) checkTar(ctx context.Context) (layoutOutcome, error) {
	layout, err := newCheckLayout(lc.path)
	if err != nil {
		return layoutOutcome{}, err
	}
	tracked, err := lc.track(layout)
	if err != nil {
		// The tracking error is reported as a stopped check, not a checker error.
		return layoutOutcome{stopped: err}, nil //nolint:nilerr
	}
	walked, foreign, err := lc.walk(ctx, tracked, layout.manifests, oras.NewVerifiedSet())
	outcome := layoutOutcome{
		verified: len(walked.seen),
		foreign:  foreign,
		failures: walked.failures,
		warnings: walked.warnings,
		stopped:  err,
	}
	if err != nil {
		// Preserve partial findings; the walk error is reported as a stopped check.
		return outcome, nil //nolint:nilerr
	}
	if f := checkTarOCILayout(lc.path); f != nil {
		outcome.failures = append(outcome.failures, *f)
	}
	sortFindings(outcome.failures)
	return outcome, nil
}

// checkDir checks a whole OCI image layout directory by combining oci.Verify,
// which sweeps blobs/, the layout files and reachability, with the manifest
// graph walk on every entry in index.json.
func (lc *layoutChecker) checkDir(ctx context.Context) (layoutOutcome, error) {
	fsys := os.DirFS(lc.path)
	report, err := oci.Verify(ctx, fsys, oci.VerifyOptions{Concurrency: lc.concurrency})
	if err != nil {
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			return layoutOutcome{stopped: err}, nil
		}
		return layoutOutcome{}, fmt.Errorf("%q is not an OCI image layout: %w", lc.path, err)
	}

	// Seed the verified set with the blobs oci.Verify already hashed, using their
	// sizes on disk, so the manifest walk skips re-reading intact layers while
	// still catching descriptor size mismatches.
	known := oras.NewVerifiedSet()
	seeded := make(map[digest.Digest]ocispec.Descriptor, len(report.Verified))
	for _, entry := range report.Verified {
		dgst, ok := blobPathDigest(entry.Path)
		if !ok {
			continue
		}
		if info, err := fs.Stat(fsys, entry.Path); err == nil {
			desc := ocispec.Descriptor{Digest: dgst, Size: info.Size()}
			known.Add(desc)
			seeded[dgst] = desc
		}
	}

	var (
		checked            checkOutcome
		foreign            int
		invalidIndexDigest bool
	)

	// Track before index.json is read, so that the blobs oci.Verify hashed are
	// still shown when there is no usable index.json to walk.
	tracked, err := lc.track(oci.NewStorageFromFS(fsys))
	if err != nil {
		// Preserve the stopped check as an outcome rather than a checker error.
		return layoutOutcome{stopped: err}, nil //nolint:nilerr
	}

	if manifests, ok := readLayoutIndex(lc.path); ok {
		for _, desc := range manifests {
			if desc.Digest.Validate() != nil {
				invalidIndexDigest = true
			}
		}
		checked, foreign, err = lc.walk(ctx, tracked, manifests, known)
		if err != nil {
			// Preserve partial findings from the walk and report its stopping error.
			//nolint:nilerr
			return layoutOutcome{
				verified: len(checked.seen),
				foreign:  foreign,
				failures: checked.failures,
				warnings: checked.warnings,
				stopped:  err,
			}, nil
		}
	}

	outcome := layoutOutcome{foreign: foreign, failures: checked.failures, warnings: checked.warnings}
	failed := make(map[digest.Digest]bool)
	for _, finding := range checked.failures {
		if finding.desc.Digest != "" {
			failed[finding.desc.Digest] = true
		}
	}

	// Entries oci.Verify found wrong, or could not check, that the walk did not
	// report. A blob that was wrong is also shown as failed.
	seenPath := make(map[string]bool)
	for _, group := range []struct {
		entries   []oci.VerifyEntry
		unchecked bool
	}{{report.Failed, false}, {report.Unverifiable, true}} {
		for _, entry := range group.entries {
			finding := checkFinding{path: entry.Path, class: classUnchecked, err: entry.Reason}
			if !group.unchecked {
				finding.class = classify(entry.Reason, true)
			}

			if dgst, ok := blobPathDigest(entry.Path); ok {
				if failed[dgst] {
					continue
				}

				failed[dgst] = true
				finding.desc, finding.path = ocispec.Descriptor{Digest: dgst}, ""
				if !group.unchecked {
					if err := lc.status.PostCheck(ctx, finding.desc, entry.Reason); err != nil {
						return layoutOutcome{}, err
					}
				}
			} else if key := entry.Path + "\x00" + entry.Reason.Error(); seenPath[key] ||
				// The walk already reports an invalid digest in index.json.
				(entry.Path == ocispec.ImageIndexFile && errors.Is(entry.Reason, errdef.ErrInvalidDigest) && invalidIndexDigest) {
				continue
			} else {
				seenPath[key] = true
			}
			outcome.failures = append(outcome.failures, finding)
		}
	}

	// A layout file with no modification time is invalid. Any other file that is
	// not part of the layout is left over.
	for _, lf := range report.Layout {
		if lf.ModTime.IsZero() {
			outcome.failures = append(outcome.failures, checkFinding{path: lf.Path, class: classInvalid, err: lf.Reason})
		} else {
			outcome.leftovers = append(outcome.leftovers, lf)
		}
	}

	sort.Slice(outcome.leftovers, func(i, j int) bool {
		return outcome.leftovers[i].Path < outcome.leftovers[j].Path
	})

	// A blob that matched its path digest on disk may still have failed the
	// manifest walk, for example for a wrong descriptor size or an invalid
	// manifest, so a failed digest is not verified.
	verified := make([]digest.Digest, 0, len(checked.seen))
	for dgst := range checked.seen {
		if !failed[dgst] {
			verified = append(verified, dgst)
		}
	}

	sort.Slice(verified, func(i, j int) bool { return verified[i] < verified[j] })
	for _, dgst := range verified {
		desc, ok := seeded[dgst]
		if !ok {
			desc = ocispec.Descriptor{Digest: dgst}
		}

		// A node the walk already showed is not shown again.
		if err := lc.status.OnCheckSkipped(ctx, desc); err != nil {
			return layoutOutcome{}, err
		}
	}

	outcome.verified = len(verified)

	// Blobs oci.Verify hashed that no manifest in the walk reached, such as
	// unreferenced blobs, are not nodes of the walk but are still intact.
	leftover := make([]digest.Digest, 0, len(seeded))
	for dgst := range seeded {
		if !checked.seen[dgst] && !failed[dgst] {
			leftover = append(leftover, dgst)
		}
	}
	sort.Slice(leftover, func(i, j int) bool { return leftover[i] < leftover[j] })
	for _, dgst := range leftover {
		if err := lc.status.OnCheckSwept(ctx, seeded[dgst]); err != nil {
			return layoutOutcome{}, err
		}
	}

	unreferenced := 0

	for _, entry := range report.Unreferenced {
		if dgst, ok := blobPathDigest(entry.Path); ok && failed[dgst] {
			continue
		}
		unreferenced++
	}

	outcome.unreferenced = &unreferenced
	sortFindings(outcome.failures)
	sortFindings(outcome.warnings)
	return outcome, nil
}

// manifestFields are the fields that tell a manifest from an index.
type manifestFields struct {
	MediaType string          `json:"mediaType"`
	Manifests json.RawMessage `json:"manifests"`
	Config    json.RawMessage `json:"config"`
	Layers    json.RawMessage `json:"layers"`
	Blobs     json.RawMessage `json:"blobs"`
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

// Resolve finds a manifest in the top-level index by its tag, or by its digest.
// A digest that is not listed in the top-level index, such as a manifest nested
// in an index, is looked up in the blob storage.
func (l *checkLayout) Resolve(ctx context.Context, reference string) (ocispec.Descriptor, error) {
	// A digest reference is resolved by digest only. A manifest whose ref.name
	// annotation happens to look like a digest must not shadow the content the
	// caller pinned: that content may be missing or corrupt.
	if dgst, ok := digestReference(reference); ok {
		// The last match wins, as it does when oras-go loads the index.
		for i := len(l.manifests) - 1; i >= 0; i-- {
			if l.manifests[i].Digest == dgst {
				return l.manifests[i], nil
			}
		}
		return l.resolveBlob(ctx, dgst)
	}
	// The last match wins, as it does when oras-go loads the index.
	for i := len(l.manifests) - 1; i >= 0; i-- {
		desc := l.manifests[i]
		if desc.Annotations[ocispec.AnnotationRefName] == reference {
			return desc, nil
		}
	}
	return ocispec.Descriptor{}, fmt.Errorf("%s: %w", reference, errdef.ErrNotFound)
}

// digestReference returns the digest named by reference, either as a bare
// digest or in the form of <name>@<digest>. An --oci-layout-path reference in
// the latter form is not split when it is parsed.
func digestReference(reference string) (digest.Digest, bool) {
	if dgst, err := digest.Parse(reference); err == nil {
		return dgst, true
	}
	if idx := strings.LastIndex(reference, "@"); idx > 0 {
		if dgst, err := digest.Parse(reference[idx+1:]); err == nil {
			return dgst, true
		}
	}
	return "", false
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
	var fields manifestFields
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

// readLayoutIndex returns the manifests listed in the index.json of a layout
// directory. It reports false if the index cannot be read, in which case the
// layout sweep reports it.
func readLayoutIndex(layoutPath string) ([]ocispec.Descriptor, bool) {
	raw, err := os.ReadFile(filepath.Join(layoutPath, ocispec.ImageIndexFile))
	if err != nil {
		return nil, false
	}
	var index ocispec.Index
	if err := json.Unmarshal(raw, &index); err != nil {
		return nil, false
	}
	return index.Manifests, true
}

func checkTarOCILayout(layoutPath string) *checkFinding {
	invalid := func(err error) *checkFinding {
		return &checkFinding{path: ocispec.ImageLayoutFile, class: classInvalid, err: err}
	}
	data, err := readTarFile(layoutPath, ocispec.ImageLayoutFile)
	if err != nil {
		if errors.Is(err, errdef.ErrNotFound) {
			err = errdef.ErrNotFound
		}
		return invalid(err)
	}
	var layout ocispec.ImageLayout
	if err := json.Unmarshal(data, &layout); err != nil {
		return invalid(err)
	}
	if layout.Version != ocispec.ImageLayoutVersion {
		return invalid(fmt.Errorf("imageLayoutVersion %q: expected %q", layout.Version, ocispec.ImageLayoutVersion))
	}
	return nil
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
