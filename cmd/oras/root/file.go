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
	"io/fs"
	"iter"
	"maps"
	"os"
	"path/filepath"
	"slices"

	ocispec "github.com/opencontainers/image-spec/specs-go/v1"
	"github.com/oras-project/oras-go/v3"
	"github.com/oras-project/oras-go/v3/content/file"
	"oras.land/oras/cmd/oras/internal/display/status"
	"oras.land/oras/cmd/oras/internal/fileref"
	"oras.land/oras/cmd/oras/internal/option"
	"oras.land/oras/internal/contentutil"
	"oras.land/oras/internal/descriptor"
)

// titledConfig is a config that has a title annotation.
type titledConfig struct {
	// title is the title annotation of the config.
	title string
	// path is the path of the config file. It is empty if the config is not
	// a file, such as a generated platform config.
	path string
	// desc is the descriptor of the config.
	desc ocispec.Descriptor
}

// loadConfig adds the config file given with --config to the file store and
// returns its descriptor with the given annotations. If the annotations have a
// title, it also returns the titled config to pass to loadFiles.
func loadConfig(ctx context.Context, store *file.Store, configRef string, annotations map[string]string) (ocispec.Descriptor, *titledConfig, error) {
	path, mediaType, err := fileref.Parse(configRef, oras.MediaTypeUnknownConfig)
	if err != nil {
		return ocispec.Descriptor{}, nil, err
	}
	if mediaType == "" {
		// "config.json:" names no media type: use the same default as
		// "config.json", instead of the layer media type that the file
		// store gives a file pushed without one.
		mediaType = oras.MediaTypeUnknownConfig
	}
	// Add the config under its title, if one is set, so that the file
	// store can find it by the name in the config descriptor.
	title := annotations[ocispec.AnnotationTitle]
	name := option.AnnotationConfig
	if title != "" {
		name = title
	}
	desc, err := addFile(ctx, store, name, mediaType, path)
	if err != nil {
		return ocispec.Descriptor{}, nil, err
	}
	desc.Annotations = annotations
	if title == "" {
		return desc, nil, nil
	}
	return desc, &titledConfig{title: title, path: path, desc: desc}, nil
}

// loadFiles adds the files to the file store and returns their descriptors.
// If config is not nil, a file with the same name as the config title is
// rejected, unless it is the config file itself: then the config descriptor
// is reused for the layer, since the file store already has the file under
// that name.
func loadFiles(ctx context.Context, store *file.Store, annotations map[string]map[string]string, fileRefs []string, displayStatus status.PushHandler, config *titledConfig) ([]ocispec.Descriptor, error) {
	var files []ocispec.Descriptor
	for _, fileRef := range fileRefs {
		filename, mediaType, err := fileref.Parse(fileRef, "")
		if err != nil {
			return nil, err
		}

		// get shortest absolute path as unique name
		name := cleanFileName(filename)

		fileAnnotations, hasAnnotations := lookupFileAnnotations(annotations, filename)
		if nameFromAnnotations, ok := fileAnnotations[ocispec.AnnotationTitle]; ok {
			name = nameFromAnnotations
		}

		err = displayStatus.OnFileLoading(name)
		if err != nil {
			return nil, err
		}
		var file ocispec.Descriptor
		if config != nil && sameTitlePath(name, config.title) {
			file, err = reuseConfigFile(config, name, mediaType, filename)
		} else {
			file, err = addFile(ctx, store, name, mediaType, filename)
		}
		if err != nil {
			return nil, err
		}
		if hasAnnotations {
			if file.Annotations == nil {
				file.Annotations = fileAnnotations
			} else {
				maps.Copy(file.Annotations, fileAnnotations)
			}
		}
		files = append(files, file)
	}
	if len(files) == 0 {
		if err := displayStatus.OnEmptyArtifact(); err != nil {
			return nil, err
		}
	}
	return files, nil
}

// cleanFileName returns the shortest form of a file path, with forward
// slashes for a relative path.
func cleanFileName(filename string) string {
	name := filepath.Clean(filename)
	if !filepath.IsAbs(name) {
		name = filepath.ToSlash(name)
	}
	return name
}

