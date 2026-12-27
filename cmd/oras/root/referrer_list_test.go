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
	"github.com/sirupsen/logrus"
	logrustest "github.com/sirupsen/logrus/hooks/test"
	"oras.land/oras/cmd/oras/internal/display/displaytest"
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
	listDesc, raw, err := referrersIndex(cleanReferrers([]ocispec.Descriptor{signature}))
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
	logger, _ := logrustest.NewNullLogger()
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
	listDesc, raw, err := referrersIndex(cleanReferrers([]ocispec.Descriptor{signature}))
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
	hook     *logrustest.Hook
}

func backupListedTags(t *testing.T, includeReferrers bool, src oras.GraphTarget) listedBackup {
	t.Helper()
	layout := t.TempDir()
	dst, err := oci.New(layout)
	if err != nil {
		t.Fatal(err)
	}
	recorder := &displaytest.CallRecorder{}
	logger, hook := logrustest.NewNullLogger()
	logger.SetLevel(logrus.DebugLevel)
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

func logContains(hook *logrustest.Hook, text string) bool {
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
	logger, _ := logrustest.NewNullLogger()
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

func restoreTestLayout(t *testing.T, layout string, exclude bool) (map[string]*memory.Store, *logrustest.Hook) {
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

func restoreTestLayoutResult(t *testing.T, layout, target string, exclude bool, includes []string) (map[string]*memory.Store, *logrustest.Hook, error) {
	t.Helper()
	stores, hook, _, err := restoreTestLayoutWithCounts(t, layout, target, exclude, includes)
	return stores, hook, err
}

// restoreTestLayoutWithCounts restores layout and also returns the referrer
// counts reported for each restored source reference.
func restoreTestLayoutWithCounts(t *testing.T, layout, target string, exclude bool, includes []string) (map[string]*memory.Store, *logrustest.Hook, map[string][]int, error) {
	t.Helper()
	opts := &restoreOptions{input: layout, target: target, excludeReferrers: exclude}
	if len(includes) > 0 {
		patterns, err := parseIncludePatterns(includes)
		if err != nil {
			return nil, nil, nil, err
		}
		opts.includePatterns = patterns
	}
	logger, hook := logrustest.NewNullLogger()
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

func warningsContain(hook *logrustest.Hook) bool {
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
