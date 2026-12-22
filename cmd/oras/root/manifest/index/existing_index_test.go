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
	"testing"

	"github.com/oras-project/oras-go/v3/content/oci"
)

func Test_createCmd_existingUntaggedIndex(t *testing.T) {
	t.Chdir(t.TempDir())
	prepareManifests(t, "amd", "arm")

	args := []string{"--oci-layout", "layout", "amd", "arm"}
	if err := runCreate(args); err != nil {
		t.Fatalf("createCmd() error = %v", err)
	}
	if err := runCreate(args); err != nil {
		t.Fatalf("createCmd() of an existing index error = %v, want nil", err)
	}
}

func Test_updateCmd_existingIndexByDigest(t *testing.T) {
	t.Chdir(t.TempDir())
	d := prepareManifests(t, "amd", "arm")
	if err := runCreate([]string{"--oci-layout", "layout:v1", "amd"}); err != nil {
		t.Fatalf("createCmd() error = %v", err)
	}
	store, err := oci.New("layout")
	if err != nil {
		t.Fatal(err)
	}
	v1, err := store.Resolve(t.Context(), "v1")
	if err != nil {
		t.Fatal(err)
	}

	args := []string{"--oci-layout", "layout@" + v1.Digest.String(), "--add", "arm"}
	if err := runUpdate(args); err != nil {
		t.Fatalf("updateCmd() error = %v", err)
	}
	// the updated index is now in the layout without a tag
	if err := runUpdate(append(args, "--tag", "v2", "--tag", "latest")); err != nil {
		t.Fatalf("updateCmd() to an existing index error = %v, want nil", err)
	}
	assertDigests(t, indexDigests(t, "v1"), d["amd"])
	assertDigests(t, indexDigests(t, "v2"), d["amd"], d["arm"])
	assertDigests(t, indexDigests(t, "latest"), d["amd"], d["arm"])
}
