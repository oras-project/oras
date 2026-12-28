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
	"context"
	"errors"
	"fmt"
	"os"
	"strings"

	digest "github.com/opencontainers/go-digest"
	ocispec "github.com/opencontainers/image-spec/specs-go/v1"
	"github.com/oras-project/oras-go/v3"
	"github.com/oras-project/oras-go/v3/content"
	"github.com/oras-project/oras-go/v3/errdef"
	"github.com/oras-project/oras-go/v3/registry/remote"
	"github.com/spf13/cobra"
	"oras.land/oras/cmd/oras/internal/argument"
	"oras.land/oras/cmd/oras/internal/command"
	"oras.land/oras/cmd/oras/internal/display"
	"oras.land/oras/cmd/oras/internal/display/metadata"
	"oras.land/oras/cmd/oras/internal/display/status"
	oerrors "oras.land/oras/cmd/oras/internal/errors"
	"oras.land/oras/cmd/oras/internal/manifest"
	"oras.land/oras/cmd/oras/internal/option"
	"oras.land/oras/internal/contentutil"
	"oras.land/oras/internal/file"
	"oras.land/oras/internal/listener"
	"oras.land/oras/internal/manifestutil"
)

type pushOptions struct {
	option.Common
	option.Descriptor
	option.Pretty
	option.Target
	option.Concurrency

	extraRefs []string
	fileRef   string
	mediaType string
	// Deprecated: verbose is deprecated and will be removed in the future.
	verbose bool
}

func pushCmd() *cobra.Command {
	var opts pushOptions
	cmd := &cobra.Command{
		Use:   "push [flags] <name>[:<tag>[,<tag>][...]|@<digest>] <file>",
		Short: "Push a manifest to a registry or an OCI image layout",
		Long:  `Push a manifest to a registry or an OCI image layout`,
		Example: `  # Push a manifest to repository 'localhost:5000/hello' and tag with 'v1'
  oras manifest push localhost:5000/hello:v1 manifest.json

  # Push a manifest using a specific method for the Referrers API
  oras manifest push --distribution-spec v1.1-referrers-api localhost:5000/hello:v1 manifest.json
  oras manifest push --distribution-spec v1.1-referrers-tag localhost:5000/hello:v1 manifest.json

  # Push a manifest with content read from stdin
  oras manifest push localhost:5000/hello:v1 -

  # Push a manifest and output its descriptor
  oras manifest push --descriptor localhost:5000/hello:v1 manifest.json

  # Push a manifest to repository 'localhost:5000/hello' and output the prettified descriptor
  oras manifest push --descriptor --pretty localhost:5000/hello manifest.json

  # Push a manifest with specified media type to repository 'localhost:5000/hello' and tag with 'v1'
  oras manifest push --media-type application/vnd.cncf.oras.artifact.manifest.v1+json localhost:5000/hello:v1 oras_manifest.json

  # Push a manifest to repository 'localhost:5000/hello' and tag with 'tag1', 'tag2', 'tag3'
  oras manifest push localhost:5000/hello:tag1,tag2,tag3 manifest.json

  # Push a manifest to repository 'localhost:5000/hello' and tag with 'tag1', 'tag2', 'tag3' and concurrency level tuned
  oras manifest push --concurrency 6 localhost:5000/hello:tag1,tag2,tag3 manifest.json

  # Push a manifest to an OCI image layout folder 'layout-dir' and tag with 'v1'
  oras manifest push --oci-layout layout-dir:v1 manifest.json

  # Push a manifest to an OCI image layout folder 'layout-dir' and tag with 'example.com:v1'
  oras manifest push example.com:v1 manifest.json --oci-layout-path layout-dir`,
		Args: oerrors.CheckArgs(argument.Exactly(2), "the destination to push to and the file to read manifest content from"),
		PreRunE: func(cmd *cobra.Command, args []string) error {
			opts.fileRef = args[1]
			if opts.fileRef == "-" {
				if err := option.CheckStdinConflict(cmd.Flags()); err != nil {
					return err
				}
			}
			refs := strings.Split(args[0], ",")
			opts.RawReference = refs[0]
			opts.extraRefs = refs[1:]

			if err := option.Parse(cmd, &opts); err != nil {
				return err
			}
			if err := opts.ValidateOCILayoutReference(); err != nil {
				return err
			}
			opts.extraRefs = opts.UniqueExtraTags(opts.extraRefs)
			return option.ValidateExtraTags(opts.extraRefs)
		},
		RunE: func(cmd *cobra.Command, _ []string) error {
			opts.Printer.Verbose = opts.verbose
			return pushManifest(cmd, opts)
		},
	}

	opts.Concurrency.Concurrency = 5
	opts.EnableDistributionSpecFlag()
	option.ApplyFlags(&opts, cmd.Flags())
	cmd.Flags().StringVarP(&opts.mediaType, "media-type", "", "", "media type of manifest")
	cmd.Flags().BoolVarP(&opts.verbose, "verbose", "v", true, "print status output for unnamed blobs")
	_ = cmd.Flags().MarkDeprecated("verbose", "and will be removed in a future release.")
	return oerrors.Command(cmd, &opts.Target)
}

