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

package manifest

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/opencontainers/go-digest"
	ocispec "github.com/opencontainers/image-spec/specs-go/v1"
	"github.com/oras-project/oras-go/v3/content"
	"github.com/oras-project/oras-go/v3/content/memory"
	"github.com/oras-project/oras-go/v3/content/oci"
	"github.com/oras-project/oras-go/v3/errdef"
	"oras.land/oras/cmd/oras/internal/display/displaytest"
	oerrors "oras.land/oras/cmd/oras/internal/errors"
	"oras.land/oras/cmd/oras/internal/option"
)

func Test_pushManifestCmd_invalidExtraTag(t *testing.T) {
	cmd := pushCmd()
	cmd.SetArgs([]string{
		"localhost:5000/hello:v1,,invalid@@tag",
		"manifest.json",
	})

	err := cmd.Execute()
	if err == nil || err.Error() != "empty extra tag" {
		t.Fatalf("got %v, want empty extra tag error", err)
	}
}

func Test_pushManifestCmd_invalidHeader(t *testing.T) {
	cmd := pushCmd()
	cmd.SetArgs([]string{
		"localhost:5000/hello:v1",
		"manifest.json",
		"--header", "invalid",
	})

	err := cmd.Execute()
	if err == nil || err.Error() != `invalid header: "invalid"` {
		t.Fatalf("got %v, want invalid header error", err)
	}
}

func Test_pushManifestCmd_defaultConcurrency(t *testing.T) {
	f := pushCmd().Flags().Lookup("concurrency")
	if f == nil {
		t.Fatal("expected --concurrency flag to be registered")
	}
	if want := strconv.Itoa(option.DefaultConcurrency); f.DefValue != want {
		t.Fatalf("--concurrency default = %q, want %q", f.DefValue, want)
	}
}

func Test_pushManifestCmd_invalidConcurrency(t *testing.T) {
	for _, val := range []string{"0", "-1"} {
		cmd := pushCmd()
		cmd.SetArgs([]string{
			"--concurrency", val,
			"localhost:5000/hello:v1",
			"manifest.json",
		})
		err := cmd.Execute()
		if err == nil || err.Error() != "concurrency value should be at least 1" {
			t.Fatalf("--concurrency %s: got %v, want concurrency validation error", val, err)
		}
	}
}

func TestPushManifestToTarget_handlerCallOrderAndError(t *testing.T) {
	ctx := context.Background()
	target := memory.New()
	wantedErr := errors.New("manifest push failed")
	recorder := &displaytest.CallRecorder{}
	statusHandler := &displaytest.RecordingPushStatusHandler{
		Recorder:        recorder,
		ManifestPushErr: wantedErr,
	}

	err := pushManifestToTarget(ctx, target, "application/vnd.oci.image.manifest.v1+json", []byte(`{"schemaVersion":2}`), "v1", false, statusHandler)
	if !errors.Is(err, wantedErr) {
		t.Fatalf("pushManifestToTarget() error = %v, want %v", err, wantedErr)
	}
	if got, want := recorder.Snapshot(), []string{"OnManifestPushing"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("status calls = %v, want %v", got, want)
	}

	statusHandler.ManifestPushErr = nil
	if err := pushManifestToTarget(ctx, target, "application/vnd.oci.image.manifest.v1+json", []byte(`{"schemaVersion":2}`), "v1", true, statusHandler); err != nil {
		t.Fatal(err)
	}
	if got, want := recorder.Snapshot(), []string{"OnManifestPushing", "OnManifestPushSkipped"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("status calls = %v, want %v", got, want)
	}

	if err := pushManifestToTarget(ctx, target, "application/vnd.oci.image.manifest.v1+json", []byte(`{"schemaVersion":2}`), "v2", false, statusHandler); err != nil {
		t.Fatal(err)
	}
	if got, want := recorder.Snapshot(), []string{"OnManifestPushing", "OnManifestPushSkipped", "OnManifestPushing", "OnManifestPushed"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("status calls = %v, want %v", got, want)
	}
}

type failingManifestPushTarget struct {
	*memory.Store
	err error
}

func (t *failingManifestPushTarget) Push(_ context.Context, _ ocispec.Descriptor, _ io.Reader) error {
	return t.err
}

