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
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"slices"
	"strings"

	ocispec "github.com/opencontainers/image-spec/specs-go/v1"
	"github.com/oras-project/oras-go/v3"
	"github.com/oras-project/oras-go/v3/content"
	"github.com/oras-project/oras-go/v3/content/file"
	"github.com/oras-project/oras-go/v3/content/memory"
	"github.com/oras-project/oras-go/v3/errdef"
	"github.com/oras-project/oras-go/v3/registry/remote"
	"github.com/oras-project/oras-go/v3/registry/remote/auth"
	"github.com/spf13/cobra"
	"oras.land/oras/cmd/oras/internal/argument"
	"oras.land/oras/cmd/oras/internal/command"
	"oras.land/oras/cmd/oras/internal/display"
	"oras.land/oras/cmd/oras/internal/display/metadata"
	"oras.land/oras/cmd/oras/internal/display/status"
	"oras.land/oras/cmd/oras/internal/display/status/track"
	oerrors "oras.land/oras/cmd/oras/internal/errors"
	"oras.land/oras/cmd/oras/internal/fileref"
	"oras.land/oras/cmd/oras/internal/option"
	"oras.land/oras/internal/contentutil"
	"oras.land/oras/internal/dir"
	"oras.land/oras/internal/listener"
	"oras.land/oras/internal/manifestutil"
	"oras.land/oras/internal/registryutil"
)

type pushOptions struct {
	option.Common
	option.Packer
	option.ArtifactPlatform
	option.ImageSpec
	option.Target
	option.Format
	option.Terminal
	option.Concurrency
	option.Recursive
	option.DeprecatedVerbose

	extraRefs         []string
	manifestConfigRef string
	artifactType      string
	force             bool
	stdinName         string
	stdinMediaType    string
	chunkSize         option.ByteSize
	hasStdin          bool
	stdin             io.Reader
	// The following report whether the flag was given, for Validate.
	hasStdinName           bool
	hasStdinMediaType      bool
	hasMaxBlobsPerManifest bool
	// titledConfig is set by runPush when the config has a title annotation.
	titledConfig *titledConfig
}

