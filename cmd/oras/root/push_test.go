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
	stderrors "errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"testing/iotest"
	"time"

	"github.com/opencontainers/go-digest"
	ocispec "github.com/opencontainers/image-spec/specs-go/v1"
	oras "github.com/oras-project/oras-go/v3"
	"github.com/oras-project/oras-go/v3/content"
	"github.com/oras-project/oras-go/v3/content/file"
	"github.com/oras-project/oras-go/v3/content/memory"
	"github.com/oras-project/oras-go/v3/content/oci"
	"github.com/oras-project/oras-go/v3/errdef"
	"github.com/spf13/cobra"
	"oras.land/oras/cmd/oras/internal/display/displaytest"
	"oras.land/oras/cmd/oras/internal/display/status"
	"oras.land/oras/cmd/oras/internal/display/status/console"
	oraserrors "oras.land/oras/cmd/oras/internal/errors"
	"oras.land/oras/cmd/oras/internal/option"
	"oras.land/oras/cmd/oras/internal/output"
	"oras.land/oras/internal/contentutil"
	"oras.land/oras/internal/docker"
	"oras.land/oras/internal/graph"
	"oras.land/oras/internal/testutils"
)

func Test_runPush_errType(t *testing.T) {
	// prepare
	cmd := &cobra.Command{}
	cmd.SetContext(context.Background())

	// test
	opts := &pushOptions{
		Format: option.Format{
			Type: "unknown",
		},
	}
	got := runPush(cmd, opts).Error()
	want := oraserrors.UnsupportedFormatTypeError(opts.Format.Type).Error()
	if got != want {
		t.Fatalf("got %v, want %v", got, want)
	}
}

// Test_runPush_force exercises pushing with --force, including the extra-tag
// path.
func Test_runPush_force(t *testing.T) {
	// prepare a file to push
	tempDir := t.TempDir()
	fileName := "hi.txt"
	filePath := filepath.Join(tempDir, fileName)
	if err := os.WriteFile(filePath, []byte("hello world"), 0600); err != nil {
		t.Fatal(err)
	}

	// use an OCI image layout as the push destination
	layoutDir := filepath.Join(tempDir, "layout")

	cmd := pushCmd()
	cmd.SetArgs([]string{
		"--oci-layout",
		"--force",
		"--disable-path-validation",
		layoutDir + ":tag1,tag2",
		filePath,
	})
	cmd.SetContext(context.Background())
	if err := cmd.Execute(); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	// verify the artifact and both tags were pushed to the layout
	store, err := oci.New(layoutDir)
	if err != nil {
		t.Fatalf("failed to open pushed layout: %v", err)
	}
	for _, tag := range []string{"tag1", "tag2"} {
		if _, err := store.Resolve(context.Background(), tag); err != nil {
			t.Errorf("expected tag %q to be resolvable, got error: %v", tag, err)
		}
	}
}

func Test_pushCmd_invalidExtraTag(t *testing.T) {
	cmd := pushCmd()
	cmd.SetArgs([]string{
		"localhost:5000/hello:v1,,invalid@@tag",
		"hi.txt",
	})

	err := cmd.Execute()
	if err == nil || err.Error() != "empty extra tag" {
		t.Fatalf("got %v, want empty extra tag error", err)
	}
}

func Test_pushCmd_invalidOCILayoutReference(t *testing.T) {
	layoutDir := filepath.Join(t.TempDir(), "layout")
	cmd := pushCmd()
	cmd.SetArgs([]string{
		"--oci-layout",
		layoutDir + ":BAD TAG",
		"hi.txt",
	})

	err := cmd.Execute()
	if err == nil || !stderrors.Is(err, errdef.ErrInvalidReference) || !strings.Contains(err.Error(), "BAD TAG") {
		t.Fatalf("got error %v, want ErrInvalidReference for BAD TAG", err)
	}
	if _, statErr := os.Stat(layoutDir); !os.IsNotExist(statErr) {
		t.Fatalf("layout directory %q should not exist, statErr=%v", layoutDir, statErr)
	}
}

func Test_pushCmd_OCILayoutRefName(t *testing.T) {
	tempDir := t.TempDir()
	filePath := filepath.Join(tempDir, "hi.txt")
	if err := os.WriteFile(filePath, []byte("hello"), 0600); err != nil {
		t.Fatal(err)
	}

	for _, ref := range []string{"v1.0.0+build", "-lead", "foo/bar"} {
		t.Run(ref, func(t *testing.T) {
			layoutDir := filepath.Join(t.TempDir(), "layout")
			cmd := pushCmd()
			cmd.SetArgs([]string{
				"--oci-layout",
				"--disable-path-validation",
				layoutDir + ":" + ref,
				filePath,
			})
			if err := cmd.Execute(); err != nil {
				t.Fatalf("ref %q: unexpected error: %v", ref, err)
			}
			store, err := oci.New(layoutDir)
			if err != nil {
				t.Fatalf("ref %q: failed to open layout: %v", ref, err)
			}
			if _, err := store.Resolve(context.Background(), ref); err != nil {
				t.Fatalf("ref %q: expected reference to be resolvable, got %v", ref, err)
			}
		})
	}
}

func Test_pushCmd_invalidOCILayoutPathReference(t *testing.T) {
	tempDir := t.TempDir()
	filePath := filepath.Join(tempDir, "hi.txt")
	if err := os.WriteFile(filePath, []byte("hello"), 0600); err != nil {
		t.Fatal(err)
	}

	t.Run("does not create layout directory on invalid tag", func(t *testing.T) {
		for _, ref := range []string{"BAD TAG", "example.com/repo:BAD TAG"} {
			layoutDir := filepath.Join(t.TempDir(), "layout")
			cmd := pushCmd()
			cmd.SetArgs([]string{
				"--oci-layout-path",
				layoutDir,
				"--disable-path-validation",
				ref,
				filePath,
			})
			err := cmd.Execute()
			if err == nil || !stderrors.Is(err, errdef.ErrInvalidReference) || !strings.Contains(err.Error(), ref) {
				t.Fatalf("ref %q: got error %v, want ErrInvalidReference containing %q", ref, err, ref)
			}
			if _, statErr := os.Stat(layoutDir); !os.IsNotExist(statErr) {
				t.Fatalf("ref %q: layout directory %q should not exist, statErr=%v", ref, layoutDir, statErr)
			}
		}
	})

	t.Run("accepts oci.Store ref.name references", func(t *testing.T) {
		for _, ref := range []string{"v1.0.0+build", "Foo/Bar:v1"} {
			layoutDir := filepath.Join(t.TempDir(), "layout")
			cmd := pushCmd()
			cmd.SetArgs([]string{
				"--oci-layout-path",
				layoutDir,
				"--disable-path-validation",
				ref,
				filePath,
			})
			if err := cmd.Execute(); err != nil {
				t.Fatalf("ref %q: unexpected error: %v", ref, err)
			}
			store, err := oci.New(layoutDir)
			if err != nil {
				t.Fatalf("ref %q: failed to open layout: %v", ref, err)
			}
			if _, err := store.Resolve(context.Background(), ref); err != nil {
				t.Fatalf("ref %q: expected reference to be resolvable, got %v", ref, err)
			}
		}
	})

	t.Run("leaves existing layout index.json unchanged on invalid tag", func(t *testing.T) {
		layoutDir := filepath.Join(tempDir, "existing-layout")
		setupCmd := pushCmd()
		setupCmd.SetArgs([]string{
			"--oci-layout-path",
			layoutDir,
			"--disable-path-validation",
			"v1",
			filePath,
		})
		if err := setupCmd.Execute(); err != nil {
			t.Fatalf("setup push failed: %v", err)
		}
		indexPath := filepath.Join(layoutDir, "index.json")
		before, err := os.ReadFile(indexPath)
		if err != nil {
			t.Fatal(err)
		}

		cmd := pushCmd()
		cmd.SetArgs([]string{
			"--oci-layout-path",
			layoutDir,
			"--disable-path-validation",
			"example.com/repo:BAD TAG",
			filePath,
		})
		if err := cmd.Execute(); err == nil || !stderrors.Is(err, errdef.ErrInvalidReference) || !strings.Contains(err.Error(), "BAD TAG") {
			t.Fatalf("got error %v, want ErrInvalidReference for BAD TAG", err)
		}
		after, err := os.ReadFile(indexPath)
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(before, after) {
			t.Fatalf("index.json modified on invalid tag:\nbefore: %s\nafter:  %s", before, after)
		}
	})
}

func Test_runPush_overlappingPaths(t *testing.T) {
	t.Chdir(t.TempDir())
	if err := os.MkdirAll("data/sub", 0700); err != nil {
		t.Fatal(err)
	}
	for name, data := range map[string]string{
		"data/README.md":  "hello",
		"data/index.json": `{"schemaVersion":2,"mediaType":"application/vnd.oci.image.index.v1+json","manifests":[]}`,
		"database.txt":    "world",
		"nested.json":     `{"database.txt":{"org.opencontainers.image.title":"./data/sub/file.txt"}}`,
		"nested-dir.json": `{"data":{"org.opencontainers.image.title":"database.txt/sub"}}`,
		"renamed.json":    `{"data/README.md":{"org.opencontainers.image.title":"README.md"}}`,
	} {
		if err := os.WriteFile(name, []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
	}

	for _, tt := range []struct {
		name        string
		args        []string
		wantOverlap bool
	}{
		{"directory first", []string{"data", "data/README.md"}, true},
		{"file first", []string{"data/README.md", "data"}, true},
		{"annotated file inside directory", []string{"--annotation-file", "nested.json", "data", "database.txt"}, true},
		{"directory under file title", []string{"--annotation-file", "nested-dir.json", "database.txt", "data"}, true},
		{"stdin inside directory", []string{"data", "-", "--stdin-name", "data/extra.txt"}, true},
		{"shared prefix and nested directories", []string{"data", "database.txt", "data/sub"}, false},
		{"file renamed outside directory", []string{"--annotation-file", "renamed.json", "data", "data/README.md"}, false},
		{"index is not extracted", []string{"data", "data/index.json:" + ocispec.MediaTypeImageIndex}, false},
		{"foreign layer is skipped", []string{"data", "data/README.md:" + docker.MediaTypeForeignLayer}, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			layout := filepath.Join(t.TempDir(), "layout")
			args := append([]string{"--oci-layout", layout + ":v1"}, tt.args...)
			err := runPushCmdWithStdin(t, strings.NewReader("stdin"), args...)
			if !tt.wantOverlap {
				if err != nil {
					t.Fatalf("push: %v", err)
				}
				return
			}
			if !stderrors.Is(err, file.ErrDuplicateName) {
				t.Fatalf("push error = %v, want %v", err, file.ErrDuplicateName)
			}
			if _, err := os.Stat(layout); !stderrors.Is(err, os.ErrNotExist) {
				t.Errorf("os.Stat(%q) error = %v, want the layout not to be created", layout, err)
			}
		})
	}
}

func Test_doPushCommand_fileLoadingError(t *testing.T) {
	ctx := context.Background()
	wantErr := stderrors.New("file loading failed")
	recorder := &displaytest.CallRecorder{}
	statusHandler := &displaytest.RecordingPushStatusHandler{
		Recorder:       recorder,
		FileLoadingErr: wantErr,
	}

	opts := &pushOptions{}
	opts.FileRefs = []string{"unused.txt"}

	targetCreated := false
	err := doPushCommand(
		ctx,
		opts,
		oras.PackManifestOptions{},
		nil, // store is never used: OnFileLoading fails before addFile
		nil,
		nil,
		statusHandler,
		&displaytest.RecordingPushMetadataHandler{Recorder: recorder},
		func() (oras.GraphTarget, error) {
			targetCreated = true
			return nil, stderrors.New("unexpected target creation")
		},
	)
	if !stderrors.Is(err, wantErr) {
		t.Fatalf("doPushCommand() error = %v, want %v", err, wantErr)
	}
	if targetCreated {
		t.Fatal("destination was created after file loading failed")
	}
	got := recorder.Snapshot()
	if !reflect.DeepEqual(got, []string{"OnFileLoading"}) {
		t.Fatalf("handler calls = %v, want [OnFileLoading]", got)
	}
}

func Test_doPushCommand_displayHandlerCalls(t *testing.T) {
	ctx := context.Background()

	filePath := filepath.Join(t.TempDir(), "hello.txt")
	if err := os.WriteFile(filePath, []byte("hello world"), 0600); err != nil {
		t.Fatal(err)
	}

	store, err := file.New("")
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	memoryStore := memory.New()
	union := contentutil.MultiReadOnlyTarget(memoryStore, store)
	destination := memory.New()

	recorder := &displaytest.CallRecorder{}
	statusHandler := &displaytest.RecordingPushStatusHandler{Recorder: recorder}
	metadataHandler := &displaytest.RecordingPushMetadataHandler{Recorder: recorder}

	opts := &pushOptions{}
	opts.FileRefs = []string{filePath}
	opts.Reference = "tag1"
	opts.PackVersion = oras.PackManifestVersion1_1
	opts.artifactType = "application/example"
	opts.extraRefs = []string{"tag2"}

	err = doPushCommand(
		ctx,
		opts,
		oras.PackManifestOptions{},
		store,
		memoryStore,
		union,
		statusHandler,
		metadataHandler,
		func() (oras.GraphTarget, error) {
			return destination, nil
		},
	)
	if err != nil {
		t.Fatalf("doPushCommand() error = %v", err)
	}

	wantCalls := []string{"OnFileLoading", "OnCopied", "OnTagged:tag2", "Render"}
	got := recorder.Snapshot()
	if !reflect.DeepEqual(got, wantCalls) {
		t.Errorf("handler calls = %v, want %v", got, wantCalls)
	}
}

func Test_doPushCommand_onCopiedError(t *testing.T) {
	ctx := context.Background()
	recorder := &displaytest.CallRecorder{}
	wantErr := stderrors.New("OnCopied failed")
	metadataHandler := &displaytest.RecordingPushMetadataHandler{
		Recorder:  recorder,
		CopiedErr: wantErr,
	}

	store, err := file.New("")
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	memoryStore := memory.New()
	union := contentutil.MultiReadOnlyTarget(memoryStore, store)

	filePath := filepath.Join(t.TempDir(), "hello.txt")
	if err := os.WriteFile(filePath, []byte("hello world"), 0600); err != nil {
		t.Fatal(err)
	}

	exportPath := filepath.Join(t.TempDir(), "manifest.json")
	opts := &pushOptions{}
	opts.FileRefs = []string{filePath}
	opts.Reference = "tag1"
	opts.PackVersion = oras.PackManifestVersion1_1
	opts.artifactType = "application/example"
	opts.extraRefs = []string{"tag2"}
	opts.ManifestExportPath = exportPath

	statusHandler := &displaytest.RecordingPushStatusHandler{Recorder: recorder}
	err = doPushCommand(
		ctx,
		opts,
		oras.PackManifestOptions{},
		store,
		memoryStore,
		union,
		statusHandler,
		metadataHandler,
		func() (oras.GraphTarget, error) {
			return memory.New(), nil
		},
	)
	if !stderrors.Is(err, wantErr) {
		t.Fatalf("doPushCommand() error = %v, want %v", err, wantErr)
	}
	if _, err := os.Stat(exportPath); !stderrors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected manifest export file not to exist, stat error = %v", err)
	}

	wantCalls := []string{"OnFileLoading", "OnCopied"}
	got := recorder.Snapshot()
	if !reflect.DeepEqual(got, wantCalls) {
		t.Errorf("handler calls = %v, want %v", got, wantCalls)
	}
}

func Test_doPushCommand_renderError(t *testing.T) {
	ctx := context.Background()
	recorder := &displaytest.CallRecorder{}
	wantErr := stderrors.New("Render failed")
	metadataHandler := &displaytest.RecordingPushMetadataHandler{
		Recorder:  recorder,
		RenderErr: wantErr,
	}

	store, err := file.New("")
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	memoryStore := memory.New()
	union := contentutil.MultiReadOnlyTarget(memoryStore, store)

	filePath := filepath.Join(t.TempDir(), "hello.txt")
	if err := os.WriteFile(filePath, []byte("hello world"), 0600); err != nil {
		t.Fatal(err)
	}

	exportPath := filepath.Join(t.TempDir(), "manifest.json")
	opts := &pushOptions{}
	opts.FileRefs = []string{filePath}
	opts.Reference = "tag1"
	opts.PackVersion = oras.PackManifestVersion1_1
	opts.artifactType = "application/example"
	opts.extraRefs = []string{"tag2"}
	opts.ManifestExportPath = exportPath

	statusHandler := &displaytest.RecordingPushStatusHandler{Recorder: recorder}
	err = doPushCommand(
		ctx,
		opts,
		oras.PackManifestOptions{},
		store,
		memoryStore,
		union,
		statusHandler,
		metadataHandler,
		func() (oras.GraphTarget, error) {
			return memory.New(), nil
		},
	)
	if !stderrors.Is(err, wantErr) {
		t.Fatalf("doPushCommand() error = %v, want %v", err, wantErr)
	}
	if _, err := os.Stat(exportPath); !stderrors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected manifest export file not to exist, stat error = %v", err)
	}

	wantCalls := []string{"OnFileLoading", "OnCopied", "OnTagged:tag2", "Render"}
	got := recorder.Snapshot()
	if !reflect.DeepEqual(got, wantCalls) {
		t.Errorf("handler calls = %v, want %v", got, wantCalls)
	}
}

