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
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	ocispec "github.com/opencontainers/image-spec/specs-go/v1"
	"github.com/oras-project/oras-go/v3"
	"github.com/oras-project/oras-go/v3/content"
	"github.com/oras-project/oras-go/v3/content/oci"
	"github.com/oras-project/oras-go/v3/errdef"
	"github.com/oras-project/oras-go/v3/registry"
	"github.com/sirupsen/logrus"
	"github.com/spf13/cobra"
	"oras.land/oras/cmd/oras/internal/argument"
	"oras.land/oras/cmd/oras/internal/command"
	"oras.land/oras/cmd/oras/internal/display"
	"oras.land/oras/cmd/oras/internal/display/metadata"
	"oras.land/oras/cmd/oras/internal/display/status"
	oerrors "oras.land/oras/cmd/oras/internal/errors"
	"oras.land/oras/cmd/oras/internal/option"
	"oras.land/oras/internal/descriptor"
	"oras.land/oras/internal/docker"
	"oras.land/oras/internal/graph"
	orasio "oras.land/oras/internal/io"
	"oras.land/oras/internal/manifestutil"
	"oras.land/oras/internal/repository"
)

// outputFormat defines the format of the backup output.
type outputFormat int

const (
	// outputFormatDir indicates the output is a directory.
	outputFormatDir outputFormat = iota
	// outputFormatTar indicates the output is a tar archive.
	outputFormatTar
)

// errTagListNotSupported is returned when the target does not support tag listing.
var errTagListNotSupported = errors.New("the target does not support tag listing")

type backupOptions struct {
	option.Common
	option.Remote
	option.Terminal
	option.Platforms
	option.Concurrency

	// flags
	output           string
	includeReferrers bool

	// derived options
	outputFormat outputFormat
	sources      []backupSource
}

// backupSource is a repository to back up and the tags to back up from it.
// No tags means every tag in the repository.
type backupSource struct {
	repository string
	tags       []string
}

func backupCmd() *cobra.Command {
	var opts backupOptions
	cmd := &cobra.Command{
		Use:   "backup [flags] --output <path> <registry>/<repository>[:<ref1>[,<ref2>...]] [...]",
		Short: "[Experimental] Back up artifacts from a registry into an OCI image layout",
		Long: `[Experimental] Back up artifacts from a registry into an OCI image layout, saved either as a directory or a tar archive.
The output format is determined by the file extension of the specified output path: if it ends with ".tar", the output will be a tar archive; otherwise, it will be a directory.

With --platform, a multi-platform image is backed up as the manifest for that platform, and an image built for another platform is left out. With more than one platform, it is backed up as an index of the matching manifests, the manifest itself when only one matches, or the original index when all match. Artifacts without a platform, such as Helm charts and SBOMs, are copied unchanged. Referrers of a multi-platform index (e.g. signatures) are not kept when the index is replaced, nor are attestations inside the index when a single manifest is kept, and --include-referrers warns when it leaves some out. Signatures made on each platform manifest (e.g. "cosign sign --recursive", or notation signing each manifest) are kept with --include-referrers.

Example - Back up a single artifact to a directory:
  oras backup --output hello localhost:5000/hello:v1

Example - Back up to a tar archive:
  oras backup --output hello.tar localhost:5000/hello:v1

Example - Back up an artifact along with its referrers (e.g. attestations, SBOMs):
  oras backup --output hello --include-referrers localhost:5000/hello:v1

Example - Back up only one platform of a multi-platform artifact (the stored tag points at that platform's manifest, not the index):
  oras backup --output hello --platform linux/arm64 localhost:5000/hello:v1

Example - Back up two platforms of a multi-platform artifact (the stored tag points at an index of the matching manifests):
  oras backup --output hello --platform linux/amd64,linux/arm64 localhost:5000/hello:v1

Example - Back up multiple specific tags:
  oras backup --output hello localhost:5000/hello:v1,v2,v3

Example - Back up all tagged artifacts in a repository:
  oras backup --output hello localhost:5000/hello

Example - Back up several repositories from one registry into one tar archive, storing shared blobs once:
  oras backup --output bases.tar localhost:5000/alpine:3.18.0,3.19.0 localhost:5000/busybox

Example - Use Referrers API for discovering referrers:
  oras backup --output hello --include-referrers --distribution-spec v1.1-referrers-api localhost:5000/hello:v1

Example - Use Referrers Tag Schema for discovering referrers:
  oras backup --output hello --include-referrers --distribution-spec v1.1-referrers-tag localhost:5000/hello:v1

Example - Back up from an insecure registry:
  oras backup --output hello --insecure localhost:5000/hello:v1

Example - Back up from a registry using plain HTTP (no TLS):
  oras backup --output hello --plain-http localhost:5000/hello:v1

Example - Set custom concurrency level:
  oras backup --output hello --concurrency 6 localhost:5000/hello:v1
`,
		Args: oerrors.CheckArgs(argument.AtLeast(1), "the artifacts to back up"),
		PreRunE: func(cmd *cobra.Command, args []string) error {
			if err := option.Parse(cmd, &opts); err != nil {
				return err
			}
			// parse repositories and references
			var err error
			opts.sources, err = parseBackupSources(args)
			if err != nil {
				return err
			}

			// parse output format
			if strings.EqualFold(filepath.Ext(opts.output), ".tar") {
				opts.outputFormat = outputFormatTar
			} else {
				opts.outputFormat = outputFormatDir
			}

			opts.DisableTTY(opts.Debug, false)
			return nil
		},
		RunE: func(cmd *cobra.Command, _ []string) error {
			opts.Printer.Verbose = true // always print verbose output
			return runBackup(cmd, &opts)
		},
	}

	// required flags
	cmd.Flags().StringVarP(&opts.output, "output", "o", "", "path to the target output, either a tar archive (*.tar) or a directory")
	_ = cmd.MarkFlagRequired("output")
	// optional flags
	cmd.Flags().BoolVarP(&opts.includeReferrers, "include-referrers", "", false, "back up the artifact with its referrers (e.g., attestations, SBOMs)")
	opts.FlagDescription = "back up only the manifests matching the platforms"
	opts.EnableDistributionSpecFlag()
	// apply flags
	option.ApplyFlags(&opts, cmd.Flags())
	return oerrors.Command(cmd, &opts.Remote)
}