func pushCmd() *cobra.Command {
	var opts pushOptions
	cmd := &cobra.Command{
		Use:   "push [flags] <name>[:<tag>[,<tag>][...]] <file>[:<type>] [...]",
		Short: "Push files to a registry or an OCI image layout",
		Long:  `Push files to a registry or an OCI image layout`,
		Example: `  # Push file "hi.txt" with media type "application/vnd.oci.image.layer.v1.tar" (default)
  oras push localhost:5000/hello:v1 hi.txt

  # Push file "hi.txt" and export the pushed manifest to a specified path
  oras push --export-manifest manifest.json localhost:5000/hello:v1 hi.txt

  # Push file "hi.txt" with the custom media type "application/vnd.me.hi"
  oras push localhost:5000/hello:v1 hi.txt:application/vnd.me.hi

  # Push multiple files with different media types
  oras push localhost:5000/hello:v1 hi.txt:application/vnd.me.hi bye.txt:application/vnd.me.bye

  # Push file with colon in name "hi:txt" with the default media type
  oras push localhost:5000/hello:v1 hi:txt:

  # Push file "hi.txt" with artifact type "application/vnd.example+type"
  oras push --artifact-type application/vnd.example+type localhost:5000/hello:v1 hi.txt

  # Push file "hi.txt" with config type "application/vnd.me.config"
  oras push --image-spec v1.0 --artifact-type application/vnd.me.config localhost:5000/hello:v1 hi.txt

  # Push file "hi.txt" with the custom manifest config "config.json" of the custom media type "application/vnd.me.config"
  oras push --config config.json:application/vnd.me.config localhost:5000/hello:v1 hi.txt

  # [Experimental] Push file "hi.txt" and format output in JSON
  oras push localhost:5000/hello:v1 hi.txt --format json

  # [Experimental] Push file "hi.txt" and format output with Go template
  oras push localhost:5000/hello:v1 hi.txt --format go-template="{{.digest}}"

  # Push file to the insecure registry
  oras push --insecure localhost:5000/hello:v1 hi.txt

  # Push file to the HTTP registry
  oras push --plain-http localhost:5000/hello:v1 hi.txt

  # Push repository with manifest annotations
  oras push --annotation "key=val" localhost:5000/hello:v1

  # Push repository with manifest annotation file
  oras push --annotation-file annotation.json localhost:5000/hello:v1

  # [Experimental] Push artifact to repository with platform
  oras push --artifact-platform linux/arm/v5 localhost:5000/hello:v1

  # Push file "hi.txt" with multiple tags
  oras push localhost:5000/hello:tag1,tag2,tag3 hi.txt

  # Push file "hi.txt" with multiple tags and concurrency level tuned
  oras push --concurrency 6 localhost:5000/hello:tag1,tag2,tag3 hi.txt

  # Push file "hi.txt" into an OCI image layout folder 'layout-dir' with tag 'test'
  oras push --oci-layout layout-dir:test hi.txt

  # Push file "hi.txt" into an OCI image layout folder 'layout-dir' with tag 'example.com:test'
  oras push example.com:test hi.txt --oci-layout-path layout-dir

  # Push file "hi.txt" reproducibly with SOURCE_DATE_EPOCH
  SOURCE_DATE_EPOCH=1700000000 oras push localhost:5000/hello:v1 hi.txt

  # [Experimental] Push a directory recursively with hierarchical manifests
  oras push --recursive localhost:5000/hello:v1 ./mydir

  # [Experimental] Push a directory recursively with custom max blobs per manifest
  oras push --recursive --max-blobs-per-manifest 500 localhost:5000/hello:v1 ./mydir

  # Push content streamed from stdin (up to 4 GiB) with name "data.json" and custom media type
  cat data.json | oras push localhost:5000/hello:v1 - --stdin-name data.json --stdin-media-type application/json

  # Push content streamed from stdin alongside local files
  tar -cz dir | oras push localhost:5000/hello:v1 - --stdin-name dir.tar.gz hi.txt`,
		Args: oerrors.CheckArgs(argument.AtLeast(1), "the destination for pushing"),
		PreRunE: func(cmd *cobra.Command, args []string) error {
			opts.RawReference, opts.extraRefs = opts.SplitTaggedReference(args[0])
			opts.FileRefs = args[1:]
			stdinCount := 0
			for _, ref := range opts.FileRefs {
				if ref == "-" {
					stdinCount++
				} else if strings.HasPrefix(ref, "-:") {
					return &oerrors.Error{
						Err:            fmt.Errorf("invalid stdin reference %q", ref),
						Recommendation: `use "-" with --stdin-media-type to set the media type for stdin`,
					}
				}
			}
			if stdinCount > 1 {
				return errors.New(`stdin ("-") can only be specified once`)
			}
			opts.hasStdin = stdinCount == 1
			if opts.hasStdin {
				if err := option.CheckStdinConflict(cmd.Flags()); err != nil {
					return err
				}
			}
			// For recursive push the argument is a root directory path, not a
			// file-as-artifact path. The directory path is never stored as an
			// annotation title, so the absolute-path check is irrelevant.
			if opts.Recursive.Recursive {
				opts.PathValidationDisabled = true
			}
			if err := option.Parse(cmd, &opts); err != nil {
				return err
			}
			if opts.chunkSize != 0 && opts.Target.Type == option.TargetTypeOCILayout {
				return errors.New("--chunk-size cannot be used with an OCI image layout")
			}
			if err := opts.ValidateOCILayoutReference(); err != nil {
				return err
			}
			var err error
			if opts.extraRefs, err = opts.ParseExtraTags(opts.extraRefs); err != nil {
				return err
			}
			opts.DisableTTY(opts.Debug, false)
			if opts.manifestConfigRef != "" && opts.artifactType == "" {
				if !cmd.Flags().Changed("image-spec") {
					// switch to v1.0 manifest since artifact type is suggested
					// by OCI v1.1 artifact guidance but is not presented
					// see https://github.com/opencontainers/image-spec/blob/e7f7c0ca69b21688c3cea7c87a04e4503e6099e2/manifest.md?plain=1#L170
					opts.Flag = option.ImageSpecV1_0
					opts.PackVersion = oras.PackManifestVersion1_0
				} else if opts.Flag == option.ImageSpecV1_1 {
					return &oerrors.Error{
						Err:            errors.New(`missing artifact type for OCI image-spec v1.1 artifacts`),
						Recommendation: "set an artifact type via `--artifact-type` or consider image spec v1.0",
					}
				}
			}
			configAndPlatform := []string{"config", "artifact-platform"}
			if err := oerrors.CheckMutuallyExclusiveFlags(cmd.Flags(), configAndPlatform...); err != nil {
				return err
			}

			if opts.PackVersion == oras.PackManifestVersion1_1 && opts.manifestConfigRef == "" && opts.artifactType == "" {
				opts.artifactType = oras.MediaTypeUnknownArtifact
			}
			opts.hasStdinName = cmd.Flags().Changed("stdin-name")
			opts.hasStdinMediaType = cmd.Flags().Changed("stdin-media-type")
			opts.hasMaxBlobsPerManifest = cmd.Flags().Changed("max-blobs-per-manifest")
			if opts.hasStdin {
				opts.completeStdinName()
			}
			return opts.Validate()
		},
		RunE: func(cmd *cobra.Command, _ []string) error {
			opts.Printer.Verbose = opts.Verbose
			if opts.Recursive.Recursive {
				return runPushRecursive(cmd, &opts)
			}
			return runPush(cmd, &opts)
		},
	}
	cmd.Flags().StringVarP(&opts.manifestConfigRef, "config", "", "", "`path` of image config file")
	cmd.Flags().StringVarP(&opts.artifactType, "artifact-type", "", "", "artifact type")
	cmd.Flags().BoolVarP(&opts.force, "force", "", false, "force a deep traversal of the destination graph before tagging the root; useful when the destination is partially populated (e.g. by a registry cache)")
	cmd.Flags().StringVar(&opts.stdinName, "stdin-name", "", `name (org.opencontainers.image.title) for content read from stdin ("-")`)
	cmd.Flags().Var(&opts.chunkSize, "chunk-size", `size of each upload chunk for content read from stdin ("-"), for example 64MiB (default 8MiB); raise it for a registry that requires larger chunks, which can use up to about four times this much memory; applies only to a registry`)
	cmd.Flags().StringVar(&opts.stdinMediaType, "stdin-media-type", "", `media type for content read from stdin ("-") (default "application/vnd.oci.image.layer.v1.tar")`)
	opts.SetTypes(option.FormatTypeText, option.FormatTypeJSON, option.FormatTypeGoTemplate)
	option.ApplyFlags(&opts, cmd.Flags())
	return oerrors.Command(cmd, &opts.Target)
}

