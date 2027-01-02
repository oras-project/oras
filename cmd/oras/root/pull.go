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
	"maps"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/opencontainers/go-digest"
	ocispec "github.com/opencontainers/image-spec/specs-go/v1"
	"github.com/oras-project/oras-go/v3"
	"github.com/oras-project/oras-go/v3/content"
	"github.com/oras-project/oras-go/v3/content/file"
	"github.com/oras-project/oras-go/v3/errdef"
	"github.com/spf13/cobra"
	"oras.land/oras/cmd/oras/internal/argument"
	"oras.land/oras/cmd/oras/internal/command"
	"oras.land/oras/cmd/oras/internal/display"
	"oras.land/oras/cmd/oras/internal/display/metadata"
	"oras.land/oras/cmd/oras/internal/display/status"
	oerrors "oras.land/oras/cmd/oras/internal/errors"
	"oras.land/oras/cmd/oras/internal/fileref"
	"oras.land/oras/cmd/oras/internal/option"
	"oras.land/oras/internal/descriptor"
	"oras.land/oras/internal/graph"
)

type pullOptions struct {
	option.Cache
	option.Common
	option.Platform
	option.Target
	option.Format
	option.Terminal
	option.Concurrency
	option.DeprecatedVerbose

	keepOldFiles      bool
	includeSubject    bool
	pathTraversal     bool
	output            string
	archive           string
	manifestConfigRef string
	// maxUnpackSizeRaw is the --max-unpack-size flag. "0", the default, means no limit.
	maxUnpackSizeRaw string
	// maxUnpackSize is maxUnpackSizeRaw in bytes. Zero means no limit, and the
	// limit applies to each unpacked layer.
	maxUnpackSize int64
	// fileName and fileMediaTypes select the file that --output - streams.
	fileName       string
	fileMediaTypes []string
}

