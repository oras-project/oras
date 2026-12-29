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
	"errors"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	ocispec "github.com/opencontainers/image-spec/specs-go/v1"
	"github.com/oras-project/oras-go/v3"
	"github.com/oras-project/oras-go/v3/content"
	"github.com/oras-project/oras-go/v3/content/memory"
	"github.com/oras-project/oras-go/v3/content/oci"
	"oras.land/oras/cmd/oras/internal/display/displaytest"
	oerrors "oras.land/oras/cmd/oras/internal/errors"
	"oras.land/oras/internal/docker"
	orasio "oras.land/oras/internal/io"
	"oras.land/oras/internal/logutil"
)

func newRestoreTestTar(t *testing.T) string {
	t.Helper()
	return newRestoreTestTarWithRefs(t, "v1")
}

// newRestoreTestTarWithRefs creates a backup tar archive holding one manifest
// for each ref, stored under that ref in org.opencontainers.image.ref.name.
func newRestoreTestTarWithRefs(t *testing.T, refs ...string) string {
	t.Helper()
	layoutDir := newRestoreTestLayout(t, refs...)
	tarPath := filepath.Join(t.TempDir(), "backup.tar")
	tarFile, err := os.Create(tarPath)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tarFile.Close() }()
	if err := orasio.TarDirectory(tarFile, layoutDir); err != nil {
		t.Fatal(err)
	}
	return tarPath
}

// newRestoreTestLayout creates an OCI layout directory holding one manifest for
// each ref, stored under that ref in org.opencontainers.image.ref.name.
func newRestoreTestLayout(t *testing.T, refs ...string) string {
	t.Helper()
	ctx := context.Background()
	layoutDir := t.TempDir()
	layout, err := oci.New(layoutDir)
	if err != nil {
		t.Fatal(err)
	}
	for _, ref := range refs {
		desc, err := oras.PackManifest(ctx, layout, oras.PackManifestVersion1_1, "application/example", oras.PackManifestOptions{
			ManifestAnnotations: map[string]string{"ref": ref},
		})
		if err != nil {
			t.Fatal(err)
		}
		if err := layout.Tag(ctx, desc, ref); err != nil {
			t.Fatal(err)
		}
	}
	return layoutDir
}

// newRestoreTestTargets returns a function that creates an in-memory
// repository for each target repository, and the repositories it created.
func newRestoreTestTargets() (func(string) (oras.GraphTarget, error), map[string]*memory.Store) {
	stores := make(map[string]*memory.Store)
	return func(repo string) (oras.GraphTarget, error) {
		store, ok := stores[repo]
		if !ok {
			store = memory.New()
			stores[repo] = store
		}
		return store, nil
	}, stores
}

func Test_doRestore_handlerCalls(t *testing.T) {
	opts := &restoreOptions{input: newRestoreTestTar(t), target: "localhost:5000/example"}
	recorder := &displaytest.CallRecorder{}
	statusHandler := &displaytest.RecordingRestoreStatusHandler{Recorder: recorder}
	metadataHandler := &displaytest.RecordingRestoreMetadataHandler{Recorder: recorder}

	newTarget, _ := newRestoreTestTargets()
	if err := doRestore(context.Background(), opts, slog.New(slog.DiscardHandler), newTarget, time.Now(), statusHandler, metadataHandler); err != nil {
		t.Fatal(err)
	}

	calls := recorder.Snapshot()
	if len(calls) < 6 {
		t.Fatalf("handler calls = %v, want at least 6", calls)
	}
	if got, want := calls[:3], []string{"OnTarLoaded", "OnTagsFound", "TrackTarget"}; !reflect.DeepEqual(got, want) {
		t.Errorf("first handler calls = %v, want %v", got, want)
	}
	if got, want := calls[len(calls)-3:], []string{"StopTrackTarget", "OnArtifactPushed", "OnRestoreCompleted"}; !reflect.DeepEqual(got, want) {
		t.Errorf("last handler calls = %v, want %v", got, want)
	}
}

func Test_doRestore_dryRun(t *testing.T) {
	opts := &restoreOptions{input: newRestoreTestTar(t), target: "localhost:5000/example", dryRun: true}
	recorder := &displaytest.CallRecorder{}
	statusHandler := &displaytest.RecordingRestoreStatusHandler{Recorder: recorder}
	metadataHandler := &displaytest.RecordingRestoreMetadataHandler{Recorder: recorder}

	newTarget, _ := newRestoreTestTargets()
	if err := doRestore(context.Background(), opts, slog.New(slog.DiscardHandler), newTarget, time.Now(), statusHandler, metadataHandler); err != nil {
		t.Fatal(err)
	}

	want := []string{"OnTarLoaded", "OnTagsFound", "OnArtifactPushed", "OnRestoreCompleted"}
	if got := recorder.Snapshot(); !reflect.DeepEqual(got, want) {
		t.Errorf("handler calls = %v, want %v", got, want)
	}
}

func Test_doRestore_dryRunWarnsWhenReplacingIndex(t *testing.T) {
	ctx := context.Background()
	store := memory.New()
	index, err := oras.PushBytes(ctx, store, ocispec.MediaTypeImageIndex, []byte(`{"schemaVersion":2,"manifests":[]}`))
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Tag(ctx, index, "v1"); err != nil {
		t.Fatal(err)
	}

	var logs bytes.Buffer
	logger := slog.New(logutil.NewTextHandler(&logs, slog.LevelInfo))
	opts := &restoreOptions{input: newRestoreTestTar(t), target: "localhost:5000/example", dryRun: true}
	newTarget := func(string) (oras.GraphTarget, error) { return store, nil }
	recorder := &displaytest.CallRecorder{}
	statusHandler := &displaytest.RecordingRestoreStatusHandler{Recorder: recorder}
	metadataHandler := &displaytest.RecordingRestoreMetadataHandler{Recorder: recorder}

	if err := doRestore(ctx, opts, logger, newTarget, time.Now(), statusHandler, metadataHandler); err != nil {
		t.Fatal(err)
	}
	if got := logs.String(); !strings.Contains(got, "[WARNING]: ") || !strings.Contains(got, `tag "v1" currently points to multi-platform index`) {
		t.Fatalf("logs = %q, want index replacement warning", got)
	}
	got, err := store.Resolve(ctx, "v1")
	if err != nil {
		t.Fatal(err)
	}
	if got.Digest != index.Digest {
		t.Errorf("dry run changed tag v1 from %s to %s", index.Digest, got.Digest)
	}
}

