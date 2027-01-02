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

package blob

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/url"

	ocispec "github.com/opencontainers/image-spec/specs-go/v1"
	"github.com/oras-project/oras-go/v3"
	"github.com/oras-project/oras-go/v3/content"
	"github.com/oras-project/oras-go/v3/errdef"
	"github.com/oras-project/oras-go/v3/registry"
	"github.com/oras-project/oras-go/v3/registry/remote/errcode"
	"github.com/spf13/cobra"
	"oras.land/oras/cmd/oras/internal/argument"
	"oras.land/oras/cmd/oras/internal/command"
	"oras.land/oras/cmd/oras/internal/display"
	"oras.land/oras/cmd/oras/internal/display/metadata"
	"oras.land/oras/cmd/oras/internal/display/status"
	oerrors "oras.land/oras/cmd/oras/internal/errors"
	"oras.land/oras/cmd/oras/internal/option"
	"oras.land/oras/cmd/oras/internal/output"
	"oras.land/oras/internal/contentutil"
	"oras.land/oras/internal/file"
	"oras.land/oras/internal/manifestutil"
)

type pushBlobOptions struct {
	option.Common
	option.Descriptor
	option.Pretty
	option.Target
	option.Terminal
	option.DeprecatedVerbose

	fileRef   string
	mediaType string
	size      int64
	chunkSize option.ByteSize
}

func pushCmd() *cobra.Command {
	var opts pushBlobOptions
	cmd := &cobra.Command{
		Use:   "push [flags] <name>[@digest] <file>",
		Short: "Push a blob to a registry or an OCI image layout",
		Long:  `Push a blob to a registry or an OCI image layout`,
		Example: `  # Push blob 'hi.txt' to a registry
  oras blob push localhost:5000/hello hi.txt

  # Push blob 'hi.txt' with the specific digest
  oras blob push localhost:5000/hello@sha256:9a201d228ebd966211f7d1131be19f152be428bd373a92071c71d8deaf83b3e5 hi.txt

  # Push blob from stdin with blob size and digest
  oras blob push --size 12 localhost:5000/hello@sha256:9a201d228ebd966211f7d1131be19f152be428bd373a92071c71d8deaf83b3e5 -

  # Push blob from stdin without knowing its size or digest (computed while uploading)
  tar -cz dir | oras blob push localhost:5000/hello -

  # Push blob 'hi.txt' and output the descriptor
  oras blob push --descriptor localhost:5000/hello hi.txt

  # Push blob 'hi.txt' with the specific returned media type in the descriptor
  oras blob push --media-type application/vnd.oci.image.config.v1+json --descriptor localhost:5000/hello hi.txt

  # Push blob 'hi.txt' and output the prettified descriptor
  oras blob push --descriptor --pretty localhost:5000/hello hi.txt

  # Push blob without TLS
  oras blob push --insecure localhost:5000/hello hi.txt

  # Push blob 'hi.txt' into an OCI image layout folder 'layout-dir'
  oras blob push --oci-layout layout-dir hi.txt`,
		Args: oerrors.CheckArgs(argument.Exactly(2), "the destination to push to and the file to read blob content from"),
		PreRunE: func(cmd *cobra.Command, args []string) error {
			// A negative size would otherwise be taken as an unknown size:
			// ignored for a file, and a streamed upload for stdin.
			if cmd.Flags().Changed("size") && opts.size < 0 {
				return &oerrors.Error{
					Err:            fmt.Errorf("invalid --size %d: the blob size must not be negative", opts.size),
					Recommendation: "omit --size and the size is computed from the content",
				}
			}
			if err := manifestutil.ValidateMediaType(opts.mediaType); err != nil {
				return fmt.Errorf("invalid --media-type: %w", err)
			}
			opts.RawReference = args[0]
			opts.fileRef = args[1]
			if opts.chunkSize != 0 && opts.fileRef != "-" {
				return errors.New(`--chunk-size requires "-" as the file argument`)
			}
			if opts.fileRef == "-" {
				if err := option.CheckStdinConflict(cmd.Flags()); err != nil {
					return err
				}
			}
			if err := option.Parse(cmd, &opts); err != nil {
				return err
			}
			if opts.chunkSize != 0 && opts.Type == option.TargetTypeOCILayout {
				return errors.New("--chunk-size cannot be used with an OCI image layout")
			}
			opts.ParseLayoutPathBlobReference()
			opts.DisableTTY(opts.Debug, false)
			return nil
		},
		RunE: func(cmd *cobra.Command, _ []string) error {
			opts.Printer.Verbose = opts.Verbose && !opts.OutputDescriptor
			return pushBlob(cmd, &opts)
		},
	}

	cmd.Flags().Int64VarP(&opts.size, "size", "", -1, "provide the blob size; optional for stdin, where it is computed while uploading")
	cmd.Flags().Var(&opts.chunkSize, "chunk-size", `size of each upload chunk for content read from stdin ("-"), for example 64MiB (default 8MiB); raise it for a registry that requires larger chunks, which can use up to about four times this much memory; applies only to a registry`)
	cmd.Flags().StringVarP(&opts.mediaType, "media-type", "", ocispec.MediaTypeImageLayer, "specify the returned media type in the descriptor if --descriptor is used")
	option.ApplyFlags(&opts, cmd.Flags())
	return oerrors.Command(cmd, &opts.Target)
}