func pullCmd() *cobra.Command {
	var opts pullOptions
	cmd := &cobra.Command{
		Use:   "pull [flags] <name>{:<tag>|@<digest>}",
		Short: "Pull files from a registry or an OCI image layout",
		Long:  `Pull files from a registry or an OCI image layout`,
		Example: `  # Pull artifact files from a registry
  oras pull localhost:5000/hello:v1

  # Recursively pull all files from a registry, including subjects of hello:v1
  oras pull --include-subject localhost:5000/hello:v1

  # Pull files from an insecure registry
  oras pull --insecure localhost:5000/hello:v1

  # Pull files from the HTTP registry
  oras pull --plain-http localhost:5000/hello:v1

  # Pull files from a registry with local cache
  export ORAS_CACHE=~/.oras/cache
  oras pull localhost:5000/hello:v1

  # Pull files from a registry with certain platform
  oras pull --platform linux/arm/v5 localhost:5000/hello:v1

  # Pull all files with concurrency level tuned
  oras pull --concurrency 6 localhost:5000/hello:v1

  # Pull files, limiting each unpacked layer to 10 GiB
  oras pull --max-unpack-size 10GiB localhost:5000/hello:v1

  # Pull files into a ZIP archive
  oras pull localhost:5000/hello:v1 -o sources.zip --archive zip

  # [Experimental] Pull files and format output in JSON
  oras pull localhost:5000/hello:v1 --format json

  # [Experimental] Pull files and format output with Go template
  oras pull localhost:5000/hello:v1 --format go-template="{{.reference}}"

  # Pull artifact files from an OCI image layout folder 'layout-dir'
  oras pull --oci-layout layout-dir:v1

  # Pull artifact files from an OCI layout archive 'layout.tar'
  oras pull --oci-layout layout.tar:v1

  # Pull artifact files tagged 'example.com:v1' from an OCI image layout folder 'layout-dir'
  oras pull example.com:v1 --oci-layout-path layout-dir

  # Pull the only file of an artifact and write it to stdout. The content is
  # verified at its end, so check the exit status, for example with 'set -o pipefail'
  oras pull --output - localhost:5000/hello:v1 | tar -xz

  # Pull a file by its name and write it to stdout
  oras pull --output - --name hello.txt localhost:5000/hello:v1

  # Pull the only file of a layer media type and write it to stdout
  oras pull --output - --media-type application/vnd.oci.image.layer.v1.tar+gzip localhost:5000/hello:v1`,
		Args: oerrors.CheckArgs(argument.Exactly(1), "the artifact reference you want to pull"),
		PreRunE: func(cmd *cobra.Command, args []string) error {
			opts.RawReference = args[0]
			if cmd.Flags().Changed("archive") {
				if err := checkPullArchiveFlags(cmd.Flags(), &opts); err != nil {
					return err
				}
			}
			err := option.Parse(cmd, &opts)
			if err != nil {
				return err
			}
			if err := oerrors.CheckMutuallyExclusiveFlags(cmd.Flags(), "config-output", "config"); err != nil {
				return err
			}
			if opts.archive != "" {
				// Archives have no file store for the TTY tracker to wrap.
				opts.TTY = nil
			} else if err := checkPullStreamFlags(cmd.Flags(), &opts); err != nil {
				return err
			}
			opts.DisableTTY(opts.Debug, opts.output == pullStdout)
			size, err := parseByteSize(opts.maxUnpackSizeRaw)
			if err != nil {
				return fmt.Errorf("invalid --max-unpack-size: %w", err)
			}
			opts.maxUnpackSize = size
			return nil
		},
		RunE: func(cmd *cobra.Command, _ []string) error {
			if opts.output == pullStdout {
				return runPullStream(cmd, &opts)
			}
			opts.Printer.Verbose = opts.Verbose
			return runPull(cmd, &opts)
		},
	}

	cmd.Flags().BoolVarP(&opts.keepOldFiles, "keep-old-files", "k", false, "do not replace existing files when pulling, treat them as errors")
	cmd.Flags().BoolVarP(&opts.pathTraversal, "allow-path-traversal", "T", false, "allow storing files out of the output directory")
	cmd.Flags().StringVar(&opts.maxUnpackSizeRaw, "max-unpack-size", "0", "maximum size of each unpacked layer, as bytes or with a B, KiB, MiB, GiB, or TiB suffix (for example 10GiB); 0 means no limit")
	cmd.Flags().BoolVarP(&opts.includeSubject, "include-subject", "", false, "recursively pull the subject of artifacts")
	cmd.Flags().StringVarP(&opts.output, "output", "o", ".", "output directory, archive file with --archive, or - to write a single file to stdout")
	cmd.Flags().StringVar(&opts.archive, "archive", "", "write the pulled files to an archive specified by --output (supported format: zip)")
	cmd.Flags().StringVar(&opts.fileName, "name", "", "with --output -, select the file with this name")
	cmd.Flags().StringSliceVar(&opts.fileMediaTypes, "media-type", nil, "with --output -, select the file whose layer has one of these media types, repeatable or comma-separated")
	cmd.Flags().StringVar(&opts.manifestConfigRef, "config-output", "", "write the manifest config to this `path`, relative to the output directory or archive root")
	cmd.Flags().StringVar(&opts.manifestConfigRef, "config", "", "output manifest config file")
	_ = cmd.Flags().MarkDeprecated("config", "use --config-output instead")
	opts.SetTypes(option.FormatTypeText, option.FormatTypeJSON, option.FormatTypeGoTemplate)
	option.ApplyFlags(&opts, cmd.Flags())
	return oerrors.Command(cmd, &opts.Target)
}

type pullCleanup struct {
	mu      sync.Mutex
	root    string
	seen    map[string]struct{}
	created map[string]struct{}
}

func newPullCleanup(output string) (*pullCleanup, error) {
	root, err := filepath.Abs(output)
	if err != nil {
		return nil, err
	}
	return &pullCleanup{
		root:    root,
		seen:    make(map[string]struct{}),
		created: make(map[string]struct{}),
	}, nil
}

// track marks name for cleanup if it does not exist yet.
// It must be called before name is written.
func (c *pullCleanup) track(name string) {
	if !filepath.IsLocal(name) {
		// outside the output directory: not ours to remove
		return
	}
	path := filepath.Join(c.root, name)
	if path == c.root {
		return
	}

	c.mu.Lock()
	defer c.mu.Unlock()
	if _, ok := c.seen[path]; ok {
		return
	}
	c.seen[path] = struct{}{}
	outermost := ""
	for p := path; p != c.root && filepath.Dir(p) != p; p = filepath.Dir(p) {
		if _, err := os.Lstat(p); !errors.Is(err, os.ErrNotExist) {
			break
		}
		outermost = p
	}
	if outermost != "" {
		c.created[outermost] = struct{}{}
	}
}

