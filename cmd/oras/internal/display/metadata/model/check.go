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

// The classes of a check finding.
const (
	CheckClassMissing       = "missing"
	CheckClassCorrupt       = "corrupt"
	CheckClassInvalid       = "invalid"
	CheckClassUnableToCheck = "unable-to-check"
)

// Check is the result of oras check. Like the command, its schema is
// experimental.
type Check struct {
	// OK is true when every check passed. It is false whenever Complete is.
	OK bool `json:"ok"`
	// Complete is false when the check stopped before it finished, so the
	// result covers only what was checked.
	Complete bool `json:"complete"`
	// Artifacts lists the artifacts checked, in the order requested.
	Artifacts []CheckedArtifact `json:"artifacts"`
	// Layout is set when a whole OCI image layout is checked.
	Layout *CheckedLayout `json:"layout,omitempty"`
}

// CheckResult is what a check found in an artifact or a layout.
type CheckResult struct {
	OK bool `json:"ok"`
	// Verified counts the nodes that are present and match their descriptors.
	Verified int `json:"verified"`
	// Skipped counts the foreign layers, which are not stored in the target and
	// are not checked.
	Skipped  int            `json:"skipped"`
	Failures []CheckFinding `json:"failures"`
	// Warnings lists subjects that are not in the target, which the OCI image
	// spec allows.
	Warnings []CheckFinding `json:"warnings"`
	// Referrers counts the referrer manifests found for this artifact. It is
	// omitted when --include-referrers was not set, and zero when none were found.
	Referrers *int `json:"referrers,omitempty"`
	// Notes are remarks that do not fail the check. With --platform and
	// --include-referrers, a note names referrers of the multi-platform index
	// that were left out.
	Notes []string `json:"notes,omitempty"`
}

// CheckedArtifact is the result for one artifact.
type CheckedArtifact struct {
	// Reference is the digest reference of the manifest that was checked.
	Reference string `json:"reference"`
	// Tags lists the tags the check was asked for, in the order given. Tags that
	// resolve to the same manifest are listed together. With --platform a tag
	// names what was requested, while Digest is the manifest picked for the
	// platform. Tags is empty when the artifact was requested by digest.
	Tags      []string `json:"tags"`
	MediaType string   `json:"mediaType"`
	Digest    string   `json:"digest"`
	Size      int64    `json:"size"`
	CheckResult
}

// CheckedLayout is the result for a whole OCI image layout.
type CheckedLayout struct {
	Path string `json:"path"`
	CheckResult
	// Problems lists the findings that belong to a file of the layout rather
	// than to a node, such as a missing oci-layout file.
	Problems []CheckFinding `json:"problems"`
	// Leftovers lists files left by an interrupted write.
	Leftovers []CheckLeftover `json:"leftovers"`
	// Unreferenced counts the blobs that no tag reaches. It is null for a tar
	// archive, where unreferenced blobs are not checked, and for a check that
	// did not complete.
	Unreferenced *int `json:"unreferenced"`
}

// CheckFinding is one problem found by a check. A node finding has a digest,
// and a layout problem has a path.
type CheckFinding struct {
	// Class is one of missing, corrupt, invalid and unable-to-check.
	Class     string `json:"class"`
	Message   string `json:"message"`
	MediaType string `json:"mediaType,omitempty"`
	Digest    string `json:"digest,omitempty"`
	Size      int64  `json:"size,omitempty"`
	Path      string `json:"path,omitempty"`
}

// CheckLeftover is a file left by an interrupted write.
type CheckLeftover struct {
	Path     string    `json:"path"`
	Modified time.Time `json:"modified"`
}

// NewCheckResult returns an empty result with empty lists rather than null.
func NewCheckResult() CheckResult {
	return CheckResult{
		Failures: []CheckFinding{},
		Warnings: []CheckFinding{},
	}
}
