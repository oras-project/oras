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

package index

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	ocispec "github.com/opencontainers/image-spec/specs-go/v1"
	"github.com/oras-project/oras-go/v3"
	"github.com/oras-project/oras-go/v3/content"
	"github.com/oras-project/oras-go/v3/content/oci"
	"oras.land/oras/internal/manifestutil"
)

// indexPlatforms returns the platform of each manifest listed by the index
// tagged tag, and "" for a manifest without one.
func indexPlatforms(t *testing.T, tag string) []string {
	t.Helper()
	store, err := oci.New("layout")
	if err != nil {
		t.Fatal(err)
	}
	_, indexBytes, err := oras.FetchBytes(t.Context(), store, tag, oras.DefaultFetchBytesOptions)
	if err != nil {
		t.Fatal(err)
	}
	var index ocispec.Index
	if err := json.Unmarshal(indexBytes, &index); err != nil {
		t.Fatal(err)
	}
	got := []string{}
	for _, m := range index.Manifests {
		if m.Platform == nil {
			got = append(got, "")
			continue
		}
		got = append(got, manifestutil.FormatPlatform(m.Platform))
	}
	return got
}

// prepareImage tags a manifest whose image config has the given content.
func prepareImage(t *testing.T, tag, config string) {
	t.Helper()
	store, err := oci.New("layout")
	if err != nil {
		t.Fatal(err)
	}
	configDesc := content.NewDescriptorFromBytes(ocispec.MediaTypeImageConfig, []byte(config))
	if err := store.Push(t.Context(), configDesc, strings.NewReader(config)); err != nil {
		t.Fatal(err)
	}
	desc, err := oras.PackManifest(t.Context(), store, oras.PackManifestVersion1_1, "", oras.PackManifestOptions{ConfigDescriptor: &configDesc})
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Tag(t.Context(), desc, tag); err != nil {
		t.Fatal(err)
	}
}

func assertPlatforms(t *testing.T, tag string, want ...string) {
	t.Helper()
	if got := indexPlatforms(t, tag); !reflect.DeepEqual(got, want) {
		t.Errorf("index platforms = %q, want %q", got, want)
	}
}

func Test_createCmd_artifactPlatform(t *testing.T) {
	t.Chdir(t.TempDir())
	d := prepareManifests(t, "amd", "arm")
	prepareImage(t, "image", `{"os":"linux","architecture":"s390x"}`)
	if err := runCreate([]string{"--oci-layout", "layout:nested", "amd"}); err != nil {
		t.Fatal(err)
	}
	amd := d["amd"].String()

	tests := []struct {
		name string
		args []string
		want []string
	}{
		{"by tag", []string{"amd", "arm", "--artifact-platform", "amd=linux/amd64", "--artifact-platform", "arm=linux/arm/v7"}, []string{"linux/amd64", "linux/arm/v7"}},
		{"by digest", []string{amd, "--artifact-platform", amd + "=linux/amd64"}, []string{"linux/amd64"}},
		{"os version", []string{"amd", "--artifact-platform", "amd=windows/amd64:10.0.20348.768"}, []string{"windows/amd64:10.0.20348.768"}},
		{"source without a platform", []string{"amd", "arm", "--artifact-platform", "arm=linux/arm64"}, []string{"", "linux/arm64"}},
		{"platform of the config is kept", []string{"image", "amd", "--artifact-platform", "amd=linux/amd64"}, []string{"linux/s390x", "linux/amd64"}},
		{"platform of the config is overridden", []string{"image", "--artifact-platform", "image=linux/amd64"}, []string{"linux/amd64"}},
		{"nested index", []string{"nested", "--artifact-platform", "nested=linux/amd64"}, []string{"linux/amd64"}},
		{"repeated flag", []string{"amd", "--artifact-platform", "amd=linux/amd64", "--artifact-platform", "amd=linux/amd64"}, []string{"linux/amd64"}},
		{"same manifest, platform for the first", []string{"amd", amd, "--artifact-platform", "amd=linux/amd64"}, []string{"linux/amd64"}},
		{"same manifest, platform for the second", []string{"amd", amd, "--artifact-platform", amd + "=linux/amd64"}, []string{"linux/amd64"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if err := runCreate(append([]string{"--oci-layout", "layout:idx"}, tt.args...)); err != nil {
				t.Fatalf("createCmd() error = %v, want nil", err)
			}
			assertPlatforms(t, "idx", tt.want...)
		})
	}
}

