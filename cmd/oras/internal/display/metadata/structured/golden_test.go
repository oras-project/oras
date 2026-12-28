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

package structured

import (
	"bytes"
	"encoding/json"
	"flag"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"

	ocispec "github.com/opencontainers/image-spec/specs-go/v1"
	"oras.land/oras/cmd/oras/internal/display/metadata/model"
	"oras.land/oras/cmd/oras/internal/option"
	"oras.land/oras/cmd/oras/internal/output"
)

var updateGolden = flag.Bool("update", false, "update the golden JSON files")

// TestJSONHandlers_Golden locks the --format json output of each command.
// Update the files with:
//
//	go test ./cmd/oras/internal/display/metadata/structured -run TestJSONHandlers_Golden -update
func TestJSONHandlers_Golden(t *testing.T) {
	tests := []struct {
		name   string
		render func(t *testing.T) string
	}{
		{"attach", renderAttachGolden},
		{"manifest_fetch", renderManifestFetchGolden},
		{"pull", renderPullGolden},
		{"push", renderPushGolden},
		{"check", renderCheckGolden},
		{"discover", renderDiscoverGolden},
		{"repo_list", renderRepoListGolden},
		{"repo_tags", renderRepoTagsGolden},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := tt.render(t)
			goldenPath := filepath.Join("testdata", tt.name+".golden")
			if *updateGolden {
				if err := os.MkdirAll("testdata", 0755); err != nil {
					t.Fatalf("os.MkdirAll() error = %v", err)
				}
				if err := os.WriteFile(goldenPath, []byte(got), 0644); err != nil {
					t.Fatalf("os.WriteFile() error = %v", err)
				}
			}
			want, err := os.ReadFile(goldenPath)
			if err != nil {
				t.Fatalf("os.ReadFile() error = %v; run with -update to create it", err)
			}
			if got != strings.ReplaceAll(string(want), "\r\n", "\n") {
				t.Errorf("JSON output differs from %s:\ngot:\n%s\nwant:\n%s\nRun with -update to regenerate it.", goldenPath, got, want)
			}
		})
	}
}

func goldenManifestDesc() ocispec.Descriptor {
	return ocispec.Descriptor{
		MediaType:    "application/vnd.oci.image.manifest.v1+json",
		Digest:       testDigest,
		Size:         100,
		ArtifactType: "application/vnd.example.signature",
	}
}

func renderAttachGolden(t *testing.T) string {
	t.Helper()
	var buf bytes.Buffer
	handler := NewAttachHandler(&buf, output.PrintPrettyJSON)
	subject := ocispec.Descriptor{
		MediaType: "application/vnd.oci.image.manifest.v1+json",
		Digest:    "sha256:2c26b46b68ffc68ff99b453c1d30413413422d706483bfa0f98a5e886266e7ae",
		Size:      200,
	}
	if err := handler.OnAttached(&option.Target{Path: "localhost:5000/test"}, goldenManifestDesc(), subject); err != nil {
		t.Fatalf("OnAttached() error = %v", err)
	}
	if err := handler.Render(); err != nil {
		t.Fatalf("Render() error = %v", err)
	}
	return buf.String()
}

func renderManifestFetchGolden(t *testing.T) string {
	t.Helper()
	var buf bytes.Buffer
	handler := NewManifestFetchHandler(&buf, output.PrintPrettyJSON, slog.New(slog.DiscardHandler))
	if err := handler.OnFetched(
		"localhost:5000/test",
		goldenManifestDesc(),
		[]byte(`{"schemaVersion":2,"mediaType":"application/vnd.oci.image.manifest.v1+json"}`),
	); err != nil {
		t.Fatalf("OnFetched() error = %v", err)
	}
	return buf.String()
}

func renderPullGolden(t *testing.T) string {
	t.Helper()
	var buf bytes.Buffer
	handler := NewPullHandler(&buf, output.PrintPrettyJSON, "localhost:5000/test")
	outputDir := t.TempDir()
	handler.OnPulled(&option.Target{}, goldenManifestDesc())
	fileDesc := ocispec.Descriptor{
		MediaType: "application/vnd.oci.image.layer.v1.tar+gzip",
		Digest:    testDigest,
		Size:      1024,
	}
	if err := handler.OnFilePulled("test.txt", outputDir, fileDesc, "blobs/sha256/"+testDigest[len("sha256:"):]); err != nil {
		t.Fatalf("OnFilePulled() error = %v", err)
	}
	if err := handler.Render(); err != nil {
		t.Fatalf("Render() error = %v", err)
	}

	// The pulled file path is absolute. Normalize it so the golden file is
	// independent of the temporary directory and operating system.
	absPath, err := filepath.Abs(filepath.Join(outputDir, "test.txt"))
	if err != nil {
		t.Fatalf("filepath.Abs() error = %v", err)
	}
	encoded, err := json.Marshal(absPath)
	if err != nil {
		t.Fatalf("json.Marshal() error = %v", err)
	}
	return strings.ReplaceAll(buf.String(), strings.Trim(string(encoded), `"`), "<output>/test.txt")
}

