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
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/opencontainers/go-digest"
	"github.com/opencontainers/image-spec/specs-go"
	ocispec "github.com/opencontainers/image-spec/specs-go/v1"
	"github.com/oras-project/oras-go/v3"
	"github.com/oras-project/oras-go/v3/content"
	"github.com/oras-project/oras-go/v3/content/memory"
	"github.com/oras-project/oras-go/v3/content/oci"
	"github.com/oras-project/oras-go/v3/errdef"
	"github.com/oras-project/oras-go/v3/registry/remote"
	"github.com/oras-project/oras-go/v3/registry/remote/errcode"
	"github.com/sirupsen/logrus"
	logrustest "github.com/sirupsen/logrus/hooks/test"
	"oras.land/oras/cmd/oras/internal/display/displaytest"
	"oras.land/oras/cmd/oras/internal/display/metadata"
	"oras.land/oras/cmd/oras/internal/display/status"
	oerrors "oras.land/oras/cmd/oras/internal/errors"
	"oras.land/oras/internal/docker"
	"oras.land/oras/internal/manifestutil"
)

func TestParseArtifactReferences(t *testing.T) {
	tests := []struct {
		name     string
		input    string
		wantRepo string
		wantTags []string
		wantErr  bool
	}{
		// Valid cases
		{
			name:     "valid reference with single tag",
			input:    "localhost:5000/repo:v1",
			wantRepo: "localhost:5000/repo",
			wantTags: []string{"v1"},
			wantErr:  false,
		},
		{
			name:     "valid reference with multiple tags",
			input:    "localhost:5000/repo:v1,v2,v3",
			wantRepo: "localhost:5000/repo",
			wantTags: []string{"v1", "v2", "v3"},
			wantErr:  false,
		},
		{
			name:     "repeated tags are listed once",
			input:    "localhost:5000/repo:v1,v2,v1,v2",
			wantRepo: "localhost:5000/repo",
			wantTags: []string{"v1", "v2"},
			wantErr:  false,
		},
		{
			name:     "complex repository path",
			input:    "localhost:5000/org/team/project:v1,v2",
			wantRepo: "localhost:5000/org/team/project",
			wantTags: []string{"v1", "v2"},
			wantErr:  false,
		},
		{
			name:     "reference without tag",
			input:    "localhost:5000/repo",
			wantRepo: "localhost:5000/repo",
			wantTags: nil,
			wantErr:  false,
		},
		{
			name:     "reference with empty tag",
			input:    "localhost:5000/repo:",
			wantRepo: "localhost:5000/repo",
			wantTags: nil,
			wantErr:  false,
		},
		{
			name:     "valid tag with allowed characters",
			input:    "localhost:5000/repo:v1.0-beta_1",
			wantRepo: "localhost:5000/repo",
			wantTags: []string{"v1.0-beta_1"},
			wantErr:  false,
		},
		// Invalid cases
		{
			name:     "empty reference",
			input:    "",
			wantRepo: "",
			wantTags: nil,
			wantErr:  true,
		},
		{
			name:     "empty tag in middle of list",
			input:    "localhost:5000/repo:v1,,v2",
			wantRepo: "localhost:5000/repo",
			wantTags: []string{},
			wantErr:  true,
		},
		{
			name:     "empty first tag with valid second tag",
			input:    "localhost:5000/repo:,v1",
			wantRepo: "localhost:5000/repo",
			wantTags: []string{},
			wantErr:  true,
		},
		{
			name:     "multiple empty tags",
			input:    "localhost:5000/repo:,,",
			wantRepo: "localhost:5000/repo",
			wantTags: []string{},
			wantErr:  true,
		},
		{
			name:     "digest reference not supported",
			input:    "localhost:5000/repo@sha256:a948904f2f0f479b8f8197694b30184b0d2ed1c1cd2a1ec0fb85d299a192a447",
			wantRepo: "",
			wantTags: nil,
			wantErr:  true,
		},
		{
			name:     "digest with additional tags",
			input:    "localhost:5000/repo@sha256:a948904f2f0f479b8f8197694b30184b0d2ed1c1cd2a1ec0fb85d299a192a447,v1",
			wantRepo: "",
			wantTags: nil,
			wantErr:  true,
		},
		{
			name:     "invalid tag format with special chars",
			input:    "localhost:5000/repo:valid,invalid!tag",
			wantRepo: "",
			wantTags: nil,
			wantErr:  true,
		},
		{
			name:     "no repository and tag specified",
			input:    "localhost:5000",
			wantRepo: "",
			wantTags: nil,
			wantErr:  true,
		},
		{
			name:     "no repository specified",
			input:    "localhost:5000:v1",
			wantRepo: "",
			wantTags: nil,
			wantErr:  true,
		},
		{
			name:     "invalid repository format with space",
			input:    "localhost:5000/repo space:v1",
			wantRepo: "",
			wantTags: nil,
			wantErr:  true,
		},
		{
			name:     "invalid tag starting with non-word character",
			input:    "localhost:5000/repo:.invalid",
			wantRepo: "",
			wantTags: nil,
			wantErr:  true,
		},
		{
			name:     "malformed reference with multiple colons",
			input:    "localhost:5000:abc/repo:v1",
			wantRepo: "",
			wantTags: nil,
			wantErr:  true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			repository, references, err := parseArtifactReferences(tt.input)

			// Check error expectation
			if tt.wantErr {
				if err == nil {
					t.Errorf("expected error but got nil")
				}
				return
			}

			if err != nil {
				t.Errorf("unexpected error: %v", err)
				return
			}

			// Validate results
			if repository != tt.wantRepo {
				t.Errorf("expected repository %q, got %q", tt.wantRepo, repository)
			}
			if !reflect.DeepEqual(references, tt.wantTags) {
				t.Errorf("expected references %v, got %v", tt.wantTags, references)
			}
		})
	}
}

// backupTestSources returns a function that returns src for every repository.
func backupTestSources(src oras.ReadOnlyGraphTarget) func(string) (oras.ReadOnlyGraphTarget, error) {
	return func(string) (oras.ReadOnlyGraphTarget, error) {
		return src, nil
	}
}

