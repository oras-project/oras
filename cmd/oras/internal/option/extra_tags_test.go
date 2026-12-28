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
	"errors"
	"reflect"
	"testing"

	"github.com/oras-project/oras-go/v3/errdef"
)

func TestValidateExtraTags(t *testing.T) {
	tests := []struct {
		name    string
		tags    []string
		wantErr bool
	}{
		{
			name: "no extra tags",
		},
		{
			name: "valid tags",
			tags: []string{"v2", "latest"},
		},
		{
			name:    "empty tag",
			tags:    []string{""},
			wantErr: true,
		},
		{
			name:    "empty tag between valid tags",
			tags:    []string{"v2", "", "v3"},
			wantErr: true,
		},
		{
			name:    "invalid tag",
			tags:    []string{"invalid@@tag"},
			wantErr: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := ValidateExtraTags(tt.tags)
			if (err != nil) != tt.wantErr {
				t.Fatalf("ValidateExtraTags(%q) error = %v, wantErr %t",
					tt.tags, err, tt.wantErr)
			}
		})
	}
}

func TestTarget_ExtraTagReference(t *testing.T) {
	tests := []struct {
		name   string
		target Target
		want   string
	}{
		{
			name:   "remote target",
			target: Target{Type: TargetTypeRemote, Reference: "v1"},
			want:   "v2",
		},
		{
			name:   "OCI layout path with a repository-qualified reference",
			target: Target{Type: TargetTypeOCILayout, Reference: "localhost:5000/repo:v1"},
			want:   "localhost:5000/repo:v2",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := tt.target.ExtraTagReference("v2"); got != tt.want {
				t.Errorf("ExtraTagReference() = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestTarget_ValidateOCILayoutReference(t *testing.T) {
	validDigest := "sha256:44136fa355b3678a1146ad16f7e8649e94fb4fc21fe77e8310c060f61caaff8a"
	tests := []struct {
		name    string
		target  Target
		wantErr bool
	}{
		{
			name:   "remote target ignored",
			target: Target{Type: TargetTypeRemote, Reference: "EVIL TAG"},
		},
		{
			name:   "oci-layout empty reference",
			target: Target{Type: TargetTypeOCILayout, IsOCILayout: true, RawReference: "layout"},
		},
		{
			name:   "oci-layout valid tag",
			target: Target{Type: TargetTypeOCILayout, IsOCILayout: true, RawReference: "layout:v1", Reference: "v1"},
		},
		{
			name:   "oci-layout tag with build metadata",
			target: Target{Type: TargetTypeOCILayout, IsOCILayout: true, RawReference: "layout:v1.0.0+build", Reference: "v1.0.0+build"},
		},
		{
			name:   "oci-layout leading hyphen tag",
			target: Target{Type: TargetTypeOCILayout, IsOCILayout: true, RawReference: "layout:-lead", Reference: "-lead"},
		},
		{
			name:   "oci-layout tag with slash",
			target: Target{Type: TargetTypeOCILayout, IsOCILayout: true, RawReference: "layout:foo/bar", Reference: "foo/bar"},
		},
		{
			name:   "oci-layout valid digest",
			target: Target{Type: TargetTypeOCILayout, IsOCILayout: true, RawReference: "layout@" + validDigest, Reference: validDigest},
		},
		{
			name:    "oci-layout invalid tag with space",
			target:  Target{Type: TargetTypeOCILayout, IsOCILayout: true, RawReference: "layout:EVIL TAG", Reference: "EVIL TAG"},
			wantErr: true,
		},
		{
			name:   "oci-layout path containing @ with valid tag",
			target: Target{Type: TargetTypeOCILayout, IsOCILayout: true, RawReference: "dir@v1/layout:v1", Reference: "v1"},
		},
		{
			name:    "oci-layout invalid digest",
			target:  Target{Type: TargetTypeOCILayout, IsOCILayout: true, RawReference: "layout@not-a-digest", Reference: "not-a-digest"},
			wantErr: true,
		},
		{
			name:   "oci-layout-path empty reference",
			target: Target{Type: TargetTypeOCILayout},
		},
		{
			name:   "oci-layout-path bare tag",
			target: Target{Type: TargetTypeOCILayout, Reference: "v1"},
		},
		{
			name:   "oci-layout-path tag with build metadata",
			target: Target{Type: TargetTypeOCILayout, Reference: "v1.0.0+build"},
		},
		{
			name:   "oci-layout-path mixed-case repository and tag",
			target: Target{Type: TargetTypeOCILayout, Reference: "Foo/Bar:v1"},
		},
		{
			name:   "oci-layout-path edge hyphen and underscore tags",
			target: Target{Type: TargetTypeOCILayout, Reference: "_foo"},
		},
		{
			name:   "oci-layout-path trailing hyphen tag",
			target: Target{Type: TargetTypeOCILayout, Reference: "foo-"},
		},
		{
			name:   "oci-layout-path bare digest",
			target: Target{Type: TargetTypeOCILayout, Reference: validDigest},
		},
		{
			name:   "oci-layout-path host and tag",
			target: Target{Type: TargetTypeOCILayout, Reference: "example.com:test"},
		},
		{
			name:   "oci-layout-path repository and tag",
			target: Target{Type: TargetTypeOCILayout, Reference: "example.com/repo:v1"},
		},
		{
			name:   "oci-layout-path repository with port and tag",
			target: Target{Type: TargetTypeOCILayout, Reference: "localhost:5000/team/app:v1"},
		},
		{
			name:   "oci-layout-path repository and digest",
			target: Target{Type: TargetTypeOCILayout, Reference: "example.com/repo@" + validDigest},
		},
		{
			name:   "oci-layout-path repository with empty tag and digest",
			target: Target{Type: TargetTypeOCILayout, Reference: "example.com/repo:@" + validDigest},
		},
		{
			name:   "oci-layout-path host with empty tag and digest",
			target: Target{Type: TargetTypeOCILayout, Reference: "example.com:@" + validDigest},
		},
		{
			name:    "oci-layout-path invalid bare tag with space",
			target:  Target{Type: TargetTypeOCILayout, Reference: "EVIL TAG"},
			wantErr: true,
		},
		{
			name:    "oci-layout-path invalid repository tag with space",
			target:  Target{Type: TargetTypeOCILayout, Reference: "example.com/repo:EVIL TAG"},
			wantErr: true,
		},
		{
			name:    "oci-layout-path invalid host tag with space",
			target:  Target{Type: TargetTypeOCILayout, Reference: "example.com:EVIL TAG"},
			wantErr: true,
		},
		{
			name:    "oci-layout-path invalid character exclamation",
			target:  Target{Type: TargetTypeOCILayout, Reference: "foo!bar"},
			wantErr: true,
		},
		{
			name:    "oci-layout-path invalid control character newline",
			target:  Target{Type: TargetTypeOCILayout, Reference: "foo\n"},
			wantErr: true,
		},
		{
			name:    "oci-layout-path invalid control character tab",
			target:  Target{Type: TargetTypeOCILayout, Reference: "foo\t"},
			wantErr: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := tt.target.ValidateOCILayoutReference()
			if (err != nil) != tt.wantErr {
				t.Fatalf("ValidateOCILayoutReference() error = %v, wantErr %t", err, tt.wantErr)
			}
			if tt.wantErr && !errors.Is(err, errdef.ErrInvalidReference) {
				t.Fatalf("ValidateOCILayoutReference() error = %v, want ErrInvalidReference", err)
			}
		})
	}
}

func TestValidateOCILayoutRefNames(t *testing.T) {
	tests := []struct {
		name    string
		refs    []string
		wantErr bool
	}{
		{
			name: "no refs",
		},
		{
			name: "valid ref.name values",
			refs: []string{"v1", "v1.0.0+build", "-lead", "example.registry.com/foo:latest", "Foo/Bar:v1"},
		},
		{
			name:    "empty ref",
			refs:    []string{"v1", ""},
			wantErr: true,
		},
		{
			name:    "invalid ref with space after valid ref",
			refs:    []string{"v1", "BAD TAG"},
			wantErr: true,
		},
		{
			name:    "invalid character exclamation",
			refs:    []string{"foo!bar"},
			wantErr: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := ValidateOCILayoutRefNames(tt.refs)
			if (err != nil) != tt.wantErr {
				t.Fatalf("ValidateOCILayoutRefNames(%q) error = %v, wantErr %t", tt.refs, err, tt.wantErr)
			}
			if tt.wantErr && !errors.Is(err, errdef.ErrInvalidReference) {
				t.Fatalf("ValidateOCILayoutRefNames(%q) error = %v, want ErrInvalidReference", tt.refs, err)
			}
		})
	}
}

func TestTarget_UniqueExtraTags(t *testing.T) {
	remote := Target{Type: TargetTypeRemote, Reference: "v1"}
	noReference := Target{Type: TargetTypeRemote}
	layoutPath := Target{Type: TargetTypeOCILayout, Reference: "example.com/foo:v1"}
	tests := []struct {
		name   string
		target Target
		tags   []string
		want   []string
	}{
		{"no tags", remote, nil, nil},
		{"distinct tags", remote, []string{"a", "b"}, []string{"a", "b"}},
		{"repeated tag", remote, []string{"a", "b", "a", "a"}, []string{"a", "b"}},
		{"same as the reference", remote, []string{"a", "v1"}, []string{"a"}},
		{"no reference", noReference, []string{"a", "a"}, []string{"a"}},
		{"empty tags are kept for validation", noReference, []string{"a", ""}, []string{"a", ""}},
		{"empty reference does not hide an empty tag", noReference, []string{""}, []string{""}},
		{"stored under the reference with --oci-layout-path", layoutPath, []string{"v1", "v2", "v2"}, []string{"v2"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := tt.target.UniqueExtraTags(tt.tags); !reflect.DeepEqual(got, tt.want) {
				t.Errorf("Target.UniqueExtraTags(%v) = %v, want %v", tt.tags, got, tt.want)
			}
		})
	}
}
