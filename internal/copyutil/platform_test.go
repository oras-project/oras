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

package copyutil

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"reflect"
	"strings"
	"testing"

	"github.com/opencontainers/go-digest"
	"github.com/opencontainers/image-spec/specs-go"
	ocispec "github.com/opencontainers/image-spec/specs-go/v1"
	"github.com/oras-project/oras-go/v3"
	"github.com/oras-project/oras-go/v3/content"
	"github.com/oras-project/oras-go/v3/content/memory"
	"oras.land/oras/internal/manifestutil"
)

func imageEntry(seed, arch, variant string) ocispec.Descriptor {
	return ocispec.Descriptor{
		MediaType: ocispec.MediaTypeImageManifest,
		Digest:    digest.FromString(seed),
		Size:      int64(len(seed)),
		Platform:  &ocispec.Platform{OS: "linux", Architecture: arch, Variant: variant},
	}
}

// pushIndex stores an index listing manifests and returns it with its raw content.
func pushIndex(t *testing.T, store *memory.Store, manifests ...ocispec.Descriptor) (ocispec.Descriptor, []byte) {
	t.Helper()
	data, err := json.Marshal(ocispec.Index{
		Versioned: specs.Versioned{SchemaVersion: 2},
		MediaType: ocispec.MediaTypeImageIndex,
		Manifests: manifests,
	})
	if err != nil {
		t.Fatal(err)
	}
	root := content.NewDescriptorFromBytes(ocispec.MediaTypeImageIndex, data)
	if err := store.Push(context.Background(), root, bytes.NewReader(data)); err != nil {
		t.Fatal(err)
	}
	return root, data
}

// bytesFetcher serves the same bytes for every descriptor.
type bytesFetcher []byte

func (f bytesFetcher) Fetch(context.Context, ocispec.Descriptor) (io.ReadCloser, error) {
	return io.NopCloser(bytes.NewReader(f)), nil
}

func TestSelectPlatforms(t *testing.T) {
	amd64 := imageEntry("amd64", "amd64", "")
	arm64 := imageEntry("arm64", "arm64", "")
	armv7 := imageEntry("armv7", "arm", "v7")
	armv6 := imageEntry("armv6", "arm", "v6")

	tests := []struct {
		name      string
		manifests []ocispec.Descriptor
		platforms []*ocispec.Platform
		wantKept  []int
	}{
		{
			name:      "single platform",
			manifests: []ocispec.Descriptor{amd64, arm64, armv7},
			platforms: []*ocispec.Platform{{OS: "linux", Architecture: "arm64"}},
			wantKept:  []int{1},
		},
		{
			name:      "multiple platforms keep index order",
			manifests: []ocispec.Descriptor{amd64, arm64, armv7},
			platforms: []*ocispec.Platform{{OS: "linux", Architecture: "arm", Variant: "v7"}, {OS: "linux", Architecture: "amd64"}},
			wantKept:  []int{0, 2},
		},
		{
			name:      "platform without variant matches every variant",
			manifests: []ocispec.Descriptor{amd64, armv7, armv6},
			platforms: []*ocispec.Platform{{OS: "linux", Architecture: "arm"}},
			wantKept:  []int{1, 2},
		},
		{
			name:      "every platform requested",
			manifests: []ocispec.Descriptor{amd64, arm64},
			platforms: []*ocispec.Platform{{OS: "linux", Architecture: "amd64"}, {OS: "linux", Architecture: "arm64"}},
			wantKept:  []int{0, 1},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			store := memory.New()
			root, data := pushIndex(t, store, tt.manifests...)

			got, err := SelectPlatforms(context.Background(), store, root, tt.platforms)
			if err != nil {
				t.Fatalf("SelectPlatforms() error = %v", err)
			}
			if !reflect.DeepEqual(got.Kept, tt.wantKept) {
				t.Errorf("Kept = %v, want %v", got.Kept, tt.wantKept)
			}
			if !bytes.Equal(got.Content, data) {
				t.Error("Content is not the original index content")
			}
			if len(got.Index.Manifests) != len(tt.manifests) {
				t.Errorf("Index lists %d manifests, want the original %d", len(got.Index.Manifests), len(tt.manifests))
			}
		})
	}
}

func TestSelectPlatforms_unmatched(t *testing.T) {
	store := memory.New()
	root, _ := pushIndex(t, store,
		imageEntry("amd64", "amd64", ""),
		imageEntry("arm64", "arm64", ""),
	)

	_, err := SelectPlatforms(context.Background(), store, root, []*ocispec.Platform{
		{OS: "linux", Architecture: "amd64"},
		{OS: "windows", Architecture: "amd64"},
	})

	var unmatched *UnmatchedPlatformsError
	if !errors.As(err, &unmatched) {
		t.Fatalf("SelectPlatforms() error = %v, want *UnmatchedPlatformsError", err)
	}
	if want := []string{"windows/amd64"}; !reflect.DeepEqual(unmatched.Unmatched, want) {
		t.Errorf("Unmatched = %v, want %v", unmatched.Unmatched, want)
	}
	if want := []string{"linux/amd64", "linux/arm64"}; !reflect.DeepEqual(unmatched.Available, want) {
		t.Errorf("Available = %v, want %v", unmatched.Available, want)
	}
	if want := "unmatched platforms: [windows/amd64]"; err.Error() != want {
		t.Errorf("Error() = %q, want %q", err.Error(), want)
	}
}

