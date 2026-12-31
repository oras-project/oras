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

package track

import (
	"io"
	"reflect"

	ocispec "github.com/opencontainers/image-spec/specs-go/v1"
	"oras.land/oras/cmd/oras/internal/display/status/console"
	sprogress "oras.land/oras/cmd/oras/internal/display/status/progress"
	"oras.land/oras/internal/progress"
)

// Reader is a tracked io.Reader.
type Reader struct {
	io.Reader
	tracker progress.Tracker
	manager progress.Manager
}

// NewReader returns a new reader with tracked progress.
func NewReader(r io.Reader, descriptor ocispec.Descriptor, actionPrompt string, donePrompt string, tty console.Terminal) (*Reader, error) {
	prompt := map[progress.State]string{
		progress.StateInitialized:  actionPrompt,
		progress.StateTransmitting: actionPrompt,
		progress.StateTransmitted:  donePrompt,
	}

	manager, err := sprogress.NewManager(tty, prompt)
	if err != nil {
		return nil, err
	}
	return newReader(r, descriptor, manager)
}

func newReader(r io.Reader, descriptor ocispec.Descriptor, manager progress.Manager) (*Reader, error) {
	tracker, err := manager.Track(descriptor)
	if err != nil {
		return nil, err
	}

	var tracked io.Reader
	if rereadable, ok := unwrapNopCloser(r).(progress.ReadSeekerAt); ok {
		tracked = progress.TrackReadSeekerAt(tracker, rereadable)
	} else {
		tracked = progress.TrackReader(tracker, r)
	}
	return &Reader{
		Reader:  tracked,
		tracker: tracker,
		manager: manager,
	}, nil
}

// content returns the tracked content to push. It keeps io.Seeker and
// io.ReaderAt if the content being tracked has both, because a remote
// repository retries the upload of a blob only if it can read the content again.
//
// Content with io.Seeker alone, like a blob fetched from a registry, is not
// exposed as seekable: the failed upload may still be reading it when the retry
// seeks back, and both would share one offset.
func (r *Reader) content() io.Reader {
	if rereadable, ok := r.Reader.(progress.ReadSeekerAt); ok {
		return rereadable
	}
	return r
}

// Types returned by [io.NopCloser].
var (
	nopCloserType         = reflect.TypeOf(io.NopCloser(nil))
	nopCloserWriterToType = reflect.TypeOf(io.NopCloser(struct {
		io.Reader
		io.WriterTo
	}{}))
)

// unwrapNopCloser returns the reader wrapped by [io.NopCloser], which hides
// that in-memory content can be read again. net/http and oras-go unwrap it too.
func unwrapNopCloser(r io.Reader) io.Reader {
	switch reflect.TypeOf(r) {
	case nopCloserType, nopCloserWriterToType:
		return reflect.ValueOf(r).Field(0).Interface().(io.Reader)
	default:
		return r
	}
}

// Tracker returns the progress tracker.
func (r *Reader) Tracker() progress.Tracker {
	return r.tracker
}

// StopTracker stops the messenger channel.
func (r *Reader) StopTracker() {
	_ = r.tracker.Close()
}

// StopManager stops the messenger channel and related manager.
func (r *Reader) StopManager() {
	_ = r.tracker.Close()
	_ = r.manager.Close()
}
