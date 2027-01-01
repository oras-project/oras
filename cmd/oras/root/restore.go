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
	"errors"
	"fmt"
	"log/slog"
	"os"
	"regexp"
	"slices"
	"strings"
	"time"

	ocispec "github.com/opencontainers/image-spec/specs-go/v1"
	"github.com/oras-project/oras-go/v3"
	"github.com/oras-project/oras-go/v3/content/oci"
	"github.com/oras-project/oras-go/v3/errdef"
	"github.com/oras-project/oras-go/v3/registry/remote/properties"
	"github.com/spf13/cobra"
	"oras.land/oras/cmd/oras/internal/argument"
	"oras.land/oras/cmd/oras/internal/command"
	"oras.land/oras/cmd/oras/internal/display"
	"oras.land/oras/cmd/oras/internal/display/metadata"
	"oras.land/oras/cmd/oras/internal/display/status"
	oerrors "oras.land/oras/cmd/oras/internal/errors"
	"oras.land/oras/cmd/oras/internal/option"
	"oras.land/oras/internal/contentutil"
	"oras.land/oras/internal/descriptor"
	orasio "oras.land/oras/internal/io"
	"oras.land/oras/internal/repository"
)

type restoreOptions struct {
	option.Common
	option.Remote
	option.Terminal
	option.Concurrency

	// flags
	input                  string
	includeReferrers       bool
	excludeReferrers       bool
	dryRun                 bool
	preserveSourceRegistry bool
	includes               []string
	rulesPath              string

	// derived options
	target           string // target registry, optionally with a namespace
	includePatterns  []includePattern
	rules            *restoreRules
	referrersFlagSet bool // true when --include-referrers or --exclude-referrers was explicitly set
}