func Test_warnIfReplacingIndex(t *testing.T) {
	tests := []struct {
		name              string
		existingMediaType string
		rootMediaType     string
		sameDescriptor    bool
		sameDigest        bool
		wantWarning       bool
	}{
		{name: "OCI index replaced by manifest", existingMediaType: ocispec.MediaTypeImageIndex, rootMediaType: ocispec.MediaTypeImageManifest, wantWarning: true},
		{name: "Docker manifest list replaced by manifest", existingMediaType: docker.MediaTypeManifestList, rootMediaType: ocispec.MediaTypeImageManifest, wantWarning: true},
		{name: "missing destination tag", rootMediaType: ocispec.MediaTypeImageManifest},
		{name: "same index", existingMediaType: ocispec.MediaTypeImageIndex, rootMediaType: ocispec.MediaTypeImageIndex, sameDescriptor: true},
		{name: "same digest", existingMediaType: ocispec.MediaTypeImageIndex, rootMediaType: ocispec.MediaTypeImageManifest, sameDigest: true},
		{name: "index replaced by index", existingMediaType: ocispec.MediaTypeImageIndex, rootMediaType: ocispec.MediaTypeImageIndex},
		{name: "manifest replaced by manifest", existingMediaType: ocispec.MediaTypeImageManifest, rootMediaType: ocispec.MediaTypeImageManifest},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctx := context.Background()
			var target oras.ReadOnlyTarget = memory.New()
			root := content.NewDescriptorFromBytes(tt.rootMediaType, []byte("root"))
			if tt.existingMediaType != "" {
				existing := content.NewDescriptorFromBytes(tt.existingMediaType, []byte("existing"))
				target = &staticResolveTarget{Store: memory.New(), desc: existing}
				if tt.sameDescriptor {
					root = existing
				} else if tt.sameDigest {
					root.Digest = existing.Digest
				}
			}

			var logs bytes.Buffer
			logger := slog.New(logutil.NewTextHandler(&logs, slog.LevelInfo))
			warnIfReplacingIndex(ctx, target, "v1", root, "restoring", logger)

			gotWarning := strings.Contains(logs.String(), "[WARNING]: ")
			if gotWarning != tt.wantWarning {
				t.Errorf("logs = %q, wantWarning %v", logs.String(), tt.wantWarning)
			}
		})
	}
}

type staticResolveTarget struct {
	*memory.Store
	desc ocispec.Descriptor
}

func (t *staticResolveTarget) Resolve(context.Context, string) (ocispec.Descriptor, error) {
	return t.desc, nil
}

type resolveOnceFailingTarget struct {
	*memory.Store
	err    error
	failed bool
}

func (t *resolveOnceFailingTarget) Resolve(ctx context.Context, reference string) (ocispec.Descriptor, error) {
	if !t.failed {
		t.failed = true
		return ocispec.Descriptor{}, t.err
	}
	return t.Store.Resolve(ctx, reference)
}

func Test_doRestore_continuesWhenReplacementCheckFails(t *testing.T) {
	ctx := context.Background()
	wantErr := errors.New("destination resolve unavailable")
	store := &resolveOnceFailingTarget{Store: memory.New(), err: wantErr}
	newTarget := func(string) (oras.GraphTarget, error) { return store, nil }
	var logs bytes.Buffer
	logger := slog.New(logutil.NewTextHandler(&logs, slog.LevelDebug))
	opts := &restoreOptions{input: newRestoreTestTar(t), target: "localhost:5000/example"}
	recorder := &displaytest.CallRecorder{}
	statusHandler := &displaytest.RecordingRestoreStatusHandler{Recorder: recorder}
	metadataHandler := &displaytest.RecordingRestoreMetadataHandler{Recorder: recorder}

	if err := doRestore(ctx, opts, logger, newTarget, time.Now(), statusHandler, metadataHandler); err != nil {
		t.Fatalf("doRestore() error = %v, want restore to continue", err)
	}
	if _, err := store.Store.Resolve(ctx, "v1"); err != nil {
		t.Fatalf("tag v1 was not restored: %v", err)
	}
	if got := logs.String(); !strings.Contains(got, "[DEBUG]: ") || !strings.Contains(got, wantErr.Error()) {
		t.Errorf("logs = %q, want debug message for resolve failure", got)
	}
}

func Test_doRestore_artifactPushedError(t *testing.T) {
	opts := &restoreOptions{input: newRestoreTestTar(t), target: "localhost:5000/example"}
	wantErr := errors.New("artifact pushed failed")
	recorder := &displaytest.CallRecorder{}
	statusHandler := &displaytest.RecordingRestoreStatusHandler{Recorder: recorder}
	metadataHandler := &displaytest.RecordingRestoreMetadataHandler{Recorder: recorder, ArtifactPushedErr: wantErr}

	newTarget, _ := newRestoreTestTargets()
	err := doRestore(context.Background(), opts, slog.New(slog.DiscardHandler), newTarget, time.Now(), statusHandler, metadataHandler)
	if !errors.Is(err, wantErr) {
		t.Fatalf("doRestore() error = %v, want %v", err, wantErr)
	}
	if calls := recorder.Snapshot(); slices.Contains(calls, "OnRestoreCompleted") {
		t.Errorf("handler calls = %v, want no OnRestoreCompleted after an error", calls)
	}
}

func Test_doRestore_fullReferenceBackup(t *testing.T) {
	tests := []struct {
		name   string
		refs   []string
		target string
		// target repository -> restored tags
		want map[string][]string
	}{
		{
			name:   "full references, all tags",
			refs:   []string{"localhost:5000/example:v1", "localhost:5000/example:v2"},
			target: "registry.example.com/ns",
			want:   map[string][]string{"registry.example.com/ns/example": {"v1", "v2"}},
		},
		{
			name:   "multiple repositories to a registry",
			refs:   []string{"docker.io/library/redis:7.2", "ghcr.io/oras-project/oras:v1"},
			target: "registry.example.com",
			want: map[string][]string{
				"registry.example.com/library/redis":     {"7.2"},
				"registry.example.com/oras-project/oras": {"v1"},
			},
		},
		{
			name:   "same tag in multiple repositories",
			refs:   []string{"localhost:5000/a:v1", "localhost:5000/b:v1"},
			target: "registry.example.com/ns",
			want: map[string][]string{
				"registry.example.com/ns/a": {"v1"},
				"registry.example.com/ns/b": {"v1"},
			},
		},
		{
			name:   "tag-only backup from an earlier version",
			refs:   []string{"v1"},
			target: "registry.example.com/example",
			want:   map[string][]string{"registry.example.com/example": {"v1"}},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctx := context.Background()
			opts := &restoreOptions{input: newRestoreTestTarWithRefs(t, tt.refs...), target: tt.target}
			recorder := &displaytest.CallRecorder{}
			statusHandler := &displaytest.RecordingRestoreStatusHandler{Recorder: recorder}
			metadataHandler := &displaytest.RecordingRestoreMetadataHandler{Recorder: recorder}
			newTarget, stores := newRestoreTestTargets()

			if err := doRestore(ctx, opts, slog.New(slog.DiscardHandler), newTarget, time.Now(), statusHandler, metadataHandler); err != nil {
				t.Fatal(err)
			}

			if len(stores) != len(tt.want) {
				t.Errorf("restored to %d repositories, want %d", len(stores), len(tt.want))
			}
			for repo, tags := range tt.want {
				store, ok := stores[repo]
				if !ok {
					t.Errorf("nothing restored to %q", repo)
					continue
				}
				for _, tag := range tags {
					if _, err := store.Resolve(ctx, tag); err != nil {
						t.Errorf("tag %q not restored to %q: %v", tag, repo, err)
					}
				}
				for _, ref := range tt.refs {
					if slices.Contains(tags, ref) {
						continue
					}
					if _, err := store.Resolve(ctx, ref); err == nil {
						t.Errorf("stored reference %q was pushed as a tag to %q", ref, repo)
					}
				}
			}
		})
	}
}