func Test_runPush_reproducible(t *testing.T) {
	ctx := context.Background()
	t.Setenv("SOURCE_DATE_EPOCH", "1700000000")

	tmpDir := t.TempDir()
	dirPath := filepath.Join(tmpDir, "srcdir")
	if err := os.MkdirAll(dirPath, 0755); err != nil {
		t.Fatal(err)
	}
	fileName := "hi.txt"
	filePath := filepath.Join(dirPath, fileName)
	if err := os.WriteFile(filePath, []byte("hello world"), 0600); err != nil {
		t.Fatal(err)
	}

	// Push to layout1 with a fresh mtime on the directory.
	now1 := time.Now()
	if err := os.Chtimes(dirPath, now1, now1); err != nil {
		t.Fatal(err)
	}
	cmd := pushCmd()
	cmd.SetArgs([]string{
		"--oci-layout",
		"--disable-path-validation",
		filepath.Join(tmpDir, "layout1") + ":tag1",
		dirPath,
	})
	cmd.SetContext(ctx)
	if err := cmd.Execute(); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	// Push to layout2 with a fresh mtime on the directory.
	now2 := now1.Add(time.Hour)
	if err := os.Chtimes(dirPath, now2, now2); err != nil {
		t.Fatal(err)
	}
	cmd2 := pushCmd()
	cmd2.SetArgs([]string{
		"--oci-layout",
		"--disable-path-validation",
		filepath.Join(tmpDir, "layout2") + ":tag1",
		dirPath,
	})
	cmd2.SetContext(ctx)
	if err := cmd2.Execute(); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	// digests must be byte-identical
	digests := map[string]string{}
	for _, layoutDir := range []string{filepath.Join(tmpDir, "layout1"), filepath.Join(tmpDir, "layout2")} {
		store, err := oci.New(layoutDir)
		if err != nil {
			t.Fatalf("failed to open layout %q: %v", layoutDir, err)
		}
		desc, err := store.Resolve(ctx, "tag1")
		if err != nil {
			t.Fatalf("failed to resolve tag1 in %q: %v", layoutDir, err)
		}
		digests[layoutDir] = desc.Digest.String()
	}
	if digests[filepath.Join(tmpDir, "layout1")] != digests[filepath.Join(tmpDir, "layout2")] {
		t.Fatalf("digests differ across runs: %v", digests)
	}
}

func Test_runPush_reproducible_unstableSDE(t *testing.T) {
	ctx := context.Background()
	t.Setenv("SOURCE_DATE_EPOCH", "1700000001")

	tmpDir := t.TempDir()
	fileName := "hi.txt"
	filePath := filepath.Join(tmpDir, fileName)
	if err := os.WriteFile(filePath, []byte("hello world"), 0600); err != nil {
		t.Fatal(err)
	}

	cmd := pushCmd()
	cmd.SetArgs([]string{
		"--oci-layout",
		tmpDir + "/layout:tag1",
		"--disable-path-validation",
		filePath,
	})
	cmd.SetContext(ctx)
	if err := cmd.Execute(); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	store, err := oci.New(tmpDir + "/layout")
	if err != nil {
		t.Fatalf("failed to open layout: %v", err)
	}
	desc, err := store.Resolve(ctx, "tag1")
	if err != nil {
		t.Fatalf("failed to resolve tag1: %v", err)
	}
	wantCreated := "2023-11-14T22:13:21Z"
	if got := desc.Annotations[ocispec.AnnotationCreated]; got != wantCreated {
		t.Fatalf("unexpected created annotation: got %q, want %q", got, wantCreated)
	}
}

func Test_runPush_configMediaType(t *testing.T) {
	tests := []struct {
		name   string
		suffix string
		want   string
	}{
		{"no media type", "", oras.MediaTypeUnknownConfig},
		{"empty media type", ":", oras.MediaTypeUnknownConfig},
		{"custom media type", ":application/vnd.test.config.v1+json", "application/vnd.test.config.v1+json"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tmpDir := t.TempDir()
			configPath := filepath.Join(tmpDir, "config.json")
			if err := os.WriteFile(configPath, []byte("{}"), 0600); err != nil {
				t.Fatal(err)
			}
			filePath := filepath.Join(tmpDir, "hi.txt")
			if err := os.WriteFile(filePath, []byte("hello"), 0600); err != nil {
				t.Fatal(err)
			}
			exportPath := filepath.Join(tmpDir, "manifest.json")

			if err := runPushCmd(t,
				"--oci-layout",
				"--disable-path-validation",
				"--config", configPath+tt.suffix,
				"--export-manifest", exportPath,
				filepath.Join(tmpDir, "layout")+":v1",
				filePath,
			); err != nil {
				t.Fatalf("unexpected error: %v", err)
			}

			content, err := os.ReadFile(exportPath)
			if err != nil {
				t.Fatalf("failed to read the exported manifest: %v", err)
			}
			var manifest ocispec.Manifest
			if err := json.Unmarshal(content, &manifest); err != nil {
				t.Fatalf("failed to parse the exported manifest: %v", err)
			}
			if got := manifest.Config.MediaType; got != tt.want {
				t.Errorf("config media type = %q, want %q", got, tt.want)
			}
		})
	}
}

func Test_runPushRecursive_errType(t *testing.T) {
	// prepare
	cmd := &cobra.Command{}
	cmd.SetContext(context.Background())

	tmpDir := t.TempDir()
	testFile := filepath.Join(tmpDir, "test.txt")
	if err := os.WriteFile(testFile, []byte("test"), 0644); err != nil {
		t.Fatalf("failed to create test file: %v", err)
	}

	// test
	opts := &pushOptions{
		Format: option.Format{
			Type: "unknown",
		},
		Recursive: option.Recursive{
			Recursive:           true,
			MaxBlobsPerManifest: 1000,
		},
	}
	opts.FileRefs = []string{tmpDir}

	got := runPushRecursive(cmd, opts).Error()
	want := oraserrors.UnsupportedFormatTypeError(opts.Format.Type).Error()
	if got != want {
		t.Fatalf("got %v, want %v", got, want)
	}
}

func Test_runPushRecursive_emptyDir(t *testing.T) {
	// prepare
	cmd := &cobra.Command{}
	cmd.SetContext(context.Background())

	tmpDir := t.TempDir()

	// test with empty directory and no preserve-empty-dirs
	opts := &pushOptions{
		Recursive: option.Recursive{
			Recursive:           true,
			MaxBlobsPerManifest: 1000,
			PreserveEmptyDirs:   false,
		},
	}
	opts.FileRefs = []string{tmpDir}

	err := runPushRecursive(cmd, opts)
	if err == nil {
		t.Fatal("expected error for empty directory")
	}
	if err.Error() != "directory is empty; nothing to push" {
		t.Fatalf("got error %q, want %q", err.Error(), "directory is empty; nothing to push")
	}
}

func Test_runPushRecursive_walkError(t *testing.T) {
	// prepare
	cmd := &cobra.Command{}
	cmd.SetContext(context.Background())

	// test with non-existent directory
	opts := &pushOptions{
		Recursive: option.Recursive{
			Recursive:           true,
			MaxBlobsPerManifest: 1000,
		},
	}
	opts.FileRefs = []string{"/nonexistent/path/that/does/not/exist"}

	err := runPushRecursive(cmd, opts)
	if err == nil {
		t.Fatal("expected error for non-existent directory")
	}
}

func Test_doPush(t *testing.T) {
	desc := ocispec.Descriptor{
		MediaType: "application/vnd.oci.image.manifest.v1+json",
		Digest:    "sha256:1234567890abcdef1234567890abcdef1234567890abcdef1234567890abcdef",
		Size:      100,
	}
	packErr := stderrors.New("pack error")
	copyErr := stderrors.New("copy error")
	tests := []struct {
		name       string
		packErr    error
		copyErr    error
		wantErr    error
		wantEvents []string
	}{
		{name: "success", wantEvents: []string{"pack", "copy", "stop"}},
		{name: "pack error", packErr: packErr, wantErr: packErr, wantEvents: []string{"pack", "stop"}},
		{name: "copy error", copyErr: copyErr, wantErr: copyErr, wantEvents: []string{"pack", "copy", "stop"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var events []string
			stopTrack := func() error {
				events = append(events, "stop")
				return nil
			}
			pack := func() (ocispec.Descriptor, error) {
				events = append(events, "pack")
				return desc, tt.packErr
			}
			copyFn := func(got ocispec.Descriptor) error {
				events = append(events, "copy")
				if !reflect.DeepEqual(got, desc) {
					t.Errorf("copied %v, want %v", got, desc)
				}
				return tt.copyErr
			}

			got, err := doPush(stopTrack, pack, copyFn)
			if !stderrors.Is(err, tt.wantErr) {
				t.Fatalf("doPush() error = %v, want %v", err, tt.wantErr)
			}
			if tt.wantErr == nil && !reflect.DeepEqual(got, desc) {
				t.Errorf("doPush() = %v, want %v", got, desc)
			}
			if !reflect.DeepEqual(events, tt.wantEvents) {
				t.Errorf("events = %v, want %v", events, tt.wantEvents)
			}
		})
	}
}

func Test_pushCmd(t *testing.T) {
	cmd := pushCmd()

	// Check command basics
	if cmd.Use == "" {
		t.Error("command Use is empty")
	}
	if cmd.Short == "" {
		t.Error("command Short is empty")
	}
	if cmd.Long == "" {
		t.Error("command Long is empty")
	}

	// Check flags are registered
	flags := []string{
		"config",
		"artifact-type",
		"concurrency",
		"recursive",
		"max-blobs-per-manifest",
		"preserve-empty-dirs",
		"follow-symlinks",
		"stdin-name",
		"stdin-media-type",
	}
	for _, flag := range flags {
		if cmd.Flags().Lookup(flag) == nil {
			t.Errorf("flag %q not registered", flag)
		}
	}
}

func Test_pushOptions_Validate(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "file.txt")
	if err := os.WriteFile(file, []byte("test"), 0600); err != nil {
		t.Fatal(err)
	}
	platform := &ocispec.Platform{OS: "linux", Architecture: "amd64"}
	recursive := func(opts *pushOptions) {
		opts.Recursive.Recursive = true
		opts.PathValidationDisabled = true
		opts.FileRefs = []string{dir}
	}
	stdin := func(opts *pushOptions) {
		opts.hasStdin = true
		opts.stdinName = "stdin.txt"
		opts.FileRefs = []string{"-"}
	}
	type modify = func(*pushOptions)
	tests := []struct {
		name    string
		modify  []modify
		wantErr string // empty if the options are valid
	}{
		{"files", nil, ""},
		{"v1.0 with config", []modify{func(o *pushOptions) {
			o.PackVersion = oras.PackManifestVersion1_0
			o.manifestConfigRef = "config.json"
		}}, ""},
		{"v1.0 with config and artifact type", []modify{func(o *pushOptions) {
			o.PackVersion = oras.PackManifestVersion1_0
			o.manifestConfigRef = "config.json"
			o.artifactType = "test/type"
		}}, "--artifact-type and --config cannot both be provided for 1.0 OCI image"},
		{"v1.1 with config and artifact type", []modify{func(o *pushOptions) {
			o.manifestConfigRef = "config.json"
			o.artifactType = "test/type"
		}}, ""},

		// the checks of the embedded option.Recursive
		{"max blobs too small", []modify{func(o *pushOptions) { o.MaxBlobsPerManifest = 0 }},
			"--max-blobs-per-manifest must be at least 1"},
		{"preserve empty dirs without recursive", []modify{func(o *pushOptions) { o.PreserveEmptyDirs = true }},
			"--preserve-empty-dirs requires --recursive"},
		{"max blobs without recursive", []modify{func(o *pushOptions) { o.hasMaxBlobsPerManifest = true }},
			"--max-blobs-per-manifest requires --recursive"},

		{"stdin", []modify{stdin}, ""},
		{"stdin with media type", []modify{stdin, func(o *pushOptions) {
			o.hasStdinMediaType = true
			o.stdinMediaType = "application/json"
		}}, ""},
		{"stdin name without stdin", []modify{func(o *pushOptions) { o.hasStdinName = true }},
			`--stdin-name requires "-" as a file argument`},
		{"stdin media type without stdin", []modify{func(o *pushOptions) { o.hasStdinMediaType = true }},
			`--stdin-media-type requires "-" as a file argument`},
		{"chunk size with stdin", []modify{stdin, func(o *pushOptions) { o.chunkSize = 64 << 20 }}, ""},
		{"chunk size without stdin", []modify{func(o *pushOptions) { o.chunkSize = 64 << 20 }},
			`--chunk-size requires "-" as a file argument`},
		{"chunk size with manifest media type", []modify{stdin, func(o *pushOptions) {
			o.chunkSize = 64 << 20
			o.stdinMediaType = ocispec.MediaTypeImageManifest
		}}, "--chunk-size cannot be used with a manifest media type"},
		{"stdin without name", []modify{stdin, func(o *pushOptions) { o.stdinName = "" }},
			`stdin input ("-") requires a name`},
		{"stdin with absolute name", []modify{stdin, func(o *pushOptions) { o.stdinName = file }},
			"absolute file paths are insecure and not recommended. If it's intentional, use --disable-path-validation flag to skip this check: " + file},
		{"stdin with absolute name allowed", []modify{stdin, func(o *pushOptions) {
			o.stdinName = file
			o.PathValidationDisabled = true
		}}, ""},
		{"stdin with parent name", []modify{stdin, func(o *pushOptions) { o.stdinName = "../a.txt" }},
			option.ErrParentPathValidation.Error() + ": ../a.txt"},
		{"stdin with the name of a file", []modify{stdin, func(o *pushOptions) { o.FileRefs = []string{"-", "./stdin.txt"} }},
			`stdin name "stdin.txt" duplicates the name of file "./stdin.txt"`},
		{"stdin with the title of a file", []modify{stdin, func(o *pushOptions) {
			o.FileRefs = []string{"-", "a.txt"}
			o.Annotations = map[string]map[string]string{"a.txt": {ocispec.AnnotationTitle: "stdin.txt"}}
		}}, `stdin name "stdin.txt" duplicates the name of file "a.txt"`},
		{"stdin with invalid media type", []modify{stdin, func(o *pushOptions) { o.stdinMediaType = "invalid" }},
			"invalid --stdin-media-type: "},

		{"recursive", []modify{recursive, func(o *pushOptions) { o.hasMaxBlobsPerManifest = true }}, ""},
		{"recursive with stdin", []modify{recursive, stdin}, `stdin ("-") cannot be used with --recursive`},
		{"recursive with config", []modify{recursive, func(o *pushOptions) { o.manifestConfigRef = "config.json" }},
			"--config cannot be used with --recursive"},
		{"recursive with platform", []modify{recursive, func(o *pushOptions) { o.Platform.Platform = platform }},
			"--artifact-platform cannot be used with --recursive"},
		{"recursive with v1.0", []modify{recursive, func(o *pushOptions) { o.Flag = option.ImageSpecV1_0 }},
			"--image-spec v1.0 cannot be used with --recursive: hierarchical manifests require OCI image-spec v1.1"},
		{"recursive with invalid artifact type", []modify{recursive, func(o *pushOptions) { o.artifactType = "invalid" }},
			"invalid artifact type: "},
		{"recursive with two arguments", []modify{recursive, func(o *pushOptions) { o.FileRefs = []string{dir, dir} }},
			"--recursive requires exactly one directory argument"},
		{"recursive with a file", []modify{recursive, func(o *pushOptions) { o.FileRefs = []string{file} }},
			fmt.Sprintf("%q is not a directory; --recursive requires a directory", file)},
		{"recursive with a missing directory", []modify{recursive, func(o *pushOptions) { o.FileRefs = []string{file + "x"} }},
			fmt.Sprintf("cannot access %q: ", file+"x")},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			opts := &pushOptions{}
			opts.PackVersion = oras.PackManifestVersion1_1
			opts.MaxBlobsPerManifest = 1000
			opts.FileRefs = []string{"a.txt"}
			for _, modify := range tt.modify {
				modify(opts)
			}
			err := opts.Validate()
			if tt.wantErr == "" {
				if err != nil {
					t.Fatalf("Validate() error = %v", err)
				}
				return
			}
			if err == nil || !strings.HasPrefix(err.Error(), tt.wantErr) {
				t.Fatalf("Validate() error = %v, want %q", err, tt.wantErr)
			}
		})
	}
}

func Test_pushOptions_completeStdinName(t *testing.T) {
	annotations := map[string]map[string]string{"-": {ocispec.AnnotationTitle: "./title.txt"}}
	tests := []struct {
		name        string
		stdinName   string
		annotations map[string]map[string]string
		want        string
	}{
		{"flag", "./dir/../a.txt", nil, "a.txt"},
		{"annotation", "", annotations, "title.txt"},
		{"flag wins", "a.txt", annotations, "a.txt"},
		{"none", "", nil, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			opts := &pushOptions{stdinName: tt.stdinName}
			opts.Annotations = tt.annotations
			opts.completeStdinName()
			if opts.stdinName != tt.want {
				t.Errorf("stdinName = %q, want %q", opts.stdinName, tt.want)
			}
		})
	}
}