func restoreCmd() *cobra.Command {
	var opts restoreOptions
	cmd := &cobra.Command{
		Use:   "restore [flags] --input <path> {<registry>[/<namespace>]|--rules <file>}",
		Short: "Restore artifacts to a registry from an OCI image layout",
		Long: `Restore artifacts to a registry from an OCI image layout, which can be either a directory or a tar archive.

Each artifact is restored to <registry>[/<namespace>]/<repository>, where <repository> is the repository path
recorded in the backup. The source registry is dropped unless --preserve-source-registry is used.
Backups created by earlier versions record only tags, so they are restored to the given <registry>/<repository>.

All artifacts in the backup are restored unless --include is used. Each --include pattern
[<registry>/]<repository>[:<tag>] selects the artifacts whose source reference matches it, where '*' matches
any sequence of characters within the repository or the tag.

With --rules, a JSON rules file maps each source repository <registry>/<repository> in the backup to a target
repository instead, and no target is given. Repositories that no rule maps are not restored. Targets can be on
different registries. For example:

  {
    "settings": {"include-referrers": true},
    "mappings": [
      {
        "source": "docker.io/library/nginx",
        "target": "registry.example.com/web/nginx",
        "tags": ["1.25", "1.26"],
        "tag-mappings": {"1.25": "stable"},
        "include-referrers": false
      },
      {"source": "docker.io/library/alpine", "target": "registry.example.com/base/alpine"}
    ]
  }

Each mapping restores its "source" repository to its "target" repository, both given as <registry>/<repository>.
The optional "tags" restores only the listed tags, "tag-mappings" renames tags in the target, and "include-referrers"
overrides the setting of the same name. The optional "settings" apply to every mapping; "fail-fast" only supports
true, the default. An explicit --include-referrers or --exclude-referrers flag overrides the rules file.

Entries stored with the OCI referrers tag schema are referrer lists, not tags. They are not restored as tags, and each repository receives only the referrers named by its own lists.

Credentials come from "oras login" or --registry-config. --registry-config uses only that file, not auth.json or the default Docker config. TLS, plain HTTP, and referrers API support are read per host from registries.conf and certs.d. A host marked insecure = true in registries.conf tries unverified HTTPS first and falls back to plain HTTP.`,
		Example: `  # Restore all tagged artifacts from a tar archive
  oras restore --input hello.tar localhost:5000

  # Restore all tagged artifacts from a directory under a namespace
  oras restore --input hello localhost:5000/backup

  # Perform a dry run without actually uploading artifacts
  oras restore --input hello --dry-run localhost:5000

  # Restore only some repositories and tags
  oras restore --input hello --include library/alpine --include library/busybox:1.36.1 localhost:5000

  # Restore every repository from one source registry
  oras restore --input hello --include "registry.lan:5000/*" localhost:5000

  # Keep the source registry in the target repository path, e.g. restore localhost:5001/app to localhost:5000/localhost_5001/app
  oras restore --input hello --preserve-source-registry localhost:5000

  # Restore repositories to the targets mapped in a rules file
  oras restore --input hello --rules rules.json

  # Exclude referrers when restoring artifacts
  oras restore --input hello --include-referrers=false localhost:5000

  # Log in before restoring to a private registry
  oras login registry.example.com
  oras restore --input hello registry.example.com

  # Set custom concurrency level
  oras restore --input hello --concurrency 6 localhost:5000`,
		Args: func(cmd *cobra.Command, args []string) error {
			if cmd.Flags().Changed("rules") {
				if opts.rulesPath == "" {
					return errors.New("the rules file path cannot be empty")
				}
				if len(args) > 0 {
					return rulesConflictError(fmt.Sprintf("the target %q", args[0]))
				}
				return nil
			}
			return oerrors.CheckArgs(argument.Exactly(1), "the targets to restore to")(cmd, args)
		},
		PreRunE: func(cmd *cobra.Command, args []string) error {
			if err := option.Parse(cmd, &opts); err != nil {
				return err
			}
			if err := oerrors.CheckMutuallyExclusiveFlags(cmd.Flags(), "include-referrers", "exclude-referrers"); err != nil {
				return err
			}
			if cmd.Flags().Changed("include-referrers") {
				opts.referrersFlagSet = true
				opts.excludeReferrers = !opts.includeReferrers
			} else if cmd.Flags().Changed("exclude-referrers") {
				opts.referrersFlagSet = true
			}

			var err error
			if opts.rulesPath != "" {
				for _, flag := range []string{"include", "preserve-source-registry"} {
					if cmd.Flags().Changed(flag) {
						return rulesConflictError("--" + flag)
					}
				}
				// the rules name every target, possibly on several registries
				opts.rules, err = loadRestoreRules(opts.rulesPath)
				if err != nil {
					return err
				}
				opts.DisableTTY(opts.Debug, false)
				return nil
			}

			// parse target
			opts.target, err = parseRestoreTarget(args[0])
			if err != nil {
				return err
			}
			// parse include patterns
			opts.includePatterns, err = parseIncludePatterns(opts.includes)
			if err != nil {
				return err
			}

			opts.DisableTTY(opts.Debug, false)
			return nil
		},
		RunE: func(cmd *cobra.Command, _ []string) error {
			opts.Printer.Verbose = true // always print verbose output
			return runRestore(cmd, &opts)
		},
	}
	option.MarkCommandExperimental(cmd)

	// required flag
	cmd.Flags().StringVar(&opts.input, "input", "", "path to the OCI layout, either a tar archive (*.tar) or a directory")
	_ = cmd.MarkFlagRequired("input")
	// optional flags
	cmd.Flags().BoolVar(&opts.includeReferrers, "include-referrers", true, "restore artifacts including their referrers (overrides the rules file when explicitly set)")
	cmd.Flags().BoolVar(&opts.excludeReferrers, "exclude-referrers", false, "restore artifacts excluding their referrers")
	_ = cmd.Flags().MarkDeprecated("exclude-referrers", "use --include-referrers=false instead")
	cmd.Flags().BoolVar(&opts.dryRun, "dry-run", false, "simulate the restore process without actually uploading any artifacts")
	cmd.Flags().BoolVar(&opts.preserveSourceRegistry, "preserve-source-registry", false, "keep the source registry as the first path component of each target repository, lowercased and with ':' replaced by '_' (e.g. localhost_5000)")
	cmd.Flags().StringVar(&opts.rulesPath, "rules", "", "restore the repositories mapped in a JSON rules `file` to their targets, instead of to a target argument")
	cmd.Flags().StringArrayVar(&opts.includes, "include", nil, "restore only the artifacts whose source reference matches the `pattern` [<registry>/]<repository>[:<tag>], where '*' matches any characters; repeatable")
	opts.UseContainersRegistryConfig()
	// apply flags
	option.ApplyFlags(&opts, cmd.Flags())
	return oerrors.Command(cmd, &opts.Remote)
}