func newBackupTestSource(t *testing.T) oras.GraphTarget {
	t.Helper()
	src := memory.New()
	desc, err := oras.PackManifest(context.Background(), src, oras.PackManifestVersion1_1, "application/example", oras.PackManifestOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if err := src.Tag(context.Background(), desc, "v1"); err != nil {
		t.Fatal(err)
	}
	return src
}

// newBackupTestFetchFailureSource resolves tags but fails to fetch content.
// The artifact is distinct from newBackupTestSource so a prior repository
// cannot satisfy the copy from blobs already in the destination.
func newBackupTestFetchFailureSource(t *testing.T) oras.ReadOnlyGraphTarget {
	t.Helper()
	src := memory.New()
	desc, err := oras.PackManifest(context.Background(), src, oras.PackManifestVersion1_1, "application/example.fail", oras.PackManifestOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if err := src.Tag(context.Background(), desc, "v1"); err != nil {
		t.Fatal(err)
	}
	return failDigestSource{ReadOnlyGraphTarget: src, digest: desc.Digest}
}

func Test_doBackup_handlerCalls(t *testing.T) {
	ctx := context.Background()
	dstRoot := t.TempDir()
	dst, err := oci.New(dstRoot)
	if err != nil {
		t.Fatal(err)
	}
	opts := &backupOptions{output: dstRoot, outputFormat: outputFormatDir, sources: []backupSource{{repository: "example", tags: []string{"v1"}}}}
	recorder := &displaytest.CallRecorder{}
	statusHandler := &displaytest.RecordingBackupStatusHandler{Recorder: recorder}
	metadataHandler := &displaytest.RecordingBackupMetadataHandler{Recorder: recorder}

	if err := doBackup(ctx, opts, logrus.New(), backupTestSources(newBackupTestSource(t)), dst, dstRoot, time.Now(), statusHandler, metadataHandler); err != nil {
		t.Fatal(err)
	}

	calls := recorder.Snapshot()
	if len(calls) < 5 {
		t.Fatalf("handler calls = %v, want at least 5", calls)
	}
	if got, want := calls[:3], []string{"OnBackupStarted", "OnRepositoryStarted", "OnTagsFound"}; !reflect.DeepEqual(got, want) {
		t.Errorf("first handler calls = %v, want %v", got, want)
	}
	if got, want := calls[len(calls)-3:], []string{"OnArtifactPulled", "OnRepositoryCompleted", "OnBackupCompleted"}; !reflect.DeepEqual(got, want) {
		t.Errorf("last handler calls = %v, want %v", got, want)
	}
}

func Test_doBackup_storesFullReference(t *testing.T) {
	ctx := context.Background()
	dstRoot := t.TempDir()
	dst, err := oci.New(dstRoot)
	if err != nil {
		t.Fatal(err)
	}
	opts := &backupOptions{output: dstRoot, outputFormat: outputFormatDir, sources: []backupSource{{repository: "localhost:5000/example", tags: []string{"v1"}}}}
	recorder := &displaytest.CallRecorder{}
	statusHandler := &displaytest.RecordingBackupStatusHandler{Recorder: recorder}
	metadataHandler := &displaytest.RecordingBackupMetadataHandler{Recorder: recorder}

	if err := doBackup(ctx, opts, logrus.New(), backupTestSources(newBackupTestSource(t)), dst, dstRoot, time.Now(), statusHandler, metadataHandler); err != nil {
		t.Fatal(err)
	}

	indexBytes, err := os.ReadFile(filepath.Join(dstRoot, "index.json"))
	if err != nil {
		t.Fatal(err)
	}
	var index ocispec.Index
	if err := json.Unmarshal(indexBytes, &index); err != nil {
		t.Fatal(err)
	}
	if len(index.Manifests) != 1 {
		t.Fatalf("index.json has %d manifests, want 1", len(index.Manifests))
	}
	annotations := index.Manifests[0].Annotations
	if got, want := annotations[ocispec.AnnotationRefName], "localhost:5000/example:v1"; got != want {
		t.Errorf("%s = %q, want %q", ocispec.AnnotationRefName, got, want)
	}
	if title, ok := annotations[ocispec.AnnotationTitle]; ok {
		t.Errorf("%s = %q, want no title annotation", ocispec.AnnotationTitle, title)
	}
}

func Test_doBackup_replacesTagOnlyEntry(t *testing.T) {
	ctx := context.Background()
	dstRoot := t.TempDir()
	dst, err := oci.New(dstRoot)
	if err != nil {
		t.Fatal(err)
	}
	// simulate an output written by an earlier version, which stored only the tag
	src := newBackupTestSource(t)
	if err := oras.CopyGraph(ctx, src, dst, mustResolve(t, src, "v1"), oras.DefaultCopyGraphOptions); err != nil {
		t.Fatal(err)
	}
	if err := dst.Tag(ctx, mustResolve(t, src, "v1"), "v1"); err != nil {
		t.Fatal(err)
	}

	opts := &backupOptions{output: dstRoot, outputFormat: outputFormatDir, sources: []backupSource{{repository: "localhost:5000/example", tags: []string{"v1"}}}}
	recorder := &displaytest.CallRecorder{}
	statusHandler := &displaytest.RecordingBackupStatusHandler{Recorder: recorder}
	metadataHandler := &displaytest.RecordingBackupMetadataHandler{Recorder: recorder}
	if err := doBackup(ctx, opts, logrus.New(), backupTestSources(src), dst, dstRoot, time.Now(), statusHandler, metadataHandler); err != nil {
		t.Fatal(err)
	}

	var refs []string
	if err := dst.Tags(ctx, "", func(tags []string) error {
		refs = append(refs, tags...)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if want := []string{"localhost:5000/example:v1"}; !reflect.DeepEqual(refs, want) {
		t.Errorf("references in backup = %v, want %v", refs, want)
	}
}

func mustResolve(t *testing.T, target oras.ReadOnlyTarget, ref string) ocispec.Descriptor {
	t.Helper()
	desc, err := target.Resolve(context.Background(), ref)
	if err != nil {
		t.Fatal(err)
	}
	return desc
}

func Test_doBackup_tagsFoundError(t *testing.T) {
	ctx := context.Background()
	dstRoot := t.TempDir()
	dst, err := oci.New(dstRoot)
	if err != nil {
		t.Fatal(err)
	}
	opts := &backupOptions{output: dstRoot, outputFormat: outputFormatDir, sources: []backupSource{{repository: "example", tags: []string{"v1"}}}}
	wantErr := errors.New("tags found failed")
	recorder := &displaytest.CallRecorder{}
	statusHandler := &displaytest.RecordingBackupStatusHandler{Recorder: recorder}
	metadataHandler := &displaytest.RecordingBackupMetadataHandler{Recorder: recorder, TagsFoundErr: wantErr}

	err = doBackup(ctx, opts, logrus.New(), backupTestSources(newBackupTestSource(t)), dst, dstRoot, time.Now(), statusHandler, metadataHandler)
	if !errors.Is(err, wantErr) {
		t.Fatalf("doBackup() error = %v, want %v", err, wantErr)
	}
	calls := recorder.Snapshot()
	if !slices.Contains(calls, "OnArtifactPulled") || !slices.Contains(calls, "OnRepositoryCompleted") {
		t.Errorf("handler calls = %v, want the backup to continue after the print error", calls)
	}
	if slices.Contains(calls, "OnBackupCompleted") {
		t.Errorf("handler calls = %v, want no OnBackupCompleted after a print error", calls)
	}
}

func Test_doBackup_printErrorKeepsTarArchive(t *testing.T) {
	for _, tt := range []struct {
		name    string
		handler func(err error) *displaytest.RecordingBackupMetadataHandler
	}{
		{"repository started", func(err error) *displaytest.RecordingBackupMetadataHandler {
			return &displaytest.RecordingBackupMetadataHandler{Recorder: &displaytest.CallRecorder{}, RepositoryStartedErr: err}
		}},
		{"tags found", func(err error) *displaytest.RecordingBackupMetadataHandler {
			return &displaytest.RecordingBackupMetadataHandler{Recorder: &displaytest.CallRecorder{}, TagsFoundErr: err}
		}},
		{"artifact pulled", func(err error) *displaytest.RecordingBackupMetadataHandler {
			return &displaytest.RecordingBackupMetadataHandler{Recorder: &displaytest.CallRecorder{}, ArtifactPulledErr: err}
		}},
		{"repository completed", func(err error) *displaytest.RecordingBackupMetadataHandler {
			return &displaytest.RecordingBackupMetadataHandler{Recorder: &displaytest.CallRecorder{}, RepositoryCompletedErr: err}
		}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			dstRoot := t.TempDir()
			dst, err := oci.New(dstRoot)
			if err != nil {
				t.Fatal(err)
			}
			output := filepath.Join(t.TempDir(), "backup.tar")
			opts := &backupOptions{output: output, outputFormat: outputFormatTar, sources: []backupSource{
				{repository: "localhost:5000/a", tags: []string{"v1"}},
				{repository: "localhost:5000/b", tags: []string{"v1"}},
			}}
			wantErr := errors.New("print failed")
			metadataHandler := tt.handler(wantErr)
			err = doBackup(context.Background(), opts, logrus.New(), backupTestSources(newBackupTestSource(t)), dst, dstRoot, time.Now(),
				&displaytest.RecordingBackupStatusHandler{Recorder: metadataHandler.Recorder}, metadataHandler)
			if !errors.Is(err, wantErr) {
				t.Fatalf("doBackup() error = %v, want %v", err, wantErr)
			}
			if fi, err := os.Stat(output); err != nil || fi.Size() == 0 {
				t.Fatalf("tar archive %s was not kept: %v", output, err)
			}
			backup, err := oci.NewFromTar(context.Background(), output)
			if err != nil {
				t.Fatal(err)
			}
			for _, ref := range []string{"localhost:5000/a:v1", "localhost:5000/b:v1"} {
				if _, err := backup.Resolve(context.Background(), ref); err != nil {
					t.Errorf("%s is missing from the backup: %v", ref, err)
				}
			}
		})
	}
}

// newBackupPlatformSource returns a source that lists its tags:
//   - "v1": an index of a linux/amd64 and a linux/arm64 manifest
//   - "v2": an index of the amd64 manifest only
//   - "v3": an artifact with no platform
//   - "v4": an index whose children have no platform
//   - "v5": an image manifest whose config says linux/arm64
func newBackupPlatformSource(t *testing.T) (src *oci.Store, amd64, arm64 ocispec.Descriptor) {
	t.Helper()
	ctx := context.Background()
	src, err := oci.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	pack := func(artifactType, arch string) ocispec.Descriptor {
		desc, err := oras.PackManifest(ctx, src, oras.PackManifestVersion1_1, artifactType, oras.PackManifestOptions{})
		if err != nil {
			t.Fatal(err)
		}
		if arch != "" {
			desc.Platform = &ocispec.Platform{OS: "linux", Architecture: arch}
		}
		return desc
	}
	tag := func(desc ocispec.Descriptor, tag string) {
		if err := src.Tag(ctx, desc, tag); err != nil {
			t.Fatal(err)
		}
	}
	index := func(manifests ...ocispec.Descriptor) ocispec.Descriptor {
		indexBytes, err := json.Marshal(ocispec.Index{
			Versioned: specs.Versioned{SchemaVersion: 2},
			MediaType: ocispec.MediaTypeImageIndex,
			Manifests: manifests,
		})
		if err != nil {
			t.Fatal(err)
		}
		desc, err := oras.PushBytes(ctx, src, ocispec.MediaTypeImageIndex, indexBytes)
		if err != nil {
			t.Fatal(err)
		}
		return desc
	}
	amd64 = pack("application/example.amd64", "amd64")
	arm64 = pack("application/example.arm64", "arm64")
	tag(index(amd64, arm64), "v1")
	tag(index(amd64), "v2")
	tag(pack("application/example.noplatform", ""), "v3")
	tag(index(pack("application/example.part1", ""), pack("application/example.part2", "")), "v4")

	configDesc, err := oras.PushBytes(ctx, src, ocispec.MediaTypeImageConfig, []byte(`{"os":"linux","architecture":"arm64"}`))
	if err != nil {
		t.Fatal(err)
	}
	image, err := oras.PackManifest(ctx, src, oras.PackManifestVersion1_1, "", oras.PackManifestOptions{ConfigDescriptor: &configDesc})
	if err != nil {
		t.Fatal(err)
	}
	tag(image, "v5")
	return src, amd64, arm64
}

func Test_doBackup_platform(t *testing.T) {
	ctx := context.Background()

	run := func(t *testing.T, src oras.GraphTarget, opts *backupOptions, logger logrus.FieldLogger) (*oci.Store, error) {
		t.Helper()
		dstRoot := t.TempDir()
		dst, err := oci.New(dstRoot)
		if err != nil {
			t.Fatal(err)
		}
		opts.output = dstRoot
		opts.outputFormat = outputFormatDir
		opts.sources[0].repository = "example"
		recorder := &displaytest.CallRecorder{}
		err = doBackup(ctx, opts, logger, backupTestSources(src), dst, dstRoot, time.Now(),
			&displaytest.RecordingBackupStatusHandler{Recorder: recorder},
			&displaytest.RecordingBackupMetadataHandler{Recorder: recorder})
		return dst, err
	}
	platformOpts := func(platform *ocispec.Platform, tags ...string) *backupOptions {
		opts := &backupOptions{sources: []backupSource{{tags: tags}}}
		if platform != nil {
			opts.Platforms.Platforms = []*ocispec.Platform{platform}
		}
		return opts
	}
	digestOf := func(t *testing.T, target oras.ReadOnlyTarget, ref string) digest.Digest {
		t.Helper()
		desc, err := target.Resolve(ctx, ref)
		if err != nil {
			t.Fatal(err)
		}
		return desc.Digest
	}
	arm64Platform := &ocispec.Platform{OS: "linux", Architecture: "arm64"}
	amd64Platform := &ocispec.Platform{OS: "linux", Architecture: "amd64"}
	s390xPlatform := &ocispec.Platform{OS: "linux", Architecture: "s390x"}

	t.Run("selected platform only", func(t *testing.T) {
		src, amd64, arm64 := newBackupPlatformSource(t)
		dst, err := run(t, src, platformOpts(arm64Platform, "v1"), logrus.New())
		if err != nil {
			t.Fatal(err)
		}
		if got := digestOf(t, dst, "example:v1"); got != arm64.Digest {
			t.Errorf("example:v1 digest = %v, want the arm64 manifest %v", got, arm64.Digest)
		}
		if ok, _ := dst.Exists(ctx, amd64); ok {
			t.Error("the amd64 manifest was backed up, want only the selected platform")
		}
	})

	t.Run("no platform backs up the whole index", func(t *testing.T) {
		src, amd64, arm64 := newBackupPlatformSource(t)
		dst, err := run(t, src, platformOpts(nil, "v1"), logrus.New())
		if err != nil {
			t.Fatal(err)
		}
		for _, desc := range []ocispec.Descriptor{amd64, arm64} {
			if ok, _ := dst.Exists(ctx, desc); !ok {
				t.Errorf("manifest %v was not backed up", desc.Digest)
			}
		}
	})

	t.Run("named tags without a platform are copied unchanged", func(t *testing.T) {
		src, _, _ := newBackupPlatformSource(t)
		dst, err := run(t, src, platformOpts(arm64Platform, "v3", "v4"), logrus.New())
		if err != nil {
			t.Fatal(err)
		}
		for _, tag := range []string{"v3", "v4"} {
			if got, want := digestOf(t, dst, "example:"+tag), digestOf(t, src, tag); got != want {
				t.Errorf("example:%s digest = %v, want the unchanged root %v", tag, got, want)
			}
		}
	})

	t.Run("image built for the platform", func(t *testing.T) {
		src, _, _ := newBackupPlatformSource(t)
		dst, err := run(t, src, platformOpts(arm64Platform, "v5"), logrus.New())
		if err != nil {
			t.Fatal(err)
		}
		if got, want := digestOf(t, dst, "example:v5"), digestOf(t, src, "v5"); got != want {
			t.Errorf("example:v5 digest = %v, want %v", got, want)
		}
	})

	t.Run("named tag built for another platform", func(t *testing.T) {
		for _, tag := range []string{"v1", "v5"} {
			src, _, _ := newBackupPlatformSource(t)
			_, err := run(t, src, platformOpts(s390xPlatform, tag), logrus.New())
			if !errors.Is(err, errdef.ErrNotFound) {
				t.Errorf("tag %s: doBackup() error = %v, want %v", tag, err, errdef.ErrNotFound)
			}
		}
	})

	t.Run("all tags skips only images for other platforms", func(t *testing.T) {
		src, _, arm64 := newBackupPlatformSource(t)
		logger, hook := logrustest.NewNullLogger()
		dst, err := run(t, src, platformOpts(arm64Platform), logger)
		if err != nil {
			t.Fatal(err)
		}
		if got := digestOf(t, dst, "example:v1"); got != arm64.Digest {
			t.Errorf("example:v1 digest = %v, want the arm64 manifest %v", got, arm64.Digest)
		}
		for _, tag := range []string{"v3", "v4", "v5"} {
			if got, want := digestOf(t, dst, "example:"+tag), digestOf(t, src, tag); got != want {
				t.Errorf("example:%s digest = %v, want the unchanged root %v", tag, got, want)
			}
		}
		if _, err := dst.Resolve(ctx, "example:v2"); !errors.Is(err, errdef.ErrNotFound) {
			t.Errorf("Resolve(example:v2) error = %v, want %v", err, errdef.ErrNotFound)
		}
		warned := warnings(hook)
		if len(warned) != 1 || !strings.Contains(warned[0], `"v2"`) {
			t.Errorf("warnings = %q, want one for v2", warned)
		}
	})

	t.Run("all tags built for other platforms", func(t *testing.T) {
		src, _, _ := newBackupPlatformSource(t)
		for _, tag := range []string{"v3", "v4"} {
			if err := src.Untag(ctx, tag); err != nil {
				t.Fatal(err)
			}
		}
		logger, _ := logrustest.NewNullLogger()
		_, err := run(t, src, platformOpts(s390xPlatform), logger)
		if err == nil || !strings.Contains(err.Error(), "has a manifest for the requested platform") {
			t.Fatalf("doBackup() error = %v, want no artifact matching the platform", err)
		}
	})

	t.Run("missing config blob fails instead of skipping", func(t *testing.T) {
		src, _, _ := newBackupPlatformSource(t)
		missingConfig := content.NewDescriptorFromBytes(ocispec.MediaTypeImageConfig, []byte(`{"os":"linux","architecture":"amd64"}`))
		image, err := oras.PackManifest(ctx, src, oras.PackManifestVersion1_1, "", oras.PackManifestOptions{ConfigDescriptor: &missingConfig})
		if err != nil {
			t.Fatal(err)
		}
		if err := src.Tag(ctx, image, "broken"); err != nil {
			t.Fatal(err)
		}
		logger, _ := logrustest.NewNullLogger()
		_, err = run(t, src, platformOpts(amd64Platform), logger)
		if err == nil || errors.Is(err, errPlatformMismatch) || !strings.Contains(err.Error(), `"broken"`) {
			t.Fatalf("doBackup() error = %v, want a failure for the broken tag that is not a platform mismatch", err)
		}
	})

	t.Run("platform with referrers", func(t *testing.T) {
		src, amd64, arm64 := newBackupPlatformSource(t)
		index, err := src.Resolve(ctx, "v1")
		if err != nil {
			t.Fatal(err)
		}
		attach := func(subject ocispec.Descriptor) ocispec.Descriptor {
			desc, err := oras.PackManifest(ctx, src, oras.PackManifestVersion1_1, "application/example.sbom", oras.PackManifestOptions{Subject: &subject})
			if err != nil {
				t.Fatal(err)
			}
			return desc
		}
		arm64Referrer := attach(arm64)
		amd64Referrer := attach(amd64)
		indexReferrer := attach(index)

		opts := platformOpts(arm64Platform, "v1")
		opts.includeReferrers = true
		logger, hook := logrustest.NewNullLogger()
		dst, err := run(t, src, opts, logger)
		if err != nil {
			t.Fatal(err)
		}
		if ok, _ := dst.Exists(ctx, arm64Referrer); !ok {
			t.Error("the referrer of the arm64 manifest was not backed up")
		}
		for name, desc := range map[string]ocispec.Descriptor{"amd64 manifest": amd64Referrer, "index": indexReferrer} {
			if ok, _ := dst.Exists(ctx, desc); ok {
				t.Errorf("the referrer of the %s was backed up, want only the arm64 manifest's", name)
			}
		}
		warned := warnings(hook)
		if len(warned) != 1 || !strings.Contains(warned[0], `tag "v1": 1 referrer(s) of the multi-platform index`) || !strings.Contains(warned[0], arm64.Digest.String()) {
			t.Errorf("warnings = %q, want one naming the index referrer and the arm64 manifest", warned)
		}
	})

	t.Run("attestation manifests in the index are counted", func(t *testing.T) {
		src, amd64, arm64 := newBackupPlatformSource(t)
		attestation, err := oras.PackManifest(ctx, src, oras.PackManifestVersion1_1, "application/example.attestation", oras.PackManifestOptions{})
		if err != nil {
			t.Fatal(err)
		}
		attestation.Platform = &ocispec.Platform{OS: "unknown", Architecture: "unknown"}
		attestation.Annotations = map[string]string{"vnd.docker.reference.type": attestationManifestType}
		indexBytes, err := json.Marshal(ocispec.Index{
			Versioned: specs.Versioned{SchemaVersion: 2},
			MediaType: ocispec.MediaTypeImageIndex,
			Manifests: []ocispec.Descriptor{amd64, arm64, attestation},
		})
		if err != nil {
			t.Fatal(err)
		}
		index, err := oras.PushBytes(ctx, src, ocispec.MediaTypeImageIndex, indexBytes)
		if err != nil {
			t.Fatal(err)
		}
		if err := src.Tag(ctx, index, "attested"); err != nil {
			t.Fatal(err)
		}

		opts := platformOpts(arm64Platform, "attested")
		opts.includeReferrers = true
		logger, hook := logrustest.NewNullLogger()
		if _, err := run(t, src, opts, logger); err != nil {
			t.Fatal(err)
		}
		warned := warnings(hook)
		if len(warned) != 1 || !strings.Contains(warned[0], `tag "attested": 1 attestation manifest(s) of the multi-platform index`) {
			t.Errorf("warnings = %q, want one counting the attestation manifest", warned)
		}
	})

	t.Run("no warning without --include-referrers or with the root kept", func(t *testing.T) {
		src, _, _ := newBackupPlatformSource(t)
		for _, tag := range []string{"v1", "v5"} {
			desc, err := src.Resolve(ctx, tag)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := oras.PackManifest(ctx, src, oras.PackManifestVersion1_1, "application/example.sbom", oras.PackManifestOptions{Subject: &desc}); err != nil {
				t.Fatal(err)
			}
		}
		for name, opts := range map[string]*backupOptions{
			"without --include-referrers": platformOpts(arm64Platform, "v1"),
			"image built for the platform": func() *backupOptions {
				opts := platformOpts(arm64Platform, "v5")
				opts.includeReferrers = true
				return opts
			}(),
		} {
			logger, hook := logrustest.NewNullLogger()
			if _, err := run(t, src, opts, logger); err != nil {
				t.Fatal(err)
			}
			if warned := warnings(hook); len(warned) != 0 {
				t.Errorf("%s: warnings = %q, want none", name, warned)
			}
		}
	})
}

// warnings returns the messages logged at warning level.
func warnings(hook *logrustest.Hook) []string {
	var warned []string
	for _, entry := range hook.AllEntries() {
		if entry.Level == logrus.WarnLevel {
			warned = append(warned, entry.Message)
		}
	}
	return warned
}

// noPredecessors is a source whose referrers cannot be listed.
type noPredecessors struct {
	oras.ReadOnlyGraphTarget
}

func (noPredecessors) Predecessors(context.Context, ocispec.Descriptor) ([]ocispec.Descriptor, error) {
	return nil, errors.New("referrers are not supported")
}

func Test_warnDroppedIndexReferrers_failedLookup(t *testing.T) {
	ctx := context.Background()
	src, _, arm64 := newBackupPlatformSource(t)
	index, err := src.Resolve(ctx, "v1")
	if err != nil {
		t.Fatal(err)
	}
	logger, hook := logrustest.NewNullLogger()
	logger.SetLevel(logrus.DebugLevel)
	warnDroppedIndexReferrers(ctx, noPredecessors{src}, logger, "v1", index, arm64)
	if warned := warnings(hook); len(warned) != 0 {
		t.Errorf("warnings = %q, want none", warned)
	}
	entry := hook.LastEntry()
	if entry == nil || entry.Level != logrus.DebugLevel || !strings.Contains(entry.Message, "failed to list the referrers") {
		t.Errorf("last entry = %v, want a debug message for the failed lookup", entry)
	}
}

func Test_selectPlatformRoots_replaced(t *testing.T) {
	ctx := context.Background()
	src, _, arm64 := newBackupPlatformSource(t)
	tags := []string{"v1", "v3", "v4", "v5"}
	roots := make([]ocispec.Descriptor, len(tags))
	for i, tag := range tags {
		desc, err := src.Resolve(ctx, tag)
		if err != nil {
			t.Fatal(err)
		}
		roots[i] = desc
	}
	logger, _ := logrustest.NewNullLogger()
	keptTags, keptRoots, replaced, skipped, err := selectPlatformRoots(ctx, src, tags, roots, &ocispec.Platform{OS: "linux", Architecture: "arm64"}, true, logger)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(keptTags, tags) || skipped != 0 {
		t.Fatalf("kept tags = %v, skipped = %d, want %v and 0", keptTags, skipped, tags)
	}
	if keptRoots[0].Digest != arm64.Digest {
		t.Errorf("v1 root = %v, want the arm64 manifest %v", keptRoots[0].Digest, arm64.Digest)
	}
	// Only v1's index gave way to a manifest: v3, v4 and v5 keep their roots.
	if len(replaced) != 1 || replaced["v1"].Digest != roots[0].Digest {
		t.Errorf("replaced = %v, want only v1 mapped to its index %v", replaced, roots[0].Digest)
	}
}

// newBackupMultiPlatformSource adds "v6" to newBackupPlatformSource: an index of amd64, arm64
// and s390x images, a child without a platform and attestations of the amd64 and s390x images.
func newBackupMultiPlatformSource(t *testing.T) (src *oci.Store, v6 ocispec.Index) {
	t.Helper()
	ctx := context.Background()
	src, amd64, arm64 := newBackupPlatformSource(t)
	pack := func(artifactType string) ocispec.Descriptor {
		desc, err := oras.PackManifest(ctx, src, oras.PackManifestVersion1_1, artifactType, oras.PackManifestOptions{})
		if err != nil {
			t.Fatal(err)
		}
		return desc
	}
	s390x := pack("application/example.s390x")
	s390x.Platform = &ocispec.Platform{OS: "linux", Architecture: "s390x"}
	attest := func(artifactType string, subject ocispec.Descriptor) ocispec.Descriptor {
		desc := pack(artifactType)
		desc.Platform = &ocispec.Platform{OS: "unknown", Architecture: "unknown"}
		desc.Annotations = map[string]string{
			manifestutil.DockerReferenceDigestAnnotation: subject.Digest.String(),
			"vnd.docker.reference.type":                  attestationManifestType,
		}
		return desc
	}
	v6 = ocispec.Index{
		Versioned: specs.Versioned{SchemaVersion: 2},
		MediaType: ocispec.MediaTypeImageIndex,
		Manifests: []ocispec.Descriptor{
			amd64,
			arm64,
			s390x,
			pack("application/example.noplatform"),
			attest("application/example.amd64.attestation", amd64),
			attest("application/example.s390x.attestation", s390x),
		},
	}
	// Indented, so an index rewritten with every child kept would get a new digest.
	indexBytes, err := json.MarshalIndent(v6, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	desc, err := oras.PushBytes(ctx, src, ocispec.MediaTypeImageIndex, indexBytes)
	if err != nil {
		t.Fatal(err)
	}
	if err := src.Tag(ctx, desc, "v6"); err != nil {
		t.Fatal(err)
	}
	return src, v6
}

func Test_doBackup_multiplePlatforms(t *testing.T) {
	ctx := context.Background()
	amd64Platform := &ocispec.Platform{OS: "linux", Architecture: "amd64"}
	arm64Platform := &ocispec.Platform{OS: "linux", Architecture: "arm64"}
	s390xPlatform := &ocispec.Platform{OS: "linux", Architecture: "s390x"}
	ppc64lePlatform := &ocispec.Platform{OS: "linux", Architecture: "ppc64le"}
	riscv64Platform := &ocispec.Platform{OS: "linux", Architecture: "riscv64"}

	run := func(t *testing.T, src oras.GraphTarget, opts *backupOptions, logger logrus.FieldLogger) (*oci.Store, error) {
		t.Helper()
		dstRoot := t.TempDir()
		dst, err := oci.New(dstRoot)
		if err != nil {
			t.Fatal(err)
		}
		opts.output = dstRoot
		opts.outputFormat = outputFormatDir
		opts.sources[0].repository = "example"
		recorder := &displaytest.CallRecorder{}
		err = doBackup(ctx, opts, logger, backupTestSources(src), dst, dstRoot, time.Now(),
			&displaytest.RecordingBackupStatusHandler{Recorder: recorder},
			&displaytest.RecordingBackupMetadataHandler{Recorder: recorder})
		return dst, err
	}
	platformsOpts := func(platforms []*ocispec.Platform, tags ...string) *backupOptions {
		opts := &backupOptions{sources: []backupSource{{tags: tags}}}
		opts.Platforms.Platforms = platforms
		return opts
	}
	resolve := func(t *testing.T, target oras.ReadOnlyTarget, ref string) ocispec.Descriptor {
		t.Helper()
		desc, err := target.Resolve(ctx, ref)
		if err != nil {
			t.Fatal(err)
		}
		return desc
	}
	// backedUpIndex backs up v6 with platforms and returns the stored index and the store.
	backedUpIndex := func(t *testing.T, platforms ...*ocispec.Platform) (ocispec.Index, ocispec.Index, *oci.Store) {
		t.Helper()
		src, v6 := newBackupMultiPlatformSource(t)
		dst, err := run(t, src, platformsOpts(platforms, "v6"), logrus.New())
		if err != nil {
			t.Fatal(err)
		}
		root := resolve(t, dst, "example:v6")
		if root.Digest == resolve(t, src, "v6").Digest {
			t.Fatal("example:v6 kept the original index digest, want a filtered index")
		}
		var got ocispec.Index
		if err := fetchJSON(ctx, dst, root, &got); err != nil {
			t.Fatal(err)
		}
		return v6, got, dst
	}
	digests := func(manifests []ocispec.Descriptor) []digest.Digest {
		var ds []digest.Digest
		for _, m := range manifests {
			ds = append(ds, m.Digest)
		}
		return ds
	}

	t.Run("filtered index is written", func(t *testing.T) {
		v6, got, dst := backedUpIndex(t, amd64Platform, arm64Platform)
		want := []ocispec.Descriptor{v6.Manifests[0], v6.Manifests[1], v6.Manifests[3], v6.Manifests[4]}
		if !reflect.DeepEqual(digests(got.Manifests), digests(want)) {
			t.Errorf("filtered index manifests = %v, want %v", digests(got.Manifests), digests(want))
		}
		if ok, _ := dst.Exists(ctx, v6.Manifests[2]); ok {
			t.Error("the s390x manifest was backed up, want only the selected platforms")
		}
	})

	t.Run("children without a platform are kept", func(t *testing.T) {
		v6, got, dst := backedUpIndex(t, amd64Platform, s390xPlatform)
		if !slices.ContainsFunc(got.Manifests, func(m ocispec.Descriptor) bool { return m.Digest == v6.Manifests[3].Digest }) {
			t.Errorf("filtered index manifests = %v, want the child without a platform", digests(got.Manifests))
		}
		if ok, _ := dst.Exists(ctx, v6.Manifests[3]); !ok {
			t.Error("the child without a platform was not backed up")
		}
	})

	t.Run("buildx attestations follow their subject image", func(t *testing.T) {
		v6, got, dst := backedUpIndex(t, arm64Platform, s390xPlatform)
		want := []ocispec.Descriptor{v6.Manifests[1], v6.Manifests[2], v6.Manifests[3], v6.Manifests[5]}
		if !reflect.DeepEqual(digests(got.Manifests), digests(want)) {
			t.Errorf("filtered index manifests = %v, want %v", digests(got.Manifests), digests(want))
		}
		if ok, _ := dst.Exists(ctx, v6.Manifests[4]); ok {
			t.Error("the attestation of the amd64 image was backed up without its image")
		}
	})

	t.Run("all platforms match keeps the original digest", func(t *testing.T) {
		src, _ := newBackupMultiPlatformSource(t)
		dst, err := run(t, src, platformsOpts([]*ocispec.Platform{amd64Platform, arm64Platform, s390xPlatform}, "v6"), logrus.New())
		if err != nil {
			t.Fatal(err)
		}
		if got, want := resolve(t, dst, "example:v6").Digest, resolve(t, src, "v6").Digest; got != want {
			t.Errorf("example:v6 digest = %v, want the original index %v", got, want)
		}
	})

	t.Run("one matching child stores the manifest", func(t *testing.T) {
		src, v6 := newBackupMultiPlatformSource(t)
		logger, hook := logrustest.NewNullLogger()
		dst, err := run(t, src, platformsOpts([]*ocispec.Platform{arm64Platform, ppc64lePlatform}, "v1"), logger)
		if err != nil {
			t.Fatal(err)
		}
		if got := resolve(t, dst, "example:v1").Digest; got != v6.Manifests[1].Digest {
			t.Errorf("example:v1 digest = %v, want the arm64 manifest %v", got, v6.Manifests[1].Digest)
		}
		warned := warnings(hook)
		if len(warned) != 1 || !strings.Contains(warned[0], `tag "v1" has no manifest for platform(s) [linux/ppc64le]`) {
			t.Errorf("warnings = %q, want one naming the missing platform of the named tag", warned)
		}
	})

	t.Run("listed tag is skipped and named tag fails when nothing matches", func(t *testing.T) {
		src, _ := newBackupMultiPlatformSource(t)
		platforms := []*ocispec.Platform{ppc64lePlatform, riscv64Platform}
		logger, hook := logrustest.NewNullLogger()
		dst, err := run(t, src, platformsOpts(platforms), logger)
		if err != nil {
			t.Fatal(err)
		}
		for _, tag := range []string{"v3", "v4"} {
			if got, want := resolve(t, dst, "example:"+tag).Digest, resolve(t, src, tag).Digest; got != want {
				t.Errorf("example:%s digest = %v, want the unchanged root %v", tag, got, want)
			}
		}
		for _, tag := range []string{"v1", "v2", "v5", "v6"} {
			if _, err := dst.Resolve(ctx, "example:"+tag); !errors.Is(err, errdef.ErrNotFound) {
				t.Errorf("Resolve(example:%s) error = %v, want %v", tag, err, errdef.ErrNotFound)
			}
		}
		if warned := warnings(hook); len(warned) != 4 {
			t.Errorf("warnings = %q, want one for each skipped tag", warned)
		}

		for _, tag := range []string{"v1", "v5"} {
			_, err := run(t, src, platformsOpts(platforms, tag), logrus.New())
			if !errors.Is(err, errPlatformMismatch) {
				t.Errorf("tag %s: doBackup() error = %v, want %v", tag, err, errPlatformMismatch)
			}
		}
	})

	t.Run("listed tag that partly matches is logged at debug level", func(t *testing.T) {
		src, _ := newBackupMultiPlatformSource(t)
		logger, hook := logrustest.NewNullLogger()
		logger.SetLevel(logrus.DebugLevel)
		dst, err := run(t, src, platformsOpts([]*ocispec.Platform{amd64Platform, arm64Platform}), logger)
		if err != nil {
			t.Fatal(err)
		}
		// v2 has only amd64, and v5 is an image built for arm64.
		for _, tag := range []string{"v1", "v2", "v3", "v4", "v5"} {
			if got, want := resolve(t, dst, "example:"+tag).Digest, resolve(t, src, tag).Digest; got != want {
				t.Errorf("example:%s digest = %v, want the unchanged root %v", tag, got, want)
			}
		}
		if warned := warnings(hook); len(warned) != 0 {
			t.Errorf("warnings = %q, want none", warned)
		}
		for tag, missing := range map[string]string{"v2": "linux/arm64", "v5": "linux/amd64"} {
			want := fmt.Sprintf("tag %q has no manifest for platform(s) [%s]", tag, missing)
			if !slices.ContainsFunc(hook.AllEntries(), func(entry *logrus.Entry) bool {
				return entry.Level == logrus.DebugLevel && strings.Contains(entry.Message, want)
			}) {
				t.Errorf("no debug message for %s, want one naming %s", tag, missing)
			}
		}
	})

	t.Run("named image that partly matches is backed up with a warning", func(t *testing.T) {
		src, _ := newBackupMultiPlatformSource(t)
		logger, hook := logrustest.NewNullLogger()
		dst, err := run(t, src, platformsOpts([]*ocispec.Platform{arm64Platform, ppc64lePlatform}, "v5"), logger)
		if err != nil {
			t.Fatal(err)
		}
		if got, want := resolve(t, dst, "example:v5").Digest, resolve(t, src, "v5").Digest; got != want {
			t.Errorf("example:v5 digest = %v, want the unchanged image %v", got, want)
		}
		warned := warnings(hook)
		if len(warned) != 1 || !strings.Contains(warned[0], `tag "v5" has no manifest for platform(s) [linux/ppc64le]`) {
			t.Errorf("warnings = %q, want one naming the missing platform of the named image", warned)
		}
	})

	t.Run("referrers of a filtered index are reported", func(t *testing.T) {
		src, v6 := newBackupMultiPlatformSource(t)
		attach := func(subject ocispec.Descriptor) ocispec.Descriptor {
			desc, err := oras.PackManifest(ctx, src, oras.PackManifestVersion1_1, "application/example.sbom", oras.PackManifestOptions{Subject: &subject})
			if err != nil {
				t.Fatal(err)
			}
			return desc
		}
		amd64Referrer := attach(v6.Manifests[0])
		indexReferrer := attach(resolve(t, src, "v6"))

		opts := platformsOpts([]*ocispec.Platform{amd64Platform, arm64Platform}, "v6")
		opts.includeReferrers = true
		logger, hook := logrustest.NewNullLogger()
		dst, err := run(t, src, opts, logger)
		if err != nil {
			t.Fatal(err)
		}
		if ok, _ := dst.Exists(ctx, amd64Referrer); !ok {
			t.Error("the referrer of the amd64 manifest was not backed up")
		}
		if ok, _ := dst.Exists(ctx, indexReferrer); ok {
			t.Error("the referrer of the original index was backed up")
		}
		warned := warnings(hook)
		if len(warned) != 1 || !strings.Contains(warned[0], `tag "v6": 1 referrer(s) of the multi-platform index are not backed up`) {
			t.Errorf("warnings = %q, want one naming only the index referrer", warned)
		}
	})
}

func Test_backupCmd_failedBackupToTar(t *testing.T) {
	// a registry address that refuses connections, so the backup fails after
	// the output file has been created
	srv := httptest.NewServer(http.NotFoundHandler())
	host := strings.TrimPrefix(srv.URL, "http://")
	srv.Close()

	runBackupCmd := func(t *testing.T, output string) {
		t.Helper()
		cmd := backupCmd()
		cmd.SetOut(io.Discard)
		cmd.SetErr(io.Discard)
		cmd.SetArgs([]string{"--output", output, strings.Replace(host, "127.0.0.1", "localhost", 1) + "/repo:v1"})
		if err := cmd.Execute(); err == nil {
			t.Fatal("expected the backup to fail, got no error")
		}
	}

	t.Run("output file created by the command is removed", func(t *testing.T) {
		output := filepath.Join(t.TempDir(), "backup.tar")
		runBackupCmd(t, output)
		if _, err := os.Stat(output); !os.IsNotExist(err) {
			t.Errorf("expected %s to be removed after the failed backup, stat error = %v", output, err)
		}
	})

	t.Run("existing empty output file is kept", func(t *testing.T) {
		output := filepath.Join(t.TempDir(), "backup.tar")
		if err := os.WriteFile(output, nil, 0666); err != nil {
			t.Fatal(err)
		}
		runBackupCmd(t, output)
		if _, err := os.Stat(output); err != nil {
			t.Errorf("expected the existing %s to be kept, got %v", output, err)
		}
	})

	t.Run("existing output file with content is kept", func(t *testing.T) {
		output := filepath.Join(t.TempDir(), "backup.tar")
		want := []byte("previous backup")
		if err := os.WriteFile(output, want, 0666); err != nil {
			t.Fatal(err)
		}
		runBackupCmd(t, output)
		got, err := os.ReadFile(output)
		if err != nil {
			t.Fatalf("expected the existing %s to be kept, got %v", output, err)
		}
		if string(got) != string(want) {
			t.Errorf("existing output content = %q, want %q", got, want)
		}
	})
}

func Test_doBackup_printErrorMessage(t *testing.T) {
	printErr := errors.New("print failed")
	for _, tt := range []struct {
		name    string
		handler *displaytest.RecordingBackupMetadataHandler
	}{
		{"tar exporting", &displaytest.RecordingBackupMetadataHandler{ArtifactPulledErr: printErr, TarExportingErr: printErr}},
		{"tar exported", &displaytest.RecordingBackupMetadataHandler{ArtifactPulledErr: printErr, TarExportedErr: printErr}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			dstRoot := t.TempDir()
			dst, err := oci.New(dstRoot)
			if err != nil {
				t.Fatal(err)
			}
			output := filepath.Join(t.TempDir(), "backup.tar")
			opts := &backupOptions{output: output, outputFormat: outputFormatTar, sources: []backupSource{
				{repository: "localhost:5000/a", tags: []string{"v1"}},
			}}
			tt.handler.Recorder = &displaytest.CallRecorder{}
			err = doBackup(context.Background(), opts, logrus.New(), backupTestSources(newBackupTestSource(t)), dst, dstRoot, time.Now(),
				&displaytest.RecordingBackupStatusHandler{Recorder: tt.handler.Recorder}, tt.handler)
			if err == nil || err.Error() != printErr.Error() {
				t.Errorf("doBackup() error = %v, want only %v", err, printErr)
			}
			if fi, err := os.Stat(output); err != nil || fi.Size() == 0 {
				t.Errorf("tar archive %s was not kept: %v", output, err)
			}
		})
	}
}

func Test_reportPartialBackup_printError(t *testing.T) {
	output := filepath.Join(t.TempDir(), "backup.tar")
	opts := &backupOptions{output: output, outputFormat: outputFormatTar}
	handler := &displaytest.RecordingBackupMetadataHandler{Recorder: &displaytest.CallRecorder{}, TarExportingErr: errors.New("print failed")}
	copyErr := errors.New("copy failed")
	results := []metadata.BackupRepositoryResult{
		{Repository: "localhost:5000/a", TagCount: 1},
		{Repository: "localhost:5000/b", Failed: true},
	}
	err := reportPartialBackup(t.TempDir(), opts, logrus.New(), handler, results, "localhost:5000/b", copyErr)
	if !errors.Is(err, copyErr) {
		t.Errorf("reportPartialBackup() error = %v, want %v", err, copyErr)
	}
	if err != nil && strings.Contains(err.Error(), "failed to keep") {
		t.Errorf("archive was kept but error says %q", err)
	}
	if calls := handler.Recorder.Snapshot(); !slices.Contains(calls, "OnBackupPartial") {
		t.Errorf("handler calls = %v, want OnBackupPartial", calls)
	}
	if fi, err := os.Stat(output); err != nil || fi.Size() == 0 {
		t.Errorf("tar archive %s was not kept: %v", output, err)
	}
}

func TestFinalizeBackupOutput(t *testing.T) {
	mockLogger := &mockLogger{}

	t.Run("Directory output format", func(t *testing.T) {
		tempDir := t.TempDir()
		// Create an ingest directory to ensure it gets removed
		dstRoot := filepath.Join(tempDir, "root")
		ingestDir := filepath.Join(dstRoot, "ingest")
		if err := os.MkdirAll(ingestDir, 0755); err != nil {
			t.Fatalf("Failed to create ingest dir: %v", err)
		}

		mockHandler := &mockBackupHandler{}
		opts := &backupOptions{
			outputFormat: outputFormatDir,
			output:       filepath.Join(tempDir, "output-dir"),
		}

		printErr, err := finalizeBackupOutput(dstRoot, opts, mockLogger, mockHandler)
		if printErr != nil {
			t.Errorf("Expected no print error, got: %v", printErr)
		}
		if err != nil {
			t.Errorf("Expected no error for directory output, got: %v", err)
		}

		// Ensure ingest directory was removed
		if _, err := os.Stat(ingestDir); !os.IsNotExist(err) {
			t.Errorf("Expected ingest directory to be removed")
		}

		// Verify handler methods weren't called for directory output
		if mockHandler.tarExportingCalled {
			t.Errorf("OnTarExporting should not be called for directory output")
		}
		if mockHandler.tarExportedCalled {
			t.Errorf("OnTarExported should not be called for directory output")
		}
	})

	t.Run("Tar output format", func(t *testing.T) {
		tempDir := t.TempDir()
		// Create an ingest directory to ensure it gets removed
		dstRoot := filepath.Join(tempDir, "root")
		ingestDir := filepath.Join(dstRoot, "ingest")
		if err := os.MkdirAll(ingestDir, 0755); err != nil {
			t.Fatalf("Failed to create ingest dir: %v", err)
		}

		outputPath := filepath.Join(tempDir, "output.tar")
		opts := &backupOptions{
			outputFormat: outputFormatTar,
			output:       outputPath,
		}

		mockHandler := &mockBackupHandler{}
		printErr, err := finalizeBackupOutput(dstRoot, opts, mockLogger, mockHandler)
		if printErr != nil {
			t.Errorf("Expected no print error, got: %v", printErr)
		}
		if err != nil {
			t.Fatalf("Expected no error for tar output, got: %v", err)
		}

		// Check if tar file was created
		if _, err := os.Stat(outputPath); os.IsNotExist(err) {
			t.Errorf("Expected tar file to exist at %s", outputPath)
		}

		// Verify handler methods were called for tar output
		if !mockHandler.tarExportingCalled {
			t.Errorf("OnTarExporting wasn't called")
		}
		if !mockHandler.tarExportedCalled {
			t.Errorf("OnTarExported wasn't called")
		}

		// Clean up
		if err := os.Remove(outputPath); err != nil {
			t.Logf("Failed to remove output tar file: %v", err)
		}
	})

	t.Run("Error in OnTarExporting", func(t *testing.T) {
		tempDir := t.TempDir()
		dstRoot := filepath.Join(tempDir, "root")
		ingestDir := filepath.Join(dstRoot, "ingest")
		if err := os.MkdirAll(ingestDir, 0755); err != nil {
			t.Fatalf("Failed to create ingest dir: %v", err)
		}

		opts := &backupOptions{
			outputFormat: outputFormatTar,
			output:       filepath.Join(tempDir, "error.tar"),
		}

		expectedErr := fmt.Errorf("export error")
		mockHandler := &mockBackupHandler{
			tarExportingResult: expectedErr,
		}

		printErr, err := finalizeBackupOutput(dstRoot, opts, mockLogger, mockHandler)
		if err != nil {
			t.Errorf("Expected no output error, got: %v", err)
		}
		if !errors.Is(printErr, expectedErr) {
			t.Errorf("Expected print error %v, got: %v", expectedErr, printErr)
		}
		if _, err := os.Stat(opts.output); err != nil {
			t.Errorf("Expected the tar file to be kept, got: %v", err)
		}
	})

	t.Run("Error in OnTarExported", func(t *testing.T) {
		tempDir := t.TempDir()
		dstRoot := filepath.Join(tempDir, "root")
		ingestDir := filepath.Join(dstRoot, "ingest")
		if err := os.MkdirAll(ingestDir, 0755); err != nil {
			t.Fatalf("Failed to create ingest dir: %v", err)
		}

		opts := &backupOptions{
			outputFormat: outputFormatTar,
			output:       filepath.Join(tempDir, "error.tar"),
		}

		expectedErr := fmt.Errorf("tar exported error")
		mockHandler := &mockBackupHandler{
			tarExportedResult: expectedErr,
		}

		printErr, err := finalizeBackupOutput(dstRoot, opts, mockLogger, mockHandler)
		if err != nil {
			t.Errorf("Expected no output error, got: %v", err)
		}
		if !errors.Is(printErr, expectedErr) {
			t.Errorf("Expected print error %v, got: %v", expectedErr, printErr)
		}
	})

	t.Run("Non-existent output directory", func(t *testing.T) {
		tempDir := t.TempDir()
		// Create a temporary directory that we can control
		nonExistentDir := filepath.Join(tempDir, "non-existent")

		// Make sure it doesn't exist by removing it if it does
		_ = os.RemoveAll(nonExistentDir)

		// Setup a path in a non-existent directory that should trigger mkdir
		outputPath := filepath.Join(nonExistentDir, "nested", "output.tar")

		opts := &backupOptions{
			outputFormat: outputFormatTar,
			output:       outputPath,
		}

		mockHandler := &mockBackupHandler{}
		if _, err := finalizeBackupOutput(tempDir, opts, mockLogger, mockHandler); err == nil {
			t.Errorf("Expected error for non-existent output directory, got nil")
		}
	})
}

func Test_resolveTags(t *testing.T) {
	ctx := context.Background()
	repoName := "test/repo"

	// Mock descriptors
	desc1 := ocispec.Descriptor{
		MediaType: ocispec.MediaTypeImageManifest,
		Digest:    "sha256:d5b7c742df27379894518554b73f7a3a03b4440ea435151a8b525a8d2555a0b2",
		Size:      123,
	}
	desc2 := ocispec.Descriptor{
		MediaType: ocispec.MediaTypeImageManifest,
		Digest:    "sha256:a948904f2f0f479b8f8197694b30184b0d2ed1c1cd2a1ec0fb85d299a192a447",
		Size:      456,
	}

	// test server setup
	setupServer := func(handlers map[string]http.HandlerFunc) *httptest.Server {
		mux := http.NewServeMux()
		mux.HandleFunc("/v2/", func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Docker-Distribution-Api-Version", "registry/2.0")
			w.WriteHeader(http.StatusOK)
		})
		for path, handler := range handlers {
			mux.HandleFunc(path, handler)
		}
		return httptest.NewServer(mux)
	}

	// Common manifest handler
	manifestHandler := func(desc ocispec.Descriptor) http.HandlerFunc {
		return func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", desc.MediaType)
			w.Header().Set("Docker-Content-Digest", desc.Digest.String())
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(make([]byte, desc.Size))
		}
	}

	t.Run("with specified tags", func(t *testing.T) {
		server := setupServer(map[string]http.HandlerFunc{
			fmt.Sprintf("/v2/%s/manifests/v1", repoName): manifestHandler(desc1),
			fmt.Sprintf("/v2/%s/manifests/v2", repoName): manifestHandler(desc2),
		})
		defer server.Close()

		repo, err := remote.NewRepository(strings.TrimPrefix(server.URL, "http://") + "/" + repoName)
		if err != nil {
			t.Fatalf("failed to create remote repository: %v", err)
		}
		repo.Registry.PlainHTTP = true

		tags, descs, err := resolveTags(ctx, repo, []string{"v1", "v2"})
		if err != nil {
			t.Fatalf("resolveTags() error = %v, wantErr nil", err)
		}
		if !reflect.DeepEqual(tags, []string{"v1", "v2"}) {
			t.Errorf("resolveTags() tags = %v, want %v", tags, []string{"v1", "v2"})
		}
		if len(descs) != 2 {
			t.Fatalf("resolveTags() expected 2 descriptors, got %d", len(descs))
		}
		if descs[0].Digest != desc1.Digest {
			t.Errorf("resolveTags() desc[0] digest = %v, want %v", descs[0].Digest, desc1.Digest)
		}
		if descs[1].Digest != desc2.Digest {
			t.Errorf("resolveTags() desc[1] digest = %v, want %v", descs[1].Digest, desc2.Digest)
		}
	})

	t.Run("error resolving specified tag", func(t *testing.T) {
		server := setupServer(map[string]http.HandlerFunc{
			fmt.Sprintf("/v2/%s/manifests/non-existent", repoName): func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(http.StatusNotFound)
			},
		})
		defer server.Close()

		repo, err := remote.NewRepository(strings.TrimPrefix(server.URL, "http://") + "/" + repoName)
		if err != nil {
			t.Fatalf("failed to create remote repository: %v", err)
		}
		repo.Registry.PlainHTTP = true

		_, _, err = resolveTags(ctx, repo, []string{"non-existent"})
		if wantErr := errdef.ErrNotFound; !errors.Is(err, wantErr) {
			t.Errorf("resolveTags() error = %v, wantErr %v", err, wantErr)
		}
	})

	t.Run("fetching all tags from repository", func(t *testing.T) {
		server := setupServer(map[string]http.HandlerFunc{
			fmt.Sprintf("/v2/%s/tags/list", repoName): func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{"name":"` + repoName + `","tags":["v1","v2"]}`))
			},
			fmt.Sprintf("/v2/%s/manifests/v1", repoName): manifestHandler(desc1),
			fmt.Sprintf("/v2/%s/manifests/v2", repoName): manifestHandler(desc2),
		})
		defer server.Close()

		repo, err := remote.NewRepository(strings.TrimPrefix(server.URL, "http://") + "/" + repoName)
		if err != nil {
			t.Fatalf("failed to create remote repository: %v", err)
		}
		repo.Registry.PlainHTTP = true

		tags, descs, err := resolveTags(ctx, repo, nil)
		if err != nil {
			t.Fatalf("resolveTags() error = %v, wantErr nil", err)
		}
		expectedTags := []string{"v1", "v2"}
		if !reflect.DeepEqual(tags, expectedTags) {
			t.Errorf("resolveTags() tags = %v, want %v", tags, expectedTags)
		}
		if len(descs) != 2 {
			t.Fatalf("resolveTags() expected 2 descriptors, got %d", len(descs))
		}
		if descs[0].Digest != desc1.Digest {
			t.Errorf("resolveTags() desc[0] digest = %v, want %v", descs[0].Digest, desc1.Digest)
		}
		if descs[1].Digest != desc2.Digest {
			t.Errorf("resolveTags() desc[1] digest = %v, want %v", descs[1].Digest, desc2.Digest)
		}
	})

	t.Run("error listing tags from repository", func(t *testing.T) {
		server := setupServer(map[string]http.HandlerFunc{
			fmt.Sprintf("/v2/%s/tags/list", repoName): func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(http.StatusInternalServerError)
			},
		})
		defer server.Close()

		repo, err := remote.NewRepository(strings.TrimPrefix(server.URL, "http://") + "/" + repoName)
		if err != nil {
			t.Fatalf("failed to create remote repository: %v", err)
		}
		repo.Registry.PlainHTTP = true

		_, _, err = resolveTags(ctx, repo, nil)
		if err == nil {
			t.Error("resolveTags() error = nil, wantErr not nil")
		}
	})

	t.Run("invalid tag returned by repository", func(t *testing.T) {
		badTag := "x@" + desc2.Digest.String()
		server := setupServer(map[string]http.HandlerFunc{
			fmt.Sprintf("/v2/%s/tags/list", repoName): func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{"name":"` + repoName + `","tags":["v1",` + fmt.Sprintf("%q", badTag) + `]}`))
			},
			fmt.Sprintf("/v2/%s/manifests/v1", repoName):                        manifestHandler(desc1),
			fmt.Sprintf("/v2/%s/manifests/%s", repoName, desc2.Digest.String()): manifestHandler(desc2),
		})
		defer server.Close()

		repo, err := remote.NewRepository(strings.TrimPrefix(server.URL, "http://") + "/" + repoName)
		if err != nil {
			t.Fatalf("failed to create remote repository: %v", err)
		}
		repo.Registry.PlainHTTP = true

		_, _, err = resolveSourceTags(ctx, repo, nil)
		if !errors.Is(err, errdef.ErrInvalidReference) {
			t.Errorf("resolveSourceTags() error = %v, want %v", err, errdef.ErrInvalidReference)
		}
		if got := strings.Count(err.Error(), "invalid tag"); got != 1 {
			t.Errorf("resolveSourceTags() error = %q, want \"invalid tag\" once, got %d", err.Error(), got)
		}
	})

	t.Run("error resolving one of the listed tags", func(t *testing.T) {
		server := setupServer(map[string]http.HandlerFunc{
			fmt.Sprintf("/v2/%s/tags/list", repoName): func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{"name":"` + repoName + `","tags":["v1","v2-bad"]}`))
			},
			fmt.Sprintf("/v2/%s/manifests/v1", repoName): manifestHandler(desc1),
			fmt.Sprintf("/v2/%s/manifests/v2-bad", repoName): func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(http.StatusNotFound)
			},
		})
		defer server.Close()

		repo, err := remote.NewRepository(strings.TrimPrefix(server.URL, "http://") + "/" + repoName)
		if err != nil {
			t.Fatalf("failed to create remote repository: %v", err)
		}
		repo.Registry.PlainHTTP = true

		_, _, err = resolveTags(ctx, repo, nil)
		if wantErr := errdef.ErrNotFound; !errors.Is(err, wantErr) {
			t.Errorf("resolveTags() error = %v, wantErr %v", err, wantErr)
		}
	})

	t.Run("empty tag list from repository", func(t *testing.T) {
		server := setupServer(map[string]http.HandlerFunc{
			fmt.Sprintf("/v2/%s/tags/list", repoName): func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{"name":"` + repoName + `","tags":[]}`))
			},
		})
		defer server.Close()

		repo, err := remote.NewRepository(strings.TrimPrefix(server.URL, "http://") + "/" + repoName)
		if err != nil {
			t.Fatalf("failed to create remote repository: %v", err)
		}
		repo.Registry.PlainHTTP = true

		tags, descs, err := resolveTags(ctx, repo, nil)
		if err != nil {
			t.Fatalf("resolveTags() error = %v, wantErr nil", err)
		}
		if len(tags) != 0 {
			t.Errorf("resolveTags() tags = %v, want empty slice", tags)
		}
		if len(descs) != 0 {
			t.Errorf("resolveTags() descs = %v, want empty slice", descs)
		}
	})

	t.Run("target does not support tag listing", func(t *testing.T) {
		// Use a simple mock that doesn't implement registry.TagLister
		target := memory.New()
		_, _, err := resolveTags(ctx, target, nil)
		if wantErr := errTagListNotSupported; !errors.Is(err, wantErr) {
			t.Errorf("resolveTags() error = %v, wantErr %v", err, wantErr)
		}
	})
}

