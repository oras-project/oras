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
	"errors"
	"fmt"
	"io"
	"log/slog"
	"slices"
	"strings"
	"sync"

	"github.com/opencontainers/go-digest"
	ocispec "github.com/opencontainers/image-spec/specs-go/v1"
	"github.com/oras-project/oras-go/v3"
	"github.com/oras-project/oras-go/v3/content"
	"github.com/oras-project/oras-go/v3/registry"
	"github.com/oras-project/oras-go/v3/registry/remote"
	"github.com/oras-project/oras-go/v3/registry/remote/auth"
	"github.com/spf13/cobra"
	"oras.land/oras/cmd/oras/internal/argument"
	"oras.land/oras/cmd/oras/internal/command"
	"oras.land/oras/cmd/oras/internal/display"
	"oras.land/oras/cmd/oras/internal/display/metadata"
	"oras.land/oras/cmd/oras/internal/display/metadata/model"
	"oras.land/oras/cmd/oras/internal/display/status"
	oerrors "oras.land/oras/cmd/oras/internal/errors"
	"oras.land/oras/cmd/oras/internal/option"
	"oras.land/oras/internal/copyutil"
	"oras.land/oras/internal/descriptor"
	"oras.land/oras/internal/docker"
	"oras.land/oras/internal/graph"
	"oras.land/oras/internal/listener"
	"oras.land/oras/internal/registryutil"
)

type copyOptions struct {
	option.Common
	option.Platforms
	option.BinaryTarget
	option.Terminal
	option.Concurrency
	option.DeprecatedVerbose

	recursive     bool
	referrersOnly bool
	artifactType  string
	force         bool
	extraRefs     []string
}

