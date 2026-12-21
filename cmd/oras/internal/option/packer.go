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

package option

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	ocispec "github.com/opencontainers/image-spec/specs-go/v1"
	oras "github.com/oras-project/oras-go/v3"
	"github.com/oras-project/oras-go/v3/content"
	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
	oerrors "oras.land/oras/cmd/oras/internal/errors"
	"oras.land/oras/cmd/oras/internal/fileref"
	"oras.land/oras/internal/manifestutil"
)

// Pre-defined annotation keys for annotation file
const (
	AnnotationManifest = "$manifest"
	AnnotationConfig   = "$config"
)

var (
	errAnnotationConflict = errors.New("`--annotation` and `--annotation-file` cannot be both specified")
	errPathValidation     = errors.New("absolute file paths are insecure and not recommended. If it's intentional, use --disable-path-validation flag to skip this check")
	// ErrParentPathValidation is returned for a file path that leads outside
	// the current directory. oras pull refuses such a path by default.
	ErrParentPathValidation = errors.New("file paths outside the current directory are insecure and not recommended, and pulling them requires --allow-path-traversal. If it's intentional, use --disable-path-validation flag to skip this check")
)

// IsAbsPath is filepath.IsAbs plus Windows paths rooted at the current drive,
// such as `\a.txt`.
func IsAbsPath(path string) bool {
	return filepath.IsAbs(path) || (filepath.VolumeName(path) == "" && len(path) > 0 && os.IsPathSeparator(path[0]))
}

// IsParentPath reports whether a relative path leads outside the current
// directory, such as "../a.txt" or "dir/../../a.txt".
func IsParentPath(path string) bool {
	if IsAbsPath(path) {
		return false
	}
	cleaned := filepath.ToSlash(filepath.Clean(path))
	return cleaned == ".." || strings.HasPrefix(cleaned, "../")
}

// Packer option struct.
type Packer struct {
	Annotation

	ManifestExportPath     string
	PathValidationDisabled bool
	AnnotationFilePath     string

	FileRefs []string
}

// ApplyFlags applies flags to a command flag set.
func (opts *Packer) ApplyFlags(fs *pflag.FlagSet) {
	opts.Annotation.ApplyFlags(fs)

	fs.StringVarP(&opts.ManifestExportPath, "export-manifest", "", "", "`path` of the pushed manifest")
	fs.StringVarP(&opts.AnnotationFilePath, "annotation-file", "", "", "path of the annotation file")
	fs.BoolVarP(&opts.PathValidationDisabled, "disable-path-validation", "", false, "skip path validation")
}

// ReproducibleTime returns the timestamp to use for reproducible builds. It
// reads the SOURCE_DATE_EPOCH environment variable and falls back to the zero
// time (Time.IsZero) if it is not set. The returned time is always UTC.
func (opts *Packer) ReproducibleTime() (time.Time, error) {
	if v := os.Getenv("SOURCE_DATE_EPOCH"); v != "" {
		epoch, err := strconv.ParseInt(v, 10, 64)
		if err != nil {
			return time.Time{}, fmt.Errorf("invalid SOURCE_DATE_EPOCH %q: %w", v, err)
		}
		if epoch < 0 {
			return time.Time{}, fmt.Errorf("invalid SOURCE_DATE_EPOCH %q: must be a non-negative integer", v)
		}
		return time.Unix(epoch, 0).UTC(), nil
	}
	return time.Time{}, nil
}

// ApplyReproducible fixes the manifest annotations for reproducible builds.
// It only sets org.opencontainers.image.created when the user hasn't supplied
// one, and clones the map first so the caller's input is not mutated.
func (opts *Packer) ApplyReproducible(packOpts *oras.PackManifestOptions) {
	t, err := opts.ReproducibleTime()
	if err != nil || t.IsZero() {
		return
	}

	// Clone to avoid mutating the caller's map in place.
	annotations := maps.Clone(packOpts.ManifestAnnotations)
	if annotations == nil {
		annotations = map[string]string{}
	}
	if _, ok := annotations[ocispec.AnnotationCreated]; !ok {
		annotations[ocispec.AnnotationCreated] = t.Format(time.RFC3339)
	}
	packOpts.ManifestAnnotations = annotations
}

// ExportManifest saves the pushed manifest to a local file.
func (opts *Packer) ExportManifest(ctx context.Context, fetcher content.Fetcher, desc ocispec.Descriptor) error {
	if opts.ManifestExportPath == "" {
		return nil
	}
	manifestBytes, err := content.FetchAll(ctx, fetcher, desc)
	if err != nil {
		return err
	}
	return os.WriteFile(opts.ManifestExportPath, manifestBytes, 0666)
}

func (opts *Packer) Parse(cmd *cobra.Command) error {
	if !opts.PathValidationDisabled {
		var failedPaths, parentPaths []string
		for _, path := range opts.FileRefs {
			// Remove the type if specified in the path <file>[:<type>] format
			path, _, err := fileref.Parse(path, "")
			if err != nil {
				return err
			}
			if IsAbsPath(path) {
				failedPaths = append(failedPaths, path)
			} else if IsParentPath(path) {
				parentPaths = append(parentPaths, path)
			}
		}
		if len(failedPaths) > 0 {
			return fmt.Errorf("%w: %v", errPathValidation, strings.Join(failedPaths, ", "))
		}
		if len(parentPaths) > 0 {
			return fmt.Errorf("%w: %v", ErrParentPathValidation, strings.Join(parentPaths, ", "))
		}
	}
	for _, ref := range opts.FileRefs {
		// <file>[:<media type>]: the media type is written to the manifest
		// as the layer media type, so it must be valid.
		path, mediaType, err := fileref.Parse(ref, "")
		if err != nil {
			return err
		}
		if mediaType == "" {
			continue
		}
		if err := manifestutil.ValidateMediaType(mediaType); err != nil {
			return &oerrors.Error{
				Err:            fmt.Errorf("invalid media type of file %q: %w", path, err),
				Recommendation: `Use the form <file>[:<media type>] with a media type such as "application/vnd.example+json"`,
			}
		}
	}
	if err := opts.validateManifestExportPath(); err != nil {
		return err
	}
	return opts.parseAnnotations(cmd)
}

