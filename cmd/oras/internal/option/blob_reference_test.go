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

import "testing"

func TestTarget_ParseLayoutPathBlobReference(t *testing.T) {
	const d = "sha256:e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855"
	tests := []struct {
		name   string
		target Target
		want   string
	}{
		{"name@digest", Target{Type: TargetTypeOCILayout, Reference: "example.com/foo@" + d}, d},
		{"name:tag@digest", Target{Type: TargetTypeOCILayout, Reference: "example.com/foo:v1@" + d}, d},
		{"name without a registry", Target{Type: TargetTypeOCILayout, Reference: "foo@" + d}, d},
		{"short name", Target{Type: TargetTypeOCILayout, Reference: "foo"}, ""},
		{"short name with a dash", Target{Type: TargetTypeOCILayout, Reference: "my-blob"}, ""},
		{"short name:tag", Target{Type: TargetTypeOCILayout, Reference: "foo:v1"}, ""},
		{"name with a port", Target{Type: TargetTypeOCILayout, Reference: "localhost:5000/foo"}, ""},
		{"@invalid digest is kept", Target{Type: TargetTypeOCILayout, Reference: "@sha256:abc"}, "@sha256:abc"},
		{"digest", Target{Type: TargetTypeOCILayout, Reference: d}, d},
		{"name only", Target{Type: TargetTypeOCILayout, Reference: "example.com/foo"}, ""},
		{"invalid digest is kept", Target{Type: TargetTypeOCILayout, Reference: "sha256:abc"}, "sha256:abc"},
		{"name@invalid digest is kept", Target{Type: TargetTypeOCILayout, Reference: "example.com/foo@sha256:abc"}, "example.com/foo@sha256:abc"},
		{"--oci-layout is unchanged", Target{Type: TargetTypeOCILayout, IsOCILayout: true, Reference: "example.com/foo"}, "example.com/foo"},
		{"registry is unchanged", Target{Type: TargetTypeRemote, Reference: "v1"}, "v1"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tt.target.ParseLayoutPathBlobReference()
			if tt.target.Reference != tt.want {
				t.Errorf("Reference = %q, want %q", tt.target.Reference, tt.want)
			}
		})
	}
}