func Test_pushCmd_PreRunE_recursiveValidation(t *testing.T) {
	tests := []struct {
		name    string
		args    []string
		setup   func(t *testing.T) string
		flags   map[string]string
		wantErr string
	}{
		{
			name: "recursive with config error",
			args: []string{"localhost:5000/test:v1", "somedir"},
			setup: func(t *testing.T) string {
				t.Helper()
				return t.TempDir()
			},
			flags: map[string]string{
				"recursive": "true",
				"config":    "config.json",
			},
			wantErr: "--config cannot be used with --recursive",
		},
		{
			name: "recursive with multiple args error",
			args: []string{"localhost:5000/test:v1", "dir1", "dir2"},
			setup: func(t *testing.T) string {
				t.Helper()
				return t.TempDir()
			},
			flags: map[string]string{
				"recursive": "true",
			},
			wantErr: "--recursive requires exactly one directory argument",
		},
		{
			name: "recursive with file instead of dir",
			args: []string{"localhost:5000/test:v1"},
			setup: func(t *testing.T) string {
				t.Helper()
				dir := t.TempDir()
				file := filepath.Join(dir, "file.txt")
				_ = os.WriteFile(file, []byte("test"), 0644)
				return file
			},
			flags: map[string]string{
				"recursive":               "true",
				"disable-path-validation": "true",
			},
			wantErr: "is not a directory; --recursive requires a directory",
		},
		{
			name: "recursive with absolute directory path",
			args: []string{"localhost:5000/test:v1"},
			setup: func(t *testing.T) string {
				t.Helper()
				// t.TempDir() returns an absolute path; recursive push must
				// disable the absolute-path validation that applies to
				// file-as-artifact arguments.
				return t.TempDir()
			},
			flags: map[string]string{
				"recursive": "true",
			},
			wantErr: "",
		},
		{
			name: "recursive with nonexistent path",
			args: []string{"localhost:5000/test:v1", "nonexistent_path"},
			setup: func(t *testing.T) string {
				t.Helper()
				return ""
			},
			flags: map[string]string{
				"recursive": "true",
			},
			wantErr: "cannot access",
		},
		{
			name: "recursive with artifact platform",
			args: []string{"localhost:5000/test:v1"},
			setup: func(t *testing.T) string {
				t.Helper()
				return t.TempDir()
			},
			flags: map[string]string{
				"recursive":         "true",
				"artifact-platform": "linux/arm64",
			},
			wantErr: "--artifact-platform cannot be used with --recursive",
		},
		{
			name: "recursive with image-spec v1.0",
			args: []string{"localhost:5000/test:v1"},
			setup: func(t *testing.T) string {
				t.Helper()
				return t.TempDir()
			},
			flags: map[string]string{
				"recursive":  "true",
				"image-spec": "v1.0",
			},
			wantErr: "--image-spec v1.0 cannot be used with --recursive",
		},
		{
			name: "max-blobs-per-manifest without recursive",
			args: []string{"localhost:5000/test:v1", "hi.txt"},
			setup: func(t *testing.T) string {
				t.Helper()
				return ""
			},
			flags: map[string]string{
				"max-blobs-per-manifest":  "50",
				"disable-path-validation": "true",
			},
			wantErr: "--max-blobs-per-manifest requires --recursive",
		},
		{
			name: "recursive with invalid artifact type",
			args: []string{"localhost:5000/test:v1"},
			setup: func(t *testing.T) string {
				t.Helper()
				return t.TempDir()
			},
			flags: map[string]string{
				"recursive":     "true",
				"artifact-type": "not a media type",
			},
			wantErr: "invalid media type",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cmd := pushCmd()
			cmd.SetContext(context.Background())

			path := tt.setup(t)

			// Build args
			args := tt.args
			if path != "" && len(args) == 1 {
				args = append(args, path)
			}

			// Set flags
			for k, v := range tt.flags {
				if err := cmd.Flags().Set(k, v); err != nil {
					t.Fatalf("failed to set flag %s: %v", k, err)
				}
			}

			// Run PreRunE
			err := cmd.PreRunE(cmd, args)
			if tt.wantErr == "" {
				if err != nil {
					t.Fatalf("unexpected error: %v", err)
				}
				return
			}
			if err == nil {
				t.Fatal("expected error")
			}
			if !strings.Contains(err.Error(), tt.wantErr) {
				t.Errorf("error %q does not contain %q", err.Error(), tt.wantErr)
			}
		})
	}
}

// newRecursiveTestDir creates a nested directory tree for recursive push tests.
func newRecursiveTestDir(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	files := map[string]string{
		"a.txt":            "a",
		"sub/b.txt":        "b",
		"sub/nested/c.txt": "c",
	}
	for name, data := range files {
		p := filepath.Join(root, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(p), 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

func runPushCmd(t *testing.T, args ...string) error {
	t.Helper()
	cmd := pushCmd()
	cmd.SetArgs(args)
	cmd.SetOut(&strings.Builder{})
	cmd.SetErr(&strings.Builder{})
	cmd.SetContext(context.Background())
	return cmd.Execute()
}

func Test_runPushRecursive_ociLayout(t *testing.T) {
	srcDir := newRecursiveTestDir(t)
	layoutDir := filepath.Join(t.TempDir(), "layout")
	exportPath := filepath.Join(t.TempDir(), "manifest.json")
	annotationFile := filepath.Join(t.TempDir(), "annotations.json")
	if err := os.WriteFile(annotationFile, []byte(`{"$manifest":{"k":"v"},"a.txt":{"file":"a"}}`), 0600); err != nil {
		t.Fatal(err)
	}

	if err := runPushCmd(t,
		"--oci-layout",
		"--recursive",
		"--max-blobs-per-manifest", "1",
		"--annotation-file", annotationFile,
		"--export-manifest", exportPath,
		"--disable-path-validation",
		layoutDir+":v1,v2",
		srcDir,
	); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	store, err := oci.New(layoutDir)
	if err != nil {
		t.Fatalf("failed to open pushed layout: %v", err)
	}
	for _, tag := range []string{"v1", "v2"} {
		if _, err := store.Resolve(context.Background(), tag); err != nil {
			t.Errorf("expected tag %q to be resolvable, got error: %v", tag, err)
		}
	}
	if _, err := os.Stat(exportPath); err != nil {
		t.Errorf("expected exported manifest at %q: %v", exportPath, err)
	}
}

func Test_runPushRecursive_ociLayoutPathExtraTags(t *testing.T) {
	srcDir := newRecursiveTestDir(t)
	layoutDir := filepath.Join(t.TempDir(), "layout")
	repo := "localhost:5000/team/app"

	if err := runPushCmd(t,
		"--oci-layout-path", layoutDir,
		"--recursive",
		"--disable-path-validation",
		repo+":v1,v2",
		srcDir,
	); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	ctx := context.Background()
	store, err := oci.New(layoutDir)
	if err != nil {
		t.Fatalf("failed to open pushed layout: %v", err)
	}
	want, err := store.Resolve(ctx, repo+":v1")
	if err != nil {
		t.Fatalf("failed to resolve %q: %v", repo+":v1", err)
	}
	got, err := store.Resolve(ctx, repo+":v2")
	if err != nil {
		t.Fatalf("failed to resolve %q: %v", repo+":v2", err)
	}
	if got.Digest != want.Digest {
		t.Errorf("%q resolves to %s, want %s", repo+":v2", got.Digest, want.Digest)
	}
	if _, err := store.Resolve(ctx, "v2"); !stderrors.Is(err, errdef.ErrNotFound) {
		t.Errorf("bare v2 lookup = %v, want %v", err, errdef.ErrNotFound)
	}
}

func Test_runPushRecursive_noTag(t *testing.T) {
	srcDir := newRecursiveTestDir(t)
	layoutDir := filepath.Join(t.TempDir(), "layout")

	if err := runPushCmd(t,
		"--oci-layout",
		"--recursive",
		"--format", "json",
		"--disable-path-validation",
		layoutDir,
		srcDir,
	); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
}

// Test_runPushRecursive_jsonOutput verifies that --format json emits a single
// valid JSON document on stdout: the plain-text summary must not be appended to
// it, and progress stays on stderr.
func Test_runPushRecursive_jsonOutput(t *testing.T) {
	srcDir := newRecursiveTestDir(t)
	layoutDir := filepath.Join(t.TempDir(), "layout")

	cmd := pushCmd()
	var out, statusOut strings.Builder
	cmd.SetArgs([]string{
		"--oci-layout",
		"--recursive",
		"--format", "json",
		"--disable-path-validation",
		layoutDir + ":v1",
		srcDir,
	})
	cmd.SetOut(&out)
	cmd.SetErr(&statusOut)
	cmd.SetContext(context.Background())
	if err := cmd.Execute(); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	var doc map[string]any
	if err := json.Unmarshal([]byte(out.String()), &doc); err != nil {
		t.Fatalf("output is not a single JSON document: %v\noutput:\n%s", err, out.String())
	}
	if got := statusOut.String(); !strings.Contains(got, status.PushPromptUploading) {
		t.Errorf("stderr = %q, want progress output", got)
	}
}

func Test_runPushRecursive_preserveEmptyDirs(t *testing.T) {
	srcDir := t.TempDir()
	if err := os.Mkdir(filepath.Join(srcDir, "empty"), 0755); err != nil {
		t.Fatal(err)
	}
	layoutDir := filepath.Join(t.TempDir(), "layout")

	if err := runPushCmd(t,
		"--oci-layout",
		"--recursive",
		"--preserve-empty-dirs",
		"--disable-path-validation",
		layoutDir+":v1",
		srcDir,
	); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
}

func runPullCmd(t *testing.T, args ...string) error {
	t.Helper()
	cmd := pullCmd()
	cmd.SetArgs(args)
	cmd.SetOut(&strings.Builder{})
	cmd.SetErr(&strings.Builder{})
	cmd.SetContext(context.Background())
	return cmd.Execute()
}

// listTree returns the relative slash paths of all entries under root,
// suffixing directories with "/".
func listTree(t *testing.T, root string) []string {
	t.Helper()
	var entries []string
	err := filepath.Walk(root, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		if rel == "." {
			return nil
		}
		rel = filepath.ToSlash(rel)
		if info.IsDir() {
			rel += "/"
		}
		entries = append(entries, rel)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return entries
}

func assertTree(t *testing.T, root string, want ...string) {
	t.Helper()
	got := listTree(t, root)
	if len(got) != len(want) {
		t.Fatalf("output tree = %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("output tree = %v, want %v", got, want)
		}
	}
}

// Test_runPushRecursive_flatDirRoundTrip is a regression test: the root
// manifest descriptor used to carry AnnotationTitle = <directory basename>, so
// pulling a flat directory produced an extra file named after the source
// directory containing manifest JSON, and failed with "duplicate name" or
// "is a directory" when that name collided.
func Test_runPushRecursive_flatDirRoundTrip(t *testing.T) {
	srcDir := filepath.Join(t.TempDir(), "src")
	// "src" matches the source directory basename: the historical collision case
	for _, name := range []string{"a", "src"} {
		if err := os.MkdirAll(srcDir, 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(srcDir, name), []byte(name), 0600); err != nil {
			t.Fatal(err)
		}
	}
	layoutDir := filepath.Join(t.TempDir(), "layout")

	if err := runPushCmd(t,
		"--oci-layout",
		"--recursive",
		"--disable-path-validation",
		layoutDir+":v1",
		srcDir,
	); err != nil {
		t.Fatalf("push: %v", err)
	}

	outDir := t.TempDir()
	if err := runPullCmd(t, "--oci-layout", layoutDir+":v1", "-o", outDir); err != nil {
		t.Fatalf("pull: %v", err)
	}
	assertTree(t, outDir, "a", "src")
	for _, name := range []string{"a", "src"} {
		data, err := os.ReadFile(filepath.Join(outDir, name))
		if err != nil {
			t.Fatal(err)
		}
		if string(data) != name {
			t.Errorf("file %q content = %q, want %q", name, data, name)
		}
	}
}

// Test_runPushRecursive_emptyDirRoundTrip verifies that --preserve-empty-dirs
// round-trips: pull restores the empty directory.
func Test_runPushRecursive_emptyDirRoundTrip(t *testing.T) {
	srcDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(srcDir, "a.txt"), []byte("a"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(srcDir, "sub", "empty"), 0755); err != nil {
		t.Fatal(err)
	}
	layoutDir := filepath.Join(t.TempDir(), "layout")

	if err := runPushCmd(t,
		"--oci-layout",
		"--recursive",
		"--preserve-empty-dirs",
		"--disable-path-validation",
		layoutDir+":v1",
		srcDir,
	); err != nil {
		t.Fatalf("push: %v", err)
	}

	outDir := t.TempDir()
	if err := runPullCmd(t, "--oci-layout", layoutDir+":v1", "-o", outDir); err != nil {
		t.Fatalf("pull: %v", err)
	}
	assertTree(t, outDir, "a.txt", "sub/", "sub/empty/")
}

// Test_runPushRecursive_annotationRename verifies that renaming a file through
// an annotation file works: the store must register the file under the
// annotated title, or copying fails with "not found".
func Test_runPushRecursive_annotationRename(t *testing.T) {
	srcDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(srcDir, "a"), []byte("a"), 0600); err != nil {
		t.Fatal(err)
	}
	annotationFile := filepath.Join(t.TempDir(), "annotations.json")
	if err := os.WriteFile(annotationFile, []byte(`{"a":{"org.opencontainers.image.title":"renamed"}}`), 0600); err != nil {
		t.Fatal(err)
	}
	layoutDir := filepath.Join(t.TempDir(), "layout")

	if err := runPushCmd(t,
		"--oci-layout",
		"--recursive",
		"--annotation-file", annotationFile,
		"--disable-path-validation",
		layoutDir+":v1",
		srcDir,
	); err != nil {
		t.Fatalf("push: %v", err)
	}

	outDir := t.TempDir()
	if err := runPullCmd(t, "--oci-layout", layoutDir+":v1", "-o", outDir); err != nil {
		t.Fatalf("pull: %v", err)
	}
	assertTree(t, outDir, "renamed")
}

// Test_runPushRecursive_symlinkNotFollowed verifies that without
// --follow-symlinks a symlink is skipped entirely: its target contents,
// which may live outside the pushed directory, must never be uploaded.
func Test_runPushRecursive_symlinkNotFollowed(t *testing.T) {
	outsideDir := t.TempDir()
	outsideFile := filepath.Join(outsideDir, "secret")
	if err := os.WriteFile(outsideFile, []byte("OUTSIDE DATA"), 0600); err != nil {
		t.Fatal(err)
	}

	srcDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(srcDir, "a"), []byte("a"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outsideFile, filepath.Join(srcDir, "link")); err != nil {
		t.Skipf("symlinks not supported: %v", err)
	}
	layoutDir := filepath.Join(t.TempDir(), "layout")

	if err := runPushCmd(t,
		"--oci-layout",
		"--recursive",
		"--disable-path-validation",
		layoutDir+":v1",
		srcDir,
	); err != nil {
		t.Fatalf("push: %v", err)
	}

	outDir := t.TempDir()
	if err := runPullCmd(t, "--oci-layout", layoutDir+":v1", "-o", outDir); err != nil {
		t.Fatalf("pull: %v", err)
	}
	assertTree(t, outDir, "a")
}

func Test_runPushRecursive_brokenSymlink(t *testing.T) {
	srcDir := t.TempDir()
	if err := os.Symlink(filepath.Join(srcDir, "missing"), filepath.Join(srcDir, "broken")); err != nil {
		t.Skipf("symlinks not supported: %v", err)
	}
	layoutDir := filepath.Join(t.TempDir(), "layout")

	err := runPushCmd(t,
		"--oci-layout",
		"--recursive",
		"--follow-symlinks",
		"--disable-path-validation",
		layoutDir+":v1",
		srcDir,
	)
	if err == nil || !strings.Contains(err.Error(), "failed to walk directory") {
		t.Fatalf("got error %v, want walk error", err)
	}
}

// Test_runPushRecursive_manifestTitleAnnotation verifies that a user-supplied
// org.opencontainers.image.title manifest annotation does not end up on
// structural descriptors. The chunk, index, and root descriptors would all
// share that title, so pull failed with "duplicate name" and materialized
// manifest JSON as a file.
func Test_runPushRecursive_manifestTitleAnnotation(t *testing.T) {
	srcDir := t.TempDir()
	// files plus a subdirectory force a chunk manifest under an index
	if err := os.WriteFile(filepath.Join(srcDir, "a"), []byte("a"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(srcDir, "sub"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(srcDir, "sub", "b"), []byte("b"), 0600); err != nil {
		t.Fatal(err)
	}
	layoutDir := filepath.Join(t.TempDir(), "layout")

	if err := runPushCmd(t,
		"--oci-layout",
		"--recursive",
		"--annotation", "org.opencontainers.image.title=custom",
		"--disable-path-validation",
		layoutDir+":v1",
		srcDir,
	); err != nil {
		t.Fatalf("push: %v", err)
	}

	outDir := t.TempDir()
	if err := runPullCmd(t, "--oci-layout", layoutDir+":v1", "-o", outDir); err != nil {
		t.Fatalf("pull: %v", err)
	}
	assertTree(t, outDir, "a", "sub/", "sub/b")
}

// Test_runPushRecursive_configAnnotations verifies that $config annotations
// from an annotation file are applied to the config descriptors of recursive
// manifests. They used to be silently dropped: ordinary push passes them to
// PackManifestOptions, but the recursive builder pushed bare "{}" configs.
func Test_runPushRecursive_configAnnotations(t *testing.T) {
	srcDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(srcDir, "a"), []byte("a"), 0600); err != nil {
		t.Fatal(err)
	}
	annotationFile := filepath.Join(t.TempDir(), "annotations.json")
	if err := os.WriteFile(annotationFile, []byte(`{"$config":{"k":"v"}}`), 0600); err != nil {
		t.Fatal(err)
	}
	layoutDir := filepath.Join(t.TempDir(), "layout")

	if err := runPushCmd(t,
		"--oci-layout",
		"--recursive",
		"--annotation-file", annotationFile,
		"--disable-path-validation",
		layoutDir+":v1",
		srcDir,
	); err != nil {
		t.Fatalf("push: %v", err)
	}

	store, err := oci.New(layoutDir)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	rootDesc, err := store.Resolve(ctx, "v1")
	if err != nil {
		t.Fatal(err)
	}
	rc, err := store.Fetch(ctx, rootDesc)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rc.Close() }()
	var manifest ocispec.Manifest
	if err := json.NewDecoder(rc).Decode(&manifest); err != nil {
		t.Fatal(err)
	}
	if manifest.Config.Annotations["k"] != "v" {
		t.Errorf("config annotations = %v, want k=v", manifest.Config.Annotations)
	}
}

func Test_runPushRecursive_configTitleCollision(t *testing.T) {
	tests := []struct {
		name        string
		file        string
		annotations string
		wantErr     string
	}{
		{
			name:        "file name",
			file:        "config.json",
			annotations: `{"$config":{"org.opencontainers.image.title":"config.json"}}`,
			wantErr:     `layer "config.json" has the same name as the "$config" title`,
		},
		{
			name:        "annotated nested file",
			file:        "sub/input.txt",
			annotations: `{"$config":{"org.opencontainers.image.title":"config.json"},"sub/input.txt":{"org.opencontainers.image.title":"config.json"}}`,
			wantErr:     `layer "config.json" has the same name as the "$config" title`,
		},
		{
			name:        "aliased config title",
			file:        "config.json",
			annotations: `{"$config":{"org.opencontainers.image.title":"./config.json"}}`,
			wantErr:     `layer "config.json" has the same name as the "$config" title`,
		},
		{
			name:        "aliased layer title",
			file:        "sub/input.txt",
			annotations: `{"$config":{"org.opencontainers.image.title":"config.json"},"sub/input.txt":{"org.opencontainers.image.title":"./config.json"}}`,
			wantErr:     `layer "./config.json" has the same name as the "$config" title`,
		},
		{
			name:        "file nested under config title",
			file:        "sub/input.txt",
			annotations: `{"$config":{"org.opencontainers.image.title":"sub"}}`,
			wantErr:     "sub/input.txt: overlaps sub: duplicate name",
		},
		{
			name:        "distinct titles",
			file:        "sub/input.txt",
			annotations: `{"$config":{"org.opencontainers.image.title":"config.json"}}`,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			srcDir := t.TempDir()
			path := filepath.Join(srcDir, filepath.FromSlash(tt.file))
			if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, []byte("content"), 0600); err != nil {
				t.Fatal(err)
			}
			annotationFile := filepath.Join(t.TempDir(), "annotations.json")
			if err := os.WriteFile(annotationFile, []byte(tt.annotations), 0600); err != nil {
				t.Fatal(err)
			}
			layoutDir := filepath.Join(t.TempDir(), "layout")
			err := runPushCmd(t, "--oci-layout", "--recursive", "--annotation-file", annotationFile, "--disable-path-validation", layoutDir+":v1", srcDir)
			if tt.wantErr == "" {
				if err != nil {
					t.Fatalf("push: %v", err)
				}
			} else if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("push error = %v, want %q", err, tt.wantErr)
			}
		})
	}
}