func runBackup(cmd *cobra.Command, opts *backupOptions) (retErr error) {
	if opts.output == "" {
		return errors.New("the output path cannot be empty")
	}
	startTime := time.Now() // start timing the backup process
	ctx, logger := command.GetLogger(cmd, &opts.Common)

	var dstRoot string
	switch opts.outputFormat {
	case outputFormatDir:
		dstRoot = opts.output
	case outputFormatTar:
		// test if the output file can be created and fail early if there is an issue
		_, statErr := os.Stat(opts.output)
		outputExisted := statErr == nil
		fp, err := os.OpenFile(opts.output, os.O_CREATE|os.O_WRONLY, 0666)
		if err != nil {
			if fi, statErr := os.Stat(opts.output); statErr == nil && fi.IsDir() {
				return &oerrors.Error{
					Err:            fmt.Errorf("the output path %q already exists and is a directory", opts.output),
					Recommendation: "To back up to a tar archive, please specify a different output file name or remove the existing directory.",
				}
			}
			return fmt.Errorf("unable to create output file %s: %w", opts.output, err)
		}
		if err := fp.Close(); err != nil {
			return fmt.Errorf("unable to close output file %s: %w", opts.output, err)
		}
		if !outputExisted {
			// the file was only created to fail early, do not leave it empty if the backup fails
			defer func() {
				if retErr != nil {
					removeEmptyFile(opts.output, logger)
				}
			}()
		}

		// create a temporary directory as the working directory for OCI store
		tempDir, err := os.MkdirTemp("", "oras-backup-*")
		if err != nil {
			return fmt.Errorf("failed to create temporary directory for backup: %w", err)
		}
		defer func() {
			if err := os.RemoveAll(tempDir); err != nil {
				logger.Debugf("failed to remove temporary directory %s: %v", tempDir, err)
			}
		}()
		dstRoot = tempDir
	default:
		// this should not happen, just a safeguard
		return fmt.Errorf("unsupported output format")
	}

	// Prepare copy sources and destination
	newSource := func(repo string) (oras.ReadOnlyGraphTarget, error) {
		return opts.NewRepository(repo, opts.Common, logger)
	}
	dstOCI, err := oci.New(dstRoot)
	if err != nil {
		return fmt.Errorf("failed to prepare OCI store for backup: %w", err)
	}
	repos := make([]string, len(opts.sources))
	for i, source := range opts.sources {
		repos[i] = source.repository
	}
	statusHandler, metadataHandler := display.NewBackupHandler(opts.Printer, opts.TTY, repos, dstOCI)
	return doBackup(ctx, opts, logger, newSource, dstOCI, dstRoot, startTime, statusHandler, metadataHandler)
}

// backupSet holds the resolved tags of a repository to back up.
type backupSet struct {
	repository string
	src        oras.ReadOnlyGraphTarget
	tags       []string
	roots      []ocispec.Descriptor
}

