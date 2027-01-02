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

package index

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"slices"

	"github.com/opencontainers/go-digest"
	ocispec "github.com/opencontainers/image-spec/specs-go/v1"
	"github.com/oras-project/oras-go/v3"
	"github.com/oras-project/oras-go/v3/content"
	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
	"oras.land/oras/cmd/oras/internal/argument"
	"oras.land/oras/cmd/oras/internal/command"
	"oras.land/oras/cmd/oras/internal/display"
	"oras.land/oras/cmd/oras/internal/display/status"
	oerrors "oras.land/oras/cmd/oras/internal/errors"
	"oras.land/oras/cmd/oras/internal/option"
	"oras.land/oras/cmd/oras/root/manifest/common"
	"oras.land/oras/internal/contentutil"
	"oras.land/oras/internal/descriptor"
)

type updateOptions struct {
	option.Common
	option.Target
	option.Pretty
	option.AnnotationUpdate
	option.SourcePlatform

	artifactType    string
	addArguments    []string
	mergeArguments  []string
	removeArguments []string
	tags            []string
	outputPath      string
}

func updateCmd() *cobra.Command {
	var opts updateOptions
	cmd := &cobra.Command{
		Use:   "update <index>{:<tag>|@<digest>} [{--add|--merge|--remove} <manifest>{<tag>|<digest>}] [...]",
		Short: "Update and push an image index",
		Long: `Update and push an image index. All manifests should be in the same repository

Use --annotation to set or overwrite annotations of the index. Annotations that are not specified are preserved. Unlike --artifact-type="", which removes the artifact type, --annotation "key=" sets the annotation to an empty value and does not remove it. Use --remove-annotation to remove annotations by key. Annotations are only supported on OCI image indexes

When using --merge, only the manifests of the merged index are added. Its annotations are not merged

If the index does not change, for example because a manifest to add is already in the index, it is not pushed again and its digest stays the same
`,
		Example: `  # Remove a manifest and add two manifests from an index tagged 'v1'. The tag will point to the updated index
  oras manifest index update localhost:5000/hello:v1 --add linux-amd64 --add linux-arm64 --remove sha256:99e4703fbf30916f549cd6bfa9cdbab614b5392fbe64fdee971359a77073cdf9

  # Create a new index by updating an existing index specified by its digest
  oras manifest index update localhost:5000/hello@sha256:99e4703fbf30916f549cd6bfa9cdbab614b5392fbe64fdee971359a77073cdf9 --add linux-amd64 --remove sha256:fd6ed2f36b5465244d5dc86cb4e7df0ab8a9d24adc57825099f522fe009a22bb

  # Add a manifest to an index and set its platform
  oras manifest index update localhost:5000/hello:v1 --add darwin-arm64 --artifact-platform darwin-arm64=darwin/arm64

  # Merge manifests from the index 'v2-windows' to the index 'v2'
  oras manifest index update localhost:5000/hello:v2 --merge v2-windows

  # Update an index and tag the updated index as 'v2.1.0' and 'v2'
  oras manifest index update localhost:5000/hello@sha256:99e4703fbf30916f549cd6bfa9cdbab614b5392fbe64fdee971359a77073cdf9 --add linux-amd64 --tag "v2.1.0" --tag "v2"

  # Update an index and push to an OCI image layout folder 'layout-dir' and tag with 'v2'
  oras manifest index update layout-dir@sha256:99e4703fbf30916f549cd6bfa9cdbab614b5392fbe64fdee971359a77073cdf9 --add linux-arm64 --tag "v2" --oci-layout

  # Update an index and save it locally to index.json, auto push will be disabled
  oras manifest index update localhost:5000/hello:v2 --add v2-linux-amd64 --output index.json

  # Update an index and output the index to stdout, auto push will be disabled
  oras manifest index update localhost:5000/hello:v2 --remove sha256:99e4703fbf30916f549cd6bfa9cdbab614b5392fbe64fdee971359a77073cdf9 --output - --pretty

  # Update an index to use a different artifact type
  oras manifest index update localhost:5000/hello:v1 --artifact-type="application/vnd.example+type"

  # Update an index to remove any existing artifact type
  oras manifest index update localhost:5000/hello:v1 --artifact-type=""

  # Update an index to set or overwrite an annotation
  oras manifest index update localhost:5000/hello:v1 --annotation "key=val"

  # Update an index to remove an annotation
  oras manifest index update localhost:5000/hello:v1 --remove-annotation "key"`,
		Args: oerrors.CheckArgs(argument.Exactly(1), "the target index to update"),
		PreRunE: func(cmd *cobra.Command, args []string) error {
			if err := oerrors.CheckMutuallyExclusiveFlags(cmd.Flags(), "tag", "output"); err != nil {
				return err
			}
			opts.RawReference = args[0]
			for _, manifestRef := range opts.removeArguments {
				if !contentutil.IsDigest(manifestRef) {
					return fmt.Errorf("remove: %s is not a digest", manifestRef)
				}
			}
			if err := option.Parse(cmd, &opts); err != nil {
				return err
			}
			if err := opts.ValidateSources(opts.addArguments); err != nil {
				return err
			}
			opts.tags = opts.UniqueExtraTags(opts.tags)
			return option.ValidateExtraTags(opts.tags)
		},
		RunE: func(cmd *cobra.Command, _ []string) error {
			return updateIndex(cmd, opts)
		},
	}
	option.MarkCommandExperimental(cmd)
	option.ApplyFlags(&opts, cmd.Flags())
	cmd.Flags().StringVarP(&opts.artifactType, "artifact-type", "", "", "new artifact type for overall index")
	cmd.Flags().StringArrayVarP(&opts.addArguments, "add", "", nil, "manifests to add to the index")
	cmd.Flags().StringArrayVarP(&opts.mergeArguments, "merge", "", nil, "indexes to be merged into the index")
	cmd.Flags().StringArrayVarP(&opts.removeArguments, "remove", "", nil, "manifests to remove from the index, must be digests")
	cmd.Flags().StringArrayVarP(&opts.tags, "tag", "", nil, "extra tags for the updated index")
	cmd.Flags().StringVarP(&opts.outputPath, "output", "o", "", "file `path` to write the created index to, use - for stdout")
	return oerrors.Command(cmd, &opts.Target)
}