func runRestore(cmd *cobra.Command, opts *restoreOptions) error {
	if opts.input == "" {
		return errors.New("the input path cannot be empty")
	}
	startTime := time.Now() // start timing the restore process
	ctx, logger := command.GetLogger(cmd, &opts.Common)
	if opts.rules != nil && opts.rules.usesExcludeReferrers() {
		logger.Warn(`"exclude-referrers" in the rules file is deprecated; use "include-referrers" instead`)
	}

	// prepare the target repositories on demand
	newTarget := func(repo string) (oras.GraphTarget, error) {
		return opts.NewRepository(repo, opts.Common, logger)
	}
	statusHandler, metadataHandler := display.NewRestoreHandler(opts.Printer, opts.TTY, nil, opts.dryRun)
	return doRestore(ctx, opts, logger, newTarget, startTime, statusHandler, metadataHandler)
}

func doRestore(
	ctx context.Context,
	opts *restoreOptions,
	logger *slog.Logger,
	newTarget func(repo string) (oras.GraphTarget, error),
	startTime time.Time,
	statusHandler status.CopyStatusHandler,
	metadataHandler metadata.RestoreHandler,
) error {
	// prepare the source OCI store
	var srcOCI oras.ReadOnlyGraphTarget
	fi, err := os.Stat(opts.input)
	if err != nil {
		return fmt.Errorf("failed to access input path %q: %w", opts.input, err)
	}
	switch {
	case fi.Mode().IsRegular():
		isTar, err := orasio.IsTarFile(opts.input)
		if err != nil {
			return fmt.Errorf("unable to determine if %q is a tar archive: %w", opts.input, err)
		}
		if !isTar {
			return fmt.Errorf("input path %q is not a tar archive", opts.input)
		}
		srcOCI, err = oci.NewFromTar(ctx, opts.input)
		if err != nil {
			return fmt.Errorf("failed to prepare OCI store from tar archive %q: %w", opts.input, err)
		}
		if err := metadataHandler.OnTarLoaded(opts.input, fi.Size()); err != nil {
			return err
		}
	case fi.IsDir():
		srcOCI, err = oci.NewFromFS(ctx, os.DirFS(opts.input))
		if err != nil {
			return &oerrors.Error{
				Err:            fmt.Errorf("failed to prepare OCI store from directory %q: %w", opts.input, err),
				Recommendation: fmt.Sprintf(`Make sure %q is an OCI image layout, such as one created by "oras backup"`, opts.input),
			}
		}
	default:
		return fmt.Errorf("input path %q must be a directory or a tar archive", opts.input)
	}

	// resolve tags to restore. Referrer lists are not tags.
	srcRefs, tags, roots, lists, err := resolveRestoreRefs(ctx, srcOCI)
	if err != nil {
		return err
	}
	if hasFullRestoreRef(srcRefs) && (opts.rules != nil || !strings.Contains(opts.target, "/")) {
		srcRefs, tags, roots = skipTagOnlyRestoreRefs(logger, srcRefs, tags, roots)
	}
	if len(tags) == 0 {
		return &oerrors.Error{
			Err:            fmt.Errorf("no tags found in OCI layout %q", opts.input),
			Recommendation: fmt.Sprintf(`Use "oras repo ls --oci-layout-path %[1]s" to list the repositories in %[1]q, and "oras repo tags --oci-layout-path %[1]s <registry>/<repository>" to list the tags of a repository`, opts.input),
		}
	}
	// select the artifacts to restore before mapping them, so that only the
	// selected artifacts are checked for collisions
	totalTags := len(tags)
	var skipped []string
	var dstRepos, dstTags []string
	var excludeReferrers []bool
	switch {
	case opts.rules != nil:
		plan, err := opts.rules.apply(srcRefs, tags)
		if err != nil {
			return err
		}
		selectedRefs, selectedTags, selectedRoots := make([]string, len(plan.selected)), make([]string, len(plan.selected)), make([]ocispec.Descriptor, len(plan.selected))
		for j, i := range plan.selected {
			selectedRefs[j], selectedTags[j], selectedRoots[j] = srcRefs[i], tags[i], roots[i]
		}
		srcRefs, tags, roots = selectedRefs, selectedTags, selectedRoots
		dstRepos, dstTags, excludeReferrers, skipped = plan.dstRepos, plan.dstTags, plan.excludeReferrers, plan.skipped
	case len(opts.includePatterns) > 0:
		var selected []int
		selected, skipped, err = selectRestoreRefs(opts.includePatterns, srcRefs, tags)
		if err != nil {
			return err
		}
		selectedRefs, selectedTags, selectedRoots := make([]string, len(selected)), make([]string, len(selected)), make([]ocispec.Descriptor, len(selected))
		for j, i := range selected {
			selectedRefs[j], selectedTags[j], selectedRoots[j] = srcRefs[i], tags[i], roots[i]
		}
		srcRefs, tags, roots = selectedRefs, selectedTags, selectedRoots
	}
	if opts.rules == nil {
		// map each artifact to its target repository before pushing anything
		dstRepos, err = restoreTargets(opts.target, srcRefs, opts.preserveSourceRegistry)
		if err != nil {
			var oerr *oerrors.Error
			if len(opts.includePatterns) > 0 && errors.Is(err, errRepositoryCollision) && errors.As(err, &oerr) {
				oerr.Recommendation += ", or add the source registry to the --include pattern, e.g. --include <registry>/<repository>"
			}
			return err
		}
		dstTags = tags
		excludeReferrers = make([]bool, len(tags))
	}
	if err := metadataHandler.OnTagsFound(tags, totalTags); err != nil {
		return err
	}
	if len(skipped) > 0 {
		selector := "--include"
		if opts.rules != nil {
			selector = "the rules file"
		}
		if err := metadataHandler.OnRepositoriesSkipped(skipped, selector); err != nil {
			return err
		}
	}

	// prepare copy options
	copyOpts := oras.DefaultCopyOptions
	copyOpts.Concurrency = opts.Concurrency.Concurrency
	status.ApplyTo(statusHandler, &copyOpts.CopyGraphOptions)
	extCopyGraphOpts := oras.ExtendedCopyGraphOptions{
		CopyGraphOptions: copyOpts.CopyGraphOptions,
	}
	targets := make(map[string]oras.GraphTarget)
	for i, tag := range tags {
		dstTag := dstTags[i]
		dstRef := dstRepos[i] + ":" + dstTag
		repository, err := repositoryFromBackupRef(srcRefs[i])
		if err != nil {
			return err
		}
		exclude := excludeReferrers[i]
		if opts.referrersFlagSet || opts.excludeReferrers {
			exclude = opts.excludeReferrers
		}
		referrerCount, copyReferrers, err := restoreReferrerPlan(ctx, logger, exclude, srcOCI, lists, repository, srcRefs[i], roots[i])
		if err != nil {
			return err
		}
		dstRepo, ok := targets[dstRepos[i]]
		if !ok {
			dstRepo, err = newTarget(dstRepos[i])
			if err != nil {
				return restoreStopped(metadataHandler, dstRepos, i, fmt.Errorf("failed to prepare target repository %q: %w", dstRepos[i], err))
			}
			targets[dstRepos[i]] = dstRepo
		}
		warnIfReplacingIndex(ctx, dstRepo, dstTag, roots[i], "restoring", logger)
		if opts.dryRun {
			if err := metadataHandler.OnArtifactPushed(srcRefs[i], dstRef, referrerCount); err != nil {
				return err
			}
			// dry run, skip actual copy
			continue
		}
		if err := func() (retErr error) {
			trackedDst, stopTrack, err := statusHandler.TrackTarget(dstRepo)
			if err != nil {
				return err
			}
			defer func() {
				stopErr := stopTrack()
				if retErr == nil {
					retErr = stopErr
				}
			}()

			if !copyReferrers {
				_, err := oras.Copy(ctx, srcOCI, srcRefs[i], trackedDst, dstTag, copyOpts)
				return err
			}
			// Copy only the referrers named by this repository's lists. The
			// shared layout also holds referrers of the same digest from other
			// repositories.
			tagOpts := extCopyGraphOpts
			tagOpts.FindPredecessors = lists.findPredecessors(repository)
			return recursiveCopy(ctx, srcOCI, trackedDst, dstTag, roots[i], tagOpts)
		}(); err != nil {
			return restoreStopped(metadataHandler, dstRepos, i, fmt.Errorf("failed to restore tag %q from %q to %q: %w", tag, opts.input, dstRef, oerrors.UnwrapCopyError(err)))
		}

		if err := metadataHandler.OnArtifactPushed(srcRefs[i], dstRef, referrerCount); err != nil {
			return err
		}
	}

	duration := time.Since(startTime)
	completedTargets := []string{opts.target}
	if opts.rules != nil {
		completedTargets = opts.rules.targetRegistries()
	}
	return metadataHandler.OnRestoreCompleted(len(tags), completedTargets, duration)
}

