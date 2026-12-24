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

	ocispec "github.com/opencontainers/image-spec/specs-go/v1"
	"oras.land/oras/cmd/oras/internal/display/metadata"
	"oras.land/oras/cmd/oras/internal/display/metadata/model"
	"oras.land/oras/cmd/oras/internal/display/status/progress/humanize"
	"oras.land/oras/cmd/oras/internal/option"
	"oras.land/oras/cmd/oras/internal/output"
)

// CopyHandler handles text metadata output for cp events.
type CopyHandler struct {
	printer *output.Printer
	desc    ocispec.Descriptor
}

// NewCopyHandler returns a new handler for cp events.
func NewCopyHandler(printer *output.Printer) metadata.CopyHandler {
	return &CopyHandler{
		printer: printer,
	}
}

// OnTagged implements metadata.TaggedHandler.
func (h *CopyHandler) OnTagged(_ ocispec.Descriptor, tag string) error {
	return h.printer.Println("Tagged", tag)
}

// Render implements metadata.Renderer.
func (h *CopyHandler) Render() error {
	return h.printer.Println("Digest:", h.desc.Digest)
}

// OnCopied implements metadata.CopyHandler.
func (h *CopyHandler) OnCopied(target *option.BinaryTarget, desc ocispec.Descriptor) error {
	h.desc = desc
	return h.printer.Println("Copied", target.From.GetDisplayReference(), "=>", target.To.GetDisplayReference())
}

// OnCopySummarized implements metadata.CopyHandler. The summary is printed to
// the error output, since scripts parse the standard output.
func (h *CopyHandler) OnCopySummarized(target *option.BinaryTarget, summary model.CopySummary) error {
	var sb strings.Builder
	sb.WriteString("Summary:\n")
	line := func(name, value string) {
		_, _ = fmt.Fprintf(&sb, "  %-13s%s\n", name+":", value)
	}

	if summary.ArtifactRequested {
		line("Copied", formatCopyCount(summary.Copied))
	}
	if summary.ReferrersRequested {
		line("Referrers", formatCopyCount(summary.Referrers))
	}
	if summary.Mounted.Blobs > 0 {
		line("Mounted", fmt.Sprintf("%s (%s)", pluralize(summary.Mounted.Blobs, "blob"), formatSize(summary.Mounted.Bytes)))
	}
	if skipped := formatSkipped(summary.Skipped); skipped != "" {
		line("Skipped", skipped)
	}
	line("Duration", humanize.FormatDuration(summary.Duration))
	line("Source", target.From.GetDisplayReference())
	line("Destination", target.To.GetDisplayReference())
	h.printer.PrintErrf("%s", sb.String())
	return nil
}

func formatCopyCount(count model.CopyCount) string {
	return fmt.Sprintf("%s, %s (%s)", pluralize(count.Manifests, "manifest"), pluralize(count.Blobs, "blob"), formatSize(count.Bytes))
}

// formatSkipped describes the skipped content, or returns an empty string if
// nothing is skipped. No size is shown, since what a skipped manifest references
// is not counted.
func formatSkipped(count model.CopyCount) string {
	var parts []string
	if count.Manifests > 0 {
		parts = append(parts, pluralize(count.Manifests, "manifest"))
	}
	if count.Blobs > 0 {
		parts = append(parts, pluralize(count.Blobs, "blob"))
	}
	if len(parts) == 0 {
		return ""
	}
	return strings.Join(parts, ", ") + " (already at the destination)"
}

func formatSize(size int64) string {
	b := humanize.ToBytes(size)
	return fmt.Sprintf("%g %s", b.Size, b.Unit)
}

func pluralize(n int, noun string) string {
	if n == 1 {
		return "1 " + noun
	}
	return fmt.Sprintf("%d %ss", n, noun)
}