// Test_runPushRecursive_reproducible verifies that SOURCE_DATE_EPOCH pins the
// org.opencontainers.image.created annotation on manifests built by a
// recursive push, matching the ordinary push path: without it, PackManifest
// stamps the wall-clock time and recursive pushes are not reproducible.
func Test_runPushRecursive_reproducible(t *testing.T) {
	t.Setenv("SOURCE_DATE_EPOCH", "1700000000")
	wantCreated := "2023-11-14T22:13:20Z"
	ctx := context.Background()

	srcDir := filepath.Join(t.TempDir(), "src")
	if err := os.MkdirAll(srcDir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(srcDir, "a.txt"), []byte("a"), 0600); err != nil {
		t.Fatal(err)
	}

	pushOnce := func(layoutDir string) ocispec.Descriptor {
		t.Helper()
		if err := runPushCmd(t,
			"--oci-layout",
			"--recursive",
			"--disable-path-validation",
			layoutDir+":v1",
			srcDir,
		); err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		store, err := oci.New(layoutDir)
		if err != nil {
			t.Fatal(err)
		}
		desc, err := store.Resolve(ctx, "v1")
		if err != nil {
			t.Fatal(err)
		}
		return desc
	}

	tmp := t.TempDir()
	first := pushOnce(filepath.Join(tmp, "layout1"))
	second := pushOnce(filepath.Join(tmp, "layout2"))
	if first.Digest != second.Digest {
		t.Errorf("recursive push is not reproducible: root digests %s and %s differ", first.Digest, second.Digest)
	}

	store, err := oci.New(filepath.Join(tmp, "layout1"))
	if err != nil {
		t.Fatal(err)
	}
	rc, err := store.Fetch(ctx, first)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rc.Close() }()
	var manifest ocispec.Manifest
	if err := json.NewDecoder(rc).Decode(&manifest); err != nil {
		t.Fatal(err)
	}
	if got := manifest.Annotations[ocispec.AnnotationCreated]; got != wantCreated {
		t.Errorf("created annotation = %q, want %q", got, wantCreated)
	}
}

// Test_runPushRecursive_invalidSourceDateEpoch verifies that a recursive push
// rejects an invalid SOURCE_DATE_EPOCH like the ordinary push path, instead of
// silently pushing manifests stamped with the wall-clock time.
func Test_runPushRecursive_invalidSourceDateEpoch(t *testing.T) {
	t.Setenv("SOURCE_DATE_EPOCH", "not-a-number")

	srcDir := filepath.Join(t.TempDir(), "src")
	if err := os.MkdirAll(srcDir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(srcDir, "a.txt"), []byte("a"), 0600); err != nil {
		t.Fatal(err)
	}

	layoutDir := filepath.Join(t.TempDir(), "layout")
	err := runPushCmd(t,
		"--oci-layout",
		"--recursive",
		"--disable-path-validation",
		layoutDir+":v1",
		srcDir,
	)
	if err == nil || !strings.Contains(err.Error(), "invalid SOURCE_DATE_EPOCH") {
		t.Fatalf("runPushCmd() error = %v, want invalid SOURCE_DATE_EPOCH error", err)
	}
	if _, err := os.Stat(layoutDir); !stderrors.Is(err, os.ErrNotExist) {
		t.Errorf("os.Stat(%q) error = %v, want the layout not to be created", layoutDir, err)
	}
}

func runPushCmdWithStdin(t *testing.T, stdin io.Reader, args ...string) error {
	t.Helper()
	cmd := pushCmd()
	cmd.SetArgs(args)
	cmd.SetIn(stdin)
	cmd.SetOut(&strings.Builder{})
	cmd.SetErr(&strings.Builder{})
	cmd.SetContext(context.Background())
	return cmd.Execute()
}

func fetchOCIManifest(t *testing.T, layoutDir, tag string) ocispec.Manifest {
	t.Helper()
	ctx := context.Background()
	store, err := oci.New(layoutDir)
	if err != nil {
		t.Fatal(err)
	}
	desc, err := store.Resolve(ctx, tag)
	if err != nil {
		t.Fatal(err)
	}
	rc, err := store.Fetch(ctx, desc)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rc.Close() }()
	var manifest ocispec.Manifest
	if err := json.NewDecoder(rc).Decode(&manifest); err != nil {
		t.Fatal(err)
	}
	return manifest
}

func Test_runPush_stdin_ociLayoutRoundTrip(t *testing.T) {
	layoutDir := filepath.Join(t.TempDir(), "layout")
	payload := `{"hello":"from stdin"}`

	cmd := pushCmd()
	var out, statusOut strings.Builder
	cmd.SetArgs([]string{
		"--oci-layout",
		"--stdin-name", "data.json",
		"--stdin-media-type", "application/json",
		layoutDir + ":v1",
		"-",
	})
	cmd.SetIn(strings.NewReader(payload))
	cmd.SetOut(&out)
	cmd.SetErr(&statusOut)
	cmd.SetContext(context.Background())
	if err := cmd.Execute(); err != nil {
		t.Fatalf("push from stdin failed: %v", err)
	}
	if strings.Contains(statusOut.String(), "Uploading empty artifact") {
		t.Errorf("unexpected empty artifact message in status:\n%s", statusOut.String())
	}
	if !strings.Contains(statusOut.String(), "Uploaded") || !strings.Contains(statusOut.String(), "data.json") {
		t.Errorf("expected Uploaded status for data.json in stderr:\n%s", statusOut.String())
	}
	if strings.Contains(statusOut.String(), "Exists") {
		t.Errorf("unexpected Exists status for newly uploaded stdin layer:\n%s", statusOut.String())
	}

	manifest := fetchOCIManifest(t, layoutDir, "v1")
	if len(manifest.Layers) != 1 {
		t.Fatalf("len(layers) = %d, want 1", len(manifest.Layers))
	}
	layer := manifest.Layers[0]
	if layer.MediaType != "application/json" {
		t.Errorf("layer mediaType = %q, want %q", layer.MediaType, "application/json")
	}
	if layer.Annotations[ocispec.AnnotationTitle] != "data.json" {
		t.Errorf("layer title = %q, want %q", layer.Annotations[ocispec.AnnotationTitle], "data.json")
	}
	if layer.Digest != digest.FromString(payload) {
		t.Errorf("layer digest = %s, want %s", layer.Digest, digest.FromString(payload))
	}
	if layer.Size != int64(len(payload)) {
		t.Errorf("layer size = %d, want %d", layer.Size, len(payload))
	}

	outDir := t.TempDir()
	if err := runPullCmd(t, "--oci-layout", layoutDir+":v1", "-o", outDir); err != nil {
		t.Fatalf("pull failed: %v", err)
	}
	got, err := os.ReadFile(filepath.Join(outDir, "data.json"))
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != payload {
		t.Fatalf("pulled content = %q, want %q", got, payload)
	}
}

func Test_runPush_stdin_defaultMediaType(t *testing.T) {
	layoutDir := filepath.Join(t.TempDir(), "layout")
	payload := "raw stream bytes"

	if err := runPushCmdWithStdin(t,
		strings.NewReader(payload),
		"--oci-layout",
		"--stdin-name", "stream.bin",
		layoutDir+":v1",
		"-",
	); err != nil {
		t.Fatalf("push from stdin failed: %v", err)
	}

	manifest := fetchOCIManifest(t, layoutDir, "v1")
	if len(manifest.Layers) != 1 {
		t.Fatalf("len(layers) = %d, want 1", len(manifest.Layers))
	}
	if manifest.Layers[0].MediaType != ocispec.MediaTypeImageLayer {
		t.Errorf("layer mediaType = %q, want %q", manifest.Layers[0].MediaType, ocispec.MediaTypeImageLayer)
	}
}

func Test_runPush_stdin_withRegularFiles(t *testing.T) {
	tmpDir := t.TempDir()
	fileA := filepath.Join(tmpDir, "a.txt")
	fileB := filepath.Join(tmpDir, "b.txt")
	if err := os.WriteFile(fileA, []byte("file A"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(fileB, []byte("file B"), 0600); err != nil {
		t.Fatal(err)
	}
	layoutDir := filepath.Join(tmpDir, "layout")

	if err := runPushCmdWithStdin(t,
		strings.NewReader("from stdin"),
		"--oci-layout",
		"--disable-path-validation",
		"--stdin-name", "middle.txt",
		layoutDir+":v1",
		fileA, "-", fileB,
	); err != nil {
		t.Fatalf("push failed: %v", err)
	}

	manifest := fetchOCIManifest(t, layoutDir, "v1")
	if len(manifest.Layers) != 3 {
		t.Fatalf("len(layers) = %d, want 3", len(manifest.Layers))
	}
	if got := manifest.Layers[1].Annotations[ocispec.AnnotationTitle]; got != "middle.txt" {
		t.Errorf("layer[1] title = %q, want %q", got, "middle.txt")
	}
	if got := manifest.Layers[1].Digest; got != digest.FromString("from stdin") {
		t.Errorf("layer[1] digest = %s, want %s", got, digest.FromString("from stdin"))
	}
}

func Test_runPush_stdin_annotationFileTitle(t *testing.T) {
	tmpDir := t.TempDir()
	annotationFile := filepath.Join(tmpDir, "annotations.json")
	if err := os.WriteFile(annotationFile, []byte(`{"-":{"org.opencontainers.image.title":"from-anno.txt","custom.key":"custom.val"}}`), 0600); err != nil {
		t.Fatal(err)
	}
	layoutDir := filepath.Join(tmpDir, "layout")

	if err := runPushCmdWithStdin(t,
		strings.NewReader("annotated stdin"),
		"--oci-layout",
		"--annotation-file", annotationFile,
		layoutDir+":v1",
		"-",
	); err != nil {
		t.Fatalf("push failed: %v", err)
	}

	manifest := fetchOCIManifest(t, layoutDir, "v1")
	if len(manifest.Layers) != 1 {
		t.Fatalf("len(layers) = %d, want 1", len(manifest.Layers))
	}
	annos := manifest.Layers[0].Annotations
	if annos[ocispec.AnnotationTitle] != "from-anno.txt" {
		t.Errorf("title = %q, want %q", annos[ocispec.AnnotationTitle], "from-anno.txt")
	}
	if annos["custom.key"] != "custom.val" {
		t.Errorf("custom.key = %q, want %q", annos["custom.key"], "custom.val")
	}
}

func Test_runPush_stdin_empty(t *testing.T) {
	layoutDir := filepath.Join(t.TempDir(), "layout")

	if err := runPushCmdWithStdin(t,
		strings.NewReader(""),
		"--oci-layout",
		"--stdin-name", "empty.bin",
		layoutDir+":v1",
		"-",
	); err != nil {
		t.Fatalf("push empty stdin failed: %v", err)
	}

	manifest := fetchOCIManifest(t, layoutDir, "v1")
	if len(manifest.Layers) != 1 {
		t.Fatalf("len(layers) = %d, want 1", len(manifest.Layers))
	}
	if manifest.Layers[0].Size != 0 {
		t.Errorf("layer size = %d, want 0", manifest.Layers[0].Size)
	}
	if manifest.Layers[0].Digest != digest.FromString("") {
		t.Errorf("layer digest = %s, want %s", manifest.Layers[0].Digest, digest.FromString(""))
	}
}

func Test_runPush_stdin_alreadyExists(t *testing.T) {
	t.Setenv("SOURCE_DATE_EPOCH", "1700000000")
	layoutDir := filepath.Join(t.TempDir(), "layout")
	payload := "duplicate blob content"
	suffix := " " + digest.FromString(payload).Encoded()[:12] + " dup.txt\n"

	// Exercise both a new manifest and one that is already present.
	for i, tag := range []string{"v1", "v2", "v2"} {
		cmd := pushCmd()
		var statusOut strings.Builder
		cmd.SetArgs([]string{
			"--oci-layout",
			"--no-tty",
			"--annotation", "test.tag=" + tag,
			"--stdin-name", "dup.txt",
			layoutDir + ":" + tag,
			"-",
		})
		cmd.SetIn(strings.NewReader(payload))
		cmd.SetOut(io.Discard)
		cmd.SetErr(&statusOut)
		cmd.SetContext(context.Background())
		if err := cmd.Execute(); err != nil {
			t.Fatalf("push %s failed: %v", tag, err)
		}
		want, unexpected := status.PushPromptUploaded+suffix, status.PushPromptExists+suffix
		if i > 0 {
			want, unexpected = unexpected, want
		}
		if got := statusOut.String(); strings.Count(got, want) != 1 || strings.Contains(got, unexpected) {
			t.Errorf("push %s status = %q, want exactly one %q and no %q", tag, got, want, unexpected)
		}
	}

	m1 := fetchOCIManifest(t, layoutDir, "v1")
	m2 := fetchOCIManifest(t, layoutDir, "v2")
	if m1.Layers[0].Digest != m2.Layers[0].Digest {
		t.Errorf("layer digests differ: %s vs %s", m1.Layers[0].Digest, m2.Layers[0].Digest)
	}
}

func Test_pushStdin_onCopySkippedError(t *testing.T) {
	ctx := context.Background()
	const payload = "duplicate blob content"
	opts := pushOptions{stdinName: "dup.txt"}
	expected := opts.stdinDescriptor()
	dst := memory.New()
	desc := content.NewDescriptorFromBytes(expected.MediaType, []byte(payload))
	if err := dst.Push(ctx, desc, strings.NewReader(payload)); err != nil {
		t.Fatal(err)
	}

	wantErr := stderrors.New("write status failed")
	reader, writer := io.Pipe()
	defer writer.Close()
	if err := reader.CloseWithError(wantErr); err != nil {
		t.Fatal(err)
	}
	statusHandler := status.NewTextPushHandler(output.NewPrinter(writer, io.Discard), nil)
	_, _, err := pushStdin(ctx, strings.NewReader(payload), expected, dst, statusHandler)
	if !stderrors.Is(err, wantErr) {
		t.Fatalf("pushStdin() error = %v, want %v", err, wantErr)
	}
}

func Test_pushCmd_stdin_validation(t *testing.T) {
	tests := []struct {
		name    string
		args    []string
		wantErr string
	}{
		{
			name:    "missing stdin name",
			args:    []string{"localhost:5000/test:v1", "-"},
			wantErr: "--stdin-name",
		},
		{
			name:    "duplicate stdin arg",
			args:    []string{"--stdin-name", "a.txt", "localhost:5000/test:v1", "-", "-"},
			wantErr: "only be specified once",
		},
		{
			name:    "conflict with password-stdin",
			args:    []string{"--password-stdin", "--stdin-name", "a.txt", "localhost:5000/test:v1", "-"},
			wantErr: "--password-stdin",
		},
		{
			name:    "conflict with identity-token-stdin",
			args:    []string{"--identity-token-stdin", "--stdin-name", "a.txt", "localhost:5000/test:v1", "-"},
			wantErr: "--identity-token-stdin",
		},
		{
			name:    "stdin-name without dash",
			args:    []string{"--stdin-name", "a.txt", "localhost:5000/test:v1", "hi.txt"},
			wantErr: `--stdin-name requires "-"`,
		},
		{
			name:    "stdin-media-type without dash",
			args:    []string{"--stdin-media-type", "application/json", "localhost:5000/test:v1", "hi.txt"},
			wantErr: `--stdin-media-type requires "-"`,
		},
		{
			name:    "stdin with recursive",
			args:    []string{"--recursive", "--stdin-name", "a.txt", "localhost:5000/test:v1", "-"},
			wantErr: "--recursive",
		},
		{
			name:    "dash colon media type form rejected",
			args:    []string{"localhost:5000/test:v1", "--", "-:application/json"},
			wantErr: "--stdin-media-type",
		},
		{
			name:    "invalid stdin media type",
			args:    []string{"--stdin-name", "a.txt", "--stdin-media-type", "not a media type", "localhost:5000/test:v1", "-"},
			wantErr: "invalid --stdin-media-type",
		},
		{
			name:    "chunk-size with manifest media type",
			args:    []string{"--chunk-size", "64MiB", "--stdin-name", "m.json", "--stdin-media-type", ocispec.MediaTypeImageManifest, "localhost:5000/test:v1", "-"},
			wantErr: "--chunk-size cannot be used with a manifest media type",
		},
		{
			name:    "absolute stdin name rejected",
			args:    []string{"--stdin-name", filepath.Join(t.TempDir(), "abs.txt"), "localhost:5000/test:v1", "-"},
			wantErr: "absolute file paths are insecure",
		},
		{
			name:    "parent stdin name rejected",
			args:    []string{"--stdin-name", "../out.txt", "localhost:5000/test:v1", "-"},
			wantErr: "file paths outside the current directory are insecure",
		},
		{
			name:    "stdin name duplicates file name",
			args:    []string{"--stdin-name", "hi.txt", "localhost:5000/test:v1", "hi.txt", "-"},
			wantErr: `stdin name "hi.txt" duplicates the name of file "hi.txt"`,
		},
		{
			name:    "uncleaned stdin name duplicates file name",
			args:    []string{"--stdin-name", "./hi.txt", "localhost:5000/test:v1", "hi.txt", "-"},
			wantErr: `stdin name "hi.txt" duplicates the name of file "hi.txt"`,
		},
		{
			name:    "stdin name duplicates file name with media type",
			args:    []string{"--stdin-name", "sub/hi.txt", "localhost:5000/test:v1", "./sub/hi.txt:text/plain", "-"},
			wantErr: `stdin name "sub/hi.txt" duplicates the name of file "./sub/hi.txt:text/plain"`,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := runPushCmdWithStdin(t, strings.NewReader("data"), tt.args...)
			if err == nil {
				t.Fatalf("expected error containing %q, got nil", tt.wantErr)
			}
			if !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("error %q does not contain %q", err.Error(), tt.wantErr)
			}
		})
	}
}