// Mock implementations
type mockLogger struct {
	debugMessages []string
}

func (m *mockLogger) WithField(key string, value any) *logrus.Entry {
	return logrus.WithField(key, value)
}

func (m *mockLogger) WithFields(fields logrus.Fields) *logrus.Entry {
	return logrus.WithFields(fields)
}

func (m *mockLogger) WithError(err error) *logrus.Entry {
	return logrus.WithError(err)
}

func (m *mockLogger) Debugf(format string, args ...any) {
	m.debugMessages = append(m.debugMessages, fmt.Sprintf(format, args...))
}

func (m *mockLogger) Infof(_ string, _ ...any)    {}
func (m *mockLogger) Printf(_ string, _ ...any)   {}
func (m *mockLogger) Warnf(_ string, _ ...any)    {}
func (m *mockLogger) Warningf(_ string, _ ...any) {}
func (m *mockLogger) Errorf(_ string, _ ...any)   {}
func (m *mockLogger) Fatalf(_ string, _ ...any)   {}
func (m *mockLogger) Panicf(_ string, _ ...any)   {}

func (m *mockLogger) Debug(_ ...any)   {}
func (m *mockLogger) Info(_ ...any)    {}
func (m *mockLogger) Print(_ ...any)   {}
func (m *mockLogger) Warn(_ ...any)    {}
func (m *mockLogger) Warning(_ ...any) {}
func (m *mockLogger) Error(_ ...any)   {}
func (m *mockLogger) Fatal(_ ...any)   {}
func (m *mockLogger) Panic(_ ...any)   {}

