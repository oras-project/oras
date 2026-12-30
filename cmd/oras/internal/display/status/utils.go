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
	"sync"

	ocispec "github.com/opencontainers/image-spec/specs-go/v1"
	"oras.land/oras/internal/progress"
)

// Prompts for pull events.
const (
	PullPromptDownloading = "Downloading"
	PullPromptPulled      = "Pulled     "
	PullPromptProcessing  = "Processing "
	PullPromptSkipped     = "Skipped    "
	PullPromptRestored    = "Restored   "
	PullPromptDownloaded  = "Downloaded "
)

// Prompts for push/attach events.
const (
	PushPromptUploaded  = "Uploaded "
	PushPromptUploading = "Uploading"
	PushPromptSkipped   = "Skipped  "
	PushPromptExists    = "Exists   "
)

// copyPrompts are the prompts of a command that copies a graph.
type copyPrompts struct {
	copying string
	copied  string
	exists  string
	// skipped is for a node whose content was copied under another name.
	skipped string
	// mounted is only set for a command that mounts blobs.
	mounted string
}

var (
	pushPrompts = copyPrompts{
		copying: PushPromptUploading,
		copied:  PushPromptUploaded,
		exists:  PushPromptExists,
		skipped: PushPromptSkipped,
	}
	cpPrompts = copyPrompts{
		copying: "Copying",
		copied:  "Copied ",
		exists:  "Exists ",
		skipped: "Skipped",
		mounted: "Mounted",
	}
	backupPrompts = copyPrompts{
		copying: "Pulling  ",
		copied:  "Pulled   ",
		exists:  "Exists   ",
		skipped: "Skipped  ",
	}
	restorePrompts = copyPrompts{
		copying: "Pushing  ",
		copied:  "Pushed   ",
		exists:  "Exists   ",
		skipped: "Skipped  ",
	}
)

// Prompts for check events. The active and done prompts are the same width.
const (
	CheckPromptChecking = "Checking"
	CheckPromptChecked  = "Checked  "
	CheckPromptVerified = "Verified"
	CheckPromptFailed   = "Failed"
)

// Prompts for index events.
const (
	IndexPromptFetching = "Fetching "
	IndexPromptFetched  = "Fetched  "
	IndexPromptAdded    = "Added    "
	IndexPromptMerged   = "Merged   "
	IndexPromptRemoved  = "Removed  "
	IndexPromptPacked   = "Packed   "
	IndexPromptPushed   = "Pushed   "
	IndexPromptUpdated  = "Updated  "
)

// DeduplicatedFilter filters out deduplicated descriptors.
func DeduplicatedFilter(committed *sync.Map) func(desc ocispec.Descriptor) bool {
	return func(desc ocispec.Descriptor) bool {
		name := desc.Annotations[ocispec.AnnotationTitle]
		v, ok := committed.Load(desc.Digest.String())
		// committed but not printed == deduplicated
		return ok && v != name
	}
}

// displayTracker reports progress and drops display errors.
type displayTracker struct {
	progress.Tracker
}

func (t displayTracker) Update(status progress.Status) error {
	_ = t.Tracker.Update(status)
	return nil
}

func (t displayTracker) Fail(err error) error {
	_ = t.Tracker.Fail(err)
	return nil
}
