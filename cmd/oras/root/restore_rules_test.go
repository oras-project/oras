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
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	ocispec "github.com/opencontainers/image-spec/specs-go/v1"
	"github.com/oras-project/oras-go/v3"
	"github.com/oras-project/oras-go/v3/content/memory"
	"github.com/spf13/cobra"
	"oras.land/oras/cmd/oras/internal/display/displaytest"
	"oras.land/oras/cmd/oras/internal/display/metadata"
	oerrors "oras.land/oras/cmd/oras/internal/errors"
	"oras.land/oras/internal/logutil/logtest"
)

// writeRulesFile writes content to a rules file and returns its path.
func writeRulesFile(t *testing.T, content string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "rules.json")
	if err := os.WriteFile(path, []byte(content), 0600); err != nil {
		t.Fatal(err)
	}
	return path
}

func Test_loadRestoreRules(t *testing.T) {
	longRepository := strings.Repeat("a", maxRepositoryLength+1)
	tests := []struct {
		name    string
		content string
		wantErr string
	}{
		{
			name: "all fields",
			content: `{
				"settings": {"exclude-referrers": true, "fail-fast": true},
				"mappings": [
					{"source": "docker.io/library/nginx", "target": "registry.example.com/web/nginx", "tags": ["1.25"], "tag-mappings": {"1.25": "stable"}, "exclude-referrers": false},
					{"source": "docker.io/library/alpine", "target": "registry.example.com/base/alpine"}
				]
			}`,
		},
		{
			name:    "unknown field",
			content: `{"mappings": [{"source": "docker.io/library/nginx", "target": "registry.example.com/nginx", "exlude-referrers": true}]}`,
			wantErr: `unknown field "exlude-referrers"`,
		},
		{
			name:    "invalid JSON",
			content: `{"mappings": [`,
			wantErr: "invalid rules file",
		},
		{
			name:    "data after the rules",
			content: `{"mappings": [{"source": "docker.io/library/nginx", "target": "registry.example.com/nginx"}]} {}`,
			wantErr: "unexpected data after the rules",
		},
		{
			name:    "no mappings",
			content: `{"settings": {"exclude-referrers": true}}`,
			wantErr: "no mappings",
		},
		{
			name:    "fail-fast false",
			content: `{"settings": {"fail-fast": false}, "mappings": [{"source": "docker.io/library/nginx", "target": "registry.example.com/nginx"}]}`,
			wantErr: `"fail-fast": false is not supported yet`,
		},
		{
			name:    "source without a registry",
			content: `{"mappings": [{"source": "nginx", "target": "registry.example.com/nginx"}]}`,
			wantErr: "mapping 1: invalid source",
		},
		{
			name:    "target with a tag",
			content: `{"mappings": [{"source": "docker.io/library/nginx", "target": "registry.example.com/nginx:v1"}]}`,
			wantErr: "mapping 1: invalid target",
		},
		{
			name:    "invalid target repository",
			content: `{"mappings": [{"source": "docker.io/library/nginx", "target": "registry.example.com/Nginx"}]}`,
			wantErr: "mapping 1: invalid target",
		},
		{
			name:    "target with a URL scheme",
			content: `{"mappings": [{"source": "docker.io/library/nginx", "target": "https://registry.example.com/nginx"}]}`,
			wantErr: "mapping 1: invalid target",
		},
		{
			name:    "target too long",
			content: `{"mappings": [{"source": "docker.io/library/nginx", "target": "registry.example.com/` + longRepository + `"}]}`,
			wantErr: "longer than 255 characters",
		},
		{
			name: "source mapped twice",
			content: `{"mappings": [
				{"source": "docker.io/library/nginx", "target": "registry.example.com/a"},
				{"source": "docker.io/library/nginx", "target": "registry.example.com/b"}
			]}`,
			wantErr: `mapping 2: source "docker.io/library/nginx" is mapped more than once`,
		},
		{
			name:    "tag-mappings key not in tags",
			content: `{"mappings": [{"source": "docker.io/library/nginx", "target": "registry.example.com/nginx", "tags": ["1.26"], "tag-mappings": {"1.25": "stable"}}]}`,
			wantErr: `mapping 1: tag "1.25" in tag-mappings is not in "tags", so it would not be restored`,
		},
		{
			name:    "invalid tag",
			content: `{"mappings": [{"source": "docker.io/library/nginx", "target": "registry.example.com/nginx", "tags": ["not a tag"]}]}`,
			wantErr: `mapping 1: invalid tag "not a tag"`,
		},
		{
			name:    "invalid tag in tag-mappings",
			content: `{"mappings": [{"source": "docker.io/library/nginx", "target": "registry.example.com/nginx", "tag-mappings": {"v1": "not a tag"}}]}`,
			wantErr: `mapping 1: invalid tag "not a tag" in tag-mappings`,
		},
		{
			name:    "duplicate target",
			content: `{"mappings": [{"source": "docker.io/library/nginx", "target": "registry.example.com/prod/nginx", "target": "registry.example.com/test/nginx"}]}`,
			wantErr: `duplicate key "target" in "mappings"`,
		},
		{
			name:    "duplicate target in another case",
			content: `{"mappings": [{"source": "docker.io/library/nginx", "target": "registry.example.com/prod/nginx", "Target": "registry.example.com/test/nginx"}]}`,
			wantErr: `duplicate key "Target" (same as "target") in "mappings"`,
		},
		{
			name:    "duplicate tag in tag-mappings",
			content: `{"mappings": [{"source": "docker.io/library/nginx", "target": "registry.example.com/nginx", "tag-mappings": {"1.25": "stable", "1.25": "old"}}]}`,
			wantErr: `duplicate key "1.25" in "tag-mappings"`,
		},
		{
			name:    "duplicate settings",
			content: `{"settings": {"exclude-referrers": true}, "settings": {}, "mappings": [{"source": "docker.io/library/nginx", "target": "registry.example.com/nginx"}]}`,
			wantErr: `duplicate key "settings"`,
		},
		{
			name:    "duplicate mappings",
			content: `{"mappings": [{"source": "docker.io/library/nginx", "target": "registry.example.com/nginx"}], "mappings": [{"source": "docker.io/library/alpine", "target": "registry.example.com/alpine"}]}`,
			wantErr: `duplicate key "mappings"`,
		},
		{
			name:    "both include-referrers and exclude-referrers in settings",
			content: `{"settings": {"include-referrers": true, "exclude-referrers": false}, "mappings": [{"source": "docker.io/library/nginx", "target": "registry.example.com/nginx"}]}`,
			wantErr: `settings: "include-referrers" and "exclude-referrers" cannot both be set`,
		},
		{
			name:    "both include-referrers and exclude-referrers in mapping",
			content: `{"mappings": [{"source": "docker.io/library/nginx", "target": "registry.example.com/nginx", "include-referrers": false, "exclude-referrers": true}]}`,
			wantErr: `mapping 1: "include-referrers" and "exclude-referrers" cannot both be set`,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rules, err := loadRestoreRules(writeRulesFile(t, tt.content))
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("loadRestoreRules() error = %v, want %q", err, tt.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("loadRestoreRules() error = %v", err)
			}
			if len(rules.Mappings) != 2 || rules.Mappings[0].TagMappings["1.25"] != "stable" || rules.Settings.ExcludeReferrers == nil || !*rules.Settings.ExcludeReferrers {
				t.Errorf("loadRestoreRules() rules = %+v", rules)
			}
		})
	}
}

