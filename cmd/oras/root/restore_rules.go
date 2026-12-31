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
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"slices"
	"strings"

	"github.com/oras-project/oras-go/v3/registry/remote/properties"
	oerrors "oras.land/oras/cmd/oras/internal/errors"
	"oras.land/oras/internal/jsonutil"
	"oras.land/oras/internal/repository"
)

// restoreRules is a rules file that maps the repositories in a backup to
// target repositories.
type restoreRules struct {
	Settings restoreRuleSettings `json:"settings"`
	Mappings []restoreRule       `json:"mappings"`
}

// restoreRuleSettings holds the settings that apply to every mapping.
type restoreRuleSettings struct {
	IncludeReferrers *bool `json:"include-referrers"`
	ExcludeReferrers *bool `json:"exclude-referrers"`
	FailFast         *bool `json:"fail-fast"`
}

// restoreRule maps a source repository in the backup to a target repository.
type restoreRule struct {
	// Source is the source repository <registry>/<repository> in the backup.
	Source string `json:"source"`
	// Target is the target repository <registry>/<repository>.
	Target string `json:"target"`
	// Tags selects the tags to restore. All tags are restored if empty.
	Tags []string `json:"tags"`
	// TagMappings renames tags in the target.
	TagMappings map[string]string `json:"tag-mappings"`
	// IncludeReferrers overrides the setting of the same name.
	IncludeReferrers *bool `json:"include-referrers"`
	// ExcludeReferrers is the deprecated inverse of IncludeReferrers.
	ExcludeReferrers *bool `json:"exclude-referrers"`
}

// usesExcludeReferrers reports whether the rules file sets the deprecated
// "exclude-referrers" key in settings or any mapping.
func (r *restoreRules) usesExcludeReferrers() bool {
	if r.Settings.ExcludeReferrers != nil {
		return true
	}
	return slices.ContainsFunc(r.Mappings, func(m restoreRule) bool {
		return m.ExcludeReferrers != nil
	})
}

// rulesConflictError returns the error for --rules used with what, such as a
// target or a flag, showing both alternatives.
func rulesConflictError(what string) error {
	return &oerrors.Error{
		Err: fmt.Errorf("--rules cannot be used with %s", what),
		Recommendation: `Use either a target, optionally with --include or --preserve-source-registry, e.g. "oras restore --input backup.tar --include library/alpine registry.io",` +
			` or a rules file, e.g. "oras restore --input backup.tar --rules rules.json"`,
	}
}

// loadRestoreRules reads and validates the rules file at path.
func loadRestoreRules(path string) (*restoreRules, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("failed to read rules file %q: %w", path, err)
	}
	data = jsonutil.TrimBOM(data)
	var rules restoreRules
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&rules); err != nil {
		return nil, fmt.Errorf("invalid rules file %q: %w", path, err)
	}
	if _, err := decoder.Token(); !errors.Is(err, io.EOF) {
		return nil, fmt.Errorf("invalid rules file %q: unexpected data after the rules", path)
	}
	// encoding/json keeps only the last value of a repeated key, so a repeated
	// key, e.g. a second "target" or a "Target", would silently replace the
	// earlier value. Tags are case-sensitive, so "v1" and "V1" can both be in
	// "tag-mappings".
	if err := jsonutil.CheckDuplicateFields(data, "tag-mappings"); err != nil {
		return nil, fmt.Errorf("invalid rules file %q: %w", path, err)
	}
	if err := rules.validate(); err != nil {
		return nil, fmt.Errorf("invalid rules file %q: %w", path, err)
	}
	return &rules, nil
}

