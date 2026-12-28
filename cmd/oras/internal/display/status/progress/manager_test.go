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
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/opencontainers/go-digest"
	ocispec "github.com/opencontainers/image-spec/specs-go/v1"
	"oras.land/oras/cmd/oras/internal/display/status/console"
	"oras.land/oras/internal/progress"
)

type mockConsole struct {
	console.Console

	view   []string
	height int
	width  int
}

func newMockConsole(width, height int) *mockConsole {
	return &mockConsole{
		height: height,
		width:  width,
	}
}

func (c *mockConsole) GetHeightWidth() (int, int) {
	return c.height, c.width
}

func (c *mockConsole) NewRow() {
	c.view = append(c.view, "")
}

func (c *mockConsole) OutputTo(upCnt uint, str string) {
	c.view[len(c.view)-int(upCnt)] = str
}

func (c *mockConsole) Restore() {}

func (c *mockConsole) Save() {}

func Test_manager(t *testing.T) {
	desc := ocispec.Descriptor{
		MediaType: "application/vnd.docker.image.rootfs.diff.tar.gzip",
		Size:      1234567890,
		Digest:    "sha256:c775e7b757ede630cd0aa1113bd102661ab38829ca52a6422ab782862f268646",
		Annotations: map[string]string{
			"org.opencontainers.image.title": "hello.bin",
		},
	}

	// simulate a console run
	c := newMockConsole(80, 24)
	m := newManager(c, map[progress.State]string{
		progress.StateExists: "Exists",
	})
	tracker, err := m.Track(desc)
	if err != nil {
		t.Fatalf("manager.Track() error = %v, wantErr nil", err)
	}
	if err = tracker.Update(progress.Status{
		State:  progress.StateExists,
		Offset: -1,
	}); err != nil {
		t.Errorf("tracker.Update() error = %v, wantErr nil", err)
	}
	if err := tracker.Close(); err != nil {
		t.Errorf("tracker.Close() error = %v, wantErr nil", err)
	}
	if err := m.Close(); err != nil {
		t.Errorf("manager.Close() error = %v, wantErr nil", err)
	}

	// verify the console output
	want := []string{
		"✓ Exists hello.bin                                   1.15/1.15 GB 100.00%     0s",
		"  └─ sha256:c775e7b757ede630cd0aa1113bd102661ab38829ca52a6422ab782862f268646    ",
	}
	if len(c.view) != len(want) {
		t.Errorf("console view length = %d, want %d", len(c.view), len(want))
	}
	escRegexp := regexp.MustCompile("\x1b\\[[0-9]+m")
	equal := func(got, want string) bool {
		return escRegexp.ReplaceAllString(got, "") == want
	}
	for i, v := range want {
		if !equal(c.view[i], v) {
			t.Errorf("console view[%d] = %q, want %q", i, c.view[i], v)
		}
	}
}

type blockingRenderConsole struct {
	*mockConsole
	entered chan struct{}
	release chan struct{}
	first   atomic.Bool
}

func (c *blockingRenderConsole) OutputTo(_ uint, _ string) {
	if c.first.CompareAndSwap(false, true) {
		c.entered <- struct{}{}
		<-c.release
		return
	}
	// Only a second concurrent frame can arrive while the first is blocked.
	select {
	case <-c.release:
	default:
		c.entered <- struct{}{}
	}
}

func Test_manager_render_cullsToHeight(t *testing.T) {
	const height = 4 // two statuses fit; each status is two rows
	c := newMockConsole(80, height)
	m := newManager(c, map[progress.State]string{
		progress.StateTransmitted: "Checked  ",
	}).(*manager)
	var digests []string
	for i := range 4 {
		raw := []byte{byte(i)}
		desc := ocispec.Descriptor{
			MediaType: "application/octet-stream",
			Digest:    digest.FromBytes(raw),
			Size:      1,
		}
		digests = append(digests, desc.Digest.String())
		tracker, err := m.Track(desc)
		if err != nil {
			t.Fatalf("Track() error = %v", err)
		}
		if err := progress.Done(tracker); err != nil {
			t.Fatalf("Done() error = %v", err)
		}
		if err := tracker.Close(); err != nil {
			t.Fatalf("Close() error = %v", err)
		}
	}
	if err := m.Close(); err != nil {
		t.Fatalf("manager.Close() error = %v", err)
	}
	visible := c.view
	if len(visible) > height {
		visible = visible[len(visible)-height:]
	}
	view := strings.Join(visible, "\n")
	for _, dgst := range digests[:2] {
		if strings.Contains(view, dgst) {
			t.Errorf("culled digest %s is on screen", dgst)
		}
	}
	for _, dgst := range digests[2:] {
		if !strings.Contains(view, dgst) {
			t.Errorf("visible digest %s is missing from the screen", dgst)
		}
	}
}