// restoreStopped reports, per target registry, the tags restored before the
// tag at index failed, and returns err. Tags are restored in order and the
// restore stops at the first failure, so the tags before index are restored.
func restoreStopped(metadataHandler metadata.RestoreHandler, dstRepos []string, failed int, err error) error {
	var results []metadata.RestoreRegistryResult
	index := make(map[string]int) // registry -> index in results
	for i, dstRepo := range dstRepos {
		registry, _, _ := strings.Cut(dstRepo, "/")
		j, ok := index[registry]
		if !ok {
			j = len(results)
			index[registry] = j
			results = append(results, metadata.RestoreRegistryResult{Registry: registry})
		}
		results[j].Total++
		switch {
		case i < failed:
			results[j].Restored++
		case i == failed:
			results[j].Failed = true
		}
	}
	if summaryErr := metadataHandler.OnRestoreStopped(failed, len(dstRepos), results); summaryErr != nil {
		return errors.Join(err, summaryErr)
	}
	return err
}

// warnIfReplacingIndex warns when pushing a single manifest would narrow an
// existing multi-platform tag. action names the command's operation in the
// warning, such as "restoring". Resolving the destination is advisory only.
func warnIfReplacingIndex(ctx context.Context, dst oras.ReadOnlyTarget, tag string, root ocispec.Descriptor, action string, logger *slog.Logger) {
	existing, err := contentutil.TagSource(dst).Resolve(ctx, tag)
	if errors.Is(err, errdef.ErrNotFound) {
		return
	}
	if err != nil {
		logger.Debug(fmt.Sprintf("failed to resolve destination tag %q: %v", tag, err))
		return
	}
	if existing.Digest != root.Digest && descriptor.IsIndex(existing) && !descriptor.IsIndex(root) {
		logger.Warn(fmt.Sprintf("tag %q currently points to multi-platform index %s; %s replaces it with a single-platform manifest", tag, existing.Digest, action))
	}
}

