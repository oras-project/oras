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
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"

	"github.com/opencontainers/go-digest"
	ocispec "github.com/opencontainers/image-spec/specs-go/v1"
	"github.com/spf13/cobra"
	"golang.org/x/sync/errgroup"
	"golang.org/x/term"

	"github.com/oras-project/oras-go/v3"
	"github.com/oras-project/oras-go/v3/content"
	"github.com/oras-project/oras-go/v3/errdef"
	"github.com/oras-project/oras-go/v3/registry"
	"oras.land/oras/cmd/oras/internal/argument"
	"oras.land/oras/cmd/oras/internal/command"
	"oras.land/oras/cmd/oras/internal/display"
	"oras.land/oras/cmd/oras/internal/display/metadata"
	oerrors "oras.land/oras/cmd/oras/internal/errors"
	"oras.land/oras/cmd/oras/internal/option"
)

type discoverOptions struct {
	option.Common
	option.Platform
	option.Target
	option.Format
	option.DeprecatedVerbose

	artifactType string
	depth        int
	noTTY        bool
}

// isTerminal is a variable so that tests can replace it.
var isTerminal = term.IsTerminal

// useColors reports whether the tree is colored: when the command output, where
// the tree is printed, is a terminal, or when --no-tty=false is given, such as
// for a pager.
func (opts *discoverOptions) useColors(cmd *cobra.Command) bool {
	if opts.noTTY || opts.Debug {
		return false
	}
	if cmd.Flags().Changed(option.NoTTYFlag) {
		return true
	}
	out, ok := cmd.OutOrStdout().(*os.File)
	return ok && isTerminal(int(out.Fd()))
}

func discoverCmd() *cobra.Command {
	var opts discoverOptions
	cmd := &cobra.Command{
		Use:   "discover [flags] <name>{:<tag>|@<digest>}",
		Short: "Discover referrers of a manifest in a registry or an OCI image layout",
		Long: `Discover referrers of a manifest in a registry or an OCI image layout

** This command is in preview and under development. **`,
		Example: `  # Discover referrers of manifest 'hello:v1' in registry 'localhost:5000', displayed in a tree view
  oras discover localhost:5000/hello:v1

  # Discover referrers via referrers API
  oras discover --distribution-spec v1.1-referrers-api localhost:5000/hello:v1

  # Discover referrers via tag scheme
  oras discover --distribution-spec v1.1-referrers-tag localhost:5000/hello:v1

  # [Experimental] Discover referrers and display in a table view
  oras discover localhost:5000/hello:v1 --format table

  # [Experimental] Discover referrers and format output with Go template
  oras discover localhost:5000/hello:v1 --format go-template --template "{{.referrers}}"

  # [Experimental] Discover only direct referrers, displayed in json view
  oras discover localhost:5000/hello:v1 --format json --depth 1

  # Discover referrers with type 'test-artifact' of manifest 'hello:v1' in registry 'localhost:5000'
  oras discover --artifact-type test-artifact localhost:5000/hello:v1

  # Discover referrers of the manifest tagged 'v1' in an OCI image layout folder 'layout-dir'
  oras discover --oci-layout layout-dir:v1

  # Discover referrers of the manifest tagged 'example.com:v1' in an OCI image layout folder 'layout-dir'
  oras discover example.com:v1 --oci-layout-path layout-dir`,
		Args: oerrors.CheckArgs(argument.Exactly(1), "the target artifact to discover referrers from"),
		PreRunE: func(cmd *cobra.Command, args []string) error {
			if err := oerrors.CheckMutuallyExclusiveFlags(cmd.Flags(), "format", "output"); err != nil {
				return err
			}
			if cmd.Flags().Changed("depth") && opts.depth < 1 {
				return errors.New("depth value should be at least 1")
			}
			// only show direct referrers for table format
			if opts.FormatFlag == option.FormatTypeTable.Name {
				opts.depth = 1
			}
			opts.RawReference = args[0]
			if err := option.Parse(cmd, &opts); err != nil {
				return err
			}
			if cmd.Flags().Changed("output") {
				switch opts.Format.Type {
				case option.FormatTypeTree.Name, option.FormatTypeJSON.Name, option.FormatTypeTable.Name:
					_, _ = fmt.Fprintf(cmd.ErrOrStderr(), "[DEPRECATED] --output is deprecated, try `--format %s` instead\n", opts.Format.Type)
				default:
					return errors.New("output type can only be tree, table or json")
				}
			}
			return nil
		},
		RunE: func(cmd *cobra.Command, _ []string) error {
			return runDiscover(cmd, &opts)
		},
	}
	option.MarkCommandPreview(cmd)

	cmd.Flags().StringVarP(&opts.artifactType, "artifact-type", "", "", "artifact type")
	cmd.Flags().StringVarP(&opts.FormatFlag, "output", "o", "tree", "[Deprecated] format in which to display referrers (table, json, or tree).")
	opts.VerboseDescription = "display full metadata of referrers"
	cmd.Flags().IntVarP(&opts.depth, "depth", "", 0, "level of referrers to display, if unused shows referrers of all levels")
	option.MarkExperimental(cmd.Flags(), "depth")
	opts.SetTypes(
		option.FormatTypeTree,
		option.FormatTypeTable,
		option.FormatTypeJSON.WithUsage("Get referrers and output in JSON format"),
		option.FormatTypeGoTemplate.WithUsage("Print referrers using the given Go template"),
	)
	opts.EnableDistributionSpecFlag()
	option.ApplyFlags(&opts, cmd.Flags())
	cmd.Flags().BoolVar(&opts.noTTY, option.NoTTYFlag, false, "disable colors")
	option.MarkPreview(cmd.Flags(), option.NoTTYFlag)
	return oerrors.Command(cmd, &opts.Target)
}