func copyCmd() *cobra.Command {
	var opts copyOptions
	cmd := &cobra.Command{
		Use:     "cp [flags] <from>{:<tag>|@<digest>} <to>[:<tag>[,<tag>][...]]",
		Aliases: []string{"copy"},
		Short:   "Copy artifacts from one target to another",
		Long:    `Copy artifacts from one target to another. When copying an image index, all of its manifests will be copied`,
		Example: `  # Copy an artifact between registries
  oras cp localhost:5000/net-monitor:v1 localhost:6000/net-monitor-copy:v1

  # Download an artifact into an OCI image layout folder
  oras cp --to-oci-layout localhost:5000/net-monitor:v1 ./downloaded:v1

  # Upload an artifact from an OCI image layout folder
  oras cp --from-oci-layout ./to-upload:v1 localhost:5000/net-monitor:v1

  # Upload an artifact from an OCI layout tar archive
  oras cp --from-oci-layout ./to-upload.tar:v1 localhost:5000/net-monitor:v1

  # Copy an artifact and its referrers
  oras cp --include-referrers localhost:5000/net-monitor:v1 localhost:6000/net-monitor-copy:v1

  # Copy an artifact and referrers using specific methods for the Referrers API
  oras cp --include-referrers --from-distribution-spec v1.1-referrers-api --to-distribution-spec v1.1-referrers-tag \
    localhost:5000/net-monitor:v1 localhost:6000/net-monitor-copy:v1

  # Copy only the referrers of an artifact, without the artifact itself
  oras cp --referrers-only localhost:5000/net-monitor:v1 localhost:6000/net-monitor-copy

  # Copy only the referrers of a certain artifact type, without the artifact itself
  oras cp --referrers-only --artifact-type application/vnd.cncf.notary.signature localhost:5000/net-monitor:v1 localhost:6000/net-monitor-copy

  # Copy certain platform of an artifact
  oras cp --platform linux/arm/v5 localhost:5000/net-monitor:v1 localhost:6000/net-monitor-copy:v1

  # Copy certain platforms of an artifact
  oras cp --platform linux/amd64,linux/arm64,linux/arm/v7 localhost:5000/net-monitor:v1 localhost:6000/net-monitor-copy:v1

  # Copy an artifact with multiple tags
  oras cp localhost:5000/net-monitor:v1 localhost:6000/net-monitor-copy:tag1,tag2,tag3

  # Copy an artifact with multiple tags with concurrency tuned
  oras cp --concurrency 10 localhost:5000/net-monitor:v1 localhost:5000/net-monitor-copy:tag1,tag2,tag3

  # Copy a multi-arch image to a destination that may be partially populated (e.g. a registry cache)
  oras cp --force localhost:5000/net-monitor:v1 localhost:6000/net-monitor-copy:v1`,
		Args: oerrors.CheckArgs(argument.Exactly(2), "the source and destination for copying"),
		PreRunE: func(cmd *cobra.Command, args []string) error {
			opts.From.RawReference = args[0]
			opts.To.RawReference, opts.extraRefs = opts.To.SplitTaggedReference(args[1])
			err := option.Parse(cmd, &opts)
			if err != nil {
				return err
			}
			if err := opts.To.ValidateOCILayoutReference(); err != nil {
				return err
			}
			if opts.extraRefs, err = opts.To.ParseExtraTags(opts.extraRefs); err != nil {
				return err
			}
			if err := oerrors.CheckMutuallyExclusiveFlags(cmd.Flags(), "referrers-only", "include-referrers"); err != nil {
				return err
			}
			if err := oerrors.CheckMutuallyExclusiveFlags(cmd.Flags(), "referrers-only", "recursive"); err != nil {
				return err
			}
			if opts.referrersOnly && len(opts.Platforms.Platforms) > 1 {
				return &oerrors.Error{
					Err:            errors.New("--referrers-only cannot be used with more than one platform"),
					Recommendation: "use a single --platform value to copy the referrers of a specific platform",
				}
			}
			if opts.artifactType != "" && !opts.referrersOnly {
				return errors.New("--artifact-type must be used in conjunction with --referrers-only")
			}
			opts.DisableTTY(opts.Debug, false)
			return nil
		},
		RunE: func(cmd *cobra.Command, _ []string) error {
			opts.Printer.Verbose = opts.Verbose
			return runCopy(cmd, &opts)
		},
	}
	cmd.Flags().BoolVar(&opts.recursive, "include-referrers", false, "copy the artifact and its referrers (e.g., attestations, SBOMs)")
	option.MarkPreview(cmd.Flags(), "include-referrers")
	cmd.Flags().BoolVarP(&opts.recursive, "recursive", "r", false, "copy the artifact and its referrer artifacts")
	_ = cmd.Flags().MarkDeprecated("recursive", "use --include-referrers instead")
	cmd.Flags().BoolVar(&opts.referrersOnly, "referrers-only", false, "copy only the referrers of the artifact, without the artifact itself; the destination is not tagged")
	option.MarkPreview(cmd.Flags(), "referrers-only")
	cmd.Flags().StringVar(&opts.artifactType, "artifact-type", "", "copy only referrers of this artifact type; requires --referrers-only")
	option.MarkPreview(cmd.Flags(), "artifact-type")
	cmd.Flags().BoolVarP(&opts.force, "force", "", false, "force a deep traversal of the destination graph before tagging the root; useful when the destination is partially populated (e.g. by a registry cache)")
	opts.EnableDistributionSpecFlag()
	option.ApplyFlags(&opts, cmd.Flags())
	return oerrors.Command(cmd, &opts.BinaryTarget)
}

func runCopy(cmd *cobra.Command, opts *copyOptions) error {
	ctx, logger := command.GetLogger(cmd, &opts.Common)

	// Prepare source
	var src oras.ReadOnlyGraphTarget
	src, err := opts.From.NewReadonlyTarget(ctx, opts.Common, logger)
	if err != nil {
		return err
	}
	if err := opts.EnsureSourceTargetReferenceNotEmpty(cmd); err != nil {
		return err
	}
	if opts.recursive || opts.referrersOnly {
		var targetPlatform *ocispec.Platform
		if len(opts.Platforms.Platforms) == 1 {
			targetPlatform = opts.Platforms.Platforms[0]
		}
		src, err = scopeBackupReferrers(ctx, logger, src, opts.From, targetPlatform, opts.referrersOnly)
		if err != nil {
			return err
		}
	}

	// Prepare destination
	dst, err := opts.To.NewTarget(opts.Common, logger)
	if err != nil {
		return err
	}
	ctx = registryutil.WithScopeHint(ctx, dst, auth.ActionPull, auth.ActionPush)
	statusHandler, metadataHandler := display.NewCopyHandler(opts.Printer, opts.TTY, dst)

	// Check if multiple platforms are specified
	if len(opts.Platforms.Platforms) > 1 {
		// Handle multiple platforms - copy manifests that match the specified platforms
		return copyMultiplePlatforms(ctx, logger, statusHandler, metadataHandler, src, dst, opts)
	}

	// Handle single platform or recursive mode
	return copyAndFinalize(ctx, logger, statusHandler, metadataHandler, src, dst, opts, true)
}