func Test_doRestore_layoutDirectory(t *testing.T) {
	ctx := context.Background()
	opts := &restoreOptions{input: newRestoreTestLayout(t, "v1"), target: "localhost:5000/example"}
	recorder := &displaytest.CallRecorder{}
	statusHandler := &displaytest.RecordingRestoreStatusHandler{Recorder: recorder}
	metadataHandler := &displaytest.RecordingRestoreMetadataHandler{Recorder: recorder}
	newTarget, stores := newRestoreTestTargets()

	if err := doRestore(ctx, opts, slog.New(slog.DiscardHandler), newTarget, time.Now(), statusHandler, metadataHandler); err != nil {
		t.Fatal(err)
	}
	store, ok := stores["localhost:5000/example"]
	if !ok {
		t.Fatalf("nothing restored to %q", "localhost:5000/example")
	}
	if _, err := store.Resolve(ctx, "v1"); err != nil {
		t.Errorf("tag %q not restored: %v", "v1", err)
	}
}

func Test_doRestore_nonLayoutDirectory(t *testing.T) {
	for _, dryRun := range []bool{false, true} {
		input := t.TempDir()
		if err := os.WriteFile(filepath.Join(input, "README.md"), []byte("hi"), 0600); err != nil {
			t.Fatal(err)
		}
		opts := &restoreOptions{input: input, target: "localhost:5000/example", dryRun: dryRun}
		recorder := &displaytest.CallRecorder{}
		statusHandler := &displaytest.RecordingRestoreStatusHandler{Recorder: recorder}
		metadataHandler := &displaytest.RecordingRestoreMetadataHandler{Recorder: recorder}
		newTarget, stores := newRestoreTestTargets()

		err := doRestore(context.Background(), opts, slog.New(slog.DiscardHandler), newTarget, time.Now(), statusHandler, metadataHandler)
		if !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("dryRun=%v: doRestore() error = %v, want error wrapping fs.ErrNotExist", dryRun, err)
		}
		var oerr *oerrors.Error
		if !errors.As(err, &oerr) || !strings.Contains(oerr.Recommendation, "oras backup") {
			t.Errorf("dryRun=%v: doRestore() error = %v, want a recommendation to use an OCI layout from oras backup", dryRun, err)
		}
		if len(stores) != 0 {
			t.Errorf("dryRun=%v: restored to %v, want nothing pushed", dryRun, stores)
		}
		for _, name := range []string{"oci-layout", "index.json", "blobs"} {
			if _, err := os.Stat(filepath.Join(input, name)); !errors.Is(err, fs.ErrNotExist) {
				t.Errorf("dryRun=%v: os.Stat(%q) error = %v, want fs.ErrNotExist", dryRun, name, err)
			}
		}
	}
}

func Test_doRestore_emptyLayoutDirectory(t *testing.T) {
	for _, dryRun := range []bool{false, true} {
		input := newRestoreTestLayout(t)
		opts := &restoreOptions{input: input, target: "localhost:5000/example", dryRun: dryRun}
		recorder := &displaytest.CallRecorder{}
		statusHandler := &displaytest.RecordingRestoreStatusHandler{Recorder: recorder}
		metadataHandler := &displaytest.RecordingRestoreMetadataHandler{Recorder: recorder}
		newTarget, stores := newRestoreTestTargets()

		err := doRestore(context.Background(), opts, slog.New(slog.DiscardHandler), newTarget, time.Now(), statusHandler, metadataHandler)
		var oerr *oerrors.Error
		if !errors.As(err, &oerr) || !strings.Contains(oerr.Error(), "no tags found") {
			t.Fatalf("dryRun=%v: doRestore() error = %v, want a no tags found error", dryRun, err)
		}
		for _, want := range []string{
			"oras repo ls --oci-layout-path " + input,
			"oras repo tags --oci-layout-path " + input + " <registry>/<repository>",
		} {
			if !strings.Contains(oerr.Recommendation, want) {
				t.Errorf("dryRun=%v: recommendation %q does not suggest %q", dryRun, oerr.Recommendation, want)
			}
		}
		if len(stores) != 0 {
			t.Errorf("dryRun=%v: restored to %v, want nothing pushed", dryRun, stores)
		}
	}
}

func Test_doRestore_collision(t *testing.T) {
	refs := []string{"docker.io/library/nginx:1.25", "mirror.gcr.io/library/nginx:1.25"}
	for _, dryRun := range []bool{false, true} {
		opts := &restoreOptions{input: newRestoreTestTarWithRefs(t, refs...), target: "registry.example.com", dryRun: dryRun}
		recorder := &displaytest.CallRecorder{}
		statusHandler := &displaytest.RecordingRestoreStatusHandler{Recorder: recorder}
		metadataHandler := &displaytest.RecordingRestoreMetadataHandler{Recorder: recorder}
		newTarget, stores := newRestoreTestTargets()

		err := doRestore(context.Background(), opts, slog.New(slog.DiscardHandler), newTarget, time.Now(), statusHandler, metadataHandler)
		var oerr *oerrors.Error
		if !errors.As(err, &oerr) || !errors.Is(err, errRepositoryCollision) {
			t.Fatalf("dryRun=%v: doRestore() error = %v, want a collision", dryRun, err)
		}
		if !strings.Contains(oerr.Recommendation, "--preserve-source-registry") || !strings.Contains(oerr.Recommendation, "--rules") {
			t.Errorf("dryRun=%v: recommendation %q does not suggest --preserve-source-registry and --rules", dryRun, oerr.Recommendation)
		}
		if len(stores) != 0 {
			t.Errorf("dryRun=%v: restored to %v, want nothing pushed", dryRun, stores)
		}
	}
}

