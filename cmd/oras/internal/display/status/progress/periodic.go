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
	"fmt"
	"sync"
	"time"

	ocispec "github.com/opencontainers/image-spec/specs-go/v1"
	"oras.land/oras/cmd/oras/internal/display/status/progress/humanize"
	"oras.land/oras/internal/descriptor"
	"oras.land/oras/internal/progress"
)

// ReportFunc receives the periodic status line of a descriptor that is still
// being transmitted.
type ReportFunc func(desc ocispec.Descriptor, line string) error

// periodicManager prints a status line at a fixed interval for each
// descriptor that has been transmitting for at least one interval. It is for
// output without a TTY, where a progress bar cannot be drawn, so that a long
// transfer is not mistaken for a hung process.
type periodicManager struct {
	interval time.Duration
	prompt   string
	report   ReportFunc
	now      func() time.Time

	lock     sync.Mutex
	trackers []*periodicTracker
	closed   bool

	stop chan struct{}
	done chan struct{}

	// afterTick is called after each tick has been handled. It is for tests.
	afterTick func()
}

// NewPeriodicManager returns a progress manager that calls report every
// interval for each descriptor still being transmitted. prompt starts each
// line, e.g. "Uploading".
func NewPeriodicManager(interval time.Duration, prompt string, report ReportFunc) progress.Manager {
	ticker := time.NewTicker(interval)
	m := newPeriodicManager(interval, prompt, report, time.Now, ticker.C)
	go func() {
		<-m.done
		ticker.Stop()
	}()
	return m
}

func newPeriodicManager(interval time.Duration, prompt string, report ReportFunc, now func() time.Time, tick <-chan time.Time) *periodicManager {
	m := &periodicManager{
		interval: interval,
		prompt:   prompt,
		report:   report,
		now:      now,
		stop:     make(chan struct{}),
		done:     make(chan struct{}),
	}
	go func() {
		defer close(m.done)
		for {
			select {
			case <-m.stop:
				return
			case <-tick:
				m.print()
				if m.afterTick != nil {
					m.afterTick()
				}
			}
		}
	}()
	return m
}

// Track starts tracking the progress of a descriptor.
func (m *periodicManager) Track(desc ocispec.Descriptor) (progress.Tracker, error) {
	m.lock.Lock()
	defer m.lock.Unlock()
	if m.closed {
		return nil, errManagerStopped
	}
	t := &periodicTracker{
		manager: m,
		desc:    desc,
		start:   m.now(),
	}
	m.trackers = append(m.trackers, t)
	return t, nil
}

// Close stops the periodic output. It is safe to call more than once.
func (m *periodicManager) Close() error {
	m.lock.Lock()
	if m.closed {
		m.lock.Unlock()
		return nil
	}
	m.closed = true
	m.lock.Unlock()
	close(m.stop)
	<-m.done
	return nil
}

// print reports every descriptor that has been transmitting for at least one
// interval.
func (m *periodicManager) print() {
	type line struct {
		desc ocispec.Descriptor
		text string
	}
	var lines []line
	now := m.now()

	m.lock.Lock()
	for _, t := range m.trackers {
		if desc, text, ok := t.line(now); ok {
			lines = append(lines, line{desc, text})
		}
	}
	m.lock.Unlock()

	// report outside the lock so that slow output does not block tracking.
	for _, l := range lines {
		_ = m.report(l.desc, l.text)
	}
}

type periodicTracker struct {
	manager *periodicManager
	start   time.Time

	lock         sync.Mutex
	desc         ocispec.Descriptor
	offset       int64
	transmitting bool
}

// Update updates the status of the descriptor.
func (t *periodicTracker) Update(status progress.Status) error {
	t.lock.Lock()
	defer t.lock.Unlock()
	if status.Descriptor != nil {
		t.desc = *status.Descriptor
	}
	switch status.State {
	case progress.StateInitialized, progress.StateTransmitting:
		t.transmitting = true
		if status.Offset >= 0 {
			t.offset = status.Offset
		}
	default:
		// transmitted, exists, skipped, mounted or restored
		t.transmitting = false
	}
	return nil
}

// Fail marks the descriptor as failed.
func (t *periodicTracker) Fail(error) error {
	t.lock.Lock()
	defer t.lock.Unlock()
	t.transmitting = false
	return nil
}

// Close stops reporting the descriptor.
func (t *periodicTracker) Close() error {
	t.lock.Lock()
	defer t.lock.Unlock()
	t.transmitting = false
	return nil
}

// line returns the descriptor and status line of a descriptor that is still
// transmitting and has been for at least one interval.
func (t *periodicTracker) line(now time.Time) (ocispec.Descriptor, string, bool) {
	t.lock.Lock()
	defer t.lock.Unlock()
	elapsed := now.Sub(t.start)
	if !t.transmitting || elapsed < t.manager.interval {
		return ocispec.Descriptor{}, "", false
	}
	// A retried chunk is read again, so the offset can exceed the size.
	offset := t.offset
	if t.desc.Size > 0 && offset > t.desc.Size {
		offset = t.desc.Size
	}
	// A blob streamed from stdin has no digest or size until it is uploaded.
	text := t.manager.prompt
	if shortDigest := descriptor.ShortDigest(t.desc); shortDigest != "" {
		text += " " + shortDigest
	}
	name, _ := descriptor.GetTitleOrMediaType(t.desc)
	text += fmt.Sprintf(" %s  %s", name, formatBytes(offset))
	if t.desc.Size >= 0 {
		text += " / " + formatBytes(t.desc.Size)
	}
	if seconds := elapsed.Seconds(); seconds > 0 {
		text += fmt.Sprintf("  %s/s", formatBytes(int64(float64(offset)/seconds)))
	}
	return t.desc, text + "  elapsed " + humanize.FormatDuration(elapsed), true
}

func formatBytes(n int64) string {
	b := humanize.ToBytes(n)
	return fmt.Sprintf("%g %s", b.Size, b.Unit)
}
