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
	"net/http"
	"slices"
	"strings"

	"github.com/opencontainers/go-digest"
	ocispec "github.com/opencontainers/image-spec/specs-go/v1"
	"github.com/oras-project/oras-go/v3"
	"github.com/oras-project/oras-go/v3/content"
	"github.com/oras-project/oras-go/v3/registry"
	"github.com/oras-project/oras-go/v3/registry/remote"
	"github.com/oras-project/oras-go/v3/registry/remote/auth"
	"github.com/oras-project/oras-go/v3/registry/remote/errcode"
	"github.com/sirupsen/logrus"
	"github.com/spf13/cobra"
	"oras.land/oras/cmd/oras/internal/argument"
	"oras.land/oras/cmd/oras/internal/command"
	"oras.land/oras/cmd/oras/internal/display"
	"oras.land/oras/cmd/oras/internal/display/metadata"
	"oras.land/oras/cmd/oras/internal/display/metadata/model"
	"oras.land/oras/cmd/oras/internal/display/status"
	oerrors "oras.land/oras/cmd/oras/internal/errors"
	"oras.land/oras/cmd/oras/internal/option"
	"oras.land/oras/internal/contentutil"
	"oras.land/oras/internal/descriptor"
	"oras.land/oras/internal/docker"
	"oras.land/oras/internal/graph"
	"oras.land/oras/internal/listener"
	"oras.land/oras/internal/manifestutil"
	"oras.land/oras/internal/registryutil"
)

type copyOptions struct {
	option.Common
	option.Platforms
	option.BinaryTarget
	option.Terminal
	option.Concurrency

	recursive     bool
	referrersOnly bool
	artifactType  string
	force         bool
	extraRefs     []string
	// Deprecated: verbose is deprecated and will be removed in the future.
	verbose bool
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
			refs := strings.Split(args[1], ",")
			opts.To.RawReference = refs[0]
			opts.extraRefs = refs[1:]
			err := option.Parse(cmd, &opts)
			if err != nil {
				return err
			}
			if err := opts.To.ValidateOCILayoutReference(); err != nil {
				return err
			}
			opts.extraRefs = opts.To.UniqueExtraTags(opts.extraRefs)
			if err := option.ValidateExtraTags(opts.extraRefs); err != nil {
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
			opts.Printer.Verbose = opts.verbose
			return runCopy(cmd, &opts)
		},
	}
	cmd.Flags().BoolVar(&opts.recursive, "include-referrers", false, "[Preview] copy the artifact and its referrers (e.g., attestations, SBOMs)")
	cmd.Flags().BoolVarP(&opts.recursive, "recursive", "r", false, "copy the artifact and its referrer artifacts")
	_ = cmd.Flags().MarkDeprecated("recursive", "use --include-referrers instead")
	cmd.Flags().BoolVar(&opts.referrersOnly, "referrers-only", false, "[Preview] copy only the referrers of the artifact, without the artifact itself; the destination is not tagged")
	cmd.Flags().StringVar(&opts.artifactType, "artifact-type", "", "[Preview] copy only referrers of this artifact type; requires --referrers-only")
	cmd.Flags().BoolVarP(&opts.force, "force", "", false, "force a deep traversal of the destination graph before tagging the root; useful when the destination is partially populated (e.g. by a registry cache)")
	cmd.Flags().BoolVarP(&opts.verbose, "verbose", "v", true, "print status output for unnamed blobs")
	_ = cmd.Flags().MarkDeprecated("verbose", "and will be removed in a future release.")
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
		src, err = scopeBackupReferrers(ctx, logger, src, opts.From, targetPlatform)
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