func doBackup(
	ctx context.Context,
	opts *backupOptions,
	logger logrus.FieldLogger,
	newSource func(repo string) (oras.ReadOnlyGraphTarget, error),
	dstOCI oras.GraphTarget,
	dstRoot string,
	startTime time.Time,
	statusHandler status.BackupHandler,
	metadataHandler metadata.BackupHandler,
) error {
	// Resolve the tags of every repository before backing up anything
	sets := make([]backupSet, 0, len(opts.sources))
	for _, source := range opts.sources {
		set, err := resolveBackupSet(ctx, opts, logger, newSource, source)
		if err != nil {
			return err
		}
		sets = append(sets, set)
	}
	// Back up the tags of every repository into the same store, so blobs shared
	// between repositories are stored once. With several repositories, a tag
	// alone does not say where it came from, so tags are reported as full
	// references.
	multiple := len(sets) > 1
	var repositories, tags, found []string
	var srcRepos []oras.ReadOnlyGraphTarget
	var roots []ocispec.Descriptor
	for _, set := range sets {
		for i, tag := range set.tags {
			repositories = append(repositories, set.repository)
			srcRepos = append(srcRepos, set.src)
			tags = append(tags, tag)
			roots = append(roots, set.roots[i])
			if multiple {
				tag = set.repository + ":" + tag
			}
			found = append(found, tag)
		}
	}
	if err := metadataHandler.OnTagsFound(found); err != nil {
		return err
	}

	// Prepare copy options
	copyGraphOpts := oras.DefaultCopyGraphOptions
	copyGraphOpts.Concurrency = opts.Concurrency.Concurrency
	copyGraphOpts.PreCopy = statusHandler.PreCopy
	copyGraphOpts.PostCopy = statusHandler.PostCopy
	copyGraphOpts.OnCopySkipped = statusHandler.OnCopySkipped
	extCopyGraphOpts := oras.ExtendedCopyGraphOptions{
		CopyGraphOptions: copyGraphOpts,
		FindPredecessors: func(ctx context.Context, src content.ReadOnlyGraphStorage, desc ocispec.Descriptor) ([]ocispec.Descriptor, error) {
			return registry.Referrers(ctx, src, desc, "")
		},
	}

	for i, tag := range tags {
		srcRepo := srcRepos[i]
		// Store the full reference (e.g. localhost:5000/repo:v1) in
		// org.opencontainers.image.ref.name, as described in
		// docs/proposals/backup-restore-multi.md. The OCI store writes the
		// reference passed to Tag into that annotation.
		fullRef := repositories[i] + ":" + tag

		referrerCount, err := func() (referrerCount int, retErr error) {
			trackedDst, err := statusHandler.StartTracking(dstOCI)
			if err != nil {
				return 0, err
			}
			defer func() {
				stopErr := statusHandler.StopTracking()
				if retErr == nil {
					retErr = stopErr
				}
			}()

			if opts.includeReferrers {
				return backupTagWithReferrers(ctx, srcRepo, trackedDst, fullRef, roots[i], extCopyGraphOpts)
			}
			return 0, backupTag(ctx, srcRepo, trackedDst, fullRef, roots[i], copyGraphOpts)
		}()
		if err != nil {
			return fmt.Errorf("failed to back up tag %q from %q to %q: %w", tag, repositories[i], dstRoot, oerrors.UnwrapCopyError(err))
		}
		if err := untagLegacyRef(ctx, dstOCI, tag); err != nil {
			return fmt.Errorf("failed to remove tag-only entry %q from %q: %w", tag, dstRoot, err)
		}
		if err := metadataHandler.OnArtifactPulled(found[i], referrerCount); err != nil {
			return err
		}
	}

	if err := finalizeBackupOutput(dstRoot, opts, logger, metadataHandler); err != nil {
		return err
	}
	duration := time.Since(startTime)
	return metadataHandler.OnBackupCompleted(len(tags), opts.output, duration)
}

// resolveBackupSet resolves the tags to back up from the repository of source.
func resolveBackupSet(ctx context.Context, opts *backupOptions, logger logrus.FieldLogger, newSource func(repo string) (oras.ReadOnlyGraphTarget, error), source backupSource) (backupSet, error) {
	srcRepo, err := newSource(source.repository)
	if err != nil {
		return backupSet{}, fmt.Errorf("failed to prepare repository %s for backup: %w", source.repository, err)
	}
	tags, roots, err := resolveTags(ctx, srcRepo, source.tags)
	if err != nil {
		return backupSet{}, err
	}
	skipped := 0
	if len(opts.Platforms.Platforms) > 0 {
		var replaced map[string]ocispec.Descriptor
		named := len(source.tags) > 0
		if len(opts.Platforms.Platforms) == 1 {
			tags, roots, replaced, skipped, err = selectPlatformRoots(ctx, srcRepo, tags, roots, opts.Platforms.Platforms[0], named, logger)
		} else {
			filtered := manifestutil.NewFilteredIndexSource(srcRepo)
			tags, roots, replaced, skipped, err = selectPlatformsRoots(ctx, filtered, tags, roots, opts.Platforms.Platforms, named, logger)
			srcRepo = filtered.Target()
		}
		if err != nil {
			return backupSet{}, err
		}
		// Without --include-referrers the help text covers the change, and no lookup is made.
		if opts.includeReferrers {
			for i, tag := range tags {
				if index, ok := replaced[tag]; ok {
					warnDroppedIndexReferrers(ctx, srcRepo, logger, tag, index, roots[i])
				}
			}
		}
	}
	if len(tags) == 0 && skipped > 0 {
		return backupSet{}, &oerrors.Error{
			Err:            fmt.Errorf("no tagged artifact in repository %q has a manifest for the requested platform", source.repository),
			Recommendation: "Try another platform, or remove --platform to back up every tagged artifact",
		}
	}
	if len(tags) == 0 {
		return backupSet{}, &oerrors.Error{
			Err:            fmt.Errorf("no tags found in repository %q", source.repository),
			Recommendation: fmt.Sprintf(`If you want to list available tags in %q, use "oras repo tags"`, source.repository),
		}
	}
	return backupSet{repository: source.repository, src: srcRepo, tags: tags, roots: roots}, nil
}

