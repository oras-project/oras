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
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/opencontainers/go-digest"
	ocispec "github.com/opencontainers/image-spec/specs-go/v1"
	"github.com/oras-project/oras-go/v3"
	"github.com/oras-project/oras-go/v3/content"
	"github.com/oras-project/oras-go/v3/content/oci"
	"github.com/oras-project/oras-go/v3/errdef"
	"github.com/oras-project/oras-go/v3/registry"
	"github.com/oras-project/oras-go/v3/registry/remote/auth"
	"github.com/oras-project/oras-go/v3/registry/remote/errcode"
	"github.com/oras-project/oras-go/v3/registry/remote/properties"
	"github.com/sirupsen/logrus"
	"github.com/spf13/cobra"
	"golang.org/x/sync/errgroup"
	"oras.land/oras/cmd/oras/internal/argument"
	"oras.land/oras/cmd/oras/internal/command"
	"oras.land/oras/cmd/oras/internal/display"
	"oras.land/oras/cmd/oras/internal/display/metadata"
	"oras.land/oras/cmd/oras/internal/display/status"
	oerrors "oras.land/oras/cmd/oras/internal/errors"
	"oras.land/oras/cmd/oras/internal/option"
	"oras.land/oras/internal/contentutil"
	"oras.land/oras/internal/descriptor"
	"oras.land/oras/internal/docker"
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
	dryRun           bool

	// derived options
	outputFormat  outputFormat
	sources       []backupSource
	outputExisted bool // the tar output already existed before this run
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

Credentials come from "oras login" or --registry-config. --registry-config uses only that file, not auth.json or the default Docker config. TLS, plain HTTP, and referrers API support are read per host from registries.conf and certs.d. A host marked insecure = true in registries.conf tries unverified HTTPS first and falls back to plain HTTP.

--include-referrers backs up referrers of every repository. Each repository's referrers are recorded with the OCI referrers tag schema, so a referrer is restored only into the repository it came from.

With --platform, a multi-platform image is backed up as the manifest for that platform, and an image built for another platform is left out. With more than one platform, it is backed up as an index of the matching manifests, the manifest itself when only one matches, or the original index when all match. Artifacts without a platform, such as Helm charts and SBOMs, are copied unchanged. Referrers of a multi-platform index (e.g. signatures) are not kept when the index is replaced, nor are attestations inside the index when a single manifest is kept, and --include-referrers warns when it leaves some out. Signatures made on each platform manifest (e.g. "cosign sign --recursive", or notation signing each manifest) are kept with --include-referrers.

--dry-run resolves the tags and runs the checks of a backup, then reports the tags, their referrer counts and the estimated size of the backup without writing the output. Only manifests are fetched: the size is computed from the descriptors they list, counting blobs shared between tags once.