// validateManifestExportPath checks the --export-manifest path before anything
// is pushed, so that a path that cannot be written does not fail the command
// after the manifest has already been pushed and tagged.
func (opts *Packer) validateManifestExportPath() error {
	path := opts.ManifestExportPath
	if path == "" {
		return nil
	}
	info, err := os.Stat(path)
	if err == nil {
		if info.IsDir() {
			return fmt.Errorf("invalid --export-manifest %q: the path is a directory", path)
		}
		return nil
	}
	if !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("invalid --export-manifest %q: %w", path, err)
	}
	dir := filepath.Dir(path)
	info, err = os.Stat(dir)
	if err != nil {
		return fmt.Errorf("invalid --export-manifest %q: %w", path, err)
	}
	if !info.IsDir() {
		return fmt.Errorf("invalid --export-manifest %q: %q is not a directory", path, dir)
	}
	return nil
}

// parseAnnotations loads the manifest annotation map.
func (opts *Packer) parseAnnotations(cmd *cobra.Command) error {
	if opts.AnnotationFilePath != "" && len(opts.ManifestAnnotations) != 0 {
		return errAnnotationConflict
	}
	if opts.AnnotationFilePath != "" {
		if err := decodeJSON(opts.AnnotationFilePath, &opts.Annotations); err != nil {
			// A file that cannot be read, e.g. a mistyped path, is not a
			// malformed annotation file.
			var pathErr *fs.PathError
			if errors.As(err, &pathErr) {
				return fmt.Errorf("failed to read the annotation file: %w", pathErr)
			}
			if errors.Is(err, errDuplicateJSONKey) {
				return &oerrors.Error{
					Err:            fmt.Errorf("invalid annotation json file: failed to load annotations from %s: %w", opts.AnnotationFilePath, err),
					Recommendation: "Each key can appear only once in the same object. Merge the repeated entries into one",
				}
			}
			return &oerrors.Error{
				Err:            fmt.Errorf(`invalid annotation json file: failed to load annotations from %s`, opts.AnnotationFilePath),
				Recommendation: `The annotation file must be a JSON object that maps "$manifest", "$config" or a file name to key-value pairs, for example: {"$manifest": {"key": "value"}, "<file>": {"key": "value"}}`,
			}
		}
		for _, target := range slices.Sorted(maps.Keys(opts.Annotations)) {
			if _, ok := opts.Annotations[target][""]; ok {
				return &oerrors.Error{
					Err:            fmt.Errorf("invalid annotation json file: failed to load annotations from %s: %w in %q", opts.AnnotationFilePath, errAnnotationEmptyKey, target),
					Recommendation: "Every annotation key must be a non-empty string",
				}
			}
		}
	}
	if len(opts.ManifestAnnotations) != 0 {
		return opts.Annotation.Parse(cmd)
	}
	return nil
}

// decodeJSON decodes file contents into json.
func decodeJSON(filename string, v any) (err error) {
	file, err := os.Open(filename)
	if err != nil {
		return err
	}
	defer func() {
		closeErr := file.Close()
		if err == nil {
			err = closeErr
		}
	}()
	data, err := io.ReadAll(file)
	if err != nil {
		return err
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	if err := decoder.Decode(v); err != nil {
		return err
	}
	// reject trailing data after the JSON value, e.g. a second object
	var trailing json.RawMessage
	if err := decoder.Decode(&trailing); err != io.EOF {
		if err == nil {
			return errors.New("unexpected trailing data after JSON value")
		}
		return err
	}
	// encoding/json keeps only the last value of a repeated key, so a
	// repeated key would silently drop the earlier values.
	return checkDuplicateJSONKeys(json.NewDecoder(bytes.NewReader(data)), "")
}

// errDuplicateJSONKey is returned when an object in a JSON file has the same
// key more than once.
var errDuplicateJSONKey = errors.New("duplicate key")

// errAnnotationEmptyKey is returned when an annotation file has an annotation
// with an empty key.
var errAnnotationEmptyKey = errors.New("empty annotation key")

// checkDuplicateJSONKeys reads the next JSON value from decoder and returns an
// error wrapping errDuplicateJSONKey if any object in it repeats a key. parent
// is the key that holds the value, or "" for the top-level value.
func checkDuplicateJSONKeys(decoder *json.Decoder, parent string) error {
	token, err := decoder.Token()
	if err != nil {
		return err
	}
	delim, ok := token.(json.Delim)
	if !ok {
		return nil
	}
	switch delim {
	case '{':
		seen := make(map[string]struct{})
		for decoder.More() {
			token, err := decoder.Token()
			if err != nil {
				return err
			}
			key, _ := token.(string)
			if _, ok := seen[key]; ok {
				if parent == "" {
					return fmt.Errorf("%w %q", errDuplicateJSONKey, key)
				}
				return fmt.Errorf("%w %q in %q", errDuplicateJSONKey, key, parent)
			}
			seen[key] = struct{}{}
			if err := checkDuplicateJSONKeys(decoder, key); err != nil {
				return err
			}
		}
	case '[':
		for decoder.More() {
			if err := checkDuplicateJSONKeys(decoder, parent); err != nil {
				return err
			}
		}
	}
	// consume the closing delimiter
	_, err = decoder.Token()
	return err
}