// parseBackupSources parses the references to back up. References to the same
// repository are merged into one tag list, where no tags means every tag.
// References to different registries are rejected.
func parseBackupSources(artifactRefs []string) ([]backupSource, error) {
	var sources []backupSource
	index := make(map[string]int) // repository -> index in sources
	for _, artifactRef := range artifactRefs {
		repo, tags, err := parseArtifactReferences(artifactRef)
		if err != nil {
			return nil, err
		}
		if len(sources) > 0 {
			first, _, _ := strings.Cut(sources[0].repository, "/")
			if host, _, _ := strings.Cut(repo, "/"); host != first {
				return nil, &oerrors.Error{
					Err:            fmt.Errorf("backing up from more than one registry is not supported yet: %q and %q", first, host),
					Recommendation: "Back up the repositories of each registry into a separate output",
				}
			}
		}
		i, ok := index[repo]
		if !ok {
			index[repo] = len(sources)
			sources = append(sources, backupSource{repository: repo, tags: tags})
			continue
		}
		if sources[i].tags == nil || tags == nil {
			// no tags means every tag
			sources[i].tags = nil
			continue
		}
		for _, tag := range tags {
			if !slices.Contains(sources[i].tags, tag) {
				sources[i].tags = append(sources[i].tags, tag)
			}
		}
	}
	return sources, nil
}

// untagLegacyRef removes a tag-only entry for tag from dst. Backups created by
// earlier versions store only the tag, so backing up into such an output would
// otherwise leave two entries that restore to the same tag.
func untagLegacyRef(ctx context.Context, dst oras.GraphTarget, tag string) error {
	untagger, ok := dst.(interface {
		Untag(ctx context.Context, reference string) error
	})
	if !ok {
		return nil
	}
	if err := untagger.Untag(ctx, tag); err != nil && !errors.Is(err, errdef.ErrNotFound) {
		return err
	}
	return nil
}

// backupTag copies the artifact identified by the tag from src to dst.
func backupTag(ctx context.Context, src oras.ReadOnlyGraphTarget, dst oras.GraphTarget, tag string, root ocispec.Descriptor, copyGraphOpts oras.CopyGraphOptions) error {
	if err := oras.CopyGraph(ctx, src, dst, root, copyGraphOpts); err != nil {
		return err
	}
	if err := dst.Tag(ctx, root, tag); err != nil {
		return fmt.Errorf("failed to tag %q with %q: %w", root.Digest.String(), tag, err)
	}
	return nil
}

// annotationBackupReferrers records, on the index.json entry of a tag backed
// up with --include-referrers, the referrers that the tag has in its source
// repository, as a comma-separated list of digests. An empty value records that
// the tag has no referrers.
//
// The OCI layout finds referrers by subject digest only, so when several
// repositories in a backup hold the same manifest, the layout cannot tell the
// referrers of one repository from those of another. Restore pushes only the
// recorded referrers of each tag.
const annotationBackupReferrers = "org.oras.backup.referrers"

// backupTagWithReferrers copies the artifact identified by tag and its referrers from src to dst.
// It records the referrers of the artifact in src on the entry of tag in dst, and returns their number.
func backupTagWithReferrers(ctx context.Context, src oras.ReadOnlyGraphTarget, dst oras.GraphTarget, tag string, root ocispec.Descriptor, extCopyGraphOpts oras.ExtendedCopyGraphOptions) (int, error) {
	if err := recursiveCopy(ctx, src, dst, tag, root, extCopyGraphOpts); err != nil {
		return 0, err
	}
	// Find the referrers in src, not in dst: dst holds every repository in the
	// backup, and lists the referrers of root in all of them.
	referrers, err := findReferrers(ctx, src, tag, root, extCopyGraphOpts)
	if err != nil {
		return 0, err
	}
	if err := dst.Tag(ctx, withBackupReferrers(root, referrers), tag); err != nil {
		return 0, fmt.Errorf("failed to record the referrers of %q: %w", tag, err)
	}
	return len(referrers), nil
}

