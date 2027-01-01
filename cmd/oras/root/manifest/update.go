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

package manifest

import (
	"bytes"
	"context"
	"fmt"

	ocispec "github.com/opencontainers/image-spec/specs-go/v1"
	"github.com/oras-project/oras-go/v3"
	"github.com/oras-project/oras-go/v3/content"
	"github.com/spf13/cobra"
	"oras.land/oras/cmd/oras/internal/argument"
	"oras.land/oras/cmd/oras/internal/command"
	"oras.land/oras/cmd/oras/internal/display"
	"oras.land/oras/cmd/oras/internal/display/status"
	oerrors "oras.land/oras/cmd/oras/internal/errors"
	"oras.land/oras/cmd/oras/internal/option"
	"oras.land/oras/cmd/oras/root/manifest/common"
	"oras.land/oras/internal/contentutil"
	"oras.land/oras/internal/docker"
	"oras.land/oras/internal/manifestutil"
)

type updateOptions struct {
	option.Common
	option.Target
	option.Pretty
	option.AnnotationUpdate

	tags       []string
	outputPath string
}

func updateCmd() *cobra.Command {
	var opts updateOptions
	cmd := &cobra.Command{
		Use:   "update [flags] <name>{:<tag>|@<digest>}",
		Short: "Update the annotations of an image manifest",
		Long: `Update the annotations of an image manifest and push the updated manifest

Use --annotation to set or overwrite annotations and --remove-annotation to remove them by key. --annotation "key=" sets the annotation to an empty value and does not remove it. Annotations that are not specified and all other content of the manifest are preserved. If no annotation changes, the manifest is not pushed again

Only OCI image manifests are supported. Use "oras manifest index update" to update the annotations of an index

Changing an annotation produces a manifest with a new digest. The original manifest is not deleted, which means:
  - Signatures, SBOMs and other referrers stay attached to the original digest. The updated manifest needs to be signed again
  - Other tags, and any index that contains the original manifest, still refer to the original manifest
  - If the manifest has a subject, the updated manifest becomes an additional referrer of that subject

To add annotations without changing the digest, use "oras attach"
`,
		Example: `  # Set or overwrite annotations of the manifest tagged 'v1'. The tag will point to the updated manifest
  oras manifest update localhost:5000/hello:v1 --annotation "key1=val1" --annotation "key2=val2"

  # Remove an annotation
  oras manifest update localhost:5000/hello:v1 --remove-annotation "key1"

  # Update a manifest specified by its digest and tag the updated manifest as 'v1.0.0' and 'v1'
  oras manifest update localhost:5000/hello@sha256:99e4703fbf30916f549cd6bfa9cdbab614b5392fbe64fdee971359a77073cdf9 --annotation "version=v1.0.0" --tag "v1.0.0" --tag "v1"

  # Update a manifest in an OCI image layout folder 'layout-dir'
  oras manifest update layout-dir:v1 --annotation "key=val" --oci-layout

  # Update a manifest and save it locally to manifest.json, auto push will be disabled
  oras manifest update localhost:5000/hello:v1 --annotation "key=val" --output manifest.json

  # Update a manifest and output it to stdout, auto push will be disabled
  oras manifest update localhost:5000/hello:v1 --annotation "key=val" --output - --pretty`,
		Args: oerrors.CheckArgs(argument.Exactly(1), "the manifest to update"),
		PreRunE: func(cmd *cobra.Command, args []string) error {
			if err := oerrors.CheckMutuallyExclusiveFlags(cmd.Flags(), "tag", "output"); err != nil {
				return err
			}
			opts.RawReference = args[0]
			if err := option.Parse(cmd, &opts); err != nil {
				return err
			}
			opts.tags = opts.UniqueExtraTags(opts.tags)
			return option.ValidateExtraTags(opts.tags)
		},
		RunE: func(cmd *cobra.Command, _ []string) error {
			return updateManifest(cmd, &opts)
		},
	}
	option.MarkCommandExperimental(cmd)
	option.ApplyFlags(&opts, cmd.Flags())
	cmd.Flags().StringArrayVarP(&opts.tags, "tag", "", nil, "extra tags for the updated manifest")
	cmd.Flags().StringVarP(&opts.outputPath, "output", "o", "", "file `path` to write the updated manifest to, use - for stdout")
	return oerrors.Command(cmd, &opts.Target)
}