func Test_restoreRules_targetRegistries(t *testing.T) {
	rules, err := loadRestoreRules(writeRulesFile(t, `{"mappings": [
		{"source": "docker.io/library/nginx", "target": "registry.example.com/web/nginx"},
		{"source": "docker.io/library/alpine", "target": "ghcr.io/example/alpine"},
		{"source": "docker.io/library/redis", "target": "registry.example.com/cache/redis"}
	]}`))
	if err != nil {
		t.Fatal(err)
	}
	if got, want := rules.targetRegistries(), []string{"registry.example.com", "ghcr.io"}; !reflect.DeepEqual(got, want) {
		t.Errorf("targetRegistries() = %v, want %v", got, want)
	}
}

func Test_loadRestoreRules_tagMappingsCaseSensitive(t *testing.T) {
	rules, err := loadRestoreRules(writeRulesFile(t, `{"mappings": [{"source": "docker.io/library/nginx", "target": "registry.example.com/nginx", "tag-mappings": {"v1": "lower", "V1": "upper"}}]}`))
	if err != nil {
		t.Fatalf("loadRestoreRules() error = %v", err)
	}
	if got := rules.Mappings[0].TagMappings; got["v1"] != "lower" || got["V1"] != "upper" {
		t.Errorf("loadRestoreRules() tag-mappings = %v", got)
	}
}

func Test_loadRestoreRules_byteOrderMark(t *testing.T) {
	rules, err := loadRestoreRules(writeRulesFile(t, "\ufeff"+`{"mappings": [{"source": "docker.io/library/nginx", "target": "registry.example.com/nginx"}]}`))
	if err != nil {
		t.Fatalf("loadRestoreRules() error = %v", err)
	}
	if got := rules.targetRegistries(); !reflect.DeepEqual(got, []string{"registry.example.com"}) {
		t.Errorf("loadRestoreRules() target registries = %v, want [registry.example.com]", got)
	}
}

func Test_loadRestoreRules_missingFile(t *testing.T) {
	if _, err := loadRestoreRules(filepath.Join(t.TempDir(), "missing.json")); err == nil || !strings.Contains(err.Error(), "failed to read rules file") {
		t.Fatalf("loadRestoreRules() error = %v, want a read error", err)
	}
}

// Test_loadRestoreRules_firstUnselectedTagMapping checks that, when several
// tag-mappings keys are not in "tags", the error always names the
// lexicographically first of them, whatever order the map is iterated in.
func Test_loadRestoreRules_firstUnselectedTagMapping(t *testing.T) {
	path := writeRulesFile(t, `{"mappings": [{"source": "docker.io/library/nginx", "target": "registry.example.com/nginx", "tags": ["1.26"], "tag-mappings": {"1.26": "latest", "1.25": "stable", "1.23": "older", "1.24": "old", "1.22": "oldest"}}]}`)
	want := `mapping 1: tag "1.22" in tag-mappings is not in "tags", so it would not be restored`
	// Go randomizes map iteration order, so repeated loads would report
	// different keys if the keys were not sorted.
	for range 20 {
		if _, err := loadRestoreRules(path); err == nil || !strings.Contains(err.Error(), want) {
			t.Fatalf("loadRestoreRules() error = %v, want %q", err, want)
		}
	}
}

