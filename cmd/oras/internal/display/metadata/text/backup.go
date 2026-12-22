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
	printer   *output.Printer
	repo      string // the repository, when backing up one
	repoCount int
	dryRun    bool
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
	}
	return bh
}

// OnBackupCompleted implements metadata.BackupHandler.
func (bh *BackupHandler) OnBackupCompleted(tagsCount int, path string, duration time.Duration) error {
	if bh.dryRun {
		if bh.repoCount > 1 {
			return bh.printer.Printf("Dry run complete: %d tag(s) from %d repository(ies) would be backed up to %q (no data written)\n", tagsCount, bh.repoCount, path)
		}
		return bh.printer.Printf("Dry run complete: %d tag(s) from %q would be backed up to %q (no data written)\n", tagsCount, bh.repo, path)
	}
	if bh.repoCount > 1 {
		return bh.printer.Printf("Successfully backed up %d tag(s) from %d repository(ies) to %q in %s.\n", tagsCount, bh.repoCount, path, humanize.FormatDuration(duration))
	}
	return bh.printer.Printf("Successfully backed up %d tag(s) from %q to %q in %s.\n", tagsCount, bh.repo, path, humanize.FormatDuration(duration))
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
func (bh *BackupHandler) OnArtifactPulled(tag string, referrerCount int) error {
	if bh.dryRun {
		return bh.printer.Printf("Dry run: would pull tag %s with %d referrer(s)\n", tag, referrerCount)
	}
	// represent duration in a human-readable format
	return bh.printer.Printf("Pulled tag %s with %d referrer(s)\n", tag, referrerCount)
}

// OnTagsFound implements metadata.BackupHandler. When backing up several
// repositories, tags are full references and are listed by repository.
func (bh *BackupHandler) OnTagsFound(tags []string) error {
	if bh.repoCount > 1 {
		return bh.onTagsFoundInRepositories(tags)
	}
	if len(tags) == 0 {
		return bh.printer.Printf("No tags found in %s\n", bh.repo)
	}
	if len(tags) <= 5 {
		// print small number of tags in one line
		return bh.printer.Printf("Found %d tag(s) in %s: %s\n", len(tags), bh.repo, strings.Join(tags, ", "))
	}
	// print large number of tags line by line
	if err := bh.printer.Printf("Found %d tag(s) in %s:\n", len(tags), bh.repo); err != nil {
		return err
	}
	for _, tag := range tags {
		if err := bh.printer.Println(tag); err != nil {
			return err
		}
	}
	return nil
}

// onTagsFoundInRepositories lists the tags of the full references refs by
// repository.
func (bh *BackupHandler) onTagsFoundInRepositories(refs []string) error {
	var repos []string
	tagsByRepo := make(map[string][]string)
	for _, ref := range refs {
		repo, tag := ref, ""
		if i := strings.LastIndex(ref, ":"); i >= 0 {
			repo, tag = ref[:i], ref[i+1:]
		}
		if _, ok := tagsByRepo[repo]; !ok {
			repos = append(repos, repo)
		}
		tagsByRepo[repo] = append(tagsByRepo[repo], tag)
	}
	if err := bh.printer.Printf("Found %d repository(ies) with %d tag(s):\n", len(repos), len(refs)); err != nil {
		return err
	}
	for _, repo := range repos {
		if err := bh.printer.Printf("  - %s: %s\n", repo, strings.Join(tagsByRepo[repo], ", ")); err != nil {
			return err
		}
	}
	return nil
}

// Render implements metadata.BackupHandler.
func (bh *BackupHandler) Render() error {
	return nil
}