// cleanup removes the paths that track recorded.
//
// The pulled content may have replaced a directory on a recorded path with a
// symlink after track ran, so a recorded path can now resolve to a file that
// the pull did not create. Removal therefore goes through an os.Root on the
// output directory, which never follows a symlink out of it, and skips a path
// whose parent directories include a symlink, which os.Root would otherwise
// follow inside the output directory.
func (c *pullCleanup) cleanup() error {
	c.mu.Lock()
	defer c.mu.Unlock()

	if len(c.created) == 0 {
		return nil
	}
	root, err := os.OpenRoot(c.root)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	defer root.Close()

	for path := range c.created {
		rel, relErr := filepath.Rel(c.root, path)
		if relErr != nil || !filepath.IsLocal(rel) {
			continue
		}
		if !realParents(root, rel) {
			continue
		}
		err = errors.Join(err, root.RemoveAll(rel))
	}
	return err
}

// realParents reports whether every parent directory of rel within root is a
// directory and not a symlink.
func realParents(root *os.Root, rel string) bool {
	for dir := filepath.Dir(rel); dir != "."; dir = filepath.Dir(dir) {
		fi, err := root.Lstat(dir)
		if err != nil || !fi.IsDir() {
			return false
		}
	}
	return true
}

// extractionSizeLimit reports whether err is the file store refusing an
// unpacked layer. Extraction wraps errdef.ErrSizeExceedsLimit as
// "failed to extract tar to <path>". Other pull paths return that sentinel
// for their own caps and must keep their own message.
func extractionSizeLimit(err error) bool {
	return errors.Is(err, errdef.ErrSizeExceedsLimit) && strings.Contains(err.Error(), "failed to extract tar")
}

func (opts *pullOptions) unpackError(err error) error {
	if !extractionSizeLimit(err) {
		return err
	}
	return &oerrors.Error{
		Err:            err,
		Recommendation: fmt.Sprintf("an unpacked layer exceeds --max-unpack-size of %s; the limit applies to each unpacked layer", opts.maxUnpackSizeRaw),
	}
}

func runPull(cmd *cobra.Command, opts *pullOptions) (pullError error) {
	ctx, logger := command.GetLogger(cmd, &opts.Common)
	statusHandler, metadataHandler, err := display.NewPullHandler(opts.Printer, opts.Format, opts.Path, opts.TTY)
	if err != nil {
		return err
	}
	// Copy Options
	copyOptions := oras.DefaultCopyOptions
	copyOptions.Concurrency = opts.Concurrency.Concurrency
	if opts.Platform.Platform != nil {
		copyOptions.WithTargetPlatform(opts.Platform.Platform)
	}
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
	if opts.archive != "" {
		return opts.unpackError(runPullArchive(ctx, src, opts, metadataHandler, statusHandler))
	}

	cleanup, err := newPullCleanup(opts.output)
	if err != nil {
		return err
	}

	dst, err := file.New(opts.output)
	if err != nil {
		return err
	}

	defer func() {
		if err := dst.Close(); pullError == nil {
			pullError = err
		}
	}()
	dst.AllowPathTraversalOnWrite = opts.pathTraversal
	dst.DisableOverwrite = opts.keepOldFiles
	dst.MaxUnpackSize = opts.maxUnpackSize

	desc, err := doPull(ctx, src, dst, copyOptions, metadataHandler, statusHandler, opts, cleanup)
	if err != nil {
		if cleanupErr := cleanup.cleanup(); cleanupErr != nil {
			logger.Warn(fmt.Sprintf("failed to remove partial output: %v", cleanupErr))
		}

		if errors.Is(err, file.ErrPathTraversalDisallowed) {
			// customize friendly message for path traversal error
			return &oerrors.Error{
				Err:            err,
				Recommendation: `Pulling files outside of working directory is insecure and blocked by default. If you trust the content producer, use --allow-path-traversal to bypass this check.`,
			}
		}
		return opts.unpackError(err)
	}
	metadataHandler.OnPulled(&opts.Target, desc)
	return metadataHandler.Render()
}