When a repository fails, the run stops and that repository is restored to the tags it had before this backup. Repositories that already succeeded are kept. A new tar output is still written with those repositories, and an existing tar output is left unchanged. When several repositories were requested, the command reports which ones succeeded, failed, or were not backed up. A dry run writes nothing and does not report a partial backup.`,
		Example: `  # Back up a single artifact to a directory
  oras backup --output hello localhost:5000/hello:v1

  # Back up to a tar archive
  oras backup --output hello.tar localhost:5000/hello:v1

  # Back up an artifact along with its referrers (e.g. attestations, SBOMs)
  oras backup --output hello --include-referrers localhost:5000/hello:v1

  # Back up only one platform of a multi-platform artifact (the stored tag points at that platform's manifest, not the index)
  oras backup --output hello --platform linux/arm64 localhost:5000/hello:v1

  # Back up two platforms of a multi-platform artifact (the stored tag points at an index of the matching manifests)
  oras backup --output hello --platform linux/amd64,linux/arm64 localhost:5000/hello:v1

  # Back up multiple specific tags
  oras backup --output hello localhost:5000/hello:v1,v2,v3

  # Back up all tagged artifacts in a repository
  oras backup --output hello localhost:5000/hello

  # Preview a backup without writing the output
  oras backup --output hello.tar --dry-run localhost:5000/hello

  # Back up several repositories from one registry into one tar archive, storing shared blobs once
  oras backup --output bases.tar localhost:5000/alpine:3.18.0,3.19.0 localhost:5000/busybox

  # Back up repositories from more than one registry
  oras backup --output multi.tar registry.example.com/app:v1 registry.example.org/lib:v2

  # Log in before backing up from a private registry
  oras login registry.example.com
  oras backup --output hello registry.example.com/hello:v1

  # Set custom concurrency level
  oras backup --output hello --concurrency 6 localhost:5000/hello:v1`,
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
	cmd.Flags().BoolVar(&opts.dryRun, "dry-run", false, "simulate the backup process, fetching only manifests and without writing the output")
	opts.FlagDescription = "back up only the manifests matching the platforms"
	opts.UseContainersRegistryConfig()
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

	// Prepare copy sources
	newSource := func(repo string) (oras.ReadOnlyGraphTarget, error) {
		return opts.NewRepository(repo, opts.Common, logger)
	}
	repos := make([]string, len(opts.sources))
	for i, source := range opts.sources {
		repos[i] = source.repository
	}
	if opts.dryRun {
		// a dry run never creates or changes the output
		if err := checkBackupOutput(opts.output, opts.outputFormat); err != nil {
			return err
		}
		statusHandler, metadataHandler := display.NewBackupHandler(opts.Printer, opts.TTY, repos, nil, true)
		return doBackup(ctx, opts, logger, newSource, nil, "", startTime, statusHandler, metadataHandler)
	}

	var dstRoot string
	switch opts.outputFormat {
	case outputFormatDir:
		dstRoot = opts.output
	case outputFormatTar:
		// test if the output file can be created and fail early if there is an issue
		_, statErr := os.Stat(opts.output)
		opts.outputExisted = statErr == nil
		outputExisted := opts.outputExisted
		fp, err := os.OpenFile(opts.output, os.O_CREATE|os.O_WRONLY, 0666)
		if err != nil {
			if fi, statErr := os.Stat(opts.output); statErr == nil && fi.IsDir() {
				return errTarOutputIsDirectory(opts.output)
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

	// Prepare copy destination
	dstOCI, err := oci.New(dstRoot)
	if err != nil {
		return fmt.Errorf("failed to prepare OCI store for backup: %w", err)
	}
	statusHandler, metadataHandler := display.NewBackupHandler(opts.Printer, opts.TTY, repos, dstOCI, false)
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
	statusHandler status.CopyStatusHandler,
	metadataHandler metadata.BackupHandler,
) error {
	// Resolve every repository before copying so a missing tag fails before
	// earlier repositories are downloaded. Then back up one repository at a
	// time so a later copy failure can keep the repositories that already
	// succeeded. Blobs shared between repositories are stored once in the
	// same layout. Backup stays fail-fast, matching restore's current
	// fail-fast-only rules setting: the first repository failure stops the
	// run, restores that repository to its previous tags, keeps the
	// repositories that already succeeded, and reports what succeeded.
	if err := metadataHandler.OnBackupStarted(len(opts.sources)); err != nil {
		return err
	}

	copyGraphOpts := oras.DefaultCopyGraphOptions
	copyGraphOpts.Concurrency = opts.Concurrency.Concurrency
	copyGraphOpts.PreCopy = statusHandler.PreCopy
	copyGraphOpts.PostCopy = statusHandler.PostCopy
	copyGraphOpts.OnCopySkipped = statusHandler.OnCopySkipped
	extCopyGraphOpts := oras.ExtendedCopyGraphOptions{
		CopyGraphOptions: copyGraphOpts,
	}

	results := make([]metadata.BackupRepositoryResult, len(opts.sources))
	for i, source := range opts.sources {
		results[i] = metadata.BackupRepositoryResult{Repository: source.repository, Skipped: true}
	}
	stats := newBackupStats()
	var tagsBackedUp int
	// A failed print must not discard a backup that is still being written,
	// so the first one is kept and returned after the output is finalized.
	var printErr error
	keepPrintErr := func(err error) {
		if printErr == nil {
			printErr = err
		}
	}
	fetcher := content.Fetcher(dstOCI)
	if opts.dryRun {
		fetcher = nil
	}

	stop := func(index int, before map[string]ocispec.Descriptor, err error, rollback bool) error {
		if rollback && !opts.dryRun {
			if restoreErr := restoreBackupSnapshot(ctx, dstOCI, before); restoreErr != nil {
				return fmt.Errorf("%w; failed to restore the incomplete backup of %q: %w", err, opts.sources[index].repository, restoreErr)
			}
		}
		results[index].Skipped = false
		results[index].Failed = true
		results[index].Reason = backupFailureReason(err)
		return reportPartialBackup(dstRoot, opts, logger, metadataHandler, results, opts.sources[index].repository, err)
	}
	fail := func(index int, before map[string]ocispec.Descriptor, err error) error {
		return stop(index, before, err, true)
	}

	sets := make([]backupSet, len(opts.sources))
	for i, source := range opts.sources {
		set, err := resolveBackupSet(ctx, opts, logger, newSource, source)
		if err != nil {
			results[i].Skipped = false
			results[i].Failed = true
			results[i].Reason = backupFailureReason(err)
			return reportPartialBackup(dstRoot, opts, logger, metadataHandler, results, source.repository, err)
		}
		sets[i] = set
	}

	for i, set := range sets {
		if err := metadataHandler.OnRepositoryStarted(i+1, len(opts.sources), set.repository); err != nil {
			if opts.dryRun {
				return stop(i, nil, err, false)
			}
			keepPrintErr(err)
		}
		before, err := snapshotBackupTags(ctx, dstOCI)
		if err != nil {
			return stop(i, nil, err, false)
		}
		if err := metadataHandler.OnTagsFound(set.tags); err != nil {
			if opts.dryRun {
				return fail(i, before, err)
			}
			keepPrintErr(err)
		}

		repoStats := newDigestCounter()
		if opts.dryRun {
			referrerCounts, tagCounts, tagSizes, err := inspectBackupTags(ctx, opts, set, stats, repoStats)
			if err != nil {
				return fail(i, before, err)
			}
			for j, tag := range set.tags {
				if err := metadataHandler.OnArtifactPulled(set.repository+":"+tag, referrerCounts[j], tagCounts[j], tagSizes[j]); err != nil {
					return fail(i, before, err)
				}
			}
		} else {
			for j, tag := range set.tags {
				referrerCount, nodes, err := backupOneTag(ctx, opts, logger, statusHandler, dstOCI, dstRoot, set, j, copyGraphOpts, extCopyGraphOpts)
				if err != nil {
					return fail(i, before, err)
				}
				tagCount, tagSize, err := stats.add(ctx, fetcher, nodes, repoStats)
				if err != nil {
					return fail(i, before, fmt.Errorf("failed to measure tag %q from %q: %w", tag, set.repository, err))
				}
				if err := metadataHandler.OnArtifactPulled(set.repository+":"+tag, referrerCount, tagCount, tagSize); err != nil {
					keepPrintErr(err)
				}
				tagsBackedUp++
			}
		}
		results[i] = metadata.BackupRepositoryResult{Repository: set.repository, TagCount: len(set.tags)}
		if opts.dryRun {
			tagsBackedUp += len(set.tags)
		}
		if err := metadataHandler.OnRepositoryCompleted(set.repository, len(set.tags), repoStats.count, repoStats.size); err != nil {
			if opts.dryRun {
				if i == len(opts.sources)-1 {
					return err
				}
				return reportPartialBackup(dstRoot, opts, logger, metadataHandler, results, set.repository, err)
			}
			keepPrintErr(err)
		}
	}

	if opts.dryRun {
		if err := metadataHandler.OnBackupSizeEstimated(stats.total.size); err != nil {
			return err
		}
		return metadataHandler.OnBackupCompleted(tagsBackedUp, stats.total.size, opts.output, time.Since(startTime))
	}
	finalizePrintErr, err := finalizeBackupOutput(dstRoot, opts, logger, metadataHandler)
	keepPrintErr(finalizePrintErr)
	if err != nil {
		if printErr != nil {
			return fmt.Errorf("%w; failed to keep the backup: %w", printErr, err)
		}
		return err
	}
	if printErr != nil {
		return printErr
	}
	return metadataHandler.OnBackupCompleted(tagsBackedUp, stats.total.size, opts.output, time.Since(startTime))
}

// backupOneTag copies one tag into dstOCI and returns the referrer count and
// the descriptors that make up the tag.
func backupOneTag(
	ctx context.Context,
	opts *backupOptions,
	logger logrus.FieldLogger,
	statusHandler status.CopyStatusHandler,
	dstOCI oras.GraphTarget,
	dstRoot string,
	set backupSet,
	index int,
	copyGraphOpts oras.CopyGraphOptions,
	extCopyGraphOpts oras.ExtendedCopyGraphOptions,
) (int, []ocispec.Descriptor, error) {
	tag := set.tags[index]
	root := set.roots[index]
	// Store the full reference (e.g. localhost:5000/repo:v1) in
	// org.opencontainers.image.ref.name, as described in
	// docs/proposals/backup-restore-multi.md. The OCI store writes the
	// reference passed to Tag into that annotation.
	fullRef := set.repository + ":" + tag

	var referrerCount int
	var seen *referrerSeen
	if err := func() (retErr error) {
		trackedDst, stopTrack, err := statusHandler.TrackTarget(newBackupTarget(dstOCI, set.src))
		if err != nil {
			return err
		}
		defer func() {
			stopErr := stopTrack()
			if retErr == nil {
				retErr = stopErr
			}
		}()

		if opts.includeReferrers {
			// Record the referrers this copy finds. A later query could name
			// a referrer pushed after the copy, which the backup would not hold.
			seen = &referrerSeen{}
			copyOpts := extCopyGraphOpts
			copyOpts.FindPredecessors = seen.find
			return recursiveCopy(ctx, set.src, trackedDst, fullRef, root, copyOpts)
		}
		return backupTag(ctx, set.src, trackedDst, fullRef, root, copyGraphOpts)
	}(); err != nil {
		return 0, nil, fmt.Errorf("failed to back up tag %q from %q to %q: %w", tag, set.repository, dstRoot, oerrors.UnwrapCopyError(err))
	}
	nodes := []ocispec.Descriptor{root}
	// Record lists after tracking stops so the list blobs are not reported
	// as copied artifacts. The count comes from the referrers the copy found.
	if seen != nil {
		var err error
		referrerCount, err = writeRecordedReferrerLists(ctx, dstOCI, set.repository, set.tags, root, seen)
		if err != nil {
			return 0, nil, fmt.Errorf("failed to record referrers of tag %q from %q: %w", tag, set.repository, err)
		}
		refs, err := recordedReferrerDescriptors(ctx, dstOCI, root, seen)
		if err != nil {
			return 0, nil, fmt.Errorf("failed to list recorded referrers of tag %q from %q: %w", tag, set.repository, err)
		}
		nodes = append(nodes, refs...)
	}
	if err := untagLegacyRef(ctx, logger, dstOCI, set.repository, tag, root, len(opts.sources) > 1); err != nil {
		return 0, nil, fmt.Errorf("failed to remove tag-only entry %q from %q: %w", tag, dstRoot, err)
	}
	return referrerCount, nodes, nil
}

// inspectBackupTags finds the referrers and estimated size of every tag in set
// without writing a backup. Up to --concurrency tags are inspected at a time.
func inspectBackupTags(ctx context.Context, opts *backupOptions, set backupSet, stats *backupStats, repoStats *digestCounter) ([]int, []int, []int64, error) {
	limit := opts.Concurrency.Concurrency
	if limit <= 0 {
		limit = 8 // the default of --concurrency
	}
	g, ctx := errgroup.WithContext(ctx)
	g.SetLimit(limit)

	referrerCounts := make([]int, len(set.tags))
	tagCounts := make([]int, len(set.tags))
	tagSizes := make([]int64, len(set.tags))
	for i, tag := range set.tags {
		g.Go(func() error {
			nodes := []ocispec.Descriptor{set.roots[i]}
			var referrerCount int
			if opts.includeReferrers {
				seen := &referrerSeen{}
				var err error
				referrerCount, err = walkReferrerSubjects(ctx, set.src, set.roots[i], func(ctx context.Context, desc ocispec.Descriptor) ([]ocispec.Descriptor, error) {
					refs, err := seen.find(ctx, set.src, desc)
					if err != nil {
						return nil, err
					}
					refs, err = recordedReferrers(ctx, set.src, desc, refs)
					if err != nil {
						return nil, err
					}
					nodes = append(nodes, refs...)
					return refs, nil
				})
				if err != nil {
					return fmt.Errorf("failed to find referrers of tag %q from %q: %w", tag, set.repository, err)
				}
			}
			tagCount, tagSize, err := stats.add(ctx, set.src, nodes, repoStats)
			if err != nil {
				return fmt.Errorf("failed to estimate the size of tag %q from %q: %w", tag, set.repository, err)
			}
			referrerCounts[i] = referrerCount
			tagCounts[i] = tagCount
			tagSizes[i] = tagSize
			return nil
		})
	}
	if err := g.Wait(); err != nil {
		return nil, nil, nil, err
	}
	return referrerCounts, tagCounts, tagSizes, nil
}

// recordedReferrerDescriptors returns the referrers recorded for root and its
// subjects.
func recordedReferrerDescriptors(ctx context.Context, fetcher content.Fetcher, root ocispec.Descriptor, seen *referrerSeen) ([]ocispec.Descriptor, error) {
	var refs []ocispec.Descriptor
	_, err := walkReferrerSubjects(ctx, fetcher, root, func(ctx context.Context, desc ocispec.Descriptor) ([]ocispec.Descriptor, error) {
		got, err := recordedReferrers(ctx, fetcher, desc, seen.direct(desc.Digest))
		if err != nil {
			return nil, err
		}
		refs = append(refs, got...)
		return got, nil
	})
	return refs, err
}

// reportPartialBackup keeps a partial output when at least one repository
// succeeded, prints the per-repository outcome, and returns the original error
// with a login recommendation when the failure is an authentication error.
func reportPartialBackup(
	dstRoot string,
	opts *backupOptions,
	logger logrus.FieldLogger,
	metadataHandler metadata.BackupHandler,
	results []metadata.BackupRepositoryResult,
	failedRepo string,
	err error,
) error {
	succeeded := 0
	for _, result := range results {
		if !result.Failed && !result.Skipped {
			succeeded++
		}
	}
	written := false
	if succeeded > 0 && !opts.dryRun {
		if opts.outputFormat == outputFormatTar && opts.outputExisted {
			// Keep the previous archive. The partial layout lives in a temporary
			// directory that is removed when the command returns.
			logger.Debugf("keeping the existing tar archive %s after a partial backup", opts.output)
		} else {
			printErr, finalizeErr := finalizeBackupOutput(dstRoot, opts, logger, metadataHandler)
			if finalizeErr != nil {
				return fmt.Errorf("%w; failed to keep the partial backup: %w", err, finalizeErr)
			}
			if printErr != nil {
				// the archive is written, so err remains what to report
				logger.Debugf("failed to report the tar export: %v", printErr)
			}
			written = true
		}
	}
	if !opts.dryRun && len(results) > 1 {
		if reportErr := metadataHandler.OnBackupPartial(results, written); reportErr != nil {
			logger.Debugf("failed to report the partial backup: %v", reportErr)
		}
	}
	if rec := backupFailureRecommendation(failedRepo, opts.Configs, err); rec != "" {
		return &oerrors.Error{Err: err, Recommendation: rec}
	}
	return err
}

func backupFailureReason(err error) string {
	if isBackupAuthError(err) {
		return "authentication required"
	}
	var oerr *oerrors.Error
	if errors.As(err, &oerr) && oerr.Err != nil {
		return oerr.Err.Error()
	}
	return err.Error()
}

// listBackupTags returns the tags currently stored in dst.
func listBackupTags(ctx context.Context, dst oras.GraphTarget) ([]string, error) {
	if dst == nil {
		return nil, nil
	}
	lister, ok := dst.(registry.TagLister)
	if !ok {
		return nil, nil
	}
	var tags []string
	if err := lister.Tags(ctx, "", func(got []string) error {
		tags = append(tags, got...)
		return nil
	}); err != nil {
		return nil, err
	}
	return tags, nil
}

// snapshotBackupTags records the tags currently stored in dst and the
// descriptors they resolve to.
func snapshotBackupTags(ctx context.Context, dst oras.GraphTarget) (map[string]ocispec.Descriptor, error) {
	tags, err := listBackupTags(ctx, dst)
	if err != nil {
		return nil, err
	}
	snapshot := make(map[string]ocispec.Descriptor, len(tags))
	if dst == nil {
		return snapshot, nil
	}
	for _, tag := range tags {
		desc, err := dst.Resolve(ctx, tag)
		if err != nil {
			return nil, err
		}
		snapshot[tag] = desc
	}
	return snapshot, nil
}

// restoreBackupSnapshot restores dst to the tags recorded in snapshot.
// Tags added after the snapshot are removed, and tags that were updated are
// pointed back at their previous descriptors. Blobs are left in the layout.
func restoreBackupSnapshot(ctx context.Context, dst oras.GraphTarget, snapshot map[string]ocispec.Descriptor) error {
	if dst == nil || snapshot == nil {
		return nil
	}
	current, err := listBackupTags(ctx, dst)
	if err != nil {
		return err
	}
	if untagger, ok := dst.(content.Untagger); ok {
		for _, tag := range current {
			if _, kept := snapshot[tag]; kept {
				continue
			}
			if err := untagger.Untag(ctx, tag); err != nil && !errors.Is(err, errdef.ErrNotFound) {
				return err
			}
		}
	}
	for tag, desc := range snapshot {
		if err := dst.Tag(ctx, desc, tag); err != nil {
			return err
		}
	}
	return nil
}

func backupFailureRecommendation(repository string, configs []string, err error) string {
	if !isBackupAuthError(err) {
		return ""
	}
	host := repository
	if i := strings.IndexByte(repository, '/'); i > 0 {
		host = repository[:i]
	}
	login := "oras login " + host
	for _, path := range configs {
		login += " --registry-config " + backupCLIArg(path)
	}
	return fmt.Sprintf(`Log in with "%s"`, login)
}

// backupCLIArg quotes arg for a POSIX shell when it is empty or contains
// characters that would split or expand the login recommendation.
func backupCLIArg(arg string) string {
	if arg != "" && !strings.ContainsAny(arg, " \t\n\"'\\$`!") {
		return arg
	}
	return "'" + strings.ReplaceAll(arg, "'", `'"'"'`) + "'"
}

