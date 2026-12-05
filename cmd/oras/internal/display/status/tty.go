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
	"errors"
	"io"
	"os"
	"sync"

	sprogress "oras.land/oras/cmd/oras/internal/display/status/progress"
	"oras.land/oras/internal/graph"

	"github.com/opencontainers/go-digest"
	ocispec "github.com/opencontainers/image-spec/specs-go/v1"
	"github.com/oras-project/oras-go/v3"
	"github.com/oras-project/oras-go/v3/content"
	"oras.land/oras/cmd/oras/internal/display/status/track"
	"oras.land/oras/internal/progress"
)

var errTrackingNotStarted = errors.New("status tracking has not started")

// errCheckStopped is recorded on a row that was still open when the check
// ended. Closing it without Fail would draw a check mark.
var errCheckStopped = errors.New("check stopped before it finished")

func reportTracked(tracked track.GraphTarget, desc ocispec.Descriptor, state progress.State) error {
	if tracked == nil {
		return errTrackingNotStarted
	}
	return tracked.Report(desc, state)
}

func closeTracked(tracked track.GraphTarget) error {
	if tracked == nil {
		return errTrackingNotStarted
	}
	return tracked.Close()
}

func reportSkippedSuccessors(ctx context.Context, fetcher content.Fetcher, tracked track.GraphTarget, committed *sync.Map, desc ocispec.Descriptor) error {
	committed.Store(desc.Digest.String(), desc.Annotations[ocispec.AnnotationTitle])
	successors, err := graph.FilteredSuccessors(ctx, desc, fetcher, DeduplicatedFilter(committed))
	if err != nil {
		return err
	}
	if tracked == nil {
		return errTrackingNotStarted
	}
	for _, successor := range successors {
		if err = tracked.Report(successor, progress.StateSkipped); err != nil {
			return err
		}
	}
	return nil
}

// TTYPushHandler handles TTY status output for push command.
type TTYPushHandler struct {
	tty       *os.File
	tracked   track.GraphTarget
	committed *sync.Map
	fetcher   content.Fetcher
}

// NewTTYPushHandler returns a new handler for push status events.
func NewTTYPushHandler(tty *os.File, fetcher content.Fetcher) PushHandler {
	return &TTYPushHandler{
		tty:       tty,
		fetcher:   fetcher,
		committed: &sync.Map{},
	}
}

// OnFileLoading is called before loading a file.
func (ph *TTYPushHandler) OnFileLoading(_ string) error {
	return nil
}

// OnEmptyArtifact is called when no file is loaded for an artifact push.
func (ph *TTYPushHandler) OnEmptyArtifact() error {
	return nil
}

// TrackTarget returns a tracked target.
func (ph *TTYPushHandler) TrackTarget(gt oras.GraphTarget) (oras.GraphTarget, StopTrackTargetFunc, error) {
	prompt := map[progress.State]string{
		progress.StateInitialized:  PushPromptUploading,
		progress.StateTransmitting: PushPromptUploading,
		progress.StateTransmitted:  PushPromptUploaded,
		progress.StateExists:       PushPromptExists,
		progress.StateSkipped:      PushPromptSkipped,
	}
	tracked, err := track.NewTarget(gt, prompt, ph.tty)
	if err != nil {
		return nil, nil, err
	}
	ph.tracked = tracked
	return tracked, tracked.Close, nil
}

// OnCopySkipped is called when an object already exists.
func (ph *TTYPushHandler) OnCopySkipped(_ context.Context, desc ocispec.Descriptor) error {
	ph.committed.Store(desc.Digest.String(), desc.Annotations[ocispec.AnnotationTitle])
	return reportTracked(ph.tracked, desc, progress.StateExists)
}

// PreCopy implements PreCopy of CopyHandler.
func (ph *TTYPushHandler) PreCopy(_ context.Context, _ ocispec.Descriptor) error {
	return nil
}

// PostCopy implements PostCopy of CopyHandler.
func (ph *TTYPushHandler) PostCopy(ctx context.Context, desc ocispec.Descriptor) error {
	return reportSkippedSuccessors(ctx, ph.fetcher, ph.tracked, ph.committed, desc)
}