func doPull(ctx context.Context, src oras.ReadOnlyTarget, dst oras.GraphTarget, opts oras.CopyOptions, metadataHandler metadata.PullHandler, statusHandler status.PullHandler, po *pullOptions, cleanup *pullCleanup) (ocispec.Descriptor, error) {
	var configPath, configMediaType string
	var err error

	if po.manifestConfigRef != "" {
		configPath, configMediaType, err = fileref.Parse(po.manifestConfigRef, "")
		if err != nil {
			return ocispec.Descriptor{}, err
		}
	}
	dst, stopTrack, err := statusHandler.TrackTarget(dst)
	if err != nil {
		return ocispec.Descriptor{}, err
	}
	defer func() {
		_ = stopTrack()
	}()
	var printed sync.Map
	// A file may be named by multiple manifests or by both --config-output and a manifest.
	var reported sync.Map
	// The name supplied by --config-output may be absent from the manifest,
	// so report the config after the copy, if it was copied.
	var titledConfig atomic.Pointer[ocispec.Descriptor]
	var configCopied atomic.Bool
	firstNode := true
	var configManifest *ocispec.Descriptor
	opts.FindSuccessors = func(ctx context.Context, fetcher content.Fetcher, desc ocispec.Descriptor) ([]ocispec.Descriptor, error) {
		statusFetcher := content.FetcherFunc(func(ctx context.Context, target ocispec.Descriptor) (fetched io.ReadCloser, fetchErr error) {
			if _, ok := printed.LoadOrStore(descriptor.GenerateContentKey(target), true); ok {
				return fetcher.Fetch(ctx, target)
			}
			if err := statusHandler.OnNodeDownloading(target); err != nil {
				return nil, err
			}
			rc, err := fetcher.Fetch(ctx, target)
			if err != nil {
				return nil, err
			}
			defer func() {
				if fetchErr != nil {
					_ = rc.Close()
				}
			}()
			return rc, statusHandler.OnNodeProcessing(target)
		})

		nodes, subject, config, err := graph.Successors(ctx, statusFetcher, desc)
		if err != nil {
			return nil, err
		}
		if subject != nil && po.includeSubject {
			nodes = append(nodes, *subject)
		}
		// The root's successors are found before any child is scheduled. Select
		// the config here, in index order, using the copy's caching fetcher.
		if firstNode {
			firstNode = false
			if configPath != "" {
				var selected *ocispec.Descriptor
				configManifest, selected, err = findConfig(ctx, fetcher, []ocispec.Descriptor{desc}, configMediaType, po.includeSubject)
				if err != nil {
					return nil, err
				}
				if selected != nil {
					titled := namedPullConfig(*selected, configPath)
					// The copy skips the manifest if its content was already
					// written, so the config may only be written afterwards.
					cleanup.track(configPath)
					titledConfig.Store(&titled)
				}
			}
		}

		if configManifest != nil && content.Equal(desc, *configManifest) {
			config = titledConfig.Load()
		}
		ret, err := filterPullNodes(ctx, fetcher, nodes, config, metadataHandler, func(s ocispec.Descriptor) error {
			return notifyOnce(&printed, s, statusHandler.OnNodeSkipped)
		})
		if err != nil {
			return nil, err
		}
		for _, s := range ret {
			if name := s.Annotations[ocispec.AnnotationTitle]; name != "" {
				cleanup.track(name)
			}
		}
		return ret, nil
	}

	opts.PreCopy = func(_ context.Context, desc ocispec.Descriptor) error {
		return notifyOnce(&printed, desc, statusHandler.OnNodeDownloading)
	}
	reportFile := func(desc ocispec.Descriptor) error {
		name := desc.Annotations[ocispec.AnnotationTitle]
		// Names such as a.txt and ./a.txt are the same file, so compare paths.
		path := filepath.Clean(name)
		if !filepath.IsAbs(path) {
			path = filepath.Join(cleanup.root, path)
		}
		if _, loaded := reported.LoadOrStore(desc.Digest.String()+path, true); loaded {
			return nil
		}
		return metadataHandler.OnFilePulled(name, po.output, desc, po.Path)
	}
	opts.PostCopy = func(ctx context.Context, desc ocispec.Descriptor) error {
		if config := titledConfig.Load(); config != nil && content.Equal(desc, *config) && desc.Annotations[ocispec.AnnotationTitle] == configPath {
			configCopied.Store(true)
		}
		// restore named but deduplicated successor nodes
		successors, err := content.Successors(ctx, dst, desc)
		if err != nil {
			return err
		}
		for _, s := range successors {
			if _, ok := s.Annotations[ocispec.AnnotationTitle]; ok {
				if err = reportFile(s); err != nil {
					return err
				}

				if err = notifyOnce(&printed, s, statusHandler.OnNodeRestored); err != nil {
					return err
				}
			}
			// Restore directories recorded by recursive push. File writes
			// create their parent directories implicitly; this is what
			// restores empty directories.
			if dirPath, ok := s.Annotations[descriptor.AnnotationDirectoryPath]; ok {
				if err = restoreDirectory(po.output, dirPath, po.pathTraversal, cleanup); err != nil {
					return err
				}
			}
		}
		printed.Store(descriptor.GenerateContentKey(desc), true)
		return statusHandler.OnNodeDownloaded(desc)
	}

	// Copy
	desc, err := oras.Copy(ctx, src, po.Reference, dst, po.Reference, opts)
	if config := titledConfig.Load(); err == nil && config != nil {
		// Copy writes the same content once, so a named layer may have been
		// written instead of the config. The file store restores such a file
		// by its name in the manifest, but this name is given by --config-output.
		// Nothing is copied if the config has been written.
		if err = oras.CopyGraph(ctx, src, dst, *config, opts.CopyGraphOptions); err == nil && configCopied.Load() {
			err = reportFile(*config)
		}
	}
	return desc, oerrors.UnwrapCopyError(err) // we don't need the CopyError information so we unwrap it here
}