func renderPushGolden(t *testing.T) string {
	t.Helper()
	var buf bytes.Buffer
	handler := NewPushHandler(&buf, output.PrintPrettyJSON)
	opts := &option.Target{
		RawReference: "localhost:5000/test:v1.0.0",
		Path:         "localhost:5000/test",
		Reference:    "v1.0.0",
	}
	if err := handler.OnCopied(opts, goldenManifestDesc()); err != nil {
		t.Fatalf("OnCopied() error = %v", err)
	}
	if err := handler.Render(); err != nil {
		t.Fatalf("Render() error = %v", err)
	}
	return buf.String()
}

func renderCheckGolden(t *testing.T) string {
	t.Helper()
	var buf bytes.Buffer
	handler := NewCheckHandler(&buf, output.PrintPrettyJSON)
	result := &model.Check{OK: true, Complete: true, Artifacts: []model.CheckedArtifact{{
		Reference:   "localhost:5000/hello@sha256:abc",
		Tags:        []string{"v1"},
		Digest:      "sha256:abc",
		CheckResult: model.NewCheckResult(),
	}}}
	if err := handler.OnChecked(result); err != nil {
		t.Fatalf("OnChecked() error = %v", err)
	}
	if err := handler.Render(); err != nil {
		t.Fatalf("Render() error = %v", err)
	}
	return buf.String()
}

func renderDiscoverGolden(t *testing.T) string {
	t.Helper()
	var buf bytes.Buffer
	subject := goldenManifestDesc()
	signature := ocispec.Descriptor{
		MediaType:    "application/vnd.oci.image.manifest.v1+json",
		Digest:       "sha256:2c26b46b68ffc68ff99b453c1d30413413422d706483bfa0f98a5e886266e7ae",
		Size:         200,
		ArtifactType: "application/vnd.example.signature",
	}
	sbom := ocispec.Descriptor{
		MediaType:    "application/vnd.oci.image.manifest.v1+json",
		Digest:       "sha256:fcde2b2edba56bf408601fb721fe9b5c338d10ee429ea04fae5511b68fbf8fb9",
		Size:         300,
		ArtifactType: "application/vnd.example.sbom",
	}
	handler := NewDiscoverHandler(&buf, output.PrintPrettyJSON, subject, "localhost:5000/test")
	if err := handler.OnDiscovered(signature, subject); err != nil {
		t.Fatalf("OnDiscovered(signature) error = %v", err)
	}
	if err := handler.OnDiscovered(sbom, signature); err != nil {
		t.Fatalf("OnDiscovered(sbom) error = %v", err)
	}
	if err := handler.Render(); err != nil {
		t.Fatalf("Render() error = %v", err)
	}
	return buf.String()
}

func renderRepoListGolden(t *testing.T) string {
	t.Helper()
	var buf bytes.Buffer
	handler := NewRepoListHandler(&buf, output.PrintPrettyJSON, "localhost:5000")
	for _, repo := range []string{"team/app", "team/app/sub"} {
		if err := handler.OnRepositoryListed(repo); err != nil {
			t.Fatalf("OnRepositoryListed(%q) error = %v", repo, err)
		}
	}
	if err := handler.Render(); err != nil {
		t.Fatalf("Render() error = %v", err)
	}
	return buf.String()
}

func renderRepoTagsGolden(t *testing.T) string {
	t.Helper()
	var buf bytes.Buffer
	handler := NewRepoTagsHandler(&buf, output.PrintPrettyJSON, "localhost:5000", "team/app")
	for _, tag := range []string{"v1.0.0", "latest"} {
		if err := handler.OnTagListed(tag); err != nil {
			t.Fatalf("OnTagListed(%q) error = %v", tag, err)
		}
	}
	if err := handler.Render(); err != nil {
		t.Fatalf("Render() error = %v", err)
	}
	return buf.String()
}