// withBackupReferrers returns a copy of desc with the digests of referrers
// recorded in annotationBackupReferrers.
func withBackupReferrers(desc ocispec.Descriptor, referrers []ocispec.Descriptor) ocispec.Descriptor {
	digests := make([]string, 0, len(referrers))
	for _, referrer := range referrers {
		digests = append(digests, referrer.Digest.String())
	}
	slices.Sort(digests)
	digests = slices.Compact(digests)

	annotations := make(map[string]string, len(desc.Annotations)+1)
	maps.Copy(annotations, desc.Annotations)
	annotations[annotationBackupReferrers] = strings.Join(digests, ",")
	desc.Annotations = annotations
	return desc
}

// countReferrers counts the total number of referrers for the given artifact identified by tag, including the referrers
// of its children manifests if the artifact is an image index or manifest list.
func countReferrers(ctx context.Context, target oras.ReadOnlyGraphTarget, tag string, root ocispec.Descriptor, extCopyGraphOpts oras.ExtendedCopyGraphOptions) (int, error) {
	referrers, err := findReferrers(ctx, target, tag, root, extCopyGraphOpts)
	if err != nil {
		return 0, err
	}
	return len(referrers), nil
}

// findReferrers finds the referrers of the artifact identified by tag recursively, including the referrers
// of its children manifests if the artifact is an image index or manifest list.
func findReferrers(ctx context.Context, target oras.ReadOnlyGraphTarget, tag string, root ocispec.Descriptor, extCopyGraphOpts oras.ExtendedCopyGraphOptions) ([]ocispec.Descriptor, error) {
	isIndex := root.MediaType == ocispec.MediaTypeImageIndex || root.MediaType == docker.MediaTypeManifestList
	var index ocispec.Index
	if isIndex {
		manifestBytes, err := content.FetchAll(ctx, target, root)
		if err != nil {
			return nil, fmt.Errorf("failed to fetch content of tag %q, digest %q: %w", tag, root.Digest.String(), err)
		}
		if err = json.Unmarshal(manifestBytes, &index); err != nil {
			return nil, fmt.Errorf("failed to unmarshal index for tag %q, digest %q: %w", tag, root.Digest.String(), err)
		}
		extCopyGraphOpts.FindPredecessors = dropIndexChildren(extCopyGraphOpts.FindPredecessors, root, index.Manifests)
	}

	referrers, err := graph.RecursiveFindReferrers(ctx, target, []ocispec.Descriptor{root}, extCopyGraphOpts)
	if err != nil {
		return nil, fmt.Errorf("failed to count referrers for tag %q, digest %q: %w", tag, root.Digest.String(), err)
	}
	if !isIndex {
		// If the root is not an image index or manifest list, we have found all referrers
		return referrers, nil
	}

	// find referrers of children manifests
	childrenReferrers, err := graph.RecursiveFindReferrers(ctx, target, index.Manifests, extCopyGraphOpts)
	if err != nil {
		return nil, fmt.Errorf("failed to count referrers for children manifests of tag %q, digest %q: %w", tag, root.Digest.String(), err)
	}
	return append(referrers, childrenReferrers...), nil
}

// dropIndexChildren wraps findPredecessors so that the children of index are
// not reported as referrers of index. A registry without Referrers API support
// may report them so, see prepareCopyOption.
func dropIndexChildren(findPredecessors func(context.Context, content.ReadOnlyGraphStorage, ocispec.Descriptor) ([]ocispec.Descriptor, error), index ocispec.Descriptor, children []ocispec.Descriptor) func(context.Context, content.ReadOnlyGraphStorage, ocispec.Descriptor) ([]ocispec.Descriptor, error) {
	if findPredecessors == nil {
		findPredecessors = func(ctx context.Context, src content.ReadOnlyGraphStorage, desc ocispec.Descriptor) ([]ocispec.Descriptor, error) {
			return registry.Referrers(ctx, src, desc, "")
		}
	}
	return func(ctx context.Context, src content.ReadOnlyGraphStorage, desc ocispec.Descriptor) ([]ocispec.Descriptor, error) {
		descs, err := findPredecessors(ctx, src, desc)
		if err != nil || !content.Equal(desc, index) {
			return descs, err
		}
		return slices.DeleteFunc(slices.Clone(descs), func(predecessor ocispec.Descriptor) bool {
			return slices.ContainsFunc(children, func(child ocispec.Descriptor) bool {
				return content.Equal(child, predecessor)
			})
		}), nil
	}
}