func (m *mockLogger) Debugln(_ ...any)   {}
func (m *mockLogger) Infoln(_ ...any)    {}
func (m *mockLogger) Println(_ ...any)   {}
func (m *mockLogger) Warnln(_ ...any)    {}
func (m *mockLogger) Warningln(_ ...any) {}
func (m *mockLogger) Errorln(_ ...any)   {}
func (m *mockLogger) Fatalln(_ ...any)   {}
func (m *mockLogger) Panicln(_ ...any)   {}

type mockBackupHandler struct {
	calls              []string
	tarExportingCalled bool
	tarExportedCalled  bool
	tarExportingResult error
	tarExportedResult  error
	tagsFoundResult    error
}

func (m *mockBackupHandler) TrackTarget(gt oras.GraphTarget) (oras.GraphTarget, status.StopTrackTargetFunc, error) {
	m.calls = append(m.calls, "TrackTarget")
	return gt, func() error {
		m.calls = append(m.calls, "StopTrackTarget")
		return nil
	}, nil
}

func (m *mockBackupHandler) OnCopySkipped(context.Context, ocispec.Descriptor) error {
	m.calls = append(m.calls, "OnCopySkipped")
	return nil
}

func (m *mockBackupHandler) PreCopy(context.Context, ocispec.Descriptor) error {
	m.calls = append(m.calls, "PreCopy")
	return nil
}

func (m *mockBackupHandler) PostCopy(context.Context, ocispec.Descriptor) error {
	m.calls = append(m.calls, "PostCopy")
	return nil
}

func (m *mockBackupHandler) OnBackupSizeEstimated(_ int64) error {
	m.calls = append(m.calls, "OnBackupSizeEstimated")
	return nil
}

func (m *mockBackupHandler) OnTarExporting(_ string) error {
	m.calls = append(m.calls, "OnTarExporting")
	m.tarExportingCalled = true
	return m.tarExportingResult
}

func (m *mockBackupHandler) OnTarExported(_ string, _ int64) error {
	m.calls = append(m.calls, "OnTarExported")
	m.tarExportedCalled = true
	return m.tarExportedResult
}

func (m *mockBackupHandler) OnBackupStarted(_ int) error {
	m.calls = append(m.calls, "OnBackupStarted")
	return nil
}

func (m *mockBackupHandler) OnRepositoryStarted(_, _ int, _ string) error {
	m.calls = append(m.calls, "OnRepositoryStarted")
	return nil
}

func (m *mockBackupHandler) OnTagsFound(_ []string) error {
	m.calls = append(m.calls, "OnTagsFound")
	return m.tagsFoundResult
}

func (m *mockBackupHandler) OnArtifactPulled(_ string, _, _ int, _ int64) error {
	m.calls = append(m.calls, "OnArtifactPulled")
	return nil
}

func (m *mockBackupHandler) OnRepositoryCompleted(_ string, _, _ int, _ int64) error {
	m.calls = append(m.calls, "OnRepositoryCompleted")
	return nil
}

func (m *mockBackupHandler) OnBackupCompleted(_ int, _ int64, _ string, _ time.Duration) error {
	m.calls = append(m.calls, "OnBackupCompleted")
	return nil
}

func (m *mockBackupHandler) OnBackupPartial(_ []metadata.BackupRepositoryResult, _ bool) error {
	m.calls = append(m.calls, "OnBackupPartial")
	return nil
}

func (m *mockBackupHandler) Render() error {
	return nil
}

func Test_parseBackupSources(t *testing.T) {
	tests := []struct {
		name    string
		refs    []string
		want    []backupSource
		wantErr bool
	}{
		{
			name: "single repository",
			refs: []string{"localhost:5000/a:v1,v2"},
			want: []backupSource{{repository: "localhost:5000/a", tags: []string{"v1", "v2"}}},
		},
		{
			name: "repeated tag in one reference",
			refs: []string{"localhost:5000/a:v1,v1"},
			want: []backupSource{{repository: "localhost:5000/a", tags: []string{"v1"}}},
		},
		{
			name: "multiple repositories",
			refs: []string{"localhost:5000/a:v1", "localhost:5000/b"},
			want: []backupSource{{repository: "localhost:5000/a", tags: []string{"v1"}}, {repository: "localhost:5000/b"}},
		},
		{
			name: "repeated repository merges its tags",
			refs: []string{"localhost:5000/a:v1,v2", "localhost:5000/b:v1", "localhost:5000/a:v2,v3"},
			want: []backupSource{{repository: "localhost:5000/a", tags: []string{"v1", "v2", "v3"}}, {repository: "localhost:5000/b", tags: []string{"v1"}}},
		},
		{
			name: "repeated repository with every tag",
			refs: []string{"localhost:5000/a:v1", "localhost:5000/a"},
			want: []backupSource{{repository: "localhost:5000/a"}},
		},
		{
			name: "every tag then specific tags",
			refs: []string{"localhost:5000/a", "localhost:5000/a:v1"},
			want: []backupSource{{repository: "localhost:5000/a"}},
		},
		{
			name: "different registries",
			refs: []string{"localhost:5000/a", "localhost:5001/b"},
			want: []backupSource{{repository: "localhost:5000/a"}, {repository: "localhost:5001/b"}},
		},
		{
			name:    "invalid reference",
			refs:    []string{"localhost:5000/a", "localhost:5000/A"},
			wantErr: true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := parseBackupSources(tt.refs)
			if (err != nil) != tt.wantErr {
				t.Fatalf("parseBackupSources() error = %v, wantErr %v", err, tt.wantErr)
			}
			if !reflect.DeepEqual(got, tt.want) {
				t.Errorf("parseBackupSources() = %v, want %v", got, tt.want)
			}
		})
	}
}

func Test_doBackup_multipleRepositories(t *testing.T) {
	ctx := context.Background()
	// both repositories hold the same artifact, so they share all their blobs
	src := newBackupTestSource(t)
	countBlobs := func(t *testing.T, root string) int {
		t.Helper()
		entries, err := os.ReadDir(filepath.Join(root, "blobs", "sha256"))
		if err != nil {
			t.Fatal(err)
		}
		return len(entries)
	}
	backup := func(t *testing.T, sources ...backupSource) (*oci.Store, string, []string) {
		t.Helper()
		dstRoot := t.TempDir()
		dst, err := oci.New(dstRoot)
		if err != nil {
			t.Fatal(err)
		}
		opts := &backupOptions{output: dstRoot, outputFormat: outputFormatDir, sources: sources}
		recorder := &displaytest.CallRecorder{}
		if err := doBackup(ctx, opts, logrus.New(), backupTestSources(src), dst, dstRoot, time.Now(),
			&displaytest.RecordingBackupStatusHandler{Recorder: recorder},
			&displaytest.RecordingBackupMetadataHandler{Recorder: recorder}); err != nil {
			t.Fatal(err)
		}
		return dst, dstRoot, recorder.Snapshot()
	}

	_, singleRoot, _ := backup(t, backupSource{repository: "localhost:5000/a", tags: []string{"v1"}})
	dst, dstRoot, calls := backup(t, backupSource{repository: "localhost:5000/a", tags: []string{"v1"}}, backupSource{repository: "localhost:5000/b", tags: []string{"v1"}})

	for _, ref := range []string{"localhost:5000/a:v1", "localhost:5000/b:v1"} {
		if _, err := dst.Resolve(ctx, ref); err != nil {
			t.Errorf("reference %q not backed up: %v", ref, err)
		}
	}
	if got, want := countBlobs(t, dstRoot), countBlobs(t, singleRoot); got != want {
		t.Errorf("backup of two repositories sharing all blobs stores %d blobs, want %d", got, want)
	}
	pulled := 0
	for _, call := range calls {
		if call == "OnArtifactPulled" {
			pulled++
		}
	}
	if pulled != 2 {
		t.Errorf("handler calls = %v, want OnArtifactPulled twice", calls)
	}
}