func updateManifest(cmd *cobra.Command, opts *updateOptions) error {
	tagOrOutput := len(opts.tags) != 0 || opts.outputPath != ""
	if !cmd.Flags().Changed("annotation") && !cmd.Flags().Changed("remove-annotation") && !tagOrOutput {
		return opts.Printer.Println("Nothing to update as no change is requested")
	}
	ctx, logger := command.GetLogger(cmd, &opts.Common)
	target, err := opts.NewExistingTarget(opts.Common, logger)
	if err != nil {
		return err
	}
	if err := opts.EnsureReferenceNotEmpty(cmd, true); err != nil {
		return err
	}
	displayStatus, displayMetadata, displayContent := display.NewManifestIndexUpdateHandler(opts.outputPath, opts.Printer, opts.Pretty.Pretty)
	desc, original, err := fetchImageManifest(ctx, displayStatus, contentutil.TagSource(target), opts.Reference)
	if err != nil {
		return err
	}
	annotations, err := manifestutil.Annotations(original)
	if err != nil {
		return err
	}
	if annotations, err = opts.UpdateAnnotations(annotations); err != nil {
		return err
	}
	updated, err := manifestutil.SetAnnotations(original, annotations)
	if err != nil {
		return err
	}
	changed := !bytes.Equal(updated, original)
	if changed {
		desc = content.NewDescriptorFromBytes(desc.MediaType, updated)
		if err := displayStatus.OnIndexPacked(desc); err != nil {
			return err
		}
	} else if !tagOrOutput {
		if err := opts.Printer.Println("Nothing to update as the annotations are unchanged"); err != nil {
			return err
		}
	}
	if err := displayContent.OnContentCreated(updated); err != nil {
		return err
	}
	if opts.outputPath == "" {
		if changed {
			if err := common.PushManifest(ctx, target, desc, updated, &opts.Target); err != nil {
				return err
			}
			if err := displayStatus.OnIndexPushed(common.UpdatedPath(&opts.Target)); err != nil {
				return err
			}
		}
		if err := common.TagManifest(ctx, displayMetadata, target, desc, updated, &opts.Target, opts.tags); err != nil {
			return err
		}
	}
	displayMetadata.OnIndexCreated(desc)
	return displayMetadata.Render()
}

// fetchImageManifest returns the descriptor and the raw content of the OCI
// image manifest with the given reference.
func fetchImageManifest(ctx context.Context, handler status.ManifestIndexUpdateHandler, target oras.ReadOnlyTarget, reference string) (ocispec.Descriptor, []byte, error) {
	if err := handler.OnFetching(reference); err != nil {
		return ocispec.Descriptor{}, nil, err
	}
	desc, manifestBytes, err := oras.FetchBytes(ctx, target, reference, oras.DefaultFetchBytesOptions)
	if err != nil {
		return ocispec.Descriptor{}, nil, fmt.Errorf("could not find the manifest %s: %w", reference, err)
	}
	switch desc.MediaType {
	case ocispec.MediaTypeImageManifest:
	case ocispec.MediaTypeImageIndex:
		return ocispec.Descriptor{}, nil, &oerrors.Error{
			Err:            fmt.Errorf("%s is an index", reference),
			Recommendation: `Use "oras manifest index update" to update an index`,
		}
	case docker.MediaTypeManifest, docker.MediaTypeManifestList:
		return ocispec.Descriptor{}, nil, fmt.Errorf("cannot update %s: media type %s does not support annotations", reference, desc.MediaType)
	default:
		return ocispec.Descriptor{}, nil, fmt.Errorf("cannot update %s: media type %s is not an OCI image manifest", reference, desc.MediaType)
	}
	return desc, manifestBytes, handler.OnFetched(reference, desc)
}
