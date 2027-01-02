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
	"io/fs"
	"maps"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"sync"

	ocispec "github.com/opencontainers/image-spec/specs-go/v1"
	"github.com/oras-project/oras-go/v3"
	"github.com/oras-project/oras-go/v3/content"
	"github.com/oras-project/oras-go/v3/content/file"
	"github.com/spf13/pflag"
	"oras.land/oras/cmd/oras/internal/display/metadata"
	"oras.land/oras/cmd/oras/internal/display/metadata/text"
	"oras.land/oras/cmd/oras/internal/display/status"
	oerrors "oras.land/oras/cmd/oras/internal/errors"
	"oras.land/oras/cmd/oras/internal/fileref"
	"oras.land/oras/cmd/oras/internal/option"
	"oras.land/oras/cmd/oras/internal/output"
	"oras.land/oras/internal/descriptor"
	"oras.land/oras/internal/graph"
)

func checkPullArchiveFlags(flags *pflag.FlagSet, opts *pullOptions) error {
	if opts.archive != "zip" {
		return fmt.Errorf("unsupported archive format %q, use --archive zip", opts.archive)
	}
	if !flags.Changed("output") || opts.output == "" {
		return errors.New("--output is required with --archive, specify a file with -o <file>")
	}
	if opts.output == pullStdout {
		return errors.New("--archive cannot be used with --output -, specify a file with -o <file>")
	}
	for _, name := range []string{"allow-path-traversal", "name", "media-type"} {
		if flags.Changed(name) {
			return fmt.Errorf("--archive cannot be used with --%s, remove --%s to write an archive", name, name)
		}
	}
	// Check the raw flag before format parsing can suggest a template.
	if opts.FormatFlag != option.FormatTypeText.Name {
		return errors.New("--archive only supports --format text")
	}

	parent := filepath.Dir(opts.output)
	dir, err := os.Stat(parent)
	if errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("output directory %q does not exist, create it or choose another output file: %w", parent, err)
	}
	if err != nil {
		return err
	}
	if !dir.IsDir() {
		return fmt.Errorf("%q is not a directory, choose another output file", parent)
	}
	info, err := os.Lstat(opts.output)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if info.Mode()&fs.ModeSymlink != 0 && !opts.keepOldFiles {
		info, err = os.Stat(opts.output)
		if err != nil {
			return fmt.Errorf("cannot resolve %q, choose another output file: %w", opts.output, err)
		}
	}
	if info.IsDir() {
		return fmt.Errorf("%q is a directory, specify an archive file with -o <file>", opts.output)
	}
	if opts.keepOldFiles {
		return fmt.Errorf("%q already exists, choose another output file or remove --keep-old-files: %w", opts.output, fs.ErrExist)
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("%q is not a regular file, specify an archive file with -o <file>", opts.output)
	}
	// Check write access without truncating the file. Rename alone would
	// allow replacing a read-only file in a writable directory.
	return checkWritableFile(opts.output)
}

func runPullArchive(ctx context.Context, src oras.ReadOnlyTarget, opts *pullOptions, metadataHandler metadata.PullHandler, statusHandler status.PullHandler) error {
	resolve := oras.DefaultResolveOptions
	resolve.TargetPlatform = opts.Platform.Platform
	root, err := oras.Resolve(ctx, src, opts.Reference, resolve)
	if err != nil {
		return err
	}
	items, err := collectPullArchive(ctx, src, root, opts, metadataHandler, statusHandler)
	if err != nil {
		return err
	}
	if len(items) == 0 {
		return &oerrors.Error{
			Err:            errors.New("no files with a title annotation to archive"),
			Recommendation: text.CopyAllLayersHint(&opts.Target),
		}
	}
	if err := output.WriteFileAtomic(ctx, opts.output, opts.keepOldFiles, func(w io.Writer) error {
		return writePullZIP(ctx, w, src, items, opts.maxUnpackSize, statusHandler)
	}); err != nil {
		return err
	}
	metadataHandler.OnPulled(&opts.Target, root)
	return metadataHandler.Render()
}

// An archiveItem is a named blob or a recorded directory (a trailing slash).
type archiveItem struct {
	name     string
	desc     ocispec.Descriptor
	unpack   bool
	checksum string
}

type archivePlan map[string]archiveItem

