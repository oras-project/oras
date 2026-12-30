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

package root

import (
	"bytes"
	"context"
	"crypto/sha512"
	"encoding/json"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/opencontainers/go-digest"
	"github.com/opencontainers/image-spec/specs-go"
	ocispec "github.com/opencontainers/image-spec/specs-go/v1"
	"github.com/oras-project/oras-go/v3"
	"github.com/oras-project/oras-go/v3/content"
	"github.com/oras-project/oras-go/v3/content/memory"
	"github.com/oras-project/oras-go/v3/content/oci"
	"github.com/oras-project/oras-go/v3/registry"
	"oras.land/oras/cmd/oras/internal/display/displaytest"
	"oras.land/oras/cmd/oras/internal/display/metadata/model"
	orasio "oras.land/oras/internal/io"
	"oras.land/oras/internal/logutil/logtest"
)

func Test_referrersTag(t *testing.T) {
	sha256Digest := digest.FromString("subject")
	tag, err := referrersTag(ocispec.Descriptor{Digest: sha256Digest})
	if err != nil {
		t.Fatal(err)
	}
	if want := "sha256-" + sha256Digest.Encoded(); tag != want {
		t.Fatalf("referrersTag() = %q, want %q", tag, want)
	}

	sum := sha512.Sum512([]byte("subject"))
	sha512Digest := digest.NewDigestFromBytes(digest.SHA512, sum[:])
	tag, err = referrersTag(ocispec.Descriptor{Digest: sha512Digest})
	if err != nil {
		t.Fatal(err)
	}
	if wantPrefix, wantLen := "sha512-", len("sha512-")+referrersTagEncodedLen; !strings.HasPrefix(tag, wantPrefix) || len(tag) != wantLen {
		t.Fatalf("referrersTag() = %q, want a %d-character tag with prefix %s", tag, wantLen, wantPrefix)
	}
	if _, err := digest.Parse("sha512:" + strings.TrimPrefix(tag, "sha512-")); err == nil {
		t.Fatal("truncated sha512 referrers tag parsed as a complete digest")
	}
}

func Test_splitReferrersTag_ordinaryTags(t *testing.T) {
	for _, tag := range []string{"v1", "1.0.0-alpine", "sha256-abcd", "latest"} {
		if _, _, ok := splitReferrersTag(tag); ok {
			t.Errorf("splitReferrersTag(%q) = true, want false", tag)
		}
	}
}

func Test_backupRestore_referrersStayWithTheirRepository(t *testing.T) {
	ctx := context.Background()
	base := memory.New()
	manifest := packTestManifest(t, base, "application/example", nil)
	repoA, repoB := memory.New(), memory.New()
	copyTestDescriptor(t, base, repoA, manifest, "v1")
	copyTestDescriptor(t, base, repoB, manifest, "v1")
	signature := packTestManifest(t, repoA, "application/vnd.example.sig", &manifest)

	layout := backupTestRepositories(t, true, []backupSource{
		{repository: "localhost:5000/a", tags: []string{"v1"}},
		{repository: "localhost:5000/b", tags: []string{"v1"}},
	}, map[string]oras.GraphTarget{"localhost:5000/a": repoA, "localhost:5000/b": repoB})

	listTag, err := referrersTag(manifest)
	if err != nil {
		t.Fatal(err)
	}
	names := layoutRefNames(t, layout)
	if !containsString(names, "localhost:5000/a:"+listTag) {
		t.Fatalf("referrer list for a not stored, refs = %v", names)
	}
	if containsString(names, "localhost:5000/b:"+listTag) {
		t.Fatalf("b has a referrer list, refs = %v", names)
	}
	listed := referrerListManifests(t, layout, "localhost:5000/a:"+listTag)
	if len(listed) != 1 || listed[0].Digest != signature.Digest || listed[0].ArtifactType != "application/vnd.example.sig" {
		t.Fatalf("referrer list = %#v, want the signature", listed)
	}

	stores, hook := restoreTestLayout(t, layout, false)
	if warningsContain(hook) {
		t.Fatalf("warnings = %v, want none", hook.AllEntries())
	}
	assertReferrers(t, stores["localhost:6000/ns/a"], manifest, signature.Digest)
	assertReferrers(t, stores["localhost:6000/ns/b"], manifest)
	if _, err := stores["localhost:6000/ns/a"].Resolve(ctx, listTag); err == nil {
		t.Fatal("referrer list was pushed as a tag")
	}
}

func Test_backupRestore_sameReferrerInBothRepositories(t *testing.T) {
	base := memory.New()
	manifest := packTestManifest(t, base, "application/example", nil)
	repoA, repoB := memory.New(), memory.New()
	copyTestDescriptor(t, base, repoA, manifest, "v1")
	copyTestDescriptor(t, base, repoB, manifest, "v1")
	signature := packTestManifest(t, repoA, "application/vnd.example.sig", &manifest)
	copyTestDescriptor(t, repoA, repoB, signature, "")

	layout := backupTestRepositories(t, true, []backupSource{
		{repository: "localhost:5000/a", tags: []string{"v1"}},
		{repository: "localhost:5000/b", tags: []string{"v1"}},
	}, map[string]oras.GraphTarget{"localhost:5000/a": repoA, "localhost:5000/b": repoB})

	// each repository gets its own list naming the shared referrer
	listTag, err := referrersTag(manifest)
	if err != nil {
		t.Fatal(err)
	}
	for _, repo := range []string{"localhost:5000/a", "localhost:5000/b"} {
		listed := referrerListManifests(t, layout, repo+":"+listTag)
		if len(listed) != 1 || listed[0].Digest != signature.Digest {
			t.Fatalf("%s referrer list = %#v, want only the signature", repo, listed)
		}
	}
	stores, _ := restoreTestLayout(t, layout, false)
	assertReferrers(t, stores["localhost:6000/ns/a"], manifest, signature.Digest)
	assertReferrers(t, stores["localhost:6000/ns/b"], manifest, signature.Digest)
}

func Test_backupRestore_referrerOfReferrer(t *testing.T) {
	ctx := context.Background()
	repoA, repoB := memory.New(), memory.New()
	manifest := packTestManifest(t, repoA, "application/example", nil)
	if err := repoA.Tag(ctx, manifest, "v1"); err != nil {
		t.Fatal(err)
	}
	copyTestDescriptor(t, repoA, repoB, manifest, "v1")
	sbom := packTestManifest(t, repoA, "application/spdx+json", &manifest)
	signature := packTestManifest(t, repoA, "application/vnd.example.sig", &sbom)

	layout, pulled := backupTestRepositoriesWithCounts(t, true, []backupSource{
		{repository: "localhost:5000/a", tags: []string{"v1"}},
		{repository: "localhost:5000/b", tags: []string{"v1"}},
	}, map[string]oras.GraphTarget{"localhost:5000/a": repoA, "localhost:5000/b": repoB})
	// the referrer count includes both levels
	if want := map[string][]int{"localhost:5000/a:v1": {2}, "localhost:5000/b:v1": {0}}; !reflect.DeepEqual(pulled, want) {
		t.Fatalf("backup referrer counts = %v, want %v", pulled, want)
	}
	sbomTag, err := referrersTag(sbom)
	if err != nil {
		t.Fatal(err)
	}
	if !containsString(layoutRefNames(t, layout), "localhost:5000/a:"+sbomTag) {
		t.Fatal("missing referrer list for the SBOM")
	}
	if containsString(layoutRefNames(t, layout), "localhost:5000/b:"+sbomTag) {
		t.Fatal("b has a referrer list for the SBOM")
	}
	manifestTag, err := referrersTag(manifest)
	if err != nil {
		t.Fatal(err)
	}
	listed := referrerListManifests(t, layout, "localhost:5000/a:"+manifestTag)
	if len(listed) != 1 || listed[0].Digest != sbom.Digest {
		t.Fatalf("manifest referrer list = %#v, want only the SBOM", listed)
	}
	stores, _, pushed, err := restoreTestLayoutWithCounts(t, layout, "localhost:6000/ns", false, nil)
	if err != nil {
		t.Fatal(err)
	}
	if want := map[string][]int{"localhost:5000/a:v1": {2}, "localhost:5000/b:v1": {0}}; !reflect.DeepEqual(pushed, want) {
		t.Fatalf("restore referrer counts = %v, want %v", pushed, want)
	}
	assertReferrers(t, stores["localhost:6000/ns/a"], manifest, sbom.Digest)
	assertReferrers(t, stores["localhost:6000/ns/a"], sbom, signature.Digest)
	assertReferrers(t, stores["localhost:6000/ns/b"], manifest)
}

func Test_backupRestore_referrerOnIndexManifest(t *testing.T) {
	for _, indexReferrer := range []bool{false, true} {
		name := "child only"
		if indexReferrer {
			name = "child and index"
		}
		t.Run(name, func(t *testing.T) {
			base := memory.New()
			first := packTestManifest(t, base, "application/example.one", nil)
			second := packTestManifest(t, base, "application/example.two", nil)
			index := pushTestIndex(t, base, first, second)
			repoA, repoB := memory.New(), memory.New()
			copyTestDescriptor(t, base, repoA, index, "v1")
			copyTestDescriptor(t, base, repoB, index, "v1")
			childReferrer := packTestManifest(t, repoA, "application/vnd.example.child", &first)
			var want []digest.Digest
			want = append(want, childReferrer.Digest)
			if indexReferrer {
				own := packTestManifest(t, repoA, "application/vnd.example.index", &index)
				want = append(want, own.Digest)
			}

			layout := backupTestRepositories(t, true, []backupSource{
				{repository: "localhost:5000/a", tags: []string{"v1"}},
				{repository: "localhost:5000/b", tags: []string{"v1"}},
			}, map[string]oras.GraphTarget{"localhost:5000/a": repoA, "localhost:5000/b": repoB})
			childTag, err := referrersTag(first)
			if err != nil {
				t.Fatal(err)
			}
			names := layoutRefNames(t, layout)
			if !containsString(names, "localhost:5000/a:"+childTag) || containsString(names, "localhost:5000/b:"+childTag) {
				t.Fatalf("child referrer lists = %v", names)
			}
			indexTag, err := referrersTag(index)
			if err != nil {
				t.Fatal(err)
			}
			indexList := "localhost:5000/a:" + indexTag
			var indexReferrers []digest.Digest
			if indexReferrer {
				listed := referrerListManifests(t, layout, indexList)
				if len(listed) != 1 || listed[0].Digest != want[1] {
					t.Fatalf("index referrer list = %#v, want only %s", listed, want[1])
				}
				indexReferrers = []digest.Digest{want[1]}
			} else if containsString(names, indexList) {
				t.Fatalf("index referrer list stored, refs = %v", names)
			}
			stores, _ := restoreTestLayout(t, layout, false)
			assertReferrers(t, stores["localhost:6000/ns/a"], first, childReferrer.Digest)
			assertReferrers(t, stores["localhost:6000/ns/b"], first)
			assertReferrers(t, stores["localhost:6000/ns/a"], index, indexReferrers...)
		})
	}
}

// ownChildrenReferrers lists referrers with listReferrersAndChildren.
type ownChildrenReferrers struct {
	*memory.Store
}

func (s ownChildrenReferrers) Referrers(ctx context.Context, desc ocispec.Descriptor, _ string, fn func([]ocispec.Descriptor) error) error {
	referrers, err := listReferrersAndChildren(ctx, s.Store, desc)
	if err != nil {
		return err
	}
	return fn(referrers)
}