// completeStdinName takes the name for stdin from the annotation file if
// --stdin-name is not set, and cleans it.
func (opts *pushOptions) completeStdinName() {
	if opts.stdinName == "" {
		opts.stdinName = opts.Annotations["-"][ocispec.AnnotationTitle]
	}
	if opts.stdinName != "" {
		opts.stdinName = cleanFileName(opts.stdinName)
	}
}

// Validate checks the parsed options. It does not change them.
func (opts *pushOptions) Validate() error {
	if opts.PackVersion == oras.PackManifestVersion1_0 && opts.manifestConfigRef != "" && opts.artifactType != "" {
		return errors.New("--artifact-type and --config cannot both be provided for 1.0 OCI image")
	}
	// This method hides the one of the embedded option.Recursive.
	if err := opts.Recursive.Validate(); err != nil {
		return err
	}
	if !opts.Recursive.Recursive && opts.hasMaxBlobsPerManifest {
		return errors.New("--max-blobs-per-manifest requires --recursive")
	}
	if err := opts.validateStdin(); err != nil {
		return err
	}
	if opts.Recursive.Recursive {
		return opts.validateRecursive()
	}
	return nil
}

// validateStdin checks the options for content read from stdin.
func (opts *pushOptions) validateStdin() error {
	if !opts.hasStdin {
		if opts.hasStdinName {
			return errors.New(`--stdin-name requires "-" as a file argument`)
		}
		if opts.hasStdinMediaType {
			return errors.New(`--stdin-media-type requires "-" as a file argument`)
		}
		if opts.chunkSize != 0 {
			return errors.New(`--chunk-size requires "-" as a file argument`)
		}
		return nil
	}

	if opts.Recursive.Recursive {
		return errors.New(`stdin ("-") cannot be used with --recursive`)
	}
	if opts.stdinName == "" {
		return &oerrors.Error{
			Err:            errors.New(`stdin input ("-") requires a name`),
			Recommendation: `specify a name via --stdin-name or set "org.opencontainers.image.title" for "-" in --annotation-file`,
		}
	}
	if !opts.PathValidationDisabled && option.IsAbsPath(opts.stdinName) {
		return fmt.Errorf("absolute file paths are insecure and not recommended. If it's intentional, use --disable-path-validation flag to skip this check: %s", opts.stdinName)
	}
	if !opts.PathValidationDisabled && option.IsParentPath(opts.stdinName) {
		return fmt.Errorf("%w: %s", option.ErrParentPathValidation, opts.stdinName)
	}
	for _, ref := range opts.FileRefs {
		if ref == "-" {
			continue
		}
		filename, _, err := fileref.Parse(ref, "")
		if err != nil {
			return err
		}
		name := cleanFileName(filename)
		fileAnnotations, _ := lookupFileAnnotations(opts.Annotations, filename)
		if title, ok := fileAnnotations[ocispec.AnnotationTitle]; ok {
			name = title
		}
		if sameTitlePath(name, opts.stdinName) {
			return fmt.Errorf("stdin name %q duplicates the name of file %q", opts.stdinName, ref)
		}
	}
	if opts.stdinMediaType != "" {
		if err := manifestutil.ValidateMediaType(opts.stdinMediaType); err != nil {
			return fmt.Errorf("invalid --stdin-media-type: %w", err)
		}
		if opts.chunkSize != 0 && contentutil.IsManifestMediaType(opts.stdinMediaType) {
			return errors.New("--chunk-size cannot be used with a manifest media type")
		}
	}
	return nil
}

