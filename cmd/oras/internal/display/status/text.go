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
	"sync"
	"time"

	"oras.land/oras/internal/contentutil"
	"oras.land/oras/internal/descriptor"
	"oras.land/oras/internal/graph"

	"github.com/opencontainers/go-digest"
	ocispec "github.com/opencontainers/image-spec/specs-go/v1"
	"github.com/oras-project/oras-go/v3"
	"github.com/oras-project/oras-go/v3/content"
	sprogress "oras.land/oras/cmd/oras/internal/display/status/progress"
	"oras.land/oras/cmd/oras/internal/display/status/track"
	"oras.land/oras/cmd/oras/internal/output"
)

// pushProgressInterval is how often a blob that is still uploading is
// reported when no TTY is attached to show a progress bar.
var pushProgressInterval = 30 * time.Second

// textCopyStatusHandler handles text status output for a command that copies a
// graph.
type textCopyStatusHandler struct {
	noopTargetTracker

	printer   *output.Printer
	prompts   copyPrompts
	fetcher   content.Fetcher
	committed sync.Map
}

// OnCopySkipped is called when an object already exists.
func (h *textCopyStatusHandler) OnCopySkipped(_ context.Context, desc ocispec.Descriptor) error {
	h.committed.Store(desc.Digest.String(), desc.Annotations[ocispec.AnnotationTitle])
	return h.printer.PrintStatus(desc, h.prompts.exists)
}

// PreCopy implements PreCopy of CopyStatusHandler.
func (h *textCopyStatusHandler) PreCopy(_ context.Context, desc ocispec.Descriptor) error {
	return h.printer.PrintStatus(desc, h.prompts.copying)
}

// PostCopy implements PostCopy of CopyStatusHandler.
func (h *textCopyStatusHandler) PostCopy(ctx context.Context, desc ocispec.Descriptor) error {
	h.committed.Store(desc.Digest.String(), desc.Annotations[ocispec.AnnotationTitle])
	deduplicated, err := graph.FilteredSuccessors(ctx, desc, h.fetcher, DeduplicatedFilter(&h.committed))
	if err != nil {
		return err
	}
	for _, successor := range deduplicated {
		if err = h.printer.PrintStatus(successor, h.prompts.skipped); err != nil {
			return err
		}
	}
	return h.printer.PrintStatus(desc, h.prompts.copied)
}

// TextPushHandler handles text status output for push events.
type TextPushHandler struct {
	textCopyStatusHandler
}

// NewTextPushHandler returns a new handler for push command.
func NewTextPushHandler(printer *output.Printer, fetcher content.Fetcher) PushHandler {
	prompts := pushPrompts
	// unlike the TTY output, the text output shows a deduplicated node as existing
	prompts.skipped = prompts.exists
	return &TextPushHandler{textCopyStatusHandler{printer: printer, prompts: prompts, fetcher: fetcher}}
}

// OnFileLoading is called when a file is being prepared for upload.
func (ph *TextPushHandler) OnFileLoading(name string) error {
	return ph.printer.PrintVerbose("Preparing", name)
}

// OnEmptyArtifact is called when an empty artifact is being uploaded.
func (ph *TextPushHandler) OnEmptyArtifact() error {
	return ph.printer.Println("Uploading empty artifact")
}

// TrackTarget returns a target that periodically reports the blobs that are
// still uploading, so that a slow upload is not mistaken for a hung process.
func (ph *TextPushHandler) TrackTarget(gt oras.GraphTarget) (oras.GraphTarget, StopTrackTargetFunc, error) {
	manager := sprogress.NewPeriodicManager(pushProgressInterval, PushPromptUploading, ph.reportProgress)
	tracked := track.NewTargetWithManager(gt, manager)
	return tracked, tracked.Close, nil
}

// reportProgress prints the progress of a blob that is still uploading. Like
// the upload status, blobs without a title are only printed in verbose mode.
func (ph *TextPushHandler) reportProgress(desc ocispec.Descriptor, line string) error {
	if _, isTitle := descriptor.GetTitleOrMediaType(desc); !isTitle {
		return ph.printer.PrintVerbose(line)
	}
	return ph.printer.Println(line)
}

