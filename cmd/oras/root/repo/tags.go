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

package repo

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/opencontainers/go-digest"
	"github.com/oras-project/oras-go/v3/registry/remote/properties"
	"github.com/spf13/cobra"
	"golang.org/x/sync/errgroup"
	"oras.land/oras/cmd/oras/internal/argument"
	"oras.land/oras/cmd/oras/internal/command"
	"oras.land/oras/cmd/oras/internal/display"
	"oras.land/oras/cmd/oras/internal/display/metadata"
	oerrors "oras.land/oras/cmd/oras/internal/errors"
	"oras.land/oras/cmd/oras/internal/option"
	"oras.land/oras/internal/contentutil"
)

type showTagsOptions struct {
	option.Common
	option.Target
	option.Format
	option.Concurrency

	last             string
	excludeDigestTag bool
	limit            int
}

func showTagsCmd() *cobra.Command {
	var opts showTagsOptions
	cmd := &cobra.Command{
		Use:   "tags [flags] <name>",
		Short: "Show tags of the target repository",
		Long:  `Show tags of the target repository`,
		Example: `  # Show tags of the target repository
  oras repo tags localhost:5000/hello

  # Show tags in the target repository with digest-like tags hidden
  oras repo tags --exclude-digest-tags localhost:5000/hello

  # Show tags of the target repository that include values lexically after last
  oras repo tags --last "last_tag" localhost:5000/hello

  # Show tags of the target OCI image layout folder 'layout-dir'
  oras repo tags --oci-layout layout-dir

  # Show tags of the target OCI layout archive 'layout.tar'
  oras repo tags --oci-layout layout.tar

  # [Experimental] Show tags associated with a particular tagged resource
  oras repo tags localhost:5000/hello:latest

  # [Experimental] Show tags associated with a digest
  oras repo tags localhost:5000/hello@sha256:c551125a624189cece9135981621f3f3144564ddabe14b523507bf74c2281d9b

  # [Experimental] Show tags associated with a digest with concurrency level tuned
  oras repo tags --concurrency 6 localhost:5000/hello@sha256:c551125a624189cece9135981621f3f3144564ddabe14b523507bf74c2281d9b

  # [Experimental] Show tags of the target repository in JSON format
  oras repo tags localhost:5000/hello --format json

  # [Experimental] Show tags of the target repository using the given Go template
  oras repo tags localhost:5000/hello --format go-template --template "{{.tags}}"

  # [Experimental] Show tags of a specific repository in OCI layout
  oras repo tags --oci-layout-path layout-dir localhost:5000/hello`,
		Args:    oerrors.CheckArgs(argument.Exactly(1), "the target repository to list tags from"),
		Aliases: []string{"show-tags"},
		PreRunE: func(cmd *cobra.Command, args []string) error {
			opts.RawReference = args[0]
			if err := option.Parse(cmd, &opts); err != nil {
				return err
			}
			if opts.limit < 0 {
				return oerrors.Usage(fmt.Errorf("invalid limit %d: must be non-negative", opts.limit))
			}
			return nil
		},
		RunE: func(cmd *cobra.Command, _ []string) error {
			return showTags(cmd, &opts)
		},
	}
	cmd.Flags().StringVar(&opts.last, "last", "", "start after the tag specified by `last`")
	cmd.Flags().IntVar(&opts.limit, "limit", 0, "maximum number of tags to list")
	option.MarkExperimental(cmd.Flags(), "limit")
	cmd.Flags().BoolVar(&opts.excludeDigestTag, "exclude-digest-tags", false, "exclude all digest-like tags such as 'sha256-aaaa...'")
	option.MarkPreview(cmd.Flags(), "exclude-digest-tags")
	option.AddDeprecatedVerboseFlag(cmd.Flags())
	opts.SetTypes(option.FormatTypeText, option.FormatTypeJSON, option.FormatTypeGoTemplate)
	option.ApplyFlags(&opts, cmd.Flags())
	cmd.Flags().Lookup("concurrency").Usage = "concurrency level, only takes effect when a tag or digest is given"
	return oerrors.Command(cmd, &opts.Target)
}