func Test_backupRestore_referrerOnNestedManifest(t *testing.T) {
	ctx := context.Background()
	for _, tt := range []struct {
		name string
		// push pushes an artifact around manifest and returns it with the
		// referrers it has besides the one of manifest.
		push func(t *testing.T, repo *memory.Store, manifest ocispec.Descriptor) (ocispec.Descriptor, []ocispec.Descriptor)
	}{
		{
			name: "nested index",
			push: func(t *testing.T, repo *memory.Store, manifest ocispec.Descriptor) (ocispec.Descriptor, []ocispec.Descriptor) {
				t.Helper()
				return pushTestIndex(t, repo, pushTestIndex(t, repo, manifest)), nil
			},
		},
		{
			name: "referrer index",
			push: func(t *testing.T, repo *memory.Store, manifest ocispec.Descriptor) (ocispec.Descriptor, []ocispec.Descriptor) {
				t.Helper()
				root := packTestManifest(t, repo, "application/example.root", nil)
				return root, []ocispec.Descriptor{pushReferrerIndex(t, repo, root, manifest)}
			},
		},
	} {
		for _, ownChildren := range []bool{false, true} {
			name := tt.name
			if ownChildren {
				name += " with its children reported as referrers"
			}
			t.Run(name, func(t *testing.T) {
				repo := memory.New()
				manifest := packTestManifest(t, repo, "application/example", nil)
				root, referrers := tt.push(t, repo, manifest)
				if err := repo.Tag(ctx, root, "v1"); err != nil {
					t.Fatal(err)
				}
				signature := packTestManifest(t, repo, "application/vnd.example.sig", &manifest)
				var src oras.GraphTarget = repo
				if ownChildren {
					src = ownChildrenReferrers{repo}
				}
				sources := []backupSource{{repository: "localhost:5000/a", tags: []string{"v1"}}}
				repos := map[string]oras.GraphTarget{"localhost:5000/a": src}
				wantCounts := map[string][]int{"localhost:5000/a:v1": {len(referrers) + 1}}

				preview, _, err := dryRunBackupTest(t, true, sources, repos)
				if err != nil {
					t.Fatal(err)
				}
				if !reflect.DeepEqual(preview.counts, wantCounts) {
					t.Errorf("dry run referrer counts = %v, want %v", preview.counts, wantCounts)
				}
				layout, pulled := backupTestRepositoriesWithCounts(t, true, sources, repos)
				if !reflect.DeepEqual(pulled, wantCounts) {
					t.Errorf("backup referrer counts = %v, want %v", pulled, wantCounts)
				}
				wantNames := []string{"localhost:5000/a:v1"}
				for _, subject := range append([]ocispec.Descriptor{manifest}, slices.Repeat([]ocispec.Descriptor{root}, len(referrers))...) {
					tag, err := referrersTag(subject)
					if err != nil {
						t.Fatal(err)
					}
					wantNames = append(wantNames, "localhost:5000/a:"+tag)
				}
				names := layoutRefNames(t, layout)
				slices.Sort(names)
				slices.Sort(wantNames)
				if !slices.Equal(names, wantNames) {
					t.Fatalf("references in the backup = %v, want %v", names, wantNames)
				}

				stores, hook, pushed, err := restoreTestLayoutWithCounts(t, layout, "localhost:6000/ns", false, nil)
				if err != nil {
					t.Fatal(err)
				}
				if warningsContain(hook) {
					t.Errorf("warnings = %v, want none", hook.AllEntries())
				}
				if !reflect.DeepEqual(pushed, wantCounts) {
					t.Errorf("restore referrer counts = %v, want %v", pushed, wantCounts)
				}
				restored := stores["localhost:6000/ns/a"]
				assertReferrers(t, restored, manifest, signature.Digest)
				var rootReferrers []digest.Digest
				for _, referrer := range referrers {
					rootReferrers = append(rootReferrers, referrer.Digest)
				}
				assertReferrers(t, restored, root, rootReferrers...)
			})
		}
	}
}

// Test_restore_warnsForReferrerOnNestedManifest covers a layout that holds a
// referrer of a nested manifest but no referrer list.
func Test_restore_warnsForReferrerOnNestedManifest(t *testing.T) {
	ctx := context.Background()
	layout := t.TempDir()
	store, err := oci.New(layout)
	if err != nil {
		t.Fatal(err)
	}
	manifest := packTestManifest(t, store, "application/example", nil)
	root := pushTestIndex(t, store, pushTestIndex(t, store, manifest))
	if err := store.Tag(ctx, root, "localhost:5000/a:v1"); err != nil {
		t.Fatal(err)
	}
	packTestManifest(t, store, "application/vnd.example.sig", &manifest)

	stores, hook := restoreTestLayout(t, layout, false)
	if !warningsContain(hook) {
		t.Errorf("warnings = %v, want a warning for the skipped referrer", hook.AllEntries())
	}
	assertReferrers(t, stores["localhost:6000/ns/a"], manifest)
}

func Test_backupRestore_twoTagsShareOneList(t *testing.T) {
	ctx := context.Background()
	repo := memory.New()
	manifest := packTestManifest(t, repo, "application/example", nil)
	if err := repo.Tag(ctx, manifest, "v1"); err != nil {
		t.Fatal(err)
	}
	if err := repo.Tag(ctx, manifest, "v2"); err != nil {
		t.Fatal(err)
	}
	packTestManifest(t, repo, "application/vnd.example.sig", &manifest)
	layout := backupTestRepositories(t, true, []backupSource{
		{repository: "localhost:5000/a", tags: []string{"v1", "v2"}},
	}, map[string]oras.GraphTarget{"localhost:5000/a": repo})
	listTag, err := referrersTag(manifest)
	if err != nil {
		t.Fatal(err)
	}
	found := 0
	for _, name := range layoutRefNames(t, layout) {
		if strings.HasSuffix(name, ":"+listTag) {
			found++
		}
	}
	if found != 1 {
		t.Fatalf("found %d referrer lists for the shared manifest, want 1", found)
	}
}

func Test_backupRestore_clearsListWhenReferrersAreGone(t *testing.T) {
	for _, multiPlatform := range []bool{false, true} {
		name := "manifest"
		if multiPlatform {
			name = "manifest of an index"
		}
		t.Run(name, func(t *testing.T) {
			base := memory.New()
			subject := packTestManifest(t, base, "application/example", nil)
			root := subject
			if multiPlatform {
				root = pushTestIndex(t, base, subject)
			}
			repoA, repoB, repoC := memory.New(), memory.New(), memory.New()
			for _, repo := range []*memory.Store{repoA, repoB, repoC} {
				copyTestDescriptor(t, base, repo, root, "v1")
			}
			packTestManifest(t, repoA, "application/spdx+json", &subject)
			signature := packTestManifest(t, repoB, "application/vnd.example.sig", &subject)
			sources := []backupSource{
				{repository: "localhost:5000/a", tags: []string{"v1"}},
				{repository: "localhost:5000/b", tags: []string{"v1"}},
				{repository: "localhost:5000/c", tags: []string{"v1"}},
			}
			repos := map[string]oras.GraphTarget{"localhost:5000/a": repoA, "localhost:5000/b": repoB, "localhost:5000/c": repoC}
			layout := backupTestRepositories(t, true, sources, repos)

			// the SBOM is deleted from a, and the backup is repeated
			repos["localhost:5000/a"] = repoC
			pulled := backupTestRepositoriesTo(t, layout, true, sources, repos)
			if want := map[string][]int{"localhost:5000/a:v1": {0}, "localhost:5000/b:v1": {1}, "localhost:5000/c:v1": {0}}; !reflect.DeepEqual(pulled, want) {
				t.Fatalf("backup referrer counts = %v, want %v", pulled, want)
			}
			listTag, err := referrersTag(subject)
			if err != nil {
				t.Fatal(err)
			}
			if containsString(layoutRefNames(t, layout), "localhost:5000/c:"+listTag) {
				t.Fatal("c has a referrer list, want none because it never had referrers")
			}

			stores, hook, pushed, err := restoreTestLayoutWithCounts(t, layout, "localhost:6000/ns", false, nil)
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(pushed, pulled) {
				t.Fatalf("restore referrer counts = %v, want %v", pushed, pulled)
			}
			if warningsContain(hook) {
				t.Fatalf("warnings = %v, want none", hook.AllEntries())
			}
			assertReferrers(t, stores["localhost:6000/ns/a"], subject)
			assertReferrers(t, stores["localhost:6000/ns/b"], subject, signature.Digest)
			assertReferrers(t, stores["localhost:6000/ns/c"], subject)
		})
	}
}

func Test_backupRestore_replacedReferrerDoesNotWarn(t *testing.T) {
	base := memory.New()
	subject := packTestManifest(t, base, "application/example", nil)
	before, after, other := memory.New(), memory.New(), memory.New()
	for _, repo := range []*memory.Store{before, after, other} {
		copyTestDescriptor(t, base, repo, subject, "v1")
	}
	packTestManifest(t, before, "application/spdx+json", &subject)
	sbom := packTestManifest(t, after, "application/vnd.cyclonedx+json", &subject)
	sources := []backupSource{
		{repository: "localhost:5000/a", tags: []string{"v1"}},
		{repository: "localhost:5000/b", tags: []string{"v1"}},
	}
	repos := map[string]oras.GraphTarget{"localhost:5000/a": before, "localhost:5000/b": other}
	layout := backupTestRepositories(t, true, sources, repos)

	// the SBOM of a is replaced, and the backup is repeated
	repos["localhost:5000/a"] = after
	backupTestRepositoriesTo(t, layout, true, sources, repos)

	stores, hook := restoreTestLayout(t, layout, false)
	for _, warning := range []string{skippedReferrersWarning, unnamedReferrersWarning} {
		if logContains(hook, warning) {
			t.Errorf("restore warned %q, want no warning", warning)
		}
	}
	assertReferrers(t, stores["localhost:6000/ns/a"], subject, sbom.Digest)
	assertReferrers(t, stores["localhost:6000/ns/b"], subject)

	// discover reads the same lists
	refA := "localhost:5000/a:v1"
	node, stderr := runDiscoverJSONWithStderr(t, layout, refA)
	if strings.Contains(stderr, unnamedReferrersWarning) {
		t.Errorf("discover %s stderr = %q, want no warning", refA, stderr)
	}
	assertDiscoverDigests(t, node, sbom.Digest)
}

func Test_backupRestore_replacedReferrersAreKeptInTheList(t *testing.T) {
	ctx := context.Background()
	base := memory.New()
	subject := packTestManifest(t, base, "application/example", nil)
	sources := []backupSource{{repository: "localhost:5000/a", tags: []string{"v1"}}}
	listTag, err := referrersTag(subject)
	if err != nil {
		t.Fatal(err)
	}

	var repos []*memory.Store
	for _, artifactType := range []string{"application/a", "application/b", "", "application/c"} {
		repo := memory.New()
		copyTestDescriptor(t, base, repo, subject, "v1")
		if artifactType != "" {
			packTestManifest(t, repo, artifactType, &subject)
		}
		repos = append(repos, repo)
	}

	// the referrer changes, is gone, comes back, and stays the same
	layout := t.TempDir()
	var lists []digest.Digest
	for _, repo := range append(repos, repos[3]) {
		backupTestRepositoriesTo(t, layout, true, sources, map[string]oras.GraphTarget{"localhost:5000/a": repo})
		store, err := oci.New(layout)
		if err != nil {
			t.Fatal(err)
		}
		list, err := store.Resolve(ctx, "localhost:5000/a:"+listTag)
		if err != nil {
			t.Fatal(err)
		}
		lists = append(lists, list.Digest)
	}
	if lists[4] != lists[3] {
		t.Errorf("list of an unchanged backup = %s, want %s", lists[4], lists[3])
	}
	if _, hook := restoreTestLayout(t, layout, false); logContains(hook, unnamedReferrersWarning) {
		t.Errorf("warnings = %v, want none", hook.AllEntries())
	}
}