func TestSelectPlatforms_sourceFailures(t *testing.T) {
	missing := content.NewDescriptorFromBytes(ocispec.MediaTypeImageIndex, []byte("{}"))

	// A memory store refuses to hold an index that is not JSON, so serve it from a fake fetcher.
	junk := []byte("not json")
	invalidRoot := content.NewDescriptorFromBytes(ocispec.MediaTypeImageIndex, junk)

	tests := []struct {
		name    string
		src     content.Fetcher
		root    ocispec.Descriptor
		wantMsg string
	}{
		{name: "index cannot be fetched", src: memory.New(), root: missing, wantMsg: "failed to fetch index"},
		{name: "index is not valid JSON", src: bytesFetcher(junk), root: invalidRoot, wantMsg: "failed to parse index"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := SelectPlatforms(context.Background(), tt.src, tt.root, []*ocispec.Platform{{OS: "linux", Architecture: "amd64"}})
			var copyErr *oras.CopyError
			if !errors.As(err, &copyErr) {
				t.Fatalf("SelectPlatforms() error = %v, want *oras.CopyError", err)
			}
			if copyErr.Origin != oras.CopyErrorOriginSource {
				t.Errorf("Origin = %v, want source", copyErr.Origin)
			}
			if !strings.Contains(err.Error(), tt.wantMsg) {
				t.Errorf("error %q does not contain %q", err, tt.wantMsg)
			}
		})
	}
}

func TestPlatformSelection_Mode(t *testing.T) {
	amd64 := imageEntry("amd64", "amd64", "")
	arm64 := imageEntry("arm64", "arm64", "")
	armv7 := imageEntry("armv7", "arm", "v7")
	noPlatform := ocispec.Descriptor{MediaType: ocispec.MediaTypeImageManifest, Digest: digest.FromString("attestation"), Size: 11}

	tests := []struct {
		name         string
		manifests    []ocispec.Descriptor
		kept         []int
		wantMode     CopyMode
		wantPlatform *ocispec.Platform
	}{
		{name: "every entry kept preserves the root", manifests: []ocispec.Descriptor{amd64, arm64}, kept: []int{0, 1}, wantMode: CopyRoot},
		{name: "empty index preserves the root", manifests: nil, kept: nil, wantMode: CopyRoot},
		{name: "one entry kept copies that platform", manifests: []ocispec.Descriptor{amd64, arm64}, kept: []int{1}, wantMode: CopySinglePlatform, wantPlatform: arm64.Platform},
		{name: "one entry kept with a variant", manifests: []ocispec.Descriptor{amd64, armv7}, kept: []int{1}, wantMode: CopySinglePlatform, wantPlatform: armv7.Platform},
		{name: "one entry without a platform copies a subset", manifests: []ocispec.Descriptor{amd64, noPlatform}, kept: []int{1}, wantMode: CopySubset},
		{name: "several entries kept copies a subset", manifests: []ocispec.Descriptor{amd64, arm64, armv7}, kept: []int{0, 2}, wantMode: CopySubset},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			selection := PlatformSelection{Index: ocispec.Index{Manifests: tt.manifests}, Kept: tt.kept}
			mode, platform := selection.Mode()
			if mode != tt.wantMode {
				t.Errorf("mode = %v, want %v", mode, tt.wantMode)
			}
			if !reflect.DeepEqual(platform, tt.wantPlatform) {
				t.Errorf("platform = %v, want %v", platform, tt.wantPlatform)
			}
		})
	}
}

func TestSubsetSource(t *testing.T) {
	ctx := context.Background()
	store := memory.New()
	root, data := pushIndex(t, store,
		imageEntry("amd64", "amd64", ""),
		imageEntry("arm64", "arm64", ""),
		imageEntry("armv7", "arm", "v7"),
	)
	kept := []int{0, 2}
	wantContent, err := manifestutil.FilterIndexContent(data, kept)
	if err != nil {
		t.Fatal(err)
	}
	wantDesc := content.NewDescriptorFromBytes(root.MediaType, wantContent)

	tests := []struct {
		name          string
		reference     string
		wantReference string
	}{
		{name: "a tag still names the subset index", reference: "latest", wantReference: "latest"},
		{name: "a digest is replaced by the subset digest", reference: root.Digest.String(), wantReference: wantDesc.Digest.String()},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			target, reference, err := SubsetSource(store, root, data, kept, tt.reference)
			if err != nil {
				t.Fatalf("SubsetSource() error = %v", err)
			}
			if reference != tt.wantReference {
				t.Errorf("reference = %q, want %q", reference, tt.wantReference)
			}

			resolved, err := target.Resolve(ctx, reference)
			if err != nil {
				t.Fatalf("Resolve(%q) error = %v", reference, err)
			}
			if resolved.Digest != wantDesc.Digest {
				t.Errorf("resolved digest = %v, want the subset digest %v", resolved.Digest, wantDesc.Digest)
			}
			got, err := content.FetchAll(ctx, target, resolved)
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(got, wantContent) {
				t.Error("the subset index content is not the filtered original")
			}
			var index ocispec.Index
			if err := json.Unmarshal(got, &index); err != nil {
				t.Fatal(err)
			}
			if len(index.Manifests) != len(kept) {
				t.Errorf("subset lists %d manifests, want %d", len(index.Manifests), len(kept))
			}
		})
	}

	t.Run("the source still serves the original index", func(t *testing.T) {
		target, _, err := SubsetSource(store, root, data, kept, "latest")
		if err != nil {
			t.Fatal(err)
		}
		got, err := content.FetchAll(ctx, target, root)
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(got, data) {
			t.Error("the original index content changed")
		}
	})
}

func TestSubsetSource_invalidIndex(t *testing.T) {
	_, _, err := SubsetSource(memory.New(), ocispec.Descriptor{MediaType: ocispec.MediaTypeImageIndex}, []byte("not json"), []int{0}, "latest")
	if err == nil || !strings.Contains(err.Error(), "failed to filter index") {
		t.Fatalf("SubsetSource() error = %v, want failed to filter index", err)
	}
}
