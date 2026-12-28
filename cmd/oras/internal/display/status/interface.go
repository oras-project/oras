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

package status

import (
	"context"

	"github.com/opencontainers/go-digest"
	ocispec "github.com/opencontainers/image-spec/specs-go/v1"
	"github.com/oras-project/oras-go/v3"
	"github.com/oras-project/oras-go/v3/content"
)

// StopTrackTargetFunc is the function type to stop tracking a target.
type StopTrackTargetFunc func() error

// StopTrackSourceFunc is the function type to stop tracking a source.
type StopTrackSourceFunc func() error

// TargetTracker tracks the content copied to a target.
type TargetTracker interface {
	// TrackTarget returns a tracked target.
	// If no TTY is available, it returns the original target.
	TrackTarget(gt oras.GraphTarget) (oras.GraphTarget, StopTrackTargetFunc, error)
}

// CopyGraphHandler handles status output for the nodes of a copied graph.
type CopyGraphHandler interface {
	OnCopySkipped(ctx context.Context, desc ocispec.Descriptor) error
	PreCopy(ctx context.Context, desc ocispec.Descriptor) error
	PostCopy(ctx context.Context, desc ocispec.Descriptor) error
}

// FileLoadHandler handles status output for loading the files of an artifact.
type FileLoadHandler interface {
	OnFileLoading(name string) error
	OnEmptyArtifact() error
}

// PushHandler handles status output for push command.
type PushHandler interface {
	FileLoadHandler
	TargetTracker
	CopyGraphHandler
}

// AttachHandler handles text status output for attach command.
type AttachHandler PushHandler

// NodeHandler handles status output for the nodes of a pulled artifact.
type NodeHandler interface {
	// OnNodeProcessing is called when processing a manifest.
	OnNodeProcessing(desc ocispec.Descriptor) error
	// OnNodeDownloading is called before downloading a node.
	OnNodeDownloading(desc ocispec.Descriptor) error
	// OnNodeDownloaded is called after a node is downloaded.
	OnNodeDownloaded(desc ocispec.Descriptor) error
	// OnNodeRestored is called after a deduplicated node is restored.
	OnNodeRestored(desc ocispec.Descriptor) error
	// OnNodeSkipped is called when a node is skipped.
	OnNodeSkipped(desc ocispec.Descriptor) error
}

// PullHandler handles status output for pull command.
type PullHandler interface {
	TargetTracker
	NodeHandler
}

// CopyStatusHandler handles status output for commands that copy artifacts,
// such as backup and restore.
type CopyStatusHandler interface {
	TargetTracker
	CopyGraphHandler
}

// CopyHandler handles status output for cp command.
type CopyHandler interface {
	CopyStatusHandler
	OnMounted(ctx context.Context, desc ocispec.Descriptor) error
}

// ManifestPushHandler handles status output for manifest push command.
type ManifestPushHandler interface {
	OnManifestPushSkipped() error
	OnManifestPushing() error
	OnManifestPushed() error
}

// ManifestIndexCreateHandler handles status output for manifest index create command.
type ManifestIndexCreateHandler interface {
	OnFetching(manifestRef string) error
	OnFetched(manifestRef string, desc ocispec.Descriptor) error
	OnIndexPacked(desc ocispec.Descriptor) error
	OnIndexPushed(path string) error
}

// ManifestIndexUpdateHandler handles status output for manifest index update command.
type ManifestIndexUpdateHandler interface {
	ManifestIndexCreateHandler
	OnManifestRemoved(digest digest.Digest) error
	OnManifestAdded(manifestRef string, desc ocispec.Descriptor) error
	OnIndexMerged(indexRef string, desc ocispec.Descriptor) error
}

// BlobUploadHandler handles status output for the upload of a blob.
type BlobUploadHandler interface {
	OnBlobExists() error
	OnBlobUploading() error
	OnBlobUploaded() error
}

// BlobPushHandler handles status output for blob push command.
type BlobPushHandler interface {
	TargetTracker
	BlobUploadHandler
}

// CheckHandler handles status output for check command.
type CheckHandler interface {
	// TrackSource returns a source whose reads are reported as progress and a
	// function to stop tracking, which must be called once the check ends and
	// before its result is rendered.
	TrackSource(src content.ReadOnlyStorage) (content.ReadOnlyStorage, StopTrackSourceFunc, error)
	// OnCheckSkipped is called when a node is not read because it is known to
	// be intact. A node that was already shown is not shown again.
	OnCheckSkipped(ctx context.Context, desc ocispec.Descriptor) error
	// OnCheckSwept is called for a blob that was verified outside the walk and
	// that no node of the walk reached, such as an unreferenced blob of a
	// layout. It is not a node of the artifact, so a line-based output does not
	// list it.
	OnCheckSwept(ctx context.Context, desc ocispec.Descriptor) error
	// PreCheck is called before a node is checked.
	PreCheck(ctx context.Context, desc ocispec.Descriptor) error
	// PostCheck is called after a node is checked. checkErr is why the node
	// failed, or nil if it is intact.
	PostCheck(ctx context.Context, desc ocispec.Descriptor, checkErr error) error
}