func Test_restoreRules_apply(t *testing.T) {
	srcRefs := []string{
		"docker.io/library/nginx:1.25",
		"docker.io/library/nginx:1.26",
		"docker.io/library/alpine:3.19",
		"mirror.gcr.io/library/nginx:1.25",
	}
	tags := []string{"1.25", "1.26", "3.19", "1.25"}
	excluded, included := true, false

	tests := []struct {
		name    string
		rules   string
		want    restorePlan
		wantErr string
	}{
		{
			name: "rename, select and rename tags",
			rules: `{"settings": {"exclude-referrers": true}, "mappings": [
				{"source": "docker.io/library/nginx", "target": "registry.example.com/web/nginx", "tags": ["1.25"], "tag-mappings": {"1.25": "stable"}, "exclude-referrers": false},
				{"source": "docker.io/library/alpine", "target": "registry.example.com/base/alpine"}
			]}`,
			want: restorePlan{
				selected:         []int{0, 2},
				dstRepos:         []string{"registry.example.com/web/nginx", "registry.example.com/base/alpine"},
				dstTags:          []string{"stable", "3.19"},
				excludeReferrers: []bool{included, excluded},
				skipped:          []string{"mirror.gcr.io/library/nginx"},
			},
		},
		{
			name: "include-referrers in settings and mapping override",
			rules: `{"settings": {"include-referrers": false}, "mappings": [
				{"source": "docker.io/library/nginx", "target": "registry.example.com/web/nginx", "tags": ["1.25"], "include-referrers": true},
				{"source": "docker.io/library/alpine", "target": "registry.example.com/base/alpine"}
			]}`,
			want: restorePlan{
				selected:         []int{0, 2},
				dstRepos:         []string{"registry.example.com/web/nginx", "registry.example.com/base/alpine"},
				dstTags:          []string{"1.25", "3.19"},
				excludeReferrers: []bool{included, excluded},
				skipped:          []string{"mirror.gcr.io/library/nginx"},
			},
		},
		{
			name: "include-referrers mapping overrides deprecated exclude-referrers setting",
			rules: `{"settings": {"exclude-referrers": true}, "mappings": [
				{"source": "docker.io/library/nginx", "target": "registry.example.com/web/nginx", "tags": ["1.25"], "include-referrers": true},
				{"source": "docker.io/library/alpine", "target": "registry.example.com/base/alpine"}
			]}`,
			want: restorePlan{
				selected:         []int{0, 2},
				dstRepos:         []string{"registry.example.com/web/nginx", "registry.example.com/base/alpine"},
				dstTags:          []string{"1.25", "3.19"},
				excludeReferrers: []bool{included, excluded},
				skipped:          []string{"mirror.gcr.io/library/nginx"},
			},
		},
		{
			name: "consolidate into one target",
			rules: `{"mappings": [
				{"source": "docker.io/library/nginx", "target": "registry.example.com/unified"},
				{"source": "docker.io/library/alpine", "target": "registry.example.com/unified"}
			]}`,
			want: restorePlan{
				selected:         []int{0, 1, 2},
				dstRepos:         []string{"registry.example.com/unified", "registry.example.com/unified", "registry.example.com/unified"},
				dstTags:          []string{"1.25", "1.26", "3.19"},
				excludeReferrers: []bool{false, false, false},
				skipped:          []string{"mirror.gcr.io/library/nginx"},
			},
		},
		{
			name: "two sources write the same tag",
			rules: `{"mappings": [
				{"source": "docker.io/library/nginx", "target": "registry.example.com/nginx"},
				{"source": "mirror.gcr.io/library/nginx", "target": "registry.example.com/nginx"}
			]}`,
			wantErr: `"docker.io/library/nginx:1.25" and "mirror.gcr.io/library/nginx:1.25" both restore to "registry.example.com/nginx:1.25"`,
		},
		{
			name:    "two tags renamed to the same tag",
			rules:   `{"mappings": [{"source": "docker.io/library/nginx", "target": "registry.example.com/nginx", "tag-mappings": {"1.25": "latest", "1.26": "latest"}}]}`,
			wantErr: `both restore to "registry.example.com/nginx:latest"`,
		},
		{
			name: "source and tag not in the backup",
			rules: `{"mappings": [
				{"source": "docker.io/library/redis", "target": "registry.example.com/redis"},
				{"source": "docker.io/library/nginx", "target": "registry.example.com/nginx", "tags": ["1.24"]}
			]}`,
			wantErr: `not found in the backup: source "docker.io/library/redis"; tag "1.24" of "docker.io/library/nginx"`,
		},
		{
			name:    "tag-mappings key not in the backup",
			rules:   `{"mappings": [{"source": "docker.io/library/nginx", "target": "registry.example.com/nginx", "tag-mappings": {"1.25": "stable", "1.52": "next"}}]}`,
			wantErr: `not found in the backup: tag "1.52" in tag-mappings of "docker.io/library/nginx"`,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rules, err := loadRestoreRules(writeRulesFile(t, tt.rules))
			if err != nil {
				t.Fatal(err)
			}
			got, err := rules.apply(srcRefs, tags)
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("apply() error = %v, want %q", err, tt.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("apply() error = %v", err)
			}
			if !reflect.DeepEqual(got, tt.want) {
				t.Errorf("apply() = %+v, want %+v", got, tt.want)
			}
		})
	}
}

func Test_restoreRules_applyTagOnlyBackup(t *testing.T) {
	rules, err := loadRestoreRules(writeRulesFile(t, `{"mappings": [{"source": "docker.io/library/nginx", "target": "registry.example.com/nginx"}]}`))
	if err != nil {
		t.Fatal(err)
	}
	// a backup created by an earlier version records only tags
	_, err = rules.apply([]string{"docker.io/library/nginx:1.25", "v1"}, []string{"1.25", "v1"})
	var oerr *oerrors.Error
	if !errors.As(err, &oerr) || !strings.Contains(err.Error(), `tag "v1" in the backup has no repository`) || !strings.Contains(oerr.Recommendation, "instead of using --rules") {
		t.Fatalf("apply() error = %v, want a tag-only backup error", err)
	}
}

func Test_restoreRules_applyInvalidReference(t *testing.T) {
	rules, err := loadRestoreRules(writeRulesFile(t, `{"mappings": [{"source": "docker.io/library/nginx", "target": "registry.example.com/nginx"}]}`))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := rules.apply([]string{"docker.io/library/nginx:not a tag"}, []string{"not a tag"}); err == nil || !strings.Contains(err.Error(), "invalid reference") {
		t.Fatalf("apply() error = %v, want an invalid reference error", err)
	}
}

