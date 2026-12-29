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
	"bytes"
	"context"
	"fmt"
	"io"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/opencontainers/go-digest"
	ocispec "github.com/opencontainers/image-spec/specs-go/v1"
	"github.com/oras-project/oras-go/v3"
	"github.com/oras-project/oras-go/v3/content"
	"github.com/oras-project/oras-go/v3/content/oci"
	"oras.land/oras/cmd/oras/internal/display/status"
	"oras.land/oras/cmd/oras/internal/option"
	"oras.land/oras/internal/docker"
)

type testUpdateDisplayStatus struct {
	onFetchingError        bool
	onFetchedError         bool
	onIndexPackedError     bool
	onIndexPushedError     bool
	onManifestRemovedError bool
	onManifestAddedError   bool
	onIndexMergedError     bool
	removed                []digest.Digest
}

func (tds *testUpdateDisplayStatus) OnFetching(_ string) error {
	if tds.onFetchingError {
		return fmt.Errorf("OnFetching error")
	}
	return nil
}

func (tds *testUpdateDisplayStatus) OnFetched(_ string, _ ocispec.Descriptor) error {
	if tds.onFetchedError {
		return fmt.Errorf("OnFetched error")
	}
	return nil
}

func (tds *testUpdateDisplayStatus) OnIndexPacked(_ ocispec.Descriptor) error {
	if tds.onIndexPackedError {
		return fmt.Errorf("error")
	}
	return nil
}

func (tds *testUpdateDisplayStatus) OnIndexPushed(_ string) error {
	if tds.onIndexPushedError {
		return fmt.Errorf("error")
	}
	return nil
}

func (tds *testUpdateDisplayStatus) OnManifestRemoved(d digest.Digest) error {
	if tds.onManifestRemovedError {
		return fmt.Errorf("OnManifestRemoved error")
	}
	tds.removed = append(tds.removed, d)
	return nil
}

func (tds *testUpdateDisplayStatus) OnManifestAdded(_ string, _ ocispec.Descriptor) error {
	if tds.onManifestAddedError {
		return fmt.Errorf("error")
	}
	return nil
}

func (tds *testUpdateDisplayStatus) OnIndexMerged(_ string, _ ocispec.Descriptor) error {
	if tds.onIndexMergedError {
		return fmt.Errorf("error")
	}
	return nil
}

var (
	A = ocispec.Descriptor{
		MediaType: ocispec.MediaTypeImageManifest,
		Size:      16,
		Digest:    "sha256:58efe73e78fe043ca31b89007a025c594ce12aa7e6da27d21c7b14b50112e255",
	}
	B = ocispec.Descriptor{
		MediaType: ocispec.MediaTypeImageManifest,
		Size:      18,
		Digest:    "sha256:9d16f5505246424aed7116cb21216704ba8c919997d0f1f37e154c11d509e1d2",
	}
	C = ocispec.Descriptor{
		MediaType: ocispec.MediaTypeImageManifest,
		Size:      19,
		Digest:    "sha256:fd6ed2f36b5465244d5dc86cb4e7df0ab8a9d24adc57825099f522fe009a22bb",
	}
)

// newEntries returns new index entries with the given descriptors.
func newEntries(descs []ocispec.Descriptor) []indexEntry {
	if descs == nil {
		return nil
	}
	entries := make([]indexEntry, 0, len(descs))
	for _, desc := range descs {
		entries = append(entries, indexEntry{Descriptor: desc})
	}
	return entries
}