func TestPushManifestToTarget_targetError(t *testing.T) {
	wantedErr := errors.New("target push failed")
	recorder := &displaytest.CallRecorder{}
	statusHandler := &displaytest.RecordingPushStatusHandler{Recorder: recorder}
	target := &failingManifestPushTarget{Store: memory.New(), err: wantedErr}

	err := pushManifestToTarget(context.Background(), target, "application/vnd.oci.image.manifest.v1+json", []byte(`{"schemaVersion":2}`), "v1", false, statusHandler)
	if !errors.Is(err, wantedErr) {
		t.Fatalf("pushManifestToTarget() error = %v, want %v", err, wantedErr)
	}
	if got, want := recorder.Snapshot(), []string{"OnManifestPushing"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("status calls = %v, want %v", got, want)
	}
}

func Test_doPushManifest_handlerCalls(t *testing.T) {
	contentBytes := []byte(`{"schemaVersion":2,"mediaType":"application/vnd.oci.image.manifest.v1+json"}`)
	desc := content.NewDescriptorFromBytes(ocispec.MediaTypeImageManifest, contentBytes)
	opts := pushOptions{Target: option.Target{Reference: "v1"}, extraRefs: []string{"v2"}}
	recorder := &displaytest.CallRecorder{}
	statusHandler := &displaytest.RecordingPushStatusHandler{Recorder: recorder}
	metadataHandler := &displaytest.RecordingPushMetadataHandler{Recorder: recorder}

	if err := doPushManifest(context.Background(), opts, memory.New(), desc.MediaType, contentBytes, desc, statusHandler, metadataHandler); err != nil {
		t.Fatal(err)
	}

	want := []string{"OnManifestPushing", "OnManifestPushed", "OnManifestPushed", "OnTagged:v2", "Render"}
	if got := recorder.Snapshot(); !reflect.DeepEqual(got, want) {
		t.Fatalf("handler calls = %v, want %v", got, want)
	}
}

func Test_doPushManifest_statusErrorStopsPush(t *testing.T) {
	contentBytes := []byte(`{"schemaVersion":2,"mediaType":"application/vnd.oci.image.manifest.v1+json"}`)
	desc := content.NewDescriptorFromBytes(ocispec.MediaTypeImageManifest, contentBytes)
	opts := pushOptions{Target: option.Target{Reference: "v1"}}
	wantedErr := errors.New("status failed")
	recorder := &displaytest.CallRecorder{}
	statusHandler := &displaytest.RecordingPushStatusHandler{Recorder: recorder, ManifestPushErr: wantedErr}
	metadataHandler := &displaytest.RecordingPushMetadataHandler{Recorder: recorder}

	err := doPushManifest(context.Background(), opts, memory.New(), desc.MediaType, contentBytes, desc, statusHandler, metadataHandler)
	if !errors.Is(err, wantedErr) {
		t.Fatalf("doPushManifest() error = %v, want %v", err, wantedErr)
	}
	if got, want := recorder.Snapshot(), []string{"OnManifestPushing"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("handler calls = %v, want %v", got, want)
	}
}