func Test_doBackup_resolveFailureDoesNotCopyEarlierRepository(t *testing.T) {
	ctx := context.Background()
	dstRoot := t.TempDir()
	dst, err := oci.New(dstRoot)
	if err != nil {
		t.Fatal(err)
	}
	// the second repository has no tags
	empty, err := oci.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	sources := map[string]oras.ReadOnlyGraphTarget{
		"localhost:5000/a": newBackupTestSource(t),
		"localhost:5000/b": empty,
	}
	newSource := func(repo string) (oras.ReadOnlyGraphTarget, error) {
		return sources[repo], nil
	}
	opts := &backupOptions{output: dstRoot, outputFormat: outputFormatDir, sources: []backupSource{{repository: "localhost:5000/a", tags: []string{"v1"}}, {repository: "localhost:5000/b"}}}
	recorder := &displaytest.CallRecorder{}

	err = doBackup(ctx, opts, logrus.New(), newSource, dst, dstRoot, time.Now(),
		&displaytest.RecordingBackupStatusHandler{Recorder: recorder},
		&displaytest.RecordingBackupMetadataHandler{Recorder: recorder})
	if err == nil || !strings.Contains(err.Error(), `"localhost:5000/b"`) {
		t.Fatalf("doBackup() error = %v, want no tags found in localhost:5000/b", err)
	}
	if _, err := dst.Resolve(ctx, "localhost:5000/a:v1"); err == nil {
		t.Error("localhost:5000/a:v1 was copied before localhost:5000/b failed to resolve")
	}
	if slices.Contains(recorder.Snapshot(), "OnArtifactPulled") {
		t.Errorf("handler calls = %v, want no copy before every repository is resolved", recorder.Snapshot())
	}
	if !slices.Contains(recorder.Snapshot(), "OnBackupPartial") {
		t.Errorf("handler calls = %v, want OnBackupPartial", recorder.Snapshot())
	}
}

func Test_doBackup_sourceError(t *testing.T) {
	dstRoot := t.TempDir()
	dst, err := oci.New(dstRoot)
	if err != nil {
		t.Fatal(err)
	}
	wantErr := errors.New("source failed")
	newSource := func(string) (oras.ReadOnlyGraphTarget, error) {
		return nil, wantErr
	}
	opts := &backupOptions{output: dstRoot, outputFormat: outputFormatDir, sources: []backupSource{{repository: "localhost:5000/a"}}}
	recorder := &displaytest.CallRecorder{}
	err = doBackup(context.Background(), opts, logrus.New(), newSource, dst, dstRoot, time.Now(),
		&displaytest.RecordingBackupStatusHandler{Recorder: recorder},
		&displaytest.RecordingBackupMetadataHandler{Recorder: recorder})
	if !errors.Is(err, wantErr) {
		t.Fatalf("doBackup() error = %v, want %v", err, wantErr)
	}
}

func Test_backupCmd_differentRegistries(t *testing.T) {
	cmd := backupCmd()
	cmd.SetOut(io.Discard)
	cmd.SetErr(io.Discard)
	cmd.SetArgs([]string{"--output", t.TempDir(), "localhost:5000/a:v1", "localhost:5001/b:v1"})
	err := cmd.Execute()
	if err != nil && strings.Contains(err.Error(), "more than one registry") {
		t.Fatalf("Execute() error = %v, want repositories from more than one registry accepted", err)
	}
}

func Test_backupCmd_removedRegistryFlags(t *testing.T) {
	for _, flag := range []string{"--username", "-u", "--password", "-p", "--plain-http", "--insecure", "--ca-file", "--distribution-spec", "--header", "-H"} {
		t.Run(flag, func(t *testing.T) {
			cmd := backupCmd()
			cmd.SetOut(io.Discard)
			cmd.SetErr(io.Discard)
			args := []string{"--output", t.TempDir(), "localhost:5000/a:v1", flag}
			if flag != "--plain-http" && flag != "--insecure" {
				args = append(args, "value")
			}
			cmd.SetArgs(args)
			err := cmd.Execute()
			if err == nil || !strings.Contains(err.Error(), "oras login") || !strings.Contains(err.Error(), "registries.conf") {
				t.Fatalf("Execute() error = %v, want a removed-flag error naming oras login and registries.conf", err)
			}
		})
	}
}

// failDigestSource resolves tags but fails to fetch one descriptor.
type failDigestSource struct {
	oras.ReadOnlyGraphTarget
	digest digest.Digest
}

func (s failDigestSource) Fetch(ctx context.Context, desc ocispec.Descriptor) (io.ReadCloser, error) {
	if desc.Digest == s.digest {
		return nil, errors.New("fetch failed")
	}
	return s.ReadOnlyGraphTarget.Fetch(ctx, desc)
}

// failingFetchSource resolves tags but fails to fetch content.
type failingFetchSource struct {
	oras.ReadOnlyGraphTarget
}

func (failingFetchSource) Fetch(context.Context, ocispec.Descriptor) (io.ReadCloser, error) {
	return nil, errors.New("fetch failed")
}

func Test_doBackup_copyAndDisplayErrors(t *testing.T) {
	run := func(t *testing.T, src oras.ReadOnlyGraphTarget, metadataHandler *displaytest.RecordingBackupMetadataHandler) error {
		t.Helper()
		dstRoot := t.TempDir()
		dst, err := oci.New(dstRoot)
		if err != nil {
			t.Fatal(err)
		}
		opts := &backupOptions{output: dstRoot, outputFormat: outputFormatDir, sources: []backupSource{{repository: "localhost:5000/a", tags: []string{"v1"}}}}
		return doBackup(context.Background(), opts, logrus.New(), backupTestSources(src), dst, dstRoot, time.Now(),
			&displaytest.RecordingBackupStatusHandler{Recorder: metadataHandler.Recorder}, metadataHandler)
	}

	t.Run("copy failure names the repository", func(t *testing.T) {
		err := run(t, failingFetchSource{newBackupTestSource(t)}, &displaytest.RecordingBackupMetadataHandler{Recorder: &displaytest.CallRecorder{}})
		if err == nil || !strings.Contains(err.Error(), `from "localhost:5000/a"`) {
			t.Fatalf("doBackup() error = %v, want a failure naming localhost:5000/a", err)
		}
	})

	t.Run("artifact pulled display error", func(t *testing.T) {
		wantErr := errors.New("display failed")
		err := run(t, newBackupTestSource(t), &displaytest.RecordingBackupMetadataHandler{Recorder: &displaytest.CallRecorder{}, ArtifactPulledErr: wantErr})
		if !errors.Is(err, wantErr) {
			t.Fatalf("doBackup() error = %v, want %v", err, wantErr)
		}
	})
}

func Test_backupCmd_referrersOfSeveralTagsOfOneRepository(t *testing.T) {
	cmd := backupCmd()
	cmd.SetOut(io.Discard)
	cmd.SetErr(io.Discard)
	output := filepath.Join(t.TempDir(), "backup")
	// several tags of one repository are one repository; port 1 refuses the connection
	cmd.SetArgs([]string{"--output", output, "--include-referrers", "localhost:1/a:v1", "localhost:1/a:v2"})
	err := cmd.Execute()
	if err == nil || strings.Contains(err.Error(), "not yet supported") {
		t.Fatalf("Execute() error = %v, want the tags of one repository accepted", err)
	}
}

// dryRunBackupHandler records the referrer counts and the estimated size
// reported by a dry run.
type dryRunBackupHandler struct {
	countingBackupHandler
	size int64
}

func (h *dryRunBackupHandler) OnBackupSizeEstimated(size int64) error {
	h.size = size
	return h.RecordingBackupMetadataHandler.OnBackupSizeEstimated(size)
}

// dryRunBackupTest backs up sources from repos with --dry-run.
func dryRunBackupTest(t *testing.T, includeReferrers bool, sources []backupSource, repos map[string]oras.GraphTarget) (*dryRunBackupHandler, []string, error) {
	t.Helper()
	opts := &backupOptions{
		output:           filepath.Join(t.TempDir(), "backup"),
		outputFormat:     outputFormatDir,
		includeReferrers: includeReferrers,
		dryRun:           true,
		sources:          sources,
	}
	recorder := &displaytest.CallRecorder{}
	metadataHandler := &dryRunBackupHandler{countingBackupHandler: countingBackupHandler{RecordingBackupMetadataHandler: displaytest.RecordingBackupMetadataHandler{Recorder: recorder}, counts: make(map[string][]int)}}
	err := doBackup(context.Background(), opts, logrus.New(), func(repo string) (oras.ReadOnlyGraphTarget, error) {
		return repos[repo], nil
	}, nil, "", time.Now(), &displaytest.RecordingBackupStatusHandler{Recorder: recorder}, metadataHandler)
	if _, statErr := os.Stat(opts.output); !errors.Is(statErr, os.ErrNotExist) {
		t.Errorf("dry run created the output %s", opts.output)
	}
	return metadataHandler, recorder.Snapshot(), err
}

func Test_doBackup_dryRun(t *testing.T) {
	ctx := context.Background()
	repoA, repoB := memory.New(), memory.New()
	layer := []byte("layer")
	layerDesc := content.NewDescriptorFromBytes(ocispec.MediaTypeImageLayer, layer)
	var manifests []ocispec.Descriptor
	for _, repo := range []*memory.Store{repoA, repoB} {
		if err := repo.Push(ctx, layerDesc, bytes.NewReader(layer)); err != nil {
			t.Fatal(err)
		}
	}
	// two tags in a and one in b share the layer and the empty config
	for i, target := range []struct {
		repo *memory.Store
		tag  string
	}{{repoA, "v1"}, {repoA, "v2"}, {repoB, "v1"}} {
		desc, err := oras.PackManifest(ctx, target.repo, oras.PackManifestVersion1_1, "application/example", oras.PackManifestOptions{
			Layers:              []ocispec.Descriptor{layerDesc},
			ManifestAnnotations: map[string]string{"index": fmt.Sprint(i)},
		})
		if err != nil {
			t.Fatal(err)
		}
		if err := target.repo.Tag(ctx, desc, target.tag); err != nil {
			t.Fatal(err)
		}
		manifests = append(manifests, desc)
	}
	signature := packTestManifest(t, repoA, "application/vnd.example.sig", &manifests[0])
	sources := []backupSource{
		{repository: "localhost:5000/a", tags: []string{"v1", "v2"}},
		{repository: "localhost:5000/b", tags: []string{"v1"}},
	}
	repos := map[string]oras.GraphTarget{"localhost:5000/a": repoA, "localhost:5000/b": repoB}
	imageSize := manifests[0].Size + manifests[1].Size + manifests[2].Size + layerDesc.Size + ocispec.DescriptorEmptyJSON.Size

	t.Run("with referrers", func(t *testing.T) {
		handler, calls, err := dryRunBackupTest(t, true, sources, repos)
		if err != nil {
			t.Fatal(err)
		}
		want := map[string][]int{"localhost:5000/a:v1": {1}, "localhost:5000/a:v2": {0}, "localhost:5000/b:v1": {0}}
		if !reflect.DeepEqual(handler.counts, want) {
			t.Errorf("referrer counts = %v, want %v", handler.counts, want)
		}
		// a real backup reports the same counts
		if _, counts := backupTestRepositoriesWithCounts(t, true, sources, repos); !reflect.DeepEqual(counts, handler.counts) {
			t.Errorf("referrer counts = %v, want the counts of a backup %v", handler.counts, counts)
		}
		if want := imageSize + signature.Size; handler.size != want {
			t.Errorf("estimated size = %d, want %d", handler.size, want)
		}
		if slices.Contains(calls, "TrackTarget") || slices.Contains(calls, "OnTarExporting") {
			t.Errorf("handler calls = %v, want nothing copied", calls)
		}
		if got, want := calls[len(calls)-2:], []string{"OnBackupSizeEstimated", "OnBackupCompleted"}; !reflect.DeepEqual(got, want) {
			t.Errorf("last handler calls = %v, want %v", got, want)
		}
	})

	t.Run("without referrers", func(t *testing.T) {
		handler, _, err := dryRunBackupTest(t, false, sources, repos)
		if err != nil {
			t.Fatal(err)
		}
		want := map[string][]int{"localhost:5000/a:v1": {0}, "localhost:5000/a:v2": {0}, "localhost:5000/b:v1": {0}}
		if !reflect.DeepEqual(handler.counts, want) {
			t.Errorf("referrer counts = %v, want %v", handler.counts, want)
		}
		if handler.size != imageSize {
			t.Errorf("estimated size = %d, want %d", handler.size, imageSize)
		}
	})

	t.Run("checks still fail", func(t *testing.T) {
		_, _, err := dryRunBackupTest(t, false, []backupSource{{repository: "localhost:5000/a", tags: []string{"missing"}}}, repos)
		if err == nil || !strings.Contains(err.Error(), `failed to resolve tag "missing"`) {
			t.Fatalf("doBackup() error = %v, want a resolve error", err)
		}
	})
}

// fetchFailTarget is a repository whose content cannot be fetched.
type fetchFailTarget struct {
	oras.GraphTarget
}

func (fetchFailTarget) Fetch(context.Context, ocispec.Descriptor) (io.ReadCloser, error) {
	return nil, errors.New("fetch failed")
}

func Test_doBackup_dryRunErrors(t *testing.T) {
	ctx := context.Background()
	repo := memory.New()
	manifest := packTestManifest(t, repo, "application/example", nil)
	if err := repo.Tag(ctx, manifest, "v1"); err != nil {
		t.Fatal(err)
	}
	sources := []backupSource{{repository: "localhost:5000/a", tags: []string{"v1"}}}
	wantErr := errors.New("display failed")

	t.Run("manifest cannot be fetched", func(t *testing.T) {
		_, _, err := dryRunBackupTest(t, false, sources, map[string]oras.GraphTarget{"localhost:5000/a": fetchFailTarget{repo}})
		if err == nil || !strings.Contains(err.Error(), `failed to estimate the size of tag "v1"`) {
			t.Fatalf("doBackup() error = %v, want a size error", err)
		}
	})

	t.Run("referrers cannot be found", func(t *testing.T) {
		_, _, err := dryRunBackupTest(t, true, sources, map[string]oras.GraphTarget{"localhost:5000/a": predecessorsFailTarget{repo}})
		if err == nil || !strings.Contains(err.Error(), `failed to find referrers of tag "v1"`) {
			t.Fatalf("doBackup() error = %v, want a referrer error", err)
		}
	})

	t.Run("index cannot be fetched for its referrers", func(t *testing.T) {
		src, _, _ := newMultiPlatformSource(t)
		_, _, err := dryRunBackupTest(t, true, []backupSource{{repository: "localhost:5000/a", tags: []string{"source"}}}, map[string]oras.GraphTarget{"localhost:5000/a": fetchFailTarget{src}})
		if err == nil || !strings.Contains(err.Error(), `failed to find referrers of tag "source"`) {
			t.Fatalf("doBackup() error = %v, want a referrer error", err)
		}
	})

	for _, metadataHandler := range []*displaytest.RecordingBackupMetadataHandler{
		{Recorder: &displaytest.CallRecorder{}, ArtifactPulledErr: wantErr},
		{Recorder: &displaytest.CallRecorder{}, SizeEstimatedErr: wantErr},
	} {
		opts := &backupOptions{output: filepath.Join(t.TempDir(), "backup"), dryRun: true, sources: sources}
		err := doBackup(ctx, opts, logrus.New(), func(string) (oras.ReadOnlyGraphTarget, error) {
			return repo, nil
		}, nil, "", time.Now(), &displaytest.RecordingBackupStatusHandler{Recorder: metadataHandler.Recorder}, metadataHandler)
		if !errors.Is(err, wantErr) {
			t.Errorf("doBackup() error = %v, want %v", err, wantErr)
		}
	}
}

// predecessorsFailTarget is a repository whose predecessors cannot be found.
type predecessorsFailTarget struct {
	oras.GraphTarget
}

func (predecessorsFailTarget) Predecessors(context.Context, ocispec.Descriptor) ([]ocispec.Descriptor, error) {
	return nil, errors.New("predecessors failed")
}

func Test_checkBackupOutput(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "backup.tar")
	if err := os.WriteFile(file, nil, 0600); err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		name    string
		output  string
		format  outputFormat
		wantErr string
	}{
		{name: "new directory", output: filepath.Join(dir, "new"), format: outputFormatDir},
		{name: "new tar archive", output: filepath.Join(dir, "new.tar"), format: outputFormatTar},
		{name: "existing directory", output: dir, format: outputFormatDir},
		{name: "existing tar archive", output: file, format: outputFormatTar},
		{name: "tar archive is a directory", output: dir, format: outputFormatTar, wantErr: "already exists and is a directory"},
		{name: "directory is a file", output: file, format: outputFormatDir, wantErr: "already exists and is not a directory"},
		// a backup creates the missing parents of a directory, but not of a tar archive
		{name: "new directory in a missing directory", output: filepath.Join(dir, "missing", "new"), format: outputFormatDir},
		{name: "new tar archive in a missing directory", output: filepath.Join(dir, "missing", "new.tar"), format: outputFormatTar, wantErr: "unable to create output file"},
		// the message depends on the OS, which may or may not report the missing file first
		{name: "new tar archive in a file", output: filepath.Join(file, "new.tar"), format: outputFormatTar, wantErr: "not a directory"},
		{name: "new directory in a file", output: filepath.Join(file, "new"), format: outputFormatDir, wantErr: "not a directory"},
		{name: "new directory under a file", output: filepath.Join(file, "missing", "new"), format: outputFormatDir, wantErr: "not a directory"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := checkBackupOutput(tt.output, tt.format)
			if tt.wantErr == "" {
				if err != nil {
					t.Fatalf("checkBackupOutput() error = %v", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("checkBackupOutput() error = %v, want %q", err, tt.wantErr)
			}
		})
	}
}