func Test_doRestore_rules(t *testing.T) {
	refs := []string{"docker.io/library/nginx:1.25", "docker.io/library/nginx:1.26", "mirror.gcr.io/library/nginx:1.25"}
	run := func(t *testing.T, rulesContent string, dryRun bool) (map[string]*memory.Store, []string, error) {
		t.Helper()
		rules, err := loadRestoreRules(writeRulesFile(t, rulesContent))
		if err != nil {
			t.Fatal(err)
		}
		opts := &restoreOptions{input: newRestoreTestTarWithRefs(t, refs...), rules: rules, dryRun: dryRun}
		recorder := &displaytest.CallRecorder{}
		newTarget, stores := newRestoreTestTargets()
		err = doRestore(context.Background(), opts, slog.New(slog.DiscardHandler), newTarget, time.Now(), &displaytest.RecordingRestoreStatusHandler{Recorder: recorder}, &displaytest.RecordingRestoreMetadataHandler{Recorder: recorder})
		return stores, recorder.Snapshot(), err
	}

	t.Run("rename a repository and a tag", func(t *testing.T) {
		stores, calls, err := run(t, `{"mappings": [{"source": "docker.io/library/nginx", "target": "registry.example.com/web/nginx", "tag-mappings": {"1.25": "stable"}}]}`, false)
		if err != nil {
			t.Fatal(err)
		}
		store, ok := stores["registry.example.com/web/nginx"]
		if !ok || len(stores) != 1 {
			t.Fatalf("restored to %v, want only registry.example.com/web/nginx", stores)
		}
		for _, tag := range []string{"stable", "1.26"} {
			if _, err := store.Resolve(context.Background(), tag); err != nil {
				t.Errorf("tag %q not restored: %v", tag, err)
			}
		}
		if _, err := store.Resolve(context.Background(), "1.25"); err == nil {
			t.Error("tag 1.25 restored without renaming")
		}
		if !slices.Contains(calls, "OnRepositoriesSkipped") {
			t.Errorf("handler calls = %v, want OnRepositoriesSkipped", calls)
		}
	})

	t.Run("dry run pushes nothing", func(t *testing.T) {
		stores, calls, err := run(t, `{"mappings": [{"source": "docker.io/library/nginx", "target": "registry.example.com/web/nginx"}]}`, true)
		if err != nil {
			t.Fatal(err)
		}
		for repo, store := range stores {
			if _, err := store.Resolve(context.Background(), "1.25"); err == nil {
				t.Errorf("dry run pushed tag 1.25 to %s", repo)
			}
		}
		if !slices.Contains(calls, "OnArtifactPushed") {
			t.Errorf("handler calls = %v, want OnArtifactPushed", calls)
		}
	})

	t.Run("tag conflict fails before pushing", func(t *testing.T) {
		stores, _, err := run(t, `{"mappings": [
			{"source": "docker.io/library/nginx", "target": "registry.example.com/nginx"},
			{"source": "mirror.gcr.io/library/nginx", "target": "registry.example.com/nginx"}
		]}`, false)
		if err == nil || !strings.Contains(err.Error(), "tag conflicts") {
			t.Fatalf("doRestore() error = %v, want a tag conflict", err)
		}
		if len(stores) != 0 {
			t.Errorf("restored to %v, want nothing pushed", stores)
		}
	})
}

// pushFailTarget is a memory store that fails to push.
type pushFailTarget struct {
	*memory.Store
}

func (pushFailTarget) Push(context.Context, ocispec.Descriptor, io.Reader) error {
	return errors.New("push failed")
}

func Test_doRestore_rulesFailureNamesRenamedTag(t *testing.T) {
	rules, err := loadRestoreRules(writeRulesFile(t, `{"mappings": [{"source": "docker.io/library/nginx", "target": "registry.example.com/web/nginx", "tags": ["1.25"], "tag-mappings": {"1.25": "stable"}}]}`))
	if err != nil {
		t.Fatal(err)
	}
	opts := &restoreOptions{input: newRestoreTestTarWithRefs(t, "docker.io/library/nginx:1.25"), rules: rules}
	newTarget := func(string) (oras.GraphTarget, error) {
		return pushFailTarget{memory.New()}, nil
	}
	recorder := &displaytest.CallRecorder{}
	err = doRestore(context.Background(), opts, slog.New(slog.DiscardHandler), newTarget, time.Now(), &displaytest.RecordingRestoreStatusHandler{Recorder: recorder}, &displaytest.RecordingRestoreMetadataHandler{Recorder: recorder})
	if err == nil || !strings.Contains(err.Error(), `to "registry.example.com/web/nginx:stable"`) {
		t.Fatalf("doRestore() error = %v, want the renamed target reference", err)
	}
}

