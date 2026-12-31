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

package progress

import (
	"errors"
	"io"
)

// Tracker updates the status of a descriptor.
type Tracker interface {
	io.Closer

	// Update updates the status of the descriptor.
	Update(status Status) error

	// Fail marks the descriptor as failed.
	// Fail should return nil on successful failure marking.
	Fail(err error) error
}

// TrackerFunc is an adapter to allow the use of ordinary functions as Trackers.
// If f is a function with the appropriate signature, TrackerFunc(f) is a
// [Tracker] that calls f.
type TrackerFunc func(status Status, err error) error

// Close closes the tracker.
func (f TrackerFunc) Close() error {
	return nil
}

// Update updates the status of the descriptor.
func (f TrackerFunc) Update(status Status) error {
	return f(status, nil)
}

// Fail marks the descriptor as failed.
func (f TrackerFunc) Fail(err error) error {
	return f(Status{}, err)
}

// Start starts tracking the transmission.
func Start(t Tracker) error {
	return t.Update(Status{
		State:  StateInitialized,
		Offset: -1,
	})
}

// Done marks the transmission as complete.
// Done should be called after the transmission is complete.
// Note: Reading all content from the reader does not imply the transmission is
// complete.
func Done(t Tracker) error {
	return t.Update(Status{
		State:  StateTransmitted,
		Offset: -1,
	})
}

// TrackReader bind a reader with a tracker.
func TrackReader(t Tracker, r io.Reader) io.Reader {
	rt := readTracker{
		base:    r,
		tracker: t,
	}
	if _, ok := r.(io.WriterTo); ok {
		return &readTrackerWriteTo{rt}
	}
	return &rt
}

// readTracker tracks the transmission based on the read operation.
type readTracker struct {
	base    io.Reader
	tracker Tracker
	offset  int64
}

// Read reads from the base reader and updates the status.
// On partial read, the tracker treats it as two reads: a successful read with
// status update and a failed read with failure report.
func (rt *readTracker) Read(p []byte) (int, error) {
	n, err := rt.base.Read(p)
	rt.offset += int64(n)
	return n, rt.report(n, rt.offset, err)
}

// report updates the status after n bytes are read up to offset with err, and
// returns the error of the read.
func (rt *readTracker) report(n int, offset int64, err error) error {
	if n > 0 {
		if updateErr := rt.tracker.Update(Status{
			State:  StateTransmitting,
			Offset: offset,
		}); updateErr != nil {
			err = updateErr
		}
	}
	if err != nil && !errors.Is(err, io.EOF) {
		if failErr := rt.tracker.Fail(err); failErr != nil {
			return failErr
		}
	}
	return err
}

// ReadSeekerAt is content that can be read more than once, also at the same
// time, since [io.ReaderAt] does not share an offset.
type ReadSeekerAt interface {
	io.ReadSeeker
	io.ReaderAt
}

// TrackReadSeekerAt binds content that can be read more than once with a
// tracker. The tracked offset follows Seek and ReadAt, so that content that is
// read again is not counted twice.
func TrackReadSeekerAt(t Tracker, r ReadSeekerAt) ReadSeekerAt {
	return &readSeekAtTracker{
		readTracker: readTracker{
			base:    r,
			tracker: t,
		},
		content: r,
	}
}

// readSeekAtTracker is readTracker with Seek and ReadAt support.
type readSeekAtTracker struct {
	readTracker
	content ReadSeekerAt
}

// Seek seeks the base reader and moves the tracked offset.
func (rt *readSeekAtTracker) Seek(offset int64, whence int) (int64, error) {
	n, err := rt.content.Seek(offset, whence)
	if err == nil {
		rt.offset = n
	}
	return n, err
}

// ReadAt reads from the base reader and updates the status. It does not use the
// offset of Read, so it is safe for concurrent use like any [io.ReaderAt].
func (rt *readSeekAtTracker) ReadAt(p []byte, off int64) (int, error) {
	n, err := rt.content.ReadAt(p, off)
	return n, rt.report(n, off+int64(n), err)
}

// readTrackerWriteTo is readTracker with WriteTo support.
type readTrackerWriteTo struct {
	readTracker
}

// WriteTo writes to the base writer and updates the status.
// On partial write, the tracker treats it as two writes: a successful write
// with status update and a failed write with failure report.
func (rt *readTrackerWriteTo) WriteTo(w io.Writer) (int64, error) {
	wt := &writeTracker{
		base:    w,
		tracker: rt.tracker,
		offset:  rt.offset,
	}
	n, err := rt.base.(io.WriterTo).WriteTo(wt)
	rt.offset = wt.offset
	if err != nil && !wt.failed {
		if failErr := rt.tracker.Fail(err); failErr != nil {
			return n, failErr
		}
	}
	return n, err
}

// writeTracker tracks the transmission based on the write operation.
type writeTracker struct {
	base    io.Writer
	tracker Tracker
	offset  int64
	failed  bool
}

// Write writes to the base writer and updates the status.
// On partial write, the tracker treats it as two writes: a successful write
// with status update and a failed write with failure report.
func (wt *writeTracker) Write(p []byte) (int, error) {
	n, err := wt.base.Write(p)
	wt.offset += int64(n)
	if n > 0 {
		if updateErr := wt.tracker.Update(Status{
			State:  StateTransmitting,
			Offset: wt.offset,
		}); updateErr != nil {
			err = updateErr
		}
	}
	if err != nil {
		wt.failed = true
		if failErr := wt.tracker.Fail(err); failErr != nil {
			return n, failErr
		}
	}
	return n, err
}