// finalizeBackupOutput finalizes the backup output by removing temporary directories and exporting to a tar archive if needed.
func finalizeBackupOutput(dstRoot string, opts *backupOptions, logger logrus.FieldLogger, metadataHandler metadata.BackupHandler) (returnErr error) {
	// Remove ingest dir for a cleaner output
	ingestDir := filepath.Join(dstRoot, "ingest")
	if err := os.RemoveAll(ingestDir); err != nil && !errors.Is(err, fs.ErrNotExist) {
		logger.Debugf("failed to remove ingest directory: %v", err)
	}
	if opts.outputFormat != outputFormatTar {
		// If output format is not a tar, we are done
		return nil
	}

	// exporting the backup to a tar archive
	if err := metadataHandler.OnTarExporting(opts.output); err != nil {
		return err
	}
	tarFile, err := os.Create(opts.output)
	if err != nil {
		return fmt.Errorf("failed to create output file %s: %w", opts.output, err)
	}
	defer func() {
		err := tarFile.Close()
		if returnErr == nil {
			returnErr = err
		}
	}()
	if err := orasio.TarDirectory(tarFile, dstRoot); err != nil {
		// remove the output file in case of error
		if err := os.Remove(opts.output); err != nil && !errors.Is(err, fs.ErrNotExist) {
			logger.Debugf("failed to remove output file %s: %v", opts.output, err)
		}
		return fmt.Errorf("failed to create tar archive at %s: %w", opts.output, err)
	}
	fi, err := os.Stat(opts.output)
	if err != nil {
		return fmt.Errorf("failed to stat output file %s: %w", opts.output, err)
	}
	return metadataHandler.OnTarExported(opts.output, fi.Size())
}

// removeEmptyFile removes the file at path if it exists and is empty.
func removeEmptyFile(path string, logger logrus.FieldLogger) {
	fi, err := os.Stat(path)
	if err != nil || !fi.Mode().IsRegular() || fi.Size() != 0 {
		return
	}
	if err := os.Remove(path); err != nil {
		logger.Debugf("failed to remove empty output file %s: %v", path, err)
	}
}

// errPlatformMismatch is returned for an image built only for other platforms.
var errPlatformMismatch = fmt.Errorf("%w: no manifest for the requested platform", errdef.ErrNotFound)

// selectPlatformRoots replaces each root with its manifest for platform. A listed tag
// that is built only for other platforms is skipped with a warning; a named one fails.
// replaced maps each tag whose index was replaced by a manifest to that index.
func selectPlatformRoots(ctx context.Context, src content.ReadOnlyStorage, tags []string, roots []ocispec.Descriptor, platform *ocispec.Platform, named bool, logger logrus.FieldLogger) (keptTags []string, keptRoots []ocispec.Descriptor, replaced map[string]ocispec.Descriptor, skipped int, err error) {
	replaced = make(map[string]ocispec.Descriptor)
	for i, tag := range tags {
		root, err := selectPlatform(ctx, src, roots[i], platform)
		if err != nil {
			if errors.Is(err, errPlatformMismatch) && !named {
				logger.Warnf("skipping tag %q: %v", tag, err)
				skipped++
				continue
			}
			return nil, nil, nil, 0, fmt.Errorf("failed to select the platform for tag %q: %w", tag, err)
		}
		if root.Digest != roots[i].Digest {
			replaced[tag] = roots[i]
		}
		keptTags = append(keptTags, tag)
		keptRoots = append(keptRoots, root)
	}
	return keptTags, keptRoots, replaced, skipped, nil
}

// selectPlatformsRoots is selectPlatformRoots for more than one platform. A tag that
// matches only some of them is backed up with a warning if named, else a debug message.
func selectPlatformsRoots(ctx context.Context, src *manifestutil.FilteredIndexSource, tags []string, roots []ocispec.Descriptor, platforms []*ocispec.Platform, named bool, logger logrus.FieldLogger) (keptTags []string, keptRoots []ocispec.Descriptor, replaced map[string]ocispec.Descriptor, skipped int, err error) {
	replaced = make(map[string]ocispec.Descriptor)
	for i, tag := range tags {
		root, unmatched, err := selectPlatforms(ctx, src, roots[i], platforms)
		if err != nil {
			if errors.Is(err, errPlatformMismatch) && !named {
				logger.Warnf("skipping tag %q: %v", tag, err)
				skipped++
				continue
			}
			return nil, nil, nil, 0, fmt.Errorf("failed to select the platforms for tag %q: %w", tag, err)
		}
		if len(unmatched) > 0 {
			logf := logger.Debugf
			if named {
				logf = logger.Warnf
			}
			logf("tag %q has no manifest for platform(s) [%s]; backing up the matching ones", tag, strings.Join(unmatched, ", "))
		}
		if root.Digest != roots[i].Digest {
			replaced[tag] = roots[i]
		}
		keptTags = append(keptTags, tag)
		keptRoots = append(keptRoots, root)
	}
	return keptTags, keptRoots, replaced, skipped, nil
}