func isBackupAuthError(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, auth.ErrBasicCredentialNotFound) {
		return true
	}
	var errResp *errcode.ErrorResponse
	if errors.As(err, &errResp) {
		return errResp.StatusCode == http.StatusUnauthorized
	}
	return false
}

// digestCounter counts unique descriptors and their total size.
type digestCounter struct {
	mu      sync.Mutex
	digests map[digest.Digest]struct{}
	count   int
	size    int64
}

func newDigestCounter() *digestCounter {
	return &digestCounter{digests: make(map[digest.Digest]struct{})}
}

func (c *digestCounter) add(desc ocispec.Descriptor) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if _, ok := c.digests[desc.Digest]; ok {
		return false
	}
	c.digests[desc.Digest] = struct{}{}
	c.count++
	c.size += desc.Size
	return true
}

// backupStats tracks unique artifacts for the current repository and the whole
// backup. Shared blobs are counted once in those totals.
type backupStats struct {
	total *digestCounter
}

func newBackupStats() *backupStats {
	return &backupStats{total: newDigestCounter()}
}

// add walks nodes and returns the artifact count and size of this tag. repo
// and the backup total count each digest once.
func (s *backupStats) add(ctx context.Context, fetcher content.Fetcher, nodes []ocispec.Descriptor, repo *digestCounter) (int, int64, error) {
	tag := newDigestCounter()
	pending := append([]ocispec.Descriptor(nil), nodes...)
	for len(pending) > 0 {
		node := pending[len(pending)-1]
		pending = pending[:len(pending)-1]
		if !tag.add(node) {
			continue
		}
		repo.add(node)
		s.total.add(node)
		successors, err := content.Successors(ctx, fetcher, node)
		if err != nil {
			return 0, 0, err
		}
		pending = append(pending, slices.DeleteFunc(successors, descriptor.IsForeignLayer)...)
	}
	return tag.count, tag.size, nil
}

