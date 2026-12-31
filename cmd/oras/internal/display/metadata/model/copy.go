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

package model

import "time"

// CopyCount is the number and total size of copied manifests and blobs.
type CopyCount struct {
	Manifests int
	Blobs     int
	Bytes     int64
}

// CopySummary holds the totals of a successful copy. Each content is counted
// once, no matter how many manifests reference it.
type CopySummary struct {
	// ArtifactRequested is false when only referrers are asked for.
	ArtifactRequested bool
	// ReferrersRequested is true when referrers are asked for.
	ReferrersRequested bool
	// Copied counts the content of the artifact itself.
	Copied CopyCount
	// Referrers counts the copied content that only referrers reference.
	Referrers CopyCount
	// Mounted counts the blobs mounted from another repository.
	Mounted CopyCount
	// Existing counts the content found at the destination. What an existing
	// manifest references is counted only if ExistingTraversed is true.
	Existing CopyCount
	// ExistingTraversed is true when the content of existing manifests was
	// checked too, as with --force.
	ExistingTraversed bool
	// Duration is the time taken by the copy.
	Duration time.Duration
}