func Test_manager_Close_waitsForOpenTracker(t *testing.T) {
	desc := ocispec.Descriptor{
		MediaType: "application/octet-stream",
		Size:      1,
		Digest:    "sha256:6e340b9cffb37a989ca544e6bb780a2c78901d3fb33738768511a30617afa01d",
	}
	m := newManager(newMockConsole(80, 24), nil)
	tracker, err := m.Track(desc)
	if err != nil {
		t.Fatalf("Track() error = %v", err)
	}
	done := make(chan struct{})
	go func() {
		_ = m.Close()
		close(done)
	}()
	select {
	case <-done:
		t.Fatal("Close returned while a tracker was open")
	case <-time.After(200 * time.Millisecond):
	}
	if err := tracker.Fail(errors.New("stopped")); err != nil {
		t.Fatalf("Fail() error = %v", err)
	}
	if err := tracker.Close(); err != nil {
		t.Fatalf("tracker.Close() error = %v", err)
	}
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("Close did not return after the tracker was closed")
	}
	s := m.(*manager).status[0]
	s.lock.RLock()
	markedDone := s.done
	s.lock.RUnlock()
	if markedDone {
		t.Fatal("a failed tracker was marked done")
	}
}

func Test_manager_render_serializes_console_frames(t *testing.T) {
	c := &blockingRenderConsole{
		mockConsole: newMockConsole(60, 20),
		entered:     make(chan struct{}, 2),
		release:     make(chan struct{}),
	}
	m := &manager{console: c, status: []*status{newStatus(ocispec.Descriptor{Size: 1})}}
	firstDone := make(chan struct{})
	go func() {
		m.render()
		close(firstDone)
	}()
	<-c.entered // first render is blocked inside OutputTo
	secondStarted := make(chan struct{})
	secondDone := make(chan struct{})
	go func() {
		close(secondStarted)
		m.render()
		close(secondDone)
	}()
	<-secondStarted
	var overlapped bool
	select {
	case <-c.entered:
		overlapped = true
	case <-time.After(100 * time.Millisecond):
	}
	close(c.release)
	<-firstDone
	<-secondDone
	if overlapped {
		t.Fatal("a second render wrote to the console before the first frame finished")
	}
}

func Test_manager_Track_concurrentClose(t *testing.T) {
	desc := ocispec.Descriptor{
		MediaType: "application/octet-stream",
		Size:      1,
		Digest:    "sha256:6e340b9cffb37a989ca544e6bb780a2c78901d3fb33738768511a30617afa01d",
	}
	for range 100 {
		m := newManager(newMockConsole(80, 24), nil).(*manager)
		trackErr := make(chan error, 1)
		go func() {
			tracker, err := m.Track(desc)
			if err == nil {
				err = tracker.Close()
			}
			trackErr <- err
		}()
		if err := m.Close(); err != nil {
			t.Fatalf("manager.Close() error = %v, wantErr nil", err)
		}
		m.lock.RLock()
		statuses := m.status
		m.lock.RUnlock()

		err := <-trackErr
		if errors.Is(err, errManagerStopped) {
			continue
		}
		if err != nil {
			t.Fatalf("manager.Track() error = %v, wantErr nil or %v", err, errManagerStopped)
		}
		// a successful Track must be drained before Close returns
		if len(statuses) != 1 {
			t.Fatal("manager.Track() succeeded after manager.Close() returned")
		}
		s := statuses[0]
		s.lock.RLock()
		done := s.done
		s.lock.RUnlock()
		if !done {
			t.Fatal("tracked status is not drained when manager.Close() returns")
		}
	}
}

func Test_manager_Close_concurrent(t *testing.T) {
	for range 100 {
		m := newManager(newMockConsole(80, 24), nil)
		errs := make(chan error, 2)
		var wg sync.WaitGroup
		for range 2 {
			wg.Go(func() {
				defer func() {
					if r := recover(); r != nil {
						t.Errorf("manager.Close() panicked: %v", r)
					}
				}()
				errs <- m.Close()
			})
		}
		wg.Wait()
		close(errs)
		if t.Failed() {
			return
		}

		var stopped int
		for err := range errs {
			switch {
			case err == nil:
			case errors.Is(err, errManagerStopped):
				stopped++
			default:
				t.Fatalf("manager.Close() error = %v, wantErr nil or %v", err, errManagerStopped)
			}
		}
		if stopped != 1 {
			t.Fatalf("manager.Close() returned %v %d times, want 1", errManagerStopped, stopped)
		}
	}
}

// restoreBlockingConsole blocks in Restore until the test releases it, so the
// test can tell whether Close waited for the cursor to be restored.
type restoreBlockingConsole struct {
	*mockConsole
	entered chan struct{}
	release chan struct{}
}

func (c *restoreBlockingConsole) Restore() {
	close(c.entered)
	<-c.release
}

func Test_manager_Close_waitsForRestore(t *testing.T) {
	// On a busy machine cp, push and pull occasionally exited with the cursor
	// still hidden: Close returned as soon as renderClosed was closed, but the
	// deferred Restore ran after that. Close must not return until Restore has
	// finished, so the show-cursor escape sequence is written before the process
	// can exit.
	c := &restoreBlockingConsole{
		mockConsole: newMockConsole(80, 24),
		entered:     make(chan struct{}),
		release:     make(chan struct{}),
	}
	m := newManager(c, nil)

	closed := make(chan struct{})
	go func() {
		_ = m.Close()
		close(closed)
	}()

	select {
	case <-c.entered:
	case <-time.After(time.Second):
		t.Fatal("Restore was not called")
	}

	// Close must still be waiting while Restore is blocked.
	select {
	case <-closed:
		t.Fatal("Close returned before Restore finished")
	case <-time.After(200 * time.Millisecond):
	}

	close(c.release)
	select {
	case <-closed:
	case <-time.After(time.Second):
		t.Fatal("Close did not return after Restore finished")
	}
}