// restoreReferrerPlan decides how many referrers of root to restore for
// repository, and whether to copy them. Referrer lists are ignored when
// excludeReferrers is set. When the layout holds referrers of root that no
// list names, those referrers are skipped and a warning recommends creating
// the backup again.
func restoreReferrerPlan(ctx context.Context, logger *slog.Logger, excludeReferrers bool, src oras.ReadOnlyGraphTarget, lists referrerListSet, repository, srcRef string, root ocispec.Descriptor) (count int, copyReferrers bool, err error) {
	if excludeReferrers {
		return 0, false, nil
	}
	count, err = lists.count(ctx, src, repository, root)
	if err != nil {
		return 0, false, fmt.Errorf("failed to count referrers for %q: %w", srcRef, err)
	}
	unnamed, err := lists.hasUnnamedReferrers(ctx, src, root)
	if err != nil {
		return 0, false, fmt.Errorf("failed to count referrers for %q: %w", srcRef, err)
	}
	if _, hasList := lists.direct(repository, root.Digest); unnamed && hasList {
		// This repository has a list, so the unnamed referrers were added after
		// the backup rather than missing from an old one.
		logger.Warn(fmt.Sprintf("skipping referrers of %s: %s", srcRef, unnamedReferrersWarning))
		unnamed = false
	}
	if unnamed {
		logger.Warn(fmt.Sprintf("skipping referrers of %s: %s", srcRef, skippedReferrersWarning))
	}
	if count > 0 {
		return count, true, nil
	}
	return 0, false, nil
}

// resolveRestoreRefs resolves the artifacts to restore from the backup in src.
// For each artifact it returns the reference stored in the backup, the tag to
// restore it as, and its descriptor. Referrer lists are returned separately
// and are not tags.
//
// Backups store the full reference (<registry>/<repository>:<tag>) in
// org.opencontainers.image.ref.name. Backups created by earlier versions store
// only the tag.
func resolveRestoreRefs(ctx context.Context, src oras.ReadOnlyGraphTarget) (srcRefs, tags []string, roots []ocispec.Descriptor, lists referrerListSet, err error) {
	srcRefs, roots, err = resolveTags(ctx, src, nil)
	if err != nil {
		return nil, nil, nil, referrerListSet{}, err
	}
	srcRefs, tags, roots, lists, err = partitionReferrerLists(ctx, src, srcRefs, roots)
	if err != nil {
		return nil, nil, nil, referrerListSet{}, err
	}
	return srcRefs, tags, roots, lists, nil
}

