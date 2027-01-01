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

	"oras.land/oras/cmd/oras/internal/display"
	"oras.land/oras/cmd/oras/internal/display/metadata"
	"oras.land/oras/internal/listener"

	ocispec "github.com/opencontainers/image-spec/specs-go/v1"
	"github.com/oras-project/oras-go/v3"
	"github.com/oras-project/oras-go/v3/errdef"
	"github.com/oras-project/oras-go/v3/registry/remote"
	"github.com/spf13/cobra"
	"oras.land/oras/cmd/oras/internal/argument"
	"oras.land/oras/cmd/oras/internal/command"
	oerrors "oras.land/oras/cmd/oras/internal/errors"
	"oras.land/oras/cmd/oras/internal/option"
)

const (
	tagUse       = "tag [flags] <name>{:<tag>|@<digest>} <new_tag> [...]"
	tagDeleteUse = "tag --delete [flags] <name>:<tag>"
)

type tagOptions struct {
	option.Common
	option.Confirmation
	option.Target
	option.Concurrency

	targetRefs []string
	delete     bool
}

func tagCmd() *cobra.Command {
	var opts tagOptions
	cmd := &cobra.Command{
		Use:   tagUse + "\n  oras " + tagDeleteUse,
		Short: "Tag a manifest in a registry or an OCI image layout",
		Long:  `Tag a manifest in a registry or an OCI image layout`,
		Example: `  # Tag the manifest 'v1.0.1' in 'localhost:5000/hello' to 'v1.0.2'
  oras tag localhost:5000/hello:v1.0.1 v1.0.2

  # Tag the manifest with digest sha256:9463e0d192846bc994279417b50114606712d516aab45f4d8b31cbc6e46aad71 to 'v1.0.2'
  oras tag localhost:5000/hello@sha256:9463e0d192846bc994279417b50114606712d516aab45f4d8b31cbc6e46aad71 v1.0.2

  # Tag the manifest 'v1.0.1' in 'localhost:5000/hello' to 'v1.0.2', 'latest'
  oras tag localhost:5000/hello:v1.0.1 v1.0.2 latest

  # Tag the manifest 'v1.0.1' in 'localhost:5000/hello' to 'v1.0.1', 'v1.0.2', 'latest' with concurrency level tuned
  oras tag --concurrency 1 localhost:5000/hello:v1.0.1 v1.0.2 latest

  # Tag the manifest 'v1.0.1' to 'v1.0.2' in an OCI image layout folder 'layout-dir'
  oras tag --oci-layout layout-dir:v1.0.1 v1.0.2

  # [Experimental] Delete the tag 'v1.0.1' from 'localhost:5000/hello' and keep the manifest and its other tags
  oras tag --delete localhost:5000/hello:v1.0.1

  # [Experimental] Delete the tag 'v1.0.1' without prompting for confirmation
  oras tag --delete --force localhost:5000/hello:v1.0.1`,
		Args: func(cmd *cobra.Command, args []string) error {
			// The help shows both forms, and an error only the one in use.
			cmd.Use = tagUse
			if opts.delete {
				cmd.Use = tagDeleteUse
			}
			if len(args) > 0 && (args[0] == "list" || args[0] == "ls") {
				container := "a repository"
				if opts.IsOCILayout {
					container = "an OCI image layout"
				}
				return &oerrors.Error{
					Err:            errors.New(`there is no "list" sub-command for "oras tag" command`),
					Usage:          fmt.Sprintf("%s %s", cmd.Parent().CommandPath(), cmd.Use),
					Recommendation: fmt.Sprintf(`If you want to list available tags in %s, use "oras repo tags"`, container),
				}
			}
			if opts.delete {
				return oerrors.CheckArgs(argument.Exactly(1), "the tag to delete")(cmd, args)
			}
			return oerrors.CheckArgs(argument.AtLeast(2), "the artifact to be retagged and the tags to be added")(cmd, args)
		},
		PreRunE: func(cmd *cobra.Command, args []string) error {
			opts.RawReference = args[0]
			if opts.delete {
				if err := oerrors.CheckMutuallyExclusiveFlags(cmd.Flags(), "delete", "concurrency"); err != nil {
					return err
				}
				return option.Parse(cmd, &opts)
			}
			if opts.Force {
				return errors.New("--force can only be used with --delete")
			}
			opts.targetRefs = option.UniqueTags(args[1:])
			if err := option.Parse(cmd, &opts); err != nil {
				var inner *oerrors.Error
				if errors.As(err, &inner) {
					if errors.Is(inner, errdef.ErrInvalidReference) {
						inner.Err = fmt.Errorf("unable to add tag for '%s': %w", opts.RawReference, inner.Err)
					}
				}
				return err
			}
			return nil
		},
		RunE: func(cmd *cobra.Command, _ []string) error {
			if opts.delete {
				return deleteTag(cmd, &opts)
			}
			return tagManifest(cmd, &opts)
		},
	}

	cmd.Flags().BoolVar(&opts.delete, "delete", false, "delete the given tag and keep the manifest and its other tags")
	option.MarkExperimental(cmd.Flags(), "delete")
	option.ApplyFlags(&opts, cmd.Flags())
	cmd.Flags().Lookup("force").Usage = "ignore nonexistent references, never prompt (only with --delete)"
	option.AddDeprecatedVerboseFlag(cmd.Flags())
	return oerrors.Command(cmd, &opts.Target)
}