// collectPullArchive walks only metadata. Record each name on the incoming
// edge, even when another manifest has already led to the same content.
func collectPullArchive(ctx context.Context, src content.Fetcher, root ocispec.Descriptor, opts *pullOptions, metadataHandler metadata.PullHandler, statusHandler status.PullHandler) ([]archiveItem, error) {
	var configManifest *ocispec.Descriptor
	var titledConfig ocispec.Descriptor
	pending := []ocispec.Descriptor{root}
	if opts.manifestConfigRef != "" {
		name, mediaType, err := fileref.Parse(opts.manifestConfigRef, "")
		if err != nil {
			return nil, err
		}
		var config *ocispec.Descriptor
		configManifest, config, err = findConfig(ctx, src, pending, mediaType, opts.includeSubject)
		if err != nil {
			return nil, err
		}
		if config != nil {
			titledConfig = namedPullConfig(*config, filepath.ToSlash(name))
		}
	}

	visited := make(map[pullNodeKey]bool)
	items := make(archivePlan)
	var printed sync.Map
	onSkipped := func(desc ocispec.Descriptor) error {
		return notifyOnce(&printed, desc, statusHandler.OnNodeSkipped)
	}
	for len(pending) > 0 {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		node := pending[0]
		pending = pending[1:]
		if descriptor.IsForeignLayer(node) {
			continue
		}
		if !descriptor.IsManifest(node) && node.MediaType != graph.MediaTypeArtifactManifest {
			if err := items.addFile(node); err != nil {
				return nil, err
			}
			continue
		}

		key := pullNodeKey{node.MediaType, node.Digest, node.Size}
		if visited[key] {
			continue
		}
		visited[key] = true
		nodes, subject, config, err := graph.Successors(ctx, src, node)
		if err != nil {
			return nil, err
		}
		if subject != nil && opts.includeSubject {
			nodes = append(nodes, *subject)
		}
		if config != nil {
			if err := items.addDirectory(*config); err != nil {
				return nil, err
			}
			if configManifest != nil && content.Equal(node, *configManifest) {
				// The file store also restores the original title from the manifest.
				if config.Annotations[ocispec.AnnotationTitle] != "" {
					nodes = append(nodes, *config)
				}
				config = &titledConfig
			}
		}
		// Directory annotations survive even on otherwise skipped children.
		for _, child := range nodes {
			if err := items.addDirectory(child); err != nil {
				return nil, err
			}
		}
		nodes, err = filterPullNodes(ctx, src, nodes, config, metadataHandler, onSkipped)
		if err != nil {
			return nil, err
		}
		pending = append(pending, nodes...)
	}
	result := slices.Collect(maps.Values(items))
	slices.SortFunc(result, func(a, b archiveItem) int { return strings.Compare(a.name, b.name) })
	return result, nil
}

func (p archivePlan) addDirectory(desc ocispec.Descriptor) error {
	dir := desc.Annotations[descriptor.AnnotationDirectoryPath]
	if dir == "" {
		return nil
	}
	name, err := archiveName(dir, true)
	if err != nil {
		return err
	}
	if name != "." {
		p[name+"/"] = archiveItem{name: name + "/"}
	}
	return nil
}

func (p archivePlan) addFile(desc ocispec.Descriptor) error {
	if desc.Annotations[ocispec.AnnotationTitle] == "" {
		return nil
	}
	item, err := newArchiveItem(desc)
	if err != nil {
		return err
	}
	if prev, ok := p[item.name]; ok {
		if prev.desc.Digest != desc.Digest || prev.desc.Size != desc.Size || prev.unpack != item.unpack {
			return fmt.Errorf("conflicting archive entries for %q", item.name)
		}
		// Never discard an additional directory checksum.
		if item.checksum == "" {
			return nil
		}
		if prev.checksum != "" && prev.checksum != item.checksum {
			return fmt.Errorf("conflicting directory digests for %q", item.name)
		}
	}
	p[item.name] = item
	return nil
}

func newArchiveItem(desc ocispec.Descriptor) (archiveItem, error) {
	a := desc.Annotations
	unpack := a[file.AnnotationUnpack]
	legacy := a[file.AnnotationUnpackLegacy] //nolint:staticcheck // pre-v3 artifacts
	if unpack != "" && legacy != "" && (unpack == "true") != (legacy == "true") {
		return archiveItem{}, errors.New("conflicting directory unpack annotations")
	}
	dir := descriptor.IsUnpacked(a)
	name, err := archiveName(a[ocispec.AnnotationTitle], dir)
	if err != nil {
		return archiveItem{}, err
	}
	item := archiveItem{name: name, desc: desc, unpack: dir}
	if dir {
		item.checksum = a[file.AnnotationDigest]
		legacy := a[file.AnnotationDigestLegacy] //nolint:staticcheck // pre-v3 artifacts
		if item.checksum == "" {
			item.checksum = legacy
		} else if legacy != "" && item.checksum != legacy {
			return archiveItem{}, errors.New("conflicting directory digest annotations")
		}
	}
	return item, nil
}

// Use slash paths on every platform and check forbidden characters even in
// components removed by Clean. Only a directory can denote the archive root.
func archiveName(raw string, dir bool) (string, error) {
	name := path.Clean(raw)
	if raw == "" || !fs.ValidPath(name) || strings.ContainsAny(raw, "\\:\x00") || (!dir && (name == "." || strings.HasSuffix(raw, "/"))) {
		return "", fmt.Errorf("unsafe archive entry name %q", raw)
	}
	return name, nil
}