func copyAndFinalize(ctx context.Context, logger *slog.Logger, statusHandler status.CopyHandler, metadataHandler metadata.CopyHandler, src oras.ReadOnlyGraphTarget, dst oras.GraphTarget, opts *copyOptions, rootInSource bool) error {
	warnIfCopyReplacesIndex(ctx, logger, src, dst, opts)
	desc, summary, err := doCopy(ctx, logger, statusHandler, src, dst, opts)
	if err != nil {
		return err
	}

	if rootInSource {
		// correct source digest
		updateSourceDigestDisplay(&opts.From, desc.Digest)
	}
	if opts.referrersOnly {
		if opts.To.Reference != "" || len(opts.extraRefs) != 0 {
			logger.Warn("the destination is not tagged with --referrers-only; the tags in the destination reference are ignored")
		}
		// The destination is not tagged, so do not display the tag.
		opts.To.RawReference = opts.To.Path
	}

	// Scripts parse the lines that follow, so the summary goes before them.
	if err := metadataHandler.OnCopySummarized(&opts.BinaryTarget, summary); err != nil {
		return err
	}
	if err := metadataHandler.OnCopied(&opts.BinaryTarget, desc); err != nil {
		return err
	}

	// The subject is not copied with --referrers-only, so there is nothing to tag.
	if len(opts.extraRefs) != 0 && !opts.referrersOnly {
		tagNOpts := oras.DefaultTagNOptions
		tagNOpts.Concurrency = opts.Concurrency.Concurrency
		tagListener := listener.NewTaggedListener(opts.To.ExtraTagTarget(dst), opts.To.OnExtraTagged(metadataHandler.OnTagged))
		// Without a destination tag the content was copied untagged, so tag it by digest.
		srcReference := opts.To.Reference
		if srcReference == "" {
			srcReference = desc.Digest.String()
		}
		if _, err = oras.TagN(ctx, tagListener, srcReference, opts.extraRefs, tagNOpts); err != nil {
			return err
		}
	}

	return metadataHandler.Render()
}

// updateSourceDigestDisplay updates from.RawReference when a digest source
// resolved to a different digest (for example, selecting a single platform from
// a multi-platform index).
func updateSourceDigestDisplay(from *option.Target, resolved digest.Digest) {
	if from.Type == option.TargetTypeOCILayout && !from.IsOCILayout {
		if dgst, err := digest.Parse(from.Reference); err == nil {
			if dgst != resolved {
				from.RawReference = resolved.String()
			}
			return
		}
		if name, dgst, ok := option.SplitNameDigest(from.Reference); ok && dgst != resolved.String() {
			from.RawReference = fmt.Sprintf("%s@%s", name, resolved.String())
		}
		return
	}
	if dgst, err := digest.Parse(from.Reference); err == nil && dgst != resolved {
		from.RawReference = fmt.Sprintf("%s@%s", from.Path, resolved.String())
	}
}

// warnIfCopyReplacesIndex warns for each destination tag, extra tags included,
// that points to a multi-platform index the copy replaces with a single
// manifest, as copying one platform with --platform does. Like the copy itself
// it resolves the source with the selected platform. Every lookup is advisory:
// a failure is logged at debug level and the copy goes on.
func warnIfCopyReplacesIndex(ctx context.Context, logger *slog.Logger, src oras.ReadOnlyTarget, dst oras.ReadOnlyTarget, opts *copyOptions) {
	if opts.referrersOnly {
		// No destination tag is updated.
		return
	}
	var tags []string
	if ref := opts.To.Reference; ref != "" {
		if _, err := digest.Parse(ref); err != nil {
			tags = append(tags, ref)
		}
	}
	for _, tag := range opts.extraRefs {
		tags = append(tags, opts.To.ExtraTagReference(tag))
	}
	if len(tags) == 0 {
		return
	}

	resolveOpts := oras.DefaultResolveOptions
	if len(opts.Platforms.Platforms) == 1 {
		resolveOpts.TargetPlatform = opts.Platforms.Platforms[0]
	}
	root, err := oras.Resolve(ctx, src, opts.From.Reference, resolveOpts)
	if err != nil {
		logger.Debug(fmt.Sprintf("failed to resolve source %q: %v", opts.From.Reference, err))
		return
	}
	if descriptor.IsIndex(root) {
		// Copying an index never narrows a destination tag.
		return
	}
	for _, tag := range tags {
		warnIfReplacingIndex(ctx, dst, tag, root, "copying", logger)
	}
}