// NewTTYAttachHandler returns a new handler for attach status events.
func NewTTYAttachHandler(tty *os.File, fetcher content.Fetcher) AttachHandler {
	return NewTTYPushHandler(tty, fetcher)
}

// TTYPullHandler handles TTY status output for pull events.
type TTYPullHandler struct {
	tty     *os.File
	tracked track.GraphTarget
}

// NewTTYPullHandler returns a new handler for Pull status events.
func NewTTYPullHandler(tty *os.File) PullHandler {
	return &TTYPullHandler{
		tty: tty,
	}
}

// OnNodeDownloading implements PullHandler.
func (ph *TTYPullHandler) OnNodeDownloading(_ ocispec.Descriptor) error {
	return nil
}

// OnNodeDownloaded implements PullHandler.
func (ph *TTYPullHandler) OnNodeDownloaded(_ ocispec.Descriptor) error {
	return nil
}

// OnNodeProcessing implements PullHandler.
func (ph *TTYPullHandler) OnNodeProcessing(_ ocispec.Descriptor) error {
	return nil
}

// OnNodeRestored implements PullHandler.
func (ph *TTYPullHandler) OnNodeRestored(desc ocispec.Descriptor) error {
	return reportTracked(ph.tracked, desc, progress.StateRestored)
}

// OnNodeSkipped implements PullHandler.
func (ph *TTYPullHandler) OnNodeSkipped(desc ocispec.Descriptor) error {
	return reportTracked(ph.tracked, desc, progress.StateSkipped)
}

// TrackTarget returns a tracked target.
func (ph *TTYPullHandler) TrackTarget(gt oras.GraphTarget) (oras.GraphTarget, StopTrackTargetFunc, error) {
	prompt := map[progress.State]string{
		progress.StateInitialized:  PullPromptDownloading,
		progress.StateTransmitting: PullPromptDownloading,
		progress.StateTransmitted:  PullPromptPulled,
		progress.StateSkipped:      PullPromptSkipped,
		progress.StateRestored:     PullPromptRestored,
	}
	tracked, err := track.NewTarget(gt, prompt, ph.tty)
	if err != nil {
		return nil, nil, err
	}
	ph.tracked = tracked
	return tracked, tracked.Close, nil
}

// TTYCopyHandler handles tty status output for copy events.
type TTYCopyHandler struct {
	tty       *os.File
	committed sync.Map
	tracked   track.GraphTarget
	fetcher   content.Fetcher
}

// NewTTYCopyHandler returns a new handler for copy command.
func NewTTYCopyHandler(tty *os.File, fetcher content.Fetcher) CopyHandler {
	return &TTYCopyHandler{
		tty:     tty,
		fetcher: fetcher,
	}
}

// StartTracking returns a tracked target from a graph target.
func (ch *TTYCopyHandler) StartTracking(gt oras.GraphTarget) (oras.GraphTarget, error) {
	prompt := map[progress.State]string{
		progress.StateInitialized:  copyPromptCopying,
		progress.StateTransmitting: copyPromptCopying,
		progress.StateTransmitted:  copyPromptCopied,
		progress.StateExists:       copyPromptExists,
		progress.StateSkipped:      copyPromptSkipped,
		progress.StateMounted:      copyPromptMounted,
	}
	var err error
	ch.tracked, err = track.NewTarget(gt, prompt, ch.tty)
	if err != nil {
		return nil, err
	}
	return ch.tracked, err
}

// StopTracking ends the copy tracking for the target.
func (ch *TTYCopyHandler) StopTracking() error {
	return closeTracked(ch.tracked)
}

// OnCopySkipped is called when an object already exists.
func (ch *TTYCopyHandler) OnCopySkipped(_ context.Context, desc ocispec.Descriptor) error {
	ch.committed.Store(desc.Digest.String(), desc.Annotations[ocispec.AnnotationTitle])
	return reportTracked(ch.tracked, desc, progress.StateExists)
}

// PreCopy implements PreCopy of CopyHandler.
func (ch *TTYCopyHandler) PreCopy(context.Context, ocispec.Descriptor) error {
	return nil
}

// PostCopy implements PostCopy of CopyHandler.
func (ch *TTYCopyHandler) PostCopy(ctx context.Context, desc ocispec.Descriptor) error {
	return reportSkippedSuccessors(ctx, ch.fetcher, ch.tracked, &ch.committed, desc)
}