// NewTextAttachHandler returns a new handler for attach command.
func NewTextAttachHandler(printer *output.Printer, fetcher content.Fetcher) AttachHandler {
	return NewTextPushHandler(printer, fetcher)
}

// TextPullHandler handles text status output for pull events.
type TextPullHandler struct {
	noopTargetTracker

	printer *output.Printer
}

// OnNodeDownloading implements PullHandler.
func (ph *TextPullHandler) OnNodeDownloading(desc ocispec.Descriptor) error {
	return ph.printer.PrintStatus(desc, PullPromptDownloading)
}

// OnNodeDownloaded implements PullHandler.
func (ph *TextPullHandler) OnNodeDownloaded(desc ocispec.Descriptor) error {
	return ph.printer.PrintStatus(desc, PullPromptDownloaded)
}

// OnNodeRestored implements PullHandler.
func (ph *TextPullHandler) OnNodeRestored(desc ocispec.Descriptor) error {
	return ph.printer.PrintStatus(desc, PullPromptRestored)
}

// OnNodeProcessing implements PullHandler.
func (ph *TextPullHandler) OnNodeProcessing(desc ocispec.Descriptor) error {
	return ph.printer.PrintStatus(desc, PullPromptProcessing)
}

// OnNodeSkipped implements PullHandler.
func (ph *TextPullHandler) OnNodeSkipped(desc ocispec.Descriptor) error {
	return ph.printer.PrintStatus(desc, PullPromptSkipped)
}

// NewTextPullHandler returns a new handler for pull command.
func NewTextPullHandler(printer *output.Printer) PullHandler {
	return &TextPullHandler{
		printer: printer,
	}
}

// TextCopyHandler handles text status output for copy events.
type TextCopyHandler struct {
	textCopyStatusHandler
}

// NewTextCopyHandler returns a new handler for cp command.
func NewTextCopyHandler(printer *output.Printer, fetcher content.Fetcher) CopyHandler {
	return &TextCopyHandler{textCopyStatusHandler{printer: printer, prompts: cpPrompts, fetcher: fetcher}}
}

// OnMounted implements OnMounted of CopyHandler.
func (ch *TextCopyHandler) OnMounted(_ context.Context, desc ocispec.Descriptor) error {
	ch.committed.Store(desc.Digest.String(), desc.Annotations[ocispec.AnnotationTitle])
	return ch.printer.PrintStatus(desc, ch.prompts.mounted)
}

// TextBackupHandler handles text status output for backup events.
type TextBackupHandler struct {
	textCopyStatusHandler
}

// NewTextBackupHandler returns a new text handler for backup command.
func NewTextBackupHandler(printer *output.Printer, fetcher content.Fetcher) CopyStatusHandler {
	return &TextBackupHandler{textCopyStatusHandler{printer: printer, prompts: backupPrompts, fetcher: fetcher}}
}

// TextRestoreHandler handles text status output for restore events.
type TextRestoreHandler struct {
	textCopyStatusHandler
}

// NewTextRestoreHandler returns a new text handler for restore command.
func NewTextRestoreHandler(printer *output.Printer, fetcher content.Fetcher) CopyStatusHandler {
	return &TextRestoreHandler{textCopyStatusHandler{printer: printer, prompts: restorePrompts, fetcher: fetcher}}
}

// TrackTarget returns the original target.
func (trh *TextRestoreHandler) TrackTarget(gt oras.GraphTarget) (oras.GraphTarget, StopTrackTargetFunc, error) {
	// artifacts may be restored to different repositories
	trh.fetcher = gt
	return trh.textCopyStatusHandler.TrackTarget(gt)
}

// TextManifestPushHandler handles text status output for manifest push events.
type TextManifestPushHandler struct {
	desc    ocispec.Descriptor
	printer *output.Printer
}

