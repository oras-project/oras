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

	"github.com/opencontainers/go-digest"
	ocispec "github.com/opencontainers/image-spec/specs-go/v1"
	"github.com/spf13/cobra"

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
	option.Terminal
	option.DeprecatedVerbose

	artifactType string
	depth        int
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
			opts.DisableTTY(opts.Debug, false)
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
	cmd.Flags().Lookup(option.NoTTYFlag).Usage = "disable colors"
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
		if desc, err = findAbsentSubject(ctx, repo, opts.Reference, resolveOpts, err); err != nil {
			return err
		}
	}

	handler, err := display.NewDiscoverHandler(opts.Printer, opts.Format, opts.Path, opts.RawReference, desc, opts.Verbose, opts.TTY != nil)
	if err != nil {
		return err
	}
	discoverTarget, err := scopeBackupReferrers(ctx, logger, repo, opts.Target, opts.Platform.Platform)
	if err != nil {
		return err
	}
	return doDiscover(ctx, discoverTarget, desc, opts.artifactType, opts.depth, handler)
}

// findAbsentSubject returns the descriptor of a subject that is not in repo
// but has referrers there, e.g. after `oras cp --referrers-only`. The subject
// must be referenced by digest, and its descriptor is read from the subject
// field of a referrer. It returns resolveErr if that is not a not-found error
// or no referrer names the subject. If the referrers cannot be read, the error
// wraps both resolveErr and the cause, as the subject may just not exist: some
// registries reject a referrers request for a digest they do not hold.
func findAbsentSubject(ctx context.Context, repo oras.ReadOnlyGraphTarget, reference string, resolveOpts oras.ResolveOptions, resolveErr error) (ocispec.Descriptor, error) {
	dgst, err := digest.Parse(reference)
	if err != nil || resolveOpts.TargetPlatform != nil || !errors.Is(resolveErr, errdef.ErrNotFound) {
		return ocispec.Descriptor{}, resolveErr
	}
	predecessors, err := repo.Predecessors(ctx, ocispec.Descriptor{Digest: dgst})
	if err != nil {
		return ocispec.Descriptor{}, fmt.Errorf("%w, and failed to find its referrers: %w", resolveErr, err)
	}
	var readErr error // the first referrer that cannot be read
	for _, predecessor := range predecessors {
		manifestJSON, err := content.FetchAll(ctx, repo, predecessor)
		if err != nil {
			if readErr == nil {
				readErr = fmt.Errorf("failed to fetch its referrer %s: %w", predecessor.Digest, err)
			}
			continue
		}
		var manifest struct {
			Subject *ocispec.Descriptor `json:"subject"`
		}
		if err := json.Unmarshal(manifestJSON, &manifest); err != nil {
			if readErr == nil {
				readErr = fmt.Errorf("failed to decode its referrer %s: %w", predecessor.Digest, err)
			}
			continue
		}
		if manifest.Subject != nil && manifest.Subject.Digest == dgst {
			return *manifest.Subject, nil
		}
	}
	if readErr != nil {
		return ocispec.Descriptor{}, fmt.Errorf("%w, and %w", resolveErr, readErr)
	}
	return ocispec.Descriptor{}, resolveErr
}

func doDiscover(ctx context.Context, repo oras.ReadOnlyGraphTarget, desc ocispec.Descriptor, artifactType string, depth int, handler metadata.DiscoverHandler) error {
	if err := fetchAllReferrers(ctx, repo, desc, artifactType, handler, depth, make(map[digest.Digest]bool)); err != nil {
		return err
	}
	return handler.Render()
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