func Test_doRemoveManifests(t *testing.T) {
	tests := []struct {
		name          string
		manifests     []ocispec.Descriptor
		digests       []digest.Digest
		displayStatus status.ManifestIndexUpdateHandler
		indexRef      string
		want          []ocispec.Descriptor
		wantErr       bool
	}{
		{
			name:          "remove one matched item",
			manifests:     []ocispec.Descriptor{A, B, C},
			digests:       []digest.Digest{B.Digest},
			displayStatus: &testUpdateDisplayStatus{},
			indexRef:      "test01",
			want:          []ocispec.Descriptor{A, C},
			wantErr:       false,
		},
		{
			name:          "remove all matched items",
			manifests:     []ocispec.Descriptor{A, B, A, C, A, A, A},
			digests:       []digest.Digest{A.Digest},
			displayStatus: &testUpdateDisplayStatus{},
			indexRef:      "test02",
			want:          []ocispec.Descriptor{B, C},
			wantErr:       false,
		},
		{
			name:          "remove correctly when there is only one item",
			manifests:     []ocispec.Descriptor{A},
			digests:       []digest.Digest{A.Digest},
			displayStatus: &testUpdateDisplayStatus{},
			indexRef:      "test03",
			want:          []ocispec.Descriptor{},
			wantErr:       false,
		},
		{
			name:          "remove multiple distinct manifests",
			manifests:     []ocispec.Descriptor{A, B, C},
			digests:       []digest.Digest{A.Digest, C.Digest},
			displayStatus: &testUpdateDisplayStatus{},
			indexRef:      "test04",
			want:          []ocispec.Descriptor{B},
			wantErr:       false,
		},
		{
			name:          "remove multiple duplicate manifests",
			manifests:     []ocispec.Descriptor{A, B, C, C, B, A, B},
			digests:       []digest.Digest{A.Digest, C.Digest},
			displayStatus: &testUpdateDisplayStatus{},
			indexRef:      "test05",
			want:          []ocispec.Descriptor{B, B, B},
			wantErr:       false,
		},
		{
			name:          "return error when deleting a nonexistent item",
			manifests:     []ocispec.Descriptor{A, C},
			digests:       []digest.Digest{B.Digest},
			displayStatus: &testUpdateDisplayStatus{},
			indexRef:      "test06",
			want:          nil,
			wantErr:       true,
		},
		{
			name:          "handler error",
			manifests:     []ocispec.Descriptor{A, B, C},
			digests:       []digest.Digest{B.Digest},
			displayStatus: &testUpdateDisplayStatus{onManifestRemovedError: true},
			indexRef:      "test07",
			want:          nil,
			wantErr:       true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := doRemoveManifests(newEntries(tt.manifests), tt.digests, tt.displayStatus, tt.indexRef)
			if (err != nil) != tt.wantErr {
				t.Errorf("removeManifestsFromIndex() error = %v, wantErr %v", err, tt.wantErr)
				return
			}
			if !reflect.DeepEqual(got, newEntries(tt.want)) {
				t.Errorf("removeManifestsFromIndex() = %v, want %v", got, tt.want)
			}
		})
	}
}

func Test_removeManifests_reportedRemovals(t *testing.T) {
	missing := digest.FromString("not in the index")
	tests := []struct {
		name        string
		manifests   []ocispec.Descriptor
		remove      []digest.Digest
		want        []ocispec.Descriptor
		wantRemoved []digest.Digest
		wantErr     string
	}{
		{
			name:        "report removals in the order given",
			manifests:   []ocispec.Descriptor{A, B, C},
			remove:      []digest.Digest{C.Digest, A.Digest, B.Digest},
			want:        []ocispec.Descriptor{},
			wantRemoved: []digest.Digest{C.Digest, A.Digest, B.Digest},
		},
		{
			name:        "report a repeated digest once",
			manifests:   []ocispec.Descriptor{A, B, C},
			remove:      []digest.Digest{C.Digest, A.Digest, C.Digest},
			want:        []ocispec.Descriptor{B},
			wantRemoved: []digest.Digest{C.Digest, A.Digest},
		},
		{
			name:      "report nothing when a digest does not exist in the index",
			manifests: []ocispec.Descriptor{A, B, C},
			remove:    []digest.Digest{A.Digest, B.Digest, C.Digest, missing},
			wantErr:   missing.String() + " does not exist in the index test",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var opts updateOptions
			opts.Reference = "test"
			for _, d := range tt.remove {
				opts.removeArguments = append(opts.removeArguments, d.String())
			}
			handler := &testUpdateDisplayStatus{}
			got, err := removeManifests(handler, newEntries(tt.manifests), nil, opts)
			if tt.wantErr != "" {
				if err == nil || err.Error() != tt.wantErr {
					t.Fatalf("removeManifests() error = %v, want %q", err, tt.wantErr)
				}
			} else if err != nil {
				t.Fatalf("removeManifests() error = %v", err)
			}
			if !reflect.DeepEqual(got, newEntries(tt.want)) {
				t.Errorf("removeManifests() = %v, want %v", got, tt.want)
			}
			if !reflect.DeepEqual(handler.removed, tt.wantRemoved) {
				t.Errorf("reported removals = %v, want %v", handler.removed, tt.wantRemoved)
			}
		})
	}
}