// checkBackupOutput runs the checks a backup runs on the output path before
// writing it, without creating or changing the output.
func checkBackupOutput(output string, format outputFormat) error {
	fi, err := os.Stat(output)
	if err == nil {
		switch {
		case format == outputFormatTar && fi.IsDir():
			return errTarOutputIsDirectory(output)
		case format == outputFormatTar:
			// a backup opens an existing tar archive output for writing
			fp, err := os.OpenFile(output, os.O_WRONLY, 0)
			if err != nil {
				return fmt.Errorf("unable to create output file %s: %w", output, err)
			}
			return fp.Close()
		case !fi.IsDir():
			return fmt.Errorf("failed to prepare OCI store for backup: the output path %q already exists and is not a directory", output)
		}
		// a backup writes blobs and the index into an existing directory output
		if err := checkWritable(output); err != nil {
			return fmt.Errorf("failed to prepare OCI store for backup: %w", err)
		}
		// a backup reads the index of an existing directory output
		return checkLayoutIndex(output)
	}
	if !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("unable to access output path %s: %w", output, err)
	}

	if format == outputFormatTar {
		// a backup creates a tar archive output, but not its parent directory
		parent := filepath.Dir(output)
		pi, err := os.Stat(parent)
		if err != nil {
			return fmt.Errorf("unable to create output file %s: %w", output, err)
		}
		if !pi.IsDir() {
			return fmt.Errorf("unable to create output file %s: %q is not a directory", output, parent)
		}
		if err := checkWritable(parent); err != nil {
			return fmt.Errorf("unable to create output file %s: %w", output, err)
		}
		return nil
	}
	// a backup creates a directory output with its missing parents, which
	// fails if the nearest existing one is a file
	for dir := filepath.Dir(output); ; dir = filepath.Dir(dir) {
		di, err := os.Stat(dir)
		if errors.Is(err, fs.ErrNotExist) && filepath.Dir(dir) != dir {
			continue
		}
		if err != nil {
			return fmt.Errorf("unable to access output path %s: %w", output, err)
		}
		if !di.IsDir() {
			return fmt.Errorf("failed to prepare OCI store for backup: %q in the output path is not a directory", dir)
		}
		if err := checkWritable(dir); err != nil {
			return fmt.Errorf("failed to prepare OCI store for backup: %w", err)
		}
		return nil
	}
}

