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
	"errors"
	"fmt"
	"io/fs"
	"net/http"

	"github.com/oras-project/oras-go/v3/content"
	"github.com/oras-project/oras-go/v3/errdef"
	"github.com/oras-project/oras-go/v3/registry"
	"github.com/oras-project/oras-go/v3/registry/remote/auth"
	"github.com/oras-project/oras-go/v3/registry/remote/errcode"
	"github.com/spf13/cobra"
	"oras.land/oras/cmd/oras/internal/command"
	"oras.land/oras/cmd/oras/internal/display"
	oerrors "oras.land/oras/cmd/oras/internal/errors"
	"oras.land/oras/cmd/oras/internal/option"
	"oras.land/oras/internal/registryutil"
)

// deleteTag deletes the tag in opts.Reference without deleting the manifest.
func deleteTag(cmd *cobra.Command, opts *tagOptions) error {
	ctx, logger := command.GetLogger(cmd, &opts.Common)
	if opts.Reference == "" {
		return &oerrors.Error{
			OperationType:  oerrors.OperationTypeParseArtifactReference,
			Err:            fmt.Errorf("%q: no tag specified", opts.RawReference),
			Usage:          fmt.Sprintf("%s %s", cmd.Parent().CommandPath(), cmd.Use),
			Recommendation: fmt.Sprintf(`Please specify a reference in the form of "<name>:<tag>". Run "%s -h" for more options and examples`, cmd.CommandPath()),
		}
	}
	if opts.HasDigestReference() {
		return &oerrors.Error{
			Err:            fmt.Errorf("%s: a digest is not a tag: %w", opts.RawReference, errdef.ErrInvalidReference),
			Recommendation: "Use `oras manifest delete` to delete a manifest and all tags associated with it",
		}
	}
	handler := display.NewTagDeleteHandler(opts.Printer, &opts.Target)

	onMissing := func() error {
		if opts.Force {
			return handler.OnTagMissing()
		}
		return fmt.Errorf("%s: the specified tag does not exist", opts.RawReference)
	}
	target, err := opts.NewExistingTarget(opts.Common, logger)
	if err != nil {
		if opts.Type == option.TargetTypeOCILayout && opts.Force && errors.Is(err, fs.ErrNotExist) {
			return handler.OnTagMissing()
		}
		return err
	}
	untagger, ok := target.(content.Untagger)
	if !ok {
		return fmt.Errorf("%s: deleting a tag is not supported", opts.RawReference)
	}
	// A mirror can be behind the registry, so neither the tag nor the digest
	// below may be resolved from one. Manifests never uses a mirror.
	var resolver content.Resolver = target
	repo, isRemote := target.(registry.Repository)
	if isRemote {
		resolver = repo.Manifests()
	}
	ctx = registryutil.WithScopeHint(ctx, target, auth.ActionPull, auth.ActionDelete)
	desc, err := resolver.Resolve(ctx, opts.Reference)
	if err != nil {
		if errors.Is(err, errdef.ErrNotFound) {
			return onMissing()
		}
		return err
	}

	// A registry may delete the manifest when asked to delete one of its tags.
	prompt := fmt.Sprintf("Are you sure you want to delete the tag %q? Some registries also delete the manifest %q and its other tags.", opts.Reference, desc.Digest)
	confirmed, err := opts.AskForConfirmation(cmd.InOrStdin(), prompt)
	if err != nil {
		return err
	}
	if !confirmed {
		return nil
	}

	if err := untagger.Untag(ctx, opts.Reference); err != nil {
		if errors.Is(err, errdef.ErrNotFound) {
			return onMissing()
		}
		err = fmt.Errorf("failed to delete the tag %s: %w", opts.RawReference, err)
		if isTagDeletionUnsupported(err) {
			return &oerrors.Error{
				Err:            err,
				Recommendation: "The registry may not support deleting tags, or deletion may be disabled. `oras manifest delete` is an alternative, but it deletes the manifest and all tags associated with it",
			}
		}
		return err
	}
	if err := handler.OnTagDeleted(desc); err != nil {
		return err
	}
	if isRemote {
		// The tag is already deleted, so a problem here is not a failure.
		if _, err := resolver.Resolve(ctx, desc.Digest.String()); errors.Is(err, errdef.ErrNotFound) {
			logger.Warn(fmt.Sprintf("the registry also deleted the manifest %s, and any other tags it had", desc.Digest))
		} else if err != nil {
			logger.Warn(fmt.Sprintf("unable to check that the manifest %s still exists: %v", desc.Digest, err))
		}
	}
	return nil
}

// isTagDeletionUnsupported reports whether err is a response that registries
// without tag deletion give. The distribution-spec allows 400 and 405.
func isTagDeletionUnsupported(err error) bool {
	var errResp *errcode.ErrorResponse
	return errors.As(err, &errResp) &&
		(errResp.StatusCode == http.StatusBadRequest || errResp.StatusCode == http.StatusMethodNotAllowed)
}