func Test_fetchIndex(t *testing.T) {
	testContext := context.Background()
	tests := []struct {
		name      string
		ctx       context.Context
		handler   status.ManifestIndexUpdateHandler
		target    oras.ReadOnlyTarget
		reference string
		want      ocispec.Index
		wantErr   bool
	}{
		{
			name:      "OnFetching error",
			ctx:       testContext,
			handler:   &testUpdateDisplayStatus{onFetchingError: true},
			target:    NewTestReadOnlyTarget("index"),
			reference: "test",
			want:      ocispec.Index{},
			wantErr:   true,
		},
		{
			name:      "OnFetched error",
			ctx:       testContext,
			handler:   &testUpdateDisplayStatus{onFetchedError: true},
			target:    NewTestReadOnlyTarget("index"),
			reference: "test",
			want:      ocispec.Index{},
			wantErr:   true,
		},
		{
			name:      "Unmarshall error",
			ctx:       testContext,
			handler:   &testUpdateDisplayStatus{},
			target:    NewTestReadOnlyTarget("index"),
			reference: "test",
			want:      ocispec.Index{},
			wantErr:   true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, _, err := fetchIndex(tt.ctx, tt.handler, tt.target, tt.reference)
			if (err != nil) != tt.wantErr {
				t.Errorf("fetchIndex() error = %v, wantErr %v", err, tt.wantErr)
				return
			}
			if !reflect.DeepEqual(got, tt.want) {
				t.Errorf("fetchIndex() = %v, want %v", got, tt.want)
			}
		})
	}
}

func Test_mergeIndexes(t *testing.T) {
	testContext := context.Background()
	tests := []struct {
		name           string
		ctx            context.Context
		displayStatus  status.ManifestIndexUpdateHandler
		manifests      []ocispec.Descriptor
		target         oras.ReadOnlyTarget
		mergeArguments []string
		want           []ocispec.Descriptor
		wantErr        bool
	}{
		{
			name:           "OnFetching error",
			ctx:            testContext,
			displayStatus:  &testUpdateDisplayStatus{onFetchingError: true},
			manifests:      []ocispec.Descriptor{},
			target:         NewTestReadOnlyTarget("index"),
			mergeArguments: []string{"test"},
			want:           nil,
			wantErr:        true,
		},
		{
			name:           "OnFetched error",
			ctx:            testContext,
			displayStatus:  &testUpdateDisplayStatus{onFetchedError: true},
			manifests:      []ocispec.Descriptor{},
			target:         NewTestReadOnlyTarget("index"),
			mergeArguments: []string{"test"},
			want:           nil,
			wantErr:        true,
		},
		{
			name:           "unmarshall error",
			ctx:            testContext,
			displayStatus:  &testUpdateDisplayStatus{},
			manifests:      []ocispec.Descriptor{},
			target:         NewTestReadOnlyTarget("index"),
			mergeArguments: []string{"test"},
			want:           nil,
			wantErr:        true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := mergeIndexes(tt.ctx, tt.displayStatus, newEntries(tt.manifests), tt.target, tt.mergeArguments)
			if (err != nil) != tt.wantErr {
				t.Errorf("mergeIndexes() error = %v, wantErr %v", err, tt.wantErr)
				return
			}
			if !reflect.DeepEqual(got, newEntries(tt.want)) {
				t.Errorf("mergeIndexes() = %v, want %v", got, tt.want)
			}
		})
	}
}

func Test_updateCmd_invalidExtraTag(t *testing.T) {
	cmd := updateCmd()
	cmd.SetArgs([]string{
		"localhost:5000/hello:v1",
		"--add", "linux-amd64",
		"--tag", "",
	})

	err := cmd.Execute()
	if err == nil || err.Error() != "empty extra tag" {
		t.Fatalf("got %v, want empty extra tag error", err)
	}
}

type testIndexTarget struct {
	content   []byte
	mediaType string
}

func (t *testIndexTarget) Exists(_ context.Context, _ ocispec.Descriptor) (bool, error) {
	return true, nil
}

func (t *testIndexTarget) Fetch(_ context.Context, _ ocispec.Descriptor) (io.ReadCloser, error) {
	return io.NopCloser(bytes.NewReader(t.content)), nil
}

func (t *testIndexTarget) Resolve(_ context.Context, _ string) (ocispec.Descriptor, error) {
	return ocispec.Descriptor{
		MediaType: t.mediaType,
		Digest:    digest.FromBytes(t.content),
		Size:      int64(len(t.content)),
	}, nil
}