func runDiscover(cmd *cobra.Command, opts *discoverOptions) error {
	ctx, logger := command.GetLogger(cmd, &opts.Common)
	repo, err := opts.NewReadonlyTarget(ctx, opts.Common, logger)
	if err != nil {
		return err
	}
	if err := opts.EnsureReferenceNotEmpty(cmd, true); err != nil {
		return err
	}

	// discover artifacts
	resolveOpts := oras.DefaultResolveOptions
	resolveOpts.TargetPlatform = opts.Platform.Platform
	desc, err := oras.Resolve(ctx, repo, opts.Reference, resolveOpts)
	if err != nil {
		var warning string
		if desc, warning, err = findAbsentSubject(ctx, repo, absentSubjectReference(opts.Target), resolveOpts, err, 0); err != nil {
			return err
		}
		if warning != "" {
			logger.Warn(warning)
		}
	}

	handler, err := display.NewDiscoverHandler(opts.Printer, opts.Format, opts.Path, opts.RawReference, desc, opts.Verbose, opts.useColors(cmd))
	if err != nil {
		return err
	}
	discoverTarget, err := scopeBackupReferrers(ctx, logger, repo, opts.Target, opts.Platform.Platform, true)
	if err != nil {
		return err
	}
	return doDiscover(ctx, discoverTarget, desc, opts.artifactType, opts.depth, handler)
}

// absentSubjectReference returns the digest reference for findAbsentSubject.
// With --oci-layout-path, a <name>@<digest> reference is not split when parsed.
func absentSubjectReference(target option.Target) string {
	if target.Type == option.TargetTypeOCILayout && !target.IsOCILayout {
		if _, dgst, ok := option.SplitNameDigest(target.Reference); ok {
			return dgst
		}
	}
	return target.Reference
}

// findAbsentSubject returns the descriptor of a subject that is not in repo
// but has referrers there, e.g. after `oras cp --referrers-only`. The subject
// must be referenced by digest, and its descriptor is read from the subject
// field of its referrers, which must agree on the media type and size.
// It returns resolveErr if that is not a not-found error or no referrer names
// the subject. If the referrers cannot be read, the error wraps both resolveErr
// and the cause, as the subject may just not exist: some registries reject a
// referrers request for a digest they do not hold. If only some of them cannot
// be read, it returns the subject and a warning.
func findAbsentSubject(ctx context.Context, repo oras.ReadOnlyGraphTarget, reference string, resolveOpts oras.ResolveOptions, resolveErr error, concurrency int) (subject ocispec.Descriptor, warning string, err error) {
	dgst, err := digest.Parse(reference)
	if err != nil || resolveOpts.TargetPlatform != nil || !errors.Is(resolveErr, errdef.ErrNotFound) {
		return ocispec.Descriptor{}, "", resolveErr
	}
	predecessors, err := repo.Predecessors(ctx, ocispec.Descriptor{Digest: dgst})
	if err != nil {
		return ocispec.Descriptor{}, "", fmt.Errorf("%w, and failed to find its referrers: %w", resolveErr, err)
	}
	// Sort the referrers so that the same ones are always reported: an OCI image
	// layout lists them in random order.
	referrers := slices.SortedFunc(slices.Values(predecessors), compareDigest)

	if concurrency <= 0 {
		concurrency = option.DefaultConcurrency
	}
	subjects := make([]*ocispec.Descriptor, len(referrers))
	readErrs := make([]error, len(referrers))
	var g errgroup.Group
	g.SetLimit(concurrency)
	for i, referrer := range referrers {
		g.Go(func() error {
			subjects[i], readErrs[i] = fetchSubject(ctx, repo, referrer)
			return nil // the other referrers are still needed
		})
	}
	_ = g.Wait()
	if err := ctx.Err(); err != nil {
		return ocispec.Descriptor{}, "", fmt.Errorf("failed to read the referrers of %s: %w", dgst, err)
	}

	var first *ocispec.Descriptor // the subject as the first referrer describes it
	var firstReferrer digest.Digest
	var readErr error // the first referrer that cannot be read
	unread := 0
	for i, got := range subjects {
		if err := readErrs[i]; err != nil {
			if readErr == nil {
				readErr = err
			}
			unread++
			continue
		}
		if got == nil || got.Digest != dgst {
			continue
		}
		if first == nil {
			first, firstReferrer = got, referrers[i].Digest
			continue
		}
		if diff := diffSubjects(*first, *got); diff != "" {
			return ocispec.Descriptor{}, "", fmt.Errorf("%s is not found, and its referrers %s and %s give it different %s", dgst, firstReferrer, referrers[i].Digest, diff)
		}
	}

	if first == nil {
		if readErr != nil {
			return ocispec.Descriptor{}, "", fmt.Errorf("%w, and %w", resolveErr, readErr)
		}
		return ocispec.Descriptor{}, "", resolveErr
	}
	if readErr != nil {
		warning = fmt.Sprintf("%d of the %d referrers of %s could not be read to check its media type and size: %v", unread, len(referrers), dgst, readErr)
	}
	// The other fields, such as the annotations, may well differ.
	return ocispec.Descriptor{MediaType: first.MediaType, Digest: dgst, Size: first.Size}, warning, nil
}