// filterPullNodes keeps named files and the nodes needed to reach them.
// Only unnamed leaf layers count towards the skipped-layer hint.
func filterPullNodes(ctx context.Context, fetcher content.Fetcher, nodes []ocispec.Descriptor, config *ocispec.Descriptor, metadataHandler metadata.PullHandler, onSkipped func(ocispec.Descriptor) error) ([]ocispec.Descriptor, error) {
	layerCount := len(nodes)
	if config != nil && (config.Size != ocispec.DescriptorEmptyJSON.Size || config.Digest != ocispec.DescriptorEmptyJSON.Digest || config.Annotations[ocispec.AnnotationTitle] != "") {
		nodes = append(nodes, *config)
	}
	var ret []ocispec.Descriptor
	for i, s := range nodes {
		if s.Annotations[ocispec.AnnotationTitle] != "" {
			ret = append(ret, s)
			continue
		}
		if content.Equal(s, ocispec.DescriptorEmptyJSON) {
			continue
		}
		children, err := content.Successors(ctx, fetcher, s)
		if err != nil {
			return nil, err
		}
		if len(children) != 0 {
			ret = append(ret, s)
			continue
		}
		// An unnamed config is not a skipped layer.
		if i < layerCount {
			if err := metadataHandler.OnLayerSkipped(s); err != nil {
				return nil, err
			}
		}
		if err := onSkipped(s); err != nil {
			return nil, err
		}
	}
	return ret, nil
}

func namedPullConfig(config ocispec.Descriptor, name string) ocispec.Descriptor {
	config.Annotations = maps.Clone(config.Annotations)
	if config.Annotations == nil {
		config.Annotations = make(map[string]string)
	}
	config.Annotations[ocispec.AnnotationTitle] = name
	return config
}

// The same bytes can be referenced as both a manifest and an opaque blob.
type pullNodeKey struct {
	mediaType string
	digest    digest.Digest
	size      int64
}