func Test_pushManifestCmd_invalidOCILayoutReference(t *testing.T) {
	ctx := t.Context()
	manifestBytes := []byte(`{"schemaVersion":2,"mediaType":"application/vnd.oci.image.manifest.v1+json","config":{"mediaType":"application/vnd.oci.empty.v1+json","digest":"sha256:44136fa355b3678a1146ad16f7e8649e94fb4fc21fe77e8310c060f61caaff8a","size":2},"layers":[]}`)
	manifestFile := filepath.Join(t.TempDir(), "manifest.json")
	if err := os.WriteFile(manifestFile, manifestBytes, 0o600); err != nil {
		t.Fatal(err)
	}
	manifestDesc := content.NewDescriptorFromBytes(ocispec.MediaTypeImageManifest, manifestBytes)

	tests := []struct {
		name      string
		args      func(dstDir string) []string
		wantInErr string
	}{
		{
			name: "oci-layout invalid tag",
			args: func(dstDir string) []string {
				return []string{"--oci-layout", dstDir + ":BAD TAG", manifestFile}
			},
			wantInErr: "BAD TAG",
		},
		{
			name: "oci-layout invalid digest",
			args: func(dstDir string) []string {
				return []string{"--oci-layout", dstDir + "@not-a-digest", manifestFile}
			},
			wantInErr: "not-a-digest",
		},
		{
			name: "oci-layout-path invalid bare tag",
			args: func(dstDir string) []string {
				return []string{"--oci-layout-path", dstDir, "BAD TAG", manifestFile}
			},
			wantInErr: "BAD TAG",
		},
		{
			name: "oci-layout-path invalid repository tag",
			args: func(dstDir string) []string {
				return []string{"--oci-layout-path", dstDir, "example.com/repo:BAD TAG", manifestFile}
			},
			wantInErr: "BAD TAG",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name+" new layout", func(t *testing.T) {
			dstDir := filepath.Join(t.TempDir(), "dst")
			cmd := pushCmd()
			cmd.SetArgs(tt.args(dstDir))
			err := cmd.Execute()
			if err == nil || !errors.Is(err, errdef.ErrInvalidReference) || !strings.Contains(err.Error(), tt.wantInErr) {
				t.Fatalf("got error %v, want ErrInvalidReference containing %q", err, tt.wantInErr)
			}
			if _, statErr := os.Stat(dstDir); !os.IsNotExist(statErr) {
				t.Fatalf("layout directory %q should not be created on invalid reference, statErr=%v", dstDir, statErr)
			}
		})

		t.Run(tt.name+" existing layout", func(t *testing.T) {
			dstDir := filepath.Join(t.TempDir(), "dst")
			if _, err := oci.New(dstDir); err != nil {
				t.Fatal(err)
			}
			indexPath := filepath.Join(dstDir, "index.json")
			beforeIndex, err := os.ReadFile(indexPath)
			if err != nil {
				t.Fatal(err)
			}

			cmd := pushCmd()
			cmd.SetArgs(tt.args(dstDir))
			err = cmd.Execute()
			if err == nil || !errors.Is(err, errdef.ErrInvalidReference) || !strings.Contains(err.Error(), tt.wantInErr) {
				t.Fatalf("got error %v, want ErrInvalidReference containing %q", err, tt.wantInErr)
			}

			afterIndex, err := os.ReadFile(indexPath)
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(beforeIndex, afterIndex) {
				t.Fatalf("index.json modified on invalid reference:\nbefore: %s\nafter:  %s", beforeIndex, afterIndex)
			}
			blobPath := filepath.Join(dstDir, "blobs", "sha256", manifestDesc.Digest.Encoded())
			if _, statErr := os.Stat(blobPath); !os.IsNotExist(statErr) {
				t.Fatalf("orphan manifest blob %q should not be written on invalid reference, statErr=%v", blobPath, statErr)
			}
		})
	}

	t.Run("oci-layout accepts oci.Store ref.name references", func(t *testing.T) {
		for _, ref := range []string{"v1.0.0+build", "-lead", "foo/bar"} {
			dstDir := filepath.Join(t.TempDir(), "dst")
			cmd := pushCmd()
			cmd.SetArgs([]string{"--oci-layout", dstDir + ":" + ref, manifestFile})
			if err := cmd.Execute(); err != nil {
				t.Fatalf("ref %q: unexpected error: %v", ref, err)
			}
			store, err := oci.New(dstDir)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := store.Resolve(ctx, ref); err != nil {
				t.Fatalf("ref %q: expected reference to be resolvable, got %v", ref, err)
			}
		}
	})

	t.Run("oci-layout-path accepts oci.Store ref.name references", func(t *testing.T) {
		for _, ref := range []string{"v1.0.0+build", "Foo/Bar:v1"} {
			dstDir := filepath.Join(t.TempDir(), "dst")
			cmd := pushCmd()
			cmd.SetArgs([]string{"--oci-layout-path", dstDir, ref, manifestFile})
			if err := cmd.Execute(); err != nil {
				t.Fatalf("ref %q: unexpected error: %v", ref, err)
			}
			store, err := oci.New(dstDir)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := store.Resolve(ctx, ref); err != nil {
				t.Fatalf("ref %q: expected reference to be resolvable, got %v", ref, err)
			}
		}
	})
}