// OnMounted implements OnMounted of CopyHandler.
func (ch *TTYCopyHandler) OnMounted(_ context.Context, desc ocispec.Descriptor) error {
	ch.committed.Store(desc.Digest.String(), desc.Annotations[ocispec.AnnotationTitle])
	return reportTracked(ch.tracked, desc, progress.StateMounted)
}

// TTYBackupHandler handles tty status output for backup events.
type TTYBackupHandler struct {
	tty       *os.File
	committed *sync.Map
	tracked   track.GraphTarget
	fetcher   content.Fetcher
}

// NewTTYBackupHandler returns a new handler for backup command.
func NewTTYBackupHandler(tty *os.File, fetcher content.Fetcher) BackupHandler {
	return &TTYBackupHandler{
		tty:       tty,
		committed: &sync.Map{},
		fetcher:   fetcher,
	}
}

// StartTracking returns a tracked target from a graph target.
func (bh *TTYBackupHandler) StartTracking(gt oras.GraphTarget) (oras.GraphTarget, error) {
	prompts := map[progress.State]string{
		progress.StateInitialized:  backupPromptPulling,
		progress.StateTransmitting: backupPromptPulling,
		progress.StateTransmitted:  backupPromptPulled,
		progress.StateExists:       backupPromptExists,
		progress.StateSkipped:      backupPromptSkipped,
	}

	var err error
	bh.tracked, err = track.NewTarget(gt, prompts, bh.tty)
	if err != nil {
		return nil, err
	}
	return bh.tracked, err
}

// StopTracking ends the backup tracking for the target.
func (bh *TTYBackupHandler) StopTracking() error {
	return closeTracked(bh.tracked)
}

// OnCopySkipped implements OnCopySkipped of BackupHandler.
func (bh *TTYBackupHandler) OnCopySkipped(_ context.Context, desc ocispec.Descriptor) error {
	bh.committed.Store(desc.Digest.String(), desc.Annotations[ocispec.AnnotationTitle])
	return reportTracked(bh.tracked, desc, progress.StateExists)
}

// PreCopy implements PreCopy of BackupHandler.
func (bh *TTYBackupHandler) PreCopy(_ context.Context, _ ocispec.Descriptor) error {
	return nil
}

// PostCopy implements PostCopy of BackupHandler.
func (bh *TTYBackupHandler) PostCopy(ctx context.Context, desc ocispec.Descriptor) error {
	return reportSkippedSuccessors(ctx, bh.fetcher, bh.tracked, bh.committed, desc)
}

// TTYRestoreHandler handles tty status output for restore events.
type TTYRestoreHandler struct {
	tty       *os.File
	committed *sync.Map
	tracked   track.GraphTarget
	fetcher   content.Fetcher
}

// NewTTYRestoreHandler returns a new handler for restore command.
func NewTTYRestoreHandler(tty *os.File, fetcher content.Fetcher) RestoreHandler {
	return &TTYRestoreHandler{
		tty:       tty,
		committed: &sync.Map{},
		fetcher:   fetcher,
	}
}

// StartTracking returns a tracked target from a graph target.
func (rh *TTYRestoreHandler) StartTracking(gt oras.GraphTarget) (oras.GraphTarget, error) {
	prompts := map[progress.State]string{
		progress.StateInitialized:  restorePromptPushing,
		progress.StateTransmitting: restorePromptPushing,
		progress.StateTransmitted:  restorePromptPushed,
		progress.StateExists:       restorePromptExists,
		progress.StateSkipped:      restorePromptSkipped,
	}

	var err error
	rh.tracked, err = track.NewTarget(gt, prompts, rh.tty)
	if err != nil {
		return nil, err
	}
	// artifacts may be restored to different repositories
	rh.fetcher = gt
	return rh.tracked, err
}

// StopTracking ends the restore tracking for the target.
func (rh *TTYRestoreHandler) StopTracking() error {
	return closeTracked(rh.tracked)
}