// validate checks the rules.
func (r *restoreRules) validate() error {
	if r.Settings.IncludeReferrers != nil && r.Settings.ExcludeReferrers != nil {
		return errors.New(`settings: "include-referrers" and "exclude-referrers" cannot both be set`)
	}
	if r.Settings.FailFast != nil && !*r.Settings.FailFast {
		return errors.New(`"fail-fast": false is not supported yet`)
	}
	if len(r.Mappings) == 0 {
		return errors.New("no mappings")
	}
	sources := make(map[string]bool, len(r.Mappings))
	for i := range r.Mappings {
		rule := &r.Mappings[i]
		if rule.IncludeReferrers != nil && rule.ExcludeReferrers != nil {
			return fmt.Errorf(`mapping %d: "include-referrers" and "exclude-referrers" cannot both be set`, i+1)
		}
		source, err := parseRuleRepository(rule.Source)
		if err != nil {
			return fmt.Errorf("mapping %d: invalid source: %w", i+1, err)
		}
		if sources[source.String()] {
			return fmt.Errorf("mapping %d: source %q is mapped more than once", i+1, rule.Source)
		}
		sources[source.String()] = true
		rule.Source = source.String()

		target, err := parseRuleRepository(rule.Target)
		if err != nil {
			return fmt.Errorf("mapping %d: invalid target: %w", i+1, err)
		}
		if len(target.Repository) > maxRepositoryLength {
			return fmt.Errorf("mapping %d: target repository %q is longer than %d characters", i+1, rule.Target, maxRepositoryLength)
		}
		rule.Target = target.String()

		for _, tag := range rule.Tags {
			if err := (properties.Reference{Tag: tag}).ValidateTag(); err != nil {
				return fmt.Errorf("mapping %d: invalid tag %q: %w", i+1, tag, err)
			}
		}
		for _, from := range slices.Sorted(maps.Keys(rule.TagMappings)) {
			for _, tag := range []string{from, rule.TagMappings[from]} {
				if err := (properties.Reference{Tag: tag}).ValidateTag(); err != nil {
					return fmt.Errorf("mapping %d: invalid tag %q in tag-mappings: %w", i+1, tag, err)
				}
			}
			// a tag that "tags" leaves out is not restored, so its mapping
			// would silently do nothing
			if len(rule.Tags) > 0 && !slices.Contains(rule.Tags, from) {
				return fmt.Errorf(`mapping %d: tag %q in tag-mappings is not in "tags", so it would not be restored`, i+1, from)
			}
		}
	}
	return nil
}

// targetRegistries returns the registries of the targets, in the order of the
// mappings.
func (r *restoreRules) targetRegistries() []string {
	var registries []string
	for _, rule := range r.Mappings {
		registry, _, _ := strings.Cut(rule.Target, "/")
		if !slices.Contains(registries, registry) {
			registries = append(registries, registry)
		}
	}
	return registries
}

// parseRuleRepository parses a repository <registry>/<repository> in a rules
// file. Tags and digests are rejected.
func parseRuleRepository(name string) (properties.Reference, error) {
	if err := repository.RejectScheme(name); err != nil {
		return properties.Reference{}, err
	}
	if !strings.Contains(name, "/") {
		return properties.Reference{}, fmt.Errorf("%q must be <registry>/<repository>", name)
	}
	ref, err := properties.NewReference(name)
	if err != nil {
		return properties.Reference{}, err
	}
	if ref.Tag != "" || ref.Digest != "" {
		return properties.Reference{}, fmt.Errorf("%q must be <registry>/<repository> without a tag or digest", name)
	}
	return ref, nil
}

// restorePlan is the result of applying rules to the artifacts in a backup.
type restorePlan struct {
	// selected holds the indexes of the selected artifacts in backup order.
	selected []int
	// dstRepos, dstTags and excludeReferrers are indexed like selected.
	dstRepos         []string
	dstTags          []string
	excludeReferrers []bool
	// skipped holds the source repositories in the backup that no rule maps.
	skipped []string
}