func Test_pushManifestCmd_mediaTypeMismatch(t *testing.T) {
	indexBytes := []byte(`{"schemaVersion":2,"mediaType":"application/vnd.oci.image.index.v1+json","manifests":[]}`)
	indexFile := filepath.Join(t.TempDir(), "index.json")
	if err := os.WriteFile(indexFile, indexBytes, 0o600); err != nil {
		t.Fatal(err)
	}
	dstDir := filepath.Join(t.TempDir(), "dst")

	cmd := pushCmd()
	cmd.SetArgs([]string{"--oci-layout", dstDir + ":v1", "--media-type", ocispec.MediaTypeImageManifest, indexFile})
	err := cmd.Execute()
	if err == nil || !strings.Contains(err.Error(), `does not match the media type "application/vnd.oci.image.index.v1+json"`) {
		t.Fatalf("got error %v, want media type mismatch error", err)
	}
	store, err := oci.New(dstDir)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.Resolve(t.Context(), "v1"); !errors.Is(err, errdef.ErrNotFound) {
		t.Fatalf("manifest should not be pushed on media type mismatch, Resolve() error = %v", err)
	}

	// a matching --media-type is still accepted
	cmd = pushCmd()
	cmd.SetArgs([]string{"--oci-layout", dstDir + ":v1", "--media-type", ocispec.MediaTypeImageIndex, indexFile})
	if err := cmd.Execute(); err != nil {
		t.Fatalf("unexpected error with a matching --media-type: %v", err)
	}
	if store, err = oci.New(dstDir); err != nil {
		t.Fatal(err)
	}
	desc, err := store.Resolve(t.Context(), "v1")
	if err != nil {
		t.Fatal(err)
	}
	if desc.MediaType != ocispec.MediaTypeImageIndex {
		t.Fatalf("pushed media type = %q, want %q", desc.MediaType, ocispec.MediaTypeImageIndex)
	}
}

func Test_pushManifestCmd_invalidMediaType(t *testing.T) {
	tests := []struct {
		name     string
		manifest string
		flags    []string
	}{
		{
			name:     "media type from --media-type",
			manifest: `{"schemaVersion":2}`,
			flags:    []string{"--media-type", "foo"},
		},
		{
			name:     "media type from the manifest",
			manifest: `{"schemaVersion":2,"mediaType":"foo"}`,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			manifestPath := filepath.Join(dir, "manifest.json")
			if err := os.WriteFile(manifestPath, []byte(tt.manifest), 0o600); err != nil {
				t.Fatal(err)
			}
			layoutDir := filepath.Join(dir, "layout")
			cmd := pushCmd()
			cmd.SetArgs(append([]string{"--oci-layout", layoutDir + ":v1", manifestPath}, tt.flags...))

			if err := cmd.Execute(); !errors.Is(err, errdef.ErrInvalidMediaType) {
				t.Fatalf("got %v, want %v", err, errdef.ErrInvalidMediaType)
			}
			if _, statErr := os.Stat(layoutDir); !os.IsNotExist(statErr) {
				t.Fatalf("layout directory %q should not be created on invalid media type, statErr=%v", layoutDir, statErr)
			}
		})
	}
}