// fetchSubject returns the subject field of a referrer, or nil if it has none.
func fetchSubject(ctx context.Context, repo content.Fetcher, referrer ocispec.Descriptor) (*ocispec.Descriptor, error) {
	manifestJSON, err := content.FetchAll(ctx, repo, referrer)
	if err != nil {
		return nil, fmt.Errorf("failed to fetch its referrer %s: %w", referrer.Digest, err)
	}
	var manifest struct {
		Subject *ocispec.Descriptor `json:"subject"`
	}
	if err := json.Unmarshal(manifestJSON, &manifest); err != nil {
		return nil, fmt.Errorf("failed to decode its referrer %s: %w", referrer.Digest, err)
	}
	return manifest.Subject, nil
}

// diffSubjects describes how the media types and sizes of two descriptors of
// the same subject differ. It returns "" if they are equal.
func diffSubjects(a, b ocispec.Descriptor) string {
	var diffs []string
	if a.MediaType != b.MediaType {
		diffs = append(diffs, fmt.Sprintf("media types (%q and %q)", a.MediaType, b.MediaType))
	}
	if a.Size != b.Size {
		diffs = append(diffs, fmt.Sprintf("sizes (%d and %d)", a.Size, b.Size))
	}
	return strings.Join(diffs, " and ")
}

func doDiscover(ctx context.Context, repo oras.ReadOnlyGraphTarget, desc ocispec.Descriptor, artifactType string, depth int, handler metadata.DiscoverHandler) error {
	if err := fetchAllReferrers(ctx, repo, desc, artifactType, handler, depth, make(map[digest.Digest]bool)); err != nil {
		return err
	}
	return handler.Render()
}

// compareDigest orders descriptors by digest.
func compareDigest(a, b ocispec.Descriptor) int {
	return cmp.Compare(a.Digest, b.Digest)
}

// fetchAllReferrers recursively discovers the referrers of desc. visited tracks
// the descriptors already traversed so that a cyclic referrer graph (e.g.
// A -> B -> A), which a malicious registry can craft, does not cause unbounded
// recursion.
func fetchAllReferrers(ctx context.Context, repo oras.ReadOnlyGraphTarget, desc ocispec.Descriptor, artifactType string, handler metadata.DiscoverHandler, depth int, visited map[digest.Digest]bool) error {
	if visited[desc.Digest] {
		return nil
	}
	visited[desc.Digest] = true

	results, err := registry.Referrers(ctx, repo, desc, artifactType)
	if err != nil {
		return err
	}
	if _, ok := repo.(registry.ReferrerLister); !ok {
		// An OCI image layout lists the referrers in random order. The order of
		// a registry or of a backup's referrer list is kept.
		slices.SortFunc(results, compareDigest)
	}

	var nextDepth int
	if depth > 0 {
		nextDepth = depth - 1
	}
	for _, r := range results {
		if err := handler.OnDiscovered(r, desc); err != nil {
			return err
		}
		if depth == 1 {
			continue
		}
		if err := fetchAllReferrers(ctx, repo, ocispec.Descriptor{
			Digest:    r.Digest,
			Size:      r.Size,
			MediaType: r.MediaType,
		}, artifactType, handler, nextDepth, visited); err != nil {
			return err
		}
	}
	return nil
}
