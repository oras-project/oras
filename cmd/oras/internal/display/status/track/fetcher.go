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
	"context"
	"errors"
	"io"
	"os"
	"sync"

	"github.com/opencontainers/go-digest"
	ocispec "github.com/opencontainers/image-spec/specs-go/v1"
	"github.com/oras-project/oras-go/v3/content"
	sprogress "oras.land/oras/cmd/oras/internal/display/status/progress"
	"oras.land/oras/internal/progress"
)

// errCheckStopped is recorded on a tracker that was still open when the walk
// ended. Closing it without Fail would draw a check mark.
var errCheckStopped = errors.New("check stopped before it finished")

// Fetcher tracks Fetch. It is not a registry.ReferrerLister: a wrapper around
// Fetch loses that interface, so referrers are listed on the original target.
type Fetcher struct {
	content.ReadOnlyStorage
	manager progress.Manager

	mu     sync.Mutex
	nodes  map[digest.Digest]*fetchNode
	closed bool
}

type fetchNode struct {
	tracker progress.Tracker
	done    bool
	failed  bool
	closed  bool
}

// NewFetcher returns a fetcher that draws byte progress for each descriptor.
// The first Fetch of a descriptor starts its tracker. A later Fetch of the
// same descriptor, as an empty index does, reuses that tracker.
func NewFetcher(base content.ReadOnlyStorage, prompts map[progress.State]string, tty *os.File) (*Fetcher, error) {
	manager, err := sprogress.NewManager(tty, prompts)
	if err != nil {
		return nil, err
	}
	return newFetcher(base, manager), nil
}

func newFetcher(base content.ReadOnlyStorage, manager progress.Manager) *Fetcher {
	return &Fetcher{
		ReadOnlyStorage: base,
		manager:         manager,
		nodes:           make(map[digest.Digest]*fetchNode),
	}
}

// Fetch fetches from the base storage. The first call for a descriptor starts
// a tracker and wraps the body. A descriptor that cannot be fetched has no
// tracker yet; Finish starts one so the failure is still shown.
func (f *Fetcher) Fetch(ctx context.Context, desc ocispec.Descriptor) (io.ReadCloser, error) {
	rc, err := f.ReadOnlyStorage.Fetch(ctx, desc)
	if err != nil {
		return nil, err
	}
	node, created, err := f.track(desc, true)
	if err != nil {
		_ = rc.Close()
		return nil, err
	}
	if !created {
		return rc, nil
	}
	return struct {
		io.Reader
		io.Closer
	}{
		Reader: progress.TrackReader(node.tracker, rc),
		Closer: rc,
	}, nil
}

// Finish closes the descriptor's tracker. A passed verification is Done, and
// any other result is Fail. The tracker is started here when Fetch never
// returned a body.
func (f *Fetcher) Finish(desc ocispec.Descriptor, verifyErr error) error {
	node, _, err := f.track(desc, false)
	if err != nil {
		return err
	}
	f.mu.Lock()
	if node.closed {
		f.mu.Unlock()
		return nil
	}
	node.closed = true
	alreadyFailed := node.failed
	alreadyDone := node.done
	if verifyErr != nil {
		node.failed = true
	} else if !alreadyFailed {
		node.done = true
	}
	tracker := node.tracker
	f.mu.Unlock()

	if verifyErr != nil {
		if !alreadyFailed {
			if err := tracker.Fail(verifyErr); err != nil {
				return err
			}
		}
	} else if !alreadyDone && !alreadyFailed {
		if err := progress.Done(tracker); err != nil {
			return err
		}
	}
	return tracker.Close()
}

// Skip shows a descriptor that was not fetched, such as one already verified.
func (f *Fetcher) Skip(desc ocispec.Descriptor) error {
	f.mu.Lock()
	if f.closed {
		f.mu.Unlock()
		return nil
	}
	if _, ok := f.nodes[desc.Digest]; ok {
		f.mu.Unlock()
		return nil
	}
	tracker, err := f.manager.Track(desc)
	if err != nil {
		f.mu.Unlock()
		return err
	}
	f.nodes[desc.Digest] = &fetchNode{tracker: tracker, done: true, closed: true}
	f.mu.Unlock()
	if err := tracker.Update(progress.Status{
		State:  progress.StateSkipped,
		Offset: desc.Size,
	}); err != nil {
		return err
	}
	return tracker.Close()
}

// Close fails every tracker the walk did not finish, then closes them, and
// only then closes the manager. Closing the manager while a tracker is open
// waits forever.
func (f *Fetcher) Close() error {
	f.mu.Lock()
	if f.closed {
		f.mu.Unlock()
		return nil
	}
	f.closed = true
	var open []*fetchNode
	for _, node := range f.nodes {
		if node.closed {
			continue
		}
		node.closed = true
		open = append(open, node)
	}
	f.mu.Unlock()

	var first error
	for _, node := range open {
		if !node.done && !node.failed {
			node.failed = true
			if err := node.tracker.Fail(errCheckStopped); err != nil && first == nil {
				first = err
			}
		}
		if err := node.tracker.Close(); err != nil && first == nil {
			first = err
		}
	}
	if err := f.manager.Close(); err != nil && first == nil {
		return err
	}
	return first
}

// track returns the tracker for desc. An open tracker is reused, so a second
// fetch in the same attempt, as an empty index does, does not add a row.
// retry starts a new row when the previous attempt already finished: a later
// tag may read a node that could not be checked the first time.
func (f *Fetcher) track(desc ocispec.Descriptor, retry bool) (*fetchNode, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if node, ok := f.nodes[desc.Digest]; ok && (!node.closed || !retry) {
		return node, false, nil
	}
	if f.closed {
		return nil, false, errCheckStopped
	}
	tracker, err := f.manager.Track(desc)
	if err != nil {
		return nil, false, err
	}
	if err := progress.Start(tracker); err != nil {
		_ = tracker.Close()
		return nil, false, err
	}
	node := &fetchNode{tracker: tracker}
	f.nodes[desc.Digest] = node
	return node, true, nil
}