// NewTextManifestPushHandler returns a new handler for manifest push command.
func NewTextManifestPushHandler(printer *output.Printer, desc ocispec.Descriptor) ManifestPushHandler {
	return &TextManifestPushHandler{
		desc:    desc,
		printer: printer,
	}
}

func (mph *TextManifestPushHandler) OnManifestPushSkipped() error {
	return mph.printer.PrintStatus(mph.desc, PushPromptExists)
}

func (mph *TextManifestPushHandler) OnManifestPushing() error {
	return mph.printer.PrintStatus(mph.desc, PushPromptUploading)
}

func (mph *TextManifestPushHandler) OnManifestPushed() error {
	return mph.printer.PrintStatus(mph.desc, PushPromptUploaded)
}

// TextManifestIndexCreateHandler handles text status output for manifest index create events.
type TextManifestIndexCreateHandler struct {
	printer *output.Printer
}

// NewTextManifestIndexCreateHandler returns a new handler for manifest index create command.
func NewTextManifestIndexCreateHandler(printer *output.Printer) ManifestIndexCreateHandler {
	tmich := TextManifestIndexCreateHandler{
		printer: printer,
	}
	return &tmich
}

// OnFetching implements ManifestIndexCreateHandler.
func (mich *TextManifestIndexCreateHandler) OnFetching(source string) error {
	return mich.printer.Println(IndexPromptFetching, source)
}

// OnFetched implements ManifestIndexCreateHandler.
func (mich *TextManifestIndexCreateHandler) OnFetched(ref string, desc ocispec.Descriptor) error {
	if contentutil.IsDigest(ref) {
		return mich.printer.Println(IndexPromptFetched, ref)
	}
	return mich.printer.Println(IndexPromptFetched, desc.Digest, ref)
}

// OnIndexPacked implements ManifestIndexCreateHandler.
func (mich *TextManifestIndexCreateHandler) OnIndexPacked(desc ocispec.Descriptor) error {
	return mich.printer.Println(IndexPromptPacked, descriptor.ShortDigest(desc), ocispec.MediaTypeImageIndex)
}

// OnIndexPushed implements ManifestIndexCreateHandler.
func (mich *TextManifestIndexCreateHandler) OnIndexPushed(path string) error {
	return mich.printer.Println(IndexPromptPushed, path)
}

// TextManifestIndexUpdateHandler handles text status output for manifest index update events.
type TextManifestIndexUpdateHandler struct {
	printer *output.Printer
}

// NewTextManifestIndexUpdateHandler returns a new handler for manifest index create command.
func NewTextManifestIndexUpdateHandler(printer *output.Printer) ManifestIndexUpdateHandler {
	miuh := TextManifestIndexUpdateHandler{
		printer: printer,
	}
	return &miuh
}

// OnFetching implements ManifestIndexUpdateHandler.
func (miuh *TextManifestIndexUpdateHandler) OnFetching(ref string) error {
	return miuh.printer.Println(IndexPromptFetching, ref)
}

// OnFetched implements ManifestIndexUpdateHandler.
func (miuh *TextManifestIndexUpdateHandler) OnFetched(ref string, desc ocispec.Descriptor) error {
	if contentutil.IsDigest(ref) {
		return miuh.printer.Println(IndexPromptFetched, ref)
	}
	return miuh.printer.Println(IndexPromptFetched, desc.Digest, ref)
}

// OnManifestRemoved implements ManifestIndexUpdateHandler.
func (miuh *TextManifestIndexUpdateHandler) OnManifestRemoved(digest digest.Digest) error {
	return miuh.printer.Println(IndexPromptRemoved, digest)
}

// OnManifestAdded implements ManifestIndexUpdateHandler.
func (miuh *TextManifestIndexUpdateHandler) OnManifestAdded(ref string, desc ocispec.Descriptor) error {
	if contentutil.IsDigest(ref) {
		return miuh.printer.Println(IndexPromptAdded, ref)
	}
	return miuh.printer.Println(IndexPromptAdded, desc.Digest, ref)
}