func Test_backupCmd_dryRunDoesNotCreateOutput(t *testing.T) {
	for _, name := range []string{"backup", "backup.tar"} {
		t.Run(name, func(t *testing.T) {
			output := filepath.Join(t.TempDir(), name)
			cmd := backupCmd()
			cmd.SetOut(io.Discard)
			cmd.SetErr(io.Discard)
			// nothing listens on the port, so the backup fails after the output checks
			cmd.SetArgs([]string{"--dry-run", "--output", output, "localhost:1/repo:v1"})
			if err := cmd.Execute(); err == nil {
				t.Fatal("Execute() error = nil, want a connection error")
			}
			if _, err := os.Stat(output); !errors.Is(err, os.ErrNotExist) {
				t.Errorf("dry run created the output %s", output)
			}
		})
	}
}

func Test_backupCmd_dryRunChecksOutput(t *testing.T) {
	cmd := backupCmd()
	cmd.SetOut(io.Discard)
	cmd.SetErr(io.Discard)
	// the directory exists, so it cannot be a tar archive
	output := filepath.Join(t.TempDir(), "backup.tar")
	if err := os.Mkdir(output, 0700); err != nil {
		t.Fatal(err)
	}
	cmd.SetArgs([]string{"--dry-run", "--output", output, "localhost:1/repo:v1"})
	if err := cmd.Execute(); err == nil || !strings.Contains(err.Error(), "already exists and is a directory") {
		t.Fatalf("Execute() error = %v, want the output check to fail", err)
	}
}

func Test_checkBackupOutput_accessError(t *testing.T) {
	if err := checkBackupOutput("invalid\x00path", outputFormatDir); err == nil || !strings.Contains(err.Error(), "unable to access output path") {
		t.Fatalf("checkBackupOutput() error = %v, want an access error", err)
	}
}

func Test_backupCmd_tarOutputIsDirectory(t *testing.T) {
	cmd := backupCmd()
	cmd.SetOut(io.Discard)
	cmd.SetErr(io.Discard)
	output := filepath.Join(t.TempDir(), "backup.tar")
	if err := os.Mkdir(output, 0700); err != nil {
		t.Fatal(err)
	}
	cmd.SetArgs([]string{"--output", output, "localhost:1/repo:v1"})
	if err := cmd.Execute(); err == nil || !strings.Contains(err.Error(), "already exists and is a directory") {
		t.Fatalf("Execute() error = %v, want the output check to fail", err)
	}
}