func Test_doRestore_rulesExcludeReferrers(t *testing.T) {
	base := memory.New()
	manifest := packTestManifest(t, base, "application/example", nil)
	repoA, repoB := memory.New(), memory.New()
	copyTestDescriptor(t, base, repoA, manifest, "v1")
	copyTestDescriptor(t, base, repoB, manifest, "v1")
	sigA := packTestManifest(t, repoA, "application/vnd.example.sig", &manifest)
	sigB := packTestManifest(t, repoB, "application/vnd.example.sig", &manifest)
	layout := backupTestRepositories(t, true, []backupSource{
		{repository: "localhost:5000/a", tags: []string{"v1"}},
		{repository: "localhost:5000/b", tags: []string{"v1"}},
	}, map[string]oras.GraphTarget{"localhost:5000/a": repoA, "localhost:5000/b": repoB})

	tests := []struct {
		name         string
		flag         bool
		rules        string
		wantA, wantB bool // whether the signature is restored
	}{
		{
			name:  "referrers follow their repository to its target",
			rules: `{"mappings": [{"source": "localhost:5000/a", "target": "localhost:6000/x"}, {"source": "localhost:5000/b", "target": "localhost:6000/y"}]}`,
			wantA: true, wantB: true,
		},
		{
			name:  "mapping overrides the setting",
			rules: `{"settings": {"exclude-referrers": true}, "mappings": [{"source": "localhost:5000/a", "target": "localhost:6000/x", "exclude-referrers": false}, {"source": "localhost:5000/b", "target": "localhost:6000/y"}]}`,
			wantA: true,
		},
		{
			name:  "include-referrers mapping overrides setting",
			rules: `{"settings": {"include-referrers": false}, "mappings": [{"source": "localhost:5000/a", "target": "localhost:6000/x", "include-referrers": true}, {"source": "localhost:5000/b", "target": "localhost:6000/y"}]}`,
			wantA: true,
		},
		{
			name:  "flag excludes every referrer",
			flag:  true,
			rules: `{"mappings": [{"source": "localhost:5000/a", "target": "localhost:6000/x", "exclude-referrers": false}, {"source": "localhost:5000/b", "target": "localhost:6000/y"}]}`,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rules, err := loadRestoreRules(writeRulesFile(t, tt.rules))
			if err != nil {
				t.Fatal(err)
			}
			opts := &restoreOptions{input: layout, rules: rules, excludeReferrers: tt.flag}
			logger, _ := logtest.NewLogger(slog.LevelInfo)
			recorder := &displaytest.CallRecorder{}
			newTarget, stores := newRestoreTestTargets()
			if err := doRestore(context.Background(), opts, logger, newTarget, time.Now(), &displaytest.RecordingRestoreStatusHandler{Recorder: recorder}, &displaytest.RecordingRestoreMetadataHandler{Recorder: recorder}); err != nil {
				t.Fatal(err)
			}
			for repo, want := range map[string]bool{"localhost:6000/x": tt.wantA, "localhost:6000/y": tt.wantB} {
				if want {
					wantSig := sigA
					if repo == "localhost:6000/y" {
						wantSig = sigB
					}
					assertReferrers(t, stores[repo], manifest, wantSig.Digest)
				} else {
					assertReferrers(t, stores[repo], manifest)
				}
			}
		})
	}

	t.Run("explicit include flag overrides rules that exclude referrers", func(t *testing.T) {
		rules, err := loadRestoreRules(writeRulesFile(t, `{"settings": {"include-referrers": false}, "mappings": [{"source": "localhost:5000/a", "target": "localhost:6000/x"}, {"source": "localhost:5000/b", "target": "localhost:6000/y"}]}`))
		if err != nil {
			t.Fatal(err)
		}
		opts := &restoreOptions{input: layout, rules: rules, referrersFlagSet: true, excludeReferrers: false}
		logger, _ := logtest.NewLogger(slog.LevelInfo)
		recorder := &displaytest.CallRecorder{}
		newTarget, stores := newRestoreTestTargets()
		if err := doRestore(context.Background(), opts, logger, newTarget, time.Now(), &displaytest.RecordingRestoreStatusHandler{Recorder: recorder}, &displaytest.RecordingRestoreMetadataHandler{Recorder: recorder}); err != nil {
			t.Fatal(err)
		}
		assertReferrers(t, stores["localhost:6000/x"], manifest, sigA.Digest)
		assertReferrers(t, stores["localhost:6000/y"], manifest, sigB.Digest)
	})
}

func Test_doRestore_rulesTagMappingsKeepReferrerLists(t *testing.T) {
	ctx := context.Background()
	base := memory.New()
	manifest := packTestManifest(t, base, "application/example", nil)
	repo := memory.New()
	copyTestDescriptor(t, base, repo, manifest, "v1")
	signature := packTestManifest(t, repo, "application/vnd.example.sig", &manifest)
	layout := backupTestRepositories(t, true, []backupSource{
		{repository: "localhost:5000/a", tags: []string{"v1"}},
	}, map[string]oras.GraphTarget{"localhost:5000/a": repo})
	listTag, err := referrersTag(manifest)
	if err != nil {
		t.Fatal(err)
	}
	if !containsString(layoutRefNames(t, layout), "localhost:5000/a:"+listTag) {
		t.Fatal("referrer list not stored in the backup")
	}

	restore := func(rulesContent string) (map[string]*memory.Store, error) {
		t.Helper()
		rules, err := loadRestoreRules(writeRulesFile(t, rulesContent))
		if err != nil {
			t.Fatal(err)
		}
		opts := &restoreOptions{input: layout, rules: rules}
		logger, _ := logtest.NewLogger(slog.LevelInfo)
		recorder := &displaytest.CallRecorder{}
		newTarget, stores := newRestoreTestTargets()
		err = doRestore(ctx, opts, logger, newTarget, time.Now(), &displaytest.RecordingRestoreStatusHandler{Recorder: recorder}, &displaytest.RecordingRestoreMetadataHandler{Recorder: recorder})
		return stores, err
	}

	// the referrer list is not a tag, so tag-mappings cannot name it
	stores, err := restore(`{"mappings": [{"source": "localhost:5000/a", "target": "localhost:6000/x", "tag-mappings": {"v1": "stable", "` + listTag + `": "renamed"}}]}`)
	if err == nil || !strings.Contains(err.Error(), fmt.Sprintf("tag %q in tag-mappings", listTag)) {
		t.Fatalf("doRestore() error = %v, want the referrer list rejected as a tag", err)
	}
	if len(stores) != 0 {
		t.Errorf("restored to %v, want nothing pushed", stores)
	}

	stores, err = restore(`{"mappings": [{"source": "localhost:5000/a", "target": "localhost:6000/x", "tag-mappings": {"v1": "stable"}}]}`)
	if err != nil {
		t.Fatal(err)
	}
	store := stores["localhost:6000/x"]
	if _, err := store.Resolve(ctx, "stable"); err != nil {
		t.Errorf("tag v1 not restored as stable: %v", err)
	}
	assertReferrers(t, store, manifest, signature.Digest)
	for _, tag := range []string{"v1", listTag} {
		if _, err := store.Resolve(ctx, tag); err == nil {
			t.Errorf("tag %q pushed, want only stable", tag)
		}
	}
}