// validateRecursive checks the restrictions of a recursive push.
func (opts *pushOptions) validateRecursive() error {
	if opts.manifestConfigRef != "" {
		return errors.New("--config cannot be used with --recursive")
	}
	if opts.Platform.Platform != nil {
		return errors.New("--artifact-platform cannot be used with --recursive")
	}
	if opts.Flag == option.ImageSpecV1_0 {
		return errors.New("--image-spec v1.0 cannot be used with --recursive: hierarchical manifests require OCI image-spec v1.1")
	}
	if opts.artifactType != "" {
		if err := manifestutil.ValidateMediaType(opts.artifactType); err != nil {
			return fmt.Errorf("invalid artifact type: %w", err)
		}
	}
	if len(opts.FileRefs) != 1 {
		return errors.New("--recursive requires exactly one directory argument")
	}
	// Verify the argument is a directory
	info, err := os.Stat(opts.FileRefs[0])
	if err != nil {
		return fmt.Errorf("cannot access %q: %w", opts.FileRefs[0], err)
	}
	if !info.IsDir() {
		return fmt.Errorf("%q is not a directory; --recursive requires a directory", opts.FileRefs[0])
	}
	return nil
}

func runPush(cmd *cobra.Command, opts *pushOptions) error {
	ctx, logger := command.GetLogger(cmd, &opts.Common)

	// prepare pack
	packOpts := oras.PackManifestOptions{
		ConfigAnnotations:   opts.Annotations[option.AnnotationConfig],
		ManifestAnnotations: opts.Annotations[option.AnnotationManifest],
	}
	store, err := file.New("")
	if err != nil {
		return err
	}
	defer func() { _ = store.Close() }()

	t, err := opts.ReproducibleTime()
	if err != nil {
		return err
	}
	if !t.IsZero() {
		store.TarModTime = &t
	}
	// make manifest reproducible
	opts.ApplyReproducible(&packOpts)

	memoryStore := memory.New()
	if opts.manifestConfigRef != "" {
		desc, titled, err := loadConfig(ctx, store, opts.manifestConfigRef, packOpts.ConfigAnnotations)
		if err != nil {
			return err
		}
		packOpts.ConfigDescriptor = &desc
		opts.titledConfig = titled
	} else if opts.Platform.Platform != nil {
		blob, err := json.Marshal(opts.Platform.Platform)
		if err != nil {
			return err
		}
		if opts.Flag == option.ImageSpecV1_0 && opts.artifactType != "" {
			return &oerrors.Error{
				Err:            errors.New(`artifact type cannot be customized for OCI image-spec v1.0 when platform is specified`),
				Recommendation: "consider using image spec v1.1 or remove --artifact-type",
			}
		}
		desc := content.NewDescriptorFromBytes(ocispec.MediaTypeImageConfig, blob)
		// Push to the memory store, which finds content by digest only, so
		// that a title annotation added below does not hide the config.
		err = memoryStore.Push(ctx, desc, bytes.NewReader(blob))
		if err != nil {
			return err
		}
		desc.Annotations = packOpts.ConfigAnnotations
		packOpts.ConfigDescriptor = &desc
		if title := packOpts.ConfigAnnotations[ocispec.AnnotationTitle]; title != "" {
			opts.titledConfig = &titledConfig{title: title, desc: desc}
		}
	} else if title := packOpts.ConfigAnnotations[ocispec.AnnotationTitle]; title != "" {
		// The generated config has no file path, but its title must still be reserved.
		opts.titledConfig = &titledConfig{title: title}
	}
	union := contentutil.MultiReadOnlyTarget(memoryStore, store)
	statusHandler, metadataHandler, err := display.NewPushHandler(opts.Printer, opts.Format, opts.TTY, union)
	if err != nil {
		return err
	}
	opts.stdin = cmd.InOrStdin()
	return doPushCommand(
		ctx, opts, packOpts, store, memoryStore, union,
		statusHandler, metadataHandler,
		func() (oras.GraphTarget, error) {
			return opts.NewTarget(opts.Common, logger)
		},
	)
}

func splitStdinFileRef(fileRefs []string) (regularRefs []string, stdinIdx int) {
	stdinIdx = -1
	regularRefs = make([]string, 0, len(fileRefs))
	for i, ref := range fileRefs {
		if ref == "-" {
			stdinIdx = i
			continue
		}
		regularRefs = append(regularRefs, ref)
	}
	return regularRefs, stdinIdx
}