func Test_pushCmd_stdin_invalidManifestMetadata(t *testing.T) {
	annoFile := filepath.Join(t.TempDir(), "annotations.json")
	if err := os.WriteFile(annoFile, []byte(`{"$manifest":{"org.opencontainers.image.created":"yesterday"}}`), 0600); err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		name    string
		args    []string
		wantErr string
	}{
		{"artifact type", []string{"--artifact-type", "not a type"}, "invalid artifactType format"},
		{"creation time", []string{"--annotation", ocispec.AnnotationCreated + "=yesterday"}, "invalid date and time format"},
		{"empty creation time", []string{"--annotation", ocispec.AnnotationCreated + "="}, "invalid date and time format"},
		{"creation time from file", []string{"--annotation-file", annoFile}, "invalid date and time format"},
	}
	for _, imageSpec := range []string{"v1.0", "v1.1"} {
		t.Run(imageSpec, func(t *testing.T) {
			for _, tt := range tests {
				t.Run(tt.name, func(t *testing.T) {
					layoutDir := filepath.Join(t.TempDir(), "layout")
					payload := "data"
					stdin := strings.NewReader(payload)
					args := append([]string{"--oci-layout", "--image-spec", imageSpec, "--stdin-name", "data.txt", layoutDir + ":v1", "-"}, tt.args...)
					err := runPushCmdWithStdin(t, stdin, args...)
					if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
						t.Fatalf("got error %v, want %q", err, tt.wantErr)
					}
					if stdin.Len() != len(payload) {
						t.Errorf("stdin has %d bytes remaining, want %d", stdin.Len(), len(payload))
					}
					if _, err := os.Stat(layoutDir); !stderrors.Is(err, os.ErrNotExist) {
						t.Errorf("os.Stat(%q) error = %v, want the layout not to be created", layoutDir, err)
					}
				})
			}
		})
	}
}

func Test_pushCmd_stdin_aliasedAnnotationTitle(t *testing.T) {
	annoFile := filepath.Join(t.TempDir(), "annotations.json")
	if err := os.WriteFile(annoFile, []byte(`{"other.txt":{"org.opencontainers.image.title":"./dup.txt"}}`), 0600); err != nil {
		t.Fatal(err)
	}
	err := runPushCmdWithStdin(t, strings.NewReader("data"),
		"--stdin-name", "dup.txt", "--annotation-file", annoFile,
		"localhost:5000/test:v1", "other.txt", "-")
	if err == nil || !strings.Contains(err.Error(), `stdin name "dup.txt" duplicates the name of file "other.txt"`) {
		t.Fatalf("got error %v, want duplicate stdin name error", err)
	}
}

func Test_pushCmd_stdin_duplicateAnnotationTitle(t *testing.T) {
	tempDir := t.TempDir()
	annoFile := filepath.Join(tempDir, "annotations.json")
	if err := os.WriteFile(annoFile, []byte(`{"other.txt":{"org.opencontainers.image.title":"dup.txt"}}`), 0600); err != nil {
		t.Fatal(err)
	}

	err := runPushCmdWithStdin(t, strings.NewReader("data"),
		"--stdin-name", "dup.txt",
		"--annotation-file", annoFile,
		"localhost:5000/test:v1", "other.txt", "-",
	)
	if err == nil || !strings.Contains(err.Error(), `stdin name "dup.txt" duplicates the name of file "other.txt"`) {
		t.Fatalf("got error %v, want duplicate stdin name error", err)
	}
}

type nonUnsafeTarget struct {
	oras.GraphTarget
}

func Test_doPushCommand_stdin_unsupportedTarget(t *testing.T) {
	store, err := file.New("")
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	memoryStore := memory.New()
	union := contentutil.MultiReadOnlyTarget(memoryStore, store)
	recorder := &displaytest.CallRecorder{}

	opts := &pushOptions{}
	opts.FileRefs = []string{"-"}
	opts.stdinName = "data.bin"
	opts.stdin = strings.NewReader("hello")
	opts.PackVersion = oras.PackManifestVersion1_1
	opts.artifactType = "application/example"

	err = doPushCommand(
		context.Background(),
		opts,
		oras.PackManifestOptions{},
		store,
		memoryStore,
		union,
		&displaytest.RecordingPushStatusHandler{Recorder: recorder},
		&displaytest.RecordingPushMetadataHandler{Recorder: recorder},
		func() (oras.GraphTarget, error) {
			return nonUnsafeTarget{GraphTarget: memory.New()}, nil
		},
	)
	if err == nil || !strings.Contains(err.Error(), "temporary file") {
		t.Fatalf("got error %v, want unsupported destination error with temporary file recommendation", err)
	}
}

func Test_doPushCommand_stdin_sizeExceedsLimit(t *testing.T) {
	store, err := file.New("")
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	memoryStore := memory.New()
	union := contentutil.MultiReadOnlyTarget(memoryStore, store)
	recorder := &displaytest.CallRecorder{}

	dst := memory.New()
	dst.MaxUnsafePushBytes = 4

	opts := &pushOptions{}
	opts.FileRefs = []string{"-"}
	opts.stdinName = "big.bin"
	opts.stdin = strings.NewReader("12345")
	opts.PackVersion = oras.PackManifestVersion1_1
	opts.artifactType = "application/example"

	err = doPushCommand(
		context.Background(),
		opts,
		oras.PackManifestOptions{},
		store,
		memoryStore,
		union,
		&displaytest.RecordingPushStatusHandler{Recorder: recorder},
		&displaytest.RecordingPushMetadataHandler{Recorder: recorder},
		func() (oras.GraphTarget, error) {
			return dst, nil
		},
	)
	if !stderrors.Is(err, errdef.ErrSizeExceedsLimit) {
		t.Fatalf("got error %v, want ErrSizeExceedsLimit", err)
	}
}

func Test_doPushCommand_stdin_nilReader(t *testing.T) {
	store, err := file.New("")
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	memoryStore := memory.New()
	union := contentutil.MultiReadOnlyTarget(memoryStore, store)
	recorder := &displaytest.CallRecorder{}

	opts := &pushOptions{}
	opts.FileRefs = []string{"-"}
	opts.stdinName = "data.bin"
	opts.PackVersion = oras.PackManifestVersion1_1
	opts.artifactType = "application/example"

	err = doPushCommand(
		context.Background(),
		opts,
		oras.PackManifestOptions{},
		store,
		memoryStore,
		union,
		&displaytest.RecordingPushStatusHandler{Recorder: recorder},
		&displaytest.RecordingPushMetadataHandler{Recorder: recorder},
		func() (oras.GraphTarget, error) {
			return memory.New(), nil
		},
	)
	if err == nil || !strings.Contains(err.Error(), "stdin reader is nil") {
		t.Fatalf("got error %v, want nil stdin reader error", err)
	}
}

func Test_doPushCommand_stdin_direct(t *testing.T) {
	store, err := file.New("")
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	memoryStore := memory.New()
	union := contentutil.MultiReadOnlyTarget(memoryStore, store)
	recorder := &displaytest.CallRecorder{}
	dst := memory.New()
	payload := "direct stdin payload"

	opts := &pushOptions{}
	opts.Reference = "v1"
	opts.FileRefs = []string{"-"}
	opts.stdinName = "stream.txt"
	opts.stdinMediaType = "text/plain"
	opts.stdin = strings.NewReader(payload)
	opts.PackVersion = oras.PackManifestVersion1_1
	opts.artifactType = "application/example"

	err = doPushCommand(
		context.Background(),
		opts,
		oras.PackManifestOptions{},
		store,
		memoryStore,
		union,
		&displaytest.RecordingPushStatusHandler{Recorder: recorder},
		&displaytest.RecordingPushMetadataHandler{Recorder: recorder},
		func() (oras.GraphTarget, error) {
			return dst, nil
		},
	)
	if err != nil {
		t.Fatalf("doPushCommand() error = %v", err)
	}

	rootDesc, err := dst.Resolve(context.Background(), "v1")
	if err != nil {
		t.Fatalf("dst.Resolve() error = %v", err)
	}
	rc, err := dst.Fetch(context.Background(), rootDesc)
	if err != nil {
		t.Fatalf("dst.Fetch() error = %v", err)
	}
	defer rc.Close()

	var manifest ocispec.Manifest
	if err := json.NewDecoder(rc).Decode(&manifest); err != nil {
		t.Fatalf("json.Decode() error = %v", err)
	}
	if len(manifest.Layers) != 1 {
		t.Fatalf("len(layers) = %d, want 1", len(manifest.Layers))
	}
	layer := manifest.Layers[0]
	if layer.Digest != digest.FromString(payload) {
		t.Errorf("layer digest = %s, want %s", layer.Digest, digest.FromString(payload))
	}
	if layer.MediaType != "text/plain" {
		t.Errorf("layer mediaType = %q, want %q", layer.MediaType, "text/plain")
	}
	if layer.Annotations[ocispec.AnnotationTitle] != "stream.txt" {
		t.Errorf("layer title = %q, want %q", layer.Annotations[ocispec.AnnotationTitle], "stream.txt")
	}
}

func Test_pushCmd_stdin_readError(t *testing.T) {
	layoutDir := filepath.Join(t.TempDir(), "layout")
	wantErr := stderrors.New("stdin read failed")

	err := runPushCmdWithStdin(t,
		iotest.ErrReader(wantErr),
		"--oci-layout",
		"--stdin-name", "broken.bin",
		layoutDir+":v1",
		"-",
	)
	if !stderrors.Is(err, wantErr) {
		t.Fatalf("got error %v, want wrapped %v", err, wantErr)
	}
}

func Test_pushCmd_stdin_force(t *testing.T) {
	layoutDir := filepath.Join(t.TempDir(), "layout")
	content := "forced stdin payload"

	if err := runPushCmdWithStdin(t, strings.NewReader(content),
		"--oci-layout",
		"--force",
		"--stdin-name", "forced.txt",
		layoutDir+":v1",
		"-",
	); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	store, err := oci.New(layoutDir)
	if err != nil {
		t.Fatalf("failed to open layout: %v", err)
	}
	desc, err := store.Resolve(context.Background(), "v1")
	if err != nil {
		t.Fatalf("failed to resolve tag: %v", err)
	}
	rc, err := store.Fetch(context.Background(), desc)
	if err != nil {
		t.Fatalf("failed to fetch manifest: %v", err)
	}
	defer rc.Close()
	var manifest ocispec.Manifest
	if err := json.NewDecoder(rc).Decode(&manifest); err != nil {
		t.Fatalf("failed to decode manifest: %v", err)
	}
	if len(manifest.Layers) != 1 || manifest.Layers[0].Digest != digest.FromString(content) {
		t.Fatalf("unexpected layers: %+v", manifest.Layers)
	}
}

func Test_doPushCommand_stdin_tty_liveProgress(t *testing.T) {
	for _, force := range []bool{false, true} {
		name := "without force"
		if force {
			name = "with force"
		}
		t.Run(name, func(t *testing.T) {
			reader, device, err := testutils.NewPipe()
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = device.Close() }()

			var mu sync.Mutex
			var output bytes.Buffer
			drainDone := make(chan struct{})
			go func() {
				defer close(drainDone)
				buf := make([]byte, 4096)
				for {
					n, err := reader.Read(buf)
					if n > 0 {
						mu.Lock()
						_, _ = output.Write(buf[:n])
						mu.Unlock()
					}
					if err != nil {
						return
					}
				}
			}()

			store, err := file.New("")
			if err != nil {
				t.Fatal(err)
			}
			defer store.Close()

			memoryStore := memory.New()
			union := contentutil.MultiReadOnlyTarget(memoryStore, store)
			dst := memory.New()

			pr, pw := io.Pipe()
			chunk := bytes.Repeat([]byte("a"), 1024)
			tail := bytes.Repeat([]byte("b"), 1024)
			var fullPayload bytes.Buffer

			opts := &pushOptions{}
			opts.FileRefs = []string{"-"}
			opts.Reference = "v1"
			opts.force = force
			opts.stdinName = "live.bin"
			opts.stdin = pr
			opts.PackVersion = oras.PackManifestVersion1_1
			opts.artifactType = "application/example"
			opts.Concurrency.Concurrency = 1

			recorder := &displaytest.CallRecorder{}
			errCh := make(chan error, 1)
			go func() {
				defer func() { _ = pr.Close() }()
				errCh <- doPushCommand(
					context.Background(),
					opts,
					oras.PackManifestOptions{},
					store,
					memoryStore,
					union,
					status.NewTTYPushHandler(console.NewFileTerminal(device), union),
					&displaytest.RecordingPushMetadataHandler{Recorder: recorder},
					func() (oras.GraphTarget, error) {
						return dst, nil
					},
				)
			}()

			const maxChunks = 256
			deadline := time.Now().Add(5 * time.Second)
			for i := 0; ; i++ {
				if i < maxChunks {
					if _, err := pw.Write(chunk); err != nil {
						t.Fatal(err)
					}
					fullPayload.Write(chunk)
				}
				time.Sleep(25 * time.Millisecond)

				mu.Lock()
				snap := output.String()
				mu.Unlock()
				if strings.Contains(snap, status.PushPromptUploading) &&
					strings.Contains(snap, "live.bin") &&
					strings.Contains(snap, " KB ") {
					if strings.Contains(snap, status.PushPromptUploaded) {
						_ = pw.Close()
						t.Fatalf("unexpected %q status before stdin closed; output:\n%s", status.PushPromptUploaded, snap)
					}
					break
				}
				if time.Now().After(deadline) {
					_ = pw.Close()
					t.Fatalf("timed out waiting for live stdin progress; output so far:\n%s", snap)
				}
			}

			if _, err := pw.Write(tail); err != nil {
				t.Fatal(err)
			}
			fullPayload.Write(tail)
			if err := pw.Close(); err != nil {
				t.Fatal(err)
			}

			wantDigest := digest.FromBytes(fullPayload.Bytes())
			if err := <-errCh; err != nil {
				t.Fatalf("doPushCommand() error = %v", err)
			}
			_ = device.Close()
			<-drainDone

			mu.Lock()
			finalOut := output.String()
			mu.Unlock()
			if err := testutils.OrderedMatch(
				finalOut,
				status.PushPromptUploading, "live.bin", " KB ",
				status.PushPromptUploaded, "live.bin", "100.00%", wantDigest.String(),
			); err != nil {
				t.Fatalf("TTY output mismatch: %v\noutput:\n%s", err, finalOut)
			}
		})
	}
}

func Test_doPushCommand_stdin_tty_alreadyExists(t *testing.T) {
	reader, device, err := testutils.NewPipe()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = device.Close() }()

	store, err := file.New("")
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	memoryStore := memory.New()
	union := contentutil.MultiReadOnlyTarget(memoryStore, store)
	dst := memory.New()

	payload := "already existing stdin content"
	existingDesc := ocispec.Descriptor{
		MediaType: ocispec.MediaTypeImageLayer,
		Digest:    digest.FromString(payload),
		Size:      int64(len(payload)),
	}
	if err := dst.Push(context.Background(), existingDesc, strings.NewReader(payload)); err != nil {
		t.Fatal(err)
	}

	opts := &pushOptions{}
	opts.FileRefs = []string{"-"}
	opts.Reference = "v1"
	opts.stdinName = "dup.bin"
	opts.stdin = strings.NewReader(payload)
	opts.PackVersion = oras.PackManifestVersion1_1
	opts.artifactType = "application/example"
	opts.Concurrency.Concurrency = 1

	recorder := &displaytest.CallRecorder{}
	err = doPushCommand(
		context.Background(),
		opts,
		oras.PackManifestOptions{},
		store,
		memoryStore,
		union,
		status.NewTTYPushHandler(console.NewFileTerminal(device), union),
		&displaytest.RecordingPushMetadataHandler{Recorder: recorder},
		func() (oras.GraphTarget, error) {
			return dst, nil
		},
	)
	if err != nil {
		t.Fatalf("doPushCommand() error = %v", err)
	}

	var buf bytes.Buffer
	done := make(chan struct{})
	go func() {
		defer close(done)
		_, _ = io.Copy(&buf, reader)
	}()
	_ = device.Close()
	<-done

	out := buf.String()
	if err := testutils.OrderedMatch(out, status.PushPromptExists, "dup.bin", "100.00%", existingDesc.Digest.String()); err != nil {
		t.Fatalf("TTY output mismatch: %v\noutput:\n%s", err, out)
	}
	if strings.Contains(out, status.PushPromptSkipped) {
		t.Fatalf("unexpected %q in TTY output:\n%s", status.PushPromptSkipped, out)
	}
}

