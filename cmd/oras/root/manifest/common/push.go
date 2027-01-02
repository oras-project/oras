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

package common

import (
	"bytes"
	"context"
	"errors"
	"fmt"

	ocispec "github.com/opencontainers/image-spec/specs-go/v1"
	"github.com/oras-project/oras-go/v3"
	"github.com/oras-project/oras-go/v3/errdef"
	"oras.land/oras/cmd/oras/internal/display/metadata"
	"oras.land/oras/cmd/oras/internal/option"
	"oras.land/oras/internal/contentutil"
	"oras.land/oras/internal/listener"
)

// PushManifest pushes the manifest content and tags it with the reference of
// the target options, unless the reference is empty or a digest. A
// <name>@<digest> reference of another digest is not tagged either: it only
// gets here from an update, where it names the manifest before the update.
func PushManifest(ctx context.Context, target oras.Target, desc ocispec.Descriptor, content []byte, opts *option.Target) error {
	d := opts.ReferenceDigest()
	stale := d != "" && d != desc.Digest.String()
	if ref := opts.Reference; ref != "" && !contentutil.IsDigest(ref) && !stale {
		_, err := oras.TagBytes(ctx, target, desc.MediaType, content, ref)
		return err
	}
	err := target.Push(ctx, desc, bytes.NewReader(content))
	if errors.Is(err, errdef.ErrAlreadyExists) {
		// an OCI layout, unlike a registry, reports a manifest it already has
		return nil
	}
	return err
}

// TagManifest tags the manifest content with the extra tags.
func TagManifest(ctx context.Context, handler metadata.TaggedHandler, target oras.Target, desc ocispec.Descriptor, content []byte, opts *option.Target, extraTags []string) error {
	if len(extraTags) == 0 {
		return nil
	}
	tagListener := listener.NewTaggedListener(opts.ExtraTagTarget(target), opts.OnExtraTagged(handler.OnTagged))
	_, err := oras.TagBytesN(ctx, tagListener, desc.MediaType, content, extraTags, oras.DefaultTagBytesNOptions)
	return err
}

// UpdatedPath returns the path to print after an updated manifest is pushed. A
// digest is left out because it is the digest of the original manifest.
func UpdatedPath(opts *option.Target) string {
	if opts.ReferenceDigest() != "" {
		return fmt.Sprintf("[%s] %s", opts.Type, opts.Path)
	}
	return opts.GetDisplayReference()
}