// selectPlatforms returns root filtered to platforms, and the platforms it has no manifest
// for. A filtered index is added to src, which serves it under its new digest.
func selectPlatforms(ctx context.Context, src *manifestutil.FilteredIndexSource, root ocispec.Descriptor, platforms []*ocispec.Platform) (ocispec.Descriptor, []string, error) {
	if !descriptor.IsIndex(root) {
		var unmatched []string
		for _, platform := range platforms {
			if _, err := selectPlatform(ctx, src, root, platform); errors.Is(err, errPlatformMismatch) {
				unmatched = append(unmatched, manifestutil.FormatPlatform(platform))
			} else if err != nil {
				return ocispec.Descriptor{}, nil, err
			}
		}
		if len(unmatched) == len(platforms) {
			return ocispec.Descriptor{}, nil, errPlatformMismatch
		}
		return root, unmatched, nil
	}
	indexContent, err := content.FetchAll(ctx, src, root)
	if err != nil {
		return ocispec.Descriptor{}, nil, err
	}
	var index ocispec.Index
	if err := json.Unmarshal(indexContent, &index); err != nil {
		return ocispec.Descriptor{}, nil, fmt.Errorf("failed to parse %s %s: %w", root.MediaType, root.Digest, err)
	}
	if !slices.ContainsFunc(index.Manifests, func(m ocispec.Descriptor) bool { return m.Platform != nil }) {
		return root, nil, nil
	}
	kept, unmatched := manifestutil.FilterIndex(index, platforms)
	switch {
	case len(unmatched) == len(platforms):
		return ocispec.Descriptor{}, nil, errPlatformMismatch
	case len(kept) == len(index.Manifests):
		return root, unmatched, nil
	case len(kept) == 1 && index.Manifests[kept[0]].Platform != nil:
		// Like cp, store the manifest rather than an index of one entry.
		return index.Manifests[kept[0]], unmatched, nil
	}
	filteredContent, err := manifestutil.FilterIndexContent(indexContent, kept)
	if err != nil {
		return ocispec.Descriptor{}, nil, fmt.Errorf("failed to filter %s %s: %w", root.MediaType, root.Digest, err)
	}
	filtered := content.NewDescriptorFromBytes(root.MediaType, filteredContent)
	src.Add("", filtered, filteredContent)
	return filtered, unmatched, nil
}

// attestationManifestType is the vnd.docker.reference.type of an attestation manifest
// that BuildKit puts in an index, usually holding the SBOM and provenance.
const attestationManifestType = "attestation-manifest"

// warnDroppedIndexReferrers warns that the referrers of index and the attestation manifests
// inside it are not backed up, as the backup tags selected in place of index. A failed
// lookup is logged at debug level, because a warning must never fail a backup.
func warnDroppedIndexReferrers(ctx context.Context, src oras.ReadOnlyGraphTarget, logger logrus.FieldLogger, tag string, index, selected ocispec.Descriptor) {
	var dropped []string
	referrers, err := registry.Referrers(ctx, src, index, "")
	if err != nil {
		logger.Debugf("failed to list the referrers of the multi-platform index for tag %q: %v", tag, err)
	} else if len(referrers) > 0 {
		dropped = append(dropped, fmt.Sprintf("%d referrer(s)", len(referrers)))
	}
	// A filtered index keeps the attestation manifests of the images it keeps.
	if !descriptor.IsIndex(selected) {
		var manifests ocispec.Index
		if err := fetchJSON(ctx, src, index, &manifests); err != nil {
			logger.Debugf("failed to read the multi-platform index for tag %q: %v", tag, err)
		} else if n := countAttestationManifests(manifests); n > 0 {
			dropped = append(dropped, fmt.Sprintf("%d attestation manifest(s)", n))
		}
	}
	if len(dropped) == 0 {
		return
	}
	logger.Warnf("tag %q: %s of the multi-platform index are not backed up with --platform; the backup tags %s", tag, strings.Join(dropped, " and "), selected.Digest)
}

// countAttestationManifests counts the attestation manifests listed in index.
func countAttestationManifests(index ocispec.Index) int {
	n := 0
	for _, m := range index.Manifests {
		if m.Annotations["vnd.docker.reference.type"] == attestationManifestType {
			n++
		}
	}
	return n
}

