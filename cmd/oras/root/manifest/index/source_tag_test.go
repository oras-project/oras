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
	"strings"
	"testing"

	"github.com/opencontainers/go-digest"
	"github.com/oras-project/oras-go/v3/content/oci"
)

const (
	testApp   = "localhost:5000/team/app"
	testOther = "localhost:5000/team/other"
)

// tagManifest tags the manifest dgst in the OCI layout "layout" with ref.
func tagManifest(t *testing.T, dgst digest.Digest, ref string) {
	t.Helper()
	store, err := oci.New("layout")
	if err != nil {
		t.Fatal(err)
	}
	desc, err := store.Resolve(t.Context(), dgst.String())
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Tag(t.Context(), desc, ref); err != nil {
		t.Fatal(err)
	}
}

func Test_createCmd_ociLayoutPathSourceTags(t *testing.T) {
	t.Chdir(t.TempDir())
	d := prepareManifests(t, "amd", "arm", "bare", "other")
	tagManifest(t, d["amd"], testApp+":amd64")
	tagManifest(t, d["arm"], testApp+":arm64")
	// the same tag in another repository and without a repository
	tagManifest(t, d["other"], testOther+":amd64")
	tagManifest(t, d["bare"], "amd64")

	tests := []struct {
		name    string
		target  string
		sources []string
		want    []digest.Digest
	}{
		{
			name:    "tags of the target repository",
			target:  testApp + ":idx",
			sources: []string{"amd64", "arm64"},
			want:    []digest.Digest{d["amd"], d["arm"]},
		},
		{
			name:    "tag of another target repository",
			target:  testOther + ":idx",
			sources: []string{"amd64"},
			want:    []digest.Digest{d["other"]},
		},
		{
			name:    "full reference, digest and tag without a repository",
			target:  testApp + ":mixed",
			sources: []string{testOther + ":amd64", d["arm"].String(), "bare"},
			want:    []digest.Digest{d["other"], d["arm"], d["bare"]},
		},
		{
			name:    "target without a repository",
			target:  "idx",
			sources: []string{"amd64"},
			want:    []digest.Digest{d["bare"]},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			args := append([]string{"--oci-layout-path", "layout", tt.target}, tt.sources...)
			if err := runCreate(args); err != nil {
				t.Fatalf("createCmd() error = %v", err)
			}
			assertDigests(t, indexDigests(t, tt.target), tt.want...)
		})
	}

	t.Run("missing tag", func(t *testing.T) {
		err := runCreate([]string{"--oci-layout-path", "layout", testOther + ":missing", "arm64"})
		if want := "could not find the manifest arm64"; err == nil || !strings.Contains(err.Error(), want) {
			t.Fatalf("createCmd() error = %v, want %q", err, want)
		}
	})
}

func Test_updateCmd_ociLayoutPathSourceTags(t *testing.T) {
	t.Chdir(t.TempDir())
	d := prepareManifests(t, "amd", "arm", "s390x")
	tagManifest(t, d["amd"], testApp+":amd64")
	tagManifest(t, d["arm"], testApp+":arm64")
	for _, args := range [][]string{
		{testApp + ":v1", testApp + ":amd64"},
		{testApp + ":extra", d["s390x"].String()},
	} {
		if err := runCreate(append([]string{"--oci-layout-path", "layout"}, args...)); err != nil {
			t.Fatalf("createCmd() error = %v", err)
		}
	}

	if err := runUpdate([]string{"--oci-layout-path", "layout", testApp + ":v1", "--add", "arm64", "--merge", "extra"}); err != nil {
		t.Fatalf("updateCmd() error = %v", err)
	}
	assertDigests(t, indexDigests(t, testApp+":v1"), d["amd"], d["arm"], d["s390x"])
}