// OnIndexMerged implements ManifestIndexUpdateHandler.
func (miuh *TextManifestIndexUpdateHandler) OnIndexMerged(ref string, desc ocispec.Descriptor) error {
	if contentutil.IsDigest(ref) {
		return miuh.printer.Println(IndexPromptMerged, ref)
	}
	return miuh.printer.Println(IndexPromptMerged, desc.Digest, ref)
}

// OnIndexPacked implements ManifestIndexUpdateHandler.
func (miuh *TextManifestIndexUpdateHandler) OnIndexPacked(desc ocispec.Descriptor) error {
	return miuh.printer.Println(IndexPromptUpdated, desc.Digest)
}

// OnIndexPushed implements ManifestIndexUpdateHandler.
func (miuh *TextManifestIndexUpdateHandler) OnIndexPushed(indexRef string) error {
	return miuh.printer.Println(IndexPromptPushed, indexRef)
}

// TextBlobPushHandler handles text status output for blob push events.
type TextBlobPushHandler struct {
	noopTargetTracker

	desc    ocispec.Descriptor
	printer *output.Printer
}

// NewTextBlobPushHandler returns a new handler for blob push command.
func NewTextBlobPushHandler(printer *output.Printer, desc ocispec.Descriptor) BlobPushHandler {
	return &TextBlobPushHandler{
		desc:    desc,
		printer: printer,
	}
}

// OnBlobExists implements BlobPushHandler.
func (bph *TextBlobPushHandler) OnBlobExists() error {
	return bph.printer.PrintStatus(bph.desc, PushPromptExists)
}

// OnBlobUploading implements BlobPushHandler.
func (bph *TextBlobPushHandler) OnBlobUploading() error {
	return bph.printer.PrintStatus(bph.desc, PushPromptUploading)
}

// OnBlobUploaded implements BlobPushHandler.
func (bph *TextBlobPushHandler) OnBlobUploaded() error {
	return bph.printer.PrintStatus(bph.desc, PushPromptUploaded)
}

// TextCheckHandler handles text status output for check events.
type TextCheckHandler struct {
	printer *output.Printer

	mu sync.Mutex
	// printed holds the digests that have a status line. A node that is checked
	// again, such as a blob shared by several tags, is not printed again.
	printed map[digest.Digest]bool
}

// NewTextCheckHandler returns a new handler for check status events.
func NewTextCheckHandler(printer *output.Printer) CheckHandler {
	return &TextCheckHandler{printer: printer, printed: make(map[digest.Digest]bool)}
}

// TrackSource returns the source as is, since the status is printed as lines.
func (*TextCheckHandler) TrackSource(src content.ReadOnlyStorage) (content.ReadOnlyStorage, StopTrackSourceFunc, error) {
	return src, discardStopTrack, nil
}

// OnCheckSkipped implements CheckHandler.
func (h *TextCheckHandler) OnCheckSkipped(_ context.Context, desc ocispec.Descriptor) error {
	return h.printOnce(desc, CheckPromptVerified)
}

// OnCheckSwept implements CheckHandler. Swept blobs are not nodes of the
// artifact, so no line is printed for them.
func (*TextCheckHandler) OnCheckSwept(_ context.Context, _ ocispec.Descriptor) error {
	return nil
}

// PreCheck implements CheckHandler.
func (*TextCheckHandler) PreCheck(_ context.Context, _ ocispec.Descriptor) error {
	return nil
}

// PostCheck implements CheckHandler.
func (h *TextCheckHandler) PostCheck(_ context.Context, desc ocispec.Descriptor, checkErr error) error {
	if checkErr != nil {
		return h.printOnce(desc, CheckPromptFailed)
	}
	return h.printOnce(desc, CheckPromptVerified)
}

// printOnce prints the status of a digest the first time it is seen.
func (h *TextCheckHandler) printOnce(desc ocispec.Descriptor, state string) error {
	if desc.Digest != "" {
		h.mu.Lock()
		seen := h.printed[desc.Digest]
		h.printed[desc.Digest] = true
		h.mu.Unlock()
		if seen {
			return nil
		}
	}
	return h.printer.PrintStatus(desc, state)
}