func Test_resolveRestoreRefs(t *testing.T) {
	ctx := context.Background()
	newLayout := func(t *testing.T, refs ...string) oras.ReadOnlyGraphTarget {
		t.Helper()
		layout, err := oci.NewFromTar(ctx, newRestoreTestTarWithRefs(t, refs...))
		if err != nil {
			t.Fatal(err)
		}
		return layout
	}

	t.Run("maps stored references to tags", func(t *testing.T) {
		srcRefs, tags, roots, _, err := resolveRestoreRefs(ctx, newLayout(t, "localhost:5000/example:v1"))
		if err != nil {
			t.Fatal(err)
		}
		if want := []string{"localhost:5000/example:v1"}; !reflect.DeepEqual(srcRefs, want) {
			t.Errorf("srcRefs = %v, want %v", srcRefs, want)
		}
		if want := []string{"v1"}; !reflect.DeepEqual(tags, want) {
			t.Errorf("tags = %v, want %v", tags, want)
		}
		if len(roots) != 1 {
			t.Errorf("roots = %v, want 1 descriptor", roots)
		}
	})

	t.Run("same tag in two repositories", func(t *testing.T) {
		srcRefs, tags, roots, _, err := resolveRestoreRefs(ctx, newLayout(t, "localhost:5000/a:v1", "localhost:5000/b:v1"))
		if err != nil {
			t.Fatal(err)
		}
		slices.Sort(srcRefs)
		if want := []string{"localhost:5000/a:v1", "localhost:5000/b:v1"}; !reflect.DeepEqual(srcRefs, want) {
			t.Errorf("srcRefs = %v, want %v", srcRefs, want)
		}
		if want := []string{"v1", "v1"}; !reflect.DeepEqual(tags, want) {
			t.Errorf("tags = %v, want %v", tags, want)
		}
		if len(roots) != 2 {
			t.Errorf("roots = %v, want 2 descriptors", roots)
		}
	})

	t.Run("invalid entry fails restoring all tags", func(t *testing.T) {
		_, _, _, _, err := resolveRestoreRefs(ctx, newLayout(t, "localhost:5000/example:v1", "localhost:5000/example"))
		if err == nil {
			t.Error("expected an error for an entry without a tag")
		}
	})
}

func Test_tagFromRefName(t *testing.T) {
	tests := []struct {
		name    string
		refName string
		want    string
		wantErr bool
	}{
		{name: "tag only", refName: "v1.0", want: "v1.0"},
		{name: "invalid tag only", refName: "invalid+tag", wantErr: true},
		{name: "full reference", refName: "docker.io/library/alpine:3.19", want: "3.19"},
		{name: "registry with port", refName: "localhost:5000/repo:v1", want: "v1"},
		{name: "nested repository", refName: "registry.example.com/a/b/c:latest", want: "latest"},
		{name: "digest reference", refName: "localhost:5000/repo@sha256:4b7ce07002c69e8f3d704a9c5d6fd3053be500b7f1c69fc0d80990c2ad8dd412", wantErr: true},
		{name: "tag and digest", refName: "localhost:5000/repo:v1@sha256:4b7ce07002c69e8f3d704a9c5d6fd3053be500b7f1c69fc0d80990c2ad8dd412", wantErr: true},
		{name: "repository without tag", refName: "localhost:5000/repo", wantErr: true},
		{name: "invalid reference", refName: "localhost:5000/Repo:v1", wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := tagFromRefName(tt.refName)
			if (err != nil) != tt.wantErr {
				t.Fatalf("tagFromRefName(%q) error = %v, wantErr %v", tt.refName, err, tt.wantErr)
			}
			if got != tt.want {
				t.Errorf("tagFromRefName(%q) = %q, want %q", tt.refName, got, tt.want)
			}
		})
	}
}

func Test_restoreTargets(t *testing.T) {
	tests := []struct {
		name                   string
		target                 string
		srcRefs                []string
		preserveSourceRegistry bool
		want                   []string
		wantErr                bool
	}{
		{
			name:    "registry target",
			target:  "harbor.local",
			srcRefs: []string{"docker.io/library/redis:7.2", "ghcr.io/oras-project/oras:v1.3.0"},
			want:    []string{"harbor.local/library/redis", "harbor.local/oras-project/oras"},
		},
		{
			name:    "namespace target",
			target:  "harbor.local/myproject",
			srcRefs: []string{"docker.io/library/redis:7.2"},
			want:    []string{"harbor.local/myproject/library/redis"},
		},
		{
			name:    "single repository is not restored to the target itself",
			target:  "harbor.local/myproject/redis",
			srcRefs: []string{"docker.io/library/redis:7.2"},
			want:    []string{"harbor.local/myproject/redis/library/redis"},
		},
		{
			name:    "registry with port",
			target:  "localhost:5000",
			srcRefs: []string{"localhost:5001/repo:v1", "localhost:5001/repo:v2"},
			want:    []string{"localhost:5000/repo", "localhost:5000/repo"},
		},
		{
			name:                   "preserve source registry",
			target:                 "harbor.local",
			srcRefs:                []string{"docker.io/library/nginx:1.25", "mirror.gcr.io/library/nginx:1.25"},
			preserveSourceRegistry: true,
			want:                   []string{"harbor.local/docker.io/library/nginx", "harbor.local/mirror.gcr.io/library/nginx"},
		},
		{
			name:                   "preserve source registry with a port",
			target:                 "harbor.local",
			srcRefs:                []string{"localhost:5000/repo:v1"},
			preserveSourceRegistry: true,
			want:                   []string{"harbor.local/localhost_5000/repo"},
		},
		{
			name:                   "preserve source registry with an uppercase host",
			target:                 "harbor.local",
			srcRefs:                []string{"Registry.Example.com/app:v1"},
			preserveSourceRegistry: true,
			want:                   []string{"harbor.local/registry.example.com/app"},
		},
		{
			name:                   "preserve source registry with an IPv6 literal host",
			target:                 "harbor.local",
			srcRefs:                []string{"[::1]:5000/app:v1"},
			preserveSourceRegistry: true,
			wantErr:                true,
		},
		{
			name:    "hosts with and without a port collide",
			target:  "harbor.local",
			srcRefs: []string{"localhost:5000/app:v1", "registry.example.com/app:v1"},
			wantErr: true,
		},
		{
			name:                   "hosts with and without a port with preserve source registry",
			target:                 "harbor.local",
			srcRefs:                []string{"localhost:5000/app:v1", "registry.example.com/app:v1"},
			preserveSourceRegistry: true,
			want:                   []string{"harbor.local/localhost_5000/app", "harbor.local/registry.example.com/app"},
		},
		{
			name:                   "encoded host collides with a host using '_'",
			target:                 "harbor.local",
			srcRefs:                []string{"a:5000/app:v1", "a_5000/app:v1"},
			preserveSourceRegistry: true,
			wantErr:                true,
		},
		{
			name:                   "preserve source registry that encodes to an invalid repository",
			target:                 "harbor.local",
			srcRefs:                []string{"registry.example.com./app:v1"}, // a trailing dot is valid in a host name
			preserveSourceRegistry: true,
			wantErr:                true,
		},
		{
			name:    "invalid reference in the backup",
			target:  "harbor.local",
			srcRefs: []string{"registry.example.com:5000:6000/app:v1"},
			wantErr: true,
		},
		{
			name:    "target repository of 255 characters",
			target:  "harbor.local/ns",
			srcRefs: []string{"registry.example.com/" + strings.Repeat("a", 252) + ":v1"},
			want:    []string{"harbor.local/ns/" + strings.Repeat("a", 252)},
		},
		{
			name:                   "target repository longer than 255 characters",
			target:                 "harbor.local/ns",
			srcRefs:                []string{"registry.example.com/" + strings.Repeat("a", 240) + ":v1"},
			preserveSourceRegistry: true,
			wantErr:                true,
		},
		{
			name:    "collision",
			target:  "harbor.local",
			srcRefs: []string{"docker.io/library/nginx:1.25", "mirror.gcr.io/library/nginx:1.25"},
			wantErr: true,
		},
		{
			name:    "multiple collisions",
			target:  "harbor.local",
			srcRefs: []string{"docker.io/library/nginx:1.25", "mirror.gcr.io/library/nginx:1.25", "mirror.gcr.io/library/nginx:1.26", "docker.io/library/redis:7.2", "mirror.gcr.io/library/redis:7.2"},
			wantErr: true,
		},
		{
			name:    "tag-only backup from an earlier version",
			target:  "harbor.local/myproject/redis",
			srcRefs: []string{"v1", "v2"},
			want:    []string{"harbor.local/myproject/redis", "harbor.local/myproject/redis"},
		},
		{
			name:    "tag-only backup to a registry",
			target:  "harbor.local",
			srcRefs: []string{"v1"},
			wantErr: true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := restoreTargets(tt.target, tt.srcRefs, tt.preserveSourceRegistry)
			if (err != nil) != tt.wantErr {
				t.Fatalf("restoreTargets() error = %v, wantErr %v", err, tt.wantErr)
			}
			if !reflect.DeepEqual(got, tt.want) {
				t.Errorf("restoreTargets() = %v, want %v", got, tt.want)
			}
		})
	}
}