func Test_restoreCmd_rulesValidation(t *testing.T) {
	rulesPath := writeRulesFile(t, `{"mappings": [{"source": "docker.io/library/nginx", "target": "registry.example.com/nginx"}]}`)
	tests := []struct {
		name             string
		args             []string
		wantErr          string
		wantAlternatives bool
	}{
		{
			name:             "with a target",
			args:             []string{"--rules", rulesPath, "localhost:5000"},
			wantErr:          `--rules cannot be used with the target "localhost:5000"`,
			wantAlternatives: true,
		},
		{
			name:             "with --include",
			args:             []string{"--rules", rulesPath, "--include", "library/nginx"},
			wantErr:          "--rules cannot be used with --include",
			wantAlternatives: true,
		},
		{
			name:             "with --preserve-source-registry",
			args:             []string{"--rules", rulesPath, "--preserve-source-registry"},
			wantErr:          "--rules cannot be used with --preserve-source-registry",
			wantAlternatives: true,
		},
		{
			name:    "invalid rules file",
			args:    []string{"--rules", writeRulesFile(t, `{"mappings": []}`)},
			wantErr: "no mappings",
		},
		{
			name:    "empty rules file path",
			args:    []string{"--rules="},
			wantErr: "the rules file path cannot be empty",
		},
		{
			name:    "empty rules file path with a target",
			args:    []string{"--rules=", "localhost:5000"},
			wantErr: "the rules file path cannot be empty",
		},
		{
			name:    "neither rules nor a target",
			args:    nil,
			wantErr: "requires exactly 1 argument but got 0",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// The usage in an argument error names the parent command.
			cmd := &cobra.Command{Use: "oras"}
			cmd.AddCommand(restoreCmd())
			cmd.SetOut(io.Discard)
			cmd.SetErr(io.Discard)
			cmd.SetArgs(append([]string{"restore", "--input", t.TempDir()}, tt.args...))
			err := cmd.Execute()
			if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("Execute() error = %v, want %q", err, tt.wantErr)
			}
			if tt.wantAlternatives {
				var oerr *oerrors.Error
				if !errors.As(err, &oerr) || !strings.Contains(oerr.Recommendation, "--include library/alpine registry.io") || !strings.Contains(oerr.Recommendation, "--rules rules.json") {
					t.Errorf("Execute() error = %v, want a recommendation showing both alternatives", err)
				}
			}
		})
	}
}

func Test_restoreCmd_rulesRestores(t *testing.T) {
	// The input is not a backup, so the restore fails after the rules are
	// accepted.
	cmd := restoreCmd()
	cmd.SetOut(io.Discard)
	cmd.SetErr(io.Discard)
	cmd.SetArgs([]string{"--input", t.TempDir(), "--rules", writeRulesFile(t, `{"mappings": [{"source": "docker.io/library/nginx", "target": "registry.example.com/nginx"}]}`)})
	err := cmd.Execute()
	if err == nil || errors.Is(err, errRepositoryCollision) || !strings.Contains(err.Error(), "failed to prepare OCI store") {
		t.Fatalf("Execute() error = %v, want the restore to run", err)
	}
}

func Test_restoreCmd_referrersFlags(t *testing.T) {
	t.Run("default includes referrers", func(t *testing.T) {
		cmd := restoreCmd()
		got, err := cmd.Flags().GetBool("include-referrers")
		if err != nil {
			t.Fatal(err)
		}
		if !got {
			t.Fatalf("--include-referrers default = %v, want true", got)
		}
	})

	t.Run("mutually exclusive flags", func(t *testing.T) {
		cmd := restoreCmd()
		cmd.SetOut(io.Discard)
		cmd.SetErr(io.Discard)
		cmd.SetArgs([]string{"--input", t.TempDir(), "--include-referrers=false", "--exclude-referrers", "localhost:5000"})
		err := cmd.Execute()
		if err == nil || !strings.Contains(err.Error(), "--include-referrers, --exclude-referrers cannot be used at the same time") {
			t.Fatalf("Execute() error = %v, want mutually exclusive flags error", err)
		}
	})

	t.Run("deprecated flag warns and runs", func(t *testing.T) {
		var outBuf, errBuf strings.Builder
		cmd := restoreCmd()
		cmd.SetOut(&outBuf)
		cmd.SetErr(&errBuf)
		cmd.SetArgs([]string{"--input", t.TempDir(), "--exclude-referrers", "localhost:5000"})
		err := cmd.Execute()
		if err == nil || !strings.Contains(err.Error(), "failed to prepare OCI store") {
			t.Fatalf("Execute() error = %v, want the restore to run", err)
		}
		if combined := outBuf.String() + errBuf.String(); !strings.Contains(combined, "has been deprecated") || !strings.Contains(combined, "--include-referrers=false") {
			t.Errorf("deprecation output = %q, want warning pointing to --include-referrers=false", combined)
		}
	})

	t.Run("deprecated rules key warns", func(t *testing.T) {
		var errBuf strings.Builder
		cmd := restoreCmd()
		cmd.SetOut(io.Discard)
		cmd.SetErr(&errBuf)
		rulesPath := writeRulesFile(t, `{"settings": {"exclude-referrers": false}, "mappings": [{"source": "docker.io/library/nginx", "target": "registry.example.com/nginx"}]}`)
		cmd.SetArgs([]string{"--input", t.TempDir(), "--rules", rulesPath})
		err := cmd.Execute()
		if err == nil || !strings.Contains(err.Error(), "failed to prepare OCI store") {
			t.Fatalf("Execute() error = %v, want the restore to run", err)
		}
		if got := errBuf.String(); !strings.Contains(got, `"exclude-referrers" in the rules file is deprecated`) {
			t.Errorf("stderr = %q, want deprecation warning for rules key", got)
		}
	})
}

