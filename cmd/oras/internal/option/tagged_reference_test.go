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

package option

import (
	"reflect"
	"strings"
	"testing"
)

func TestSplitTaggedReference(t *testing.T) {
	tests := []struct {
		name          string
		raw           string
		wantReference string
		wantExtraTags []string
	}{
		{"no tag", "localhost:5000/repo", "localhost:5000/repo", []string{}},
		{"one tag", "localhost:5000/repo:v1", "localhost:5000/repo:v1", []string{}},
		{"extra tags", "localhost:5000/repo:v1,v2,v3", "localhost:5000/repo:v1", []string{"v2", "v3"}},
		{"extra tags with a digest", "repo@sha256:abc,v1", "repo@sha256:abc", []string{"v1"}},
		{"repeated and empty tags are kept", "repo:v1,v1,", "repo:v1", []string{"v1", ""}},
		{"empty", "", "", []string{}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			reference, extraTags := SplitTaggedReference(tt.raw)
			if reference != tt.wantReference {
				t.Errorf("SplitTaggedReference(%q) reference = %q, want %q", tt.raw, reference, tt.wantReference)
			}
			if !reflect.DeepEqual(extraTags, tt.wantExtraTags) {
				t.Errorf("SplitTaggedReference(%q) extraTags = %q, want %q", tt.raw, extraTags, tt.wantExtraTags)
			}
		})
	}
}

func TestTarget_ParseExtraTags(t *testing.T) {
	target := Target{Type: TargetTypeRemote, Reference: "v1"}
	tests := []struct {
		name    string
		tags    []string
		want    []string
		wantErr string
	}{
		{name: "no tags"},
		{name: "repeats and the tag of the target are dropped", tags: []string{"v2", "v1", "v3", "v2"}, want: []string{"v2", "v3"}},
		{name: "empty tag", tags: []string{"v2", ""}, wantErr: "empty extra tag"},
		{name: "invalid tag", tags: []string{"v2", "!"}, wantErr: "invalid extra tag: "},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := target.ParseExtraTags(tt.tags)
			if tt.wantErr != "" {
				if err == nil || !strings.HasPrefix(err.Error(), tt.wantErr) {
					t.Fatalf("Target.ParseExtraTags(%q) error = %v, want %q", tt.tags, err, tt.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("Target.ParseExtraTags(%q) unexpected error: %v", tt.tags, err)
			}
			if !reflect.DeepEqual(got, tt.want) {
				t.Errorf("Target.ParseExtraTags(%q) = %q, want %q", tt.tags, got, tt.want)
			}
		})
	}
}