// copyMultiplePlatforms handles copying when multiple platforms are specified
func copyMultiplePlatforms(ctx context.Context, logger *slog.Logger, statusHandler status.CopyHandler, metadataHandler metadata.CopyHandler, src oras.ReadOnlyGraphTarget, dst oras.GraphTarget, opts *copyOptions) error {
	// Resolve the source reference to get the root descriptor
	resolveOpts := oras.DefaultResolveOptions
	// We don't set TargetPlatform here since we want to get the full index/list
	root, err := oras.Resolve(ctx, src, opts.From.Reference, resolveOpts)
	if err != nil {
		return &oras.CopyError{Origin: oras.CopyErrorOriginSource, Err: err}
	}

	// Check if the resolved descriptor is an index/manifest list
	isIndex := root.MediaType == ocispec.MediaTypeImageIndex || root.MediaType == docker.MediaTypeManifestList
	if !isIndex {
		sourceReference := opts.From.RawReference
		if sourceReference == "" {
			sourceReference = opts.From.Reference
		}
		return &oerrors.Error{
			Err:            fmt.Errorf("%q is not an image index or a manifest list", sourceReference),
			Recommendation: "selecting multiple platforms requires a multi-platform source; use a single --platform value to copy a specific platform of an image",
		}
	}

	indexContent, index, kept, err := filterManifestByPlatform(ctx, src, root, opts)
	if err != nil {
		return err
	}

	selection := copyutil.PlatformSelection{Content: indexContent, Index: index, Kept: kept}
	switch mode, platform := selection.Mode(); mode {
	case copyutil.CopyRoot:
		// Preserve the original root so that its digest, referrers, and all
		// entries are kept.
		return copyAndFinalize(ctx, logger, statusHandler, metadataHandler, src, dst, opts, true)
	case copyutil.CopySinglePlatform:
		singleOpts := *opts
		singleOpts.Platforms.Platforms = []*ocispec.Platform{platform}
		return copyAndFinalize(ctx, logger, statusHandler, metadataHandler, src, dst, &singleOpts, true)
	default:
		// Perform multiple copies
		return doMultipleCopy(ctx, logger, statusHandler, metadataHandler, src, dst, opts, root, indexContent, kept)
	}
}

// filterManifestByPlatform returns the raw index bytes, the parsed index, and
// the positions of the entries that survive filtering.
func filterManifestByPlatform(ctx context.Context, src oras.ReadOnlyGraphTarget, root ocispec.Descriptor, opts *copyOptions) ([]byte, ocispec.Index, []int, error) {
	selection, err := copyutil.SelectPlatforms(ctx, src, root, opts.Platforms.Platforms)
	var unmatched *copyutil.UnmatchedPlatformsError
	if errors.As(err, &unmatched) {
		return nil, ocispec.Index{}, nil, &oerrors.Error{
			Err:            unmatched,
			Recommendation: fmt.Sprintf("available platforms in index: [%s]", strings.Join(unmatched.Available, ", ")),
		}
	}
	if err != nil {
		return nil, ocispec.Index{}, nil, err
	}
	return selection.Content, selection.Index, selection.Kept, nil
}

func doMultipleCopy(ctx context.Context, logger *slog.Logger, statusHandler status.CopyHandler, metadataHandler metadata.CopyHandler, src oras.ReadOnlyGraphTarget, dst oras.GraphTarget, opts *copyOptions, root ocispec.Descriptor, originalIndexContent []byte, kept []int) error {
	// The user-facing source reference is unchanged: only the reference used to
	// copy the subset index differs when the source was named by digest.
	filteredSource, reference, err := copyutil.SubsetSource(src, root, originalIndexContent, kept, opts.From.Reference)
	if err != nil {
		return err
	}
	if reference != opts.From.Reference {
		copied := *opts
		copied.From.Reference = reference
		opts = &copied
	}
	if opts.recursive {
		referrers, err := registry.Referrers(ctx, src, root, "")
		if err != nil || len(referrers) > 0 {
			logger.Warn("referrers of the source index are not copied because selecting a subset of platforms produces a new index digest")
		}
	}
	return copyAndFinalize(ctx, logger, statusHandler, metadataHandler, filteredSource, dst, opts, false)
}

