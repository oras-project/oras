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

package manifestutil

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/opencontainers/go-digest"
	ocispec "github.com/opencontainers/image-spec/specs-go/v1"
)

func TestPlatformMatches(t *testing.T) {
	manifestPlatform := &ocispec.Platform{OS: "windows", Architecture: "amd64", Variant: "v2", OSVersion: "10.0"}
	tests := []struct {
		name     string
		manifest *ocispec.Platform
		target   *ocispec.Platform
		want     bool
	}{
		{name: "nil manifest", target: manifestPlatform},
		{name: "nil target", manifest: manifestPlatform},
		{name: "OS mismatch", manifest: &ocispec.Platform{OS: "linux", Architecture: "amd64"}, target: manifestPlatform},
		{name: "architecture mismatch", manifest: &ocispec.Platform{OS: "windows", Architecture: "arm64"}, target: manifestPlatform},
		{name: "variant mismatch", manifest: &ocispec.Platform{OS: "windows", Architecture: "amd64", Variant: "v1"}, target: manifestPlatform},
		{name: "OS version mismatch", manifest: &ocispec.Platform{OS: "windows", Architecture: "amd64", OSVersion: "11"}, target: manifestPlatform},
		{name: "omitted optional fields match", manifest: manifestPlatform, target: &ocispec.Platform{OS: "windows", Architecture: "amd64"}, want: true},
		{name: "all fields match", manifest: manifestPlatform, target: manifestPlatform, want: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := PlatformMatches(tt.manifest, tt.target); got != tt.want {
				t.Fatalf("PlatformMatches(%#v, %#v) = %t, want %t", tt.manifest, tt.target, got, tt.want)
			}
		})
	}
}

func TestFormatPlatform(t *testing.T) {
	tests := []struct {
		name string
		in   *ocispec.Platform
		want string
	}{
		{name: "unknown", in: nil, want: "<unknown>"},
		{name: "basic", in: &ocispec.Platform{OS: "linux", Architecture: "amd64"}, want: "linux/amd64"},
		{name: "variant and OS version", in: &ocispec.Platform{OS: "windows", Architecture: "amd64", Variant: "v2", OSVersion: "10.0"}, want: "windows/amd64/v2:10.0"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := FormatPlatform(tt.in); got != tt.want {
				t.Fatalf("FormatPlatform(%#v) = %q, want %q", tt.in, got, tt.want)
			}
		})
	}
}

func Test_keepsManifest(t *testing.T) {
	selected := ocispec.Descriptor{Digest: digest.FromString("selected"), Platform: &ocispec.Platform{OS: "linux", Architecture: "amd64"}}
	tests := []struct {
		name              string
		manifest          ocispec.Descriptor
		unselectedSibling *ocispec.Descriptor
		selected          map[int]bool
		want              bool
	}{
		{name: "platformless entry is retained", manifest: ocispec.Descriptor{Digest: digest.FromString("unknown")}, want: true},
		{name: "platformless alias of an unselected manifest is dropped", manifest: ocispec.Descriptor{Digest: digest.FromString("unselected")}, unselectedSibling: &ocispec.Descriptor{Digest: digest.FromString("unselected"), Platform: &ocispec.Platform{OS: "linux", Architecture: "arm64"}}, selected: map[int]bool{0: true}, want: false},
		{name: "selected buildx attestation is retained", manifest: ocispec.Descriptor{Annotations: map[string]string{DockerReferenceDigestAnnotation: selected.Digest.String()}}, selected: map[int]bool{0: true}, want: true},
		{name: "unselected buildx attestation is dropped", manifest: ocispec.Descriptor{Annotations: map[string]string{DockerReferenceDigestAnnotation: digest.FromString("other").String()}}, want: false},
		{name: "unselected platform is dropped", manifest: ocispec.Descriptor{Platform: &ocispec.Platform{OS: "linux", Architecture: "arm64"}}, want: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			manifests := []ocispec.Descriptor{selected}
			if tt.unselectedSibling != nil {
				manifests = append(manifests, *tt.unselectedSibling)
			}
			manifests = append(manifests, tt.manifest)
			if got := keepsManifest(len(manifests)-1, tt.manifest, manifests, tt.selected); got != tt.want {
				t.Fatalf("keepsManifest(%#v) = %t, want %t", tt.manifest, got, tt.want)
			}
		})
	}
}