func Test_backup_forgetsReplacedReferrersTheLayoutDoesNotHold(t *testing.T) {
	ctx := context.Background()
	base := memory.New()
	subject := packTestManifest(t, base, "application/example", nil)
	sources := []backupSource{{repository: "localhost:5000/a", tags: []string{"v1"}}}
	listTag, err := referrersTag(subject)
	if err != nil {
		t.Fatal(err)
	}

	layout := t.TempDir()
	var referrers []ocispec.Descriptor
	backup := func(artifactType string) []digest.Digest {
		t.Helper()
		repo := memory.New()
		copyTestDescriptor(t, base, repo, subject, "v1")
		referrers = append(referrers, packTestManifest(t, repo, artifactType, &subject))
		backupTestRepositoriesTo(t, layout, true, sources, map[string]oras.GraphTarget{"localhost:5000/a": repo})
		store, err := oci.New(layout)
		if err != nil {
			t.Fatal(err)
		}
		list, err := store.Resolve(ctx, "localhost:5000/a:"+listTag)
		if err != nil {
			t.Fatal(err)
		}
		index, err := fetchIndex(ctx, store, list)
		if err != nil {
			t.Fatal(err)
		}
		return replacedReferrers(index)
	}

	backup("application/a")
	backup("application/b")
	want := []digest.Digest{referrers[0].Digest, referrers[1].Digest}
	slices.Sort(want)
	if got := backup("application/c"); !slices.Equal(got, want) {
		t.Fatalf("replaced referrers = %v, want %v", got, want)
	}

	store, err := oci.New(layout)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Delete(ctx, referrers[0]); err != nil {
		t.Fatal(err)
	}
	// another tool may remove the blob and leave the index.json entry
	if err := os.Remove(filepath.Join(layout, "blobs", "sha256", referrers[1].Digest.Encoded())); err != nil {
		t.Fatal(err)
	}
	want = []digest.Digest{referrers[2].Digest}
	if got := backup("application/d"); !slices.Equal(got, want) {
		t.Fatalf("replaced referrers after deleting two = %v, want %v", got, want)
	}
}

func Test_backup_writesMissingListAgain(t *testing.T) {
	repo := memory.New()
	subject := packTestManifest(t, repo, "application/example", nil)
	if err := repo.Tag(context.Background(), subject, "v1"); err != nil {
		t.Fatal(err)
	}
	sbom := packTestManifest(t, repo, "application/spdx+json", &subject)
	sources := []backupSource{{repository: "localhost:5000/a", tags: []string{"v1"}}}
	repos := map[string]oras.GraphTarget{"localhost:5000/a": repo}
	layout := backupTestRepositories(t, true, sources, repos)

	list, _, err := referrersIndex(cleanReferrers([]ocispec.Descriptor{sbom}), nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(layout, "blobs", "sha256", list.Digest.Encoded())); err != nil {
		t.Fatal(err)
	}
	backupTestRepositoriesTo(t, layout, true, sources, repos)
	stores, _ := restoreTestLayout(t, layout, false)
	assertReferrers(t, stores["localhost:6000/ns/a"], subject, sbom.Digest)
}

func Test_restore_warnsForReferrerThatOnlyOtherIndexesList(t *testing.T) {
	ctx := context.Background()
	before, after := memory.New(), memory.New()
	subject := packTestManifest(t, after, "application/example", nil)
	copyTestDescriptor(t, after, before, subject, "v1")
	if err := after.Tag(ctx, subject, "v1"); err != nil {
		t.Fatal(err)
	}
	packTestManifest(t, before, "application/spdx+json", &subject)
	sources := []backupSource{{repository: "localhost:5000/a", tags: []string{"v1"}}}

	tests := []struct {
		name  string
		index func(t *testing.T, store *oci.Store, signature ocispec.Descriptor)
	}{
		{"tagged index", func(t *testing.T, store *oci.Store, signature ocispec.Descriptor) {
			t.Helper()
			index := pushTestIndex(t, store, subject, signature)
			if err := store.Tag(ctx, index, "localhost:5000/a:index"); err != nil {
				t.Fatal(err)
			}
		}},
		{"list of a backup that was rolled back", func(t *testing.T, store *oci.Store, signature ocispec.Descriptor) {
			t.Helper()
			before, err := snapshotBackupTags(ctx, store)
			if err != nil {
				t.Fatal(err)
			}
			if err := putReferrerList(ctx, store, "localhost:5000/a", subject, []ocispec.Descriptor{signature}); err != nil {
				t.Fatal(err)
			}
			if err := restoreBackupSnapshot(ctx, store, before); err != nil {
				t.Fatal(err)
			}
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// the SBOM is deleted, and the backup is repeated
			layout := t.TempDir()
			for _, repo := range []*memory.Store{before, after} {
				backupTestRepositoriesTo(t, layout, true, sources, map[string]oras.GraphTarget{"localhost:5000/a": repo})
			}
			store, err := oci.New(layout)
			if err != nil {
				t.Fatal(err)
			}
			tt.index(t, store, packTestManifest(t, store, "application/vnd.example.sig", &subject))

			_, hook := restoreTestLayout(t, layout, false)
			if !logContains(hook, unnamedReferrersWarning) {
				t.Errorf("warnings = %v, want %q", hook.AllEntries(), unnamedReferrersWarning)
			}
		})
	}
}

func Test_backupRestore_clearsListOfReferrerWhenItsReferrersAreGone(t *testing.T) {
	before := memory.New()
	manifest := packTestManifest(t, before, "application/example", nil)
	sbom := packTestManifest(t, before, "application/spdx+json", &manifest)
	after := memory.New()
	copyTestDescriptor(t, before, after, sbom, "")
	packTestManifest(t, before, "application/vnd.example.sig", &sbom)
	for _, repo := range []*memory.Store{before, after} {
		if err := repo.Tag(context.Background(), manifest, "v1"); err != nil {
			t.Fatal(err)
		}
	}
	sources := []backupSource{{repository: "localhost:5000/a", tags: []string{"v1"}}}
	layout := backupTestRepositories(t, true, sources, map[string]oras.GraphTarget{"localhost:5000/a": before})
	backupTestRepositoriesTo(t, layout, true, sources, map[string]oras.GraphTarget{"localhost:5000/a": after})

	stores, _ := restoreTestLayout(t, layout, false)
	assertReferrers(t, stores["localhost:6000/ns/a"], manifest, sbom.Digest)
	assertReferrers(t, stores["localhost:6000/ns/a"], sbom)
}

func Test_backup_keepsTagsItMustNotClear(t *testing.T) {
	base := memory.New()
	manifest := packTestManifest(t, base, "application/example", nil)
	other := packTestManifest(t, base, "application/example.other", nil)
	index := pushTestIndex(t, base, other)
	listTag, err := referrersTag(manifest)
	if err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		name   string
		tagged ocispec.Descriptor
		tags   []string // tags of the second backup
	}{
		{name: "not an index", tagged: other, tags: []string{"v1"}},
		{name: "list named on the command line", tagged: index, tags: []string{listTag, "v1"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			repo := memory.New()
			copyTestDescriptor(t, base, repo, manifest, "v1")
			copyTestDescriptor(t, base, repo, tt.tagged, listTag)
			repos := map[string]oras.GraphTarget{"localhost:5000/a": repo}
			layout := backupTestRepositories(t, true, []backupSource{{repository: "localhost:5000/a", tags: []string{listTag}}}, repos)
			backupTestRepositoriesTo(t, layout, true, []backupSource{{repository: "localhost:5000/a", tags: tt.tags}}, repos)

			store, err := oci.NewFromFS(context.Background(), os.DirFS(layout))
			if err != nil {
				t.Fatal(err)
			}
			got, err := store.Resolve(context.Background(), "localhost:5000/a:"+listTag)
			if err != nil {
				t.Fatal(err)
			}
			if got.Digest != tt.tagged.Digest {
				t.Fatalf("%s = %s, want it kept at %s", listTag, got.Digest, tt.tagged.Digest)
			}
		})
	}
}