func doCopy(ctx context.Context, logger *slog.Logger, copyHandler status.CopyHandler, src oras.ReadOnlyGraphTarget, dst oras.GraphTarget, opts *copyOptions) (desc ocispec.Descriptor, summary model.CopySummary, err error) {
	// Prepare copy options
	extendedCopyGraphOptions := oras.DefaultExtendedCopyGraphOptions
	extendedCopyGraphOptions.Concurrency = opts.Concurrency.Concurrency
	extendedCopyGraphOptions.FindPredecessors = func(ctx context.Context, src content.ReadOnlyGraphStorage, desc ocispec.Descriptor) ([]ocispec.Descriptor, error) {
		return registry.Referrers(ctx, src, desc, opts.artifactType)
	}

	if mountRepo, canMount := getMountPoint(src, dst, opts); canMount {
		extendedCopyGraphOptions.MountFrom = func(_ context.Context, _ ocispec.Descriptor) ([]string, error) {
			return []string{mountRepo}, nil
		}
	}

	// With --force, visit every referenced manifest and copy any missing
	// successor before the root tag is updated. This handles destinations that
	// hold only a partial copy of the artifact (e.g. registries with a
	// pull-through cache that has been populated from a single platform).
	extendedCopyGraphOptions.TraverseExisting = opts.force
	subjectAbsent := false
	var subjectWarning string
	defer func() {
		// This runs after stopTrack, which is deferred later, so that the
		// progress output does not overwrite the warnings.
		if err == nil && subjectWarning != "" {
			logger.Warn(subjectWarning)
		}
		if err == nil && subjectAbsent && descriptor.IsIndex(desc) {
			logger.Warn("the source does not have the index itself, so referrers of the manifests it lists are not copied; copy them by the digest of each manifest")
		}
	}()
	dst, stopTrack, err := copyHandler.TrackTarget(dst)
	if err != nil {
		return desc, summary, err
	}
	defer func() {
		stopErr := stopTrack()
		if err == nil {
			err = stopErr
		}
	}()

	// Hook up handlers
	counter := newCopyCounter(copyHandler)
	status.ApplyTo(counter, &extendedCopyGraphOptions.CopyGraphOptions)
	extendedCopyGraphOptions.FindSuccessors = counter.findSuccessors

	rOpts := oras.DefaultResolveOptions
	if len(opts.Platforms.Platforms) == 1 {
		rOpts.TargetPlatform = opts.Platforms.Platforms[0]
	}

	executeCopy := func() (ocispec.Descriptor, error) {
		if opts.referrersOnly {
			root, resolveErr := oras.Resolve(ctx, src, opts.From.Reference, rOpts)
			src := src
			if resolveErr != nil {
				// The referrers are read to find the subject, and then copied.
				src = &manifestCachingTarget{ReadOnlyGraphTarget: src}
				var err error
				if root, subjectWarning, err = findAbsentSubject(ctx, src, absentSubjectReference(opts.From), rOpts, resolveErr, opts.Concurrency.Concurrency); err != nil {
					return ocispec.Descriptor{}, fmt.Errorf("failed to resolve %s: %w", opts.From.Reference, err)
				}
				subjectAbsent = true
			}
			return root, copyReferrers(ctx, src, dst, root, subjectAbsent, extendedCopyGraphOptions)
		}
		if opts.recursive {
			root, resolveErr := oras.Resolve(ctx, src, opts.From.Reference, rOpts)
			if resolveErr != nil {
				return ocispec.Descriptor{}, fmt.Errorf("failed to resolve %s: %w", opts.From.Reference, resolveErr)
			}
			return root, recursiveCopy(ctx, src, dst, opts.To.Reference, root, extendedCopyGraphOptions)
		}

		if opts.To.Reference == "" {
			root, resolveErr := oras.Resolve(ctx, src, opts.From.Reference, rOpts)
			if resolveErr != nil {
				return ocispec.Descriptor{}, fmt.Errorf("failed to resolve %s: %w", opts.From.Reference, resolveErr)
			}
			return root, oras.CopyGraph(ctx, src, dst, root, extendedCopyGraphOptions.CopyGraphOptions)
		}

		// Standard copy
		stdCopyOpts := oras.CopyOptions{
			CopyGraphOptions: extendedCopyGraphOptions.CopyGraphOptions,
		}
		if len(opts.Platforms.Platforms) == 1 {
			stdCopyOpts.WithTargetPlatform(opts.Platforms.Platforms[0])
		}
		return oras.Copy(ctx, src, opts.From.Reference, dst, opts.To.Reference, stdCopyOpts)
	}

	desc, err = executeCopy()
	if err != nil {
		// leave the CopyError to oerrors.Modifier for prefix processing
		return desc, summary, err
	}
	return desc, counter.summarize(desc, opts), nil
}