// findConfig returns the first config of the media type, if any, and its
// manifest. It visits the nodes depth first, and the subject of a node after
// its other successors if requested.
func findConfig(ctx context.Context, fetcher content.Fetcher, nodes []ocispec.Descriptor, mediaType string, includeSubject bool) (manifest, config *ocispec.Descriptor, err error) {
	seen := make(map[pullNodeKey]struct{})
	var find func([]ocispec.Descriptor) (manifest, config *ocispec.Descriptor, err error)
	find = func(nodes []ocispec.Descriptor) (*ocispec.Descriptor, *ocispec.Descriptor, error) {
		for _, node := range nodes {
			key := pullNodeKey{node.MediaType, node.Digest, node.Size}
			if _, ok := seen[key]; ok {
				continue
			}
			seen[key] = struct{}{}
			children, subject, config, err := graph.Successors(ctx, fetcher, node)
			if err != nil {
				return nil, nil, err
			}
			if config != nil && (mediaType == "" || config.MediaType == mediaType) {
				return &node, config, nil
			}
			if subject != nil && includeSubject {
				children = append(children, *subject)
			}
			if config != nil {
				// The copy also follows a config that is a manifest itself.
				children = append(children, *config)
			}
			if manifest, config, err := find(children); config != nil || err != nil {
				return manifest, config, err
			}
		}
		return nil, nil, nil
	}
	return find(nodes)
}

// restoreDirectory creates the directory recorded in a descriptor's directory
// path annotation under the output directory. The annotation value comes from
// remote content, so it is held to the same path-traversal policy as file
// names.
func restoreDirectory(output, dirPath string, allowPathTraversal bool, cleanup *pullCleanup) error {
	if dirPath == "" || dirPath == "." {
		// the root of the pushed directory is the output directory itself
		return nil
	}
	rel := filepath.Clean(filepath.FromSlash(dirPath))
	target := rel
	if !filepath.IsAbs(target) {
		target = filepath.Join(output, rel)
	}
	if !allowPathTraversal {
		if !filepath.IsLocal(rel) {
			return fmt.Errorf("%s: %w", dirPath, file.ErrPathTraversalDisallowed)
		}
		// The lexical check above does not resolve symlinks: os.MkdirAll
		// follows them, so an existing symlink component under the output
		// directory would redirect creation outside it. Re-check after
		// resolving symlinks, like the file store does for file writes.
		if err := checkDirectoryEscape(output, target); err != nil {
			return fmt.Errorf("%s: %w", dirPath, err)
		}
	}
	cleanup.track(rel)
	return os.MkdirAll(target, 0777)
}

// checkDirectoryEscape returns file.ErrPathTraversalDisallowed if resolving
// symlinks in target's existing ancestors causes it to escape base. It mirrors
// the symlink-aware containment check the file store applies to file writes.
func checkDirectoryEscape(base, target string) error {
	// Normalize both paths to absolute before resolving symlinks: with a
	// relative output directory, a safe absolute symlink target inside it
	// would otherwise be compared against a relative base and filepath.Rel
	// would report traversal.
	base, err := filepath.Abs(base)
	if err != nil {
		return err
	}
	target, err = filepath.Abs(target)
	if err != nil {
		return err
	}
	realBase, err := filepath.EvalSymlinks(base)
	if err != nil {
		if os.IsNotExist(err) {
			// base does not exist yet; no symlinks to follow
			return nil
		}
		return err
	}
	// resolve symlinks in the deepest existing ancestor of target and append
	// the non-existent components verbatim
	realTarget := target
	dir := target
	var suffix string
	for {
		resolved, err := filepath.EvalSymlinks(dir)
		if err == nil {
			realTarget = filepath.Join(resolved, suffix)
			break
		}
		if !os.IsNotExist(err) {
			return err
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			// reached the filesystem root
			break
		}
		suffix = filepath.Join(filepath.Base(dir), suffix)
		dir = parent
	}
	rel, err := filepath.Rel(realBase, realTarget)
	if err != nil {
		return file.ErrPathTraversalDisallowed
	}
	rel = filepath.ToSlash(rel)
	if rel == ".." || strings.HasPrefix(rel, "../") {
		return file.ErrPathTraversalDisallowed
	}
	return nil
}

func notifyOnce(notified *sync.Map, s ocispec.Descriptor, notify func(ocispec.Descriptor) error) error {
	if _, loaded := notified.LoadOrStore(descriptor.GenerateContentKey(s), true); !loaded {
		return notify(s)
	}
	return nil
}
