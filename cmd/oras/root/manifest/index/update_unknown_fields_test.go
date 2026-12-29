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
	"fmt"
	"os"
	"path/filepath"
	"testing"

	ocispec "github.com/opencontainers/image-spec/specs-go/v1"
	"github.com/oras-project/oras-go/v3"
	"github.com/oras-project/oras-go/v3/content/oci"
)

// tagIndex tags the index content in the OCI layout "layout".
func tagIndex(t *testing.T, content, tag string) {
	t.Helper()
	store, err := oci.New("layout")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := oras.TagBytes(t.Context(), store, ocispec.MediaTypeImageIndex, []byte(content), tag); err != nil {
		t.Fatal(err)
	}
}

// updatedIndex updates the index tagged v1 in the OCI layout "layout" with the
// given flags and returns the updated content.
func updatedIndex(t *testing.T, flags ...string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "index.json")
	if err := runUpdate(append([]string{"--oci-layout", "layout:v1", "--output", path}, flags...)); err != nil {
		t.Fatalf("updateCmd() error = %v", err)
	}
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(got)
}

func Test_updateCmd_preservesUnknownFields(t *testing.T) {
	t.Chdir(t.TempDir())
	d := prepareManifests(t, "amd", "arm", "riscv")
	const (
		head    = `{"schemaVersion":2,"mediaType":"application/vnd.oci.image.index.v1+json","x-custom":{"text":"a&b","number":12345678901234567890}`
		subject = `,"subject":{"mediaType":"application/vnd.oci.image.manifest.v1+json","digest":"sha256:58efe73e78fe043ca31b89007a025c594ce12aa7e6da27d21c7b14b50112e255","size":16,"x-subject":"keep"}`
	)
	entry := func(tag string) string {
		return fmt.Sprintf(`{"x-entry":"keep %s & more","mediaType":"application/vnd.oci.image.manifest.v1+json","digest":"%s","size":%d,"platform":{"architecture":"amd64","os":"linux","features":["sse4"]}}`, tag, d[tag], manifestSize(t, tag))
	}
	amd, arm := entry("amd"), entry("arm")
	tagIndex(t, head+`,"manifests":[`+amd+`,`+arm+`],"annotations":{"version":"v1"}`+subject+`}`, "v1")
	tagIndex(t, `{"schemaVersion":2,"manifests":[`+arm+`,`+entry("riscv")+`],"x-merged":true}`, "other")
	added, err := json.Marshal(ocispec.Descriptor{
		MediaType:    ocispec.MediaTypeImageManifest,
		Digest:       d["riscv"],
		Size:         manifestSize(t, "riscv"),
		ArtifactType: "application/vnd.test.riscv",
	})
	if err != nil {
		t.Fatal(err)
	}

	tests := []struct {
		name  string
		flags []string
		want  string
	}{
		{
			name:  "annotation",
			flags: []string{"--annotation", "version=v2", "--annotation", "key=val"},
			want:  head + `,"manifests":[` + amd + `,` + arm + `],"annotations":{"key":"val","version":"v2"}` + subject + `}`,
		},
		{
			name:  "set and remove annotations",
			flags: []string{"--annotation", "key=val", "--remove-annotation", "version"},
			want:  head + `,"manifests":[` + amd + `,` + arm + `],"annotations":{"key":"val"}` + subject + `}`,
		},
		{
			name:  "remove the last annotation",
			flags: []string{"--remove-annotation", "version"},
			want:  head + `,"manifests":[` + amd + `,` + arm + `]` + subject + `}`,
		},
		{
			name:  "artifact type",
			flags: []string{"--artifact-type", "application/vnd.example"},
			want:  head + `,"artifactType":"application/vnd.example","manifests":[` + amd + `,` + arm + `],"annotations":{"version":"v1"}` + subject + `}`,
		},
		{
			name:  "add",
			flags: []string{"--add", "riscv"},
			want:  head + `,"manifests":[` + amd + `,` + arm + `,` + string(added) + `],"annotations":{"version":"v1"}` + subject + `}`,
		},
		{
			name:  "remove",
			flags: []string{"--remove", d["amd"].String()},
			want:  head + `,"manifests":[` + arm + `],"annotations":{"version":"v1"}` + subject + `}`,
		},
		{
			name:  "merge",
			flags: []string{"--merge", "other"},
			want:  head + `,"manifests":[` + amd + `,` + arm + `,` + entry("riscv") + `],"annotations":{"version":"v1"}` + subject + `}`,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := updatedIndex(t, tt.flags...); got != tt.want {
				t.Errorf("updated index =\n%s\nwant\n%s", got, tt.want)
			}
		})
	}
}

func Test_updateCmd_omittedMediaTypeIsNotAdded(t *testing.T) {
	t.Chdir(t.TempDir())
	tagIndex(t, `{"schemaVersion":2,"manifests":[]}`, "v1")
	want := `{"schemaVersion":2,"manifests":[],"annotations":{"key":"val"}}`
	if got := updatedIndex(t, "--annotation", "key=val"); got != want {
		t.Errorf("updated index = %s, want %s", got, want)
	}
}

// An index without unknown fields is still written as ocispec.Index is
// marshalled, so its digest does not depend on how it was updated.
func Test_updateCmd_knownFieldsKeepMarshalledForm(t *testing.T) {
	t.Chdir(t.TempDir())
	d := prepareManifests(t, "amd", "arm", "riscv")
	if err := runCreate([]string{"--oci-layout", "layout:v1", "amd", "arm"}); err != nil {
		t.Fatalf("createCmd() error = %v", err)
	}
	if err := runCreate([]string{"--oci-layout", "layout:other", "riscv"}); err != nil {
		t.Fatalf("createCmd() error = %v", err)
	}
	for _, flags := range [][]string{
		{"--annotation", "url=https://example.com/?a=b&c=d"},
		{"--artifact-type", "application/vnd.example"},
		{"--artifact-type", ""},
		{"--add", "riscv"},
		{"--remove", d["amd"].String()},
		{"--remove", d["amd"].String(), "--remove", d["arm"].String()},
		{"--merge", "other", "--remove", d["arm"].String(), "--artifact-type", "application/vnd.example", "--annotation", "key=val"},
	} {
		t.Run(fmt.Sprint(flags), func(t *testing.T) {
			got := updatedIndex(t, flags...)
			var index ocispec.Index
			if err := json.Unmarshal([]byte(got), &index); err != nil {
				t.Fatal(err)
			}
			want, err := json.Marshal(index)
			if err != nil {
				t.Fatal(err)
			}
			if got != string(want) {
				t.Errorf("updated index =\n%s\nwant\n%s", got, want)
			}
		})
	}
}

// manifestSize returns the size of the manifest with the given tag in the OCI
// layout "layout".
func manifestSize(t *testing.T, tag string) int64 {
	t.Helper()
	store, err := oci.New("layout")
	if err != nil {
		t.Fatal(err)
	}
	desc, err := store.Resolve(t.Context(), tag)
	if err != nil {
		t.Fatal(err)
	}
	return desc.Size
}