func updateIndex(cmd *cobra.Command, opts updateOptions) error {
	// if no update flag is used and the index is neither tagged nor output, do
	// nothing
	tagOrOutput := len(opts.tags) != 0 || opts.outputPath != ""
	if !updateFlagsUsed(cmd.Flags()) && !tagOrOutput {
		_ = opts.Printer.Println("Nothing to update as no change is requested")
		return nil
	}
	ctx, logger := command.GetLogger(cmd, &opts.Common)
	target, err := opts.NewExistingTarget(opts.Common, logger)
	if err != nil {
		return err
	}
	if err := opts.EnsureReferenceNotEmpty(cmd, true); err != nil {
		return err
	}
	if opts.artifactType != "" {
		if err := validateMediaType(opts.artifactType); err != nil {
			return err
		}
	}
	displayStatus, displayMetadata, displayContent := display.NewManifestIndexUpdateHandler(opts.outputPath, opts.Printer, opts.Pretty.Pretty)
	index, original, err := fetchIndex(ctx, displayStatus, contentutil.TagSource(target), opts.Reference)
	if err != nil {
		return err
	}
	if cmd.Flags().Changed("artifact-type") {
		if err := setArtifactType(&index, opts.artifactType); err != nil {
			return err
		}
	}
	if err := updateAnnotations(&index, &opts.AnnotationUpdate); err != nil {
		return err
	}
	manifests, err := parseEntries(original)
	if err != nil {
		return err
	}
	manifests, err = removeManifests(displayStatus, manifests, target, opts)
	if err != nil {
		return err
	}
	sources := opts.SourceTagTarget(contentutil.TagSource(target))
	manifests, err = addManifests(ctx, displayStatus, manifests, sources, opts.addArguments, opts.SourcePlatforms)
	if err != nil {
		return err
	}
	manifests, err = mergeIndexes(ctx, displayStatus, manifests, sources, opts.mergeArguments)
	if err != nil {
		return err
	}
	updated, err := repackIndex(original, index, manifests)
	if err != nil {
		return err
	}
	changed := !bytes.Equal(updated, original)
	desc := content.NewDescriptorFromBytes(index.MediaType, updated)
	if changed {
		if err := displayStatus.OnIndexPacked(desc); err != nil {
			return err
		}
	} else if !tagOrOutput {
		if err := opts.Printer.Println("Nothing to update as the index is unchanged"); err != nil {
			return err
		}
	}
	path := common.UpdatedPath(&opts.Target)
	if err := displayContent.OnContentCreated(updated); err != nil {
		return err
	}
	if opts.outputPath == "" {
		if changed {
			err = pushIndex(ctx, displayStatus, displayMetadata, target, desc, updated, &opts.Target, opts.tags, path)
		} else {
			err = common.TagManifest(ctx, displayMetadata, target, desc, updated, &opts.Target, opts.tags)
		}
		if err != nil {
			return err
		}
	}
	displayMetadata.OnIndexCreated(desc)
	return displayMetadata.Render()
}