func TestParseTaggedRepository(t *testing.T) {
	tests := []struct {
		name     string
		input    string
		wantRepo string
		wantTags []string
		wantErr  bool
	}{
		// Valid cases
		{
			name:     "valid reference with single tag",
			input:    "localhost:5000/repo:v1",
			wantRepo: "localhost:5000/repo",
			wantTags: []string{"v1"},
			wantErr:  false,
		},
		{
			name:     "valid reference with multiple tags",
			input:    "localhost:5000/repo:v1,v2,v3",
			wantRepo: "localhost:5000/repo",
			wantTags: []string{"v1", "v2", "v3"},
			wantErr:  false,
		},
		{
			name:     "repeated tags are listed once",
			input:    "localhost:5000/repo:v1,v2,v1,v2",
			wantRepo: "localhost:5000/repo",
			wantTags: []string{"v1", "v2"},
			wantErr:  false,
		},
		{
			name:     "complex repository path",
			input:    "localhost:5000/org/team/project:v1,v2",
			wantRepo: "localhost:5000/org/team/project",
			wantTags: []string{"v1", "v2"},
			wantErr:  false,
		},
		{
			name:     "reference without tag",
			input:    "localhost:5000/repo",
			wantRepo: "localhost:5000/repo",
			wantTags: nil,
			wantErr:  false,
		},
		{
			name:     "reference with empty tag",
			input:    "localhost:5000/repo:",
			wantRepo: "localhost:5000/repo",
			wantTags: nil,
			wantErr:  false,
		},
		{
			name:     "valid tag with allowed characters",
			input:    "localhost:5000/repo:v1.0-beta_1",
			wantRepo: "localhost:5000/repo",
			wantTags: []string{"v1.0-beta_1"},
			wantErr:  false,
		},
		// Invalid cases
		{
			name:     "empty reference",
			input:    "",
			wantRepo: "",
			wantTags: nil,
			wantErr:  true,
		},
		{
			name:     "empty tag in middle of list",
			input:    "localhost:5000/repo:v1,,v2",
			wantRepo: "localhost:5000/repo",
			wantTags: []string{},
			wantErr:  true,
		},
		{
			name:     "empty first tag with valid second tag",
			input:    "localhost:5000/repo:,v1",
			wantRepo: "localhost:5000/repo",
			wantTags: []string{},
			wantErr:  true,
		},
		{
			name:     "multiple empty tags",
			input:    "localhost:5000/repo:,,",
			wantRepo: "localhost:5000/repo",
			wantTags: []string{},
			wantErr:  true,
		},
		{
			name:     "digest reference not supported",
			input:    "localhost:5000/repo@sha256:a948904f2f0f479b8f8197694b30184b0d2ed1c1cd2a1ec0fb85d299a192a447",
			wantRepo: "",
			wantTags: nil,
			wantErr:  true,
		},
		{
			name:     "digest with additional tags",
			input:    "localhost:5000/repo@sha256:a948904f2f0f479b8f8197694b30184b0d2ed1c1cd2a1ec0fb85d299a192a447,v1",
			wantRepo: "",
			wantTags: nil,
			wantErr:  true,
		},
		{
			name:     "invalid tag format with special chars",
			input:    "localhost:5000/repo:valid,invalid!tag",
			wantRepo: "",
			wantTags: nil,
			wantErr:  true,
		},
		{
			name:     "no repository and tag specified",
			input:    "localhost:5000",
			wantRepo: "",
			wantTags: nil,
			wantErr:  true,
		},
		{
			name:     "no repository specified",
			input:    "localhost:5000:v1",
			wantRepo: "",
			wantTags: nil,
			wantErr:  true,
		},
		{
			name:     "invalid repository format with space",
			input:    "localhost:5000/repo space:v1",
			wantRepo: "",
			wantTags: nil,
			wantErr:  true,
		},
		{
			name:     "invalid tag starting with non-word character",
			input:    "localhost:5000/repo:.invalid",
			wantRepo: "",
			wantTags: nil,
			wantErr:  true,
		},
		{
			name:     "malformed reference with multiple colons",
			input:    "localhost:5000:abc/repo:v1",
			wantRepo: "",
			wantTags: nil,
			wantErr:  true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			repository, references, err := ParseTaggedRepository(tt.input)

			// Check error expectation
			if tt.wantErr {
				if err == nil {
					t.Errorf("expected error but got nil")
				}
				return
			}

			if err != nil {
				t.Errorf("unexpected error: %v", err)
				return
			}

			// Validate results
			if repository != tt.wantRepo {
				t.Errorf("expected repository %q, got %q", tt.wantRepo, repository)
			}
			if !reflect.DeepEqual(references, tt.wantTags) {
				t.Errorf("expected references %v, got %v", tt.wantTags, references)
			}
		})
	}
}

func TestParseTaggedRepository_errorMessage(t *testing.T) {
	tests := []struct {
		name string
		raw  string
		want string
	}{
		{"empty reference", "", "artifact reference cannot be empty"},
		{"digest", "localhost:5000/repo@sha256:abc,v1", `digest references are not supported: "localhost:5000/repo@sha256:abc,v1"`},
		{"empty tag", "localhost:5000/repo:v1,,v2", `empty tag in reference "localhost:5000/repo:v1,,v2"`},
		{"invalid tag", "localhost:5000/repo:v1,a!b", `invalid tag "a!b" in reference "localhost:5000/repo:v1,a!b": invalid reference: invalid tag "a!b"`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if _, _, err := ParseTaggedRepository(tt.raw); err == nil || err.Error() != tt.want {
				t.Errorf("ParseTaggedRepository(%q) error = %v, want %q", tt.raw, err, tt.want)
			}
		})
	}
}
