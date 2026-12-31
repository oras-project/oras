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
// the standard output, like the status output without a terminal.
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
	if existing := formatExisting(summary.Existing, summary.ExistingTraversed); existing != "" {
		// the word that the status output uses
		line("Exists", existing)
	}
	line("Duration", humanize.FormatDuration(summary.Duration))
	line("Source", target.From.GetDisplayReference())
	line("Destination", target.To.GetDisplayReference())
	return h.printer.Printf("%s", sb.String())
}

func formatCopyCount(count model.CopyCount) string {
	return fmt.Sprintf("%s, %s (%s)", pluralize(count.Manifests, "manifest"), pluralize(count.Blobs, "blob"), formatSize(count.Bytes))
}

// formatExisting describes the content found at the destination, or returns an
// empty string if there is none. No size is shown, since what an existing
// manifest references is not counted unless traversed is true.
func formatExisting(count model.CopyCount, traversed bool) string {
	var parts []string
	switch {
	case traversed && count.Manifests > 0:
		parts = append(parts, pluralize(count.Manifests, "manifest"))
	case count.Manifests == 1:
		parts = append(parts, "1 manifest (its content is not counted)")
	case count.Manifests > 1:
		parts = append(parts, fmt.Sprintf("%d manifests (their content is not counted)", count.Manifests))
	}
	if count.Blobs > 0 {
		parts = append(parts, pluralize(count.Blobs, "blob"))
	}
	return strings.Join(parts, ", ")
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