func pushBlob(cmd *cobra.Command, opts *pushBlobOptions) (err error) {
	ctx, logger := command.GetLogger(cmd, &opts.Common)
	opts.ChunkSize = int64(opts.chunkSize)

	target, err := opts.NewTarget(opts.Common, logger)
	if err != nil {
		return err
	}

	// prepare blob content
	desc, rc, err := file.PrepareBlobContent(opts.fileRef, opts.mediaType, opts.Reference, opts.size)
	if err != nil {
		return err
	}
	defer func() { _ = rc.Close() }()

	var metadataHandler metadata.BlobPushHandler
	if isStreamed(desc) {
		var exists bool
		if desc, exists, err = pushStreamed(ctx, target, desc, rc); err != nil {
			return err
		}
		if metadataHandler, err = reportStreamed(opts.Printer, opts.OutputDescriptor, opts.Pretty.Pretty, desc, exists); err != nil {
			return err
		}
	} else {
		var statusHandler status.BlobPushHandler
		statusHandler, metadataHandler = display.NewBlobPushHandler(opts.Printer, opts.OutputDescriptor, opts.Pretty.Pretty, desc, opts.TTY)
		if err := doPush(ctx, statusHandler, target, desc, rc); err != nil {
			return err
		}
	}

	if err := metadataHandler.OnBlobPushed(&opts.Target); err != nil {
		return err
	}
	return metadataHandler.Render()
}

func doPush(ctx context.Context, statusHandler status.BlobPushHandler, t oras.GraphTarget, desc ocispec.Descriptor, r io.Reader) (err error) {
	gt, stopTrack, err := statusHandler.TrackTarget(t)
	if err != nil {
		return err
	}
	defer func() {
		stopErr := stopTrack()
		if err == nil {
			err = stopErr
		}
	}()
	// t, not gt: the tracking wrapper hides the repository's stores.
	exists, err := destinationHas(ctx, t, desc)
	if err != nil {
		return err
	}
	if exists {
		return statusHandler.OnBlobExists()
	}
	if err := statusHandler.OnBlobUploading(); err != nil {
		return err
	}
	if err := gt.Push(ctx, desc, r); err != nil {
		return err
	}
	return statusHandler.OnBlobUploaded()
}

// destinationHas reports whether desc is where a push to t would store it.
func destinationHas(ctx context.Context, t oras.GraphTarget, desc ocispec.Descriptor) (bool, error) {
	if repo, ok := t.(remoteStores); ok {
		return destinationStore(repo, desc.MediaType).Exists(ctx, desc)
	}
	return t.Exists(ctx, desc)
}

// remoteStores is implemented by remote repositories.
type remoteStores interface {
	Blobs() registry.BlobStore
	Manifests() registry.ManifestStore
}

// destinationStore returns the store of repo that a push of mediaType writes to.
// Unlike repo itself, it does not read from the mirrors, which a push does not
// write to. It must route media types the same way Repository.Push does.
func destinationStore(repo remoteStores, mediaType string) registry.BlobStore {
	if contentutil.IsManifestMediaType(mediaType) {
		return repo.Manifests()
	}
	return repo.Blobs()
}

// isStreamed reports whether the blob is pushed without a known size or digest,
// which is allowed for stdin only.
func isStreamed(desc ocispec.Descriptor) bool {
	return desc.Size < 0 || desc.Digest == ""
}