func Test_runPush_stdin_manifestMediaTypes(t *testing.T) {
	emptyConfig := `"config":{"mediaType":"application/vnd.oci.empty.v1+json","digest":"sha256:44136fa355b3678a1146ad16f7e8649e94fb4fc21fe77e8310c060f61caaff8a","size":2}`
	tests := []struct {
		name      string
		stdinName string
		mediaType string
		payload   string
	}{
		{
			name:      "OCI image manifest",
			stdinName: "m.json",
			mediaType: ocispec.MediaTypeImageManifest,
			payload:   `{"schemaVersion":2,"mediaType":"application/vnd.oci.image.manifest.v1+json",` + emptyConfig + `,"layers":[]}`,
		},
		{
			name:      "OCI image index",
			stdinName: "index.json",
			mediaType: ocispec.MediaTypeImageIndex,
			payload:   `{"schemaVersion":2,"mediaType":"application/vnd.oci.image.index.v1+json","manifests":[]}`,
		},
		{
			name:      "Docker manifest",
			stdinName: "docker-manifest.json",
			mediaType: docker.MediaTypeManifest,
			payload:   `{"schemaVersion":2,"mediaType":"application/vnd.docker.distribution.manifest.v2+json","config":{"mediaType":"application/vnd.docker.container.image.v1+json","digest":"sha256:44136fa355b3678a1146ad16f7e8649e94fb4fc21fe77e8310c060f61caaff8a","size":2},"layers":[]}`,
		},
		{
			name:      "Docker manifest list",
			stdinName: "docker-list.json",
			mediaType: docker.MediaTypeManifestList,
			payload:   `{"schemaVersion":2,"mediaType":"application/vnd.docker.distribution.manifest.list.v2+json","manifests":[]}`,
		},
		{
			name:      "OCI artifact manifest",
			stdinName: "artifact.json",
			mediaType: graph.MediaTypeArtifactManifest,
			payload:   `{"mediaType":"application/vnd.oci.artifact.manifest.v1+json","artifactType":"application/example"}`,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tmp := t.TempDir()
			layoutDir := filepath.Join(tmp, "layout")
			var baseArgs []string
			if tt.mediaType == docker.MediaTypeManifest {
				cfgPath := filepath.Join(tmp, "config.json")
				if err := os.WriteFile(cfgPath, []byte("{}"), 0600); err != nil {
					t.Fatal(err)
				}
				baseArgs = []string{"--disable-path-validation", "--config", cfgPath + ":application/vnd.docker.container.image.v1+json"}
			}
			short := digest.FromString(tt.payload).Encoded()[:12]
			suffix := " " + short + " " + tt.stdinName + "\n"
			uploadedLine := status.PushPromptUploaded + suffix
			existsLine := status.PushPromptExists + suffix

			pushOnce := func(tag string, extraArgs ...string) string {
				t.Helper()
				cmd := pushCmd()
				var statusOut strings.Builder
				args := append([]string{
					"--oci-layout",
					"--no-tty",
					"--annotation", "test.tag=" + tag,
					"--stdin-name", tt.stdinName,
					"--stdin-media-type", tt.mediaType,
				}, baseArgs...)
				args = append(args, extraArgs...)
				args = append(args, layoutDir+":"+tag, "-")
				cmd.SetArgs(args)
				cmd.SetIn(strings.NewReader(tt.payload))
				cmd.SetOut(io.Discard)
				cmd.SetErr(&statusOut)
				cmd.SetContext(context.Background())
				if err := cmd.Execute(); err != nil {
					t.Fatalf("push %s %v failed: %v", tag, extraArgs, err)
				}
				return statusOut.String()
			}

			if got := pushOnce("v1"); strings.Count(got, uploadedLine) != 1 || strings.Contains(got, existsLine) {
				t.Errorf("first push status = %q, want one %q and no %q", got, uploadedLine, existsLine)
			}

			m1 := fetchOCIManifest(t, layoutDir, "v1")
			if len(m1.Layers) != 1 {
				t.Fatalf("len(layers) = %d, want 1", len(m1.Layers))
			}
			layer := m1.Layers[0]
			if layer.MediaType != tt.mediaType {
				t.Errorf("layer mediaType = %q, want %q", layer.MediaType, tt.mediaType)
			}
			if layer.Annotations[ocispec.AnnotationTitle] != tt.stdinName {
				t.Errorf("layer title = %q, want %q", layer.Annotations[ocispec.AnnotationTitle], tt.stdinName)
			}
			if layer.Digest != digest.FromString(tt.payload) {
				t.Errorf("layer digest = %s, want %s", layer.Digest, digest.FromString(tt.payload))
			}
			if layer.Size != int64(len(tt.payload)) {
				t.Errorf("layer size = %d, want %d", layer.Size, len(tt.payload))
			}

			layout, err := oci.New(layoutDir)
			if err != nil {
				t.Fatalf("failed to open layout: %v", err)
			}
			rc, err := layout.Fetch(context.Background(), layer)
			if err != nil {
				t.Fatalf("failed to fetch uploaded manifest layer: %v", err)
			}
			gotBytes, err := io.ReadAll(rc)
			_ = rc.Close()
			if err != nil {
				t.Fatal(err)
			}
			if string(gotBytes) != tt.payload {
				t.Fatalf("stored content = %q, want %q", gotBytes, tt.payload)
			}

			if got := pushOnce("v2"); strings.Count(got, existsLine) != 1 || strings.Contains(got, uploadedLine) {
				t.Errorf("second push status = %q, want one %q and no %q", got, existsLine, uploadedLine)
			}
			if got := pushOnce("v2", "--force"); strings.Count(got, existsLine) != 1 || strings.Contains(got, uploadedLine) {
				t.Errorf("--force push status = %q, want one %q and no %q", got, existsLine, uploadedLine)
			}
		})
	}
}

func Test_runPush_stdin_manifestWithLayer(t *testing.T) {
	ctx := context.Background()
	layerContent := []byte("manifest layer payload")
	layerDesc := content.NewDescriptorFromBytes(ocispec.MediaTypeImageLayer, layerContent)
	emptyConfig := `"config":{"mediaType":"application/vnd.oci.empty.v1+json","digest":"sha256:44136fa355b3678a1146ad16f7e8649e94fb4fc21fe77e8310c060f61caaff8a","size":2}`
	manifestJSON := fmt.Sprintf(
		`{"schemaVersion":2,"mediaType":"application/vnd.oci.image.manifest.v1+json",%s,"layers":[{"mediaType":%q,"digest":%q,"size":%d}]}`,
		emptyConfig, layerDesc.MediaType, layerDesc.Digest, layerDesc.Size,
	)
	manifestDesc := content.NewDescriptorFromBytes(ocispec.MediaTypeImageManifest, []byte(manifestJSON))

	t.Run("missing layer fails", func(t *testing.T) {
		layoutDir := filepath.Join(t.TempDir(), "layout")
		err := runPushCmdWithStdin(t, strings.NewReader(manifestJSON),
			"--oci-layout",
			"--stdin-name", "m.json",
			"--stdin-media-type", ocispec.MediaTypeImageManifest,
			layoutDir+":v1",
			"-",
		)
		if err == nil || !strings.Contains(err.Error(), "not found") {
			t.Fatalf("got error %v, want not found", err)
		}
		layout, err := oci.New(layoutDir)
		if err != nil {
			t.Fatalf("failed to open layout: %v", err)
		}
		exists, err := layout.Exists(ctx, manifestDesc)
		if err != nil {
			t.Fatalf("layout.Exists() error = %v", err)
		}
		if exists {
			t.Errorf("incomplete manifest %s was written to destination", manifestDesc.Digest)
		}
		if _, err := layout.Resolve(ctx, "v1"); !stderrors.Is(err, errdef.ErrNotFound) {
			t.Errorf("layout.Resolve(v1) error = %v, want ErrNotFound", err)
		}
	})

	t.Run("layer already at destination succeeds", func(t *testing.T) {
		layoutDir := filepath.Join(t.TempDir(), "layout")
		layout, err := oci.New(layoutDir)
		if err != nil {
			t.Fatal(err)
		}
		if err := layout.Push(ctx, layerDesc, bytes.NewReader(layerContent)); err != nil {
			t.Fatal(err)
		}
		err = runPushCmdWithStdin(t, strings.NewReader(manifestJSON),
			"--oci-layout",
			"--stdin-name", "m.json",
			"--stdin-media-type", ocispec.MediaTypeImageManifest,
			layoutDir+":v1",
			"-",
		)
		if err != nil {
			t.Fatalf("push failed: %v", err)
		}
		exists, err := layout.Exists(ctx, manifestDesc)
		if err != nil || !exists {
			t.Fatalf("layout.Exists(manifest) = %v, %v; want true, nil", exists, err)
		}
	})

	t.Run("layer from regular file succeeds", func(t *testing.T) {
		tmp := t.TempDir()
		layoutDir := filepath.Join(tmp, "layout")
		layerPath := filepath.Join(tmp, "layer.bin")
		if err := os.WriteFile(layerPath, layerContent, 0600); err != nil {
			t.Fatal(err)
		}
		err := runPushCmdWithStdin(t, strings.NewReader(manifestJSON),
			"--oci-layout",
			"--disable-path-validation",
			"--stdin-name", "m.json",
			"--stdin-media-type", ocispec.MediaTypeImageManifest,
			layoutDir+":v1",
			layerPath+":"+layerDesc.MediaType,
			"-",
		)
		if err != nil {
			t.Fatalf("push failed: %v", err)
		}
		layout, err := oci.New(layoutDir)
		if err != nil {
			t.Fatal(err)
		}
		for _, desc := range []ocispec.Descriptor{manifestDesc, layerDesc} {
			exists, err := layout.Exists(ctx, desc)
			if err != nil || !exists {
				t.Errorf("layout.Exists(%s) = %v, %v; want true, nil", desc.Digest, exists, err)
			}
		}
	})
}