func Test_pushManifestCmd_digestReference(t *testing.T) {
	ctx := t.Context()
	manifestBytes := []byte(`{"schemaVersion":2,"mediaType":"application/vnd.oci.image.manifest.v1+json","config":{"mediaType":"application/vnd.oci.empty.v1+json","digest":"sha256:44136fa355b3678a1146ad16f7e8649e94fb4fc21fe77e8310c060f61caaff8a","size":2},"layers":[]}`)
	manifestFile := filepath.Join(t.TempDir(), "manifest.json")
	if err := os.WriteFile(manifestFile, manifestBytes, 0o600); err != nil {
		t.Fatal(err)
	}
	manifestDesc := content.NewDescriptorFromBytes(ocispec.MediaTypeImageManifest, manifestBytes)
	wrong := digest.FromString("different manifest").String()

	assertDigestMismatch := func(t *testing.T, err error) {
		t.Helper()
		var oerr *oerrors.Error
		if !errors.As(err, &oerr) ||
			!strings.Contains(err.Error(), wrong) ||
			!strings.Contains(err.Error(), manifestDesc.Digest.String()) ||
			!strings.Contains(err.Error(), "does not match the digest") {
			t.Fatalf("got error %v, want digest mismatch *oerrors.Error mentioning %s and %s", err, wrong, manifestDesc.Digest)
		}
	}

	t.Run("mismatched digest fails before creating new layout", func(t *testing.T) {
		layoutDir := filepath.Join(t.TempDir(), "layout")
		cmd := pushCmd()
		cmd.SetOut(io.Discard)
		cmd.SetErr(io.Discard)
		cmd.SetArgs([]string{"--oci-layout", layoutDir + "@" + wrong + ",extra", manifestFile})

		assertDigestMismatch(t, cmd.Execute())
		if _, statErr := os.Stat(layoutDir); !os.IsNotExist(statErr) {
			t.Fatalf("layout directory %q should not be created on digest mismatch, statErr=%v", layoutDir, statErr)
		}
	})

	t.Run("mismatched digest leaves existing layout untouched", func(t *testing.T) {
		layoutDir := filepath.Join(t.TempDir(), "layout")
		if _, err := oci.New(layoutDir); err != nil {
			t.Fatal(err)
		}
		indexPath := filepath.Join(layoutDir, "index.json")
		beforeIndex, err := os.ReadFile(indexPath)
		if err != nil {
			t.Fatal(err)
		}

		cmd := pushCmd()
		cmd.SetOut(io.Discard)
		cmd.SetErr(io.Discard)
		cmd.SetArgs([]string{"--oci-layout", layoutDir + "@" + wrong + ",extra", manifestFile})

		assertDigestMismatch(t, cmd.Execute())

		afterIndex, err := os.ReadFile(indexPath)
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(beforeIndex, afterIndex) {
			t.Fatalf("index.json modified on digest mismatch:\nbefore: %s\nafter:  %s", beforeIndex, afterIndex)
		}
		blobPath := filepath.Join(layoutDir, "blobs", "sha256", manifestDesc.Digest.Encoded())
		if _, statErr := os.Stat(blobPath); !os.IsNotExist(statErr) {
			t.Fatalf("orphan manifest blob %q should not be written on digest mismatch, statErr=%v", blobPath, statErr)
		}
		store, err := oci.New(layoutDir)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := store.Resolve(ctx, "extra"); !errors.Is(err, errdef.ErrNotFound) {
			t.Fatalf("Resolve(extra) error = %v, want %v", err, errdef.ErrNotFound)
		}
	})

	t.Run("mismatched digest via oci-layout-path fails without writing", func(t *testing.T) {
		layoutDir := filepath.Join(t.TempDir(), "layout")
		cmd := pushCmd()
		cmd.SetOut(io.Discard)
		cmd.SetErr(io.Discard)
		cmd.SetArgs([]string{"--oci-layout-path", layoutDir, wrong + ",extra", manifestFile})

		assertDigestMismatch(t, cmd.Execute())
		if _, statErr := os.Stat(layoutDir); !os.IsNotExist(statErr) {
			t.Fatalf("layout directory %q should not be created on digest mismatch, statErr=%v", layoutDir, statErr)
		}
	})

	t.Run("mismatched digest fails before contacting remote registry", func(t *testing.T) {
		var requests atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			requests.Add(1)
			http.Error(w, "unexpected request", http.StatusInternalServerError)
		}))
		defer srv.Close()

		u, err := url.Parse(srv.URL)
		if err != nil {
			t.Fatal(err)
		}

		cmd := pushCmd()
		cmd.SetOut(io.Discard)
		cmd.SetErr(io.Discard)
		cmd.SetArgs([]string{"--plain-http", u.Host + "/repo@" + wrong + ",extra", manifestFile})

		assertDigestMismatch(t, cmd.Execute())
		if got := requests.Load(); got != 0 {
			t.Fatalf("remote registry received %d requests, want 0", got)
		}
	})

	t.Run("matching digest pushes manifest and applies extra tag", func(t *testing.T) {
		layoutDir := filepath.Join(t.TempDir(), "layout")
		cmd := pushCmd()
		cmd.SetOut(io.Discard)
		cmd.SetErr(io.Discard)
		cmd.SetArgs([]string{"--oci-layout", layoutDir + "@" + manifestDesc.Digest.String() + ",extra", manifestFile})

		if err := cmd.Execute(); err != nil {
			t.Fatalf("push with matching digest failed: %v", err)
		}
		store, err := oci.New(layoutDir)
		if err != nil {
			t.Fatal(err)
		}
		for _, ref := range []string{manifestDesc.Digest.String(), "extra"} {
			got, err := store.Resolve(ctx, ref)
			if err != nil {
				t.Fatalf("Resolve(%q) error = %v", ref, err)
			}
			if got.Digest != manifestDesc.Digest {
				t.Fatalf("Resolve(%q) digest = %s, want %s", ref, got.Digest, manifestDesc.Digest)
			}
		}
	})
}
