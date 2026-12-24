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
	"strconv"
	"strings"
	"time"

	"oras.land/oras/cmd/oras/internal/display/metadata"
	"oras.land/oras/cmd/oras/internal/display/status/progress/humanize"
	"oras.land/oras/cmd/oras/internal/output"
)

// RestoreHandler handles text metadata output for restore command.
type RestoreHandler struct {
	printer *output.Printer
	dryRun  bool
}

// NewRestoreHandler creates a new RestoreHandler.
func NewRestoreHandler(printer *output.Printer, dryRun bool) *RestoreHandler {
	return &RestoreHandler{
		printer: printer,
		dryRun:  dryRun,
	}
}

// OnTarLoaded implements metadata.RestoreHandler.
func (rh *RestoreHandler) OnTarLoaded(path string, size int64) error {
	return rh.printer.Printf("Loaded backup archive: %s (%s)\n", path, humanize.ToBytes(size))
}

// OnTagsFound implements metadata.RestoreHandler. totalCount is the number of
// tags in the backup, of which tags are selected for restoring.
func (rh *RestoreHandler) OnTagsFound(tags []string, totalCount int) error {
	if len(tags) == 0 {
		return rh.printer.Printf("No tags found in the backup\n")
	}
	found := fmt.Sprintf("Found %d tag(s) in the backup", len(tags))
	if len(tags) != totalCount {
		found = fmt.Sprintf("Selected %d of %d tag(s) in the backup", len(tags), totalCount)
	}
	if len(tags) <= 5 {
		// print small number of tags in one line
		return rh.printer.Printf("%s: %s\n", found, strings.Join(tags, ", "))
	}
	// print large number of tags line by line
	if err := rh.printer.Printf("%s:\n", found); err != nil {
		return err
	}
	for _, tag := range tags {
		if err := rh.printer.Println(tag); err != nil {
			return err
		}
	}
	return nil
}

// OnRepositoriesSkipped implements metadata.RestoreHandler.
func (rh *RestoreHandler) OnRepositoriesSkipped(repos []string, selector string) error {
	return rh.printer.Printf("Skipped %d repository(ies) not selected by %s: %s\n", len(repos), selector, strings.Join(repos, ", "))
}

// OnArtifactPushed implements metadata.RestoreHandler.
func (rh *RestoreHandler) OnArtifactPushed(srcRef, dstRef string, referrerCount int) error {
	if rh.dryRun {
		return rh.printer.Printf("Dry run: would push tag %s to %s with %d referrer(s)\n", srcRef, dstRef, referrerCount)
	}
	return rh.printer.Printf("Pushed tag %s to %s with %d referrer(s)\n", srcRef, dstRef, referrerCount)
}

// OnRestoreCompleted implements metadata.RestoreHandler.
func (rh *RestoreHandler) OnRestoreCompleted(tagsCount int, targets []string, duration time.Duration) error {
	quoted := make([]string, len(targets))
	for i, target := range targets {
		quoted[i] = strconv.Quote(target)
	}
	to := strings.Join(quoted, ", ")
	if rh.dryRun {
		return rh.printer.Printf("Dry run complete: %d tag(s) would be restored to %s (no data pushed)\n", tagsCount, to)
	}
	return rh.printer.Printf("Successfully restored %d tag(s) to %s in %s\n", tagsCount, to, humanize.FormatDuration(duration))
}

// OnRestoreStopped implements metadata.RestoreHandler.
func (rh *RestoreHandler) OnRestoreStopped(restoredCount, totalCount int, results []metadata.RestoreRegistryResult) error {
	var summary strings.Builder
	fmt.Fprintf(&summary, "Restore stopped after %d of %d tag(s):\n", restoredCount, totalCount)
	for _, result := range results {
		mark, status := "✓", ""
		switch {
		case result.Failed:
			mark, status = "✗", ": failed"
		case result.Restored == 0:
			mark, status = "-", ": not restored"
		case result.Restored < result.Total:
			mark, status = "-", ": partly restored"
		}
		fmt.Fprintf(&summary, "  %s %s (%d of %d tag(s))%s\n", mark, result.Registry, result.Restored, result.Total, status)
	}
	return rh.printer.Printf("%s", summary.String())
}

// Render implements metadata.RestoreHandler.
func (rh *RestoreHandler) Render() error {
	return nil
}