func Test_restore_emptyListOfManifestNotInLayoutIndex(t *testing.T) {
	ctx := context.Background()
	layout := t.TempDir()
	store, err := oci.New(layout)
	if err != nil {
		t.Fatal(err)
	}
	config, err := oras.PushBytes(ctx, store, ocispec.MediaTypeEmptyJSON, []byte(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(ocispec.Manifest{
		Versioned: specs.Versioned{SchemaVersion: 2},
		MediaType: ocispec.MediaTypeImageManifest,
		Config:    config,
	})
	if err != nil {
		t.Fatal(err)
	}
	manifest := ocispec.Descriptor{
		MediaType: ocispec.MediaTypeImageManifest,
		Digest:    digest.SHA512.FromBytes(raw),
		Size:      int64(len(raw)),
	}
	if err := store.Push(ctx, manifest, bytes.NewReader(raw)); err != nil {
		t.Fatal(err)
	}
	root := pushTestIndex(t, store, manifest)
	if err := store.Tag(ctx, root, "localhost:5000/a:v1"); err != nil {
		t.Fatal(err)
	}
	if err := putReferrerList(ctx, store, "localhost:5000/a", manifest, nil); err != nil {
		t.Fatal(err)
	}
	other := packTestManifest(t, store, "application/example.other", nil)
	if err := store.Tag(ctx, other, "localhost:5000/b:v1"); err != nil {
		t.Fatal(err)
	}

	// other tools list only the tagged manifests in index.json
	indexPath := filepath.Join(layout, ocispec.ImageIndexFile)
	raw, err = os.ReadFile(indexPath)
	if err != nil {
		t.Fatal(err)
	}
	var index ocispec.Index
	if err := json.Unmarshal(raw, &index); err != nil {
		t.Fatal(err)
	}
	index.Manifests = slices.DeleteFunc(index.Manifests, func(desc ocispec.Descriptor) bool {
		return desc.Digest == manifest.Digest
	})
	if raw, err = json.Marshal(index); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(indexPath, raw, 0o600); err != nil {
		t.Fatal(err)
	}

	stores, _ := restoreTestLayout(t, layout, false)
	assertReferrers(t, stores["localhost:6000/ns/a"], manifest)

	// b can be restored even if the layout does not hold a's manifest
	if err := os.Remove(filepath.Join(layout, "blobs", "sha512", manifest.Digest.Encoded())); err != nil {
		t.Fatal(err)
	}
	stores, err = restoreTestLayoutErr(t, layout, "localhost:6000/ns", false, []string{"localhost:5000/b"})
	if err != nil {
		t.Fatal(err)
	}
	assertReferrers(t, stores["localhost:6000/ns/b"], other)
}

func Test_restore_referrerListsAreNotTags(t *testing.T) {
	base := memory.New()
	manifest := packTestManifest(t, base, "application/example", nil)
	repo := memory.New()
	copyTestDescriptor(t, base, repo, manifest, "v1")
	signature := packTestManifest(t, repo, "application/vnd.example.sig", &manifest)
	layout := backupTestRepositories(t, true, []backupSource{
		{repository: "localhost:5000/a", tags: []string{"v1"}},
	}, map[string]oras.GraphTarget{"localhost:5000/a": repo})

	listTag, err := referrersTag(manifest)
	if err != nil {
		t.Fatal(err)
	}
	src, err := oci.NewFromFS(context.Background(), os.DirFS(layout))
	if err != nil {
		t.Fatal(err)
	}
	refs, tags, _, _, err := resolveRestoreRefs(context.Background(), src)
	if err != nil {
		t.Fatal(err)
	}
	if len(tags) != 1 || tags[0] != "v1" || len(refs) != 1 {
		t.Fatalf("resolved tags = %v refs = %v, want only v1", tags, refs)
	}

	_, err = restoreTestLayoutErr(t, layout, "localhost:6000/ns", false, []string{"localhost:5000/a:" + listTag})
	if err == nil || !strings.Contains(err.Error(), "match nothing") {
		t.Fatalf("include of a referrer list: error = %v, want a pattern that matches nothing", err)
	}

	// the referrers are restored, but the list is not pushed as a tag
	stores, _ := restoreTestLayout(t, layout, false)
	restored := stores["localhost:6000/ns/a"]
	assertReferrers(t, restored, manifest, signature.Digest)
	if _, err := restored.Resolve(context.Background(), listTag); err == nil {
		t.Fatal("referrer list was pushed as a tag")
	}
}

func Test_backup_listUsesReferrersFoundWhileCopying(t *testing.T) {
	ctx := context.Background()
	base := memory.New()
	manifest := packTestManifest(t, base, "application/example", nil)
	if err := base.Tag(ctx, manifest, "v1"); err != nil {
		t.Fatal(err)
	}
	signature := packTestManifest(t, base, "application/vnd.example.sig", &manifest)
	extra := packTestManifest(t, base, "application/vnd.example.late", &manifest)
	src := &lateReferrer{Store: base, subject: manifest.Digest, extra: extra}
	layout := backupTestRepositories(t, true, []backupSource{
		{repository: "localhost:5000/a", tags: []string{"v1"}},
	}, map[string]oras.GraphTarget{"localhost:5000/a": src})

	listTag, err := referrersTag(manifest)
	if err != nil {
		t.Fatal(err)
	}
	listed := referrerListManifests(t, layout, "localhost:5000/a:"+listTag)
	if len(listed) != 1 || listed[0].Digest != signature.Digest {
		t.Fatalf("referrer list = %#v, want only the referrer found while copying", listed)
	}
	if src.calls != 1 {
		t.Fatalf("referrers queried %d times, want 1", src.calls)
	}
}

func Test_backup_listKeepsReferrersDeletedBeforeTheNextQuery(t *testing.T) {
	base := memory.New()
	child := packTestManifest(t, base, "application/example", nil)
	index := pushTestIndex(t, base, child)
	repo := memory.New()
	copyTestDescriptor(t, base, repo, index, "v1")
	first := packTestManifest(t, repo, "application/vnd.example.one", &child)
	second := packTestManifest(t, repo, "application/vnd.example.two", &child)
	src := &shrinkingReferrer{Store: repo, subject: child.Digest, drop: second}
	layout := backupTestRepositories(t, true, []backupSource{
		{repository: "localhost:5000/a", tags: []string{"v1"}},
	}, map[string]oras.GraphTarget{"localhost:5000/a": src})

	childTag, err := referrersTag(child)
	if err != nil {
		t.Fatal(err)
	}
	listed := referrerListManifests(t, layout, "localhost:5000/a:"+childTag)
	if len(listed) != 2 {
		t.Fatalf("referrer list = %#v, want both referrers from the first query", listed)
	}
	stores, _ := restoreTestLayout(t, layout, false)
	assertReferrers(t, stores["localhost:6000/ns/a"], child, first.Digest, second.Digest)
	if src.calls != 1 {
		t.Fatalf("referrers queried %d times, want 1", src.calls)
	}
}

func Test_backupRestore_sha512Subject(t *testing.T) {
	ctx := context.Background()
	repo := memory.New()
	configRaw := []byte(`{}`)
	configDesc := ocispec.Descriptor{
		MediaType: ocispec.MediaTypeImageConfig,
		Digest:    digest.SHA512.FromBytes(configRaw),
		Size:      int64(len(configRaw)),
	}
	if err := repo.Push(ctx, configDesc, bytes.NewReader(configRaw)); err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(ocispec.Manifest{
		Versioned: specs.Versioned{SchemaVersion: 2},
		MediaType: ocispec.MediaTypeImageManifest,
		Config:    configDesc,
	})
	if err != nil {
		t.Fatal(err)
	}
	manifest := ocispec.Descriptor{
		MediaType: ocispec.MediaTypeImageManifest,
		Digest:    digest.SHA512.FromBytes(raw),
		Size:      int64(len(raw)),
	}
	if err := repo.Push(ctx, manifest, bytes.NewReader(raw)); err != nil {
		t.Fatal(err)
	}
	if err := repo.Tag(ctx, manifest, "v1"); err != nil {
		t.Fatal(err)
	}
	signature := packTestManifest(t, repo, "application/vnd.example.sig", &manifest)
	layout := backupTestRepositories(t, true, []backupSource{
		{repository: "localhost:5000/a", tags: []string{"v1"}},
	}, map[string]oras.GraphTarget{"localhost:5000/a": repo})

	listTag, err := referrersTag(manifest)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := digest.Parse("sha512:" + strings.TrimPrefix(listTag, "sha512-")); err == nil {
		t.Fatal("sha512 referrers tag parsed as a complete digest")
	}
	if !containsString(layoutRefNames(t, layout), "localhost:5000/a:"+listTag) {
		t.Fatal("missing referrer list for the sha512 subject")
	}
	stores, _ := restoreTestLayout(t, layout, false)
	assertReferrers(t, stores["localhost:6000/ns/a"], manifest, signature.Digest)
	if _, err := stores["localhost:6000/ns/a"].Resolve(ctx, listTag); err == nil {
		t.Fatal("referrer list was pushed as a tag")
	}
}

func Test_backup_skipsReferrerTagsWhenListing(t *testing.T) {
	ctx := context.Background()
	repo := memory.New()
	manifest := packTestManifest(t, repo, "application/example", nil)
	if err := repo.Tag(ctx, manifest, "v1"); err != nil {
		t.Fatal(err)
	}
	signature := packTestManifest(t, repo, "application/vnd.example.sig", &manifest)
	listTag, err := referrersTag(manifest)
	if err != nil {
		t.Fatal(err)
	}
	listDesc, raw, err := referrersIndex(cleanReferrers([]ocispec.Descriptor{signature}), nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := repo.Push(ctx, listDesc, bytes.NewReader(raw)); err != nil {
		t.Fatal(err)
	}
	if err := repo.Tag(ctx, listDesc, listTag); err != nil {
		t.Fatal(err)
	}
	src := listingStore{Store: repo, tags: []string{"v1", listTag}}

	withReferrers := backupListedTags(t, true, src)
	if pulled := countCalls(withReferrers.recorder, "OnArtifactPulled"); pulled != 1 {
		t.Fatalf("backed up %d tag(s) with --include-referrers, want 1", pulled)
	}
	listed := referrerListManifests(t, withReferrers.layout, "localhost:5000/a:"+listTag)
	if len(listed) != 1 || listed[0].Digest != signature.Digest {
		t.Fatalf("referrer list = %#v, want the signature", listed)
	}

	without := backupListedTags(t, false, src)
	if pulled := countCalls(without.recorder, "OnArtifactPulled"); pulled != 2 {
		t.Fatalf("backed up %d tag(s) without --include-referrers, want 2", pulled)
	}
	if !logContains(withReferrers.hook, "skipping referrers tag "+listTag) {
		t.Fatalf("logs = %v, want a debug line for the skipped referrers tag", withReferrers.hook.AllEntries())
	}
}

func Test_backup_keepsBuildTagWhenListingReferrers(t *testing.T) {
	ctx := context.Background()
	repo := memory.New()
	manifest := packTestManifest(t, repo, "application/example", nil)
	if err := repo.Tag(ctx, manifest, "v1"); err != nil {
		t.Fatal(err)
	}
	buildTag := "build-" + digest.FromString("build").Encoded()
	if err := repo.Tag(ctx, manifest, buildTag); err != nil {
		t.Fatal(err)
	}
	src := listingStore{Store: repo, tags: []string{"v1", buildTag}}
	got := backupListedTags(t, true, src)
	if pulled := countCalls(got.recorder, "OnArtifactPulled"); pulled != 2 {
		t.Fatalf("backed up %d tag(s), want v1 and %s", pulled, buildTag)
	}
	if !containsString(layoutRefNames(t, got.layout), "localhost:5000/a:"+buildTag) {
		t.Fatal("build tag was not backed up")
	}
	if logContains(got.hook, buildTag) {
		t.Fatalf("logs = %v, want no skip line for %s", got.hook.AllEntries(), buildTag)
	}
}

func Test_restore_keepsIndexTagThatOnlyLooksLikeAReferrerList(t *testing.T) {
	ctx := context.Background()
	repo := memory.New()
	manifest := packTestManifest(t, repo, "application/example", nil)
	if err := repo.Tag(ctx, manifest, "v1"); err != nil {
		t.Fatal(err)
	}
	index := pushTestIndex(t, repo, manifest)
	// 64 hex characters, and not the digest of any manifest in the backup.
	lookalike := "sha256-" + digest.FromString("not-a-subject").Encoded()
	if err := repo.Tag(ctx, index, lookalike); err != nil {
		t.Fatal(err)
	}
	layout := backupTestRepositories(t, false, []backupSource{
		{repository: "localhost:5000/a", tags: []string{"v1", lookalike}},
	}, map[string]oras.GraphTarget{"localhost:5000/a": repo})

	stores, _ := restoreTestLayout(t, layout, false)
	got, err := stores["localhost:6000/ns/a"].Resolve(ctx, lookalike)
	if err != nil {
		t.Fatalf("lookalike tag was not restored: %v", err)
	}
	if got.Digest != index.Digest {
		t.Fatalf("restored %s as %s, want %s", lookalike, got.Digest, index.Digest)
	}
}

func Test_restore_skipsReferrersWhenTheBackupHasNoLists(t *testing.T) {
	ctx := context.Background()
	repo := memory.New()
	manifest := packTestManifest(t, repo, "application/example", nil)
	if err := repo.Tag(ctx, manifest, "v1"); err != nil {
		t.Fatal(err)
	}
	signature := packTestManifest(t, repo, "application/vnd.example.sig", &manifest)
	layout := t.TempDir()
	dst, err := oci.New(layout)
	if err != nil {
		t.Fatal(err)
	}
	opts := oras.ExtendedCopyGraphOptions{
		FindPredecessors: func(ctx context.Context, src content.ReadOnlyGraphStorage, desc ocispec.Descriptor) ([]ocispec.Descriptor, error) {
			return registry.Referrers(ctx, src, desc, "")
		},
	}
	// A backup from an earlier version copies the referrers and does not write lists.
	if err := recursiveCopy(ctx, repo, dst, "localhost:5000/old:v1", manifest, opts); err != nil {
		t.Fatal(err)
	}

	stores, hook := restoreTestLayout(t, layout, false)
	if !warningsContain(hook) {
		t.Fatalf("warnings = %v, want the skipped-referrers warning", hook.AllEntries())
	}
	assertReferrers(t, stores["localhost:6000/ns/old"], manifest)
	if _, err := stores["localhost:6000/ns/old"].Resolve(ctx, "v1"); err != nil {
		t.Fatalf("tag v1 was not restored: %v", err)
	}
	if got := referrerDigests(t, stores["localhost:6000/ns/old"], manifest); len(got) != 0 {
		t.Fatalf("restored referrers = %v, want none (skipped %s)", got, signature.Digest)
	}
}

func Test_restore_warnsForTheRepositoryThatHasNoList(t *testing.T) {
	ctx := context.Background()
	oldRepo := memory.New()
	oldManifest := packTestManifest(t, oldRepo, "application/example", nil)
	if err := oldRepo.Tag(ctx, oldManifest, "v1"); err != nil {
		t.Fatal(err)
	}
	oldSignature := packTestManifest(t, oldRepo, "application/vnd.example.sig", &oldManifest)

	newRepo := memory.New()
	newManifest := packTestManifest(t, newRepo, "application/example.other", nil)
	if err := newRepo.Tag(ctx, newManifest, "v1"); err != nil {
		t.Fatal(err)
	}
	newSignature := packTestManifest(t, newRepo, "application/vnd.example.sig", &newManifest)

	layout := t.TempDir()
	dst, err := oci.New(layout)
	if err != nil {
		t.Fatal(err)
	}
	// An earlier version copied oldRepo's referrers and wrote no list.
	opts := oras.ExtendedCopyGraphOptions{
		FindPredecessors: func(ctx context.Context, src content.ReadOnlyGraphStorage, desc ocispec.Descriptor) ([]ocispec.Descriptor, error) {
			return registry.Referrers(ctx, src, desc, "")
		},
	}
	if err := recursiveCopy(ctx, oldRepo, dst, "localhost:5000/old:v1", oldManifest, opts); err != nil {
		t.Fatal(err)
	}
	recorder := &displaytest.CallRecorder{}
	logger, _ := logtest.NewLogger(slog.LevelInfo)
	err = doBackup(ctx, &backupOptions{
		output:           layout,
		outputFormat:     outputFormatDir,
		includeReferrers: true,
		sources:          []backupSource{{repository: "localhost:5000/new", tags: []string{"v1"}}},
	}, logger, func(repo string) (oras.ReadOnlyGraphTarget, error) {
		if repo != "localhost:5000/new" {
			t.Fatalf("unexpected repository %s", repo)
		}
		return newRepo, nil
	}, dst, layout, time.Now(), &displaytest.RecordingBackupStatusHandler{Recorder: recorder}, &displaytest.RecordingBackupMetadataHandler{Recorder: recorder})
	if err != nil {
		t.Fatal(err)
	}

	stores, hook := restoreTestLayout(t, layout, false)
	var warnedOld, warnedNew bool
	for _, entry := range hook.AllEntries() {
		if !strings.Contains(entry.Message, skippedReferrersWarning) {
			continue
		}
		if strings.Contains(entry.Message, "localhost:5000/old:v1") {
			warnedOld = true
		}
		if strings.Contains(entry.Message, "localhost:5000/new:v1") {
			warnedNew = true
		}
	}
	if !warnedOld || warnedNew {
		t.Fatalf("warnings = %v, want a warning for old only", hook.AllEntries())
	}
	assertReferrers(t, stores["localhost:6000/ns/old"], oldManifest)
	if got := referrerDigests(t, stores["localhost:6000/ns/old"], oldManifest); len(got) != 0 {
		t.Fatalf("restored referrers of old = %v, want none (skipped %s)", got, oldSignature.Digest)
	}
	assertReferrers(t, stores["localhost:6000/ns/new"], newManifest, newSignature.Digest)
}

func Test_restore_warnsForReferrersAClearedListNeverNamed(t *testing.T) {
	ctx := context.Background()
	oldRepo, before, after := memory.New(), memory.New(), memory.New()
	manifest := packTestManifest(t, oldRepo, "application/example", nil)
	copyTestDescriptor(t, oldRepo, before, manifest, "v1")
	copyTestDescriptor(t, oldRepo, after, manifest, "v1")
	packTestManifest(t, oldRepo, "application/vnd.example.sig", &manifest)
	packTestManifest(t, before, "application/spdx+json", &manifest)

	layout := t.TempDir()
	dst, err := oci.New(layout)
	if err != nil {
		t.Fatal(err)
	}
	// An earlier version copied oldRepo's referrers and wrote no list.
	opts := oras.ExtendedCopyGraphOptions{
		FindPredecessors: func(ctx context.Context, src content.ReadOnlyGraphStorage, desc ocispec.Descriptor) ([]ocispec.Descriptor, error) {
			return registry.Referrers(ctx, src, desc, "")
		},
	}
	if err := recursiveCopy(ctx, oldRepo, dst, "localhost:5000/old:v1", manifest, opts); err != nil {
		t.Fatal(err)
	}
	sources := []backupSource{{repository: "localhost:5000/new", tags: []string{"v1"}}}
	for _, repo := range []*memory.Store{before, after} {
		backupTestRepositoriesTo(t, layout, true, sources, map[string]oras.GraphTarget{"localhost:5000/new": repo})
	}

	_, hook := restoreTestLayout(t, layout, false)
	if !logContains(hook, "skipping referrers of localhost:5000/old:v1") {
		t.Fatalf("warnings = %v, want a warning for old", hook.AllEntries())
	}
}

func Test_restore_excludeReferrersIgnoresLists(t *testing.T) {
	base := memory.New()
	manifest := packTestManifest(t, base, "application/example", nil)
	repo := memory.New()
	copyTestDescriptor(t, base, repo, manifest, "v1")
	packTestManifest(t, repo, "application/vnd.example.sig", &manifest)
	layout := backupTestRepositories(t, true, []backupSource{
		{repository: "localhost:5000/a", tags: []string{"v1"}},
	}, map[string]oras.GraphTarget{"localhost:5000/a": repo})

	stores, hook := restoreTestLayout(t, layout, true)
	if warningsContain(hook) {
		t.Fatalf("warnings = %v, want none", hook.AllEntries())
	}
	assertReferrers(t, stores["localhost:6000/ns/a"], manifest)
}

func Test_restore_readsReferrerTagsBackedUpWithoutIncludeReferrers(t *testing.T) {
	ctx := context.Background()
	repo := memory.New()
	manifest := packTestManifest(t, repo, "application/example", nil)
	if err := repo.Tag(ctx, manifest, "v1"); err != nil {
		t.Fatal(err)
	}
	signature := packTestManifest(t, repo, "application/vnd.example.sig", &manifest)
	listDesc, raw, err := referrersIndex(cleanReferrers([]ocispec.Descriptor{signature}), nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := repo.Push(ctx, listDesc, bytes.NewReader(raw)); err != nil {
		t.Fatal(err)
	}
	listTag, err := referrersTag(manifest)
	if err != nil {
		t.Fatal(err)
	}
	if err := repo.Tag(ctx, listDesc, listTag); err != nil {
		t.Fatal(err)
	}

	layout := backupTestRepositories(t, false, []backupSource{
		{repository: "localhost:5000/a", tags: []string{"v1", listTag}},
	}, map[string]oras.GraphTarget{"localhost:5000/a": repo})
	stores, hook := restoreTestLayout(t, layout, false)
	if warningsContain(hook) {
		t.Fatalf("warnings = %v, want none", hook.AllEntries())
	}
	assertReferrers(t, stores["localhost:6000/ns/a"], manifest, signature.Digest)
	if _, err := stores["localhost:6000/ns/a"].Resolve(ctx, listTag); err == nil {
		t.Fatal("referrer list was pushed as a tag")
	}
}

// lateReferrer reports extra as a referrer of subject after the first lookup,
// as if it had been pushed while the backup was still running.
type lateReferrer struct {
	*memory.Store
	subject digest.Digest
	extra   ocispec.Descriptor
	calls   int
}

func (s *lateReferrer) Predecessors(ctx context.Context, node ocispec.Descriptor) ([]ocispec.Descriptor, error) {
	refs, err := s.Store.Predecessors(ctx, node)
	if err != nil || node.Digest != s.subject {
		return refs, err
	}
	s.calls++
	if s.calls == 1 {
		return withoutDigests(refs, []ocispec.Descriptor{s.extra}), nil
	}
	return refs, nil
}

// shrinkingReferrer drops drop from subject's referrers after the first lookup,
// as if it had been deleted before the copy asked again.
type shrinkingReferrer struct {
	*memory.Store
	subject digest.Digest
	drop    ocispec.Descriptor
	calls   int
}

func (s *shrinkingReferrer) Predecessors(ctx context.Context, node ocispec.Descriptor) ([]ocispec.Descriptor, error) {
	refs, err := s.Store.Predecessors(ctx, node)
	if err != nil || node.Digest != s.subject {
		return refs, err
	}
	s.calls++
	if s.calls == 1 {
		return refs, nil
	}
	return withoutDigests(refs, []ocispec.Descriptor{s.drop}), nil
}

// listingStore lists tags, which memory.Store does not.
type listingStore struct {
	*memory.Store
	tags []string
}

func (s listingStore) Tags(_ context.Context, _ string, fn func([]string) error) error {
	return fn(s.tags)
}

type listedBackup struct {
	layout   string
	recorder *displaytest.CallRecorder
	hook     *logtest.Hook
}

func backupListedTags(t *testing.T, includeReferrers bool, src oras.GraphTarget) listedBackup {
	t.Helper()
	layout := t.TempDir()
	dst, err := oci.New(layout)
	if err != nil {
		t.Fatal(err)
	}
	recorder := &displaytest.CallRecorder{}
	logger, hook := logtest.NewLogger(slog.LevelDebug)
	err = doBackup(context.Background(), &backupOptions{
		output:           layout,
		outputFormat:     outputFormatDir,
		includeReferrers: includeReferrers,
		sources:          []backupSource{{repository: "localhost:5000/a"}},
	}, logger, func(repo string) (oras.ReadOnlyGraphTarget, error) {
		if repo != "localhost:5000/a" {
			t.Fatalf("unexpected repository %s", repo)
		}
		return src, nil
	}, dst, layout, time.Now(), &displaytest.RecordingBackupStatusHandler{Recorder: recorder}, &displaytest.RecordingBackupMetadataHandler{Recorder: recorder})
	if err != nil {
		t.Fatal(err)
	}
	return listedBackup{layout: layout, recorder: recorder, hook: hook}
}

func logContains(hook *logtest.Hook, text string) bool {
	for _, entry := range hook.AllEntries() {
		if strings.Contains(entry.Message, text) {
			return true
		}
	}
	return false
}

func countCalls(recorder *displaytest.CallRecorder, name string) int {
	n := 0
	for _, call := range recorder.Snapshot() {
		if call == name {
			n++
		}
	}
	return n
}

func backupTestRepositories(t *testing.T, includeReferrers bool, sources []backupSource, repos map[string]oras.GraphTarget) string {
	t.Helper()
	layout, _ := backupTestRepositoriesWithCounts(t, includeReferrers, sources, repos)
	return layout
}

// backupTestRepositoriesWithCounts backs up repos and also returns the
// referrer counts reported for each backed up reference.
func backupTestRepositoriesWithCounts(t *testing.T, includeReferrers bool, sources []backupSource, repos map[string]oras.GraphTarget) (string, map[string][]int) {
	t.Helper()
	layout := t.TempDir()
	return layout, backupTestRepositoriesTo(t, layout, includeReferrers, sources, repos)
}

// backupTestRepositoriesTo backs up repos into layout, which may already hold
// a backup, and returns the referrer counts.
func backupTestRepositoriesTo(t *testing.T, layout string, includeReferrers bool, sources []backupSource, repos map[string]oras.GraphTarget) map[string][]int {
	t.Helper()
	dst, err := oci.New(layout)
	if err != nil {
		t.Fatal(err)
	}
	opts := &backupOptions{
		output:           layout,
		outputFormat:     outputFormatDir,
		includeReferrers: includeReferrers,
		sources:          sources,
	}
	recorder := &displaytest.CallRecorder{}
	logger, _ := logtest.NewLogger(slog.LevelInfo)
	metadataHandler := &countingBackupHandler{RecordingBackupMetadataHandler: displaytest.RecordingBackupMetadataHandler{Recorder: recorder}, counts: make(map[string][]int)}
	err = doBackup(context.Background(), opts, logger, func(repo string) (oras.ReadOnlyGraphTarget, error) {
		src, ok := repos[repo]
		if !ok {
			t.Fatalf("unexpected repository %s", repo)
		}
		return src, nil
	}, dst, layout, time.Now(), &displaytest.RecordingBackupStatusHandler{Recorder: recorder}, metadataHandler)
	if err != nil {
		t.Fatal(err)
	}
	return metadataHandler.counts
}

// countingBackupHandler records every referrer count reported for each pulled
// reference, so that a reference reported more than once is detected.
type countingBackupHandler struct {
	displaytest.RecordingBackupMetadataHandler
	counts map[string][]int
}

func (h *countingBackupHandler) OnArtifactPulled(ref string, referrerCount, _ int, _ int64) error {
	h.counts[ref] = append(h.counts[ref], referrerCount)
	return h.RecordingBackupMetadataHandler.OnArtifactPulled(ref, referrerCount, 0, 0)
}

// countingRestoreHandler records every referrer count reported for each pushed
// source reference, so that a reference reported more than once is detected.
type countingRestoreHandler struct {
	displaytest.RecordingRestoreMetadataHandler
	counts map[string][]int
}

func (h *countingRestoreHandler) OnArtifactPushed(srcRef, dstRef string, referrerCount int) error {
	h.counts[srcRef] = append(h.counts[srcRef], referrerCount)
	return h.RecordingRestoreMetadataHandler.OnArtifactPushed(srcRef, dstRef, referrerCount)
}

func restoreTestLayout(t *testing.T, layout string, exclude bool) (map[string]*memory.Store, *logtest.Hook) {
	t.Helper()
	stores, hook, err := restoreTestLayoutResult(t, layout, "localhost:6000/ns", exclude, nil)
	if err != nil {
		t.Fatal(err)
	}
	return stores, hook
}

func restoreTestLayoutErr(t *testing.T, layout, target string, exclude bool, includes []string) (map[string]*memory.Store, error) {
	t.Helper()
	stores, _, err := restoreTestLayoutResult(t, layout, target, exclude, includes)
	return stores, err
}

func restoreTestLayoutResult(t *testing.T, layout, target string, exclude bool, includes []string) (map[string]*memory.Store, *logtest.Hook, error) {
	t.Helper()
	stores, hook, _, err := restoreTestLayoutWithCounts(t, layout, target, exclude, includes)
	return stores, hook, err
}

// restoreTestLayoutWithCounts restores layout and also returns the referrer
// counts reported for each restored source reference.
func restoreTestLayoutWithCounts(t *testing.T, layout, target string, exclude bool, includes []string) (map[string]*memory.Store, *logtest.Hook, map[string][]int, error) {
	t.Helper()
	opts := &restoreOptions{input: layout, target: target, excludeReferrers: exclude}
	if len(includes) > 0 {
		patterns, err := parseIncludePatterns(includes)
		if err != nil {
			return nil, nil, nil, err
		}
		opts.includePatterns = patterns
	}
	logger, hook := logtest.NewLogger(slog.LevelInfo)
	newTarget, stores := newRestoreTestTargets()
	recorder := &displaytest.CallRecorder{}
	metadataHandler := &countingRestoreHandler{RecordingRestoreMetadataHandler: displaytest.RecordingRestoreMetadataHandler{Recorder: recorder}, counts: make(map[string][]int)}
	err := doRestore(context.Background(), opts, logger, newTarget, time.Now(), &displaytest.RecordingRestoreStatusHandler{Recorder: recorder}, metadataHandler)
	return stores, hook, metadataHandler.counts, err
}

func packTestManifest(t *testing.T, store oras.Target, artifactType string, subject *ocispec.Descriptor) ocispec.Descriptor {
	t.Helper()
	desc, err := oras.PackManifest(context.Background(), store, oras.PackManifestVersion1_1, artifactType, oras.PackManifestOptions{Subject: subject})
	if err != nil {
		t.Fatal(err)
	}
	return desc
}

func copyTestDescriptor(t *testing.T, src oras.ReadOnlyGraphTarget, dst oras.Target, desc ocispec.Descriptor, tag string) {
	t.Helper()
	if err := oras.CopyGraph(context.Background(), src, dst, desc, oras.DefaultCopyGraphOptions); err != nil {
		t.Fatal(err)
	}
	if tag == "" {
		return
	}
	if err := dst.Tag(context.Background(), desc, tag); err != nil {
		t.Fatal(err)
	}
}

func pushTestIndex(t *testing.T, store oras.Target, manifests ...ocispec.Descriptor) ocispec.Descriptor {
	t.Helper()
	raw, err := json.Marshal(ocispec.Index{
		Versioned: specs.Versioned{SchemaVersion: 2},
		MediaType: ocispec.MediaTypeImageIndex,
		Manifests: manifests,
	})
	if err != nil {
		t.Fatal(err)
	}
	desc, err := oras.PushBytes(context.Background(), store, ocispec.MediaTypeImageIndex, raw)
	if err != nil {
		t.Fatal(err)
	}
	return desc
}

func layoutRefNames(t *testing.T, layout string) []string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(layout, "index.json"))
	if err != nil {
		t.Fatal(err)
	}
	var index ocispec.Index
	if err := json.Unmarshal(raw, &index); err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, manifest := range index.Manifests {
		if name := manifest.Annotations[ocispec.AnnotationRefName]; name != "" {
			names = append(names, name)
		}
	}
	return names
}

func referrerListManifests(t *testing.T, layout, ref string) []ocispec.Descriptor {
	t.Helper()
	store, err := oci.NewFromFS(context.Background(), os.DirFS(layout))
	if err != nil {
		t.Fatal(err)
	}
	desc, err := store.Resolve(context.Background(), ref)
	if err != nil {
		t.Fatal(err)
	}
	manifests, err := indexManifests(context.Background(), store, desc)
	if err != nil {
		t.Fatal(err)
	}
	return manifests
}

func assertReferrers(t *testing.T, store oras.ReadOnlyGraphTarget, subject ocispec.Descriptor, want ...digest.Digest) {
	t.Helper()
	if store == nil {
		t.Fatal("repository was not restored")
	}
	got := referrerDigests(t, store, subject)
	if len(got) != len(want) {
		t.Fatalf("referrers = %v, want %v", got, want)
	}
	for _, digest := range want {
		if _, ok := got[digest]; !ok {
			t.Fatalf("referrers = %v, missing %s", got, digest)
		}
	}
}

func referrerDigests(t *testing.T, store oras.ReadOnlyGraphTarget, subject ocispec.Descriptor) map[digest.Digest]struct{} {
	t.Helper()
	refs, err := registry.Referrers(context.Background(), store, subject, "")
	if err != nil {
		t.Fatal(err)
	}
	got := make(map[digest.Digest]struct{}, len(refs))
	for _, ref := range refs {
		got[ref.Digest] = struct{}{}
	}
	return got
}

func warningsContain(hook *logtest.Hook) bool {
	for _, entry := range hook.AllEntries() {
		if strings.Contains(entry.Message, skippedReferrersWarning) {
			return true
		}
	}
	return false
}

func containsString(values []string, want string) bool {
	for _, value := range values {
		if value == want {
			return true
		}
	}
	return false
}

func tarBackupDir(t *testing.T, dir string) string {
	t.Helper()
	archivePath := filepath.Join(t.TempDir(), "backup.tar")
	tarFile, err := os.Create(archivePath)
	if err != nil {
		t.Fatal(err)
	}
	if err := orasio.TarDirectory(tarFile, dir); err != nil {
		_ = tarFile.Close()
		t.Fatal(err)
	}
	if err := tarFile.Close(); err != nil {
		t.Fatal(err)
	}
	return archivePath
}

func runDiscoverJSONWithStderr(t *testing.T, layoutPath, ref string, extraArgs ...string) (model.Node, string) {
	t.Helper()
	cmd := discoverCmd()
	cmd.SetContext(context.Background())
	var out, stderr bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetErr(&stderr)
	args := append([]string{"--format", "json", "--oci-layout-path", layoutPath}, extraArgs...)
	args = append(args, ref)
	cmd.SetArgs(args)
	if err := cmd.Execute(); err != nil {
		t.Fatalf("discover %q in %q failed: %v", ref, layoutPath, err)
	}
	var root model.Node
	if err := json.Unmarshal(out.Bytes(), &root); err != nil {
		t.Fatalf("failed to decode discover JSON %q: %v", out.String(), err)
	}
	return root, stderr.String()
}

func runDiscoverJSON(t *testing.T, layoutPath, ref string, extraArgs ...string) model.Node {
	t.Helper()
	root, _ := runDiscoverJSONWithStderr(t, layoutPath, ref, extraArgs...)
	return root
}

func collectDiscoverDigests(node *model.Node, out map[digest.Digest]struct{}) {
	for _, child := range node.Referrers {
		out[child.Digest] = struct{}{}
		collectDiscoverDigests(child, out)
	}
}

func assertDiscoverDigests(t *testing.T, node model.Node, want ...digest.Digest) {
	t.Helper()
	got := make(map[digest.Digest]struct{})
	collectDiscoverDigests(&node, got)
	if len(got) != len(want) {
		t.Fatalf("discovered referrers = %v, want %v", got, want)
	}
	for _, dgst := range want {
		if _, ok := got[dgst]; !ok {
			t.Fatalf("discovered referrers = %v, missing %s", got, dgst)
		}
	}
}

func runCopyFromOCILayoutPathWithStderr(t *testing.T, layoutPath, ref, dstRef string, extraArgs ...string) (*oci.Store, string) {
	t.Helper()
	dstPath := filepath.Join(t.TempDir(), "dst")
	cmd := copyCmd()
	cmd.SetContext(context.Background())
	cmd.SetOut(io.Discard)
	var stderr bytes.Buffer
	cmd.SetErr(&stderr)
	args := append([]string{"--from-oci-layout-path", layoutPath, "--to-oci-layout"}, extraArgs...)
	args = append(args, ref, dstPath+dstRef)
	cmd.SetArgs(args)
	if err := cmd.Execute(); err != nil {
		t.Fatalf("cp %q from %q failed: %v", ref, layoutPath, err)
	}
	store, err := oci.New(dstPath)
	if err != nil {
		t.Fatal(err)
	}
	return store, stderr.String()
}

func runCopyFromOCILayoutPath(t *testing.T, layoutPath, ref, dstRef string, extraArgs ...string) *oci.Store {
	t.Helper()
	store, _ := runCopyFromOCILayoutPathWithStderr(t, layoutPath, ref, dstRef, extraArgs...)
	return store
}

func runAttachOCILayoutPath(t *testing.T, layoutPath, ref, artifactType, filePath string) ocispec.Descriptor {
	t.Helper()
	cmd := attachCmd()
	cmd.SetContext(context.Background())
	var out bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetErr(io.Discard)
	cmd.SetArgs([]string{
		"--format", "json",
		"--oci-layout-path", layoutPath,
		"--disable-path-validation",
		"--artifact-type", artifactType,
		ref, filePath,
	})
	if err := cmd.Execute(); err != nil {
		t.Fatalf("attach to %q in %q failed: %v", ref, layoutPath, err)
	}
	var desc ocispec.Descriptor
	if err := json.Unmarshal(out.Bytes(), &desc); err != nil {
		t.Fatalf("failed to decode attach JSON %q: %v", out.String(), err)
	}
	return desc
}

func Test_backup_discoverAndCopyScopeReferrersByRepository(t *testing.T) {
	const (
		sbomType = "application/spdx+json"
		sigType  = "application/vnd.example.sig"
		refA     = "localhost:5000/source/a:v1"
		refB     = "localhost:5000/source/b:v1"
	)
	base := memory.New()
	manifest := packTestManifest(t, base, "application/example", nil)
	repoA, repoB := memory.New(), memory.New()
	copyTestDescriptor(t, base, repoA, manifest, "v1")
	copyTestDescriptor(t, base, repoB, manifest, "v1")
	sbom := packTestManifest(t, repoA, sbomType, &manifest)
	sig := packTestManifest(t, repoA, sigType, &manifest)
	sbomSig := packTestManifest(t, repoA, sigType, &sbom)

	backupDir := backupTestRepositories(t, true, []backupSource{
		{repository: "localhost:5000/source/a", tags: []string{"v1"}},
		{repository: "localhost:5000/source/b", tags: []string{"v1"}},
	}, map[string]oras.GraphTarget{
		"localhost:5000/source/a": repoA,
		"localhost:5000/source/b": repoB,
	})
	backupTar := tarBackupDir(t, backupDir)

	for _, tc := range []struct {
		name string
		path string
	}{
		{name: "directory", path: backupDir},
		{name: "tar", path: backupTar},
	} {
		t.Run(tc.name, func(t *testing.T) {
			nodeB, stderrB := runDiscoverJSONWithStderr(t, tc.path, refB)
			assertDiscoverDigests(t, nodeB)
			if strings.Contains(stderrB, unnamedReferrersWarning) {
				t.Fatalf("discover %s stderr = %q, want no unnamed-referrers warning", refB, stderrB)
			}
			nodeA, stderrA := runDiscoverJSONWithStderr(t, tc.path, refA)
			assertDiscoverDigests(t, nodeA, sbom.Digest, sig.Digest, sbomSig.Digest)
			if strings.Contains(stderrA, unnamedReferrersWarning) {
				t.Fatalf("discover %s stderr = %q, want no unnamed-referrers warning", refA, stderrA)
			}
			assertDiscoverDigests(t, runDiscoverJSON(t, tc.path, refA, "--artifact-type", sbomType), sbom.Digest)
			assertDiscoverDigests(t, runDiscoverJSON(t, tc.path, refB, "--artifact-type", sbomType))

			dstB, cpStderrB := runCopyFromOCILayoutPathWithStderr(t, tc.path, refB, ":v1", "--include-referrers")
			if strings.Contains(cpStderrB, unnamedReferrersWarning) {
				t.Fatalf("cp %s stderr = %q, want no unnamed-referrers warning", refB, cpStderrB)
			}
			assertExists(t, dstB, true, map[string]ocispec.Descriptor{"manifest": manifest})
			assertExists(t, dstB, false, map[string]ocispec.Descriptor{"sbom": sbom, "sig": sig, "sbomSig": sbomSig})

			dstA, cpStderrA := runCopyFromOCILayoutPathWithStderr(t, tc.path, refA, ":v1", "--include-referrers")
			if strings.Contains(cpStderrA, unnamedReferrersWarning) {
				t.Fatalf("cp %s stderr = %q, want no unnamed-referrers warning", refA, cpStderrA)
			}
			assertExists(t, dstA, true, map[string]ocispec.Descriptor{"manifest": manifest, "sbom": sbom, "sig": sig, "sbomSig": sbomSig})

			dstRefB := runCopyFromOCILayoutPath(t, tc.path, refB, "", "--referrers-only")
			assertExists(t, dstRefB, false, map[string]ocispec.Descriptor{"manifest": manifest, "sbom": sbom, "sig": sig, "sbomSig": sbomSig})

			dstRefA := runCopyFromOCILayoutPath(t, tc.path, refA, "", "--referrers-only", "--artifact-type", sbomType)
			assertExists(t, dstRefA, true, map[string]ocispec.Descriptor{"sbom": sbom})
			assertExists(t, dstRefA, false, map[string]ocispec.Descriptor{"manifest": manifest, "sig": sig, "sbomSig": sbomSig})
		})
	}
}

func Test_backup_discoverAndCopyTagOnlyNameKeepsScope(t *testing.T) {
	const (
		sbomType = "application/spdx+json"
		refA     = "localhost:5000/source/a:v1"
		refB     = "localhost:5000/source/b:v1"
	)
	base := memory.New()
	manifest := packTestManifest(t, base, "application/example", nil)
	repoA, repoB := memory.New(), memory.New()
	copyTestDescriptor(t, base, repoA, manifest, "v1")
	copyTestDescriptor(t, base, repoB, manifest, "v1")
	sbom := packTestManifest(t, repoA, sbomType, &manifest)

	backupDir := backupTestRepositories(t, true, []backupSource{
		{repository: "localhost:5000/source/a", tags: []string{"v1"}},
		{repository: "localhost:5000/source/b", tags: []string{"v1"}},
	}, map[string]oras.GraphTarget{
		"localhost:5000/source/a": repoA,
		"localhost:5000/source/b": repoB,
	})

	// A tag-only name added after the backup, as `oras tag --oci-layout`
	// would write, must not turn off the per-repository scoping.
	store, err := oci.New(backupDir)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Tag(context.Background(), manifest, "latest"); err != nil {
		t.Fatal(err)
	}

	nodeB, stderrB := runDiscoverJSONWithStderr(t, backupDir, refB)
	assertDiscoverDigests(t, nodeB)
	if strings.Contains(stderrB, unnamedReferrersWarning) {
		t.Fatalf("discover %s stderr = %q, want no unnamed-referrers warning", refB, stderrB)
	}
	assertDiscoverDigests(t, runDiscoverJSON(t, backupDir, refA), sbom.Digest)

	dstB := runCopyFromOCILayoutPath(t, backupDir, refB, ":v1", "--include-referrers")
	assertExists(t, dstB, true, map[string]ocispec.Descriptor{"manifest": manifest})
	assertExists(t, dstB, false, map[string]ocispec.Descriptor{"sbom": sbom})

	dstA := runCopyFromOCILayoutPath(t, backupDir, refA, ":v1", "--include-referrers")
	assertExists(t, dstA, true, map[string]ocispec.Descriptor{"manifest": manifest, "sbom": sbom})
}

func Test_backup_discoverAndCopyPlainLayoutUsesSubjectScan(t *testing.T) {
	ctx := context.Background()
	t.Run("tag-only layout", func(t *testing.T) {
		layoutDir := t.TempDir()
		store, err := oci.New(layoutDir)
		if err != nil {
			t.Fatal(err)
		}
		manifest := packTestManifest(t, store, "application/example", nil)
		if err := store.Tag(ctx, manifest, "v1"); err != nil {
			t.Fatal(err)
		}
		sbom := packTestManifest(t, store, "application/spdx+json", &manifest)

		assertDiscoverDigests(t, runDiscoverJSON(t, layoutDir, "v1"), sbom.Digest)
		dst := runCopyFromOCILayoutPath(t, layoutDir, "v1", ":v1", "--include-referrers")
		assertExists(t, dst, true, map[string]ocispec.Descriptor{"manifest": manifest, "sbom": sbom})
	})

	t.Run("colon ref name not a full backup reference", func(t *testing.T) {
		layoutDir := t.TempDir()
		store, err := oci.New(layoutDir)
		if err != nil {
			t.Fatal(err)
		}
		manifest := packTestManifest(t, store, "application/example", nil)
		if err := store.Tag(ctx, manifest, "example.com:v1"); err != nil {
			t.Fatal(err)
		}
		sbom := packTestManifest(t, store, "application/spdx+json", &manifest)

		assertDiscoverDigests(t, runDiscoverJSON(t, layoutDir, "example.com:v1"), sbom.Digest)
	})

	t.Run("mixed full and tag-only layout falls back to subject scan", func(t *testing.T) {
		layoutDir := t.TempDir()
		store, err := oci.New(layoutDir)
		if err != nil {
			t.Fatal(err)
		}
		manifest := packTestManifest(t, store, "application/example", nil)
		if err := store.Tag(ctx, manifest, "localhost:5000/source/a:v1"); err != nil {
			t.Fatal(err)
		}
		if err := store.Tag(ctx, manifest, "v2"); err != nil {
			t.Fatal(err)
		}
		sbom := packTestManifest(t, store, "application/spdx+json", &manifest)

		assertDiscoverDigests(t, runDiscoverJSON(t, layoutDir, "localhost:5000/source/a:v1"), sbom.Digest)
	})
}

func Test_backup_discoverAndCopyFullRefPushAttachUsesSubjectScan(t *testing.T) {
	const (
		ref      = "localhost:5000/hello:v1"
		sbomType = "application/spdx+json"
	)
	workDir := t.TempDir()
	layoutDir := filepath.Join(workDir, "layout")
	hiFile := filepath.Join(workDir, "hi.txt")
	sbomFile := filepath.Join(workDir, "sbom.json")
	if err := os.WriteFile(hiFile, []byte("hello"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(sbomFile, []byte(`{"spdxVersion":"SPDX-2.3"}`), 0o600); err != nil {
		t.Fatal(err)
	}

	push := pushCmd()
	push.SetContext(context.Background())
	var pushOut bytes.Buffer
	push.SetOut(&pushOut)
	push.SetErr(io.Discard)
	push.SetArgs([]string{
		"--format", "json",
		"--oci-layout-path", layoutDir,
		"--disable-path-validation",
		ref, hiFile,
	})
	if err := push.Execute(); err != nil {
		t.Fatalf("push %q failed: %v", ref, err)
	}
	var manifest ocispec.Descriptor
	if err := json.Unmarshal(pushOut.Bytes(), &manifest); err != nil {
		t.Fatalf("failed to decode push JSON %q: %v", pushOut.String(), err)
	}

	sbom := runAttachOCILayoutPath(t, layoutDir, ref, sbomType, sbomFile)

	node, discoverStderr := runDiscoverJSONWithStderr(t, layoutDir, ref)
	assertDiscoverDigests(t, node, sbom.Digest)
	if strings.Contains(discoverStderr, unnamedReferrersWarning) {
		t.Fatalf("discover stderr = %q, want no unnamed-referrers warning", discoverStderr)
	}

	dst, cpStderr := runCopyFromOCILayoutPathWithStderr(t, layoutDir, ref, ":v1", "-r")
	assertExists(t, dst, true, map[string]ocispec.Descriptor{"manifest": manifest, "sbom": sbom})
	if strings.Contains(cpStderr, unnamedReferrersWarning) {
		t.Fatalf("cp -r stderr = %q, want no unnamed-referrers warning", cpStderr)
	}

	dstRefOnly, refOnlyStderr := runCopyFromOCILayoutPathWithStderr(t, layoutDir, ref, "", "--referrers-only")
	assertExists(t, dstRefOnly, true, map[string]ocispec.Descriptor{"sbom": sbom})
	assertExists(t, dstRefOnly, false, map[string]ocispec.Descriptor{"manifest": manifest})
	if strings.Contains(refOnlyStderr, unnamedReferrersWarning) {
		t.Fatalf("cp --referrers-only stderr = %q, want no unnamed-referrers warning", refOnlyStderr)
	}
}

func Test_backup_discoverAndCopyWithoutIncludeReferrersFindsNone(t *testing.T) {
	base := memory.New()
	manifest := packTestManifest(t, base, "application/example", nil)
	repoA := memory.New()
	copyTestDescriptor(t, base, repoA, manifest, "v1")
	sbom := packTestManifest(t, repoA, "application/spdx+json", &manifest)

	backupDir := backupTestRepositories(t, false, []backupSource{
		{repository: "localhost:5000/source/a", tags: []string{"v1"}},
	}, map[string]oras.GraphTarget{
		"localhost:5000/source/a": repoA,
	})

	node, discoverStderr := runDiscoverJSONWithStderr(t, backupDir, "localhost:5000/source/a:v1")
	assertDiscoverDigests(t, node)
	if strings.Contains(discoverStderr, unnamedReferrersWarning) {
		t.Fatalf("discover stderr = %q, want no unnamed-referrers warning", discoverStderr)
	}
	dst, cpStderr := runCopyFromOCILayoutPathWithStderr(t, backupDir, "localhost:5000/source/a:v1", ":v1", "--include-referrers")
	assertExists(t, dst, true, map[string]ocispec.Descriptor{"manifest": manifest})
	assertExists(t, dst, false, map[string]ocispec.Descriptor{"sbom": sbom})
	if strings.Contains(cpStderr, unnamedReferrersWarning) {
		t.Fatalf("cp stderr = %q, want no unnamed-referrers warning", cpStderr)
	}
}

func Test_backup_discoverAndCopyWarnsOnPostBackupAttachedReferrers(t *testing.T) {
	const (
		sbomType = "application/spdx+json"
		postType = "application/vnd.example.post"
		refA     = "localhost:5000/source/a:v1"
		refB     = "localhost:5000/source/b:v1"
		refC     = "localhost:5000/source/c:v1"
	)
	base := memory.New()
	manifest := packTestManifest(t, base, "application/example", nil)
	otherManifest := packTestManifest(t, base, "application/example.other", nil)
	repoA, repoB, repoC := memory.New(), memory.New(), memory.New()
	copyTestDescriptor(t, base, repoA, manifest, "v1")
	copyTestDescriptor(t, base, repoB, manifest, "v1")
	copyTestDescriptor(t, base, repoC, otherManifest, "v1")
	sbom := packTestManifest(t, repoA, sbomType, &manifest)

	backupDir := backupTestRepositories(t, true, []backupSource{
		{repository: "localhost:5000/source/a", tags: []string{"v1"}},
		{repository: "localhost:5000/source/b", tags: []string{"v1"}},
		{repository: "localhost:5000/source/c", tags: []string{"v1"}},
	}, map[string]oras.GraphTarget{
		"localhost:5000/source/a": repoA,
		"localhost:5000/source/b": repoB,
		"localhost:5000/source/c": repoC,
	})

	postFile := filepath.Join(t.TempDir(), "post.txt")
	if err := os.WriteFile(postFile, []byte("attached-after-backup"), 0o600); err != nil {
		t.Fatal(err)
	}
	post := runAttachOCILayoutPath(t, backupDir, refA, postType, postFile)

	// source/a already had a referrer list; post is not in any list, so discover
	// and recursive copy keep returning sbom and warn about the unlisted referrer.
	nodeA, discoverStderrA := runDiscoverJSONWithStderr(t, backupDir, refA)
	assertDiscoverDigests(t, nodeA, sbom.Digest)
	if !strings.Contains(discoverStderrA, unnamedReferrersWarning) {
		t.Fatalf("discover %s stderr = %q, want warning %q", refA, discoverStderrA, unnamedReferrersWarning)
	}

	dstA, cpStderrA := runCopyFromOCILayoutPathWithStderr(t, backupDir, refA, ":v1", "--include-referrers")
	assertExists(t, dstA, true, map[string]ocispec.Descriptor{"manifest": manifest, "sbom": sbom})
	assertExists(t, dstA, false, map[string]ocispec.Descriptor{"post": post})
	if !strings.Contains(cpStderrA, unnamedReferrersWarning) {
		t.Fatalf("cp --include-referrers %s stderr = %q, want warning %q", refA, cpStderrA, unnamedReferrersWarning)
	}

	dstRefA, cpRefStderrA := runCopyFromOCILayoutPathWithStderr(t, backupDir, refA, "", "--referrers-only")
	assertExists(t, dstRefA, true, map[string]ocispec.Descriptor{"sbom": sbom})
	assertExists(t, dstRefA, false, map[string]ocispec.Descriptor{"manifest": manifest, "post": post})
	if !strings.Contains(cpRefStderrA, unnamedReferrersWarning) {
		t.Fatalf("cp --referrers-only %s stderr = %q, want warning %q", refA, cpRefStderrA, unnamedReferrersWarning)
	}

	// Plain cp without referrer flags does not warn.
	dstPlainA, cpPlainStderrA := runCopyFromOCILayoutPathWithStderr(t, backupDir, refA, ":v1")
	assertExists(t, dstPlainA, true, map[string]ocispec.Descriptor{"manifest": manifest})
	if strings.Contains(cpPlainStderrA, unnamedReferrersWarning) {
		t.Fatalf("plain cp %s stderr = %q, want no unnamed-referrers warning", refA, cpPlainStderrA)
	}

	// source/b shares the manifest and has no list; it also warns about post.
	nodeB, discoverStderrB := runDiscoverJSONWithStderr(t, backupDir, refB)
	assertDiscoverDigests(t, nodeB)
	if !strings.Contains(discoverStderrB, unnamedReferrersWarning) {
		t.Fatalf("discover %s stderr = %q, want warning %q", refB, discoverStderrB, unnamedReferrersWarning)
	}

	dstB, cpStderrB := runCopyFromOCILayoutPathWithStderr(t, backupDir, refB, ":v1", "--include-referrers")
	assertExists(t, dstB, true, map[string]ocispec.Descriptor{"manifest": manifest})
	assertExists(t, dstB, false, map[string]ocispec.Descriptor{"sbom": sbom, "post": post})
	if !strings.Contains(cpStderrB, unnamedReferrersWarning) {
		t.Fatalf("cp --include-referrers %s stderr = %q, want warning %q", refB, cpStderrB, unnamedReferrersWarning)
	}

	// source/c points to an unrelated manifest with no unnamed referrers, so it does not warn.
	nodeC, discoverStderrC := runDiscoverJSONWithStderr(t, backupDir, refC)
	assertDiscoverDigests(t, nodeC)
	if strings.Contains(discoverStderrC, unnamedReferrersWarning) {
		t.Fatalf("discover %s stderr = %q, want no warning", refC, discoverStderrC)
	}
	dstC, cpStderrC := runCopyFromOCILayoutPathWithStderr(t, backupDir, refC, ":v1", "--include-referrers")
	assertExists(t, dstC, true, map[string]ocispec.Descriptor{"otherManifest": otherManifest})
	if strings.Contains(cpStderrC, unnamedReferrersWarning) {
		t.Fatalf("cp --include-referrers %s stderr = %q, want no warning", refC, cpStderrC)
	}

	// restore warns for the affected references and skips the unlisted post-backup referrer.
	_, restoreHook := restoreTestLayout(t, backupDir, false)
	// source/a has a referrer list, so its warning names the unlisted referrers;
	// source/b has no list, so it keeps the recreate-the-backup warning.
	var warnedA, warnedB, warnedC, wrongWarning bool
	for _, entry := range restoreHook.AllEntries() {
		unlisted := strings.Contains(entry.Message, unnamedReferrersWarning)
		noList := strings.Contains(entry.Message, skippedReferrersWarning)
		if !unlisted && !noList {
			continue
		}
		switch {
		case strings.Contains(entry.Message, refA):
			warnedA = warnedA || unlisted
			wrongWarning = wrongWarning || noList
		case strings.Contains(entry.Message, refB):
			warnedB = warnedB || noList
			wrongWarning = wrongWarning || unlisted
		case strings.Contains(entry.Message, refC):
			warnedC = true
		}
	}
	if !warnedA || !warnedB || warnedC || wrongWarning {
		t.Fatalf("restore warnings = %v, want the unlisted-referrers warning for a and the no-list warning for b only", restoreHook.AllEntries())
	}

	// Missing reference still fails normally without emitting an unnamed-referrers warning.
	missingCmd := copyCmd()
	missingCmd.SetContext(context.Background())
	missingCmd.SetOut(io.Discard)
	var missingStderr bytes.Buffer
	missingCmd.SetErr(&missingStderr)
	missingCmd.SetArgs([]string{
		"--from-oci-layout-path", backupDir,
		"--to-oci-layout",
		"--include-referrers",
		"localhost:5000/source/missing:v1", filepath.Join(t.TempDir(), "dst") + ":v1",
	})
	if err := missingCmd.Execute(); err == nil {
		t.Fatal("cp of missing reference succeeded, want error")
	}
	if strings.Contains(missingStderr.String(), unnamedReferrersWarning) {
		t.Fatalf("missing ref stderr = %q, want no unnamed-referrers warning", missingStderr.String())
	}
}

func Test_backup_cpIncludeReferrersSharedIndexChildReferrer(t *testing.T) {
	base := memory.New()
	amd64 := packTestManifest(t, base, "application/vnd.example.amd64", nil)
	arm64 := packTestManifest(t, base, "application/vnd.example.arm64", nil)
	amd64.Platform = &ocispec.Platform{OS: "linux", Architecture: "amd64"}
	arm64.Platform = &ocispec.Platform{OS: "linux", Architecture: "arm64"}
	index := pushTestIndex(t, base, amd64, arm64)

	repoA, repoB := memory.New(), memory.New()
	copyTestDescriptor(t, base, repoA, index, "v1")
	copyTestDescriptor(t, base, repoB, index, "v1")
	childRef := packTestManifest(t, repoA, "application/vnd.example.sig", &amd64)

	backupDir := backupTestRepositories(t, true, []backupSource{
		{repository: "localhost:5000/source/a", tags: []string{"v1"}},
		{repository: "localhost:5000/source/b", tags: []string{"v1"}},
	}, map[string]oras.GraphTarget{
		"localhost:5000/source/a": repoA,
		"localhost:5000/source/b": repoB,
	})

	dstB := runCopyFromOCILayoutPath(t, backupDir, "localhost:5000/source/b:v1", ":v1", "--include-referrers")
	assertExists(t, dstB, true, map[string]ocispec.Descriptor{"index": index, "amd64": amd64, "arm64": arm64})
	assertExists(t, dstB, false, map[string]ocispec.Descriptor{"childRef": childRef})

	dstA := runCopyFromOCILayoutPath(t, backupDir, "localhost:5000/source/a:v1", ":v1", "--include-referrers")
	assertExists(t, dstA, true, map[string]ocispec.Descriptor{"index": index, "amd64": amd64, "arm64": arm64, "childRef": childRef})

	dstSingleA := runCopyFromOCILayoutPath(t, backupDir, "localhost:5000/source/a:v1", ":v1", "--include-referrers", "--platform", "linux/amd64")
	assertExists(t, dstSingleA, true, map[string]ocispec.Descriptor{"amd64": amd64, "childRef": childRef})
	assertExists(t, dstSingleA, false, map[string]ocispec.Descriptor{"index": index, "arm64": arm64})

	dstSingleB := runCopyFromOCILayoutPath(t, backupDir, "localhost:5000/source/b:v1", ":v1", "--include-referrers", "--platform", "linux/amd64")
	assertExists(t, dstSingleB, true, map[string]ocispec.Descriptor{"amd64": amd64})
	assertExists(t, dstSingleB, false, map[string]ocispec.Descriptor{"index": index, "arm64": arm64, "childRef": childRef})
}

func Test_backup_cpIncludeReferrersMultiplePlatforms(t *testing.T) {
	const indexWarning = "referrers of the source index are not copied because selecting a subset of platforms produces a new index digest"
	ctx := context.Background()
	base := memory.New()
	amd64 := packTestManifest(t, base, "application/vnd.example.amd64", nil)
	arm64 := packTestManifest(t, base, "application/vnd.example.arm64", nil)
	s390x := packTestManifest(t, base, "application/vnd.example.s390x", nil)
	amd64.Platform = &ocispec.Platform{OS: "linux", Architecture: "amd64"}
	arm64.Platform = &ocispec.Platform{OS: "linux", Architecture: "arm64"}
	s390x.Platform = &ocispec.Platform{OS: "linux", Architecture: "s390x"}
	index := pushTestIndex(t, base, amd64, arm64, s390x)

	repoA, repoB := memory.New(), memory.New()
	copyTestDescriptor(t, base, repoA, index, "v1")
	copyTestDescriptor(t, base, repoB, index, "v1")
	indexRef := packTestManifest(t, repoA, "application/vnd.example.index-sig", &index)
	childRef := packTestManifest(t, repoA, "application/vnd.example.sig", &amd64)

	backupDir := backupTestRepositories(t, true, []backupSource{
		{repository: "localhost:5000/source/a", tags: []string{"v1"}},
		{repository: "localhost:5000/source/b", tags: []string{"v1"}},
	}, map[string]oras.GraphTarget{
		"localhost:5000/source/a": repoA,
		"localhost:5000/source/b": repoB,
	})

	copySubset := func(ref string) (*oci.Store, string) {
		t.Helper()
		dstPath := filepath.Join(t.TempDir(), "dst")
		cmd := copyCmd()
		cmd.SetContext(ctx)
		cmd.SetOut(io.Discard)
		var stderr bytes.Buffer
		cmd.SetErr(&stderr)
		cmd.SetArgs([]string{
			"--from-oci-layout-path", backupDir,
			"--to-oci-layout",
			"--include-referrers",
			"--platform", "linux/amd64,linux/arm64",
			ref, dstPath + ":v1",
		})
		if err := cmd.Execute(); err != nil {
			t.Fatalf("cp %q from %q failed: %v", ref, backupDir, err)
		}
		store, err := oci.New(dstPath)
		if err != nil {
			t.Fatal(err)
		}
		return store, stderr.String()
	}

	dstA, stderrA := copySubset("localhost:5000/source/a:v1")
	if !strings.Contains(stderrA, indexWarning) {
		t.Fatalf("source/a stderr = %q, want warning %q", stderrA, indexWarning)
	}
	if strings.Contains(stderrA, unnamedReferrersWarning) {
		t.Fatalf("source/a stderr = %q, want no unnamed-referrers warning", stderrA)
	}
	if got, err := dstA.Resolve(ctx, "v1"); err != nil {
		t.Fatal(err)
	} else if got.Digest == index.Digest {
		t.Fatal("source/a filtered copy retained the original index digest")
	}
	assertExists(t, dstA, true, map[string]ocispec.Descriptor{"amd64": amd64, "arm64": arm64, "childRef": childRef})
	assertExists(t, dstA, false, map[string]ocispec.Descriptor{"index": index, "s390x": s390x, "indexRef": indexRef})

	dstB, stderrB := copySubset("localhost:5000/source/b:v1")
	if strings.Contains(stderrB, indexWarning) {
		t.Fatalf("source/b stderr = %q, want no source-index referrer warning", stderrB)
	}
	if strings.Contains(stderrB, unnamedReferrersWarning) {
		t.Fatalf("source/b stderr = %q, want no unnamed-referrers warning", stderrB)
	}
	if got, err := dstB.Resolve(ctx, "v1"); err != nil {
		t.Fatal(err)
	} else if got.Digest == index.Digest {
		t.Fatal("source/b filtered copy retained the original index digest")
	}
	assertExists(t, dstB, true, map[string]ocispec.Descriptor{"amd64": amd64, "arm64": arm64})
	assertExists(t, dstB, false, map[string]ocispec.Descriptor{"index": index, "s390x": s390x, "indexRef": indexRef, "childRef": childRef})
}
