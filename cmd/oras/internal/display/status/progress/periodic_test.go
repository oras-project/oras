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
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/opencontainers/go-digest"
	ocispec "github.com/opencontainers/image-spec/specs-go/v1"
	"oras.land/oras/internal/descriptor"
	"oras.land/oras/internal/progress"
)

type periodicFixture struct {
	manager *periodicManager
	tick    chan time.Time
	lock    sync.Mutex
	now     time.Time
	lines   []string
	handled chan struct{}
}

const testInterval = 30 * time.Second

func newPeriodicFixture(t *testing.T) *periodicFixture {
	t.Helper()
	f := &periodicFixture{
		tick:    make(chan time.Time),
		now:     time.Unix(1000, 0),
		handled: make(chan struct{}),
	}
	f.manager = newPeriodicManager(testInterval, "Uploading", func(_ ocispec.Descriptor, line string) error {
		f.lock.Lock()
		f.lines = append(f.lines, line)
		f.lock.Unlock()
		return nil
	}, func() time.Time {
		f.lock.Lock()
		defer f.lock.Unlock()
		return f.now
	}, f.tick)
	f.manager.afterTick = func() { f.handled <- struct{}{} }
	t.Cleanup(func() { _ = f.manager.Close() })
	return f
}

func (f *periodicFixture) advance(d time.Duration) {
	f.lock.Lock()
	f.now = f.now.Add(d)
	f.lock.Unlock()
}

// fire delivers one tick and waits until the tick has been handled.
func (f *periodicFixture) fire() {
	f.tick <- time.Time{}
	<-f.handled
}

func (f *periodicFixture) reported() []string {
	f.lock.Lock()
	defer f.lock.Unlock()
	return append([]string(nil), f.lines...)
}

func testDesc(title string, size int64) ocispec.Descriptor {
	desc := ocispec.Descriptor{
		MediaType: "application/vnd.test.layer",
		Digest:    digest.FromString(title),
		Size:      size,
	}
	if title != "" {
		desc.Annotations = map[string]string{ocispec.AnnotationTitle: title}
	}
	return desc
}

func Test_periodicManager_reportsTransmittingAfterInterval(t *testing.T) {
	f := newPeriodicFixture(t)
	desc := testDesc("sst.sif", 4<<30)
	tracker, err := f.manager.Track(desc)
	if err != nil {
		t.Fatal(err)
	}
	if err := tracker.Update(progress.Status{State: progress.StateTransmitting, Offset: 1 << 30}); err != nil {
		t.Fatal(err)
	}

	// too early: the blob has not been uploading for a full interval
	f.advance(10 * time.Second)
	f.fire()
	if got := f.reported(); len(got) != 0 {
		t.Fatalf("reported %q before the interval elapsed", got)
	}

	f.advance(110 * time.Second)
	f.fire()
	got := f.reported()
	if len(got) != 1 {
		t.Fatalf("reported %d lines, want 1: %q", len(got), got)
	}
	for _, want := range []string{
		"Uploading " + descriptor.ShortDigest(desc) + " sst.sif",
		"1 GB / 4 GB",
		"MB/s",
		"elapsed 2m0s",
	} {
		if !strings.Contains(got[0], want) {
			t.Errorf("line %q does not contain %q", got[0], want)
		}
	}
}

func Test_periodicManager_stopsReportingFinishedDescriptors(t *testing.T) {
	tests := []struct {
		name   string
		finish func(progress.Tracker) error
	}{
		{"transmitted", func(tr progress.Tracker) error { return progress.Done(tr) }},
		{"exists", func(tr progress.Tracker) error {
			return tr.Update(progress.Status{State: progress.StateExists, Offset: -1})
		}},
		{"failed", func(tr progress.Tracker) error { return tr.Fail(errors.New("boom")) }},
		{"closed", func(tr progress.Tracker) error { return tr.Close() }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newPeriodicFixture(t)
			tracker, err := f.manager.Track(testDesc("a", 100))
			if err != nil {
				t.Fatal(err)
			}
			if err := progress.Start(tracker); err != nil {
				t.Fatal(err)
			}
			if err := tt.finish(tracker); err != nil {
				t.Fatal(err)
			}
			f.advance(time.Minute)
			f.fire()
			if got := f.reported(); len(got) != 0 {
				t.Errorf("reported %q for a finished descriptor", got)
			}
		})
	}
}

func Test_periodicManager_clampsOffsetToSize(t *testing.T) {
	f := newPeriodicFixture(t)
	tracker, err := f.manager.Track(testDesc("a", 100))
	if err != nil {
		t.Fatal(err)
	}
	// a retried chunk is read again, so the offset can pass the size
	if err := tracker.Update(progress.Status{State: progress.StateTransmitting, Offset: 250}); err != nil {
		t.Fatal(err)
	}
	f.advance(time.Minute)
	f.fire()
	got := f.reported()
	if len(got) != 1 || !strings.Contains(got[0], "100 B / 100 B") {
		t.Errorf("reported %q, want the offset clamped to the size", got)
	}
}