// manifestCachingTarget keeps the manifests it fetches in memory, so that each
// one is requested only once.
type manifestCachingTarget struct {
	oras.ReadOnlyGraphTarget
	manifests sync.Map // manifestKey -> []byte
}

type manifestKey struct {
	mediaType string
	digest    digest.Digest
	size      int64
}

// Fetch fetches a manifest from memory if possible.
func (t *manifestCachingTarget) Fetch(ctx context.Context, target ocispec.Descriptor) (io.ReadCloser, error) {
	if !descriptor.IsManifest(target) {
		return t.ReadOnlyGraphTarget.Fetch(ctx, target)
	}
	key := manifestKey{target.MediaType, target.Digest, target.Size}
	if manifest, ok := t.manifests.Load(key); ok {
		return io.NopCloser(bytes.NewReader(manifest.([]byte))), nil
	}
	manifest, err := content.FetchAll(ctx, t.ReadOnlyGraphTarget, target)
	if err != nil {
		return nil, err
	}
	t.manifests.Store(key, manifest)
	return io.NopCloser(bytes.NewReader(manifest)), nil
}

// Referrers lists the referrers as the underlying target does.
func (t *manifestCachingTarget) Referrers(ctx context.Context, desc ocispec.Descriptor, artifactType string, fn func(referrers []ocispec.Descriptor) error) error {
	referrers, err := registry.Referrers(ctx, t.ReadOnlyGraphTarget, desc, artifactType)
	if err != nil || len(referrers) == 0 {
		return err
	}
	return fn(referrers)
}

// recursiveCopy copies an artifact and its referrers from one target to another.
// If the artifact or a referrer is a manifest list or index, referrers of the
// manifests it lists, directly or through nested indexes, are copied as well.
func recursiveCopy(ctx context.Context, src oras.ReadOnlyGraphTarget, dst oras.Target, dstRef string, root ocispec.Descriptor, opts oras.ExtendedCopyGraphOptions) error {
	opts, nodes, err := prepareCopyOption(ctx, src, dst, root, opts)
	if err != nil {
		return err
	}
	if err := oras.ExtendedCopyGraphNodes(ctx, src, dst, nodes, opts); err != nil {
		return err
	}
	if dstRef != "" && dstRef != root.Digest.String() {
		if err := dst.Tag(ctx, root, dstRef); err != nil {
			// oras.Copy reports a failed root tagging as a destination-side
			// copy error. Do the same here so that the error is attributed to
			// the destination instead of the source.
			return &oras.CopyError{
				Op:     "Tag",
				Origin: oras.CopyErrorOriginDestination,
				Err:    err,
			}
		}
	}
	return nil
}