func (opts *pushOptions) stdinDescriptor() ocispec.Descriptor {
	mediaType := opts.stdinMediaType
	if mediaType == "" {
		mediaType = ocispec.MediaTypeImageLayer
	}
	annotations := maps.Clone(opts.Annotations["-"])
	if annotations == nil {
		annotations = make(map[string]string, 1)
	}
	annotations[ocispec.AnnotationTitle] = opts.stdinName
	return ocispec.Descriptor{
		MediaType:   mediaType,
		Size:        -1,
		Annotations: annotations,
	}
}

// maxStdinManifestSize is the largest manifest read from stdin into memory,
// matching maxCheckManifestSize and the default metadata limit in oras-go.
const maxStdinManifestSize int64 = 4 * 1024 * 1024

func stageManifestStdin(
	ctx context.Context,
	stdin io.Reader,
	expected ocispec.Descriptor,
	memoryStore *memory.Store,
	statusHandler status.PushHandler,
) (ocispec.Descriptor, error) {
	if stdin == nil {
		return ocispec.Descriptor{}, errors.New("stdin reader is nil")
	}
	if err := statusHandler.OnFileLoading(expected.Annotations[ocispec.AnnotationTitle]); err != nil {
		return ocispec.Descriptor{}, err
	}
	// Limit in-memory buffering while staging the manifest so oras.Copy uploads
	// referenced content before pushing it and rejects incomplete manifests.
	originalLimit := memoryStore.MaxUnsafePushBytes
	memoryStore.MaxUnsafePushBytes = maxStdinManifestSize
	defer func() {
		memoryStore.MaxUnsafePushBytes = originalLimit
	}()
	desc, err := memoryStore.UnsafePush(ctx, expected, stdin)
	if err != nil {
		if errors.Is(err, errdef.ErrSizeExceedsLimit) {
			return ocispec.Descriptor{}, &oerrors.Error{
				Err:            err,
				Recommendation: fmt.Sprintf("manifests streamed from stdin are limited to %d MiB; write the input to a file and push that file instead", maxStdinManifestSize>>20),
			}
		}
		return ocispec.Descriptor{}, fmt.Errorf("failed to read manifest from stdin: %w", err)
	}
	return desc, nil
}

func pushStdin(
	ctx context.Context,
	stdin io.Reader,
	expected ocispec.Descriptor,
	dst oras.GraphTarget,
	statusHandler status.PushHandler,
) (ocispec.Descriptor, bool, error) {
	if stdin == nil {
		return ocispec.Descriptor{}, false, errors.New("stdin reader is nil")
	}

	unsafePusher, ok := dst.(content.UnsafePusher)
	if !ok {
		return ocispec.Descriptor{}, false, &oerrors.Error{
			Err:            errors.New("destination does not support streamed uploads from stdin"),
			Recommendation: "write the input to a temporary file and push that file instead",
		}
	}

	if err := statusHandler.OnFileLoading(expected.Annotations[ocispec.AnnotationTitle]); err != nil {
		return ocispec.Descriptor{}, false, err
	}

	desc, err := unsafePusher.UnsafePush(ctx, expected, stdin)
	if err != nil {
		if errors.Is(err, errdef.ErrAlreadyExists) {
			// The text progress manager only reports ongoing uploads. Report
			// existing stdin content now, even if the manifest is already present.
			if handler, ok := statusHandler.(*status.TextPushHandler); ok {
				if err := handler.OnCopySkipped(ctx, desc); err != nil {
					return ocispec.Descriptor{}, false, err
				}
				return desc, true, nil
			}
			if _, tracked := dst.(track.GraphTarget); tracked {
				// Tracked UnsafePush already rendered StateExists in place; call
				// PostCopy to mark desc committed so the manifest's PostCopy
				// won't emit a duplicate Skipped row, and return true to skip
				// OnCopySkipped's duplicate Exists report.
				if err := statusHandler.PostCopy(ctx, desc); err != nil {
					return ocispec.Descriptor{}, false, err
				}
				return desc, true, nil
			}
			return desc, false, nil
		}
		if errors.Is(err, errdef.ErrSizeExceedsLimit) {
			return ocispec.Descriptor{}, false, &oerrors.Error{
				Err:            err,
				Recommendation: "streamed uploads from stdin are limited to 4 GiB; write the input to a file and push that file instead",
			}
		}
		recommendation, ok := option.ChunkSizeRecommendation(err)
		if !ok {
			recommendation = "if the destination registry does not support chunked uploads, write the input to a temporary file and push that file instead"
		}
		return ocispec.Descriptor{}, false, &oerrors.Error{
			Err:            fmt.Errorf("failed to stream stdin to destination: %w", err),
			Recommendation: recommendation,
		}
	}

	if err := statusHandler.PostCopy(ctx, desc); err != nil {
		return ocispec.Descriptor{}, false, err
	}
	return desc, true, nil
}