func Test_fetchIndex_mediaType(t *testing.T) {
	tests := []struct {
		name          string
		body          string
		descMediaType string
		want          string
	}{
		{
			name:          "body carries mediaType",
			body:          `{"schemaVersion":2,"mediaType":"application/vnd.oci.image.index.v1+json","manifests":[]}`,
			descMediaType: ocispec.MediaTypeImageIndex,
			want:          ocispec.MediaTypeImageIndex,
		},
		{
			name:          "body omits mediaType",
			body:          `{"schemaVersion":2,"manifests":[]}`,
			descMediaType: ocispec.MediaTypeImageIndex,
			want:          ocispec.MediaTypeImageIndex,
		},
		{
			name:          "docker manifest list is preserved",
			body:          `{"schemaVersion":2,"mediaType":"application/vnd.docker.distribution.manifest.list.v2+json","manifests":[]}`,
			descMediaType: docker.MediaTypeManifestList,
			want:          docker.MediaTypeManifestList,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			target := &testIndexTarget{content: []byte(tt.body), mediaType: tt.descMediaType}
			got, _, err := fetchIndex(context.Background(), &testUpdateDisplayStatus{}, target, "test")
			if err != nil {
				t.Fatalf("fetchIndex() error = %v", err)
			}
			if got.MediaType != tt.want {
				t.Errorf("fetchIndex() MediaType = %q, want %q", got.MediaType, tt.want)
			}
		})
	}
}

func Test_updateAnnotations(t *testing.T) {
	tests := []struct {
		name        string
		mediaType   string
		existing    map[string]string
		annotations map[string]string
		removed     []string
		want        map[string]string
		wantErr     bool
	}{
		{
			name:        "index without annotations",
			mediaType:   ocispec.MediaTypeImageIndex,
			annotations: map[string]string{"version": "v2"},
			want:        map[string]string{"version": "v2"},
		},
		{
			name:        "overwrite, add and preserve",
			mediaType:   ocispec.MediaTypeImageIndex,
			existing:    map[string]string{"version": "v1", "source": "ci"},
			annotations: map[string]string{"version": "v2", "channel": "stable"},
			want:        map[string]string{"version": "v2", "source": "ci", "channel": "stable"},
		},
		{
			name:        "empty value is kept",
			mediaType:   ocispec.MediaTypeImageIndex,
			existing:    map[string]string{"version": "v1"},
			annotations: map[string]string{"version": ""},
			want:        map[string]string{"version": ""},
		},
		{
			name:        "no annotations requested",
			mediaType:   ocispec.MediaTypeImageIndex,
			existing:    map[string]string{"version": "v1"},
			annotations: map[string]string{},
			want:        map[string]string{"version": "v1"},
		},
		{
			name:        "set and remove",
			mediaType:   ocispec.MediaTypeImageIndex,
			existing:    map[string]string{"version": "v1", "source": "ci"},
			annotations: map[string]string{"version": "v2"},
			removed:     []string{"source"},
			want:        map[string]string{"version": "v2"},
		},
		{
			name:      "remove a missing annotation",
			mediaType: ocispec.MediaTypeImageIndex,
			existing:  map[string]string{"version": "v1"},
			removed:   []string{"version", "source"},
			want:      map[string]string{"version": "v1"},
			wantErr:   true,
		},
		{
			name:      "remove from a docker manifest list",
			mediaType: docker.MediaTypeManifestList,
			removed:   []string{"version"},
			wantErr:   true,
		},
		{
			name:        "docker manifest list without annotations requested",
			mediaType:   docker.MediaTypeManifestList,
			annotations: map[string]string{},
		},
		{
			name:        "docker manifest list",
			mediaType:   docker.MediaTypeManifestList,
			annotations: map[string]string{"version": "v2"},
			wantErr:     true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			index := ocispec.Index{MediaType: tt.mediaType, Annotations: tt.existing}
			opts := option.AnnotationUpdate{
				Annotation:         option.Annotation{Annotations: map[string]map[string]string{option.AnnotationManifest: tt.annotations}},
				RemovedAnnotations: tt.removed,
			}
			if err := updateAnnotations(&index, &opts); (err != nil) != tt.wantErr {
				t.Fatalf("updateAnnotations() error = %v, wantErr %v", err, tt.wantErr)
			}
			if !reflect.DeepEqual(index.Annotations, tt.want) {
				t.Errorf("updateAnnotations() annotations = %v, want %v", index.Annotations, tt.want)
			}
		})
	}
}

func Test_updateCmd_invalidHeader(t *testing.T) {
	cmd := updateCmd()
	cmd.SetArgs([]string{
		"localhost:5000/hello:v1",
		"--add", "linux-amd64",
		"--header", "invalid",
	})

	err := cmd.Execute()
	if err == nil || err.Error() != `invalid header: "invalid"` {
		t.Fatalf("got %v, want invalid header error", err)
	}
}