// copyReferrers copies the referrers of root and their referrers, recursively,
// without root itself. If root is a manifest list or index, referrers of the
// manifests it lists, directly or through nested indexes, are copied as well,
// but the manifests are not, unless they are referrers themselves or an index
// among the referrers lists them. rootAbsent is set if src does not hold root itself.
func copyReferrers(ctx context.Context, src oras.ReadOnlyGraphTarget, dst oras.Target, root ocispec.Descriptor, rootAbsent bool, opts oras.ExtendedCopyGraphOptions) error {
	found, err := findReferrers(ctx, src, root, rootAbsent, opts)
	if err != nil {
		return err
	}
	// root can itself be a referrer of a manifest found from it.
	withoutRoot := func(descs []ocispec.Descriptor) []ocispec.Descriptor {
		return withoutDigests(descs, []ocispec.Descriptor{root})
	}
	opts.FindPredecessors = func(_ context.Context, _ content.ReadOnlyGraphStorage, desc ocispec.Descriptor) ([]ocispec.Descriptor, error) {
		return withoutRoot(found.direct[desc.Digest]), nil
	}
	referrers := withoutRoot(found.referrers)
	if len(referrers) == 0 {
		return nil
	}
	// A referrer that the artifact also lists is copied as a referrer.
	omitted := withoutDigests(found.subjects, referrers)

	contains := func(descs []ocispec.Descriptor, target ocispec.Descriptor) bool {
		return slices.ContainsFunc(descs, func(desc ocispec.Descriptor) bool {
			return content.Equal(desc, target)
		})
	}
	// A referrer lists its subject among its successors. Leave the subject
	// out so that copying a referrer does not copy the artifact it refers to.
	// A manifest that a referrer index lists is content of that index, and a
	// registry may reject the index without it.
	findSuccessors := opts.FindSuccessors
	if findSuccessors == nil {
		findSuccessors = content.Successors
	}
	opts.FindSuccessors = func(ctx context.Context, fetcher content.Fetcher, desc ocispec.Descriptor) ([]ocispec.Descriptor, error) {
		descs, err := findSuccessors(ctx, fetcher, desc)
		if err != nil {
			return nil, err
		}
		listed, subject, _, err := graph.Successors(ctx, fetcher, desc)
		if err != nil {
			return nil, err
		}
		if subject == nil || !contains(omitted, *subject) || contains(listed, *subject) {
			return descs, nil
		}
		return slices.DeleteFunc(slices.Clone(descs), func(desc ocispec.Descriptor) bool {
			return content.Equal(desc, *subject)
		}), nil
	}
	return oras.ExtendedCopyGraphNodes(ctx, src, dst, referrers, opts)
}

// prepareCopyOption finds the referrers to copy along with root, and returns
// the nodes to start an extended copy from and the options to use for it.
func prepareCopyOption(ctx context.Context, src oras.ReadOnlyGraphTarget, _ oras.Target, root ocispec.Descriptor, opts oras.ExtendedCopyGraphOptions) (oras.ExtendedCopyGraphOptions, []ocispec.Descriptor, error) {
	found, err := findReferrers(ctx, src, root, false, opts)
	if err != nil {
		return oras.ExtendedCopyGraphOptions{}, nil, err
	}
	opts.FindPredecessors = found.findPredecessors
	// Extended copy cannot reach the referrers of the manifests in an index
	// from the index, so start from every referrer as well.
	// Reference: https://github.com/oras-project/oras/issues/1728
	return opts, append([]ocispec.Descriptor{root}, found.referrers...), nil
}

// referrerGraph holds the referrers found from an artifact.
type referrerGraph struct {
	// subjects are the artifact and the manifests it lists at any depth.
	subjects []ocispec.Descriptor
	// referrers are all the referrers found, each once.
	referrers []ocispec.Descriptor
	// direct holds the direct referrers of every manifest visited.
	direct map[digest.Digest][]ocispec.Descriptor
}

// findPredecessors is a FindPredecessors callback answering from g.
func (g *referrerGraph) findPredecessors(_ context.Context, _ content.ReadOnlyGraphStorage, desc ocispec.Descriptor) ([]ocispec.Descriptor, error) {
	return g.direct[desc.Digest], nil
}