func TestFilterIndexContent_preservesExtensions(t *testing.T) {
	indexContent := []byte(`{"schemaVersion":2,"mediaType":"application/vnd.oci.image.index.v1+json","x-vendor":{"future":true},"manifests":[{"mediaType":"application/vnd.oci.image.manifest.v1+json","digest":"sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa","size":10,"platform":{"os":"linux","architecture":"amd64","features":["sse4"]},"x-descriptor":"keep"},{"mediaType":"application/vnd.oci.image.manifest.v1+json","digest":"sha256:bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb","size":11,"platform":{"os":"linux","architecture":"arm64"}}]}`)
	filtered, err := FilterIndexContent(indexContent, []int{0})
	if err != nil {
		t.Fatal(err)
	}
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(filtered, &raw); err != nil {
		t.Fatal(err)
	}
	if _, ok := raw["x-vendor"]; !ok {
		t.Fatal("filtered index dropped the top-level extension")
	}
	if !strings.Contains(string(filtered), `"features":["sse4"]`) || !strings.Contains(string(filtered), `"x-descriptor":"keep"`) {
		t.Fatalf("filtered index dropped descriptor extensions: %s", filtered)
	}
	keys := []string{`"schemaVersion"`, `"mediaType"`, `"x-vendor"`, `"manifests"`}
	last := -1
	for _, key := range keys {
		position := strings.Index(string(filtered), key)
		if position <= last {
			t.Fatalf("filtered index changed the source field order for %s: %s", key, filtered)
		}
		last = position
	}
	var manifests []json.RawMessage
	if err := json.Unmarshal(raw["manifests"], &manifests); err != nil {
		t.Fatal(err)
	}
	if len(manifests) != 1 {
		t.Fatalf("filtered manifest count = %d, want 1", len(manifests))
	}
}

func TestFilterIndexContent_errors(t *testing.T) {
	tests := []struct {
		name    string
		content []byte
	}{
		{name: "invalid index", content: []byte("{")},
		{name: "non-object index", content: []byte(`[]`)},
		{name: "missing manifests", content: []byte(`{"schemaVersion":2}`)},
		{name: "invalid manifests", content: []byte(`{"manifests":{}}`)},
		{name: "invalid descriptor", content: []byte(`{"manifests":[1]}`)},
		{name: "trailing index value", content: []byte(`{"manifests":[]} {}`)},
		{name: "trailing manifests value", content: []byte(`{"manifests":[] []}`)},
		{name: "duplicate manifests arrays", content: []byte(`{"manifests":[],"manifests":[]}`)},
		{name: "truncated index object", content: []byte(`{"manifests":[]`)},
		{name: "malformed index value", content: []byte(`{"manifests":[],"extension":invalid}`)},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if _, err := FilterIndexContent(tt.content, nil); err == nil {
				t.Fatal("FilterIndexContent() error = nil, want an error")
			}
		})
	}
}

func Test_filterManifestArray_errors(t *testing.T) {
	tests := []struct {
		name    string
		content []byte
	}{
		{name: "not an array", content: []byte(`{}`)},
		{name: "invalid descriptor", content: []byte(`[1]`)},
		{name: "invalid array value", content: []byte(`[{},]`)},
		{name: "truncated array", content: []byte(`[{} `)},
		{name: "trailing JSON value", content: []byte(`[{}] {}`)},
		{name: "malformed trailing data", content: []byte(`[{}] x`)},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if _, err := filterManifestArray(tt.content, nil); err == nil {
				t.Fatal("filterManifestArray() error = nil, want an error")
			}
		})
	}
}