func Test_restoreCmd_referrersFlagOverridesRules(t *testing.T) {
	srv := httptest.NewServer(http.NotFoundHandler())
	t.Cleanup(srv.Close)
	u, err := url.Parse(srv.URL)
	if err != nil {
		t.Fatal(err)
	}

	base := memory.New()
	manifest := packTestManifest(t, base, "application/example", nil)
	repo := memory.New()
	copyTestDescriptor(t, base, repo, manifest, "v1")
	packTestManifest(t, repo, "application/vnd.example.sig", &manifest)
	layout := backupTestRepositories(t, true, []backupSource{
		{repository: "localhost:5000/a", tags: []string{"v1"}},
	}, map[string]oras.GraphTarget{"localhost:5000/a": repo})

	tests := []struct {
		name      string
		rules     string
		extraArgs []string
		wantText  string
	}{
		{
			name:      "explicit --include-referrers overrides rule excluding referrers",
			rules:     fmt.Sprintf(`{"settings": {"include-referrers": false}, "mappings": [{"source": "localhost:5000/a", "target": %q}]}`, u.Host+"/x"),
			extraArgs: []string{"--include-referrers"},
			wantText:  "1 referrer(s)",
		},
		{
			name:      "explicit --include-referrers=false overrides rule including referrers",
			rules:     fmt.Sprintf(`{"settings": {"include-referrers": true}, "mappings": [{"source": "localhost:5000/a", "target": %q}]}`, u.Host+"/x"),
			extraArgs: []string{"--include-referrers=false"},
			wantText:  "0 referrer(s)",
		},
		{
			name:      "explicit --exclude-referrers=false overrides rule excluding referrers",
			rules:     fmt.Sprintf(`{"settings": {"include-referrers": false}, "mappings": [{"source": "localhost:5000/a", "target": %q}]}`, u.Host+"/x"),
			extraArgs: []string{"--exclude-referrers=false"},
			wantText:  "1 referrer(s)",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var outBuf strings.Builder
			cmd := restoreCmd()
			cmd.SetOut(&outBuf)
			cmd.SetErr(io.Discard)
			args := append([]string{"--dry-run", "--input", layout, "--rules", writeRulesFile(t, tt.rules)}, tt.extraArgs...)
			cmd.SetArgs(args)
			if err := cmd.Execute(); err != nil {
				t.Fatalf("Execute() error = %v", err)
			}
			if got := outBuf.String(); !strings.Contains(got, tt.wantText) {
				t.Errorf("stdout = %q, want %q", got, tt.wantText)
			}
		})
	}
}

func Test_restoreRules_usesExcludeReferrers(t *testing.T) {
	tests := []struct {
		name    string
		content string
		want    bool
	}{
		{
			name:    "include-referrers only",
			content: `{"settings": {"include-referrers": false}, "mappings": [{"source": "docker.io/library/nginx", "target": "registry.example.com/nginx", "include-referrers": true}]}`,
			want:    false,
		},
		{
			name:    "exclude-referrers false in settings",
			content: `{"settings": {"exclude-referrers": false}, "mappings": [{"source": "docker.io/library/nginx", "target": "registry.example.com/nginx"}]}`,
			want:    true,
		},
		{
			name:    "exclude-referrers in mapping",
			content: `{"mappings": [{"source": "docker.io/library/nginx", "target": "registry.example.com/nginx", "exclude-referrers": false}]}`,
			want:    true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rules, err := loadRestoreRules(writeRulesFile(t, tt.content))
			if err != nil {
				t.Fatal(err)
			}
			if got := rules.usesExcludeReferrers(); got != tt.want {
				t.Errorf("usesExcludeReferrers() = %v, want %v", got, tt.want)
			}
		})
	}
}

// completedRestoreHandler records the targets reported when a restore completes.
type completedRestoreHandler struct {
	displaytest.RecordingRestoreMetadataHandler
	targets []string
}

func (h *completedRestoreHandler) OnRestoreCompleted(tagsCount int, targets []string, duration time.Duration) error {
	h.targets = targets
	return h.RecordingRestoreMetadataHandler.OnRestoreCompleted(tagsCount, targets, duration)
}

func Test_doRestore_rulesSeveralRegistries(t *testing.T) {
	ctx := context.Background()
	base := memory.New()
	manifest := packTestManifest(t, base, "application/example", nil)
	repoA, repoB := memory.New(), memory.New()
	copyTestDescriptor(t, base, repoA, manifest, "v1")
	copyTestDescriptor(t, base, repoB, manifest, "v1")
	sigA := packTestManifest(t, repoA, "application/vnd.example.sig", &manifest)
	sigB := packTestManifest(t, repoB, "application/vnd.example.sig", &manifest)
	layout := backupTestRepositories(t, true, []backupSource{
		{repository: "localhost:5000/a", tags: []string{"v1"}},
		{repository: "localhost:5000/b", tags: []string{"v1"}},
	}, map[string]oras.GraphTarget{"localhost:5000/a": repoA, "localhost:5000/b": repoB})

	// the same repository path and tag on two registries is not a conflict
	rules, err := loadRestoreRules(writeRulesFile(t, `{"mappings": [
		{"source": "localhost:5000/a", "target": "registry-a.example.com/app"},
		{"source": "localhost:5000/b", "target": "registry-b.example.com/app"}
	]}`))
	if err != nil {
		t.Fatal(err)
	}
	opts := &restoreOptions{input: layout, rules: rules}
	logger, _ := logtest.NewLogger(slog.LevelInfo)
	recorder := &displaytest.CallRecorder{}
	metadataHandler := &completedRestoreHandler{RecordingRestoreMetadataHandler: displaytest.RecordingRestoreMetadataHandler{Recorder: recorder}}
	newTarget, stores := newRestoreTestTargets()
	if err := doRestore(ctx, opts, logger, newTarget, time.Now(), &displaytest.RecordingRestoreStatusHandler{Recorder: recorder}, metadataHandler); err != nil {
		t.Fatal(err)
	}

	for repo, sig := range map[string]ocispec.Descriptor{"registry-a.example.com/app": sigA, "registry-b.example.com/app": sigB} {
		store, ok := stores[repo]
		if !ok {
			t.Fatalf("restored to %v, want %s", stores, repo)
		}
		if _, err := store.Resolve(ctx, "v1"); err != nil {
			t.Errorf("tag v1 not restored to %s: %v", repo, err)
		}
		assertReferrers(t, store, manifest, sig.Digest)
	}
	if want := []string{"registry-a.example.com", "registry-b.example.com"}; !reflect.DeepEqual(metadataHandler.targets, want) {
		t.Errorf("completed targets = %v, want %v", metadataHandler.targets, want)
	}
}

