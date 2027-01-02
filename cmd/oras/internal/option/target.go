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
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strings"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"

	"github.com/oras-project/oras-go/v3"
	"github.com/oras-project/oras-go/v3/content/oci"
	"github.com/oras-project/oras-go/v3/errdef"
	"github.com/oras-project/oras-go/v3/registry/remote"
	"github.com/oras-project/oras-go/v3/registry/remote/errcode"
	"github.com/oras-project/oras-go/v3/registry/remote/properties"
	oerrors "oras.land/oras/cmd/oras/internal/errors"
	"oras.land/oras/cmd/oras/internal/fileref"
	"oras.land/oras/internal/contentutil"
	orasio "oras.land/oras/internal/io"
	"oras.land/oras/internal/repository"
)

const (
	TargetTypeRemote    = "registry"
	TargetTypeOCILayout = "oci-layout"
)

// Target struct contains flags and arguments specifying one registry or image
// layout.
// Target implements oerrors.Handler interface.
type Target struct {
	Remote
	RawReference string
	Type         string
	Reference    string //contains tag or digest
	// Path contains
	//  - path to the OCI image layout target, or
	//  - registry and repository for the remote target
	Path string

	IsOCILayout bool

	description string
}

// GetDisplayReference returns full printable reference.
func (target *Target) GetDisplayReference() string {
	return fmt.Sprintf("[%s] %s", target.Type, target.RawReference)
}

// setFlagDetails set directional flag prefix and description details
func (target *Target) setFlagDetails(prefix, description string) {
	if prefix != "" {
		target.flagPrefix = prefix + "-"
		target.description = description + " "
	}
}

// ApplyFlags applies flags to a command flag set
// The complete form of the `target` flag is designed to be
//
//	--target type=<type>[[,<key>=<value>][...]]
//
// For better UX, the boolean flag `--oci-layout` is introduced as an alias of
// `--target type=oci-layout`.
// Since there is only one target type besides the default `registry` type,
// the full form is not implemented until a new type comes in.
func (target *Target) ApplyFlags(fs *pflag.FlagSet) {
	target.ApplyFlagsWithPrefix(fs, target.flagPrefix, target.description)
	if target.flagPrefix == "" {
		target.applyStdinFlags(fs)
	}
	fs.BoolVarP(&target.IsOCILayout, target.flagPrefix+"oci-layout", "", false, "set "+target.description+"target as an OCI image layout")
	fs.StringVar(&target.Path, target.flagPrefix+"oci-layout-path", "", "set the path for the "+target.description+"OCI image layout target")
	MarkExperimental(fs, target.flagPrefix+"oci-layout-path")
}

const errHeaderFlagsOnOCILayout = "custom header flags cannot be used on an OCI image layout target"

// Parse gets target options from user input.
func (target *Target) Parse(cmd *cobra.Command) error {
	if err := oerrors.CheckMutuallyExclusiveFlags(cmd.Flags(), target.flagPrefix+"oci-layout-path", target.flagPrefix+"oci-layout"); err != nil {
		return err
	}

	switch {
	case target.IsOCILayout:
		target.Type = TargetTypeOCILayout
		if len(target.headerFlags) != 0 {
			return errors.New(errHeaderFlagsOnOCILayout)
		}
		return target.parseOCILayoutReference()
	case target.Path != "":
		target.Type = TargetTypeOCILayout
		if len(target.headerFlags) != 0 {
			return errors.New(errHeaderFlagsOnOCILayout)
		}

		// The reference name is stored as-is in the OCI layout's
		// org.opencontainers.image.ref.name annotation. It is not a registry
		// reference and is not split into repository and tag components.
		target.Reference = target.RawReference
		return nil
	default:
		target.Type = TargetTypeRemote
		ref, err := repository.ParseReference(target.RawReference)
		if err != nil {
			return &oerrors.Error{
				OperationType:  oerrors.OperationTypeParseArtifactReference,
				Err:            fmt.Errorf("%q: %w", target.RawReference, err),
				Recommendation: "Please make sure the provided reference is in the form of <registry>/<repo>[:tag|@digest]",
			}
		}
		target.Reference = ref.GetReference()
		ref.Tag = ""
		ref.Digest = ""
		target.Path = ref.String()
		return target.Remote.Parse(cmd)
	}
}