func Test_restoreTargets_reportsEveryCollision(t *testing.T) {
	srcRefs := []string{
		"docker.io/library/nginx:1.25",
		"mirror.gcr.io/library/nginx:1.25",
		"mirror.gcr.io/library/nginx:1.26", // a second tag of a colliding repository is not listed again
		"docker.io/library/redis:7.2",
		"mirror.gcr.io/library/redis:7.2",
	}
	_, err := restoreTargets("harbor.local", srcRefs, false)
	if err == nil {
		t.Fatal("expected an error for colliding repositories")
	}
	for _, want := range []string{
		`"docker.io/library/nginx" and "mirror.gcr.io/library/nginx" both restore to "harbor.local/library/nginx"`,
		`"docker.io/library/redis" and "mirror.gcr.io/library/redis" both restore to "harbor.local/library/redis"`,
	} {
		if got := strings.Count(err.Error(), want); got != 1 {
			t.Errorf("error %q lists %q %d time(s), want 1", err, want, got)
		}
	}
}

func Test_restoreTargets_preserveSourceRegistryWithPort(t *testing.T) {
	got, err := restoreTargets("harbor.local", []string{"localhost:5000/repo:v1"}, true)
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"harbor.local/localhost_5000/repo"}; !reflect.DeepEqual(got, want) {
		t.Errorf("restoreTargets() = %v, want %v", got, want)
	}

	_, err = restoreTargets("harbor.local", []string{"[::1]:5000/repo:v1"}, true)
	if err == nil {
		t.Fatal("expected an error for an IPv6 literal source registry")
	}
	if !strings.Contains(err.Error(), `IPv6 literal host "[::1]:5000"`) {
		t.Errorf("error = %q, want it to name the IPv6 literal host", err)
	}
}

func Test_encodeRegistryComponent(t *testing.T) {
	tests := []struct {
		host    string
		want    string
		wantErr bool
	}{
		{host: "docker.io", want: "docker.io"},
		{host: "Registry.Example.com", want: "registry.example.com"},
		{host: "registry.lan:5000", want: "registry.lan_5000"},
		{host: "localhost:5000", want: "localhost_5000"},
		{host: "[::1]:5000", wantErr: true},
		{host: "[::1]", wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.host, func(t *testing.T) {
			got, err := encodeRegistryComponent(tt.host)
			if (err != nil) != tt.wantErr {
				t.Fatalf("encodeRegistryComponent(%q) error = %v, wantErr %v", tt.host, err, tt.wantErr)
			}
			if got != tt.want {
				t.Errorf("encodeRegistryComponent(%q) = %q, want %q", tt.host, got, tt.want)
			}
		})
	}
}

func Test_parseRestoreTarget(t *testing.T) {
	tests := []struct {
		name    string
		target  string
		want    string
		wantErr bool
	}{
		{name: "registry", target: "harbor.local", want: "harbor.local"},
		{name: "registry with port", target: "localhost:5000", want: "localhost:5000"},
		{name: "namespace", target: "harbor.local/myproject", want: "harbor.local/myproject"},
		{name: "registry with port and namespace", target: "localhost:5000/a/b", want: "localhost:5000/a/b"},
		{name: "namespace with tags", target: "harbor.local/myproject:v1,v2", wantErr: true},
		{name: "namespace with tag", target: "harbor.local/myproject:v1", wantErr: true},
		{name: "empty", target: "", wantErr: true},
		{name: "invalid registry", target: "harbor local", wantErr: true},
		{name: "invalid namespace", target: "harbor.local/MyProject", wantErr: true},
		{name: "digest", target: "harbor.local/myproject@sha256:4b7ce07002c69e8f3d704a9c5d6fd3053be500b7f1c69fc0d80990c2ad8dd412", wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := parseRestoreTarget(tt.target)
			if (err != nil) != tt.wantErr {
				t.Fatalf("parseRestoreTarget(%q) error = %v, wantErr %v", tt.target, err, tt.wantErr)
			}
			if got != tt.want {
				t.Errorf("parseRestoreTarget(%q) = %q, want %q", tt.target, got, tt.want)
			}
		})
	}
}