func newStrictTestRegistry(t *testing.T) (*httptest.Server, map[string][]byte, map[string]int, func() []string) {
	t.Helper()
	var (
		mu           sync.Mutex
		sessions     int
		uploads      = map[string][]byte{}
		blobs        = map[string][]byte{}
		manifests    = map[string][]byte{}
		mediaTypes   = map[string]string{}
		tags         = map[string]string{}
		manifestPuts = map[string]int{}
		serverErrs   []string
	)
	recordErr := func(msg string) {
		serverErrs = append(serverErrs, msg)
	}
	writeDistErr := func(w http.ResponseWriter, code, msg, dgst string) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		_, _ = fmt.Fprintf(w, `{"errors":[{"code":%q,"message":%q,"detail":{"digest":%q}}]}`, code, msg, dgst)
	}
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		const (
			blobPrefix     = "/v2/test/blobs/"
			uploadPrefix   = "/v2/test/blobs/uploads/"
			manifestPrefix = "/v2/test/manifests/"
		)
		mu.Lock()
		defer mu.Unlock()
		switch {
		case r.Method == http.MethodHead && strings.HasPrefix(r.URL.Path, blobPrefix) && !strings.HasPrefix(r.URL.Path, uploadPrefix):
			dgst := strings.TrimPrefix(r.URL.Path, blobPrefix)
			data, ok := blobs[dgst]
			if !ok {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			w.Header().Set("Docker-Content-Digest", dgst)
			w.Header().Set("Content-Length", strconv.Itoa(len(data)))
			w.WriteHeader(http.StatusOK)
		case r.Method == http.MethodPost && r.URL.Path == uploadPrefix:
			if dgst := r.URL.Query().Get("digest"); dgst != "" {
				body, err := io.ReadAll(r.Body)
				if err != nil {
					if !stderrors.Is(err, io.ErrUnexpectedEOF) {
						recordErr("read monolithic POST body: " + err.Error())
					}
					w.WriteHeader(http.StatusInternalServerError)
					return
				}
				if got := digest.FromBytes(body).String(); got != dgst {
					recordErr(fmt.Sprintf("blob digest mismatch: got %s want %s", got, dgst))
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				blobs[dgst] = body
				w.Header().Set("Docker-Content-Digest", dgst)
				w.WriteHeader(http.StatusCreated)
				return
			}
			sessions++
			loc := uploadPrefix + strconv.Itoa(sessions)
			uploads[loc] = nil
			w.Header().Set("Location", loc)
			w.WriteHeader(http.StatusAccepted)
		case r.Method == http.MethodPatch && strings.HasPrefix(r.URL.Path, uploadPrefix):
			body, err := io.ReadAll(r.Body)
			if err != nil {
				if !stderrors.Is(err, io.ErrUnexpectedEOF) {
					recordErr("read PATCH body: " + err.Error())
				}
				w.WriteHeader(http.StatusInternalServerError)
				return
			}
			uploads[r.URL.Path] = append(uploads[r.URL.Path], body...)
			w.Header().Set("Location", r.URL.Path)
			w.Header().Set("Range", fmt.Sprintf("0-%d", len(uploads[r.URL.Path])-1))
			w.WriteHeader(http.StatusAccepted)
		case r.Method == http.MethodPut && strings.HasPrefix(r.URL.Path, uploadPrefix):
			body, err := io.ReadAll(r.Body)
			if err != nil {
				if !stderrors.Is(err, io.ErrUnexpectedEOF) {
					recordErr("read PUT blob body: " + err.Error())
				}
				w.WriteHeader(http.StatusInternalServerError)
				return
			}
			data := append(uploads[r.URL.Path], body...)
			delete(uploads, r.URL.Path)
			dgst := r.URL.Query().Get("digest")
			if got := digest.FromBytes(data).String(); got != dgst {
				recordErr(fmt.Sprintf("blob digest mismatch: got %s want %s", got, dgst))
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			blobs[dgst] = data
			w.Header().Set("Docker-Content-Digest", dgst)
			w.WriteHeader(http.StatusCreated)
		case r.Method == http.MethodHead && strings.HasPrefix(r.URL.Path, manifestPrefix):
			ref := strings.TrimPrefix(r.URL.Path, manifestPrefix)
			dgst := ref
			if resolved, ok := tags[ref]; ok {
				dgst = resolved
			}
			body, ok := manifests[dgst]
			if !ok {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			w.Header().Set("Docker-Content-Digest", dgst)
			w.Header().Set("Content-Type", mediaTypes[dgst])
			w.Header().Set("Content-Length", strconv.Itoa(len(body)))
			w.WriteHeader(http.StatusOK)
		case r.Method == http.MethodPut && strings.HasPrefix(r.URL.Path, manifestPrefix):
			ref := strings.TrimPrefix(r.URL.Path, manifestPrefix)
			body, err := io.ReadAll(r.Body)
			if err != nil {
				if !stderrors.Is(err, io.ErrUnexpectedEOF) {
					recordErr("read PUT manifest body: " + err.Error())
				}
				w.WriteHeader(http.StatusInternalServerError)
				return
			}
			dgst := digest.FromBytes(body).String()
			manifestPuts[dgst]++
			var m ocispec.Manifest
			if err := json.Unmarshal(body, &m); err != nil {
				recordErr("unmarshal manifest: " + err.Error())
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			if m.Config.Digest != "" {
				if _, ok := blobs[m.Config.Digest.String()]; !ok {
					writeDistErr(w, "MANIFEST_BLOB_UNKNOWN", "blob unknown to registry", m.Config.Digest.String())
					return
				}
			}
			for _, layer := range m.Layers {
				if contentutil.IsManifestMediaType(layer.MediaType) {
					if _, ok := manifests[layer.Digest.String()]; !ok {
						writeDistErr(w, "MANIFEST_UNKNOWN", "manifest unknown", layer.Digest.String())
						return
					}
					continue
				}
				if _, ok := blobs[layer.Digest.String()]; !ok {
					writeDistErr(w, "MANIFEST_BLOB_UNKNOWN", "blob unknown to registry", layer.Digest.String())
					return
				}
			}
			manifests[dgst] = body
			mediaTypes[dgst] = r.Header.Get("Content-Type")
			if !strings.HasPrefix(ref, "sha256:") {
				tags[ref] = dgst
			}
			w.Header().Set("Docker-Content-Digest", dgst)
			w.WriteHeader(http.StatusCreated)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(ts.Close)
	getErrs := func() []string {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(serverErrs)
	}
	return ts, blobs, manifestPuts, getErrs
}

func Test_runPush_stdin_manifest_registry(t *testing.T) {
	emptyConfig := `"config":{"mediaType":"application/vnd.oci.empty.v1+json","digest":"sha256:44136fa355b3678a1146ad16f7e8649e94fb4fc21fe77e8310c060f61caaff8a","size":2}`
	layerContent := []byte("registry manifest layer payload")
	layerDesc := content.NewDescriptorFromBytes(ocispec.MediaTypeImageLayer, layerContent)
	emptyManifest := `{"schemaVersion":2,"mediaType":"application/vnd.oci.image.manifest.v1+json",` + emptyConfig + `,"layers":[]}`
	layerManifest := fmt.Sprintf(
		`{"schemaVersion":2,"mediaType":"application/vnd.oci.image.manifest.v1+json",%s,"layers":[{"mediaType":%q,"digest":%q,"size":%d}]}`,
		emptyConfig, layerDesc.MediaType, layerDesc.Digest, layerDesc.Size,
	)

	pushToRegistry := func(t *testing.T, ts *httptest.Server, payload string, extraArgs ...string) (string, error) {
		t.Helper()
		cmd := pushCmd()
		var statusOut strings.Builder
		args := append([]string{
			"--plain-http",
			"--no-tty",
			"--stdin-name", "m.json",
			"--stdin-media-type", ocispec.MediaTypeImageManifest,
			strings.TrimPrefix(ts.URL, "http://") + "/test:v1",
		}, extraArgs...)
		args = append(args, "-")
		cmd.SetArgs(args)
		cmd.SetIn(strings.NewReader(payload))
		cmd.SetOut(io.Discard)
		cmd.SetErr(&statusOut)
		cmd.SetContext(context.Background())
		err := cmd.Execute()
		return statusOut.String(), err
	}

	t.Run("empty config manifest succeeds and re-push reports Exists", func(t *testing.T) {
		ts, _, manifestPuts, getErrs := newStrictTestRegistry(t)
		mDigest := digest.FromString(emptyManifest)
		suffix := " " + mDigest.Encoded()[:12] + " m.json\n"
		uploadedLine := status.PushPromptUploaded + suffix
		existsLine := status.PushPromptExists + suffix

		got, err := pushToRegistry(t, ts, emptyManifest, "--annotation", "test.tag=v1")
		if err != nil {
			t.Fatalf("first push failed: %v", err)
		}
		if strings.Count(got, uploadedLine) != 1 || strings.Contains(got, existsLine) {
			t.Errorf("first push status = %q, want one %q and no %q", got, uploadedLine, existsLine)
		}
		if puts := manifestPuts[mDigest.String()]; puts != 1 {
			t.Errorf("manifest PUT count = %d, want 1", puts)
		}

		got, err = pushToRegistry(t, ts, emptyManifest, "--annotation", "test.tag=v2")
		if err != nil {
			t.Fatalf("second push failed: %v", err)
		}
		if strings.Count(got, existsLine) != 1 || strings.Contains(got, uploadedLine) {
			t.Errorf("second push status = %q, want one %q and no %q", got, existsLine, uploadedLine)
		}
		if puts := manifestPuts[mDigest.String()]; puts != 1 {
			t.Errorf("manifest PUT count after re-push = %d, want 1", puts)
		}

		got, err = pushToRegistry(t, ts, emptyManifest, "--annotation", "test.tag=v2", "--force")
		if err != nil {
			t.Fatalf("--force push failed: %v", err)
		}
		if strings.Count(got, existsLine) != 1 || strings.Contains(got, uploadedLine) {
			t.Errorf("--force push status = %q, want one %q and no %q", got, existsLine, uploadedLine)
		}
		if puts := manifestPuts[mDigest.String()]; puts != 1 {
			t.Errorf("manifest PUT count after --force = %d, want 1", puts)
		}
		if errs := getErrs(); len(errs) != 0 {
			t.Fatalf("registry errors: %v", errs)
		}
	})

	t.Run("missing layer fails before manifest PUT", func(t *testing.T) {
		ts, _, manifestPuts, getErrs := newStrictTestRegistry(t)
		mDigest := digest.FromString(layerManifest)
		_, err := pushToRegistry(t, ts, layerManifest)
		if err == nil || !strings.Contains(err.Error(), "not found") {
			t.Fatalf("got error %v, want not found", err)
		}
		if puts := manifestPuts[mDigest.String()]; puts != 0 {
			t.Errorf("manifest PUT count = %d, want 0", puts)
		}
		if errs := getErrs(); len(errs) != 0 {
			t.Fatalf("registry errors: %v", errs)
		}
	})

	t.Run("layer already in registry succeeds", func(t *testing.T) {
		ts, blobs, manifestPuts, getErrs := newStrictTestRegistry(t)
		blobs[layerDesc.Digest.String()] = layerContent
		mDigest := digest.FromString(layerManifest)
		if _, err := pushToRegistry(t, ts, layerManifest); err != nil {
			t.Fatalf("push failed: %v", err)
		}
		if puts := manifestPuts[mDigest.String()]; puts != 1 {
			t.Errorf("manifest PUT count = %d, want 1", puts)
		}
		if errs := getErrs(); len(errs) != 0 {
			t.Fatalf("registry errors: %v", errs)
		}
	})

	t.Run("layer from regular file succeeds", func(t *testing.T) {
		ts, _, manifestPuts, getErrs := newStrictTestRegistry(t)
		layerPath := filepath.Join(t.TempDir(), "layer.bin")
		if err := os.WriteFile(layerPath, layerContent, 0600); err != nil {
			t.Fatal(err)
		}
		mDigest := digest.FromString(layerManifest)
		if _, err := pushToRegistry(t, ts, layerManifest, "--disable-path-validation", layerPath+":"+layerDesc.MediaType); err != nil {
			t.Fatalf("push failed: %v", err)
		}
		if puts := manifestPuts[mDigest.String()]; puts != 1 {
			t.Errorf("manifest PUT count = %d, want 1", puts)
		}
		if errs := getErrs(); len(errs) != 0 {
			t.Fatalf("registry errors: %v", errs)
		}
	})
}

func Test_doPushCommand_stdin_manifest_tty(t *testing.T) {
	emptyConfigBytes := []byte("{}")
	emptyConfigDesc := content.NewDescriptorFromBytes(ocispec.MediaTypeEmptyJSON, emptyConfigBytes)
	payload := fmt.Sprintf(
		`{"schemaVersion":2,"mediaType":"application/vnd.oci.image.manifest.v1+json","config":{"mediaType":%q,"digest":%q,"size":%d},"layers":[]}`,
		emptyConfigDesc.MediaType, emptyConfigDesc.Digest, emptyConfigDesc.Size,
	)
	mDesc := content.NewDescriptorFromBytes(ocispec.MediaTypeImageManifest, []byte(payload))

	tests := []struct {
		name       string
		prepush    bool
		force      bool
		wantPrompt string
		avoid      string
	}{
		{name: "new", prepush: false, force: false, wantPrompt: status.PushPromptUploaded, avoid: status.PushPromptSkipped},
		{name: "already exists", prepush: true, force: false, wantPrompt: status.PushPromptExists, avoid: status.PushPromptUploaded},
		{name: "already exists with force", prepush: true, force: true, wantPrompt: status.PushPromptExists, avoid: status.PushPromptUploaded},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			reader, device, err := testutils.NewPipe()
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = device.Close() }()

			store, err := file.New("")
			if err != nil {
				t.Fatal(err)
			}
			defer store.Close()

			memoryStore := memory.New()
			union := contentutil.MultiReadOnlyTarget(memoryStore, store)
			dst := memory.New()
			if tt.prepush {
				if err := dst.Push(context.Background(), emptyConfigDesc, bytes.NewReader(emptyConfigBytes)); err != nil {
					t.Fatal(err)
				}
				if err := dst.Push(context.Background(), mDesc, strings.NewReader(payload)); err != nil {
					t.Fatal(err)
				}
			}

			opts := &pushOptions{}
			opts.FileRefs = []string{"-"}
			opts.Reference = "v1"
			opts.stdinName = "m.json"
			opts.stdinMediaType = ocispec.MediaTypeImageManifest
			opts.stdin = strings.NewReader(payload)
			opts.force = tt.force
			opts.PackVersion = oras.PackManifestVersion1_1
			opts.artifactType = "application/example"
			opts.Concurrency.Concurrency = 1

			recorder := &displaytest.CallRecorder{}
			err = doPushCommand(
				context.Background(),
				opts,
				oras.PackManifestOptions{},
				store,
				memoryStore,
				union,
				status.NewTTYPushHandler(console.NewFileTerminal(device), union),
				&displaytest.RecordingPushMetadataHandler{Recorder: recorder},
				func() (oras.GraphTarget, error) {
					return dst, nil
				},
			)
			if err != nil {
				t.Fatalf("doPushCommand() error = %v", err)
			}

			var buf bytes.Buffer
			done := make(chan struct{})
			go func() {
				defer close(done)
				_, _ = io.Copy(&buf, reader)
			}()
			_ = device.Close()
			<-done

			out := buf.String()
			if err := testutils.OrderedMatch(out, tt.wantPrompt, "m.json", "100.00%", mDesc.Digest.String()); err != nil {
				t.Fatalf("TTY output mismatch: %v\noutput:\n%s", err, out)
			}
			if tt.prepush && strings.Contains(out, status.PushPromptSkipped) {
				t.Fatalf("unexpected %q in TTY output:\n%s", status.PushPromptSkipped, out)
			}
			if tt.avoid == status.PushPromptUploaded {
				for _, line := range strings.Split(out, "\n") {
					if strings.Contains(line, "m.json") && strings.Contains(line, status.PushPromptUploaded) {
						t.Fatalf("unexpected %q for m.json in TTY output:\n%s", status.PushPromptUploaded, out)
					}
				}
			}
		})
	}
}

func Test_pushCmd_stdin_manifestValidation(t *testing.T) {
	t.Run("invalid JSON fails before creating layout", func(t *testing.T) {
		layoutDir := filepath.Join(t.TempDir(), "layout")
		err := runPushCmdWithStdin(t, strings.NewReader("not-json"),
			"--oci-layout",
			"--stdin-name", "m.json",
			"--stdin-media-type", ocispec.MediaTypeImageManifest,
			layoutDir+":v1",
			"-",
		)
		if err == nil || !strings.Contains(err.Error(), "failed to read manifest from stdin") {
			t.Fatalf("got error %v, want manifest read error", err)
		}
		if _, err := os.Stat(layoutDir); !stderrors.Is(err, os.ErrNotExist) {
			t.Errorf("os.Stat(%q) error = %v, want layout not to be created", layoutDir, err)
		}
	})

	t.Run("oversized manifest returns ErrSizeExceedsLimit", func(t *testing.T) {
		layoutDir := filepath.Join(t.TempDir(), "layout")
		oversized := strings.Repeat(" ", 4*1024*1024+1)
		err := runPushCmdWithStdin(t, strings.NewReader(oversized),
			"--oci-layout",
			"--stdin-name", "m.json",
			"--stdin-media-type", ocispec.MediaTypeImageManifest,
			layoutDir+":v1",
			"-",
		)
		if !stderrors.Is(err, errdef.ErrSizeExceedsLimit) {
			t.Fatalf("got error %v, want ErrSizeExceedsLimit", err)
		}
		var oerr *oraserrors.Error
		if !stderrors.As(err, &oerr) || !strings.Contains(oerr.Recommendation, "4 MiB") {
			t.Fatalf("got recommendation %v, want 4 MiB recommendation", err)
		}
		if _, err := os.Stat(layoutDir); !stderrors.Is(err, os.ErrNotExist) {
			t.Errorf("os.Stat(%q) error = %v, want layout not to be created", layoutDir, err)
		}
	})

	t.Run("nil stdin fails before opening target", func(t *testing.T) {
		store, err := file.New("")
		if err != nil {
			t.Fatal(err)
		}
		defer store.Close()
		memoryStore := memory.New()
		union := contentutil.MultiReadOnlyTarget(memoryStore, store)
		opts := &pushOptions{}
		opts.FileRefs = []string{"-"}
		opts.stdinName = "m.json"
		opts.stdinMediaType = ocispec.MediaTypeImageManifest
		opts.PackVersion = oras.PackManifestVersion1_1
		opts.artifactType = "application/example"
		targetCalled := false
		err = doPushCommand(
			context.Background(),
			opts,
			oras.PackManifestOptions{},
			store,
			memoryStore,
			union,
			status.NewTextPushHandler(output.NewPrinter(io.Discard, io.Discard), union),
			&displaytest.RecordingPushMetadataHandler{Recorder: &displaytest.CallRecorder{}},
			func() (oras.GraphTarget, error) {
				targetCalled = true
				return memory.New(), nil
			},
		)
		if err == nil || !strings.Contains(err.Error(), "stdin reader is nil") {
			t.Fatalf("got error %v, want stdin reader is nil", err)
		}
		if targetCalled {
			t.Error("newTarget should not be called when stdin is nil")
		}
	})

	t.Run("OnFileLoading error propagates", func(t *testing.T) {
		wantErr := stderrors.New("prepare failed")
		reader, writer := io.Pipe()
		defer writer.Close()
		if err := reader.CloseWithError(wantErr); err != nil {
			t.Fatal(err)
		}
		memoryStore := memory.New()
		expected := ocispec.Descriptor{
			MediaType:   ocispec.MediaTypeImageManifest,
			Size:        -1,
			Annotations: map[string]string{ocispec.AnnotationTitle: "m.json"},
		}
		printer := output.NewPrinter(writer, io.Discard)
		printer.Verbose = true
		_, err := stageManifestStdin(context.Background(), strings.NewReader("{}"), expected, memoryStore, status.NewTextPushHandler(printer, memoryStore))
		if !stderrors.Is(err, wantErr) {
			t.Fatalf("stageManifestStdin() error = %v, want %v", err, wantErr)
		}
	})
}

func Test_doPushCommand_stdin_force_tty_unsupportedTarget(t *testing.T) {
	_, device, err := testutils.NewPipe()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = device.Close() }()

	store, err := file.New("")
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	memoryStore := memory.New()
	union := contentutil.MultiReadOnlyTarget(memoryStore, store)
	recorder := &displaytest.CallRecorder{}

	opts := &pushOptions{}
	opts.FileRefs = []string{"-"}
	opts.force = true
	opts.stdinName = "data.bin"
	opts.stdin = strings.NewReader("hello")
	opts.PackVersion = oras.PackManifestVersion1_1
	opts.artifactType = "application/example"

	err = doPushCommand(
		context.Background(),
		opts,
		oras.PackManifestOptions{},
		store,
		memoryStore,
		union,
		status.NewTTYPushHandler(console.NewFileTerminal(device), union),
		&displaytest.RecordingPushMetadataHandler{Recorder: recorder},
		func() (oras.GraphTarget, error) {
			return nonUnsafeTarget{GraphTarget: memory.New()}, nil
		},
	)
	if err == nil || !strings.Contains(err.Error(), "destination does not support streamed uploads from stdin") {
		t.Fatalf("got error %v, want unsupported destination error", err)
	}
	if !strings.Contains(err.Error(), "temporary file") {
		t.Fatalf("got error %v, want temporary file recommendation", err)
	}
}

func Test_runPush_configTitle(t *testing.T) {
	tests := []struct {
		name        string
		args        []string
		annotations string
		layers      []string
		wantTitle   string
		wantConfig  string
		wantLayers  []string
		wantErr     string
	}{
		{
			name:        "config file with a title",
			args:        []string{"--config", "config.json"},
			annotations: `{"$config":{"org.opencontainers.image.title":"config.json"}}`,
			wantTitle:   "config.json",
			wantConfig:  `{"foo":"bar"}`,
		},
		{
			name:        "config file with a different title",
			args:        []string{"--config", "config.json"},
			annotations: `{"$config":{"org.opencontainers.image.title":"settings.json"}}`,
			wantTitle:   "settings.json",
			wantConfig:  `{"foo":"bar"}`,
		},
		{
			name:        "config file without a title",
			args:        []string{"--config", "config.json"},
			annotations: `{"$config":{"com.example.key":"value"}}`,
			wantTitle:   "",
			wantConfig:  `{"foo":"bar"}`,
		},
		{
			name:        "platform config with a title",
			args:        []string{"--artifact-platform", "linux/amd64"},
			annotations: `{"$config":{"org.opencontainers.image.title":"config.json"}}`,
			wantTitle:   "config.json",
			wantConfig:  `{"architecture":"amd64","os":"linux"}`,
		},
		{
			name:        "config file also pushed as a layer",
			args:        []string{"--config", "config.json"},
			annotations: `{"$config":{"org.opencontainers.image.title":"config.json"}}`,
			layers:      []string{"config.json", "hi.txt"},
			wantTitle:   "config.json",
			wantConfig:  `{"foo":"bar"}`,
			wantLayers:  []string{"config.json", "hi.txt"},
		},
		{
			name:        "config file also pushed as a layer by another path",
			args:        []string{"--config", "./config.json"},
			annotations: `{"$config":{"org.opencontainers.image.title":"config.json"}}`,
			layers:      []string{"config.json", "hi.txt"},
			wantTitle:   "config.json",
			wantConfig:  `{"foo":"bar"}`,
			wantLayers:  []string{"config.json", "hi.txt"},
		},
		{
			name:        "different file with the config title",
			args:        []string{"--config", "other/config.json"},
			annotations: `{"$config":{"org.opencontainers.image.title":"config.json"}}`,
			layers:      []string{"config.json"},
			wantErr:     `layer "config.json" has the same name as the "$config" title`,
		},
		{
			name:        "config title same as a layer name",
			args:        []string{"--config", "config.json"},
			annotations: `{"$config":{"org.opencontainers.image.title":"hi.txt"}}`,
			wantErr:     `layer "hi.txt" has the same name as the "$config" title`,
		},
		{
			name:        "generated config with a title",
			annotations: `{"$config":{"org.opencontainers.image.title":"config.json"}}`,
			wantTitle:   "config.json",
			wantConfig:  `{}`,
		},
		{
			name:        "generated config title inside a directory",
			annotations: `{"$config":{"org.opencontainers.image.title":"other/settings.json"}}`,
			layers:      []string{"other"},
			wantErr:     "other/settings.json: overlaps other: duplicate name",
		},
		{
			name:        "generated config title same as a layer name",
			annotations: `{"$config":{"org.opencontainers.image.title":"config.json"}}`,
			layers:      []string{"config.json"},
			wantErr:     `layer "config.json" has the same name as the "$config" title`,
		},
		{
			name:        "generated config title same as an annotated layer name",
			annotations: `{"$config":{"org.opencontainers.image.title":"config.json"},"hi.txt":{"org.opencontainers.image.title":"config.json"}}`,
			wantErr:     `layer "config.json" has the same name as the "$config" title`,
		},
		{
			name:        "generated config title aliases a layer name",
			annotations: `{"$config":{"org.opencontainers.image.title":"./config.json"}}`,
			layers:      []string{"config.json"},
			wantErr:     `layer "config.json" has the same name as the "$config" title`,
		},
		{
			name:        "annotated layer title aliases config title",
			annotations: `{"$config":{"org.opencontainers.image.title":"config.json"},"hi.txt":{"org.opencontainers.image.title":"x/../config.json"}}`,
			wantErr:     `layer "x/../config.json" has the same name as the "$config" title`,
		},
		{
			name:        "config title alias for same file",
			args:        []string{"--config", "config.json"},
			annotations: `{"$config":{"org.opencontainers.image.title":"./config.json"}}`,
			layers:      []string{"config.json", "hi.txt"},
			wantTitle:   "./config.json",
			wantConfig:  `{"foo":"bar"}`,
		},
		{
			name:        "distinct titles preserve annotations",
			annotations: `{"$config":{"org.opencontainers.image.title":"./settings.json"},"hi.txt":{"org.opencontainers.image.title":"./hello.txt"}}`,
			wantTitle:   "./settings.json",
			wantConfig:  `{}`,
			wantLayers:  []string{"./hello.txt"},
		},
		{
			name:        "platform config title same as a layer name",
			args:        []string{"--artifact-platform", "linux/amd64"},
			annotations: `{"$config":{"org.opencontainers.image.title":"hi.txt"}}`,
			wantErr:     `layer "hi.txt" has the same name as the "$config" title`,
		},
		{
			name:        "config file titled $config also pushed as a layer",
			args:        []string{"--config", "./$config"},
			annotations: `{"$config":{"org.opencontainers.image.title":"$config"}}`,
			layers:      []string{"./$config", "hi.txt"},
			wantTitle:   "$config",
			wantConfig:  `{"foo":"bar"}`,
			wantLayers:  []string{"$config", "hi.txt"},
		},
		{
			name:        "different file with literal $config title",
			args:        []string{"--config", "other/config.json"},
			annotations: `{"$config":{"org.opencontainers.image.title":"$config"}}`,
			layers:      []string{"./$config"},
			wantErr:     `layer "$config" has the same name as the "$config" title`,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctx := context.Background()
			tmpDir := t.TempDir()
			t.Chdir(tmpDir)
			if err := os.Mkdir("other", 0700); err != nil {
				t.Fatal(err)
			}
			for name, data := range map[string]string{
				"hi.txt":            "hello world",
				"config.json":       `{"foo":"bar"}`,
				"$config":           `{"foo":"bar"}`,
				"other/config.json": `{"other":true}`,
				"annotations.json":  tt.annotations,
			} {
				if err := os.WriteFile(name, []byte(data), 0600); err != nil {
					t.Fatal(err)
				}
			}
			layers := tt.layers
			if layers == nil {
				layers = []string{"hi.txt"}
			}
			wantLayers := tt.wantLayers
			if wantLayers == nil {
				wantLayers = layers
			}

			layoutDir := filepath.Join(tmpDir, "layout")
			cmd := pushCmd()
			args := append([]string{"--oci-layout", "--annotation-file", "annotations.json"}, tt.args...)
			args = append(args, layoutDir+":v1")
			cmd.SetArgs(append(args, layers...))
			cmd.SetContext(ctx)
			err := cmd.Execute()
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("Execute() error = %v, want error containing %q", err, tt.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("Execute() error = %v", err)
			}

			store, err := oci.New(layoutDir)
			if err != nil {
				t.Fatal(err)
			}
			_, manifestBytes, err := oras.FetchBytes(ctx, store, "v1", oras.DefaultFetchBytesOptions)
			if err != nil {
				t.Fatal(err)
			}
			var manifest ocispec.Manifest
			if err := json.Unmarshal(manifestBytes, &manifest); err != nil {
				t.Fatal(err)
			}
			if got := manifest.Config.Annotations[ocispec.AnnotationTitle]; got != tt.wantTitle {
				t.Errorf("config title = %q, want %q", got, tt.wantTitle)
			}
			configBytes, err := content.FetchAll(ctx, store, manifest.Config)
			if err != nil {
				t.Fatalf("failed to fetch config: %v", err)
			}
			if got := string(configBytes); got != tt.wantConfig {
				t.Errorf("config = %s, want %s", got, tt.wantConfig)
			}

			var gotLayers []string
			for _, layer := range manifest.Layers {
				gotLayers = append(gotLayers, layer.Annotations[ocispec.AnnotationTitle])
				if layer.MediaType != ocispec.MediaTypeImageLayer {
					t.Errorf("layer %q media type = %q, want %q", layer.Annotations[ocispec.AnnotationTitle], layer.MediaType, ocispec.MediaTypeImageLayer)
				}
				if _, err := content.FetchAll(ctx, store, layer); err != nil {
					t.Errorf("failed to fetch layer %q: %v", layer.Annotations[ocispec.AnnotationTitle], err)
				}
			}
			if !slices.Equal(gotLayers, wantLayers) {
				t.Errorf("layers = %v, want %v", gotLayers, wantLayers)
			}
		})
	}
}