// checkLayoutIndex checks that the index of the OCI layout in dir can be
// decoded. A missing or empty index is accepted, as a backup creates it.
func checkLayoutIndex(dir string) error {
	data, err := os.ReadFile(filepath.Join(dir, ocispec.ImageIndexFile))
	if errors.Is(err, fs.ErrNotExist) || (err == nil && len(data) == 0) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("failed to prepare OCI store for backup: %w", err)
	}
	var index ocispec.Index
	if err := json.Unmarshal(data, &index); err != nil {
		return fmt.Errorf("failed to prepare OCI store for backup: failed to decode index file: %w", err)
	}
	return nil
}

// checkWritable checks that a file can be created in dir by creating and
// removing a temporary file.
func checkWritable(dir string) error {
	fp, err := os.CreateTemp(dir, ".oras-backup-*")
	if err != nil {
		return err
	}
	name := fp.Name()
	if err := fp.Close(); err != nil {
		return err
	}
	return os.Remove(name)
}

// errTarOutputIsDirectory returns the error for a tar archive output path
// that is an existing directory.
func errTarOutputIsDirectory(output string) error {
	return &oerrors.Error{
		Err:            fmt.Errorf("the output path %q already exists and is a directory", output),
		Recommendation: "To back up to a tar archive, please specify a different output file name or remove the existing directory.",
	}
}