// fetchIndex returns the index with the given reference and its raw content.
func fetchIndex(ctx context.Context, handler status.ManifestIndexUpdateHandler, target oras.ReadOnlyTarget, reference string) (ocispec.Index, []byte, error) {
	if err := handler.OnFetching(reference); err != nil {
		return ocispec.Index{}, nil, err
	}
	desc, content, err := oras.FetchBytes(ctx, target, reference, oras.DefaultFetchBytesOptions)
	if err != nil {
		return ocispec.Index{}, nil, fmt.Errorf("could not find the index %s: %w", reference, err)
	}
	if !descriptor.IsIndex(desc) {
		return ocispec.Index{}, nil, fmt.Errorf("%s is not an index", reference)
	}
	if err := handler.OnFetched(reference, desc); err != nil {
		return ocispec.Index{}, nil, err
	}
	var index ocispec.Index
	if err := json.Unmarshal(content, &index); err != nil {
		return ocispec.Index{}, nil, err
	}
	if index.MediaType == "" {
		// mediaType is optional in older indexes. Fall back to the resolved
		// descriptor, which IsIndex has already checked, so the updated index
		// is not repacked as application/octet-stream.
		index.MediaType = desc.MediaType
	}
	return index, content, nil
}

// repackIndex returns indexBytes with the artifact type, manifests and
// annotations that differ taken from index and manifests. The other fields are
// kept as they are, including those that ocispec.Index does not define. If
// nothing differs, indexBytes is returned, since repacking it could change its
// digest.
func repackIndex(indexBytes []byte, index ocispec.Index, manifests []indexEntry) ([]byte, error) {
	var original ocispec.Index
	if err := json.Unmarshal(indexBytes, &original); err != nil {
		return nil, err
	}
	originalManifests, err := parseEntries(indexBytes)
	if err != nil {
		return nil, err
	}
	sameArtifactType := index.ArtifactType == original.ArtifactType
	sameManifests := slices.EqualFunc(manifests, originalManifests, func(a, b indexEntry) bool {
		return bytes.Equal(a.raw, b.raw)
	})
	sameAnnotations := maps.Equal(index.Annotations, original.Annotations)
	if sameArtifactType && sameManifests && sameAnnotations {
		return indexBytes, nil
	}

	raw, err := parseRawIndex(indexBytes)
	if err != nil {
		return nil, err
	}
	if !sameArtifactType {
		if index.ArtifactType == "" {
			raw.remove("artifactType")
		} else {
			value, err := json.Marshal(index.ArtifactType)
			if err != nil {
				return nil, err
			}
			raw.set("artifactType", value)
		}
	}
	if !sameManifests {
		value, err := marshalEntries(manifests)
		if err != nil {
			return nil, err
		}
		raw.set("manifests", value)
	}
	if !sameAnnotations {
		if len(index.Annotations) == 0 {
			raw.remove("annotations")
		} else {
			value, err := json.Marshal(index.Annotations)
			if err != nil {
				return nil, err
			}
			raw.set("annotations", value)
		}
	}
	return raw.marshal()
}

// setArtifactType sets or clears the artifactType field on an OCI image index.
func setArtifactType(index *ocispec.Index, artifactType string) error {
	if index.MediaType != ocispec.MediaTypeImageIndex {
		return fmt.Errorf("cannot set artifact type: media type %s does not support artifact type", index.MediaType)
	}
	index.ArtifactType = artifactType
	return nil
}

// updateAnnotations sets and removes the requested annotations of the index,
// preserving annotations that are not mentioned.
func updateAnnotations(index *ocispec.Index, opts *option.AnnotationUpdate) error {
	if len(opts.Annotations[option.AnnotationManifest]) == 0 && len(opts.RemovedAnnotations) == 0 {
		return nil
	}
	if index.MediaType != ocispec.MediaTypeImageIndex {
		return fmt.Errorf("cannot update annotations: media type %s does not support annotations", index.MediaType)
	}
	annotations, err := opts.UpdateAnnotations(index.Annotations)
	if err != nil {
		return err
	}
	index.Annotations = annotations
	return nil
}