// findReferrers finds the referrers of root and their referrers, recursively.
// Every index on the way is expanded, whether it is root, nested in another
// index, or a referrer, so referrers of the manifests it lists are found too.
// An index that src does not hold lists none, but it is an error for root to be
// missing unless rootAbsent is set.
func findReferrers(ctx context.Context, src oras.ReadOnlyGraphTarget, root ocispec.Descriptor, rootAbsent bool, opts oras.ExtendedCopyGraphOptions) (*referrerGraph, error) {
	findPredecessors := opts.FindPredecessors
	if findPredecessors == nil {
		findPredecessors = func(ctx context.Context, src content.ReadOnlyGraphStorage, desc ocispec.Descriptor) ([]ocispec.Descriptor, error) {
			return registry.Referrers(ctx, src, desc, "")
		}
	}
	found := &referrerGraph{
		subjects: []ocispec.Descriptor{root},
		direct:   make(map[digest.Digest][]ocispec.Descriptor),
	}
	// listedManifests skips any absent index unless its digest is required; an empty one never is.
	required := root
	if rootAbsent {
		required = ocispec.Descriptor{}
	}
	children := make(map[digest.Digest][]ocispec.Descriptor)
	var lock sync.Mutex
	opts.FindPredecessors = func(ctx context.Context, src content.ReadOnlyGraphStorage, desc ocispec.Descriptor) ([]ocispec.Descriptor, error) {
		lock.Lock()
		referrers, ok := found.direct[desc.Digest]
		lock.Unlock()
		if ok {
			return referrers, nil
		}
		manifests, err := listedManifests(ctx, src, desc, required)
		if err == nil {
			referrers, err = findPredecessors(ctx, src, desc)
		}
		if err != nil {
			return nil, &oras.CopyError{Op: "FindPredecessors", Origin: oras.CopyErrorOriginSource, Descriptor: desc, Err: err}
		}
		// A registry without Referrers API support may resolve the referrers tag
		// sha256-<hex> as the digest sha256:<hex> and answer with the index itself,
		// reporting the index's own children as its referrers. A child can never be
		// a genuine referrer of its own parent: it would have to carry the digest
		// of the index in its subject, while that digest is taken over JSON that
		// already contains the child's digest, so the pair is unconstructible. Left
		// in place these phantom referrers make extended copy take the children for
		// the graph roots and never copy the index.
		// Reference: https://github.com/oras-project/oras/issues/2148
		referrers = withoutDigests(referrers, manifests)

		lock.Lock()
		defer lock.Unlock()
		children[desc.Digest] = manifests
		found.direct[desc.Digest] = referrers
		return referrers, nil
	}

	visited := map[digest.Digest]bool{root.Digest: true}
	expand := func(descs []ocispec.Descriptor) (next []ocispec.Descriptor) {
		for _, desc := range descs {
			for _, child := range children[desc.Digest] {
				if isReferrerSubject(child) && !visited[child.Digest] {
					visited[child.Digest] = true
					next = append(next, child)
				}
			}
		}
		return next
	}
	reported := make(map[digest.Digest]bool)
	// Manifests listed by a referrer belong to the referrer, not to the
	// artifact, so they are kept apart from the subjects.
	subjects, others := found.subjects, []ocispec.Descriptor(nil)
	for len(subjects)+len(others) > 0 {
		referrers, err := graph.RecursiveFindReferrers(ctx, src, slices.Concat(subjects, others), opts)
		if err != nil {
			return nil, err
		}
		for _, referrer := range referrers {
			visited[referrer.Digest] = true
			if !reported[referrer.Digest] {
				reported[referrer.Digest] = true
				found.referrers = append(found.referrers, referrer)
			}
		}
		subjects, others = expand(subjects), expand(slices.Concat(others, referrers))
		found.subjects = append(found.subjects, subjects...)
	}
	return found, nil
}

// getMountPoint checks if mounting can be performed between two targets and returns
// the repository name to be mounted from if applicable. Mount can be performed if the two
// targets are both remote repositories, are in the same registry and have identical credentials.
func getMountPoint(src oras.ReadOnlyGraphTarget, dst oras.GraphTarget, opts *copyOptions) (string, bool) {
	if unwrapper, ok := src.(interface {
		Unwrap() oras.ReadOnlyGraphTarget
	}); ok {
		src = unwrapper.Unwrap()
	}
	srcRepo, srcIsRemote := src.(*remote.Repository)
	dstRepo, dstIsRemote := dst.(*remote.Repository)
	if !srcIsRemote || !dstIsRemote {
		return "", false
	}
	if srcRepo.Registry.Reference.Registry != dstRepo.Registry.Reference.Registry {
		return "", false
	}
	if srcRepo.Registry.PlainHTTP != dstRepo.Registry.PlainHTTP {
		return "", false
	}
	srcCred := opts.From.Credential()
	dstCred := opts.To.Credential()
	if srcCred != dstCred {
		return "", false
	}
	if !slices.Equal(opts.From.Configs, opts.To.Configs) {
		return "", false
	}
	if opts.From.CertFilePath != opts.To.CertFilePath || opts.From.KeyFilePath != opts.To.KeyFilePath {
		return "", false
	}
	return srcRepo.RepositoryName, true
}
