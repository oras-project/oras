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
	"strings"
	"time"

	"oras.land/oras/cmd/oras/internal/display/metadata"
	"oras.land/oras/cmd/oras/internal/display/status/progress/humanize"
	"oras.land/oras/cmd/oras/internal/output"
)

// BackupHandler handles text metadata output for backup events.
type BackupHandler struct {
	printer     *output.Printer
	repo        string // the repository, when backing up one
	currentRepo string
	repoCount   int
	dryRun      bool
}

// NewBackupHandler returns a new handler for backing up the repositories.
func NewBackupHandler(repos []string, printer *output.Printer, dryRun bool) metadata.BackupHandler {
	bh := &BackupHandler{
		printer:   printer,
		repoCount: len(repos),
		dryRun:    dryRun,
	}
	if len(repos) == 1 {
		bh.repo = repos[0]
		bh.currentRepo = repos[0]
	}
	return bh
}

// OnBackupStarted implements metadata.BackupHandler.
func (bh *BackupHandler) OnBackupStarted(repoCount int) error {
	if repoCount <= 1 {
		return nil
	}
	if bh.dryRun {
		return bh.printer.Printf("Dry run: backing up %d repositories...\n", repoCount)
	}
	return bh.printer.Printf("Backing up %d repositories...\n", repoCount)
}

// OnRepositoryStarted implements metadata.BackupHandler.
func (bh *BackupHandler) OnRepositoryStarted(index, total int, repository string) error {
	bh.currentRepo = repository
	if total <= 1 {
		return nil
	}
	return bh.printer.Printf("[%d/%d] %s\n", index, total, repository)
}

func (bh *BackupHandler) grouped() bool {
	return bh.repoCount > 1
}

func (bh *BackupHandler) indent() string {
	if bh.grouped() {
		return "  "
	}
	return ""
}

// OnBackupCompleted implements metadata.BackupHandler.
func (bh *BackupHandler) OnBackupCompleted(tagsCount int, size int64, path string, duration time.Duration) error {
	if bh.dryRun {
		if bh.repoCount > 1 {
			return bh.printer.Printf("Dry run complete: %d tag(s) from %d repository(ies) would be backed up to %q (no data written)\n", tagsCount, bh.repoCount, path)
		}
		return bh.printer.Printf("Dry run complete: %d tag(s) from %q would be backed up to %q (no data written)\n", tagsCount, bh.repo, path)
	}
	if bh.repoCount > 1 {
		return bh.printer.Printf("Successfully backed up %d tag(s) from %d repository(ies) (%s) to %q in %s.\n", tagsCount, bh.repoCount, humanize.ToBytes(size), path, humanize.FormatDuration(duration))
	}
	return bh.printer.Printf("Successfully backed up %d tag(s) from %q (%s) to %q in %s.\n", tagsCount, bh.repo, humanize.ToBytes(size), path, humanize.FormatDuration(duration))
}

// OnBackupSizeEstimated implements metadata.BackupHandler.
func (bh *BackupHandler) OnBackupSizeEstimated(size int64) error {
	return bh.printer.Printf("Estimated backup size: %s\n", humanize.ToBytes(size))
}

// OnTarExported implements metadata.BackupHandler.
func (bh *BackupHandler) OnTarExported(path string, size int64) error {
	return bh.printer.Printf("Exported to %s (%s)\n", path, humanize.ToBytes(size))
}

// OnTarExporting implements metadata.BackupHandler.
func (bh *BackupHandler) OnTarExporting(path string) error {
	return bh.printer.Printf("Exporting to %s\n", path)
}

// OnArtifactPulled implements metadata.BackupHandler.
func (bh *BackupHandler) OnArtifactPulled(tag string, referrerCount, artifactCount int, size int64) error {
	display := tag
	if repo := bh.currentRepo; repo != "" {
		display = strings.TrimPrefix(tag, repo+":")
	}
	if bh.dryRun {
		return bh.printer.Printf("%sDry run: would pull tag %s with %d referrer(s) (%d artifacts, %s)\n", bh.indent(), display, referrerCount, artifactCount, humanize.ToBytes(size))
	}
	if bh.grouped() {
		return bh.printer.Printf("  ✓ %s with %d referrer(s) (%d artifacts, %s)\n", display, referrerCount, artifactCount, humanize.ToBytes(size))
	}
	return bh.printer.Printf("Pulled tag %s with %d referrer(s) (%d artifacts, %s)\n", display, referrerCount, artifactCount, humanize.ToBytes(size))
}

// OnRepositoryCompleted implements metadata.BackupHandler.
func (bh *BackupHandler) OnRepositoryCompleted(_ string, tagCount, artifactCount int, size int64) error {
	if !bh.grouped() {
		return nil
	}
	return bh.printer.Printf("  Repository complete: %d tag(s), %d artifacts, %s\n", tagCount, artifactCount, humanize.ToBytes(size))
}

// OnBackupPartial implements metadata.BackupHandler.
func (bh *BackupHandler) OnBackupPartial(results []metadata.BackupRepositoryResult, written bool) error {
	succeeded := 0
	for _, result := range results {
		if !result.Failed && !result.Skipped {
			succeeded++
		}
	}
	header := "Backup failed"
	if written {
		header = "Partial backup created"
	} else if succeeded > 0 {
		header = "Partial backup not written"
	}
	if err := bh.printer.Printf("%s: %d of %d repositories backed up successfully\n", header, succeeded, len(results)); err != nil {
		return err
	}
	for _, result := range results {
		switch {
		case result.Skipped:
			if err := bh.printer.Printf("  - %s (not backed up)\n", result.Repository); err != nil {
				return err
			}
		case result.Failed:
			reason := result.Reason
			if reason == "" {
				reason = "failed"
			}
			if err := bh.printer.Printf("  ✗ %s (%s)\n", result.Repository, reason); err != nil {
				return err
			}
		default:
			if err := bh.printer.Printf("  ✓ %s (%d tag(s))\n", result.Repository, result.TagCount); err != nil {
				return err
			}
		}
	}
	return nil
}

// OnTagsFound implements metadata.BackupHandler.
func (bh *BackupHandler) OnTagsFound(tags []string) error {
	repo := bh.currentRepo
	if repo == "" {
		repo = bh.repo
	}
	prefix := bh.indent()
	if len(tags) == 0 {
		return bh.printer.Printf("%sNo tags found in %s\n", prefix, repo)
	}
	if len(tags) <= 5 {
		return bh.printer.Printf("%sFound %d tag(s) in %s: %s\n", prefix, len(tags), repo, strings.Join(tags, ", "))
	}
	if err := bh.printer.Printf("%sFound %d tag(s) in %s:\n", prefix, len(tags), repo); err != nil {
		return err
	}
	for _, tag := range tags {
		var err error
		if bh.grouped() {
			err = bh.printer.Printf("    %s\n", tag)
		} else {
			err = bh.printer.Println(tag)
		}
		if err != nil {
			return err
		}
	}
	return nil
}

// Render implements metadata.BackupHandler.
func (bh *BackupHandler) Render() error {
	return nil
}