func Test_parseRestoreTarget_rejectsURLSchemes(t *testing.T) {
	tests := []string{
		"https://harbor.local/myproject",
		"http://localhost:5000",
		"http://localhost:5000/myproject",
		"oci://harbor.local/myproject",
	}
	for _, target := range tests {
		t.Run(target, func(t *testing.T) {
			_, err := parseRestoreTarget(target)
			if err == nil {
				t.Fatalf("parseRestoreTarget(%q) = nil, want URL scheme error", target)
			}
			if !strings.Contains(err.Error(), "URL schemes are not supported") {
				t.Errorf("parseRestoreTarget(%q) error = %q, want URL scheme error", target, err)
			}
		})
	}
}

func Test_parseIncludePattern(t *testing.T) {
	tests := []struct {
		pattern        string
		wantRepository string
		wantTag        bool
		wantErr        bool
	}{
		{pattern: "library/alpine", wantRepository: "library/alpine"},
		{pattern: "library/alpine:3.19.0", wantRepository: "library/alpine", wantTag: true},
		{pattern: "registry.lan:5000/app", wantRepository: "registry.lan:5000/app"},
		{pattern: "registry.lan:5000/app:v1", wantRepository: "registry.lan:5000/app", wantTag: true},
		{pattern: "registry.lan:5000", wantRepository: "registry.lan", wantTag: true}, // a pattern without '/' is a repository
		{pattern: "*:v1", wantRepository: "*", wantTag: true},
		{pattern: "*", wantRepository: "*"},
		{pattern: "library/alpine@sha256:4b7ce07002c69e8f3d704a9c5d6fd3053be500b7f1c69fc0d80990c2ad8dd412", wantErr: true},
		{pattern: "library/alpine:", wantErr: true},
		{pattern: ":v1", wantErr: true},
		{pattern: "", wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.pattern, func(t *testing.T) {
			got, err := parseIncludePattern(tt.pattern)
			if (err != nil) != tt.wantErr {
				t.Fatalf("parseIncludePattern(%q) error = %v, wantErr %v", tt.pattern, err, tt.wantErr)
			}
			if tt.wantErr {
				return
			}
			if got.repositoryPart != tt.wantRepository {
				t.Errorf("parseIncludePattern(%q) repository = %q, want %q", tt.pattern, got.repositoryPart, tt.wantRepository)
			}
			if (got.tag != nil) != tt.wantTag {
				t.Errorf("parseIncludePattern(%q) has tag = %v, want %v", tt.pattern, got.tag != nil, tt.wantTag)
			}
		})
	}
}

func Test_parseIncludePatterns(t *testing.T) {
	got, err := parseIncludePatterns([]string{"library/alpine", "*:v1"})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 {
		t.Errorf("parseIncludePatterns() = %d patterns, want 2", len(got))
	}
	if _, err := parseIncludePatterns([]string{"library/alpine", "library/alpine:"}); err == nil {
		t.Error("parseIncludePatterns() expected an error for an invalid pattern")
	}
}

func Test_includePattern_matches(t *testing.T) {
	tests := []struct {
		pattern string
		srcRef  string
		want    bool
	}{
		// repository part, with and without the registry
		{pattern: "library/alpine", srcRef: "docker.io/library/alpine:3.19.0", want: true},
		{pattern: "docker.io/library/alpine", srcRef: "docker.io/library/alpine:3.19.0", want: true},
		{pattern: "ghcr.io/library/alpine", srcRef: "docker.io/library/alpine:3.19.0", want: false},
		{pattern: "alpine", srcRef: "docker.io/library/alpine:3.19.0", want: false}, // short names are not expanded
		// tag part
		{pattern: "library/alpine:3.19.0", srcRef: "docker.io/library/alpine:3.19.0", want: true},
		{pattern: "library/alpine:3.20.0", srcRef: "docker.io/library/alpine:3.19.0", want: false},
		{pattern: "library/alpine:3.*", srcRef: "docker.io/library/alpine:3.19.0", want: true},
		{pattern: "library/alpine:3.*", srcRef: "docker.io/library/alpine:latest", want: false},
		{pattern: "*:v1", srcRef: "docker.io/library/nginx:v1", want: true},
		{pattern: "*:v1", srcRef: "docker.io/library/nginx:v2", want: false},
		// '*' crosses '/' but never crosses from the repository into the tag
		{pattern: "library/*", srcRef: "docker.io/library/team/app:v1", want: true},
		{pattern: "*/alpine", srcRef: "docker.io/library/alpine:3.19.0", want: true},
		{pattern: "library/alp*19", srcRef: "docker.io/library/alpine:3.19", want: false},
		// registries with a port
		{pattern: "registry.lan:5000/app", srcRef: "registry.lan:5000/app:v1", want: true},
		{pattern: "registry.lan:5000/app", srcRef: "registry.lan:5001/app:v1", want: false},
		{pattern: "registry.lan:5000/*", srcRef: "registry.lan:5000/team/app:v1", want: true},
		{pattern: "registry.lan:5000", srcRef: "registry.lan:5000/app:v1", want: false}, // repository "registry.lan", tag "5000"
		// tag-only references from backups created by earlier versions
		{pattern: "*", srcRef: "v1", want: true},
		{pattern: "*:v1", srcRef: "v1", want: true},
		{pattern: "*:v2", srcRef: "v1", want: false},
		{pattern: "library/alpine", srcRef: "v1", want: false},
		{pattern: "lib*", srcRef: "v1", want: false},
		// invalid stored reference
		{pattern: "*", srcRef: "registry.example.com:5000:6000/app:v1", want: false},
	}
	for _, tt := range tests {
		t.Run(tt.pattern+" "+tt.srcRef, func(t *testing.T) {
			p, err := parseIncludePattern(tt.pattern)
			if err != nil {
				t.Fatal(err)
			}
			tag := tt.srcRef
			if i := strings.LastIndex(tag, ":"); i >= 0 {
				tag = tag[i+1:]
			}
			if got := p.matches(tt.srcRef, tag); got != tt.want {
				t.Errorf("pattern %q matches %q = %v, want %v", tt.pattern, tt.srcRef, got, tt.want)
			}
		})
	}
}