func tagManifest(cmd *cobra.Command, opts *tagOptions) error {
	ctx, logger := command.GetLogger(cmd, &opts.Common)
	target, err := opts.NewExistingTarget(opts.Common, logger)
	if err != nil {
		return err
	}
	if targetRepo, ok := target.(*remote.Repository); ok {
		targetRepo.SetReferrersCapability(true)
	}
	if err := opts.EnsureReferenceNotEmpty(cmd, true); err != nil {
		return err
	}

	tagNOpts := oras.DefaultTagNOptions
	tagNOpts.Concurrency = opts.Concurrency.Concurrency
	tagHandler := display.NewTagHandler(opts.Printer, opts.Target)
	// Validate extra tags only when ExtraTagTarget will prefix them onto a
	// repository. --oci-layout (and a bare --oci-layout-path reference) still
	// accept repository-qualified tag names such as example.registry.com/foo:latest.
	if opts.ScopesExtraTags() {
		if err := option.ValidateExtraTags(opts.targetRefs); err != nil {
			return err
		}
	} else if opts.Type == option.TargetTypeOCILayout {
		if err := option.ValidateOCILayoutRefNames(opts.targetRefs); err != nil {
			return err
		}
	} else if targetRepo, ok := target.(*remote.Repository); ok {
		// Each tag is otherwise parsed only when it is pushed, so the tags
		// before an invalid one would be pushed before the command fails.
		for _, ref := range opts.targetRefs {
			if _, err := targetRepo.ParseReference(ref); err != nil {
				return fmt.Errorf("failed to tag %s: %w", ref, err)
			}
		}
	}
	// With --oci-layout-path and a repository-qualified reference, store the new
	// tags under that repository, as the extra tags of push and copy are.
	return doTag(ctx, opts.ExtraTagTarget(target), opts.Reference, opts.targetRefs, tagNOpts, &extraTagHandler{
		TagHandler: tagHandler,
		onTagged:   opts.OnExtraTagged(tagHandler.OnTagged),
	})
}

// extraTagHandler reports each new tag by the reference it is stored under.
type extraTagHandler struct {
	metadata.TagHandler
	onTagged func(ocispec.Descriptor, string) error
}

// OnTagged implements metadata.TaggedHandler.
func (h *extraTagHandler) OnTagged(desc ocispec.Descriptor, tag string) error {
	return h.onTagged(desc, tag)
}

func doTag(ctx context.Context, target oras.Target, reference string, targetRefs []string, opts oras.TagNOptions, handler metadata.TagHandler) error {
	tagListener := listener.NewTagListener(target, handler.OnTagging, handler.OnTagged)
	_, err := oras.TagN(
		ctx,
		tagListener,
		reference,
		targetRefs,
		opts,
	)
	return err
}