func showTags(cmd *cobra.Command, opts *showTagsOptions) error {
	ctx, logger := command.GetLogger(cmd, &opts.Common)
	finder, err := opts.NewReadonlyTarget(ctx, opts.Common, logger)
	if err != nil {
		return err
	}

	// if a repository path is given, filter the tags under the repository.
	// For OCI layouts, the repository is encoded in the reference and must be
	// resolved for repository, tag and digest forms alike.
	var registry, repository, targetPrefix, targetDigest, targetReference string
	if opts.Target.Type == option.TargetTypeRemote {
		ref, err := properties.NewReference(opts.Path)
		if err != nil {
			return err
		}
		registry, repository = ref.Registry, ref.Repository
	}
	if opts.Target.Type == option.TargetTypeOCILayout {
		ref, err := properties.NewReference(opts.Reference)
		if err == nil && ref.Repository != "" {
			registry, repository = ref.Registry, ref.Repository
			targetPrefix = fmt.Sprintf("%s/%s:", registry, repository)
			switch {
			case ref.Digest != "":
				targetDigest = ref.Digest
			case ref.Tag != "":
				// tags in an OCI layout are stored with the repository prefix
				targetReference = targetPrefix + ref.Tag
			}
		}
	}

	// if a tag is given, show the associated tags
	if targetPrefix == "" && opts.Reference != "" {
		if contentutil.IsDigest(opts.Reference) {
			targetDigest = opts.Reference
		} else {
			targetReference = opts.Reference
		}
	}
	if targetDigest != "" {
		if _, err := finder.Resolve(ctx, targetDigest); err != nil {
			return err
		}
	} else if targetReference != "" {
		desc, err := finder.Resolve(ctx, targetReference)
		if err != nil {
			return err
		}
		targetDigest = desc.Digest.String()
	}
	if targetDigest != "" {
		logger.Warn(fmt.Sprintf("[Experimental] querying tags associated to %s, it may take a while...\n", targetDigest))
	}

	handler, err := display.NewRepoTagsHandler(opts.Printer, opts.Format, registry, repository)
	if err != nil {
		return err
	}
	return doShowTags(ctx, finder, opts, targetPrefix, targetDigest, handler)
}

func doShowTags(ctx context.Context, finder option.ReadOnlyGraphTagFinderTarget, opts *showTagsOptions, targetPrefix, targetDigest string, handler metadata.RepoTagsHandler) error {
	last := opts.last
	if targetPrefix != "" && last != "" {
		// tags in an OCI layout are stored with the repository prefix
		last = targetPrefix + last
	}
	var emitted int
	err := finder.Tags(ctx, last, func(tags []string) error {
		if targetDigest == "" {
			for _, tag := range tags {
				if targetPrefix != "" {
					var ok bool
					tag, ok = strings.CutPrefix(tag, targetPrefix)
					if !ok {
						continue
					}
				}
				if opts.excludeDigestTag && isDigestTag(tag) {
					continue
				}
				if err := handler.OnTagListed(tag); err != nil {
					return err
				}
				emitted++
				if opts.limit > 0 && emitted >= opts.limit {
					return errLimitReached
				}
			}
			return nil
		}

		type tagCandidate struct {
			tag     string
			fullTag string
			matched bool
		}
		candidates := make([]tagCandidate, 0, len(tags))
		for _, fullTag := range tags {
			tag := fullTag
			if targetPrefix != "" {
				scopedTag, ok := strings.CutPrefix(fullTag, targetPrefix)
				if !ok {
					continue
				}
				tag = scopedTag
			}
			if opts.excludeDigestTag && isDigestTag(tag) {
				continue
			}
			candidates = append(candidates, tagCandidate{
				tag:     tag,
				fullTag: fullTag,
				matched: fullTag == opts.Reference,
			})
		}

		// All candidates on the current page are resolved before emitting so
		// that tags can be emitted in page order while still applying the
		// limit. Stopping resolution early once the limit is reached would
		// require knowing which candidates match without resolving them,
		// which is not possible, and would also change the concurrency and
		// ordering guarantees of this path. Pagination itself stops
		// immediately once the limit is reached (errLimitReached is returned
		// from the page callback), so no subsequent pages are fetched.
		g, groupCtx := errgroup.WithContext(ctx)
		concurrency := opts.Concurrency.Concurrency
		if concurrency <= 0 {
			concurrency = 1
		}
		g.SetLimit(concurrency)
		var canceled bool
		for i := range candidates {
			if candidates[i].matched {
				continue
			}
			if groupCtx.Err() != nil {
				canceled = true
				break
			}
			g.Go(func() error {
				if err := groupCtx.Err(); err != nil {
					return err
				}
				desc, err := finder.Resolve(groupCtx, candidates[i].fullTag)
				if err != nil {
					return err
				}
				candidates[i].matched = desc.Digest.String() == targetDigest
				return nil
			})
		}
		if err := g.Wait(); err != nil {
			return err
		}
		if canceled {
			return ctx.Err()
		}

		for _, c := range candidates {
			if !c.matched {
				continue
			}
			if err := handler.OnTagListed(c.tag); err != nil {
				return err
			}
			emitted++
			if opts.limit > 0 && emitted >= opts.limit {
				return errLimitReached
			}
		}
		return nil
	})
	if errors.Is(err, errLimitReached) {
		return handler.Render()
	}
	if err != nil {
		return err
	}

	return handler.Render()
}

func isDigestTag(tag string) bool {
	// Tags in an OCI layout can be full references, such as
	// localhost:5000/hello:sha256-aaaa... written by oras backup.
	if ref, err := properties.NewReference(tag); err == nil && ref.Tag != "" {
		tag = ref.Tag
	}
	dgst := strings.Replace(tag, "-", ":", 1)
	_, err := digest.Parse(dgst)
	return err == nil
}