// reportStreamed prints the status of a streamed push once the descriptor is
// known, as plain text. A streamed push is not tracked with a progress bar.
func reportStreamed(printer *output.Printer, outputDescriptor, pretty bool, desc ocispec.Descriptor, exists bool) (metadata.BlobPushHandler, error) {
	statusHandler, metadataHandler := display.NewBlobPushHandler(printer, outputDescriptor, pretty, desc, nil)
	if exists {
		return metadataHandler, statusHandler.OnBlobExists()
	}
	return metadataHandler, statusHandler.OnBlobUploaded()
}

// pushStreamed pushes a blob of unknown size or digest from r. When the digest
// is known and a remote repository already has the blob, nothing is read and
// the existing blob is reported, as for a push with a known size. A manifest is
// left to the push, which checks for it under the policy for writes: resolving
// it here would require a signature that a new manifest cannot have yet.
func pushStreamed(ctx context.Context, t oras.GraphTarget, expected ocispec.Descriptor, r io.Reader) (ocispec.Descriptor, bool, error) {
	if repo, ok := t.(remoteStores); ok && expected.Digest != "" && !contentutil.IsManifestMediaType(expected.MediaType) {
		existing, err := repo.Blobs().Resolve(ctx, expected.Digest.String())
		switch {
		case err == nil:
			expected.Size = existing.Size
			return expected, true, nil
		case !errors.Is(err, errdef.ErrNotFound):
			return ocispec.Descriptor{}, false, err
		}
	}
	return doUnsafePush(ctx, t, expected, r)
}

// errUnsafePushUnsupported is returned when content of unknown size or digest
// is pushed to a target that cannot compute them.
var errUnsafePushUnsupported = errors.New("destination does not support streamed uploads from stdin")

// doUnsafePush pushes content whose size or digest is not known in advance and
// returns the descriptor computed by the target, and whether the blob already
// existed. A supplied size or digest is verified.
func doUnsafePush(ctx context.Context, t oras.GraphTarget, expected ocispec.Descriptor, r io.Reader) (ocispec.Descriptor, bool, error) {
	pusher, ok := t.(content.UnsafePusher)
	if !ok {
		return ocispec.Descriptor{}, false, &oerrors.Error{
			Err:            errUnsafePushUnsupported,
			Recommendation: "provide the blob size with `--size` and its digest in the reference",
		}
	}
	desc, err := pusher.UnsafePush(ctx, expected, r)
	var urlErr *url.Error
	var responseErr *errcode.ErrorResponse
	registryErr := errors.As(err, &urlErr) || errors.As(err, &responseErr)
	switch {
	case err == nil:
		return desc, false, nil
	case errors.Is(err, errdef.ErrAlreadyExists):
		return desc, true, nil
	case errors.Is(err, errdef.ErrSizeExceedsLimit):
		return ocispec.Descriptor{}, false, &oerrors.Error{
			Err:            err,
			Recommendation: "streamed uploads from stdin are limited to 4 GiB; provide the blob size with `--size` and its digest in the reference, or push from a file",
		}
	case !registryErr && errors.Is(err, content.ErrMismatchedDigest):
		return ocispec.Descriptor{}, false, fmt.Errorf("content read from stdin does not match the digest %s: %w", expected.Digest, content.ErrMismatchedDigest)
	case !registryErr && expected.Size >= 0 && (errors.Is(err, io.ErrUnexpectedEOF) || errors.Is(err, content.ErrTrailingData)):
		// A registry response cut short also wraps io.ErrUnexpectedEOF, so
		// this is only about the content with a supplied size.
		sentinel := io.ErrUnexpectedEOF
		if errors.Is(err, content.ErrTrailingData) {
			sentinel = content.ErrTrailingData
		}
		return ocispec.Descriptor{}, false, fmt.Errorf("content read from stdin does not match the size %d: %w", expected.Size, sentinel)
	default:
		recommendation, ok := option.ChunkSizeRecommendation(err)
		if !ok {
			recommendation = "if the destination registry does not support chunked uploads, provide the blob size with `--size` and its digest in the reference, or push from a file"
		}
		return ocispec.Descriptor{}, false, &oerrors.Error{
			Err:            fmt.Errorf("failed to stream stdin to destination: %w", err),
			Recommendation: recommendation,
		}
	}
}