func Test_pushCmd_ociLayoutPathExtraTagsJSONOutput(t *testing.T) {
	tempDir := t.TempDir()
	filePath := filepath.Join(tempDir, "hi.txt")
	if err := os.WriteFile(filePath, []byte("hello"), 0600); err != nil {
		t.Fatal(err)
	}
	layoutDir := filepath.Join(tempDir, "layout")
	repo := "localhost:5000/team/app"

	for _, recursive := range []bool{false, true} {
		t.Run(fmt.Sprintf("recursive=%v", recursive), func(t *testing.T) {
			args := []string{"--oci-layout-path", layoutDir, "--format", "json", "--disable-path-validation"}
			if recursive {
				args = append(args, "--recursive", repo+":r1,r2", newRecursiveTestDir(t))
			} else {
				args = append(args, repo+":v1,v2", filePath)
			}
			cmd := pushCmd()
			var out strings.Builder
			cmd.SetArgs(args)
			cmd.SetOut(&out)
			cmd.SetErr(&strings.Builder{})
			cmd.SetContext(context.Background())
			if err := cmd.Execute(); err != nil {
				t.Fatalf("unexpected error: %v", err)
			}

			var doc struct {
				ReferenceAsTags []string `json:"referenceAsTags"`
			}
			if err := json.Unmarshal([]byte(out.String()), &doc); err != nil {
				t.Fatalf("invalid JSON output: %v\n%s", err, out.String())
			}
			tags := []string{"v1", "v2"}
			if recursive {
				tags = []string{"r1", "r2"}
			}
			var want []string
			for _, tag := range tags {
				want = append(want, layoutDir+":"+repo+":"+tag)
			}
			got := doc.ReferenceAsTags
			slices.Sort(got)
			if !slices.Equal(got, want) {
				t.Errorf("referenceAsTags = %q, want %q", got, want)
			}
		})
	}
}

func Test_lookupFileAnnotations(t *testing.T) {
	annotations := map[string]map[string]string{
		option.AnnotationManifest: {"m": "1"},
		option.AnnotationConfig:   {"c": "1"},
		"-":                       {"key": "stdin"},
		"a.txt":                   {"key": "a"},
		"dir":                     {"key": "dir"},
		"./b.txt":                 {"key": "b"},
		"exact/./c.txt":           {"key": "exact"},
		"exact/c.txt":             {"key": "cleaned"},
	}
	tests := []struct {
		filename string
		want     string
		wantOK   bool
	}{
		{"a.txt", "a", true},
		{"./a.txt", "a", true},
		{"dir/", "dir", true},
		{"./dir/", "dir", true},
		{"b.txt", "b", true},
		{"exact/./c.txt", "exact", true},
		{"exact//c.txt", "cleaned", true},
		{"missing.txt", "", false},
		{"./$config", "", false},
		{"./$manifest", "", false},
		{"./-", "", false},
	}
	for _, tt := range tests {
		t.Run(tt.filename, func(t *testing.T) {
			got, ok := lookupFileAnnotations(annotations, tt.filename)
			if ok != tt.wantOK {
				t.Fatalf("lookupFileAnnotations(%q) ok = %v, want %v", tt.filename, ok, tt.wantOK)
			}
			if got["key"] != tt.want {
				t.Errorf("lookupFileAnnotations(%q) key = %q, want %q", tt.filename, got["key"], tt.want)
			}
		})
	}
}

func Test_runPush_annotationFileKeyMatchesCleanedPath(t *testing.T) {
	tmpDir := t.TempDir()
	t.Chdir(tmpDir)
	if err := os.WriteFile("a.txt", []byte("a"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join("dir", "sub"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join("dir", "sub", "z.txt"), []byte("z"), 0600); err != nil {
		t.Fatal(err)
	}
	annotationFile := "annotations.json"
	if err := os.WriteFile(annotationFile, []byte(`{"a.txt":{"key":"a"},"dir":{"key":"dir"}}`), 0600); err != nil {
		t.Fatal(err)
	}

	if err := runPushCmdWithStdin(t, strings.NewReader(""),
		"--oci-layout",
		"--annotation-file", annotationFile,
		"layout:v1",
		"./a.txt",
		"dir/",
	); err != nil {
		t.Fatalf("push failed: %v", err)
	}

	manifest := fetchOCIManifest(t, "layout", "v1")
	if len(manifest.Layers) != 2 {
		t.Fatalf("len(layers) = %d, want 2", len(manifest.Layers))
	}
	for i, want := range []struct{ title, key string }{{"a.txt", "a"}, {"dir", "dir"}} {
		annos := manifest.Layers[i].Annotations
		if annos[ocispec.AnnotationTitle] != want.title {
			t.Errorf("layer[%d] title = %q, want %q", i, annos[ocispec.AnnotationTitle], want.title)
		}
		if annos["key"] != want.key {
			t.Errorf("layer[%d] key = %q, want %q", i, annos["key"], want.key)
		}
	}
}

func Test_pushCmd_repeatedExtraTagListedOnce(t *testing.T) {
	tempDir := t.TempDir()
	filePath := filepath.Join(tempDir, "hi.txt")
	if err := os.WriteFile(filePath, []byte("hello"), 0600); err != nil {
		t.Fatal(err)
	}
	layoutDir := filepath.Join(tempDir, "layout")

	cmd := pushCmd()
	var out strings.Builder
	cmd.SetArgs([]string{"--oci-layout", "--format", "json", "--disable-path-validation", layoutDir + ":v1,v2,v2,v1", filePath})
	cmd.SetOut(&out)
	cmd.SetErr(&strings.Builder{})
	cmd.SetContext(context.Background())
	if err := cmd.Execute(); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	var doc struct {
		ReferenceAsTags []string `json:"referenceAsTags"`
	}
	if err := json.Unmarshal([]byte(out.String()), &doc); err != nil {
		t.Fatalf("invalid JSON output: %v\n%s", err, out.String())
	}
	want := []string{layoutDir + ":v1", layoutDir + ":v2"}
	got := doc.ReferenceAsTags
	slices.Sort(got)
	if !slices.Equal(got, want) {
		t.Errorf("referenceAsTags = %q, want %q", got, want)
	}
}

func Test_pushCmd_repeatedExtraTagListedOnceWithLayoutPath(t *testing.T) {
	tempDir := t.TempDir()
	filePath := filepath.Join(tempDir, "hi.txt")
	if err := os.WriteFile(filePath, []byte("hello"), 0600); err != nil {
		t.Fatal(err)
	}

	cmd := pushCmd()
	var out strings.Builder
	cmd.SetArgs([]string{"--oci-layout-path", filepath.Join(tempDir, "layout"), "--format", "json", "--disable-path-validation", "example.com/foo:v1,v1", filePath})
	cmd.SetOut(&out)
	cmd.SetErr(&strings.Builder{})
	cmd.SetContext(context.Background())
	if err := cmd.Execute(); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	var doc struct {
		ReferenceAsTags []string `json:"referenceAsTags"`
	}
	if err := json.Unmarshal([]byte(out.String()), &doc); err != nil {
		t.Fatalf("invalid JSON output: %v\n%s", err, out.String())
	}
	if len(doc.ReferenceAsTags) != 1 {
		t.Errorf("referenceAsTags = %q, want one entry", doc.ReferenceAsTags)
	}
}

func Test_runPush_stdin_generatedConfigTitle(t *testing.T) {
	dir := t.TempDir()
	annotationFile := filepath.Join(dir, "annotations.json")
	if err := os.WriteFile(annotationFile, []byte(`{"$config":{"org.opencontainers.image.title":"config.json"}}`), 0600); err != nil {
		t.Fatal(err)
	}
	err := runPushCmdWithStdin(t, strings.NewReader("hello"),
		"--oci-layout", "--annotation-file", annotationFile, "--stdin-name", "config.json",
		filepath.Join(dir, "layout")+":v1", "-")
	if err == nil || !strings.Contains(err.Error(), `layer "config.json" has the same name as the "$config" title`) {
		t.Fatalf("got error %v, want a duplicate config title error", err)
	}
}

func Test_runPush_stdin_aliasedConfigTitle(t *testing.T) {
	dir := t.TempDir()
	annotationFile := filepath.Join(dir, "annotations.json")
	if err := os.WriteFile(annotationFile, []byte(`{"$config":{"org.opencontainers.image.title":"./config.json"}}`), 0600); err != nil {
		t.Fatal(err)
	}
	err := runPushCmdWithStdin(t, strings.NewReader("hello"),
		"--oci-layout", "--annotation-file", annotationFile, "--stdin-name", "config.json",
		filepath.Join(dir, "layout")+":v1", "-")
	if err == nil || !strings.Contains(err.Error(), `layer "config.json" has the same name as the "$config" title`) {
		t.Fatalf("got error %v, want a duplicate config title error", err)
	}
}

func Test_runPush_stdin_literalDollarConfigTitle(t *testing.T) {
	dir := t.TempDir()
	configFile := filepath.Join(dir, "config.json")
	if err := os.WriteFile(configFile, []byte(`{"foo":"bar"}`), 0600); err != nil {
		t.Fatal(err)
	}
	annotationFile := filepath.Join(dir, "annotations.json")
	if err := os.WriteFile(annotationFile, []byte(`{"$config":{"org.opencontainers.image.title":"$config"}}`), 0600); err != nil {
		t.Fatal(err)
	}
	err := runPushCmdWithStdin(t, strings.NewReader("hello"),
		"--oci-layout", "--config", configFile, "--annotation-file", annotationFile, "--stdin-name", "$config",
		filepath.Join(dir, "layout")+":v1", "-")
	if err == nil || !strings.Contains(err.Error(), `layer "$config" has the same name as the "$config" title`) {
		t.Fatalf("got error %v, want a duplicate config title error", err)
	}
}

func Test_runPush_forceRestoresMissingBlob(t *testing.T) {
	for _, recursive := range []bool{false, true} {
		t.Run(fmt.Sprintf("recursive=%v", recursive), func(t *testing.T) {
			content := []byte("hello world")
			sourceDir := t.TempDir()
			filePath := filepath.Join(sourceDir, "hi.txt")
			if err := os.WriteFile(filePath, content, 0600); err != nil {
				t.Fatal(err)
			}
			layoutDir := filepath.Join(t.TempDir(), "layout")
			push := func(flags ...string) {
				t.Helper()
				// a fixed creation time gives every push the same manifest
				args := append(flags, "--oci-layout", "--disable-path-validation",
					"--annotation", "org.opencontainers.image.created=2000-01-01T00:00:00Z",
					layoutDir+":v1")
				if recursive {
					args = append(args, "--recursive", sourceDir)
				} else {
					args = append(args, filePath)
				}
				cmd := pushCmd()
				cmd.SetArgs(args)
				cmd.SetOut(&strings.Builder{})
				cmd.SetErr(&strings.Builder{})
				cmd.SetContext(context.Background())
				if err := cmd.Execute(); err != nil {
					t.Fatalf("unexpected error: %v", err)
				}
			}

			push()
			blobPath := filepath.Join(layoutDir, "blobs", "sha256", digest.FromBytes(content).Encoded())
			if err := os.Remove(blobPath); err != nil {
				t.Fatal(err)
			}
			push("--force")
			if _, err := os.Stat(blobPath); err != nil {
				t.Errorf("the missing blob was not restored: %v", err)
			}
		})
	}
}

// Test_pushCmd_chunkSize checks that --chunk-size lets a stream from stdin go
// to a registry that requires 64 MiB chunks, and that it does not change how a
// file larger than a chunk is uploaded.
func Test_pushCmd_chunkSize(t *testing.T) {
	const minLength = 64 << 20
	var (
		lock     sync.Mutex
		sessions int
		patches  = map[string]int{} // PATCH requests of each upload session
		uploads  = map[string]int{} // PATCH requests of each uploaded blob
	)
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		const uploadPath = "/v2/test/blobs/uploads/"
		lock.Lock()
		defer lock.Unlock()
		switch {
		case r.Method == http.MethodPost && r.URL.Path == uploadPath:
			sessions++
			w.Header().Set("Location", uploadPath+strconv.Itoa(sessions))
			w.Header().Set("OCI-Chunk-Min-Length", strconv.Itoa(minLength))
			w.WriteHeader(http.StatusAccepted)
		case r.Method == http.MethodPatch && strings.HasPrefix(r.URL.Path, uploadPath):
			n, _ := io.Copy(io.Discard, r.Body)
			start, _, _ := strings.Cut(strings.TrimPrefix(r.Header.Get("Content-Range"), "bytes "), "-")
			offset, _ := strconv.ParseInt(start, 10, 64)
			patches[r.URL.Path]++
			w.Header().Set("Location", r.URL.Path)
			w.Header().Set("Range", fmt.Sprintf("0-%d", offset+n-1))
			w.WriteHeader(http.StatusAccepted)
		case r.Method == http.MethodPut && strings.HasPrefix(r.URL.Path, uploadPath):
			_, _ = io.Copy(io.Discard, r.Body)
			dgst := r.URL.Query().Get("digest")
			uploads[dgst] = patches[r.URL.Path]
			w.Header().Set("Docker-Content-Digest", dgst)
			w.WriteHeader(http.StatusCreated)
		case r.Method == http.MethodPut && strings.HasPrefix(r.URL.Path, "/v2/test/manifests/"):
			body, _ := io.ReadAll(r.Body)
			w.Header().Set("Docker-Content-Digest", digest.FromBytes(body).String())
			w.WriteHeader(http.StatusCreated)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(ts.Close)

	// a file larger than a chunk
	file := make([]byte, minLength+1)
	filePath := filepath.Join(t.TempDir(), "big.bin")
	if err := os.WriteFile(filePath, file, 0600); err != nil {
		t.Fatal(err)
	}
	// more than one chunk
	stdin := strings.Repeat("s", minLength+1<<20)

	cmd := pushCmd()
	cmd.SetArgs([]string{"--plain-http", "--disable-path-validation", "--chunk-size", "64MiB",
		"--stdin-name", "s.txt", strings.TrimPrefix(ts.URL, "http://") + "/test:v1", "-", filePath})
	cmd.SetIn(strings.NewReader(stdin))
	cmd.SetOut(io.Discard)
	cmd.SetErr(io.Discard)
	if err := cmd.Execute(); err != nil {
		t.Fatalf("Execute() error = %v, want nil", err)
	}

	lock.Lock()
	defer lock.Unlock()
	if got, ok := uploads[digest.FromString(stdin).String()]; !ok || got == 0 {
		t.Errorf("stdin was uploaded = %v in %d chunks, want it uploaded in chunks", ok, got)
	}
	got, ok := uploads[digest.FromBytes(file).String()]
	if !ok {
		t.Fatal("the file was not uploaded")
	}
	if got != 0 {
		t.Errorf("the file was uploaded in %d chunks, want a single request", got)
	}
}

func Test_pushCmd_chunkSizeWithOCILayout(t *testing.T) {
	cmd := pushCmd()
	cmd.SetArgs([]string{"--chunk-size", "64MiB", "--oci-layout", t.TempDir() + ":v1", "-", "--stdin-name", "s.txt"})
	cmd.SetIn(strings.NewReader("hi"))
	cmd.SetOut(io.Discard)
	cmd.SetErr(io.Discard)
	err := cmd.Execute()
	if err == nil || !strings.Contains(err.Error(), "--chunk-size cannot be used with an OCI image layout") {
		t.Fatalf("Execute() error = %v, want --chunk-size to be rejected", err)
	}
}