func Test_updateCmd_artifactTypeNonOCI(t *testing.T) {
	layoutDir := t.TempDir()
	store, err := oci.New(layoutDir)
	if err != nil {
		t.Fatalf("oci.New() error = %v", err)
	}
	listBytes := []byte(`{"schemaVersion":2,"mediaType":"application/vnd.docker.distribution.manifest.list.v2+json","manifests":[]}`)
	desc := content.NewDescriptorFromBytes(docker.MediaTypeManifestList, listBytes)
	if err := store.Push(t.Context(), desc, bytes.NewReader(listBytes)); err != nil {
		t.Fatalf("store.Push() error = %v", err)
	}
	if err := store.Tag(t.Context(), desc, "v1"); err != nil {
		t.Fatalf("store.Tag() error = %v", err)
	}

	cmd := updateCmd()
	cmd.SetOut(io.Discard)
	cmd.SetErr(io.Discard)
	cmd.SetArgs([]string{
		"--oci-layout", layoutDir + ":v1",
		"--artifact-type", "application/vnd.example.v1",
	})

	err = cmd.Execute()
	if err == nil {
		t.Fatal("updateCmd() succeeded on Docker manifest list with --artifact-type, want error")
	}
	if !strings.Contains(err.Error(), "does not support artifact type") {
		t.Errorf("updateCmd() error = %q, want message containing %q", err.Error(), "does not support artifact type")
	}
}

func Test_setArtifactType(t *testing.T) {
	tests := []struct {
		name         string
		mediaType    string
		existing     string
		artifactType string
		want         string
		wantErr      bool
	}{
		{
			name:         "set on OCI index",
			mediaType:    ocispec.MediaTypeImageIndex,
			artifactType: "application/vnd.example.v1",
			want:         "application/vnd.example.v1",
		},
		{
			name:         "clear on OCI index",
			mediaType:    ocispec.MediaTypeImageIndex,
			existing:     "application/vnd.example.v1",
			artifactType: "",
			want:         "",
		},
		{
			name:         "reject set on docker manifest list",
			mediaType:    docker.MediaTypeManifestList,
			artifactType: "application/vnd.example.v1",
			wantErr:      true,
		},
		{
			name:         "reject clear on docker manifest list",
			mediaType:    docker.MediaTypeManifestList,
			artifactType: "",
			wantErr:      true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			index := ocispec.Index{MediaType: tt.mediaType, ArtifactType: tt.existing}
			if err := setArtifactType(&index, tt.artifactType); (err != nil) != tt.wantErr {
				t.Fatalf("setArtifactType() error = %v, wantErr %v", err, tt.wantErr)
			}
			if index.ArtifactType != tt.want {
				t.Errorf("setArtifactType() ArtifactType = %q, want %q", index.ArtifactType, tt.want)
			}
		})
	}
}

func Test_updateCmd_repeatedTagListedOnce(t *testing.T) {
	ctx := t.Context()
	layoutDir := filepath.Join(t.TempDir(), "layout")
	store, err := oci.New(layoutDir)
	if err != nil {
		t.Fatal(err)
	}
	indexBytes := []byte(`{"schemaVersion":2,"mediaType":"application/vnd.oci.image.index.v1+json","manifests":[]}`)
	desc, err := oras.TagBytes(ctx, store, ocispec.MediaTypeImageIndex, indexBytes, "v1")
	if err != nil {
		t.Fatalf("failed to tag index %s: %v", desc.Digest, err)
	}

	var out bytes.Buffer
	cmd := updateCmd()
	cmd.SetContext(ctx)
	cmd.SetOut(&out)
	cmd.SetArgs([]string{"--oci-layout", layoutDir + ":v1", "--annotation", "key=val", "--tag", "v2", "--tag", "v2", "--tag", "v1"})
	if err := cmd.Execute(); err != nil {
		t.Fatalf("update command error = %v", err)
	}
	for _, tag := range []string{"v1", "v2"} {
		if got := strings.Count(out.String(), "Tagged "+tag+"\n"); got > 1 {
			t.Errorf("tag %q reported %d times, want at most 1; output:\n%s", tag, got, out.String())
		}
	}
	if !strings.Contains(out.String(), "Tagged v2\n") {
		t.Errorf("tag v2 not reported; output:\n%s", out.String())
	}
}