// resolveBackupSet resolves the tags to back up from the repository of source.
func resolveBackupSet(ctx context.Context, opts *backupOptions, logger logrus.FieldLogger, newSource func(repo string) (oras.ReadOnlyGraphTarget, error), source backupSource) (backupSet, error) {
	srcRepo, err := newSource(source.repository)
	if err != nil {
		return backupSet{}, fmt.Errorf("failed to prepare repository %s for backup: %w", source.repository, err)
	}
	tags, roots, err := resolveSourceTags(ctx, srcRepo, source.tags)
	if err != nil {
		return backupSet{}, err
	}
	// Listing every tag also returns referrers tags on a registry without the
	// Referrers API. Those lists are written by the copy, so they are not tags.
	if opts.includeReferrers && len(source.tags) == 0 {
		tags, roots = skipReferrerListTags(logger, tags, roots)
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
func parseBackupSources(artifactRefs []string) ([]backupSource, error) {
	var sources []backupSource
	index := make(map[string]int) // repository -> index in sources
	for _, artifactRef := range artifactRefs {
		repo, tags, err := parseArtifactReferences(artifactRef)
		if err != nil {
			return nil, err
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

// backupTarget wraps dst for a single source repository so manifests are always
// traversed from src rather than skipped via another repository's entries in
// the shared layout, while blobs skip re-copying only if both dst and src hold
// them.
type backupTarget struct {
	oras.GraphTarget
	src content.ReadOnlyStorage
}

type unsafePusherBackupTarget struct {
	*backupTarget
	content.UnsafePusher
}

func newBackupTarget(dst oras.GraphTarget, src content.ReadOnlyStorage) oras.GraphTarget {
	bt := &backupTarget{GraphTarget: dst, src: src}
	if up, ok := dst.(content.UnsafePusher); ok {
		return &unsafePusherBackupTarget{
			backupTarget: bt,
			UnsafePusher: up,
		}
	}
	return bt
}

// Exists reports manifests as absent so copy traversal checks every successor in
// src, and reports non-manifest blobs as present only when both dst and src
// hold them.
func (t *backupTarget) Exists(ctx context.Context, target ocispec.Descriptor) (bool, error) {
	if contentutil.IsManifestMediaType(target.MediaType) {
		return false, nil
	}
	exists, err := t.GraphTarget.Exists(ctx, target)
	if err != nil || !exists {
		return false, err
	}
	return t.src.Exists(ctx, target)
}

// untagLegacyRef removes a tag-only entry for tag from dst when it is known to
// belong to repository: either it points to root.Digest, or this is a
// single-source backup into a layout with no entries from other repositories.
// Backups created by earlier versions store only the tag, so backing up into
// such an output would otherwise leave two entries that restore to the same tag.
func untagLegacyRef(ctx context.Context, logger logrus.FieldLogger, dst oras.GraphTarget, repository, tag string, root ocispec.Descriptor, multiple bool) error {
	untagger, ok := dst.(interface {
		Untag(ctx context.Context, reference string) error
	})
	if !ok {
		return nil
	}
	legacy, err := dst.Resolve(ctx, tag)
	if errors.Is(err, errdef.ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	if legacy.Digest != root.Digest {
		keep := multiple
		if !keep {
			hasOther, err := hasOtherBackupRepository(ctx, dst, repository)
			if err != nil {
				return err
			}
			keep = hasOther
		}
		if keep {
			if logger != nil {
				logger.Warnf("keeping existing tag-only entry %q (%s): cannot verify whether it belongs to %q", tag, legacy.Digest, repository)
			}
			return nil
		}
	}
	if err := untagger.Untag(ctx, tag); err != nil && !errors.Is(err, errdef.ErrNotFound) {
		return err
	}
	return nil
}

var errOtherBackupRepo = errors.New("other backup repository")

// hasOtherBackupRepository reports whether target contains any full reference
// belonging to a repository other than repository (or an unreadable reference).
func hasOtherBackupRepository(ctx context.Context, target oras.ReadOnlyTarget, repository string) (bool, error) {
	tagLister, ok := target.(registry.TagLister)
	if !ok {
		return false, nil
	}
	err := tagLister.Tags(ctx, "", func(tags []string) error {
		for _, ref := range tags {
			repo, parseErr := repositoryFromBackupRef(ref)
			if parseErr != nil || (repo != "" && repo != repository) {
				return errOtherBackupRepo
			}
		}
		return nil
	})
	if errors.Is(err, errOtherBackupRepo) {
		return true, nil
	}
	return false, err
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

// finalizeBackupOutput finalizes the backup output by removing temporary directories and exporting to a tar archive if needed.
// A failed print does not affect the output, so it is returned as printErr,
// separately from the error of writing the output.
func finalizeBackupOutput(dstRoot string, opts *backupOptions, logger logrus.FieldLogger, metadataHandler metadata.BackupHandler) (printErr, returnErr error) {
	// Remove ingest dir for a cleaner output
	ingestDir := filepath.Join(dstRoot, "ingest")
	if err := os.RemoveAll(ingestDir); err != nil && !errors.Is(err, fs.ErrNotExist) {
		logger.Debugf("failed to remove ingest directory: %v", err)
	}
	if opts.outputFormat != outputFormatTar {
		// If output format is not a tar, we are done
		return nil, nil
	}

	// exporting the backup to a tar archive
	// A failed print must not discard the backup, so report it after the
	// archive is written.
	printErr = metadataHandler.OnTarExporting(opts.output)
	tarFile, err := os.Create(opts.output)
	if err != nil {
		return printErr, fmt.Errorf("failed to create output file %s: %w", opts.output, err)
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
		return printErr, fmt.Errorf("failed to create tar archive at %s: %w", opts.output, err)
	}
	fi, err := os.Stat(opts.output)
	if err != nil {
		return printErr, fmt.Errorf("failed to stat output file %s: %w", opts.output, err)
	}
	if err := metadataHandler.OnTarExported(opts.output, fi.Size()); err != nil && printErr == nil {
		printErr = err
	}
	return printErr, nil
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

// resolveSourceTags resolves tags from a source repository, rejecting any tag
// that does not match the OCI tag grammar before using it in a reference.
func resolveSourceTags(ctx context.Context, target oras.ReadOnlyTarget, specifiedTags []string) ([]string, []ocispec.Descriptor, error) {
	return resolveTagsWithValidator(ctx, target, specifiedTags, func(tag string) error {
		return (properties.Reference{Tag: tag}).ValidateTag()
	})
}

// resolveTags resolves tags or full layout references to their descriptors.
// It returns the resolved tags and their corresponding descriptors.
func resolveTags(ctx context.Context, target oras.ReadOnlyTarget, specifiedTags []string) ([]string, []ocispec.Descriptor, error) {
	return resolveTagsWithValidator(ctx, target, specifiedTags, nil)
}

func resolveTagsWithValidator(ctx context.Context, target oras.ReadOnlyTarget, specifiedTags []string, validate func(string) error) ([]string, []ocispec.Descriptor, error) {
	var descs []ocispec.Descriptor
	resolve := func(tags []string) error {
		for _, tag := range tags {
			if validate != nil {
				if err := validate(tag); err != nil {
					return err
				}
			}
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
	var tags []string
	for _, tag := range append([]string{mainTag}, extraTags...) {
		if tag == "" {
			return "", nil, fmt.Errorf("empty tag in reference %q", artifactRefs)
		}
		parsedRepo.Tag = tag
		if err := parsedRepo.ValidateTag(); err != nil {
			return "", nil, fmt.Errorf("invalid tag %q in reference %q: %w", tag, artifactRefs, err)
		}
		parsedRepo.Tag = ""
		if !slices.Contains(tags, tag) {
			tags = append(tags, tag)
		}
	}
	return repository, tags, nil
}