// restoreTargets returns the repository to restore each stored reference to.
//
// A full reference <registry>/<repository>:<tag> is restored to
// <target>/<repository>, or to <target>/<registry>/<repository> if
// preserveSourceRegistry is set, with <registry> encoded by
// encodeRegistryComponent. A tag-only reference from a backup created by
// an earlier version records no repository, so it is restored to target.
// Two source repositories restoring to the same repository fail before
// anything is pushed.
func restoreTargets(target string, srcRefs []string, preserveSourceRegistry bool) ([]string, error) {
	dstRepos := make([]string, len(srcRefs))
	sources := make(map[string]string, len(srcRefs)) // target repository -> source repository
	reported := make(map[string]bool)                // colliding source repositories already listed
	var collisions []string
	for i, srcRef := range srcRefs {
		if isTagOnlyRefName(srcRef) {
			if !strings.Contains(target, "/") {
				return nil, &oerrors.Error{
					Err:            fmt.Errorf("tag %q in the backup has no repository to restore to %q", srcRef, target),
					Recommendation: "Backups created by earlier versions record only tags. Specify the target as <registry>/<repository>",
				}
			}
			dstRepos[i] = target
			continue
		}
		ref, err := properties.NewReference(srcRef)
		if err != nil {
			return nil, fmt.Errorf("invalid reference %q in the backup: %w", srcRef, err)
		}
		srcRepo := ref.Registry + "/" + ref.Repository
		dstRepo := target + "/" + ref.Repository
		if preserveSourceRegistry {
			host, err := encodeRegistryComponent(ref.Registry)
			if err != nil {
				return nil, &oerrors.Error{
					Err:            fmt.Errorf("source registry of %q in the backup cannot be a repository path component: %w", srcRef, err),
					Recommendation: "Restore without --preserve-source-registry",
				}
			}
			dstRepo = target + "/" + host + "/" + ref.Repository
		}
		dst, err := properties.NewReference(dstRepo)
		if err != nil {
			return nil, fmt.Errorf("invalid target repository %q for %q in the backup: %w", dstRepo, srcRef, err)
		}
		if len(dst.Repository) > maxRepositoryLength {
			return nil, fmt.Errorf("target repository %q for %q in the backup is longer than %d characters", dstRepo, srcRef, maxRepositoryLength)
		}
		if prev, ok := sources[dstRepo]; ok && prev != srcRepo {
			if !reported[srcRepo] {
				reported[srcRepo] = true
				collisions = append(collisions, fmt.Sprintf("%q and %q both restore to %q", prev, srcRepo, dstRepo))
			}
			continue
		}
		sources[dstRepo] = srcRepo
		dstRepos[i] = dstRepo
	}
	if len(collisions) > 0 {
		return nil, &oerrors.Error{
			Err:            fmt.Errorf("%w: %s", errRepositoryCollision, strings.Join(collisions, "; ")),
			Recommendation: "Use --preserve-source-registry to keep the source registry in the target repository path, or --rules to map each source repository to its own target",
		}
	}
	return dstRepos, nil
}

// parseRestoreTarget parses the restore target <registry>[/<namespace>].
// A target without a path is a registry, where a ':' separates the port.
// Tags and digests are rejected: the target only names where artifacts go.
func parseRestoreTarget(target string) (string, error) {
	if err := repository.RejectScheme(target); err != nil {
		return "", fmt.Errorf("invalid target %q: %w", target, err)
	}
	if !strings.Contains(target, "/") {
		if err := (properties.Reference{Registry: target}).ValidateRegistry(); err != nil {
			return "", fmt.Errorf("invalid target %q: %w", target, err)
		}
		return target, nil
	}
	if path := target[strings.Index(target, "/")+1:]; strings.ContainsAny(path, ":@") {
		return "", &oerrors.Error{
			Err:            fmt.Errorf("invalid target %q: a tag or digest cannot be specified in the restore target", target),
			Recommendation: "Specify the target as <registry>[/<namespace>]. Restore copies every artifact in the backup",
		}
	}
	if _, err := properties.NewReference(target); err != nil {
		return "", fmt.Errorf("invalid target %q: %w", target, err)
	}
	return target, nil
}

// errRepositoryCollision is returned when two source repositories restore to
// the same target repository.
var errRepositoryCollision = errors.New("source repositories collide in the target")

// includePattern selects the artifacts to restore by their source reference.
// It has the form [<registry>/]<repository>[:<tag>], where '*' matches any
// sequence of characters, including '/', within the repository or the tag.
type includePattern struct {
	raw            string
	repositoryPart string
	repository     *regexp.Regexp
	tag            *regexp.Regexp // nil selects every tag
}