func Test_periodicManager_usesFinalDescriptor(t *testing.T) {
	f := newPeriodicFixture(t)
	tracker, err := f.manager.Track(testDesc("", 0))
	if err != nil {
		t.Fatal(err)
	}
	final := testDesc("", 2048)
	if err := tracker.Update(progress.Status{State: progress.StateTransmitting, Offset: 1024, Descriptor: &final}); err != nil {
		t.Fatal(err)
	}
	f.advance(time.Minute)
	f.fire()
	got := f.reported()
	if len(got) != 1 || !strings.Contains(got[0], "1 KB / 2 KB") || !strings.Contains(got[0], descriptor.ShortDigest(final)) {
		t.Errorf("reported %q, want the final descriptor", got)
	}
}

func Test_periodicManager_unknownDigestOrSize(t *testing.T) {
	// A blob streamed from stdin has no digest or size while it is uploading.
	// Each is left out on its own when it is unknown.
	known := digest.FromString("data.bin")
	tests := []struct {
		name   string
		digest digest.Digest
		size   int64
		want   string
	}{
		{"unknown digest and size", "", -1, "Uploading data.bin  2 KB  "},
		{"known digest, unknown size", known, -1, "Uploading " + known.Encoded()[:12] + " data.bin  2 KB  "},
		{"unknown digest, known size", "", 4096, "Uploading data.bin  2 KB / 4 KB  "},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newPeriodicFixture(t)
			desc := ocispec.Descriptor{
				MediaType:   ocispec.MediaTypeImageLayer,
				Digest:      tt.digest,
				Size:        tt.size,
				Annotations: map[string]string{ocispec.AnnotationTitle: "data.bin"},
			}
			tracker, err := f.manager.Track(desc)
			if err != nil {
				t.Fatal(err)
			}
			if err := tracker.Update(progress.Status{State: progress.StateTransmitting, Offset: 2048}); err != nil {
				t.Fatal(err)
			}
			f.advance(time.Minute)
			f.fire()
			got := f.reported()
			if len(got) != 1 {
				t.Fatalf("reported %d lines, want 1: %q", len(got), got)
			}
			if !strings.HasPrefix(got[0], tt.want) {
				t.Errorf("line %q does not start with %q", got[0], tt.want)
			}
			if strings.Contains(got[0], "-1 B") {
				t.Errorf("line %q shows the unknown size", got[0])
			}
		})
	}
}

func Test_periodicManager_Close(t *testing.T) {
	f := newPeriodicFixture(t)
	if err := f.manager.Close(); err != nil {
		t.Fatal(err)
	}
	if err := f.manager.Close(); err != nil {
		t.Errorf("second Close() error = %v", err)
	}
	if _, err := f.manager.Track(testDesc("a", 1)); !errors.Is(err, errManagerStopped) {
		t.Errorf("Track() after Close() error = %v, want %v", err, errManagerStopped)
	}
}

func TestNewPeriodicManager(t *testing.T) {
	reported := make(chan string, 4)
	m := NewPeriodicManager(10*time.Millisecond, "Uploading", func(_ ocispec.Descriptor, line string) error {
		select {
		case reported <- line:
		default:
		}
		return nil
	})
	tracker, err := m.Track(testDesc("a", 100))
	if err != nil {
		t.Fatal(err)
	}
	if err := tracker.Update(progress.Status{State: progress.StateTransmitting, Offset: 10}); err != nil {
		t.Fatal(err)
	}
	select {
	case line := <-reported:
		if !strings.HasPrefix(line, "Uploading ") {
			t.Errorf("line = %q", line)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("no status line was reported")
	}
	if err := m.Close(); err != nil {
		t.Fatal(err)
	}
}

func Test_periodicManager_concurrentDescriptorUpdate(t *testing.T) {
	f := newPeriodicFixture(t)
	tracker, err := f.manager.Track(testDesc("initial.bin", 1024))
	if err != nil {
		t.Fatal(err)
	}
	if err := tracker.Update(progress.Status{State: progress.StateTransmitting, Offset: 100}); err != nil {
		t.Fatal(err)
	}
	f.advance(time.Minute)

	updated := testDesc("updated.bin", 2048)
	stop := make(chan struct{})
	var wg sync.WaitGroup
	wg.Go(func() {
		for {
			select {
			case <-stop:
				return
			default:
				_ = tracker.Update(progress.Status{
					State:      progress.StateTransmitting,
					Offset:     512,
					Descriptor: &updated,
				})
			}
		}
	})
	for range 50 {
		f.fire()
	}
	close(stop)
	wg.Wait()
}