// OnCopySkipped implements OnCopySkipped of RestoreHandler.
func (rh *TTYRestoreHandler) OnCopySkipped(_ context.Context, desc ocispec.Descriptor) error {
	rh.committed.Store(desc.Digest.String(), desc.Annotations[ocispec.AnnotationTitle])
	return reportTracked(rh.tracked, desc, progress.StateExists)
}

// PreCopy implements PreCopy of RestoreHandler.
func (rh *TTYRestoreHandler) PreCopy(_ context.Context, _ ocispec.Descriptor) error {
	return nil
}

// PostCopy implements PostCopy of RestoreHandler.
func (rh *TTYRestoreHandler) PostCopy(ctx context.Context, desc ocispec.Descriptor) error {
	return reportSkippedSuccessors(ctx, rh.fetcher, rh.tracked, rh.committed, desc)
}

// TTYBlobPushHandler handles tty status output for blob push events.
type TTYBlobPushHandler struct {
	desc    ocispec.Descriptor
	tty     *os.File
	tracked track.GraphTarget
}

// NewTTYBlobPushHandler returns a new handler for blob push command.
func NewTTYBlobPushHandler(tty *os.File, desc ocispec.Descriptor) BlobPushHandler {
	return &TTYBlobPushHandler{
		tty:  tty,
		desc: desc,
	}
}

// StartTracking returns a tracked target from a graph target.
func (bph *TTYBlobPushHandler) StartTracking(gt oras.GraphTarget) (oras.GraphTarget, error) {
	prompt := map[progress.State]string{
		progress.StateInitialized:  PushPromptUploading,
		progress.StateTransmitting: PushPromptUploading,
		progress.StateTransmitted:  PushPromptUploaded,
		progress.StateExists:       PushPromptExists,
	}
	tracked, err := track.NewTarget(gt, prompt, bph.tty)
	if err != nil {
		return nil, err
	}
	bph.tracked = tracked
	return bph.tracked, nil
}

// StopTracking ends the blob push tracking for the target.
func (bph *TTYBlobPushHandler) StopTracking() error {
	return closeTracked(bph.tracked)
}

// OnBlobExists implements BlobPushHandler.
func (bph *TTYBlobPushHandler) OnBlobExists() error {
	return reportTracked(bph.tracked, bph.desc, progress.StateExists)
}

// OnBlobUploading implements BlobPushHandler.
func (bph *TTYBlobPushHandler) OnBlobUploading() error {
	return nil
}

// OnBlobUploaded implements BlobPushHandler.
func (bph *TTYBlobPushHandler) OnBlobUploaded() error {
	return nil
}

// TTYCheckHandler handles TTY status output for check events.
type TTYCheckHandler struct {
	tty *os.File

	mu sync.Mutex
	// manager is set when tracking starts.
	manager progress.Manager
	// rows are the nodes being checked, by digest.
	rows map[digest.Digest]*checkRow
	// shown holds the digests that have had a row.
	shown   map[digest.Digest]bool
	stopped bool
}

// trackedCheckSource reports the reads of the nodes being checked.
type trackedCheckSource struct {
	content.ReadOnlyStorage
	handler *TTYCheckHandler
}

// checkRow is the tracker of a node being checked.
type checkRow struct {
	tracker progress.Tracker
	// reading is true once the body of the node is wrapped. A second read of
	// the same node, as for an empty index, is not counted again.
	reading bool
}

// NewTTYCheckHandler returns a new handler for check status events.
func NewTTYCheckHandler(tty *os.File) CheckHandler {
	return &TTYCheckHandler{
		tty:   tty,
		rows:  make(map[digest.Digest]*checkRow),
		shown: make(map[digest.Digest]bool),
	}
}

// TrackSource returns a source whose reads of the nodes being checked are
// reported as progress.
func (h *TTYCheckHandler) TrackSource(src content.ReadOnlyStorage) (content.ReadOnlyStorage, StopTrackSourceFunc, error) {
	manager, err := sprogress.NewManager(h.tty, map[progress.State]string{
		progress.StateInitialized:  CheckPromptChecking,
		progress.StateTransmitting: CheckPromptChecking,
		progress.StateTransmitted:  CheckPromptChecked,
	})
	if err != nil {
		return nil, nil, err
	}
	h.mu.Lock()
	h.manager = manager
	h.mu.Unlock()
	return &trackedCheckSource{ReadOnlyStorage: src, handler: h}, h.stop, nil
}