func Test_selectRestoreRefs(t *testing.T) {
	srcRefs := []string{"docker.io/library/alpine:3.19.0", "docker.io/library/busybox:1.36.1", "docker.io/library/nginx:1.25-alpine", "docker.io/library/busybox:1.37.0"}
	tags := []string{"3.19.0", "1.36.1", "1.25-alpine", "1.37.0"}
	parse := func(t *testing.T, patterns ...string) []includePattern {
		t.Helper()
		parsed, err := parseIncludePatterns(patterns)
		if err != nil {
			t.Fatal(err)
		}
		return parsed
	}

	t.Run("selects matching artifacts and reports skipped repositories", func(t *testing.T) {
		selected, skipped, err := selectRestoreRefs(parse(t, "library/alpine", "library/busybox:1.36.1"), srcRefs, tags)
		if err != nil {
			t.Fatal(err)
		}
		if want := []int{0, 1}; !reflect.DeepEqual(selected, want) {
			t.Errorf("selected = %v, want %v", selected, want)
		}
		if want := []string{"docker.io/library/nginx"}; !reflect.DeepEqual(skipped, want) {
			t.Errorf("skipped = %v, want %v", skipped, want)
		}
	})

	t.Run("unmatched patterns are all reported with suggestions", func(t *testing.T) {
		_, _, err := selectRestoreRefs(parse(t, "alpine", "library/alpine", "redis", "*/redis"), srcRefs, tags)
		if err == nil {
			t.Fatal("expected an error for patterns that match nothing")
		}
		for _, want := range []string{`"alpine" (did you mean "library/alpine"?)`, `"redis"`, `"*/redis"`} {
			if !strings.Contains(err.Error(), want) {
				t.Errorf("error %q does not contain %q", err, want)
			}
		}
		if got := strings.Count(err.Error(), "did you mean"); got != 1 {
			t.Errorf("error %q has %d suggestion(s), want 1", err, got)
		}
	})

	t.Run("existing repository with an unmatched tag", func(t *testing.T) {
		_, _, err := selectRestoreRefs(parse(t, "library/alpine:9.9", "other/alpine:9.9"), srcRefs, tags)
		if err == nil {
			t.Fatal("expected an error for patterns that match nothing")
		}
		if want := `"library/alpine:9.9" (the repository exists, but no tag matches)`; !strings.Contains(err.Error(), want) {
			t.Errorf("error %q does not contain %q", err, want)
		}
		// a pattern naming a repository that does not exist still gets a suggestion
		if want := `"other/alpine:9.9" (did you mean "library/alpine"?)`; !strings.Contains(err.Error(), want) {
			t.Errorf("error %q does not contain %q", err, want)
		}
	})

	t.Run("no suggestion when the last component contains '*'", func(t *testing.T) {
		_, _, err := selectRestoreRefs(parse(t, "other/alp*"), srcRefs, tags)
		if err == nil {
			t.Fatal("expected an error for a pattern that matches nothing")
		}
		if strings.Contains(err.Error(), "did you mean") {
			t.Errorf("error %q has a suggestion for a pattern with '*'", err)
		}
	})

	t.Run("tag-only backup from an earlier version", func(t *testing.T) {
		selected, skipped, err := selectRestoreRefs(parse(t, "*:v1"), []string{"v1", "v2"}, []string{"v1", "v2"})
		if err != nil {
			t.Fatal(err)
		}
		if want := []int{0}; !reflect.DeepEqual(selected, want) {
			t.Errorf("selected = %v, want %v", selected, want)
		}
		if len(skipped) != 0 {
			t.Errorf("skipped = %v, want none", skipped)
		}
	})
}

func Test_doRestore_include(t *testing.T) {
	// docker.io/library/nginx and mirror.gcr.io/library/nginx collide in the target
	refs := []string{"docker.io/library/nginx:1.25", "mirror.gcr.io/library/nginx:1.25", "docker.io/library/alpine:3.19"}
	run := func(t *testing.T, patterns ...string) (map[string]*memory.Store, []string, error) {
		t.Helper()
		includePatterns, err := parseIncludePatterns(patterns)
		if err != nil {
			t.Fatal(err)
		}
		opts := &restoreOptions{input: newRestoreTestTarWithRefs(t, refs...), target: "registry.example.com", includePatterns: includePatterns}
		recorder := &displaytest.CallRecorder{}
		statusHandler := &displaytest.RecordingRestoreStatusHandler{Recorder: recorder}
		metadataHandler := &displaytest.RecordingRestoreMetadataHandler{Recorder: recorder}
		newTarget, stores := newRestoreTestTargets()
		err = doRestore(context.Background(), opts, slog.New(slog.DiscardHandler), newTarget, time.Now(), statusHandler, metadataHandler)
		return stores, recorder.Snapshot(), err
	}

	t.Run("selecting one of two colliding repositories", func(t *testing.T) {
		stores, calls, err := run(t, "docker.io/library/nginx")
		if err != nil {
			t.Fatal(err)
		}
		store, ok := stores["registry.example.com/library/nginx"]
		if !ok || len(stores) != 1 {
			t.Fatalf("restored to %v, want only registry.example.com/library/nginx", stores)
		}
		if _, err := store.Resolve(context.Background(), "1.25"); err != nil {
			t.Errorf("tag 1.25 not restored: %v", err)
		}
		if !slices.Contains(calls, "OnRepositoriesSkipped") {
			t.Errorf("handler calls = %v, want OnRepositoriesSkipped", calls)
		}
	})

	t.Run("collision suggests adding the registry to the pattern", func(t *testing.T) {
		stores, _, err := run(t, "library/nginx")
		var oerr *oerrors.Error
		if !errors.As(err, &oerr) || !errors.Is(err, errRepositoryCollision) {
			t.Fatalf("doRestore() error = %v, want a collision", err)
		}
		for _, want := range []string{"--preserve-source-registry", "--rules", "--include"} {
			if !strings.Contains(oerr.Recommendation, want) {
				t.Errorf("recommendation %q does not suggest %s", oerr.Recommendation, want)
			}
		}
		if len(stores) != 0 {
			t.Errorf("restored to %v, want nothing pushed", stores)
		}
	})

	t.Run("display errors stop the restore", func(t *testing.T) {
		includePatterns, err := parseIncludePatterns([]string{"library/alpine"})
		if err != nil {
			t.Fatal(err)
		}
		wantErr := errors.New("display failed")
		for _, metadataHandler := range []*displaytest.RecordingRestoreMetadataHandler{
			{Recorder: &displaytest.CallRecorder{}, TagsFoundErr: wantErr},
			{Recorder: &displaytest.CallRecorder{}, RepositoriesSkippedErr: wantErr},
		} {
			opts := &restoreOptions{input: newRestoreTestTarWithRefs(t, refs...), target: "registry.example.com", includePatterns: includePatterns}
			newTarget, stores := newRestoreTestTargets()
			err := doRestore(context.Background(), opts, slog.New(slog.DiscardHandler), newTarget, time.Now(), &displaytest.RecordingRestoreStatusHandler{Recorder: metadataHandler.Recorder}, metadataHandler)
			if !errors.Is(err, wantErr) {
				t.Errorf("doRestore() error = %v, want %v", err, wantErr)
			}
			if len(stores) != 0 {
				t.Errorf("restored to %v, want nothing pushed", stores)
			}
		}
	})

	t.Run("unmatched pattern fails before pushing", func(t *testing.T) {
		stores, _, err := run(t, "library/redis")
		if err == nil {
			t.Fatal("expected an error for a pattern that matches nothing")
		}
		if len(stores) != 0 {
			t.Errorf("restored to %v, want nothing pushed", stores)
		}
	})
}

