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
	"context"
	"encoding/json"
	"testing"

	"github.com/opencontainers/go-digest"
	ocispec "github.com/opencontainers/image-spec/specs-go/v1"
	"github.com/oras-project/oras-go/v3"
	"github.com/oras-project/oras-go/v3/content"
	"github.com/oras-project/oras-go/v3/content/oci"
)

// prepareManifests packs one manifest per tag into the OCI layout "layout"
// and returns their digests.
func prepareManifests(t *testing.T, tags ...string) map[string]digest.Digest {
	t.Helper()
	ctx := context.Background()
	store, err := oci.New("layout")
	if err != nil {
		t.Fatal(err)
	}
	digests := make(map[string]digest.Digest, len(tags))
	for _, tag := range tags {
		desc, err := oras.PackManifest(ctx, store, oras.PackManifestVersion1_1, "application/vnd.test."+tag, oras.PackManifestOptions{})
		if err != nil {
			t.Fatal(err)
		}
		if err := store.Tag(ctx, desc, tag); err != nil {
			t.Fatal(err)
		}
		digests[tag] = desc.Digest
	}
	return digests
}

// indexDigests returns the manifest digests listed by the index tagged tag.
func indexDigests(t *testing.T, tag string) []digest.Digest {
	t.Helper()
	ctx := context.Background()
	store, err := oci.New("layout")
	if err != nil {
		t.Fatal(err)
	}
	desc, err := store.Resolve(ctx, tag)
	if err != nil {
		t.Fatal(err)
	}
	indexBytes, err := content.FetchAll(ctx, store, desc)
	if err != nil {
		t.Fatal(err)
	}
	var index ocispec.Index
	if err := json.Unmarshal(indexBytes, &index); err != nil {
		t.Fatal(err)
	}
	got := make([]digest.Digest, 0, len(index.Manifests))
	for _, m := range index.Manifests {
		got = append(got, m.Digest)
	}
	return got
}

func assertDigests(t *testing.T, got []digest.Digest, want ...digest.Digest) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("index manifests = %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("index manifests = %v, want %v", got, want)
		}
	}
}

func Test_createCmd_repeatedSourceListedOnce(t *testing.T) {
	t.Chdir(t.TempDir())
	d := prepareManifests(t, "amd", "arm")

	if err := runCreate([]string{"--oci-layout", "layout:idx", "amd", "arm", "amd", d["arm"].String()}); err != nil {
		t.Fatalf("createCmd() error = %v", err)
	}
	assertDigests(t, indexDigests(t, "idx"), d["amd"], d["arm"])
}

func Test_updateCmd_addExistingManifestListedOnce(t *testing.T) {
	t.Chdir(t.TempDir())
	d := prepareManifests(t, "amd", "arm")
	if err := runCreate([]string{"--oci-layout", "layout:idx", "amd"}); err != nil {
		t.Fatalf("createCmd() error = %v", err)
	}

	if err := runUpdate([]string{"--oci-layout", "layout:idx", "--add", "amd", "--add", "arm", "--add", "arm"}); err != nil {
		t.Fatalf("updateCmd() error = %v", err)
	}
	assertDigests(t, indexDigests(t, "idx"), d["amd"], d["arm"])
}

func Test_updateCmd_mergeOverlappingIndexesListedOnce(t *testing.T) {
	t.Chdir(t.TempDir())
	d := prepareManifests(t, "amd", "arm", "s390x")
	if err := runCreate([]string{"--oci-layout", "layout:a", "amd", "arm"}); err != nil {
		t.Fatalf("createCmd() error = %v", err)
	}
	if err := runCreate([]string{"--oci-layout", "layout:b", "arm", "s390x"}); err != nil {
		t.Fatalf("createCmd() error = %v", err)
	}

	if err := runUpdate([]string{"--oci-layout", "layout:a", "--merge", "b"}); err != nil {
		t.Fatalf("updateCmd() error = %v", err)
	}
	assertDigests(t, indexDigests(t, "a"), d["amd"], d["arm"], d["s390x"])
}