func Test_createCmd_artifactPlatform_invalid(t *testing.T) {
	t.Chdir(t.TempDir())
	d := prepareManifests(t, "amd", "arm")
	amd := d["amd"].String()

	tests := []struct {
		name string
		args []string
		want string
	}{
		{"no source", []string{"amd", "--artifact-platform", "linux/amd64"}, "expected format <source>=os"},
		{"empty source", []string{"amd", "--artifact-platform", "=linux/amd64"}, "expected format <source>=os"},
		{"empty platform", []string{"amd", "--artifact-platform", "amd="}, "OS cannot be empty"},
		{"no architecture", []string{"amd", "--artifact-platform", "amd=linux"}, "architecture is required"},
		{"no architecture with os version", []string{"amd", "--artifact-platform", "amd=windows:10.0/1"}, "architecture is required"},
		{"unknown source", []string{"amd", "--artifact-platform", "arm=linux/arm64"}, "arm is not one of the manifests to add"},
		{"conflict for one source", []string{"amd", "--artifact-platform", "amd=linux/amd64", "--artifact-platform", "amd=linux/arm64"}, "more than one platform for amd"},
		{"conflict for one manifest", []string{"amd", amd, "--artifact-platform", "amd=linux/amd64", "--artifact-platform", amd + "=linux/arm64"}, "sets both linux/amd64 and linux/arm64 for the manifest " + amd},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := runCreate(append([]string{"--oci-layout", "layout:idx"}, tt.args...))
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Errorf("createCmd() error = %v, want it to contain %q", err, tt.want)
			}
		})
	}
}

func Test_updateCmd_artifactPlatform(t *testing.T) {
	t.Chdir(t.TempDir())
	d := prepareManifests(t, "amd", "arm")
	amd, arm := d["amd"].String(), d["arm"].String()

	tests := []struct {
		name string
		args []string
		want []string
	}{
		{"new manifest", []string{"--add", "arm", "--artifact-platform", "arm=linux/arm64"}, []string{"linux/amd64", "linux/arm64"}},
		{"new manifest given twice", []string{"--add", "arm", "--add", arm, "--artifact-platform", arm + "=linux/arm64"}, []string{"linux/amd64", "linux/arm64"}},
		{"listed manifest with the same platform", []string{"--add", "amd", "--artifact-platform", "amd=linux/amd64"}, []string{"linux/amd64"}},
		{"replaced manifest", []string{"--remove", amd, "--add", "amd", "--artifact-platform", "amd=darwin/amd64"}, []string{"darwin/amd64"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if err := runCreate([]string{"--oci-layout", "layout:idx", "amd", "--artifact-platform", "amd=linux/amd64"}); err != nil {
				t.Fatal(err)
			}
			if err := runUpdate(append([]string{"--oci-layout", "layout:idx"}, tt.args...)); err != nil {
				t.Fatalf("updateCmd() error = %v, want nil", err)
			}
			assertPlatforms(t, "idx", tt.want...)
		})
	}
}

func Test_updateCmd_artifactPlatform_invalid(t *testing.T) {
	t.Chdir(t.TempDir())
	d := prepareManifests(t, "amd", "arm")
	arm := d["arm"].String()
	if err := runCreate([]string{"--oci-layout", "layout:idx", "amd"}); err != nil {
		t.Fatal(err)
	}

	tests := []struct {
		name string
		args []string
		want string
	}{
		{"no manifest to add", []string{"--artifact-platform", "amd=linux/amd64"}, "amd is not one of the manifests to add"},
		{"listed manifest", []string{"--add", "amd", "--artifact-platform", "amd=linux/amd64"}, "the manifest is already in the index"},
		{"conflict for one manifest", []string{"--add", "arm", "--add", arm, "--artifact-platform", "arm=linux/amd64", "--artifact-platform", arm + "=linux/arm64"}, "sets both linux/amd64 and linux/arm64"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := runUpdate(append([]string{"--oci-layout", "layout:idx"}, tt.args...))
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Errorf("updateCmd() error = %v, want it to contain %q", err, tt.want)
			}
			assertPlatforms(t, "idx", "")
		})
	}
}