func Test_checkBackupOutput_changesNothing(t *testing.T) {
	dir := t.TempDir()
	if err := checkBackupOutput(filepath.Join(dir, "new.tar"), outputFormatTar); err != nil {
		t.Fatal(err)
	}
	existing := filepath.Join(dir, "backup.tar")
	if err := os.WriteFile(existing, []byte("old content"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := checkBackupOutput(existing, outputFormatTar); err != nil {
		t.Fatal(err)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].Name() != "backup.tar" {
		t.Errorf("directory holds %v, want only backup.tar", entries)
	}
	if got, err := os.ReadFile(existing); err != nil || string(got) != "old content" {
		t.Errorf("backup.tar = %q, %v, want the original content", got, err)
	}

	// an existing directory output is left as it was
	output := t.TempDir()
	if err := checkBackupOutput(output, outputFormatDir); err != nil {
		t.Fatal(err)
	}
	if entries, err := os.ReadDir(output); err != nil || len(entries) != 0 {
		t.Errorf("output directory holds %v, %v, want nothing", entries, err)
	}
}

func Test_backupStats_skipsForeignLayers(t *testing.T) {
	ctx := context.Background()
	repo := memory.New()
	layer := []byte("layer")
	layerDesc := content.NewDescriptorFromBytes(ocispec.MediaTypeImageLayer, layer)
	if err := repo.Push(ctx, layerDesc, bytes.NewReader(layer)); err != nil {
		t.Fatal(err)
	}
	// a backup does not copy a foreign layer, so it is not in the source either
	foreignDesc := ocispec.Descriptor{
		MediaType: docker.MediaTypeForeignLayer,
		Digest:    digest.FromString("foreign layer"),
		Size:      1 << 30,
	}
	manifest, err := oras.PackManifest(ctx, repo, oras.PackManifestVersion1_1, "application/example", oras.PackManifestOptions{
		Layers: []ocispec.Descriptor{layerDesc, foreignDesc},
	})
	if err != nil {
		t.Fatal(err)
	}
	stats := newBackupStats()
	gotCount, gotSize, err := stats.add(ctx, repo, []ocispec.Descriptor{manifest}, newDigestCounter())
	if err != nil {
		t.Fatal(err)
	}
	wantSize := manifest.Size + layerDesc.Size + ocispec.DescriptorEmptyJSON.Size
	if gotSize != wantSize {
		t.Errorf("backupStats.add() size = %d, want %d without the foreign layer", gotSize, wantSize)
	}
	if gotCount != 3 {
		t.Errorf("backupStats.add() count = %d, want 3 without the foreign layer", gotCount)
	}
}

func Test_checkBackupOutput_layoutIndex(t *testing.T) {
	tests := []struct {
		name    string
		index   []byte
		wantErr string
	}{
		{name: "no index"},
		{name: "empty index", index: []byte{}},
		{name: "valid index", index: []byte(`{"schemaVersion":2,"manifests":[]}`)},
		{name: "truncated index", index: []byte(`{"schemaVersion":2,"manif`), wantErr: "failed to decode index file"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			if tt.index != nil {
				if err := os.WriteFile(filepath.Join(dir, ocispec.ImageIndexFile), tt.index, 0600); err != nil {
					t.Fatal(err)
				}
			}
			err := checkBackupOutput(dir, outputFormatDir)
			if tt.wantErr == "" {
				if err != nil {
					t.Fatalf("checkBackupOutput() error = %v", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("checkBackupOutput() error = %v, want %q", err, tt.wantErr)
			}
		})
	}
}

// slowFetchTarget is a repository that delays fetching content and records
// the largest number of fetches in progress at once.
type slowFetchTarget struct {
	oras.GraphTarget
	delay    func(ocispec.Descriptor) time.Duration
	inFlight atomic.Int32
	max      atomic.Int32
}

func (t *slowFetchTarget) Fetch(ctx context.Context, desc ocispec.Descriptor) (io.ReadCloser, error) {
	n := t.inFlight.Add(1)
	defer t.inFlight.Add(-1)
	for {
		peak := t.max.Load()
		if n <= peak || t.max.CompareAndSwap(peak, n) {
			break
		}
	}
	time.Sleep(t.delay(desc))
	return t.GraphTarget.Fetch(ctx, desc)
}

// orderedBackupHandler records the references reported as pulled, in order.
type orderedBackupHandler struct {
	dryRunBackupHandler
	pulled []string
}

func (h *orderedBackupHandler) OnArtifactPulled(ref string, referrerCount, artifactCount int, size int64) error {
	h.pulled = append(h.pulled, ref)
	return h.dryRunBackupHandler.OnArtifactPulled(ref, referrerCount, artifactCount, size)
}

func Test_doBackup_dryRunConcurrency(t *testing.T) {
	ctx := context.Background()
	repo := memory.New()
	var tags []string
	var manifests []ocispec.Descriptor
	for i := range 6 {
		desc, err := oras.PackManifest(ctx, repo, oras.PackManifestVersion1_1, "application/example", oras.PackManifestOptions{
			ManifestAnnotations: map[string]string{"index": fmt.Sprint(i)},
		})
		if err != nil {
			t.Fatal(err)
		}
		tag := fmt.Sprintf("v%d", i)
		if err := repo.Tag(ctx, desc, tag); err != nil {
			t.Fatal(err)
		}
		packTestManifest(t, repo, "application/vnd.example.sig", &desc)
		tags = append(tags, tag)
		manifests = append(manifests, desc)
	}

	run := func(t *testing.T, concurrency int, delay func(ocispec.Descriptor) time.Duration, includeReferrers bool) (*orderedBackupHandler, *slowFetchTarget) {
		t.Helper()
		src := &slowFetchTarget{GraphTarget: repo, delay: delay}
		opts := &backupOptions{
			output:           filepath.Join(t.TempDir(), "backup"),
			includeReferrers: includeReferrers,
			dryRun:           true,
			sources:          []backupSource{{repository: "localhost:5000/a", tags: tags}},
		}
		opts.Concurrency.Concurrency = concurrency
		recorder := &displaytest.CallRecorder{}
		handler := &orderedBackupHandler{dryRunBackupHandler: dryRunBackupHandler{countingBackupHandler: countingBackupHandler{RecordingBackupMetadataHandler: displaytest.RecordingBackupMetadataHandler{Recorder: recorder}, counts: make(map[string][]int)}}}
		if err := doBackup(ctx, opts, logrus.New(), func(string) (oras.ReadOnlyGraphTarget, error) {
			return src, nil
		}, nil, "", time.Now(), &displaytest.RecordingBackupStatusHandler{Recorder: recorder}, handler); err != nil {
			t.Fatal(err)
		}
		return handler, src
	}
	noDelay := func(ocispec.Descriptor) time.Duration { return 0 }
	shortDelay := func(ocispec.Descriptor) time.Duration { return 20 * time.Millisecond }

	t.Run("same results at any concurrency", func(t *testing.T) {
		one, _ := run(t, 1, noDelay, true)
		many, _ := run(t, 4, noDelay, true)
		if !reflect.DeepEqual(one.counts, many.counts) || one.size != many.size {
			t.Errorf("concurrency 4 reported %v and %d, want %v and %d as with concurrency 1", many.counts, many.size, one.counts, one.size)
		}
	})

	t.Run("fetches at most --concurrency tags at a time", func(t *testing.T) {
		for _, includeReferrers := range []bool{false, true} {
			_, src := run(t, 3, shortDelay, includeReferrers)
			if got := src.max.Load(); got < 2 || got > 3 {
				t.Errorf("includeReferrers=%v: fetches in progress at once = %d, want 2 or 3", includeReferrers, got)
			}
			_, src = run(t, 1, shortDelay, includeReferrers)
			if got := src.max.Load(); got != 1 {
				t.Errorf("includeReferrers=%v: fetches in progress at once = %d, want 1", includeReferrers, got)
			}
		}
	})

	t.Run("reports the tags in order", func(t *testing.T) {
		// the first tag finishes last
		handler, _ := run(t, 6, func(desc ocispec.Descriptor) time.Duration {
			if desc.Digest == manifests[0].Digest {
				return 100 * time.Millisecond
			}
			return 0
		}, true)
		want := make([]string, len(tags))
		for i, tag := range tags {
			want[i] = "localhost:5000/a:" + tag
		}
		if !reflect.DeepEqual(handler.pulled, want) {
			t.Errorf("reported %v, want %v", handler.pulled, want)
		}
	})
}

type backupFetchCounter struct {
	oras.GraphTarget
	fetches map[digest.Digest]*atomic.Int32
}

func (t *backupFetchCounter) Fetch(ctx context.Context, desc ocispec.Descriptor) (io.ReadCloser, error) {
	if c, ok := t.fetches[desc.Digest]; ok {
		c.Add(1)
	}
	return t.GraphTarget.Fetch(ctx, desc)
}

func Test_doBackup_isolatesSharedLayoutAcrossSources(t *testing.T) {
	run := func(t *testing.T, sources []backupSource, repos map[string]oras.ReadOnlyGraphTarget) (*oci.Store, error) {
		t.Helper()
		dstRoot := t.TempDir()
		dst, err := oci.New(dstRoot)
		if err != nil {
			t.Fatal(err)
		}
		opts := &backupOptions{output: dstRoot, outputFormat: outputFormatDir, sources: sources}
		recorder := &displaytest.CallRecorder{}
		err = doBackup(t.Context(), opts, logrus.New(), func(repo string) (oras.ReadOnlyGraphTarget, error) {
			return repos[repo], nil
		}, dst, dstRoot, time.Now(),
			&displaytest.RecordingBackupStatusHandler{Recorder: recorder},
			&displaytest.RecordingBackupMetadataHandler{Recorder: recorder})
		return dst, err
	}

	pushBlob := func(t *testing.T, store oras.Target, mediaType string, data []byte) ocispec.Descriptor {
		t.Helper()
		desc := content.NewDescriptorFromBytes(mediaType, data)
		if err := store.Push(t.Context(), desc, bytes.NewReader(data)); err != nil {
			t.Fatal(err)
		}
		return desc
	}

	t.Run("fake manifest blob in earlier source does not hide real manifest", func(t *testing.T) {
		ctx := t.Context()
		repoA, repoB := memory.New(), memory.New()

		layerB := pushBlob(t, repoB, ocispec.MediaTypeImageLayer, []byte("real-layer-b"))
		manifestB, err := oras.PackManifest(ctx, repoB, oras.PackManifestVersion1_1, "application/example", oras.PackManifestOptions{
			Layers: []ocispec.Descriptor{layerB},
		})
		if err != nil {
			t.Fatal(err)
		}
		if err := repoB.Tag(ctx, manifestB, "v1"); err != nil {
			t.Fatal(err)
		}
		manifestBBytes, err := content.FetchAll(ctx, repoB, manifestB)
		if err != nil {
			t.Fatal(err)
		}

		// repoA stores the exact bytes of manifestB as an opaque layer blob.
		fakeBlob := pushBlob(t, repoA, ocispec.MediaTypeImageLayer, manifestBBytes)
		manifestA, err := oras.PackManifest(ctx, repoA, oras.PackManifestVersion1_1, "application/example", oras.PackManifestOptions{
			Layers: []ocispec.Descriptor{fakeBlob},
		})
		if err != nil {
			t.Fatal(err)
		}
		if err := repoA.Tag(ctx, manifestA, "v1"); err != nil {
			t.Fatal(err)
		}

		dst, err := run(t,
			[]backupSource{
				{repository: "localhost:5000/a", tags: []string{"v1"}},
				{repository: "localhost:5000/b", tags: []string{"v1"}},
			},
			map[string]oras.ReadOnlyGraphTarget{"localhost:5000/a": repoA, "localhost:5000/b": repoB},
		)
		if err != nil {
			t.Fatalf("doBackup() error = %v", err)
		}
		if ok, err := dst.Exists(ctx, layerB); err != nil || !ok {
			t.Errorf("dst.Exists(layerB) = (%v, %v), want (true, nil)", ok, err)
		}
	})

	t.Run("cross-repository subject missing from source fails", func(t *testing.T) {
		ctx := t.Context()
		repoA, repoB := memory.New(), memory.New()

		layerA := pushBlob(t, repoA, ocispec.MediaTypeImageLayer, []byte("subject-layer"))
		subjectA, err := oras.PackManifest(ctx, repoA, oras.PackManifestVersion1_1, "application/example", oras.PackManifestOptions{
			Layers: []ocispec.Descriptor{layerA},
		})
		if err != nil {
			t.Fatal(err)
		}
		if err := repoA.Tag(ctx, subjectA, "v1"); err != nil {
			t.Fatal(err)
		}

		// repoB holds a referrer whose subject is subjectA, without holding subjectA.
		if err := repoB.Push(ctx, ocispec.DescriptorEmptyJSON, bytes.NewReader(ocispec.DescriptorEmptyJSON.Data)); err != nil {
			t.Fatal(err)
		}
		manifestJSON, err := json.Marshal(ocispec.Manifest{
			Versioned:    specs.Versioned{SchemaVersion: 2},
			MediaType:    ocispec.MediaTypeImageManifest,
			ArtifactType: "application/vnd.example.sig",
			Config:       ocispec.DescriptorEmptyJSON,
			Subject:      &subjectA,
		})
		if err != nil {
			t.Fatal(err)
		}
		referrerB := pushBlob(t, repoB, ocispec.MediaTypeImageManifest, manifestJSON)
		if err := repoB.Tag(ctx, referrerB, "v1"); err != nil {
			t.Fatal(err)
		}

		if _, err := run(t,
			[]backupSource{
				{repository: "localhost:5000/a", tags: []string{"v1"}},
				{repository: "localhost:5000/b", tags: []string{"v1"}},
			},
			map[string]oras.ReadOnlyGraphTarget{"localhost:5000/a": repoA, "localhost:5000/b": repoB},
		); err == nil {
			t.Fatal("doBackup() error = nil, want failure when subject is missing from repoB")
		}
	})

	t.Run("cross-repository layer missing from source fails", func(t *testing.T) {
		ctx := t.Context()
		repoA, repoB := memory.New(), memory.New()

		layerA := pushBlob(t, repoA, ocispec.MediaTypeImageLayer, []byte("repo-a-only-layer"))
		manifestA, err := oras.PackManifest(ctx, repoA, oras.PackManifestVersion1_1, "application/example", oras.PackManifestOptions{
			Layers: []ocispec.Descriptor{layerA},
		})
		if err != nil {
			t.Fatal(err)
		}
		if err := repoA.Tag(ctx, manifestA, "v1"); err != nil {
			t.Fatal(err)
		}

		// repoB manifest references layerA, which is absent from repoB.
		if err := repoB.Push(ctx, ocispec.DescriptorEmptyJSON, bytes.NewReader(ocispec.DescriptorEmptyJSON.Data)); err != nil {
			t.Fatal(err)
		}
		manifestJSON, err := json.Marshal(ocispec.Manifest{
			Versioned: specs.Versioned{SchemaVersion: 2},
			MediaType: ocispec.MediaTypeImageManifest,
			Config:    ocispec.DescriptorEmptyJSON,
			Layers:    []ocispec.Descriptor{layerA},
		})
		if err != nil {
			t.Fatal(err)
		}
		manifestB := pushBlob(t, repoB, ocispec.MediaTypeImageManifest, manifestJSON)
		if err := repoB.Tag(ctx, manifestB, "v1"); err != nil {
			t.Fatal(err)
		}

		if _, err := run(t,
			[]backupSource{
				{repository: "localhost:5000/a", tags: []string{"v1"}},
				{repository: "localhost:5000/b", tags: []string{"v1"}},
			},
			map[string]oras.ReadOnlyGraphTarget{"localhost:5000/a": repoA, "localhost:5000/b": repoB},
		); err == nil {
			t.Fatal("doBackup() error = nil, want failure when layer is missing from repoB")
		}
	})

	t.Run("legitimately shared base layers are not re-fetched", func(t *testing.T) {
		ctx := t.Context()
		repoA, repoB := memory.New(), memory.New()

		sharedBytes := []byte("shared-base-layer")
		sharedA := pushBlob(t, repoA, ocispec.MediaTypeImageLayer, sharedBytes)
		sharedB := pushBlob(t, repoB, ocispec.MediaTypeImageLayer, sharedBytes)
		uniqueA := pushBlob(t, repoA, ocispec.MediaTypeImageLayer, []byte("unique-a"))
		uniqueB := pushBlob(t, repoB, ocispec.MediaTypeImageLayer, []byte("unique-b"))

		manifestA, err := oras.PackManifest(ctx, repoA, oras.PackManifestVersion1_1, "application/example", oras.PackManifestOptions{
			Layers: []ocispec.Descriptor{sharedA, uniqueA},
		})
		if err != nil {
			t.Fatal(err)
		}
		if err := repoA.Tag(ctx, manifestA, "v1"); err != nil {
			t.Fatal(err)
		}
		manifestB, err := oras.PackManifest(ctx, repoB, oras.PackManifestVersion1_1, "application/example", oras.PackManifestOptions{
			Layers: []ocispec.Descriptor{sharedB, uniqueB},
		})
		if err != nil {
			t.Fatal(err)
		}
		if err := repoB.Tag(ctx, manifestB, "v1"); err != nil {
			t.Fatal(err)
		}

		sharedFetches := &atomic.Int32{}
		countedB := &backupFetchCounter{
			GraphTarget: repoB,
			fetches:     map[digest.Digest]*atomic.Int32{sharedB.Digest: sharedFetches},
		}
		dst, err := run(t,
			[]backupSource{
				{repository: "localhost:5000/a", tags: []string{"v1"}},
				{repository: "localhost:5000/b", tags: []string{"v1"}},
			},
			map[string]oras.ReadOnlyGraphTarget{"localhost:5000/a": repoA, "localhost:5000/b": countedB},
		)
		if err != nil {
			t.Fatalf("doBackup() error = %v", err)
		}
		if got := sharedFetches.Load(); got != 0 {
			t.Errorf("shared base layer fetched %d times from repoB, want 0", got)
		}
		for _, d := range []ocispec.Descriptor{sharedA, uniqueA, uniqueB} {
			if ok, err := dst.Exists(ctx, d); err != nil || !ok {
				t.Errorf("dst.Exists(%s) = (%v, %v), want (true, nil)", d.Digest, ok, err)
			}
		}
	})

	t.Run("doBackup rejects invalid tag returned by repository", func(t *testing.T) {
		ctx := t.Context()
		badTag := "x@sha256:a948904f2f0f479b8f8197694b30184b0d2ed1c1cd2a1ec0fb85d299a192a447"
		desc := ocispec.Descriptor{
			MediaType: ocispec.MediaTypeImageManifest,
			Digest:    "sha256:d5b7c742df27379894518554b73f7a3a03b4440ea435151a8b525a8d2555a0b2",
			Size:      123,
		}
		mux := http.NewServeMux()
		mux.HandleFunc("/v2/", func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Docker-Distribution-Api-Version", "registry/2.0")
			w.WriteHeader(http.StatusOK)
		})
		mux.HandleFunc("/v2/bad/tags/list", func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"name":"bad","tags":["v1",` + fmt.Sprintf("%q", badTag) + `]}`))
		})
		mux.HandleFunc("/v2/bad/manifests/v1", func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", desc.MediaType)
			w.Header().Set("Docker-Content-Digest", desc.Digest.String())
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(make([]byte, desc.Size))
		})
		server := httptest.NewServer(mux)
		defer server.Close()

		ref := strings.TrimPrefix(server.URL, "http://") + "/bad"
		repo, err := remote.NewRepository(ref)
		if err != nil {
			t.Fatalf("failed to create remote repository: %v", err)
		}
		repo.Registry.PlainHTTP = true

		dst, err := run(t,
			[]backupSource{{repository: ref}},
			map[string]oras.ReadOnlyGraphTarget{ref: repo},
		)
		if !errors.Is(err, errdef.ErrInvalidReference) {
			t.Fatalf("doBackup() error = %v, want %v", err, errdef.ErrInvalidReference)
		}
		var refs []string
		if err := dst.Tags(ctx, "", func(tags []string) error {
			refs = append(refs, tags...)
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		if len(refs) != 0 {
			t.Errorf("dst references = %v, want none written after invalid tag rejection", refs)
		}
	})
}

func Test_doBackup_legacyTagOnlyUntagScoping(t *testing.T) {
	makeSource := func(t *testing.T, payload string) (oras.GraphTarget, ocispec.Descriptor) {
		t.Helper()
		ctx := t.Context()
		src := memory.New()
		layer := content.NewDescriptorFromBytes(ocispec.MediaTypeImageLayer, []byte(payload))
		if err := src.Push(ctx, layer, bytes.NewReader([]byte(payload))); err != nil {
			t.Fatal(err)
		}
		desc, err := oras.PackManifest(ctx, src, oras.PackManifestVersion1_1, "application/example", oras.PackManifestOptions{
			Layers: []ocispec.Descriptor{layer},
		})
		if err != nil {
			t.Fatal(err)
		}
		if err := src.Tag(ctx, desc, "v1"); err != nil {
			t.Fatal(err)
		}
		return src, desc
	}

	runLegacy := func(t *testing.T, seed func(ctx context.Context, dst *oci.Store), sources []backupSource, repos map[string]oras.ReadOnlyGraphTarget) ([]string, []*logrus.Entry) {
		t.Helper()
		ctx := t.Context()
		dstRoot := t.TempDir()
		dst, err := oci.New(dstRoot)
		if err != nil {
			t.Fatal(err)
		}
		seed(ctx, dst)

		opts := &backupOptions{
			output:       dstRoot,
			outputFormat: outputFormatDir,
			sources:      sources,
		}
		logger, hook := logrustest.NewNullLogger()
		recorder := &displaytest.CallRecorder{}
		if err := doBackup(ctx, opts, logger, func(repo string) (oras.ReadOnlyGraphTarget, error) {
			return repos[repo], nil
		}, dst, dstRoot, time.Now(),
			&displaytest.RecordingBackupStatusHandler{Recorder: recorder},
			&displaytest.RecordingBackupMetadataHandler{Recorder: recorder}); err != nil {
			t.Fatal(err)
		}

		var refs []string
		if err := dst.Tags(ctx, "", func(tags []string) error {
			refs = append(refs, tags...)
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		return refs, hook.AllEntries()
	}

	hasKeptLegacyWarning := func(entries []*logrus.Entry) bool {
		for _, entry := range entries {
			if entry.Level == logrus.WarnLevel && strings.Contains(entry.Message, `keeping existing tag-only entry "v1"`) {
				return true
			}
		}
		return false
	}

	t.Run("multi-source backup keeps unrelated tag-only entry", func(t *testing.T) {
		legacySrc, legacyDesc := makeSource(t, "legacy")
		srcA, _ := makeSource(t, "source-a")
		srcB, _ := makeSource(t, "source-b")
		got, entries := runLegacy(t,
			func(ctx context.Context, dst *oci.Store) {
				if err := oras.CopyGraph(ctx, legacySrc, dst, legacyDesc, oras.DefaultCopyGraphOptions); err != nil {
					t.Fatal(err)
				}
				if err := dst.Tag(ctx, legacyDesc, "v1"); err != nil {
					t.Fatal(err)
				}
			},
			[]backupSource{
				{repository: "localhost:5000/a", tags: []string{"v1"}},
				{repository: "localhost:5000/b", tags: []string{"v1"}},
			},
			map[string]oras.ReadOnlyGraphTarget{"localhost:5000/a": srcA, "localhost:5000/b": srcB},
		)
		if !slices.Contains(got, "v1") {
			t.Errorf("references = %v, want legacy tag-only entry v1 preserved", got)
		}
		if !hasKeptLegacyWarning(entries) {
			t.Errorf("expected warning for kept tag-only entry v1, got entries: %v", entries)
		}
	})

	t.Run("multi-source backup removes matching-digest tag-only entry", func(t *testing.T) {
		srcA, descA := makeSource(t, "source-a")
		srcB, _ := makeSource(t, "source-b")
		got, entries := runLegacy(t,
			func(ctx context.Context, dst *oci.Store) {
				if err := oras.CopyGraph(ctx, srcA, dst, descA, oras.DefaultCopyGraphOptions); err != nil {
					t.Fatal(err)
				}
				if err := dst.Tag(ctx, descA, "v1"); err != nil {
					t.Fatal(err)
				}
			},
			[]backupSource{
				{repository: "localhost:5000/a", tags: []string{"v1"}},
				{repository: "localhost:5000/b", tags: []string{"v1"}},
			},
			map[string]oras.ReadOnlyGraphTarget{"localhost:5000/a": srcA, "localhost:5000/b": srcB},
		)
		if slices.Contains(got, "v1") {
			t.Errorf("references = %v, want matching-digest legacy entry v1 removed", got)
		}
		if hasKeptLegacyWarning(entries) {
			t.Errorf("unexpected warning when matching-digest legacy entry v1 was removed: %v", entries)
		}
	})

	t.Run("single-source backup keeps unrelated tag-only entry when layout holds another repository", func(t *testing.T) {
		legacySrc, legacyDesc := makeSource(t, "legacy-a")
		srcB, _ := makeSource(t, "source-b")
		got, entries := runLegacy(t,
			func(ctx context.Context, dst *oci.Store) {
				if err := oras.CopyGraph(ctx, legacySrc, dst, legacyDesc, oras.DefaultCopyGraphOptions); err != nil {
					t.Fatal(err)
				}
				if err := dst.Tag(ctx, legacyDesc, "v1"); err != nil {
					t.Fatal(err)
				}
				if err := dst.Tag(ctx, legacyDesc, "localhost:5000/a:v2"); err != nil {
					t.Fatal(err)
				}
			},
			[]backupSource{{repository: "localhost:5000/b", tags: []string{"v1"}}},
			map[string]oras.ReadOnlyGraphTarget{"localhost:5000/b": srcB},
		)
		if !slices.Contains(got, "v1") {
			t.Errorf("references = %v, want unrelated legacy entry v1 preserved", got)
		}
		if !hasKeptLegacyWarning(entries) {
			t.Errorf("expected warning for kept tag-only entry v1, got entries: %v", entries)
		}
	})

	t.Run("single-source backup removes different-digest tag-only entry when layout has no other repository", func(t *testing.T) {
		legacySrc, legacyDesc := makeSource(t, "legacy-b")
		srcB, _ := makeSource(t, "updated-b")
		got, entries := runLegacy(t,
			func(ctx context.Context, dst *oci.Store) {
				if err := oras.CopyGraph(ctx, legacySrc, dst, legacyDesc, oras.DefaultCopyGraphOptions); err != nil {
					t.Fatal(err)
				}
				if err := dst.Tag(ctx, legacyDesc, "v1"); err != nil {
					t.Fatal(err)
				}
			},
			[]backupSource{{repository: "localhost:5000/b", tags: []string{"v1"}}},
			map[string]oras.ReadOnlyGraphTarget{"localhost:5000/b": srcB},
		)
		if slices.Contains(got, "v1") {
			t.Errorf("references = %v, want upgraded single-repo legacy entry v1 removed", got)
		}
		if hasKeptLegacyWarning(entries) {
			t.Errorf("unexpected warning when upgraded legacy entry v1 was removed: %v", entries)
		}
	})
}

func Test_doBackup_partialFailureKeepsSucceededRepositories(t *testing.T) {
	ctx := context.Background()
	dstRoot := t.TempDir()
	dst, err := oci.New(dstRoot)
	if err != nil {
		t.Fatal(err)
	}
	sources := map[string]oras.ReadOnlyGraphTarget{
		"localhost:5000/a": newBackupTestSource(t),
		"localhost:5000/b": newBackupTestFetchFailureSource(t),
	}
	opts := &backupOptions{output: dstRoot, outputFormat: outputFormatDir, sources: []backupSource{
		{repository: "localhost:5000/a", tags: []string{"v1"}},
		{repository: "localhost:5000/b", tags: []string{"v1"}},
	}}
	recorder := &displaytest.CallRecorder{}
	err = doBackup(ctx, opts, logrus.New(), func(repo string) (oras.ReadOnlyGraphTarget, error) {
		return sources[repo], nil
	}, dst, dstRoot, time.Now(),
		&displaytest.RecordingBackupStatusHandler{Recorder: recorder},
		&displaytest.RecordingBackupMetadataHandler{Recorder: recorder})
	if err == nil {
		t.Fatal("doBackup() error = nil, want the second repository to fail")
	}
	if _, err := dst.Resolve(ctx, "localhost:5000/a:v1"); err != nil {
		t.Errorf("partial backup lost localhost:5000/a:v1: %v", err)
	}
	if !slices.Contains(recorder.Snapshot(), "OnBackupPartial") {
		t.Errorf("handler calls = %v, want OnBackupPartial", recorder.Snapshot())
	}
}

func Test_doBackup_failedRepositoryLeavesNoTags(t *testing.T) {
	ctx := context.Background()
	dstRoot := t.TempDir()
	dst, err := oci.New(dstRoot)
	if err != nil {
		t.Fatal(err)
	}
	repoB := memory.New()
	first, err := oras.PackManifest(ctx, repoB, oras.PackManifestVersion1_1, "application/example", oras.PackManifestOptions{})
	if err != nil {
		t.Fatal(err)
	}
	second, err := oras.PackManifest(ctx, repoB, oras.PackManifestVersion1_1, "application/example.v2", oras.PackManifestOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if err := repoB.Tag(ctx, first, "v1"); err != nil {
		t.Fatal(err)
	}
	if err := repoB.Tag(ctx, second, "v2"); err != nil {
		t.Fatal(err)
	}
	sources := map[string]oras.ReadOnlyGraphTarget{
		"localhost:5000/a": newBackupTestSource(t),
		"localhost:5000/b": failDigestSource{ReadOnlyGraphTarget: repoB, digest: second.Digest},
	}
	opts := &backupOptions{output: dstRoot, outputFormat: outputFormatDir, sources: []backupSource{
		{repository: "localhost:5000/a", tags: []string{"v1"}},
		{repository: "localhost:5000/b", tags: []string{"v1", "v2"}},
	}}
	recorder := &displaytest.CallRecorder{}
	err = doBackup(ctx, opts, logrus.New(), func(repo string) (oras.ReadOnlyGraphTarget, error) {
		return sources[repo], nil
	}, dst, dstRoot, time.Now(),
		&displaytest.RecordingBackupStatusHandler{Recorder: recorder},
		&displaytest.RecordingBackupMetadataHandler{Recorder: recorder})
	if err == nil {
		t.Fatal("doBackup() error = nil, want the second tag of localhost:5000/b to fail")
	}
	if _, err := dst.Resolve(ctx, "localhost:5000/a:v1"); err != nil {
		t.Errorf("partial backup lost localhost:5000/a:v1: %v", err)
	}
	if _, err := dst.Resolve(ctx, "localhost:5000/b:v1"); err == nil {
		t.Error("failed repository left localhost:5000/b:v1 in the backup")
	}
}

func Test_doBackup_firstRepositoryFailureIsReported(t *testing.T) {
	dstRoot := t.TempDir()
	dst, err := oci.New(dstRoot)
	if err != nil {
		t.Fatal(err)
	}
	empty, err := oci.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	opts := &backupOptions{output: dstRoot, outputFormat: outputFormatDir, sources: []backupSource{
		{repository: "localhost:5000/a"},
		{repository: "localhost:5000/b", tags: []string{"v1"}},
	}}
	recorder := &displaytest.CallRecorder{}
	err = doBackup(context.Background(), opts, logrus.New(), func(repo string) (oras.ReadOnlyGraphTarget, error) {
		if repo == "localhost:5000/a" {
			return empty, nil
		}
		return newBackupTestSource(t), nil
	}, dst, dstRoot, time.Now(),
		&displaytest.RecordingBackupStatusHandler{Recorder: recorder},
		&displaytest.RecordingBackupMetadataHandler{Recorder: recorder})
	if err == nil {
		t.Fatal("doBackup() error = nil, want the first repository to fail")
	}
	if !slices.Contains(recorder.Snapshot(), "OnBackupPartial") {
		t.Errorf("handler calls = %v, want OnBackupPartial", recorder.Snapshot())
	}
}

func Test_doBackup_partialTarFinalizeFailure(t *testing.T) {
	ctx := context.Background()
	dstRoot := t.TempDir()
	dst, err := oci.New(dstRoot)
	if err != nil {
		t.Fatal(err)
	}
	output := t.TempDir() // a directory cannot be created as the tar archive
	opts := &backupOptions{output: output, outputFormat: outputFormatTar, sources: []backupSource{
		{repository: "localhost:5000/a", tags: []string{"v1"}},
		{repository: "localhost:5000/b", tags: []string{"v1"}},
	}}
	recorder := &displaytest.CallRecorder{}
	err = doBackup(ctx, opts, logrus.New(), func(repo string) (oras.ReadOnlyGraphTarget, error) {
		if repo == "localhost:5000/a" {
			return newBackupTestSource(t), nil
		}
		return newBackupTestFetchFailureSource(t), nil
	}, dst, dstRoot, time.Now(),
		&displaytest.RecordingBackupStatusHandler{Recorder: recorder},
		&displaytest.RecordingBackupMetadataHandler{Recorder: recorder})
	if err == nil || !strings.Contains(err.Error(), "failed to keep the partial backup") {
		t.Fatalf("doBackup() error = %v, want a partial-backup finalize error", err)
	}
	if slices.Contains(recorder.Snapshot(), "OnBackupPartial") {
		t.Errorf("handler calls = %v, want no OnBackupPartial after finalize failed", recorder.Snapshot())
	}
}

func Test_backupFailureReason(t *testing.T) {
	err := &oerrors.Error{
		Err:            errors.New(`no tags found in repository "localhost:5000/b"`),
		Recommendation: `If you want to list available tags in "localhost:5000/b", use "oras repo tags"`,
	}
	if got, want := backupFailureReason(err), `no tags found in repository "localhost:5000/b"`; got != want {
		t.Errorf("backupFailureReason() = %q, want %q", got, want)
	}
}

func Test_backupFailureRecommendation(t *testing.T) {
	authErr := &errcode.ErrorResponse{StatusCode: http.StatusUnauthorized}
	got := backupFailureRecommendation("registry.example.com/app", nil, fmt.Errorf("failed to resolve: %w", authErr))
	if want := `Log in with "oras login registry.example.com"`; got != want {
		t.Errorf("backupFailureRecommendation() = %q, want %q", got, want)
	}
	got = backupFailureRecommendation("registry.example.com/app", []string{"/tmp/auth.json"}, authErr)
	if want := `Log in with "oras login registry.example.com --registry-config /tmp/auth.json"`; got != want {
		t.Errorf("backupFailureRecommendation() = %q, want %q", got, want)
	}
	got = backupFailureRecommendation("registry.example.com/app", []string{"/tmp/my auth.json"}, authErr)
	if want := `Log in with "oras login registry.example.com --registry-config '/tmp/my auth.json'"`; got != want {
		t.Errorf("backupFailureRecommendation() = %q, want %q", got, want)
	}
	got = backupFailureRecommendation("registry.example.com/app", []string{"/tmp/auth.json", "/tmp/fallback.json"}, authErr)
	if want := `Log in with "oras login registry.example.com --registry-config /tmp/auth.json --registry-config /tmp/fallback.json"`; got != want {
		t.Errorf("backupFailureRecommendation() = %q, want %q", got, want)
	}
	if rec := backupFailureRecommendation("registry.example.com/app", nil, errors.New("not found")); rec != "" {
		t.Errorf("backupFailureRecommendation() = %q, want empty", rec)
	}
	if rec := backupFailureRecommendation("registry.example.com/app", nil, &errcode.ErrorResponse{StatusCode: http.StatusForbidden}); rec != "" {
		t.Errorf("backupFailureRecommendation() = %q, want empty for 403", rec)
	}
	if rec := backupFailureRecommendation("registry.example.com/app", nil, errors.New("unauthorized")); rec != "" {
		t.Errorf("backupFailureRecommendation() = %q, want empty for an untyped unauthorized message", rec)
	}

	opts := &backupOptions{dryRun: true}
	opts.Configs = []string{"/tmp/auth.json"}
	err := reportPartialBackup(t.TempDir(), opts, logrus.New(),
		&displaytest.RecordingBackupMetadataHandler{Recorder: &displaytest.CallRecorder{}},
		[]metadata.BackupRepositoryResult{{Repository: "registry.example.com/app", Failed: true}},
		"registry.example.com/app", authErr)
	var oerr *oerrors.Error
	if !errors.As(err, &oerr) || !strings.Contains(oerr.Recommendation, "oras login registry.example.com") || !strings.Contains(oerr.Recommendation, "--registry-config") {
		t.Errorf("reportPartialBackup() error = %v, want a login recommendation that includes --registry-config", err)
	}
}

func Test_doBackup_dryRunPartialFailureIsNotReported(t *testing.T) {
	empty, err := oci.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	opts := &backupOptions{
		output:       filepath.Join(t.TempDir(), "backup"),
		outputFormat: outputFormatDir,
		dryRun:       true,
		sources: []backupSource{
			{repository: "localhost:5000/a", tags: []string{"v1"}},
			{repository: "localhost:5000/b"},
		},
	}
	recorder := &displaytest.CallRecorder{}
	err = doBackup(context.Background(), opts, logrus.New(), func(repo string) (oras.ReadOnlyGraphTarget, error) {
		if repo == "localhost:5000/a" {
			return newBackupTestSource(t), nil
		}
		return empty, nil
	}, nil, "", time.Now(),
		&displaytest.RecordingBackupStatusHandler{Recorder: recorder},
		&displaytest.RecordingBackupMetadataHandler{Recorder: recorder})
	if err == nil {
		t.Fatal("doBackup() error = nil, want the second repository to fail")
	}
	if slices.Contains(recorder.Snapshot(), "OnBackupPartial") {
		t.Errorf("handler calls = %v, want no OnBackupPartial for a dry run", recorder.Snapshot())
	}
}

type failNthTagsFoundHandler struct {
	displaytest.RecordingBackupMetadataHandler
	n       int
	failAt  int
	failErr error
}

func (h *failNthTagsFoundHandler) OnTagsFound(tags []string) error {
	h.n++
	if err := h.RecordingBackupMetadataHandler.OnTagsFound(tags); err != nil {
		return err
	}
	if h.n == h.failAt {
		return h.failErr
	}
	return nil
}

func Test_doBackup_tagsFoundErrorKeepsEarlierRepository(t *testing.T) {
	ctx := context.Background()
	dstRoot := t.TempDir()
	dst, err := oci.New(dstRoot)
	if err != nil {
		t.Fatal(err)
	}
	wantErr := errors.New("tags found failed")
	opts := &backupOptions{output: dstRoot, outputFormat: outputFormatDir, sources: []backupSource{
		{repository: "localhost:5000/a", tags: []string{"v1"}},
		{repository: "localhost:5000/b", tags: []string{"v1"}},
	}}
	recorder := &displaytest.CallRecorder{}
	err = doBackup(ctx, opts, logrus.New(), backupTestSources(newBackupTestSource(t)), dst, dstRoot, time.Now(),
		&displaytest.RecordingBackupStatusHandler{Recorder: recorder},
		&failNthTagsFoundHandler{
			RecordingBackupMetadataHandler: displaytest.RecordingBackupMetadataHandler{Recorder: recorder},
			failAt:                         2,
			failErr:                        wantErr,
		})
	if !errors.Is(err, wantErr) {
		t.Fatalf("doBackup() error = %v, want %v", err, wantErr)
	}
	// A print error does not stop the backup, so both repositories are kept.
	for _, ref := range []string{"localhost:5000/a:v1", "localhost:5000/b:v1"} {
		if _, err := dst.Resolve(ctx, ref); err != nil {
			t.Errorf("backup lost %s: %v", ref, err)
		}
	}
}

func Test_doBackup_partialTarKeepsSucceededRepositories(t *testing.T) {
	ctx := context.Background()
	dstRoot := t.TempDir()
	dst, err := oci.New(dstRoot)
	if err != nil {
		t.Fatal(err)
	}
	output := filepath.Join(t.TempDir(), "partial.tar")
	opts := &backupOptions{output: output, outputFormat: outputFormatTar, sources: []backupSource{
		{repository: "localhost:5000/a", tags: []string{"v1"}},
		{repository: "localhost:5000/b", tags: []string{"v1"}},
	}}
	recorder := &displaytest.CallRecorder{}
	err = doBackup(ctx, opts, logrus.New(), func(repo string) (oras.ReadOnlyGraphTarget, error) {
		if repo == "localhost:5000/a" {
			return newBackupTestSource(t), nil
		}
		return newBackupTestFetchFailureSource(t), nil
	}, dst, dstRoot, time.Now(),
		&displaytest.RecordingBackupStatusHandler{Recorder: recorder},
		&displaytest.RecordingBackupMetadataHandler{Recorder: recorder})
	if err == nil {
		t.Fatal("doBackup() error = nil, want the second repository to fail")
	}
	if _, err := os.Stat(output); err != nil {
		t.Fatalf("partial tar was not written: %v", err)
	}
	if !slices.Contains(recorder.Snapshot(), "OnBackupPartial") {
		t.Errorf("handler calls = %v, want OnBackupPartial", recorder.Snapshot())
	}
	if !slices.Contains(recorder.Snapshot(), "OnTarExported") {
		t.Errorf("handler calls = %v, want OnTarExported", recorder.Snapshot())
	}
}

func Test_doBackup_failedRepositoryRestoresExistingTags(t *testing.T) {
	ctx := context.Background()
	dstRoot := t.TempDir()
	dst, err := oci.New(dstRoot)
	if err != nil {
		t.Fatal(err)
	}

	repoB := memory.New()
	first, err := oras.PackManifest(ctx, repoB, oras.PackManifestVersion1_1, "application/example", oras.PackManifestOptions{})
	if err != nil {
		t.Fatal(err)
	}
	second, err := oras.PackManifest(ctx, repoB, oras.PackManifestVersion1_1, "application/example.v2", oras.PackManifestOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if err := repoB.Tag(ctx, first, "v1"); err != nil {
		t.Fatal(err)
	}
	if err := repoB.Tag(ctx, second, "v2"); err != nil {
		t.Fatal(err)
	}

	seed := &backupOptions{output: dstRoot, outputFormat: outputFormatDir, sources: []backupSource{
		{repository: "localhost:5000/b", tags: []string{"v1", "v2"}},
	}}
	recorder := &displaytest.CallRecorder{}
	if err := doBackup(ctx, seed, logrus.New(), func(string) (oras.ReadOnlyGraphTarget, error) {
		return repoB, nil
	}, dst, dstRoot, time.Now(),
		&displaytest.RecordingBackupStatusHandler{Recorder: recorder},
		&displaytest.RecordingBackupMetadataHandler{Recorder: recorder}); err != nil {
		t.Fatal(err)
	}
	oldV1, err := dst.Resolve(ctx, "localhost:5000/b:v1")
	if err != nil {
		t.Fatal(err)
	}
	oldV2, err := dst.Resolve(ctx, "localhost:5000/b:v2")
	if err != nil {
		t.Fatal(err)
	}

	updatedV1, err := oras.PackManifest(ctx, repoB, oras.PackManifestVersion1_1, "application/example.updated", oras.PackManifestOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if err := repoB.Tag(ctx, updatedV1, "v1"); err != nil {
		t.Fatal(err)
	}
	updatedV2, err := oras.PackManifest(ctx, repoB, oras.PackManifestVersion1_1, "application/example.v2.updated", oras.PackManifestOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if err := repoB.Tag(ctx, updatedV2, "v2"); err != nil {
		t.Fatal(err)
	}

	opts := &backupOptions{output: dstRoot, outputFormat: outputFormatDir, sources: []backupSource{
		{repository: "localhost:5000/a", tags: []string{"v1"}},
		{repository: "localhost:5000/b", tags: []string{"v1", "v2"}},
	}}
	err = doBackup(ctx, opts, logrus.New(), func(repo string) (oras.ReadOnlyGraphTarget, error) {
		if repo == "localhost:5000/a" {
			return newBackupTestSource(t), nil
		}
		return failDigestSource{ReadOnlyGraphTarget: repoB, digest: updatedV2.Digest}, nil
	}, dst, dstRoot, time.Now(),
		&displaytest.RecordingBackupStatusHandler{Recorder: recorder},
		&displaytest.RecordingBackupMetadataHandler{Recorder: recorder})
	if err == nil {
		t.Fatal("doBackup() error = nil, want the second tag of localhost:5000/b to fail")
	}
	if _, err := dst.Resolve(ctx, "localhost:5000/a:v1"); err != nil {
		t.Errorf("partial backup lost localhost:5000/a:v1: %v", err)
	}
	gotV1, err := dst.Resolve(ctx, "localhost:5000/b:v1")
	if err != nil {
		t.Fatalf("failed repository lost existing tag localhost:5000/b:v1: %v", err)
	}
	if gotV1.Digest != oldV1.Digest {
		t.Errorf("localhost:5000/b:v1 digest = %s, want previous digest %s", gotV1.Digest, oldV1.Digest)
	}
	gotV2, err := dst.Resolve(ctx, "localhost:5000/b:v2")
	if err != nil {
		t.Fatalf("failed repository lost existing tag localhost:5000/b:v2: %v", err)
	}
	if gotV2.Digest != oldV2.Digest {
		t.Errorf("localhost:5000/b:v2 digest = %s, want previous digest %s", gotV2.Digest, oldV2.Digest)
	}
}

func Test_doBackup_singleRepositoryFailureRestoresPreviousTags(t *testing.T) {
	ctx := context.Background()
	dstRoot := t.TempDir()
	dst, err := oci.New(dstRoot)
	if err != nil {
		t.Fatal(err)
	}
	repo := memory.New()
	first, err := oras.PackManifest(ctx, repo, oras.PackManifestVersion1_1, "application/example", oras.PackManifestOptions{})
	if err != nil {
		t.Fatal(err)
	}
	second, err := oras.PackManifest(ctx, repo, oras.PackManifestVersion1_1, "application/example.v2", oras.PackManifestOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if err := repo.Tag(ctx, first, "v1"); err != nil {
		t.Fatal(err)
	}
	if err := repo.Tag(ctx, second, "v2"); err != nil {
		t.Fatal(err)
	}

	opts := &backupOptions{output: dstRoot, outputFormat: outputFormatDir, sources: []backupSource{
		{repository: "localhost:5000/a", tags: []string{"v1", "v2"}},
	}}
	recorder := &displaytest.CallRecorder{}
	err = doBackup(ctx, opts, logrus.New(), func(string) (oras.ReadOnlyGraphTarget, error) {
		return failDigestSource{ReadOnlyGraphTarget: repo, digest: second.Digest}, nil
	}, dst, dstRoot, time.Now(),
		&displaytest.RecordingBackupStatusHandler{Recorder: recorder},
		&displaytest.RecordingBackupMetadataHandler{Recorder: recorder})
	if err == nil {
		t.Fatal("doBackup() error = nil, want the second tag to fail")
	}
	if _, err := dst.Resolve(ctx, "localhost:5000/a:v1"); err == nil {
		t.Error("failed single-repository backup left localhost:5000/a:v1 in a fresh output")
	}
}

func Test_doBackup_partialFailureKeepsExistingTar(t *testing.T) {
	ctx := context.Background()
	dstRoot := t.TempDir()
	dst, err := oci.New(dstRoot)
	if err != nil {
		t.Fatal(err)
	}
	output := filepath.Join(t.TempDir(), "backup.tar")
	want := []byte("previous complete backup")
	if err := os.WriteFile(output, want, 0o600); err != nil {
		t.Fatal(err)
	}
	opts := &backupOptions{
		output:        output,
		outputFormat:  outputFormatTar,
		outputExisted: true,
		sources: []backupSource{
			{repository: "localhost:5000/a", tags: []string{"v1"}},
			{repository: "localhost:5000/b", tags: []string{"v1"}},
		},
	}
	recorder := &displaytest.CallRecorder{}
	err = doBackup(ctx, opts, logrus.New(), func(repo string) (oras.ReadOnlyGraphTarget, error) {
		if repo == "localhost:5000/a" {
			return newBackupTestSource(t), nil
		}
		return newBackupTestFetchFailureSource(t), nil
	}, dst, dstRoot, time.Now(),
		&displaytest.RecordingBackupStatusHandler{Recorder: recorder},
		&displaytest.RecordingBackupMetadataHandler{Recorder: recorder})
	if err == nil {
		t.Fatal("doBackup() error = nil, want the second repository to fail")
	}
	got, err := os.ReadFile(output)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != string(want) {
		t.Errorf("existing tar content = %q, want %q", got, want)
	}
	if !slices.Contains(recorder.Snapshot(), "OnBackupPartial") {
		t.Errorf("handler calls = %v, want OnBackupPartial when the existing tar is kept", recorder.Snapshot())
	}
	if slices.Contains(recorder.Snapshot(), "OnTarExported") {
		t.Errorf("handler calls = %v, want no OnTarExported when the existing tar is kept", recorder.Snapshot())
	}
}

func Test_doBackup_failedRepositoryDropsReferrerLists(t *testing.T) {
	ctx := context.Background()
	dstRoot := t.TempDir()
	dst, err := oci.New(dstRoot)
	if err != nil {
		t.Fatal(err)
	}
	repoB := memory.New()
	first, err := oras.PackManifest(ctx, repoB, oras.PackManifestVersion1_1, "application/example", oras.PackManifestOptions{})
	if err != nil {
		t.Fatal(err)
	}
	second, err := oras.PackManifest(ctx, repoB, oras.PackManifestVersion1_1, "application/example.v2", oras.PackManifestOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if err := repoB.Tag(ctx, first, "v1"); err != nil {
		t.Fatal(err)
	}
	if err := repoB.Tag(ctx, second, "v2"); err != nil {
		t.Fatal(err)
	}
	packTestManifest(t, repoB, "application/vnd.example.sig", &first)
	listTag, err := referrersTag(first)
	if err != nil {
		t.Fatal(err)
	}
	opts := &backupOptions{
		output:           dstRoot,
		outputFormat:     outputFormatDir,
		includeReferrers: true,
		sources: []backupSource{
			{repository: "localhost:5000/a", tags: []string{"v1"}},
			{repository: "localhost:5000/b", tags: []string{"v1", "v2"}},
		},
	}
	recorder := &displaytest.CallRecorder{}
	err = doBackup(ctx, opts, logrus.New(), func(repo string) (oras.ReadOnlyGraphTarget, error) {
		if repo == "localhost:5000/a" {
			return newBackupTestSource(t), nil
		}
		return failDigestSource{ReadOnlyGraphTarget: repoB, digest: second.Digest}, nil
	}, dst, dstRoot, time.Now(),
		&displaytest.RecordingBackupStatusHandler{Recorder: recorder},
		&displaytest.RecordingBackupMetadataHandler{Recorder: recorder})
	if err == nil {
		t.Fatal("doBackup() error = nil, want the second tag of localhost:5000/b to fail")
	}
	if _, err := dst.Resolve(ctx, "localhost:5000/a:v1"); err != nil {
		t.Errorf("partial backup lost localhost:5000/a:v1: %v", err)
	}
	if _, err := dst.Resolve(ctx, "localhost:5000/b:v1"); err == nil {
		t.Error("failed repository left localhost:5000/b:v1 in the backup")
	}
	if _, err := dst.Resolve(ctx, "localhost:5000/b:"+listTag); err == nil {
		t.Error("failed repository left a referrer list in the backup")
	}
}

func Test_doBackup_stopTrackingError(t *testing.T) {
	for _, tt := range stopErrorTests() {
		t.Run(tt.name, func(t *testing.T) {
			dstRoot := t.TempDir()
			dst, err := oci.New(dstRoot)
			if err != nil {
				t.Fatal(err)
			}
			opts := &backupOptions{output: dstRoot, outputFormat: outputFormatDir, sources: []backupSource{{repository: "example", tags: []string{"v1"}}}}
			metadataHandler := &displaytest.RecordingBackupMetadataHandler{Recorder: &displaytest.CallRecorder{}}
			if err := doBackup(context.Background(), opts, logrus.New(), backupTestSources(newBackupTestSource(t)), dst, dstRoot, time.Now(), tt.handler, metadataHandler); !errors.Is(err, tt.wantErr) {
				t.Errorf("doBackup() error = %v, want %v", err, tt.wantErr)
			}
		})
	}
}
