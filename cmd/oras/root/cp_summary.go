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

package root

import (
	"context"
	"sync"
	"time"

	"github.com/opencontainers/go-digest"
	ocispec "github.com/opencontainers/image-spec/specs-go/v1"
	"github.com/oras-project/oras-go/v3/content"
	"oras.land/oras/cmd/oras/internal/display/metadata/model"
	"oras.land/oras/cmd/oras/internal/display/status"
	"oras.land/oras/internal/contentutil"
)

// copyOutcome is what happened to a content during a copy. When a content is
// reported more than once, the greatest outcome wins: a blob shared by two
// referrers is copied with the first and skipped with the second.
type copyOutcome int

const (
	copyOutcomeSkipped copyOutcome = iota + 1
	copyOutcomeMounted
	copyOutcomeCopied
)

type copyRecord struct {
	desc    ocispec.Descriptor
	outcome copyOutcome
}

// copyCounter wraps a status.CopyHandler and records the outcome of each
// content, from which it computes the summary of the copy.
type copyCounter struct {
	status.CopyHandler

	lock       sync.Mutex
	start      time.Time
	records    map[digest.Digest]copyRecord
	successors map[digest.Digest][]digest.Digest
}

// newCopyCounter returns a started copyCounter forwarding events to handler.
func newCopyCounter(handler status.CopyHandler) *copyCounter {
	c := &copyCounter{CopyHandler: handler}
	c.reset()
	return c
}

// reset drops everything recorded and restarts the timer.
func (c *copyCounter) reset() {
	c.lock.Lock()
	defer c.lock.Unlock()
	c.start = time.Now()
	c.records = make(map[digest.Digest]copyRecord)
	c.successors = make(map[digest.Digest][]digest.Digest)
}

func (c *copyCounter) record(desc ocispec.Descriptor, outcome copyOutcome) {
	c.lock.Lock()
	defer c.lock.Unlock()
	if c.records[desc.Digest].outcome < outcome {
		c.records[desc.Digest] = copyRecord{desc: desc, outcome: outcome}
	}
}

// OnCopySkipped implements status.CopyHandler.
func (c *copyCounter) OnCopySkipped(ctx context.Context, desc ocispec.Descriptor) error {
	c.record(desc, copyOutcomeSkipped)
	return c.CopyHandler.OnCopySkipped(ctx, desc)
}

// PostCopy implements status.CopyHandler.
func (c *copyCounter) PostCopy(ctx context.Context, desc ocispec.Descriptor) error {
	c.record(desc, copyOutcomeCopied)
	return c.CopyHandler.PostCopy(ctx, desc)
}

// OnMounted implements status.CopyHandler.
func (c *copyCounter) OnMounted(ctx context.Context, desc ocispec.Descriptor) error {
	c.record(desc, copyOutcomeMounted)
	return c.CopyHandler.OnMounted(ctx, desc)
}

// findSuccessors finds the successors of desc and records them, so that the
// summary can tell referrers from the artifact without fetching anything.
func (c *copyCounter) findSuccessors(ctx context.Context, fetcher content.Fetcher, desc ocispec.Descriptor) ([]ocispec.Descriptor, error) {
	descs, err := content.Successors(ctx, fetcher, desc)
	if err != nil || len(descs) == 0 {
		return descs, err
	}
	digests := make([]digest.Digest, 0, len(descs))
	for _, successor := range descs {
		digests = append(digests, successor.Digest)
	}
	c.lock.Lock()
	defer c.lock.Unlock()
	c.successors[desc.Digest] = digests
	return descs, nil
}

// summarize returns the summary of a successful copy of root with opts.
func (c *copyCounter) summarize(root ocispec.Descriptor, opts *copyOptions) model.CopySummary {
	c.lock.Lock()
	defer c.lock.Unlock()

	summary := model.CopySummary{
		ArtifactRequested:  !opts.referrersOnly,
		ReferrersRequested: opts.recursive || opts.referrersOnly,
		Duration:           time.Since(c.start),
	}
	// oras-go does not report an existing root that only has to be tagged in a
	// remote repository. Count it only if it was tagged, which proves that it
	// exists: root is not reported either when an existing referrer is skipped,
	// and it may be missing then. A recursive copy does not tag a digest.
	tagged := !opts.referrersOnly && opts.To.Reference != "" &&
		(!opts.recursive || opts.To.Reference != root.Digest.String())
	if _, ok := c.records[root.Digest]; !ok && tagged {
		c.records[root.Digest] = copyRecord{desc: root, outcome: copyOutcomeSkipped}
	}

	artifact := c.reachableFrom(root.Digest)
	for dgst, record := range c.records {
		var count *model.CopyCount
		switch record.outcome {
		case copyOutcomeSkipped:
			count = &summary.Skipped
		case copyOutcomeMounted:
			count = &summary.Mounted
		default:
			count = &summary.Referrers
			if _, ok := artifact[dgst]; ok {
				count = &summary.Copied
			}
		}
		if contentutil.IsManifestMediaType(record.desc.MediaType) {
			count.Manifests++
		} else {
			count.Blobs++
		}
		count.Bytes += record.desc.Size
	}
	return summary
}

// reachableFrom returns root and everything it references, directly or not,
// according to the recorded successors. The successors of a skipped manifest are
// not known, so if an existing index misses a manifest, and that manifest is
// copied as the subject of a referrer, it counts as referrer content.
func (c *copyCounter) reachableFrom(root digest.Digest) map[digest.Digest]struct{} {
	visited := map[digest.Digest]struct{}{root: {}}
	queue := []digest.Digest{root}
	for len(queue) > 0 {
		current := queue[0]
		queue = queue[1:]
		for _, successor := range c.successors[current] {
			if _, ok := visited[successor]; !ok {
				visited[successor] = struct{}{}
				queue = append(queue, successor)
			}
		}
	}
	return visited
}