// setChunkSize sets the upload chunk size of target, if size is positive and
// target is a remote repository, and returns a function that restores it.
func setChunkSize(target oras.GraphTarget, size int64) (restore func()) {
	repo, ok := target.(*remote.Repository)
	if !ok || size <= 0 {
		return func() {}
	}
	original := repo.MaxChunkSize
	repo.MaxChunkSize = size
	return func() { repo.MaxChunkSize = original }
}

func doPushCommand(
	ctx context.Context,
	opts *pushOptions,
	packOpts oras.PackManifestOptions,
	store *file.Store,
	memoryStore *memory.Store,
	union oras.ReadOnlyTarget,
	statusHandler status.PushHandler,
	metadataHandler metadata.PushHandler,
	newTarget func() (oras.GraphTarget, error),
) error {
	regularRefs, stdinIdx := splitStdinFileRef(opts.FileRefs)
	hasStdin := stdinIdx >= 0
	if hasStdin && opts.titledConfig != nil && sameTitlePath(opts.stdinName, opts.titledConfig.title) {
		return fmt.Errorf("layer %q has the same name as the %q title", opts.stdinName, option.AnnotationConfig)
	}

	var descs []ocispec.Descriptor
	if len(regularRefs) > 0 || !hasStdin {
		var err error
		descs, err = loadFiles(ctx, store, opts.Annotations, regularRefs, statusHandler, opts.titledConfig)
		if err != nil {
			return err
		}
	}
	if hasStdin {
		// Validate the stdin title before streaming anything to the destination.
		descs = slices.Insert(descs, stdinIdx, opts.stdinDescriptor())
	}
	if err := validateTitlePaths(slices.Values(descs), packOpts.ConfigDescriptor, packOpts.ConfigAnnotations); err != nil {
		return err
	}
	var stdinDesc ocispec.Descriptor
	var stdinUploaded bool
	var stdinStreamed bool
	if hasStdin {
		// Validate manifest metadata before consuming stdin or opening the destination.
		if _, err := oras.PackManifest(ctx, memory.New(), opts.PackVersion, opts.artifactType, packOpts); err != nil {
			return err
		}
		if contentutil.IsManifestMediaType(descs[stdinIdx].MediaType) {
			var err error
			stdinDesc, err = stageManifestStdin(ctx, opts.stdin, descs[stdinIdx], memoryStore, statusHandler)
			if err != nil {
				return err
			}
			descs[stdinIdx] = stdinDesc
		} else {
			stdinStreamed = true
		}
	}

	// prepare push
	originalDst, err := newTarget()
	if err != nil {
		return err
	}
	// Keep the unwrapped destination for scope hinting; WithScopeHint relies
	// on a concrete *remote.Repository type assertion.
	scopeHintDst := originalDst
	dst, stopTrack, err := statusHandler.TrackTarget(originalDst)
	if err != nil {
		return err
	}

	// add both pull and push scope hints for dst repository
	// to save potential push-scope token requests during push/copy
	ctx = registryutil.WithScopeHint(ctx, scopeHintDst, auth.ActionPull, auth.ActionPush)

	if stdinStreamed {
		// --chunk-size is only for the stream: a chunk is buffered in memory,
		// so the files keep the default upload of the client.
		restoreChunkSize := setChunkSize(scopeHintDst, int64(opts.chunkSize))
		stdinDesc, stdinUploaded, err = pushStdin(ctx, opts.stdin, descs[stdinIdx], dst, statusHandler)
		restoreChunkSize()
		if err != nil {
			_ = stopTrack()
			return err
		}
		descs[stdinIdx] = stdinDesc
	}

	packOpts.Layers = descs
	pack := func() (ocispec.Descriptor, error) {
		root, err := oras.PackManifest(ctx, memoryStore, opts.PackVersion, opts.artifactType, packOpts)
		if err != nil {
			return ocispec.Descriptor{}, err
		}
		if err = memoryStore.Tag(ctx, root, root.Digest.String()); err != nil {
			return ocispec.Descriptor{}, err
		}
		return root, nil
	}

	copyOptions := oras.DefaultCopyOptions
	copyOptions.Concurrency = opts.Concurrency.Concurrency
	copyOptions.TraverseExisting = opts.force
	isStdinLayer := func(desc ocispec.Descriptor) bool {
		return stdinStreamed && desc.Digest == stdinDesc.Digest && desc.Annotations[ocispec.AnnotationTitle] == stdinDesc.Annotations[ocispec.AnnotationTitle]
	}
	copyOptions.OnCopySkipped = func(ctx context.Context, desc ocispec.Descriptor) error {
		if stdinUploaded && isStdinLayer(desc) {
			return nil
		}
		return statusHandler.OnCopySkipped(ctx, desc)
	}
	copyOptions.PreCopy = func(ctx context.Context, desc ocispec.Descriptor) error {
		if isStdinLayer(desc) {
			return oras.SkipNode
		}
		return statusHandler.PreCopy(ctx, desc)
	}
	copyOptions.PostCopy = statusHandler.PostCopy
	copyWithScopeHint := func(root ocispec.Descriptor) error {
		if tag := opts.Reference; tag == "" {
			err = oras.CopyGraph(ctx, union, dst, root, copyOptions.CopyGraphOptions)
		} else {
			_, err = oras.Copy(ctx, union, root.Digest.String(), dst, tag, copyOptions)
		}
		return oerrors.UnwrapCopyError(err) // we don't need the CopyError information so we unwrap it here
	}

	// Push
	root, err := doPush(stopTrack, pack, copyWithScopeHint)
	if err != nil {
		return err
	}
	if err = metadataHandler.OnCopied(&opts.Target, root); err != nil {
		return err
	}

	if len(opts.extraRefs) != 0 {
		contentBytes, err := content.FetchAll(ctx, memoryStore, root)
		if err != nil {
			return err
		}
		tagBytesNOpts := oras.DefaultTagBytesNOptions
		tagBytesNOpts.Concurrency = opts.Concurrency.Concurrency
		dst := listener.NewTaggedListener(opts.ExtraTagTarget(originalDst), opts.OnExtraTagged(metadataHandler.OnTagged))
		if _, err = oras.TagBytesN(ctx, dst, root.MediaType, contentBytes, opts.extraRefs, tagBytesNOpts); err != nil {
			return err
		}
	}

	if err = metadataHandler.Render(); err != nil {
		return err
	}

	// Export manifest
	return opts.ExportManifest(ctx, memoryStore, root)
}