func pushManifest(cmd *cobra.Command, opts pushOptions) error {
	ctx, logger := command.GetLogger(cmd, &opts.Common)

	// prepare manifest content
	contentBytes, err := file.PrepareManifestContent(opts.fileRef)
	if err != nil {
		return err
	}

	// get manifest media type
	mediaType := opts.mediaType
	if opts.mediaType == "" {
		mediaType, err = manifest.ExtractMediaType(contentBytes)
		if err != nil {
			if errors.Is(err, manifest.ErrMediaTypeNotFound) {
				return &oerrors.Error{
					Err:            fmt.Errorf(`%w via the flag "--media-type" nor in %q`, err, opts.fileRef),
					Usage:          fmt.Sprintf("%s %s", cmd.Parent().CommandPath(), cmd.Use),
					Recommendation: `Please specify a valid media type in the manifest JSON or via the "--media-type" flag`,
				}
			}
			return err
		}
	} else if contentMediaType, err := manifest.ExtractMediaType(contentBytes); err == nil && contentMediaType != mediaType {
		// the descriptor must describe the manifest's own media type
		return &oerrors.Error{
			Err:            fmt.Errorf(`the media type %q given by the flag "--media-type" does not match the media type %q in %q`, mediaType, contentMediaType, opts.fileRef),
			Recommendation: `Remove the "--media-type" flag or set it to the media type in the manifest JSON`,
		}
	}

	if err := manifestutil.ValidateMediaType(mediaType); err != nil {
		return fmt.Errorf("invalid media type of the manifest: %w", err)
	}

	// prepare manifest descriptor
	desc := content.NewDescriptorFromBytes(mediaType, contentBytes)
	if contentutil.IsDigest(opts.Reference) && opts.Reference != desc.Digest.String() {
		return &oerrors.Error{
			Err:            fmt.Errorf("the target digest %s does not match the digest %s of the manifest", opts.Reference, desc.Digest),
			Recommendation: "Remove the digest from the target to push the manifest without tagging it, or specify a tag instead",
		}
	}

	var target oras.Target
	target, err = opts.NewTarget(opts.Common, logger)
	if err != nil {
		return err
	}
	if repo, ok := target.(*remote.Repository); ok {
		target = repo.Manifests()
	}

	statusHandler, metadataHandler := display.NewManifestPushHandler(opts.Printer, opts.OutputDescriptor, opts.Pretty.Pretty, desc, &opts.Target)
	return doPushManifest(ctx, opts, target, mediaType, contentBytes, desc, statusHandler, metadataHandler)
}

func doPushManifest(
	ctx context.Context,
	opts pushOptions,
	target oras.Target,
	mediaType string,
	contentBytes []byte,
	desc ocispec.Descriptor,
	statusHandler status.ManifestPushHandler,
	metadataHandler metadata.ManifestPushHandler,
) error {
	ref := opts.Reference
	if ref == "" {
		ref = desc.Digest.String()
	}
	match, err := matchDigest(ctx, target, ref, desc.Digest)
	if err != nil {
		return err
	}
	if err := pushManifestToTarget(ctx, target, mediaType, contentBytes, ref, match, statusHandler); err != nil {
		return err
	}

	tagBytesNOpts := oras.DefaultTagBytesNOptions
	tagBytesNOpts.Concurrency = opts.Concurrency.Concurrency
	extraTagTarget := opts.ExtraTagTarget(target)

	// outputs manifest's descriptor
	if opts.OutputDescriptor {
		if len(opts.extraRefs) != 0 {
			if _, err = oras.TagBytesN(ctx, extraTagTarget, mediaType, contentBytes, opts.extraRefs, tagBytesNOpts); err != nil {
				return err
			}
		}
		descJSON, err := opts.Marshal(desc)
		if err != nil {
			return err
		}
		return opts.Output(os.Stdout, descJSON)
	}
	if err := metadataHandler.OnManifestPushed(desc); err != nil {
		return err
	}
	if len(opts.extraRefs) != 0 {
		tagListener := listener.NewTaggedListener(extraTagTarget, opts.OnExtraTagged(metadataHandler.OnTagged))
		if _, err = oras.TagBytesN(ctx, tagListener, mediaType, contentBytes, opts.extraRefs, tagBytesNOpts); err != nil {
			return err
		}
	}

	return metadataHandler.Render()
}

func pushManifestToTarget(ctx context.Context, target oras.Target, mediaType string, contentBytes []byte, ref string, match bool, handler status.ManifestPushHandler) error {
	if match {
		return handler.OnManifestPushSkipped()
	}
	if err := handler.OnManifestPushing(); err != nil {
		return err
	}
	if _, err := oras.TagBytes(ctx, target, mediaType, contentBytes, ref); err != nil {
		return err
	}
	return handler.OnManifestPushed()
}

// matchDigest checks whether the manifest's digest matches to it in the remote
// repository.
func matchDigest(ctx context.Context, resolver content.Resolver, reference string, digest digest.Digest) (bool, error) {
	got, err := resolver.Resolve(ctx, reference)
	if err != nil {
		if errors.Is(err, errdef.ErrNotFound) {
			return false, nil
		}
		return false, err
	}
	return got.Digest == digest, nil
}