// parseIncludePatterns parses the --include patterns.
func parseIncludePatterns(patterns []string) ([]includePattern, error) {
	parsed := make([]includePattern, 0, len(patterns))
	for _, pattern := range patterns {
		p, err := parseIncludePattern(pattern)
		if err != nil {
			return nil, err
		}
		parsed = append(parsed, p)
	}
	return parsed, nil
}

// parseIncludePattern parses an --include pattern. The pattern is split into a
// repository part and a tag part at the last ':' after the last '/', so a ':'
// before the last '/' is a registry port. A pattern without a '/' is a
// repository, never a registry.
func parseIncludePattern(pattern string) (includePattern, error) {
	if strings.Contains(pattern, "@") {
		return includePattern{}, fmt.Errorf("invalid --include pattern %q: digests are not supported", pattern)
	}
	repository, tag, hasTag := pattern, "", false
	lastSlash := strings.LastIndex(pattern, "/")
	if i := strings.LastIndex(pattern[lastSlash+1:], ":"); i >= 0 {
		i += lastSlash + 1
		repository, tag, hasTag = pattern[:i], pattern[i+1:], true
	}
	if repository == "" {
		return includePattern{}, fmt.Errorf("invalid --include pattern %q: the repository is empty", pattern)
	}
	if hasTag && tag == "" {
		return includePattern{}, fmt.Errorf("invalid --include pattern %q: the tag is empty", pattern)
	}
	p := includePattern{
		raw:            pattern,
		repositoryPart: repository,
		repository:     globRegexp(repository),
	}
	if hasTag {
		p.tag = globRegexp(tag)
	}
	return p, nil
}

// globRegexp compiles a pattern where '*' matches any sequence of characters.
func globRegexp(glob string) *regexp.Regexp {
	parts := strings.Split(glob, "*")
	for i, part := range parts {
		parts[i] = regexp.QuoteMeta(part)
	}
	return regexp.MustCompile("^" + strings.Join(parts, ".*") + "$")
}

// matches reports whether the pattern selects the artifact stored as srcRef
// with the given tag. The repository part is compared literally with the
// stored <registry>/<repository> and with <repository> alone. A tag-only
// reference from a backup created by an earlier version has no repository, so
// only a repository part of "*" selects it.
func (p includePattern) matches(srcRef, tag string) bool {
	if p.tag != nil && !p.tag.MatchString(tag) {
		return false
	}
	if isTagOnlyRefName(srcRef) {
		return p.repositoryPart == "*"
	}
	ref, err := properties.NewReference(srcRef)
	if err != nil {
		return false
	}
	return p.repository.MatchString(ref.Registry+"/"+ref.Repository) || p.repository.MatchString(ref.Repository)
}

// selectRestoreRefs returns the indexes of the stored references selected by
// any of the patterns, and the source repositories of which nothing is
// selected. It fails if a pattern selects nothing, suggesting the stored
// repositories whose last path component equals the pattern's.
func selectRestoreRefs(patterns []includePattern, srcRefs, tags []string) (selected []int, skipped []string, err error) {
	matched := make([]bool, len(patterns))
	var srcRepos, repoPaths []string // source repositories in backup order, with and without the registry
	seen := make(map[string]bool)
	selectedRepos := make(map[string]bool)
	for i, srcRef := range srcRefs {
		srcRepo := ""
		if !isTagOnlyRefName(srcRef) {
			if ref, err := properties.NewReference(srcRef); err == nil {
				srcRepo = ref.Registry + "/" + ref.Repository
				if !seen[srcRepo] {
					seen[srcRepo] = true
					srcRepos = append(srcRepos, srcRepo)
					repoPaths = append(repoPaths, ref.Repository)
				}
			}
		}
		isSelected := false
		for j, p := range patterns {
			if p.matches(srcRef, tags[i]) {
				matched[j] = true
				isSelected = true
			}
		}
		if isSelected {
			selected = append(selected, i)
			selectedRepos[srcRepo] = true
		}
	}

	var unmatched []string
	for j, p := range patterns {
		if matched[j] {
			continue
		}
		description := fmt.Sprintf("%q", p.raw)
		repoOnly := includePattern{repositoryPart: p.repositoryPart, repository: p.repository}
		if p.tag != nil && slices.ContainsFunc(srcRefs, func(srcRef string) bool { return repoOnly.matches(srcRef, "") }) {
			description += " (the repository exists, but no tag matches)"
		} else if name := p.repositoryPart[strings.LastIndex(p.repositoryPart, "/")+1:]; !strings.Contains(name, "*") {
			var suggestions []string
			for _, repoPath := range repoPaths {
				if repoPath[strings.LastIndex(repoPath, "/")+1:] == name && !slices.Contains(suggestions, fmt.Sprintf("%q", repoPath)) {
					suggestions = append(suggestions, fmt.Sprintf("%q", repoPath))
				}
			}
			if len(suggestions) > 0 {
				description += fmt.Sprintf(" (did you mean %s?)", strings.Join(suggestions, " or "))
			}
		}
		unmatched = append(unmatched, description)
	}
	if len(unmatched) > 0 {
		return nil, nil, &oerrors.Error{
			Err:            fmt.Errorf("--include pattern(s) match nothing in the backup: %s", strings.Join(unmatched, "; ")),
			Recommendation: "Patterns match the source references recorded in the backup. Use --dry-run without --include to list them",
		}
	}

	for _, srcRepo := range srcRepos {
		if !selectedRepos[srcRepo] {
			skipped = append(skipped, srcRepo)
		}
	}
	return selected, skipped, nil
}