func Test_restoreCmd_removedRegistryFlags(t *testing.T) {
	cmd := restoreCmd()
	cmd.SetOut(io.Discard)
	cmd.SetErr(io.Discard)
	cmd.SetArgs([]string{"--input", t.TempDir(), "--plain-http", "localhost:5000"})
	err := cmd.Execute()
	if err == nil || !strings.Contains(err.Error(), "oras login") || !strings.Contains(err.Error(), "registries.conf") {
		t.Fatalf("Execute() error = %v, want a removed-flag error naming oras login and registries.conf", err)
	}
}

func Test_restoreCmd_invalidInclude(t *testing.T) {
	cmd := restoreCmd()
	cmd.SetOut(io.Discard)
	cmd.SetErr(io.Discard)
	cmd.SetArgs([]string{"--input", t.TempDir(), "--include", "library/alpine:", "localhost:5000"})
	err := cmd.Execute()
	if err == nil || !strings.Contains(err.Error(), "invalid --include pattern") {
		t.Fatalf("Execute() error = %v, want invalid --include pattern", err)
	}
}

func Test_doRestore_mixedFullAndTagOnlyRefs(t *testing.T) {
	refs := []string{"v1", "localhost:5000/a:v1", "localhost:5000/b:v1"}
	tarPath := newRestoreTestTarWithRefs(t, refs...)

	for _, tc := range []struct {
		name   string
		dryRun bool
	}{
		{name: "restore", dryRun: false},
		{name: "dryRun", dryRun: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var logs bytes.Buffer
			logger := slog.New(logutil.NewTextHandler(&logs, slog.LevelInfo))
			opts := &restoreOptions{input: tarPath, target: "registry.example.com", dryRun: tc.dryRun}
			recorder := &displaytest.CallRecorder{}
			statusHandler := &displaytest.RecordingRestoreStatusHandler{Recorder: recorder}
			metadataHandler := &displaytest.RecordingRestoreMetadataHandler{Recorder: recorder}
			newTarget, stores := newRestoreTestTargets()

			if err := doRestore(context.Background(), opts, logger, newTarget, time.Now(), statusHandler, metadataHandler); err != nil {
				t.Fatalf("doRestore() error = %v, want nil", err)
			}
			if got := logs.String(); !strings.Contains(got, "[WARNING]: ") || !strings.Contains(got, `skipping tag-only entry "v1"`) {
				t.Errorf("logs = %q, want warning skipping tag-only entry v1", got)
			}
			if !tc.dryRun {
				if len(stores) != 2 {
					t.Errorf("restored to %d repositories, want 2: %v", len(stores), stores)
				}
				for _, repo := range []string{"registry.example.com/a", "registry.example.com/b"} {
					store, ok := stores[repo]
					if !ok {
						t.Errorf("missing restored repository %q", repo)
						continue
					}
					if _, err := store.Resolve(context.Background(), "v1"); err != nil {
						t.Errorf("tag v1 not restored to %q: %v", repo, err)
					}
				}
			}
		})
	}

	t.Run("repository target restores tag-only entry alongside full refs", func(t *testing.T) {
		var logs bytes.Buffer
		logger := slog.New(logutil.NewTextHandler(&logs, slog.LevelInfo))
		opts := &restoreOptions{input: tarPath, target: "registry.example.com/ns"}
		recorder := &displaytest.CallRecorder{}
		newTarget, stores := newRestoreTestTargets()

		if err := doRestore(context.Background(), opts, logger, newTarget, time.Now(),
			&displaytest.RecordingRestoreStatusHandler{Recorder: recorder},
			&displaytest.RecordingRestoreMetadataHandler{Recorder: recorder}); err != nil {
			t.Fatalf("doRestore() error = %v, want nil", err)
		}
		if got := logs.String(); strings.Contains(got, "skipping tag-only entry") {
			t.Errorf("logs = %q, want no tag-only skip warning for repository target", got)
		}
		if len(stores) != 3 {
			t.Errorf("restored to %d repositories, want 3: %v", len(stores), stores)
		}
		for _, repo := range []string{"registry.example.com/ns", "registry.example.com/ns/a", "registry.example.com/ns/b"} {
			store, ok := stores[repo]
			if !ok {
				t.Errorf("missing restored repository %q", repo)
				continue
			}
			if _, err := store.Resolve(context.Background(), "v1"); err != nil {
				t.Errorf("tag v1 not restored to %q: %v", repo, err)
			}
		}
	})

	t.Run("pure tag-only backup still requires repository target", func(t *testing.T) {
		opts := &restoreOptions{input: newRestoreTestTar(t), target: "registry.example.com"}
		recorder := &displaytest.CallRecorder{}
		newTarget, stores := newRestoreTestTargets()
		err := doRestore(context.Background(), opts, slog.New(slog.DiscardHandler), newTarget, time.Now(),
			&displaytest.RecordingRestoreStatusHandler{Recorder: recorder},
			&displaytest.RecordingRestoreMetadataHandler{Recorder: recorder})
		if err == nil || !strings.Contains(err.Error(), `tag "v1" in the backup has no repository`) {
			t.Fatalf("doRestore() error = %v, want missing repository error", err)
		}
		if len(stores) != 0 {
			t.Errorf("restored to %v, want nothing pushed", stores)
		}
	})
}

func Test_doRestore_truncatedTarMessage(t *testing.T) {
	tarPath := newRestoreTestTar(t)
	info, err := os.Stat(tarPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Truncate(tarPath, info.Size()/2+10); err != nil {
		t.Fatal(err)
	}
	opts := &restoreOptions{input: tarPath, target: "registry.example.com"}
	recorder := &displaytest.CallRecorder{}
	newTarget, _ := newRestoreTestTargets()
	err = doRestore(context.Background(), opts, slog.New(slog.DiscardHandler), newTarget, time.Now(),
		&displaytest.RecordingRestoreStatusHandler{Recorder: recorder},
		&displaytest.RecordingRestoreMetadataHandler{Recorder: recorder})
	if err == nil {
		t.Fatal("doRestore() on truncated tar = nil, want error")
	}
	if !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Errorf("doRestore() error = %v, want io.ErrUnexpectedEOF", err)
	}
	if !strings.Contains(err.Error(), "failed to prepare OCI store from tar archive") {
		t.Errorf("doRestore() error = %q, want 'failed to prepare OCI store from tar archive'", err)
	}
	if strings.Contains(err.Error(), "does not look like a tar archive") {
		t.Errorf("doRestore() error = %q, should not contain 'does not look like a tar archive'", err)
	}
}
