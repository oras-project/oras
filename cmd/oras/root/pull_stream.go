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
	"io"
	"slices"
	"strings"

	ocispec "github.com/opencontainers/image-spec/specs-go/v1"
	"github.com/oras-project/oras-go/v3"
	"github.com/oras-project/oras-go/v3/content"
	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
	"oras.land/oras/cmd/oras/internal/command"
	"oras.land/oras/cmd/oras/internal/display/status/track"
	oerrors "oras.land/oras/cmd/oras/internal/errors"
	"oras.land/oras/cmd/oras/internal/option"
	"oras.land/oras/internal/descriptor"
	"oras.land/oras/internal/graph"
)

// pullStdout is the value of --output that streams a file to stdout.
const pullStdout = "-"

// checkPullStreamFlags checks the flags that depend on whether pull streams a
// file to stdout or writes files into a directory.
func checkPullStreamFlags(fs *pflag.FlagSet, opts *pullOptions) error {
	if opts.output != pullStdout {
		for _, name := range []string{"name", "media-type"} {
			if fs.Changed(name) {
				return oerrors.Usage(fmt.Errorf("`--%s` can only be used with `--output -`", name))
			}
		}
		return nil
	}
	for _, name := range []string{"keep-old-files", "allow-path-traversal", "max-unpack-size", "config", "include-subject"} {
		if fs.Changed(name) {
			return oerrors.Usage(fmt.Errorf("`--output -` cannot be used with `--%s` at the same time", name))
		}
	}
	if opts.Format.Type != option.FormatTypeText.Name {
		return oerrors.Usage(fmt.Errorf("`--output -` cannot be used with `--format %s` at the same time", opts.Format.Type))
	}
	if fs.Changed("name") && opts.fileName == "" {
		return oerrors.Usage(errors.New("`--name` cannot be empty"))
	}
	return nil
}

// runPullStream writes the content of one file of the artifact to stdout. Only
// that content goes to stdout, and nothing does if no single file is selected.
func runPullStream(cmd *cobra.Command, opts *pullOptions) error {
	ctx, logger := command.GetLogger(cmd, &opts.Common)
	target, err := opts.NewReadonlyTarget(ctx, opts.Common, logger)
	if err != nil {
		return err
	}
	if err := opts.EnsureReferenceNotEmpty(cmd, true); err != nil {
		return err
	}
	src, err := opts.CachedTarget(target)
	if err != nil {
		return err
	}
	resolveOptions := oras.DefaultResolveOptions
	resolveOptions.TargetPlatform = opts.Platform.Platform
	root, err := oras.Resolve(ctx, src, opts.Reference, resolveOptions)
	if err != nil {
		return err
	}
	files, err := findFiles(ctx, src, root)
	if err != nil {
		return err
	}
	file, err := selectFile(files, opts, descriptor.IsIndex(root))
	if err != nil {
		return err
	}
	if descriptor.IsUnpacked(file.Annotations) {
		_, _ = fmt.Fprintf(cmd.ErrOrStderr(), "%s is a directory, streaming it as a tar archive compressed with gzip\n", file.Annotations[ocispec.AnnotationTitle])
	}
	return streamFile(ctx, src, file, cmd.OutOrStdout(), opts)
}

func streamFile(ctx context.Context, src content.Fetcher, file ocispec.Descriptor, out io.Writer, opts *pullOptions) error {
	rc, err := src.Fetch(ctx, file)
	if err != nil {
		return err
	}
	defer func() { _ = rc.Close() }()
	return track.Download(out, rc, file, opts.TTY)
}

// findFiles returns the layers under root that pull writes as files into a
// directory: the named ones, without configs and subjects. A file shared by
// several manifests is returned once for each media type it has there.
func findFiles(ctx context.Context, fetcher content.Fetcher, root ocispec.Descriptor) ([]ocispec.Descriptor, error) {
	var files []ocispec.Descriptor
	seen := make(map[string]bool)
	pending := []ocispec.Descriptor{root}
	for len(pending) > 0 {
		node := pending[0]
		pending = pending[1:]
		successors, _, _, err := graph.Successors(ctx, fetcher, node)
		if err != nil {
			return nil, err
		}
		for _, s := range successors {
			key := descriptor.GenerateContentKey(s) + s.MediaType
			if seen[key] || descriptor.IsForeignLayer(s) {
				continue
			}
			seen[key] = true
			if descriptor.IsManifest(s) || s.MediaType == graph.MediaTypeArtifactManifest {
				pending = append(pending, s)
			} else if s.Annotations[ocispec.AnnotationTitle] != "" {
				files = append(files, s)
			}
		}
	}
	return files, nil
}

// selectFile returns the only file that --name and --media-type leave.
func selectFile(files []ocispec.Descriptor, opts *pullOptions, multiPlatform bool) (ocispec.Descriptor, error) {
	if len(files) == 0 {
		return ocispec.Descriptor{}, &oerrors.Error{
			Err:            fmt.Errorf("no file to write to stdout: %s has no layer with a file name in %q", opts.RawReference, ocispec.AnnotationTitle),
			Recommendation: "To get a layer without a file name, use `oras blob fetch --output -` with its digest",
		}
	}
	var selected []ocispec.Descriptor
	seen := make(map[string]bool)
	for _, f := range files {
		if opts.fileName != "" && f.Annotations[ocispec.AnnotationTitle] != opts.fileName {
			continue
		}
		if len(opts.fileMediaTypes) > 0 && !slices.Contains(opts.fileMediaTypes, f.MediaType) {
			continue
		}
		// the same file under another media type is not a second one
		if key := descriptor.GenerateContentKey(f); !seen[key] {
			seen[key] = true
			selected = append(selected, f)
		}
	}
	switch len(selected) {
	case 1:
		return selected[0], nil
	case 0:
		var filters []string
		if opts.fileName != "" {
			filters = append(filters, "`--name`")
		}
		if len(opts.fileMediaTypes) > 0 {
			filters = append(filters, "`--media-type`")
		}
		return ocispec.Descriptor{}, fmt.Errorf("no file to write to stdout: no file in %s matches %s, the files are:%s", opts.RawReference, strings.Join(filters, " and "), listFiles(files))
	default:
		platform := ""
		if multiPlatform {
			platform = ", `--platform`"
		}
		return ocispec.Descriptor{}, &oerrors.Error{
			Err:            fmt.Errorf("only one file can be written to stdout, but %s has %d:%s", opts.RawReference, len(selected), listFiles(selected)),
			Recommendation: fmt.Sprintf("Select one with `--name`, `--media-type`%s, or pull the files into a directory", platform),
		}
	}
}

func listFiles(files []ocispec.Descriptor) string {
	var sb strings.Builder
	for _, f := range files {
		_, _ = fmt.Fprintf(&sb, "\n  %s  %s  %s", f.Annotations[ocispec.AnnotationTitle], f.MediaType, f.Digest)
	}
	return sb.String()
}