// apply maps the artifacts stored as srcRefs with the given tags to their
// targets. It fails before anything is pushed if the backup records only tags,
// if a source or a tag in the rules is not in the backup, or if two artifacts
// are restored to the same tag of a target repository.
func (r *restoreRules) apply(srcRefs, tags []string) (restorePlan, error) {
	rules := make(map[string]*restoreRule, len(r.Mappings))
	for i := range r.Mappings {
		rules[r.Mappings[i].Source] = &r.Mappings[i]
	}
	var plan restorePlan
	found := make(map[string]bool)     // source repository -> found in the backup
	foundTags := make(map[string]bool) // source repository:tag -> found in the backup
	written := make(map[string]string) // target repository:tag -> source reference
	skipped := make(map[string]bool)   // source repositories already skipped
	var conflicts []string
	for i, srcRef := range srcRefs {
		if isTagOnlyRefName(srcRef) {
			// a backup created by an earlier version records no repository,
			// so no rule can map it
			return restorePlan{}, &oerrors.Error{
				Err:            fmt.Errorf("tag %q in the backup has no repository for the rules to match", srcRef),
				Recommendation: "Backups created by earlier versions record only tags. Restore them to a target <registry>/<repository> instead of using --rules",
			}
		}
		ref, err := properties.NewReference(srcRef)
		if err != nil {
			return restorePlan{}, fmt.Errorf("invalid reference %q in the backup: %w", srcRef, err)
		}
		srcRepo := ref.Registry + "/" + ref.Repository
		rule, ok := rules[srcRepo]
		if !ok {
			if !skipped[srcRepo] {
				skipped[srcRepo] = true
				plan.skipped = append(plan.skipped, srcRepo)
			}
			continue
		}
		found[srcRepo] = true
		foundTags[srcRepo+":"+tags[i]] = true
		if len(rule.Tags) > 0 && !slices.Contains(rule.Tags, tags[i]) {
			continue
		}
		dstTag := tags[i]
		if to, ok := rule.TagMappings[dstTag]; ok {
			dstTag = to
		}
		dstRef := rule.Target + ":" + dstTag
		if prev, ok := written[dstRef]; ok {
			conflicts = append(conflicts, fmt.Sprintf("%q and %q both restore to %q", prev, srcRef, dstRef))
			continue
		}
		written[dstRef] = srcRef
		include := true
		if r.Settings.IncludeReferrers != nil {
			include = *r.Settings.IncludeReferrers
		} else if r.Settings.ExcludeReferrers != nil {
			include = !*r.Settings.ExcludeReferrers
		}
		if rule.IncludeReferrers != nil {
			include = *rule.IncludeReferrers
		} else if rule.ExcludeReferrers != nil {
			include = !*rule.ExcludeReferrers
		}
		plan.selected = append(plan.selected, i)
		plan.dstRepos = append(plan.dstRepos, rule.Target)
		plan.dstTags = append(plan.dstTags, dstTag)
		plan.excludeReferrers = append(plan.excludeReferrers, !include)
	}

	var missing []string
	for _, rule := range r.Mappings {
		if !found[rule.Source] {
			missing = append(missing, fmt.Sprintf("source %q", rule.Source))
			continue
		}
		for _, tag := range rule.Tags {
			if !foundTags[rule.Source+":"+tag] {
				missing = append(missing, fmt.Sprintf("tag %q of %q", tag, rule.Source))
			}
		}
		for _, tag := range slices.Sorted(maps.Keys(rule.TagMappings)) {
			if !foundTags[rule.Source+":"+tag] {
				missing = append(missing, fmt.Sprintf("tag %q in tag-mappings of %q", tag, rule.Source))
			}
		}
	}
	if len(missing) > 0 {
		return restorePlan{}, &oerrors.Error{
			Err:            fmt.Errorf("not found in the backup: %s", strings.Join(missing, "; ")),
			Recommendation: `Sources in the rules file match the <registry>/<repository> recorded in the backup. Use "oras restore --dry-run --input <path> <registry>" to list them`,
		}
	}
	if len(conflicts) > 0 {
		return restorePlan{}, &oerrors.Error{
			Err:            fmt.Errorf("tag conflicts in the target: %s", strings.Join(conflicts, "; ")),
			Recommendation: "Map the conflicting tags to different targets, or rename them with tag-mappings",
		}
	}
	return plan, nil
}
