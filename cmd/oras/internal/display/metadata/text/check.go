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

package text

import (
	"fmt"
	"strings"
	"time"

	"oras.land/oras/cmd/oras/internal/display/metadata"
	"oras.land/oras/cmd/oras/internal/display/metadata/model"
	"oras.land/oras/cmd/oras/internal/output"
)

// checkHandler handles text metadata output for check command.
type checkHandler struct {
	printer *output.Printer
	result  *model.Check
}

// NewCheckHandler creates a new text handler for check command.
func NewCheckHandler(printer *output.Printer) metadata.CheckHandler {
	return &checkHandler{printer: printer}
}

// OnChecked implements metadata.CheckHandler.
func (h *checkHandler) OnChecked(result *model.Check) error {
	h.result = result
	return nil
}

// Render implements metadata.CheckHandler. A check that stopped early prints
// no summary, because its error says it did not finish.
func (h *checkHandler) Render() error {
	if h.result == nil || !h.result.Complete {
		return nil
	}
	if layout := h.result.Layout; layout != nil {
		return h.printResult(layout.CheckResult, layout)
	}
	several := len(h.result.Artifacts) > 1
	for _, artifact := range h.result.Artifacts {
		if several || len(artifact.Tags) > 1 {
			if err := h.printer.Println(artifactHeading(artifact)); err != nil {
				return err
			}
		}
		if err := h.printResult(artifact.CheckResult, nil); err != nil {
			return err
		}
	}
	return nil
}

// artifactHeading names the tags a summary belongs to. A digest request has
// no tags, so the digest reference is used instead.
func artifactHeading(artifact model.CheckedArtifact) string {
	if len(artifact.Tags) == 0 {
		return artifact.Reference
	}
	return strings.Join(artifact.Tags, ", ")
}

func (h *checkHandler) printResult(result model.CheckResult, layout *model.CheckedLayout) error {
	lines := []string{fmt.Sprintf("Checked %d nodes: %d verified, %d failed", result.Verified+len(result.Failures), result.Verified, len(result.Failures))}
	if result.Referrers != nil {
		lines = append(lines, fmt.Sprintf("Referrers: %d", *result.Referrers))
	}
	for _, note := range result.Notes {
		lines = append(lines, "Note: "+note)
	}
	for _, f := range result.Failures {
		lines = append(lines, findingLine(f))
	}
	if layout != nil && len(layout.Problems) > 0 {
		lines = append(lines, fmt.Sprintf("Layout problems: %d", len(layout.Problems)))
		for _, f := range layout.Problems {
			lines = append(lines, findingLine(f))
		}
	}
	for _, f := range result.Warnings {
		lines = append(lines, fmt.Sprintf("Warning: the subject %s is not in the target, which the OCI image spec allows", f.Digest))
	}
	if result.Skipped > 0 {
		lines = append(lines, fmt.Sprintf("Not checked: %d foreign layers, which are not stored in the target", result.Skipped))
	}
	if layout != nil {
		if layout.Unreferenced == nil {
			lines = append(lines, "Not checked: unreferenced blobs and stray files are not checked in a tar archive")
		}
		for _, lf := range layout.Leftovers {
			lines = append(lines, fmt.Sprintf("Note: %s is a leftover from an interrupted write (modified %s)", lf.Path, lf.Modified.UTC().Format(time.RFC3339)))
		}
		if n := layout.Unreferenced; n != nil && *n == 1 {
			lines = append(lines, "Note: 1 unreferenced blob is not reachable from any tag (reliable only when nothing is writing to the layout)")
		} else if n != nil && *n > 1 {
			lines = append(lines, fmt.Sprintf("Note: %d unreferenced blobs are not reachable from any tag (reliable only when nothing is writing to the layout)", *n))
		}
	}
	for _, line := range lines {
		if err := h.printer.Println(line); err != nil {
			return err
		}
	}
	return nil
}

// findingLine names the class of a finding, what it is about and the reason.
func findingLine(f model.CheckFinding) string {
	return fmt.Sprintf("%s: %s: %s", checkClassTitle(f.Class), findingLabel(f), f.Message)
}

func checkClassTitle(class string) string {
	switch class {
	case model.CheckClassMissing:
		return "Missing"
	case model.CheckClassCorrupt:
		return "Corrupt"
	case model.CheckClassInvalid:
		return "Invalid"
	default:
		return "Unable to check"
	}
}

func findingLabel(f model.CheckFinding) string {
	switch {
	case f.Digest != "" && f.MediaType != "":
		return f.MediaType + " " + f.Digest
	case f.Digest != "":
		return f.Digest
	default:
		return f.Path
	}
}