// stoppedRestoreHandler records the summary reported when a restore stops.
type stoppedRestoreHandler struct {
	displaytest.RecordingRestoreMetadataHandler
	restored, total int
	results         []metadata.RestoreRegistryResult
}

func (h *stoppedRestoreHandler) OnRestoreStopped(restoredCount, totalCount int, results []metadata.RestoreRegistryResult) error {
	h.restored, h.total, h.results = restoredCount, totalCount, results
	return h.RecordingRestoreMetadataHandler.OnRestoreStopped(restoredCount, totalCount, results)
}

func Test_doRestore_rulesStoppedSummary(t *testing.T) {
	refs := []string{"src.example.com/a:v1", "src.example.com/b:v1", "src.example.com/c:v1", "src.example.com/d:v1"}
	rulesContent := `{"mappings": [
		{"source": "src.example.com/a", "target": "registry-a.example.com/app"},
		{"source": "src.example.com/b", "target": "registry-b.example.com/app"},
		{"source": "src.example.com/c", "target": "registry-c.example.com/app"},
		{"source": "src.example.com/d", "target": "registry-d.example.com/app"}
	]}`
	run := func(t *testing.T, newTarget func(string) (oras.GraphTarget, error), metadataHandler metadata.RestoreHandler) error {
		t.Helper()
		rules, err := loadRestoreRules(writeRulesFile(t, rulesContent))
		if err != nil {
			t.Fatal(err)
		}
		opts := &restoreOptions{input: newRestoreTestTarWithRefs(t, refs...), rules: rules}
		return doRestore(context.Background(), opts, slog.New(slog.DiscardHandler), newTarget, time.Now(), &displaytest.RecordingRestoreStatusHandler{Recorder: &displaytest.CallRecorder{}}, metadataHandler)
	}
	newHandler := func() *stoppedRestoreHandler {
		return &stoppedRestoreHandler{RecordingRestoreMetadataHandler: displaytest.RecordingRestoreMetadataHandler{Recorder: &displaytest.CallRecorder{}}}
	}
	want := []metadata.RestoreRegistryResult{
		{Registry: "registry-a.example.com", Restored: 1, Total: 1},
		{Registry: "registry-b.example.com", Restored: 1, Total: 1},
		{Registry: "registry-c.example.com", Total: 1, Failed: true},
		{Registry: "registry-d.example.com", Total: 1},
	}

	t.Run("push fails", func(t *testing.T) {
		newTarget, stores := newRestoreTestTargets()
		handler := newHandler()
		err := run(t, func(repo string) (oras.GraphTarget, error) {
			if strings.HasPrefix(repo, "registry-c.example.com/") {
				return pushFailTarget{memory.New()}, nil
			}
			return newTarget(repo)
		}, handler)
		if err == nil || !strings.Contains(err.Error(), `to "registry-c.example.com/app:v1"`) {
			t.Fatalf("doRestore() error = %v, want the push to registry-c to fail", err)
		}
		if handler.restored != 2 || handler.total != 4 || !reflect.DeepEqual(handler.results, want) {
			t.Errorf("summary = %d of %d, %+v, want 2 of 4, %+v", handler.restored, handler.total, handler.results, want)
		}
		if _, ok := stores["registry-d.example.com/app"]; ok {
			t.Error("restore went on after the failure")
		}
	})

	t.Run("target cannot be prepared", func(t *testing.T) {
		newTarget, _ := newRestoreTestTargets()
		handler := newHandler()
		err := run(t, func(repo string) (oras.GraphTarget, error) {
			if strings.HasPrefix(repo, "registry-c.example.com/") {
				return nil, errors.New("registry unreachable")
			}
			return newTarget(repo)
		}, handler)
		if err == nil || !strings.Contains(err.Error(), "registry unreachable") {
			t.Fatalf("doRestore() error = %v, want the target to fail", err)
		}
		if !reflect.DeepEqual(handler.results, want) {
			t.Errorf("summary = %+v, want %+v", handler.results, want)
		}
	})

	t.Run("summary error is reported", func(t *testing.T) {
		newTarget, _ := newRestoreTestTargets()
		summaryErr := errors.New("display failed")
		handler := &displaytest.RecordingRestoreMetadataHandler{Recorder: &displaytest.CallRecorder{}, StoppedErr: summaryErr}
		err := run(t, func(repo string) (oras.GraphTarget, error) {
			if strings.HasPrefix(repo, "registry-c.example.com/") {
				return pushFailTarget{memory.New()}, nil
			}
			return newTarget(repo)
		}, handler)
		if !errors.Is(err, summaryErr) || !strings.Contains(err.Error(), "registry-c.example.com") {
			t.Fatalf("doRestore() error = %v, want both the restore and the summary errors", err)
		}
	})

	t.Run("no summary on success", func(t *testing.T) {
		newTarget, _ := newRestoreTestTargets()
		handler := newHandler()
		if err := run(t, newTarget, handler); err != nil {
			t.Fatal(err)
		}
		if calls := handler.Recorder.Snapshot(); slices.Contains(calls, "OnRestoreStopped") {
			t.Errorf("handler calls = %v, want no summary", calls)
		}
	})
}