type packFunc func() (ocispec.Descriptor, error)
type copyFunc func(desc ocispec.Descriptor) error

// doPush packs the manifest and copies it with its content to the destination.
// It calls stopTrack before it returns.
func doPush(stopTrack status.StopTrackTargetFunc, pack packFunc, copyFunc copyFunc) (ocispec.Descriptor, error) {
	defer func() {
		_ = stopTrack()
	}()
	root, err := pack()
	if err != nil {
		return ocispec.Descriptor{}, err
	}
	if err = copyFunc(root); err != nil {
		return ocispec.Descriptor{}, err
	}
	return root, nil
}

// runPushRecursive handles recursive directory push with hierarchical manifests.
func runPushRecursive(cmd *cobra.Command, opts *pushOptions) error {
	ctx, logger := command.GetLogger(cmd, &opts.Common)
	dirPath := opts.FileRefs[0]

	// Reject an invalid SOURCE_DATE_EPOCH like the ordinary push path does;
	// ApplyReproducible below ignores it.
	if _, err := opts.ReproducibleTime(); err != nil {
		return err
	}

	// Walk the directory tree
	walkOpts := dir.WalkOptions{
		FollowSymlinks: opts.FollowSymlinks,
		IncludeEmpty:   opts.PreserveEmptyDirs,
		OnSkip: func(path string) {
			logger.Warn(fmt.Sprintf("skipped symbolic link %q; use --follow-symlinks to follow symbolic links", path))
		},
	}
	rootNode, err := dir.Walk(dirPath, walkOpts)
	if err != nil {
		return fmt.Errorf("failed to walk directory %q: %w", dirPath, err)
	}

	fileCount := rootNode.FileCount()
	if fileCount == 0 && !opts.PreserveEmptyDirs {
		return errors.New("directory is empty; nothing to push")
	}

	// Create file store
	store, err := file.New("")
	if err != nil {
		return err
	}
	defer func() { _ = store.Close() }()

	memoryStore := memory.New()
	union := contentutil.MultiReadOnlyTarget(memoryStore, store)

	statusHandler, metadataHandler, err := display.NewPushHandler(opts.Printer, opts.Format, opts.TTY, union)
	if err != nil {
		return err
	}

	// Load all files and get their descriptors
	allFiles := dir.FlattenFiles(rootNode)
	fileDescs := make(map[string]ocispec.Descriptor)

	for _, fileNode := range allFiles {
		// Resolve the annotated name before registering the file, like
		// loadFiles does: the store must know the file by the name used in
		// the descriptor, or copying fails with "not found".
		name := fileNode.Path
		annotations, _ := lookupFileAnnotations(opts.Annotations, fileNode.Path)
		if title, ok := annotations[ocispec.AnnotationTitle]; ok {
			name = title
		}
		// Each recursive manifest uses the generated config title. Reject a
		// layer with that title before it can collide during pull.
		if title := opts.Annotations[option.AnnotationConfig][ocispec.AnnotationTitle]; title != "" && sameTitlePath(name, title) {
			return fmt.Errorf("layer %q has the same name as the %q title", name, option.AnnotationConfig)
		}

		if err := statusHandler.OnFileLoading(name); err != nil {
			return err
		}
		desc, err := addFile(ctx, store, name, "application/octet-stream", fileNode.AbsPath)
		if err != nil {
			return fmt.Errorf("failed to add file %q: %w", fileNode.Path, err)
		}

		// Apply annotations if any
		if len(annotations) > 0 {
			if desc.Annotations == nil {
				desc.Annotations = make(map[string]string)
			}
			maps.Copy(desc.Annotations, annotations)
		}

		fileDescs[fileNode.Path] = desc
	}
	if err := validateTitlePaths(maps.Values(fileDescs), nil, opts.Annotations[option.AnnotationConfig]); err != nil {
		return err
	}

	// Build the manifest hierarchy. ApplyReproducible pins the created
	// annotation from SOURCE_DATE_EPOCH on every packed manifest, like the
	// ordinary push path; PackManifest would otherwise stamp the wall-clock
	// time and make recursive pushes non-reproducible.
	packOpts := oras.PackManifestOptions{
		ManifestAnnotations: opts.Annotations[option.AnnotationManifest],
	}
	opts.ApplyReproducible(&packOpts)
	builder := manifestutil.NewBuilder(memoryStore, manifestutil.BuilderOptions{
		MaxBlobsPerManifest: opts.MaxBlobsPerManifest,
		ArtifactType:        opts.artifactType,
		ManifestAnnotations: packOpts.ManifestAnnotations,
		ConfigAnnotations:   opts.Annotations[option.AnnotationConfig],
		PreserveEmptyDirs:   opts.PreserveEmptyDirs,
	})

	result, err := builder.BuildFromNode(ctx, rootNode, fileDescs)
	if err != nil {
		return fmt.Errorf("failed to build manifest hierarchy: %w", err)
	}

	// Tag the root in memory store so it can be resolved
	if err := memoryStore.Tag(ctx, result.Root, result.Root.Digest.String()); err != nil {
		return fmt.Errorf("failed to tag root: %w", err)
	}

	// Prepare destination
	originalDst, err := opts.NewTarget(opts.Common, logger)
	if err != nil {
		return err
	}
	// Keep the unwrapped destination for scope hinting; WithScopeHint relies
	// on a concrete *remote.Repository type assertion.
	scopeHintDst := originalDst
	dst, stopTrack, err := statusHandler.TrackTarget(originalDst)
	if err != nil {
		return err
	}

	// Copy options
	copyOptions := oras.DefaultCopyOptions
	copyOptions.Concurrency = opts.Concurrency.Concurrency
	copyOptions.TraverseExisting = opts.force
	status.ApplyTo(statusHandler, &copyOptions.CopyGraphOptions)

	// Add scope hints
	ctx = registryutil.WithScopeHint(ctx, scopeHintDst, auth.ActionPull, auth.ActionPush)

	// Copy the graph
	if tag := opts.Reference; tag == "" {
		err = oras.CopyGraph(ctx, union, dst, result.Root, copyOptions.CopyGraphOptions)
	} else {
		_, err = oras.Copy(ctx, union, result.Root.Digest.String(), dst, tag, copyOptions)
	}
	// Stop progress tracking before rendering any summary output.
	_ = stopTrack()
	if err != nil {
		return oerrors.UnwrapCopyError(err)
	}

	if err := metadataHandler.OnCopied(&opts.Target, result.Root); err != nil {
		return err
	}

	// Handle extra tags
	if len(opts.extraRefs) != 0 {
		contentBytes, err := content.FetchAll(ctx, memoryStore, result.Root)
		if err != nil {
			return err
		}
		tagBytesNOpts := oras.DefaultTagBytesNOptions
		tagBytesNOpts.Concurrency = opts.Concurrency.Concurrency
		tagDst := listener.NewTaggedListener(opts.ExtraTagTarget(originalDst), opts.OnExtraTagged(metadataHandler.OnTagged))
		if _, err = oras.TagBytesN(ctx, tagDst, result.Root.MediaType, contentBytes, opts.extraRefs, tagBytesNOpts); err != nil {
			return err
		}
	}

	if err := metadataHandler.Render(); err != nil {
		return err
	}

	// Print summary. Text format only: JSON and Go-template output must not
	// be followed by extra plain text.
	if opts.Format.Type == option.FormatTypeText.Name {
		opts.Printer.Println("Pushed", fileCount, "files in", result.ManifestCount, "manifest(s) and", result.IndexCount, "index(es)")
	}

	// Export manifest if requested
	return opts.ExportManifest(ctx, memoryStore, result.Root)
}