// selectPlatform returns the manifest for platform from a multi-platform index, or the
// image itself if it was built for platform. Anything without a platform is returned as is.
func selectPlatform(ctx context.Context, src content.ReadOnlyStorage, root ocispec.Descriptor, platform *ocispec.Platform) (ocispec.Descriptor, error) {
	switch root.MediaType {
	case ocispec.MediaTypeImageIndex, docker.MediaTypeManifestList:
		var index ocispec.Index
		if err := fetchJSON(ctx, src, root, &index); err != nil {
			return ocispec.Descriptor{}, err
		}
		hasPlatform := false
		for _, m := range index.Manifests {
			if m.Platform == nil {
				continue
			}
			hasPlatform = true
			if manifestutil.PlatformMatches(m.Platform, platform) {
				return m, nil
			}
		}
		if !hasPlatform {
			return root, nil
		}
		return ocispec.Descriptor{}, errPlatformMismatch
	case ocispec.MediaTypeImageManifest, docker.MediaTypeManifest:
		var manifest ocispec.Manifest
		if err := fetchJSON(ctx, src, root, &manifest); err != nil {
			return ocispec.Descriptor{}, err
		}
		if manifest.Config.MediaType != ocispec.MediaTypeImageConfig && manifest.Config.MediaType != docker.MediaTypeConfig {
			return root, nil
		}
		var config ocispec.Platform
		if err := fetchJSON(ctx, src, manifest.Config, &config); err != nil {
			return ocispec.Descriptor{}, err
		}
		if config.OS == "" && config.Architecture == "" {
			return root, nil
		}
		if manifestutil.PlatformMatches(&config, platform) {
			return root, nil
		}
		return ocispec.Descriptor{}, errPlatformMismatch
	default:
		return root, nil
	}
}

// fetchJSON fetches desc from src and decodes it into v.
func fetchJSON(ctx context.Context, src content.ReadOnlyStorage, desc ocispec.Descriptor, v any) error {
	data, err := content.FetchAll(ctx, src, desc)
	if err != nil {
		return err
	}
	if err := json.Unmarshal(data, v); err != nil {
		return fmt.Errorf("failed to parse %s %s: %w", desc.MediaType, desc.Digest, err)
	}
	return nil
}

// resolveTags resolves tags to their descriptors.
// It returns the resolved tags and their corresponding descriptors.
func resolveTags(ctx context.Context, target oras.ReadOnlyTarget, specifiedTags []string) ([]string, []ocispec.Descriptor, error) {
	var descs []ocispec.Descriptor
	resolve := func(tags []string) error {
		for _, tag := range tags {
			desc, err := oras.Resolve(ctx, target, tag, oras.DefaultResolveOptions)
			if err != nil {
				return fmt.Errorf("failed to resolve tag %q: %w", tag, err)
			}
			descs = append(descs, desc)
		}
		return nil
	}
	if len(specifiedTags) > 0 {
		// resolve the specified tags
		descs = make([]ocispec.Descriptor, 0, len(specifiedTags))
		if err := resolve(specifiedTags); err != nil {
			return nil, nil, err
		}
		return specifiedTags, descs, nil
	}

	// discover all tags in the repository and resolve them
	var tags []string
	tagLister, ok := target.(registry.TagLister)
	if !ok {
		return nil, nil, errTagListNotSupported
	}
	if err := tagLister.Tags(ctx, "", func(gotTags []string) error {
		if err := resolve(gotTags); err != nil {
			return err
		}
		tags = append(tags, gotTags...)
		return nil
	}); err != nil {
		return nil, nil, fmt.Errorf("failed to find tags: %w", err)
	}
	return tags, descs, nil
}

// parseArtifactReferences parses the input string into a repository
// and a slice of tags.
func parseArtifactReferences(artifactRefs string) (string, []string, error) {
	// validate input
	if artifactRefs == "" {
		return "", nil, errors.New("artifact reference cannot be empty")
	}
	// reject digest references early
	if strings.ContainsRune(artifactRefs, '@') {
		return "", nil, fmt.Errorf("digest references are not supported: %q", artifactRefs)
	}
	refParts := strings.Split(artifactRefs, ",")
	// A trailing ':' denotes an empty tag. oras-go v3 rejects it as a missing
	// tag, so strip it before parsing; an empty main tag combined with extra
	// tags is still rejected below.
	mainRef := strings.TrimSuffix(refParts[0], ":")
	extraTags := refParts[1:]

	// validate repository
	parsedRepo, err := repository.ParseReference(mainRef)
	if err != nil {
		return "", nil, fmt.Errorf("invalid reference %q: %w", mainRef, err)
	}
	mainTag := parsedRepo.Tag
	parsedRepo.Tag = "" // clear the tag
	repository := parsedRepo.String()
	if mainTag == "" && len(extraTags) == 0 {
		// no tags
		return repository, nil, nil
	}

	// validate each tag
	tags := append([]string{mainTag}, extraTags...)
	for _, tag := range tags {
		if tag == "" {
			return "", nil, fmt.Errorf("empty tag in reference %q", artifactRefs)
		}
		parsedRepo.Tag = tag
		if err := parsedRepo.ValidateTag(); err != nil {
			return "", nil, fmt.Errorf("invalid tag %q in reference %q: %w", tag, artifactRefs, err)
		}
		parsedRepo.Tag = ""
	}
	return repository, tags, nil
}