// maxRepositoryLength is the maximum length of a repository name accepted by
// registries.
const maxRepositoryLength = 255

// encodeRegistryComponent encodes a registry host as a repository path
// component: the host is lowercased and the ':' before a port is replaced by
// '_', e.g. registry.lan:5000 becomes registry.lan_5000. Host names cannot
// contain '_', so two different hosts never encode to the same component.
// IPv6 literal hosts cannot be encoded.
func encodeRegistryComponent(host string) (string, error) {
	if strings.HasPrefix(host, "[") {
		return "", fmt.Errorf("IPv6 literal host %q is not supported", host)
	}
	return strings.ReplaceAll(strings.ToLower(host), ":", "_"), nil
}

// isTagOnlyRefName reports whether an org.opencontainers.image.ref.name value
// is a tag only, as written by backups created by earlier versions.
func isTagOnlyRefName(name string) bool {
	return !strings.ContainsAny(name, "/:@")
}

// hasFullRestoreRef reports whether srcRefs contains any full repository
// reference (<registry>/<repository>:<tag>).
func hasFullRestoreRef(srcRefs []string) bool {
	return slices.ContainsFunc(srcRefs, func(srcRef string) bool {
		return !isTagOnlyRefName(srcRef)
	})
}

// skipTagOnlyRestoreRefs drops tag-only entries from a backup that also
// contains full repository references, logging a warning for each skipped tag.
// Earlier versions wrote tag-only entries without a source repository, so when
// a layout also holds full references they cannot be mapped to a repository.
func skipTagOnlyRestoreRefs(logger *slog.Logger, srcRefs, tags []string, roots []ocispec.Descriptor) ([]string, []string, []ocispec.Descriptor) {
	keptRefs := make([]string, 0, len(srcRefs))
	keptTags := make([]string, 0, len(tags))
	keptRoots := make([]ocispec.Descriptor, 0, len(roots))
	for i, srcRef := range srcRefs {
		if isTagOnlyRefName(srcRef) {
			if logger != nil {
				logger.Warn(fmt.Sprintf("skipping tag-only entry %q: cannot determine target repository when the backup also contains repository references", srcRef))
			}
			continue
		}
		keptRefs = append(keptRefs, srcRef)
		keptTags = append(keptTags, tags[i])
		keptRoots = append(keptRoots, roots[i])
	}
	return keptRefs, keptTags, keptRoots
}

// tagFromRefName returns the tag in an org.opencontainers.image.ref.name value
// written by oras backup. The value is either a full reference such as
// localhost:5000/repo:v1, or just a tag for backups created by earlier versions.
func tagFromRefName(name string) (string, error) {
	if isTagOnlyRefName(name) {
		// tag-only reference from a backup created by an earlier version
		if err := (properties.Reference{Tag: name}).ValidateTag(); err != nil {
			return "", fmt.Errorf("invalid tag %q in the backup: %w", name, err)
		}
		return name, nil
	}
	ref, err := properties.NewReference(name)
	if err != nil {
		return "", fmt.Errorf("invalid reference %q in the backup: %w", name, err)
	}
	if ref.Tag == "" || ref.Digest != "" {
		return "", fmt.Errorf("reference %q in the backup must have a tag and no digest: %w", name, errdef.ErrInvalidReference)
	}
	return ref.Tag, nil
}