// ociLayoutDigestIndex returns the index of the "@" that separates the path
// from the digest in a <path>@<digest> reference, or -1 if raw has no digest.
// A digest never contains a path separator, so an "@" followed by one is part
// of the path, as in "dir@v1/layout:tag".
func ociLayoutDigestIndex(raw string) int {
	idx := strings.LastIndex(raw, "@")
	if idx == -1 || strings.ContainsAny(raw[idx+1:], `/\`) {
		return -1
	}
	return idx
}

// parseOCILayoutReference parses the raw in format of <path>[:<tag>|@<digest>]
func (target *Target) parseOCILayoutReference() error {
	raw := target.RawReference
	var path string
	var ref string
	if idx := ociLayoutDigestIndex(raw); idx != -1 {
		// `digest` found
		path = raw[:idx]
		ref = raw[idx+1:]
		if path == "" {
			return errors.Join(fmt.Errorf("found empty file path in %q", raw), errdef.ErrInvalidReference)
		}
	} else {
		// find `tag`
		var err error
		path, ref, err = fileref.Parse(raw, "")
		if err != nil {
			return errors.Join(err, errdef.ErrInvalidReference)
		}
	}
	target.Path = path
	target.Reference = ref
	return nil
}

func (target *Target) newOCIStore() (*oci.Store, error) {
	return oci.New(target.Path)
}

// statTargetPath returns information about the target path, reporting a
// well-formed error when the path does not exist.
func (target *Target) statTargetPath() (fs.FileInfo, error) {
	info, err := os.Stat(target.Path)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, fmt.Errorf("invalid argument %q: failed to find path %q: %w", target.RawReference, target.Path, err)
		}
		return nil, err
	}
	return info, nil
}

// validateOCILayoutDir validates that the target path is an existing OCI image
// layout directory without creating or initializing it.
func (target *Target) validateOCILayoutDir() error {
	info, err := target.statTargetPath()
	if err != nil {
		return err
	}
	if !info.IsDir() {
		return fmt.Errorf("invalid argument %q: path %q is not an OCI image layout directory", target.RawReference, target.Path)
	}
	markerInfo, err := os.Stat(filepath.Join(target.Path, "oci-layout"))
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return fmt.Errorf("invalid argument %q: path %q is not an OCI image layout: oci-layout file not found", target.RawReference, target.Path)
		}
		return err
	}
	if !markerInfo.Mode().IsRegular() {
		return fmt.Errorf("invalid argument %q: path %q is not an OCI image layout: oci-layout is not a regular file", target.RawReference, target.Path)
	}
	indexInfo, err := os.Stat(filepath.Join(target.Path, "index.json"))
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return fmt.Errorf("invalid argument %q: path %q is not an OCI image layout: index.json file not found", target.RawReference, target.Path)
		}
		return err
	}
	if !indexInfo.Mode().IsRegular() {
		return fmt.Errorf("invalid argument %q: path %q is not an OCI image layout: index.json is not a regular file", target.RawReference, target.Path)
	}
	return nil
}

// newExistingOCIStore opens an existing OCI image layout without initializing
// it when the path does not exist or is not a valid layout.
func (target *Target) newExistingOCIStore() (*oci.Store, error) {
	if err := target.validateOCILayoutDir(); err != nil {
		return nil, err
	}
	return oci.New(target.Path)
}

func (target *Target) newRepository(common Common, logger *slog.Logger) (*remote.Repository, error) {
	// Path holds the reference with any tag or digest stripped, which is what
	// remote.NewRepository requires.
	return target.NewRepository(target.Path, common, logger)
}

func resolveByTargetType[T any](target *Target, ociFn func() (T, error), remoteFn func() (T, error)) (T, error) {
	switch target.Type {
	case TargetTypeOCILayout:
		return ociFn()
	case TargetTypeRemote:
		return remoteFn()
	default:
		var zero T
		return zero, fmt.Errorf("unknown target type: %q", target.Type)
	}
}

// NewTarget generates a new target based on target.
func (target *Target) NewTarget(common Common, logger *slog.Logger) (oras.GraphTarget, error) {
	return resolveByTargetType(
		target,
		func() (oras.GraphTarget, error) { return target.newOCIStore() },
		func() (oras.GraphTarget, error) { return target.newRepository(common, logger) },
	)
}

// NewExistingTarget generates a new target based on target, like NewTarget, but
// fails instead of creating an OCI image layout that does not exist yet.
func (target *Target) NewExistingTarget(common Common, logger *slog.Logger) (oras.GraphTarget, error) {
	return resolveByTargetType(
		target,
		func() (oras.GraphTarget, error) { return target.newExistingOCIStore() },
		func() (oras.GraphTarget, error) { return target.newRepository(common, logger) },
	)
}

// scopedDeleter wraps a remote ResolvableDeleter so registryutil.WithScopeHint
// can derive the repository reference for token scope hints.
type scopedDeleter struct {
	ResolvableDeleter
	repo *remote.Repository
}

func (d scopedDeleter) Reference() properties.Reference {
	return d.repo.Reference()
}

func (target *Target) newDeleter(common Common, logger *slog.Logger, selectDeleter func(*remote.Repository) ResolvableDeleter) (ResolvableDeleter, error) {
	return resolveByTargetType(
		target,
		func() (ResolvableDeleter, error) { return target.newExistingOCIStore() },
		func() (ResolvableDeleter, error) {
			repo, err := target.newRepository(common, logger)
			if err != nil {
				return nil, err
			}
			return scopedDeleter{
				ResolvableDeleter: selectDeleter(repo),
				repo:              repo,
			}, nil
		},
	)
}

// NewBlobDeleter generates a new blob deleter based on target.
func (target *Target) NewBlobDeleter(common Common, logger *slog.Logger) (ResolvableDeleter, error) {
	return target.newDeleter(common, logger, func(repo *remote.Repository) ResolvableDeleter {
		return repo.Blobs()
	})
}

// NewManifestDeleter generates a new manifest deleter based on target.
func (target *Target) NewManifestDeleter(common Common, logger *slog.Logger) (ResolvableDeleter, error) {
	deleter, err := target.newDeleter(common, logger, func(repo *remote.Repository) ResolvableDeleter {
		return repo.Manifests()
	})
	if err != nil {
		return nil, err
	}
	if target.Type == TargetTypeOCILayout && !target.IsOCILayout {
		return layoutPathManifestDeleter{deleter}, nil
	}
	return deleter, nil
}

// ErrNotTarArchive is returned by OpenReadonlyLayout when a regular file is
// not a tar archive.
var ErrNotTarArchive = errors.New("not a tar archive")

// OpenReadonlyLayout opens an OCI image layout directory or tar archive at
// path and returns its FileInfo.
func OpenReadonlyLayout(ctx context.Context, path string) (*oci.ReadOnlyStore, fs.FileInfo, error) {
	fi, err := os.Stat(path)
	if err != nil {
		return nil, nil, err
	}
	switch {
	case fi.Mode().IsRegular():
		isTar, err := orasio.IsTarFile(path)
		if err != nil {
			return nil, fi, fmt.Errorf("unable to determine if %q is a tar archive: %w", path, err)
		}
		if !isTar {
			return nil, fi, fmt.Errorf("%q is %w", path, ErrNotTarArchive)
		}
		store, err := oci.NewFromTar(ctx, path)
		if err != nil {
			return nil, fi, fmt.Errorf("failed to prepare OCI store from tar archive %q: %w", path, err)
		}
		return store, fi, nil
	case fi.IsDir():
		store, err := oci.NewFromFS(ctx, os.DirFS(path))
		if err != nil {
			return nil, fi, fmt.Errorf("failed to prepare OCI store from directory %q: %w", path, err)
		}
		return store, fi, nil
	default:
		return nil, fi, fmt.Errorf("%q must be a directory or a tar archive", path)
	}
}

// NewReadonlyTarget generates a new read only target based on target.
func (target *Target) NewReadonlyTarget(ctx context.Context, common Common, logger *slog.Logger) (ReadOnlyGraphTagFinderTarget, error) {
	return resolveByTargetType(
		target,
		func() (ReadOnlyGraphTagFinderTarget, error) {
			store, fi, err := OpenReadonlyLayout(ctx, target.Path)
			if err != nil {
				switch {
				case fi == nil && errors.Is(err, fs.ErrNotExist):
					return nil, fmt.Errorf("invalid argument %q: failed to find path %q: %w", target.RawReference, target.Path, err)
				case fi != nil && !fi.IsDir() && errors.Is(err, io.ErrUnexpectedEOF):
					return nil, fmt.Errorf("%q does not look like a tar archive: %w", target.Path, io.ErrUnexpectedEOF)
				case errors.Is(err, ErrNotTarArchive), fi != nil && !fi.IsDir() && !fi.Mode().IsRegular():
					store, err = oci.NewFromTar(ctx, target.Path)
					if err != nil {
						if errors.Is(err, io.ErrUnexpectedEOF) {
							return nil, fmt.Errorf("%q does not look like a tar archive: %w", target.Path, err)
						}
						return nil, err
					}
					return target.readOnlyLayout(store), nil
				default:
					return nil, err
				}
			}
			return target.readOnlyLayout(store), nil
		},
		func() (ReadOnlyGraphTagFinderTarget, error) { return target.NewRepository(target.Path, common, logger) },
	)
}

// EnsureReferenceNotEmpty returns an error when the reference is empty
// or when tags are not allowed and the reference is not a digest.
func (target *Target) EnsureReferenceNotEmpty(cmd *cobra.Command, allowTag bool) error {
	if target.Reference == "" {
		return oerrors.NewErrEmptyTagOrDigest(target.RawReference, cmd, allowTag)
	}
	if !allowTag && !contentutil.IsDigest(target.Reference) {
		return oerrors.NewErrEmptyTagOrDigest(target.RawReference, cmd, false)
	}
	return nil
}

// noMatchingPlatformMessage is the message of the error that oras-go returns
// when --platform selects no manifest of an index. oras-go reports it as
// errdef.ErrNotFound, like a manifest that the registry does not have, and
// does not export a separate error for it.
const noMatchingPlatformMessage = "no matching manifest was found in the manifest list"

// isNoMatchingPlatform reports whether err is the error for a --platform that
// matches no manifest of the index.
func isNoMatchingPlatform(err error) bool {
	return errors.Is(err, errdef.ErrNotFound) && strings.Contains(err.Error(), noMatchingPlatformMessage)
}

// ModifyError handles error during cmd execution.
func (target *Target) ModifyError(cmd *cobra.Command, err error) (bool, error) {
	if target.Type == TargetTypeOCILayout || target.IsOCILayout {
		// short circuit for non-remote targets
		return false, err
	}

	// handle errors for remote targets
	if isNoMatchingPlatform(err) {
		// the platform is selected by the client from the index it fetched,
		// so the registry did not return this error
		return false, err
	}

	if errors.Is(err, errdef.ErrNotFound) {
		// special handling for not found error returned by registry target
		cmd.SetErrPrefix(oerrors.RegistryErrorPrefix)
		return true, err
	}

	var errResp *errcode.ErrorResponse
	if !errors.As(err, &errResp) {
		// errors without a response are handled as for any remote
		return target.Remote.ModifyError(cmd, err)
	}

	ref := properties.Reference{Registry: target.RawReference}
	if errResp.URL.Host != ref.Host() {
		// raw reference is not registry host
		var parseErr error
		ref, parseErr = properties.NewReference(target.RawReference)
		if parseErr != nil {
			// this should not happen
			return false, err
		}
		if errResp.URL.Host != ref.Host() {
			// not handle if the error is not from the target
			return false, err
		}
	}

	modified, modifiedErr := target.Remote.ModifyError(cmd, err)
	var ret *oerrors.Error
	if ref.Registry == "docker.io" && errResp.StatusCode == http.StatusUnauthorized && errors.As(modifiedErr, &ret) {
		if ref.Repository != "" && !strings.Contains(ref.Repository, "/") {
			// docker.io/xxx -> docker.io/library/xxx
			ref.Repository = "library/" + ref.Repository
			ret.Recommendation = fmt.Sprintf("Namespace seems missing. Do you mean `%s %s`?", cmd.CommandPath(), ref)
		}
	}
	return modified, modifiedErr
}