// OnCheckSkipped implements CheckHandler.
func (h *TTYCheckHandler) OnCheckSkipped(_ context.Context, desc ocispec.Descriptor) error {
	h.mu.Lock()
	if h.shown[desc.Digest] {
		h.mu.Unlock()
		return nil
	}
	row, err := h.open(desc)
	delete(h.rows, desc.Digest)
	h.mu.Unlock()
	if err != nil {
		return err
	}
	return finishRow(row, nil)
}

// OnCheckSwept implements CheckHandler. The blob gets a checked row.
func (h *TTYCheckHandler) OnCheckSwept(ctx context.Context, desc ocispec.Descriptor) error {
	return h.OnCheckSkipped(ctx, desc)
}

// PreCheck implements CheckHandler.
func (h *TTYCheckHandler) PreCheck(_ context.Context, desc ocispec.Descriptor) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	_, err := h.open(desc)
	return err
}

// PostCheck implements CheckHandler. A node that was checked again starts
// another row, so a later successful read does not hide an earlier failure.
func (h *TTYCheckHandler) PostCheck(_ context.Context, desc ocispec.Descriptor, checkErr error) error {
	h.mu.Lock()
	row, err := h.open(desc)
	delete(h.rows, desc.Digest)
	h.mu.Unlock()
	if err != nil {
		return err
	}
	return finishRow(row, checkErr)
}

// Fetch fetches the content of target and reports the progress of reading it.
func (s *trackedCheckSource) Fetch(ctx context.Context, target ocispec.Descriptor) (io.ReadCloser, error) {
	rc, err := s.ReadOnlyStorage.Fetch(ctx, target)
	if err != nil {
		return nil, err
	}
	s.handler.mu.Lock()
	row, ok := s.handler.rows[target.Digest]
	wrap := ok && !row.reading
	if wrap {
		row.reading = true
	}
	s.handler.mu.Unlock()
	if !wrap {
		return rc, nil
	}
	return struct {
		io.Reader
		io.Closer
	}{
		// A display failure must not fail a node whose bytes were read.
		Reader: progress.TrackReader(displayTracker{row.tracker}, rc),
		Closer: rc,
	}, nil
}

// open returns the row of desc and starts it if it is not open. h.mu must be
// held.
func (h *TTYCheckHandler) open(desc ocispec.Descriptor) (*checkRow, error) {
	if row, ok := h.rows[desc.Digest]; ok {
		return row, nil
	}
	if h.stopped {
		return nil, errCheckStopped
	}
	if h.manager == nil {
		return nil, errTrackingNotStarted
	}
	tracker, err := h.manager.Track(desc)
	if err != nil {
		return nil, err
	}
	if err := progress.Start(tracker); err != nil {
		_ = tracker.Close()
		return nil, err
	}
	row := &checkRow{tracker: tracker}
	h.rows[desc.Digest] = row
	h.shown[desc.Digest] = true
	return row, nil
}

// stop fails the rows that are still open, closes them, and only then closes
// the manager. Closing the manager while a tracker is open waits forever.
func (h *TTYCheckHandler) stop() error {
	h.mu.Lock()
	if h.stopped {
		h.mu.Unlock()
		return nil
	}
	h.stopped = true
	open := make([]*checkRow, 0, len(h.rows))
	for _, row := range h.rows {
		open = append(open, row)
	}
	clear(h.rows)
	manager := h.manager
	h.mu.Unlock()

	var first error
	for _, row := range open {
		if err := row.tracker.Fail(errCheckStopped); err != nil && first == nil {
			first = err
		}
		if err := row.tracker.Close(); err != nil && first == nil {
			first = err
		}
	}
	if manager != nil {
		if err := manager.Close(); err != nil && first == nil {
			first = err
		}
	}
	return first
}

// finishRow marks a row as checked, or as failed, and closes it.
func finishRow(row *checkRow, checkErr error) error {
	if checkErr != nil {
		if err := row.tracker.Fail(checkErr); err != nil {
			return err
		}
	} else if err := progress.Done(row.tracker); err != nil {
		return err
	}
	return row.tracker.Close()
}