// sameTitlePath compares the destination paths used by the file store.
// Keep the original titles in descriptors even when their paths are aliases.
func sameTitlePath(a, b string) bool {
	return a != "" && b != "" && titlePath(a) == titlePath(b)
}

func titlePath(name string) string {
	path, err := filepath.Abs(name)
	if err != nil {
		return filepath.Clean(name)
	}
	return path
}

// validateTitlePaths checks the paths that pull will write. The file store
// checks exact names on Add, but only checks nested paths on extraction.
// Two unpacked directory layers may overlap.
func validateTitlePaths(layers iter.Seq[ocispec.Descriptor], config *ocispec.Descriptor, configAnnotations map[string]string) error {
	type entry struct {
		name   string
		unpack bool
	}
	paths := make(map[string]entry)
	add := func(desc ocispec.Descriptor) {
		name := desc.Annotations[ocispec.AnnotationTitle]
		// Pull skips foreign layers and doesn't write manifests as files.
		if name == "" || descriptor.IsForeignLayer(desc) || contentutil.IsManifestMediaType(desc.MediaType) {
			return
		}
		paths[titlePath(name)] = entry{name, descriptor.IsUnpacked(desc.Annotations)}
	}
	if config != nil {
		add(*config)
	} else {
		add(ocispec.Descriptor{Annotations: configAnnotations})
	}
	for layer := range layers {
		add(layer)
	}

	// Look up ancestors after collecting all titles so argument order
	// doesn't matter and we don't need to compare every pair of layers.
	for path, child := range paths {
		for {
			parent := filepath.Dir(path)
			if parent == path {
				break
			}
			if ancestor, ok := paths[parent]; ok && (!ancestor.unpack || !child.unpack) {
				return fmt.Errorf("%s: overlaps %s: %w", child.name, ancestor.name, file.ErrDuplicateName)
			}
			path = parent
		}
	}
	return nil
}

// lookupFileAnnotations returns the annotations given for a file in the
// annotation file. A key that is spelled exactly like the file argument wins,
// then a key that is spelled like the cleaned path. Otherwise a key that names
// the same path, such as "./a.txt" for "a.txt", is used.
func lookupFileAnnotations(annotations map[string]map[string]string, filename string) (map[string]string, bool) {
	if value, ok := annotations[filename]; ok {
		return value, true
	}
	name := cleanFileName(filename)
	switch name {
	case option.AnnotationConfig, option.AnnotationManifest, "-":
	default:
		if value, ok := annotations[name]; ok {
			return value, true
		}
	}
	keys := slices.Sorted(maps.Keys(annotations))
	for _, key := range keys {
		switch key {
		case option.AnnotationConfig, option.AnnotationManifest, "-":
			continue
		}
		if cleanFileName(key) == name {
			return annotations[key], true
		}
	}
	return nil, false
}

// reuseConfigFile returns a layer descriptor for a file that has the same
// name as the config title. It returns an error unless the file is the config
// file itself.
func reuseConfigFile(config *titledConfig, name string, mediaType string, filename string) (ocispec.Descriptor, error) {
	if config.path == "" || !sameFile(config.path, filename) {
		return ocispec.Descriptor{}, fmt.Errorf("layer %q has the same name as the %q title", name, option.AnnotationConfig)
	}
	if mediaType == "" {
		mediaType = ocispec.MediaTypeImageLayer
	}
	return ocispec.Descriptor{
		MediaType: mediaType,
		Digest:    config.desc.Digest,
		Size:      config.desc.Size,
		Annotations: map[string]string{
			ocispec.AnnotationTitle: name,
		},
	}, nil
}

// sameFile reports whether both paths refer to the same regular file.
func sameFile(path1, path2 string) bool {
	fi1, err := os.Stat(path1)
	if err != nil || !fi1.Mode().IsRegular() {
		return false
	}
	fi2, err := os.Stat(path2)
	if err != nil {
		return false
	}
	return os.SameFile(fi1, fi2)
}

func addFile(ctx context.Context, store *file.Store, name string, mediaType string, filename string) (ocispec.Descriptor, error) {
	file, err := store.Add(ctx, name, mediaType, filename)
	if err != nil {
		var pathErr *fs.PathError
		if errors.As(err, &pathErr) {
			err = pathErr
		}
		return ocispec.Descriptor{}, err
	}
	return file, nil
}
