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

// The noop types implement one interface each and do nothing. A handler embeds
// the ones whose events it does not report.

// noopTargetTracker is a no-op TargetTracker.
type noopTargetTracker struct{}

func (noopTargetTracker) TrackTarget(gt oras.GraphTarget) (oras.GraphTarget, StopTrackTargetFunc, error) {
	return gt, discardStopTrack, nil
}

// noopCopyGraphHandler is a no-op CopyGraphHandler.
type noopCopyGraphHandler struct{}

func (noopCopyGraphHandler) OnCopySkipped(_ context.Context, _ ocispec.Descriptor) error {
	return nil
}

func (noopCopyGraphHandler) PreCopy(_ context.Context, _ ocispec.Descriptor) error {
	return nil
}

func (noopCopyGraphHandler) PostCopy(_ context.Context, _ ocispec.Descriptor) error {
	return nil
}

// noopFileLoadHandler is a no-op FileLoadHandler.
type noopFileLoadHandler struct{}

func (noopFileLoadHandler) OnFileLoading(string) error {
	return nil
}

func (noopFileLoadHandler) OnEmptyArtifact() error {
	return nil
}

// noopNodeHandler is a no-op NodeHandler.
type noopNodeHandler struct{}

func (noopNodeHandler) OnNodeProcessing(_ ocispec.Descriptor) error {
	return nil
}

func (noopNodeHandler) OnNodeDownloading(_ ocispec.Descriptor) error {
	return nil
}

func (noopNodeHandler) OnNodeDownloaded(_ ocispec.Descriptor) error {
	return nil
}

func (noopNodeHandler) OnNodeRestored(_ ocispec.Descriptor) error {
	return nil
}

func (noopNodeHandler) OnNodeSkipped(_ ocispec.Descriptor) error {
	return nil
}

// noopManifestPushHandler is a no-op ManifestPushHandler.
type noopManifestPushHandler struct{}

func (noopManifestPushHandler) OnManifestPushSkipped() error {
	return nil
}

func (noopManifestPushHandler) OnManifestPushing() error {
	return nil
}

func (noopManifestPushHandler) OnManifestPushed() error {
	return nil
}

// noopManifestIndexHandler is a no-op ManifestIndexUpdateHandler.
type noopManifestIndexHandler struct{}

func (noopManifestIndexHandler) OnFetching(string) error {
	return nil
}

func (noopManifestIndexHandler) OnFetched(string, ocispec.Descriptor) error {
	return nil
}

func (noopManifestIndexHandler) OnManifestRemoved(digest.Digest) error {
	return nil
}

func (noopManifestIndexHandler) OnManifestAdded(string, ocispec.Descriptor) error {
	return nil
}

func (noopManifestIndexHandler) OnIndexMerged(string, ocispec.Descriptor) error {
	return nil
}

func (noopManifestIndexHandler) OnIndexPacked(ocispec.Descriptor) error {
	return nil
}

func (noopManifestIndexHandler) OnIndexPushed(string) error {
	return nil
}

// noopBlobUploadHandler is a no-op BlobUploadHandler.
type noopBlobUploadHandler struct{}

func (noopBlobUploadHandler) OnBlobExists() error {
	return nil
}

func (noopBlobUploadHandler) OnBlobUploading() error {
	return nil
}

func (noopBlobUploadHandler) OnBlobUploaded() error {
	return nil
}

// noopCheckHandler is a no-op CheckHandler.
type noopCheckHandler struct{}

func (noopCheckHandler) TrackSource(src content.ReadOnlyStorage) (content.ReadOnlyStorage, StopTrackSourceFunc, error) {
	return src, discardStopTrack, nil
}

func (noopCheckHandler) OnCheckSkipped(_ context.Context, _ ocispec.Descriptor) error {
	return nil
}

func (noopCheckHandler) OnCheckSwept(_ context.Context, _ ocispec.Descriptor) error {
	return nil
}

func (noopCheckHandler) PreCheck(_ context.Context, _ ocispec.Descriptor) error {
	return nil
}

func (noopCheckHandler) PostCheck(_ context.Context, _ ocispec.Descriptor, _ error) error {
	return nil
}

func discardStopTrack() error {
	return nil
}

// noop is a no-op implementation of all status events.
type noop struct {
	noopTargetTracker
	noopCopyGraphHandler
	noopFileLoadHandler
	noopNodeHandler
	noopManifestPushHandler
	noopManifestIndexHandler
	noopBlobUploadHandler
	noopCheckHandler
}
