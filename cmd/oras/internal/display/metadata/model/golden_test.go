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

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	ocispec "github.com/opencontainers/image-spec/specs-go/v1"
)

// TestJSONOutputGolden pins the JSON output schema of each command's metadata
// model so field or tag changes show up in review.
func TestJSONOutputGolden(t *testing.T) {
	desc := ocispec.Descriptor{
		MediaType:    "application/vnd.oci.image.manifest.v1+json",
		Digest:       "sha256:e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855",
		Size:         100,
		ArtifactType: "application/vnd.example.artifact",
		Annotations: map[string]string{
			"org.opencontainers.image.title": "test.txt",
		},
	}
	fileDesc := ocispec.Descriptor{
		MediaType: "application/vnd.oci.image.layer.v1.tar+gzip",
		Digest:    "sha256:2c26b46b68ffc68ff99b453c1d30413413422d706483bfa0f98a5e886266e7ae",
		Size:      42,
	}

	tests := []struct {
		name  string
		value any
	}{
		{
			name:  "attach",
			value: NewAttach(desc, "localhost:5000/test"),
		},
		{
			name:  "fetched",
			value: NewFetched("localhost:5000/test", desc, map[string]any{"schemaVersion": 2}),
		},
		{
			name: "pull",
			value: NewPull(
				NewDigestReference("localhost:5000/test", desc.Digest.String()),
				[]File{{
					Path:       "test.txt",
					Descriptor: FromDescriptor("localhost:5000/test", fileDesc),
				}},
			),
		},
		{
			name:  "push",
			value: NewPush(desc, "localhost:5000/test", []string{"latest", "v1"}),
		},
	}

	update := os.Getenv("UPDATE_GOLDEN") != ""
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var buf bytes.Buffer
			encoder := json.NewEncoder(&buf)
			encoder.SetIndent("", "  ")
			if err := encoder.Encode(tt.value); err != nil {
				t.Fatalf("json.NewEncoder().Encode() error = %v", err)
			}

			goldenPath := filepath.Join("testdata", tt.name+".golden.json")
			if update {
				if err := os.MkdirAll("testdata", 0o755); err != nil {
					t.Fatalf("os.MkdirAll() error = %v", err)
				}
				if err := os.WriteFile(goldenPath, buf.Bytes(), 0o644); err != nil {
					t.Fatalf("os.WriteFile() error = %v", err)
				}
			}
			want, err := os.ReadFile(goldenPath)
			if err != nil {
				t.Fatalf("os.ReadFile(%q) error = %v", goldenPath, err)
			}
			if !bytes.Equal(buf.Bytes(), want) {
				t.Errorf("JSON output mismatch for %s\ngot:\n%s\nwant:\n%s", tt.name, buf.String(), want)
			}
		})
	}
}