func addManifests(ctx context.Context, displayStatus status.ManifestIndexUpdateHandler, manifests []indexEntry, target oras.ReadOnlyTarget, addArguments []string, sourcePlatforms map[string]*ocispec.Platform) ([]indexEntry, error) {
	platforms := newPlatformResolver(sourcePlatforms)
	for _, manifestRef := range addArguments {
		if err := displayStatus.OnFetching(manifestRef); err != nil {
			return nil, err
		}
		desc, content, err := oras.FetchBytes(ctx, target, manifestRef, oras.DefaultFetchBytesOptions)
		if err != nil {
			return nil, fmt.Errorf("could not find the manifest %s: %w", manifestRef, err)
		}
		if !descriptor.IsManifest(desc) {
			return nil, fmt.Errorf("%s is not a manifest", manifestRef)
		}
		if err := displayStatus.OnFetched(manifestRef, desc); err != nil {
			return nil, err
		}
		platform, err := platforms.resolve(manifestRef, desc.Digest)
		if err != nil {
			return nil, err
		}
		if i := slices.IndexFunc(manifests, func(e indexEntry) bool { return e.Digest == desc.Digest }); i >= 0 {
			// the manifest is already in the index
			if err := setEntryPlatform(&manifests[i], manifestRef, platform); err != nil {
				return nil, err
			}
			continue
		}
		if desc, err = enrichDescriptor(ctx, target, desc, content, platform); err != nil {
			return nil, err
		}
		manifests = append(manifests, indexEntry{Descriptor: desc})
		if err := displayStatus.OnManifestAdded(manifestRef, desc); err != nil {
			return nil, err
		}
	}
	return manifests, nil
}

func mergeIndexes(ctx context.Context, displayStatus status.ManifestIndexUpdateHandler, manifests []indexEntry, target oras.ReadOnlyTarget, mergeArguments []string) ([]indexEntry, error) {
	for _, indexRef := range mergeArguments {
		if err := displayStatus.OnFetching(indexRef); err != nil {
			return nil, err
		}
		desc, content, err := oras.FetchBytes(ctx, target, indexRef, oras.DefaultFetchBytesOptions)
		if err != nil {
			return nil, fmt.Errorf("could not find the index %s: %w", indexRef, err)
		}
		if !descriptor.IsIndex(desc) {
			return nil, fmt.Errorf("%s is not an index", indexRef)
		}
		if err := displayStatus.OnFetched(indexRef, desc); err != nil {
			return nil, err
		}
		merged, err := parseEntries(content)
		if err != nil {
			return nil, err
		}
		for _, m := range merged {
			// a manifest that is already in the index is listed once
			if !containsEntry(manifests, m.Digest) {
				manifests = append(manifests, m)
			}
		}
		if err := displayStatus.OnIndexMerged(indexRef, desc); err != nil {
			return nil, err
		}
	}
	return manifests, nil
}

func removeManifests(handler status.ManifestIndexUpdateHandler, manifests []indexEntry, _ oras.ReadOnlyTarget, opts updateOptions) ([]indexEntry, error) {
	digestsToRemove := make([]digest.Digest, 0, len(opts.removeArguments))
	for _, manifestRef := range opts.removeArguments {
		digestsToRemove = append(digestsToRemove, digest.Digest(manifestRef))
	}
	return doRemoveManifests(manifests, digestsToRemove, handler, opts.Reference)
}

// doRemoveManifests removes the manifests with the given digests. It fails
// before reporting any removal if a digest is not in the index, and reports
// each removed digest once, in the order given.
func doRemoveManifests(originalManifests []indexEntry, digestsToRemove []digest.Digest, handler status.ManifestIndexUpdateHandler, indexRef string) ([]indexEntry, error) {
	// create a set of digests to speed up the remove
	found := make(map[digest.Digest]bool, len(digestsToRemove))
	for _, d := range digestsToRemove {
		found[d] = false
	}
	manifests := []indexEntry{}
	for _, m := range originalManifests {
		if _, exists := found[m.Digest]; exists {
			found[m.Digest] = true
		} else {
			manifests = append(manifests, m)
		}
	}
	for _, d := range digestsToRemove {
		if !found[d] {
			return nil, fmt.Errorf("%s does not exist in the index %s", d, indexRef)
		}
	}
	for _, d := range digestsToRemove {
		if _, ok := found[d]; !ok {
			// a repeated digest is reported once
			continue
		}
		delete(found, d)
		if err := handler.OnManifestRemoved(d); err != nil {
			return nil, err
		}
	}
	return manifests, nil
}

func updateFlagsUsed(flags *pflag.FlagSet) bool {
	return flags.Changed("add") || flags.Changed("remove") || flags.Changed("merge") || flags.Changed("artifact-type") || flags.Changed("annotation") || flags.Changed("remove-annotation")
}