func copyAndFinalize(ctx context.Context, logger logrus.FieldLogger, statusHandler status.CopyHandler, metadataHandler metadata.CopyHandler, src oras.ReadOnlyGraphTarget, dst oras.GraphTarget, opts *copyOptions, rootInSource bool) error {
	warnIfCopyReplacesIndex(ctx, logger, src, dst, opts)
	desc, summary, err := doCopy(ctx, statusHandler, src, dst, opts)
	if err != nil {
		return err
	}

	if from, err := digest.Parse(opts.From.Reference); rootInSource && err == nil && from != desc.Digest {
		// correct source digest
		opts.From.RawReference = fmt.Sprintf("%s@%s", opts.From.Path, desc.Digest.String())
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

// warnIfCopyReplacesIndex warns for each destination tag, extra tags included,
// that points to a multi-platform index the copy replaces with a single
// manifest, as copying one platform with --platform does. Like the copy itself
// it resolves the source with the selected platform. Every lookup is advisory:
// a failure is logged at debug level and the copy goes on.
func warnIfCopyReplacesIndex(ctx context.Context, logger logrus.FieldLogger, src oras.ReadOnlyTarget, dst oras.ReadOnlyTarget, opts *copyOptions) {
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
		logger.Debugf("failed to resolve source %q: %v", opts.From.Reference, err)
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
func copyMultiplePlatforms(ctx context.Context, logger logrus.FieldLogger, statusHandler status.CopyHandler, metadataHandler metadata.CopyHandler, src oras.ReadOnlyGraphTarget, dst oras.GraphTarget, opts *copyOptions) error {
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

	// If filtering retained every index entry, preserve the original root so
	// that its digest, referrers, and all entries are kept.
	if len(kept) == len(index.Manifests) {
		return copyAndFinalize(ctx, logger, statusHandler, metadataHandler, src, dst, opts, true)
	}

	// Equivalent platform selectors can resolve to a single manifest. Keep the
	// established single-platform result instead of wrapping it in a one-entry
	// index merely because the request used more than one spelling.
	if len(kept) == 1 && index.Manifests[kept[0]].Platform != nil {
		singleOpts := *opts
		singleOpts.Platforms.Platforms = []*ocispec.Platform{index.Manifests[kept[0]].Platform}
		return copyAndFinalize(ctx, logger, statusHandler, metadataHandler, src, dst, &singleOpts, true)
	}

	// Perform multiple copies
	return doMultipleCopy(ctx, logger, statusHandler, metadataHandler, src, dst, opts, root, indexContent, kept)
}

// filterManifestByPlatform returns the raw index bytes, the parsed index, and
// the positions of the entries that survive filtering. Positions rather than
// descriptors, because an index may list the same manifest under more than one
// platform and descriptors carry no way to tell those entries apart.
func filterManifestByPlatform(ctx context.Context, src oras.ReadOnlyGraphTarget, root ocispec.Descriptor, opts *copyOptions) ([]byte, ocispec.Index, []int, error) {
	// For indexes/lists, fetch the index content
	indexContent, err := content.FetchAll(ctx, src, root)
	if err != nil {
		return nil, ocispec.Index{}, nil, &oras.CopyError{
			Origin: oras.CopyErrorOriginSource,
			Err:    fmt.Errorf("failed to fetch index: %w", err),
		}
	}

	var index ocispec.Index
	if err = json.Unmarshal(indexContent, &index); err != nil {
		return nil, ocispec.Index{}, nil, &oras.CopyError{
			Origin: oras.CopyErrorOriginSource,
			Err:    fmt.Errorf("failed to parse index: %w", err),
		}
	}

	kept, unmatched := manifestutil.FilterIndex(index, opts.Platforms.Platforms)
	if len(unmatched) > 0 {
		return nil, ocispec.Index{}, nil, &oerrors.Error{
			Err:            fmt.Errorf("unmatched platforms: [%s]", strings.Join(unmatched, ", ")),
			Recommendation: fmt.Sprintf("available platforms in index: [%s]", strings.Join(manifestutil.AvailablePlatforms(index), ", ")),
		}
	}
	return indexContent, index, kept, nil
}

func doMultipleCopy(ctx context.Context, logger logrus.FieldLogger, statusHandler status.CopyHandler, metadataHandler metadata.CopyHandler, src oras.ReadOnlyGraphTarget, dst oras.GraphTarget, opts *copyOptions, root ocispec.Descriptor, originalIndexContent []byte, kept []int) error {
	indexContent, err := manifestutil.FilterIndexContent(originalIndexContent, kept)
	if err != nil {
		return fmt.Errorf("failed to filter index: %w", err)
	}

	filteredSource := manifestutil.NewFilteredIndexSource(src)
	filteredDesc := content.NewDescriptorFromBytes(root.MediaType, indexContent)
	// oras-go rejects a digest reference that resolves to a different digest.
	// A subset index has a new digest, so copy it by that digest. A tag still
	// names the filtered index, and the user-facing source reference is unchanged.
	reference := opts.From.Reference
	if _, err := digest.Parse(reference); err == nil {
		reference = filteredDesc.Digest.String()
	}
	filteredSource.Add(reference, filteredDesc, indexContent)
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
	return copyAndFinalize(ctx, logger, statusHandler, metadataHandler, filteredSource.Target(), dst, opts, false)
}

func doCopy(ctx context.Context, copyHandler status.CopyHandler, src oras.ReadOnlyGraphTarget, dst oras.GraphTarget, opts *copyOptions) (desc ocispec.Descriptor, summary model.CopySummary, err error) {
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

	if opts.force {
		// Defeat the sub-DAG skip in oras-go's copyGraph so that every
		// referenced manifest is visited and any missing successor (manifest
		// or blob) is copied to the destination before the root tag is
		// updated. This handles destinations that hold only a partial copy
		// of the artifact (e.g. registries with a pull-through cache that
		// has been populated from a single platform).
		dst = &contentutil.TraversingTarget{GraphTarget: dst}
	}
	dst, err = copyHandler.StartTracking(dst)
	if err != nil {
		return desc, summary, err
	}
	defer func() {
		stopErr := copyHandler.StopTracking()
		if err == nil {
			err = stopErr
		}
	}()

	// Hook up handlers
	counter := newCopyCounter(copyHandler)
	extendedCopyGraphOptions.OnCopySkipped = counter.OnCopySkipped
	extendedCopyGraphOptions.PreCopy = counter.PreCopy
	extendedCopyGraphOptions.PostCopy = counter.PostCopy
	extendedCopyGraphOptions.OnMounted = counter.OnMounted
	extendedCopyGraphOptions.FindSuccessors = counter.findSuccessors

	rOpts := oras.DefaultResolveOptions
	if len(opts.Platforms.Platforms) == 1 {
		rOpts.TargetPlatform = opts.Platforms.Platforms[0]
	}

	// Define the execution logic as a closure so we can retry it
	executeCopy := func(copyOpts oras.ExtendedCopyGraphOptions) (ocispec.Descriptor, error) {
		if opts.referrersOnly {
			root, resolveErr := oras.Resolve(ctx, src, opts.From.Reference, rOpts)
			if resolveErr != nil {
				return ocispec.Descriptor{}, fmt.Errorf("failed to resolve %s: %w", opts.From.Reference, resolveErr)
			}
			return root, copyReferrers(ctx, src, dst, root, copyOpts)
		}
		if opts.recursive {
			root, resolveErr := oras.Resolve(ctx, src, opts.From.Reference, rOpts)
			if resolveErr != nil {
				return ocispec.Descriptor{}, fmt.Errorf("failed to resolve %s: %w", opts.From.Reference, resolveErr)
			}
			return root, recursiveCopy(ctx, src, dst, opts.To.Reference, root, copyOpts)
		}

		if opts.To.Reference == "" {
			root, resolveErr := oras.Resolve(ctx, src, opts.From.Reference, rOpts)
			if resolveErr != nil {
				return ocispec.Descriptor{}, fmt.Errorf("failed to resolve %s: %w", opts.From.Reference, resolveErr)
			}
			return root, oras.CopyGraph(ctx, src, dst, root, copyOpts.CopyGraphOptions)
		}

		// Standard copy
		stdCopyOpts := oras.CopyOptions{
			CopyGraphOptions: copyOpts.CopyGraphOptions,
		}
		if len(opts.Platforms.Platforms) == 1 {
			stdCopyOpts.WithTargetPlatform(opts.Platforms.Platforms[0])
		}
		return oras.Copy(ctx, src, opts.From.Reference, dst, opts.To.Reference, stdCopyOpts)
	}

	desc, err = executeCopy(extendedCopyGraphOptions)

	// Mount failed due to permissions, retry without mounting
	if err != nil && extendedCopyGraphOptions.MountFrom != nil {
		var copyErr *oras.CopyError
		if errors.As(err, &copyErr) && copyErr.Op == "Mount" {
			var errResp *errcode.ErrorResponse
			if errors.As(copyErr.Err, &errResp) {
				if errResp.StatusCode == http.StatusUnauthorized ||
					errResp.StatusCode == http.StatusForbidden {
					// Disable mounting and retry
					extendedCopyGraphOptions.MountFrom = nil
					counter.reset()
					desc, err = executeCopy(extendedCopyGraphOptions)
				}
			}
		}
	}
	if err != nil {
		// leave the CopyError to oerrors.Modifier for prefix processing
		return desc, summary, err
	}
	return desc, counter.summarize(desc, opts), nil
}

// recursiveCopy copies an artifact and its referrers from one target to another.
// If the artifact is a manifest list or index, referrers of its manifests are copied as well.
func recursiveCopy(ctx context.Context, src oras.ReadOnlyGraphTarget, dst oras.Target, dstRef string, root ocispec.Descriptor, opts oras.ExtendedCopyGraphOptions) error {
	opts, copyRoot, err := prepareCopyOption(ctx, src, dst, root, opts)
	if err != nil {
		return err
	}
	if err := oras.ExtendedCopyGraph(ctx, src, dst, copyRoot, opts); err != nil {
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
// without root itself. If root is a manifest list or index, referrers of its
// manifests are copied as well, but the manifests are not.
func copyReferrers(ctx context.Context, src oras.ReadOnlyGraphTarget, dst oras.Target, root ocispec.Descriptor, opts oras.ExtendedCopyGraphOptions) error {
	subjects := []ocispec.Descriptor{root}
	if descriptor.IsIndex(root) {
		fetched, err := content.FetchAll(ctx, src, root)
		if err != nil {
			return err
		}
		var index ocispec.Index
		if err := json.Unmarshal(fetched, &index); err != nil {
			return err
		}
		subjects = append(subjects, index.Manifests...)
	}
	isSubject := func(desc ocispec.Descriptor) bool {
		return slices.ContainsFunc(subjects, func(subject ocispec.Descriptor) bool {
			return content.Equal(subject, desc)
		})
	}

	findPredecessors := opts.FindPredecessors
	if findPredecessors == nil {
		findPredecessors = func(ctx context.Context, src content.ReadOnlyGraphStorage, desc ocispec.Descriptor) ([]ocispec.Descriptor, error) {
			return registry.Referrers(ctx, src, desc, "")
		}
	}
	var referrers []ocispec.Descriptor
	for _, subject := range subjects {
		descs, err := findPredecessors(ctx, src, subject)
		if err != nil {
			return err
		}
		for _, desc := range descs {
			// A registry without Referrers API support may report the children
			// of an index as its referrers. See prepareCopyOption.
			if isSubject(desc) || slices.ContainsFunc(referrers, func(referrer ocispec.Descriptor) bool {
				return content.Equal(referrer, desc)
			}) {
				continue
			}
			referrers = append(referrers, desc)
		}
	}

	// A referrer lists its subject among its successors. Leave the subjects
	// out so that copying a referrer does not copy the artifact it refers to.
	findSuccessors := opts.FindSuccessors
	if findSuccessors == nil {
		findSuccessors = content.Successors
	}
	opts.FindSuccessors = func(ctx context.Context, fetcher content.Fetcher, desc ocispec.Descriptor) ([]ocispec.Descriptor, error) {
		descs, err := findSuccessors(ctx, fetcher, desc)
		if err != nil {
			return nil, err
		}
		return slices.DeleteFunc(slices.Clone(descs), isSubject), nil
	}
	for _, referrer := range referrers {
		if err := oras.ExtendedCopyGraph(ctx, src, dst, referrer, opts); err != nil {
			return err
		}
	}
	return nil
}

func prepareCopyOption(ctx context.Context, src oras.ReadOnlyGraphTarget, _ oras.Target, root ocispec.Descriptor, opts oras.ExtendedCopyGraphOptions) (oras.ExtendedCopyGraphOptions, ocispec.Descriptor, error) {
	if root.MediaType != ocispec.MediaTypeImageIndex && root.MediaType != docker.MediaTypeManifestList {
		return opts, root, nil
	}

	fetched, err := content.FetchAll(ctx, src, root)
	if err != nil {
		return oras.ExtendedCopyGraphOptions{}, ocispec.Descriptor{}, err
	}
	var index ocispec.Index
	if err = json.Unmarshal(fetched, &index); err != nil {
		return oras.ExtendedCopyGraphOptions{}, ocispec.Descriptor{}, err
	}

	if len(index.Manifests) == 0 {
		// no child manifests, thus no child referrers
		return opts, root, nil
	}

	referrers, err := graph.FindPredecessors(ctx, src, index.Manifests, opts)
	if err != nil {
		return oras.ExtendedCopyGraphOptions{}, ocispec.Descriptor{}, err
	}

	referrers = slices.DeleteFunc(referrers, func(desc ocispec.Descriptor) bool {
		return content.Equal(desc, root)
	})

	// A registry without Referrers API support may resolve the referrers tag
	// sha256-<hex> as the digest sha256:<hex> and answer with the index itself,
	// reporting the index's own children as its referrers. A child can never be
	// a genuine referrer of its own parent: it would have to carry digest(root)
	// in its subject, while digest(root) is taken over JSON that already
	// contains the child's digest, so the pair is unconstructible. Left in
	// place these phantom referrers make extended copy walk up into the
	// children, take those for the graph roots and never copy the index, so the
	// root tagging in recursiveCopy has nothing to tag.
	// Reference: https://github.com/oras-project/oras/issues/2148
	type findPredecessorsFunc = func(ctx context.Context, src content.ReadOnlyGraphStorage, desc ocispec.Descriptor) ([]ocispec.Descriptor, error)
	dropOwnChildren := func(findPredecessors findPredecessorsFunc) findPredecessorsFunc {
		return func(ctx context.Context, src content.ReadOnlyGraphStorage, desc ocispec.Descriptor) ([]ocispec.Descriptor, error) {
			descs, err := findPredecessors(ctx, src, desc)
			if err != nil || !content.Equal(desc, root) {
				return descs, err
			}
			// Collect into a new slice: descs belongs to the wrapped
			// implementation and must not be modified in place.
			kept := make([]ocispec.Descriptor, 0, len(descs))
			for _, predecessor := range descs {
				if slices.ContainsFunc(index.Manifests, func(child ocispec.Descriptor) bool {
					return content.Equal(child, predecessor)
				}) {
					continue
				}
				kept = append(kept, predecessor)
			}
			return kept, nil
		}
	}

	if len(referrers) == 0 {
		// No child referrers, but root still needs the guard above. The CLI
		// always sets FindPredecessors in doCopy; this nil case is for library
		// callers. Default to src.Predecessors rather than registry.Referrers
		// so that predecessor discovery on this path is otherwise unchanged.
		findPredecessors := opts.FindPredecessors
		if findPredecessors == nil {
			findPredecessors = func(ctx context.Context, src content.ReadOnlyGraphStorage, desc ocispec.Descriptor) ([]ocispec.Descriptor, error) {
				return src.Predecessors(ctx, desc)
			}
		}
		opts.FindPredecessors = dropOwnChildren(findPredecessors)
		return opts, root, nil
	}

	if opts.FindPredecessors == nil {
		opts.FindPredecessors = func(ctx context.Context, src content.ReadOnlyGraphStorage, desc ocispec.Descriptor) ([]ocispec.Descriptor, error) {
			return registry.Referrers(ctx, src, desc, "")
		}
	}
	opts.FindPredecessors = dropOwnChildren(opts.FindPredecessors)

	rootReferrers, err := opts.FindPredecessors(ctx, src, root)
	if err != nil {
		return oras.ExtendedCopyGraphOptions{}, ocispec.Descriptor{}, err
	}

	// If root has no referrers, we set copyRoot, which is the entry point of
	// extended copy, to the first manifest in the index. We also put the root
	// and the referrers of the manifests as the predecessors of copyRoot. This
	// is to ensure that all these nodes can be copied by calling extended copy.
	// Reference: https://github.com/oras-project/oras/issues/1728
	if len(rootReferrers) == 0 {
		copyRoot := index.Manifests[0]
		copyRootReferrers := append([]ocispec.Descriptor{root}, referrers...)
		findPredecessor := opts.FindPredecessors
		opts.FindPredecessors = func(ctx context.Context, src content.ReadOnlyGraphStorage, desc ocispec.Descriptor) ([]ocispec.Descriptor, error) {
			switch {
			case content.Equal(desc, root):
				return nil, nil
			case content.Equal(desc, copyRoot):
				return copyRootReferrers, nil
			}
			return findPredecessor(ctx, src, desc)
		}
		return opts, copyRoot, nil
	}

	rootReferrers = append(rootReferrers, referrers...)
	findPredecessor := opts.FindPredecessors
	opts.FindPredecessors = func(ctx context.Context, src content.ReadOnlyGraphStorage, desc ocispec.Descriptor) ([]ocispec.Descriptor, error) {
		if content.Equal(desc, root) {
			return rootReferrers, nil
		}
		return findPredecessor(ctx, src, desc)
	}
	return opts, root, nil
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
