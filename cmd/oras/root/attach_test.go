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
	"context"
	"encoding/json"
	"errors"
	"fmt"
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
	"github.com/oras-project/oras-go/v3/content/file"
	"github.com/oras-project/oras-go/v3/content/memory"
	"github.com/oras-project/oras-go/v3/content/oci"
	"github.com/spf13/cobra"

	"oras.land/oras/cmd/oras/internal/display/displaytest"
	"oras.land/oras/cmd/oras/internal/option"
)

func Test_attachCmd_configAndPlatformMutuallyExclusive(t *testing.T) {
	cmd := attachCmd()
	cmd.SetArgs([]string{
		"--artifact-type", "doc/example",
		"--config", "config.json",
		"--platform", "linux/amd64",
		"localhost:5000/hello:v1",
		"hi.txt",
	})
	err := cmd.Execute()
	if err == nil || !strings.Contains(err.Error(), "cannot be used at the same time") {
		t.Fatalf("expected mutual exclusion error, got %v", err)
	}
}

func Test_attachCmd_configFlagRegistered(t *testing.T) {
	cmd := attachCmd()
	f := cmd.Flags().Lookup("config")
	if f == nil {
		t.Fatal("expected --config flag to be registered")
	}
	if f.Usage != "`path` of image config file" {
		t.Fatalf("unexpected usage: %q", f.Usage)
	}
}

func Test_runAttach_errType(t *testing.T) {
	// prepare
	cmd := &cobra.Command{}
	cmd.SetContext(context.Background())

	// test
	opts := &attachOptions{
		Packer: option.Packer{
			Annotation: option.Annotation{
				ManifestAnnotations: []string{"one", "two"},
			},
			AnnotationFilePath: "/tmp/whatever",
		},
	}
	got := opts.Packer.Parse(cmd).Error()
	want := errors.New("`--annotation` and `--annotation-file` cannot be both specified").Error()
	if got != want {
		t.Fatalf("got %v, want %v", got, want)
	}
}

func Test_attachOptions_Validate(t *testing.T) {
	manifestAnnotations := map[string]map[string]string{option.AnnotationManifest: {"key": "value"}}
	configAnnotations := map[string]map[string]string{option.AnnotationConfig: {"key": "value"}}
	tests := []struct {
		name        string
		fileRefs    []string
		configRef   string
		annotations map[string]map[string]string
		wantErr     bool
	}{
		{"file", []string{"a.txt"}, "", nil, false},
		{"config", nil, "config.json", nil, false},
		{"manifest annotation", nil, "", manifestAnnotations, false},
		{"config annotation only", nil, "", configAnnotations, true},
		{"nothing", nil, "", nil, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			opts := &attachOptions{manifestConfigRef: tt.configRef}
			opts.FileRefs = tt.fileRefs
			opts.Annotations = tt.annotations
			if err := opts.Validate(); (err != nil) != tt.wantErr {
				t.Errorf("Validate() error = %v, wantErr %v", err, tt.wantErr)
			}
		})
	}
}

func Test_attachCmd_configAnnotationsWiredToPackOpts(t *testing.T) {
	// Regression for #2022: config annotations from an annotation file must
	// flow through to oras.PackManifestOptions.ConfigAnnotations.
	annotationFile := filepath.Join(t.TempDir(), "annot.json")
	content := `{"$config":{"org.example.key":"val"}}`
	if err := os.WriteFile(annotationFile, []byte(content), 0600); err != nil {
		t.Fatal(err)
	}
	cmd := &cobra.Command{}
	opts := &attachOptions{}
	opts.AnnotationFilePath = annotationFile
	if err := opts.Packer.Parse(cmd); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	packOpts := buildAttachPackOpts(opts, ocispec.Descriptor{}, nil)
	if packOpts.ConfigAnnotations == nil {
		t.Fatal("expected ConfigAnnotations to be populated; got nil")
	}
	if packOpts.ConfigAnnotations["org.example.key"] != "val" {
		t.Fatalf("expected 'org.example.key'='val', got %v", packOpts.ConfigAnnotations)
	}
}

func Test_doAttach_handlerCalls(t *testing.T) {
	tests := []struct {
		name      string
		err       error
		lastCalls []string
	}{
		{name: "success", lastCalls: []string{"StopTrackTarget", "OnAttached", "Render"}},
		{name: "metadata callback error", err: errors.New("attach metadata failed"), lastCalls: []string{"StopTrackTarget", "OnAttached"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctx := t.Context()
			dst, err := oci.New(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			subject, err := oras.PackManifest(ctx, dst, oras.PackManifestVersion1_1, "application/example", oras.PackManifestOptions{})
			if err != nil {
				t.Fatal(err)
			}
			store, err := file.New("")
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = store.Close() }()
			fileRef := filepath.Join(t.TempDir(), "layer.txt")
			if err := os.WriteFile(fileRef, []byte("layer"), 0600); err != nil {
				t.Fatal(err)
			}
			opts := &attachOptions{
				Packer:       option.Packer{FileRefs: []string{fileRef}},
				artifactType: "application/example.artifact",
			}
			recorder := &displaytest.CallRecorder{}
			statusHandler := &displaytest.RecordingAttachStatusHandler{Recorder: recorder}
			metadataHandler := &displaytest.RecordingAttachMetadataHandler{Recorder: recorder, OnAttachedErr: tt.err}

			if _, err := doAttach(ctx, opts, store, memory.New(), dst, subject, statusHandler, metadataHandler); !errors.Is(err, tt.err) {
				t.Fatalf("doAttach() error = %v, want %v", err, tt.err)
			}

			calls := recorder.Snapshot()
			if len(calls) < 5 {
				t.Fatalf("handler calls = %v, want at least 5", calls)
			}
			if got, want := calls[:2], []string{"OnFileLoading", "TrackTarget"}; !reflect.DeepEqual(got, want) {
				t.Errorf("first handler calls = %v, want %v", got, want)
			}
			if !slices.Equal(calls[len(calls)-len(tt.lastCalls):], tt.lastCalls) {
				t.Errorf("handler calls = %v, want ending %v", calls, tt.lastCalls)
			}
		})
	}
}

func Test_doAttach_nonreproducible_withoutSourceDateEpoch(t *testing.T) {
	ctx := context.Background()
	t.Setenv("SOURCE_DATE_EPOCH", "")

	dst, err := oci.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	subject, err := oras.PackManifest(ctx, dst, oras.PackManifestVersion1_1, "application/example", oras.PackManifestOptions{})
	if err != nil {
		t.Fatal(err)
	}
	fileRef := filepath.Join(t.TempDir(), "layer.txt")
	if err := os.WriteFile(fileRef, []byte("layer"), 0600); err != nil {
		t.Fatal(err)
	}
	recorder := &displaytest.CallRecorder{}
	statusHandler := &displaytest.RecordingAttachStatusHandler{Recorder: recorder}
	metadataHandler := &displaytest.RecordingAttachMetadataHandler{Recorder: recorder}

	var digests [2]string
	for idx := 0; idx < 2; idx++ {
		layoutDir := filepath.Join(t.TempDir(), fmt.Sprintf("layout%d", idx))
		if err := os.MkdirAll(layoutDir, 0700); err != nil {
			t.Fatal(err)
		}
		store, err := file.New("")
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = store.Close() }()

		opts := &attachOptions{
			Packer: option.Packer{
				FileRefs: []string{fileRef},
			},
			artifactType: "application/example.artifact",
			Target:       option.Target{Path: layoutDir},
		}
		root, err := doAttach(ctx, opts, store, memory.New(), dst, subject, statusHandler, metadataHandler)
		if err != nil {
			t.Fatalf("attach %d: %v", idx, err)
		}
		if root.Digest.String() == "" {
			t.Fatal("empty digest")
		}
		digests[idx] = root.Digest.String()
		time.Sleep(1 * time.Second)
	}
	if digests[0] == digests[1] {
		t.Fatalf("digests equal across attach runs: %v", digests)
	}
}

func Test_doAttach_reproducible_withSourceDateEpoch(t *testing.T) {
	ctx := context.Background()
	t.Setenv("SOURCE_DATE_EPOCH", "1700000000")

	dst, err := oci.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	subject, err := oras.PackManifest(ctx, dst, oras.PackManifestVersion1_1, "application/example", oras.PackManifestOptions{})
	if err != nil {
		t.Fatal(err)
	}
	fileRef := filepath.Join(t.TempDir(), "layer.txt")
	if err := os.WriteFile(fileRef, []byte("layer"), 0600); err != nil {
		t.Fatal(err)
	}
	recorder := &displaytest.CallRecorder{}
	statusHandler := &displaytest.RecordingAttachStatusHandler{Recorder: recorder}
	metadataHandler := &displaytest.RecordingAttachMetadataHandler{Recorder: recorder}

	var digests [2]string
	for idx := 0; idx < 2; idx++ {
		layoutDir := filepath.Join(t.TempDir(), fmt.Sprintf("layout%d", idx))
		if err := os.MkdirAll(layoutDir, 0700); err != nil {
			t.Fatal(err)
		}
		store, err := file.New("")
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = store.Close() }()

		opts := &attachOptions{
			Packer: option.Packer{
				FileRefs: []string{fileRef},
			},
			artifactType: "application/example.artifact",
			Target:       option.Target{Path: layoutDir},
		}
		root, err := doAttach(ctx, opts, store, memory.New(), dst, subject, statusHandler, metadataHandler)
		if err != nil {
			t.Fatalf("attach %d: %v", idx, err)
		}
		if root.Digest.String() == "" {
			t.Fatal("empty digest")
		}
		digests[idx] = root.Digest.String()
		time.Sleep(1 * time.Second)
	}
	if digests[0] != digests[1] {
		t.Fatalf("digests differ across attach runs: %v", digests)
	}
}

func Test_doAttach_reproducible_preservesUserCreated(t *testing.T) {
	ctx := context.Background()
	t.Setenv("SOURCE_DATE_EPOCH", "1700000000")

	dst, err := oci.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	subject, err := oras.PackManifest(ctx, dst, oras.PackManifestVersion1_1, "application/example", oras.PackManifestOptions{})
	if err != nil {
		t.Fatal(err)
	}
	fileRef := filepath.Join(t.TempDir(), "layer.txt")
	if err := os.WriteFile(fileRef, []byte("layer"), 0600); err != nil {
		t.Fatal(err)
	}
	store, err := file.New("")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = store.Close() }()
	recorder := &displaytest.CallRecorder{}
	statusHandler := &displaytest.RecordingAttachStatusHandler{Recorder: recorder}
	metadataHandler := &displaytest.RecordingAttachMetadataHandler{Recorder: recorder}

	dst1 := t.TempDir() + "/layout1"
	if err := os.MkdirAll(dst1, 0700); err != nil {
		t.Fatal(err)
	}
	opts := &attachOptions{
		Packer: option.Packer{
			FileRefs: []string{fileRef},
		},
		artifactType: "application/example.artifact",
		Target:       option.Target{Path: dst1},
	}
	opts.Annotations = map[string]map[string]string{
		option.AnnotationManifest: {
			ocispec.AnnotationCreated: "2020-01-01T00:00:00Z",
		},
	}
	root, err := doAttach(ctx, opts, store, memory.New(), dst, subject, statusHandler, metadataHandler)
	if err != nil {
		t.Fatal(err)
	}
	if got := root.Annotations[ocispec.AnnotationCreated]; got != "2020-01-01T00:00:00Z" {
		t.Fatalf("user-created annotation should be preserved: got %q", got)
	}
}

func Test_attachCmd_configTitle(t *testing.T) {
	tests := []struct {
		name        string
		config      string
		annotations string
		layers      []string
		wantTitle   string
		wantConfig  string
		wantLayers  []string
		wantErr     string
	}{
		{
			name:        "config file with a title",
			config:      "config.json",
			annotations: `{"$config":{"org.opencontainers.image.title":"config.json"}}`,
			wantTitle:   "config.json",
			wantConfig:  `{"foo":"bar"}`,
		},
		{
			name:        "config file with a different title",
			config:      "config.json",
			annotations: `{"$config":{"org.opencontainers.image.title":"settings.json"}}`,
			wantTitle:   "settings.json",
			wantConfig:  `{"foo":"bar"}`,
		},
		{
			name:        "config file without a title",
			config:      "config.json",
			annotations: `{"$config":{"com.example.key":"value"}}`,
			wantTitle:   "",
			wantConfig:  `{"foo":"bar"}`,
		},
		{
			name:        "config file also attached as a layer",
			config:      "./config.json",
			annotations: `{"$config":{"org.opencontainers.image.title":"config.json"}}`,
			layers:      []string{"config.json", "hi.txt"},
			wantTitle:   "config.json",
			wantConfig:  `{"foo":"bar"}`,
			wantLayers:  []string{"config.json", "hi.txt"},
		},
		{
			name:        "different file with the config title",
			config:      "other/config.json",
			annotations: `{"$config":{"org.opencontainers.image.title":"config.json"}}`,
			layers:      []string{"config.json"},
			wantErr:     `layer "config.json" has the same name as the "$config" title`,
		},
		{
			name:        "config title aliases a different layer",
			config:      "other/config.json",
			annotations: `{"$config":{"org.opencontainers.image.title":"./config.json"}}`,
			layers:      []string{"config.json"},
			wantErr:     `layer "config.json" has the same name as the "$config" title`,
		},
		{
			name:        "config title aliases the same file",
			config:      "./config.json",
			annotations: `{"$config":{"org.opencontainers.image.title":"./config.json"}}`,
			layers:      []string{"config.json", "hi.txt"},
			wantTitle:   "./config.json",
			wantConfig:  `{"foo":"bar"}`,
		},
		{
			name:        "config title same as a layer name",
			config:      "config.json",
			annotations: `{"$config":{"org.opencontainers.image.title":"hi.txt"}}`,
			wantErr:     `layer "hi.txt" has the same name as the "$config" title`,
		},
		{
			name:        "empty config with the title of an existing file",
			annotations: `{"$config":{"org.opencontainers.image.title":"config.json"}}`,
			wantTitle:   "config.json",
			wantConfig:  `{}`,
		},
		{
			name:        "empty config with a new title",
			annotations: `{"$config":{"org.opencontainers.image.title":"settings.json"}}`,
			wantTitle:   "settings.json",
			wantConfig:  `{}`,
		},
		{
			name:        "config title inside a directory",
			config:      "config.json",
			annotations: `{"$config":{"org.opencontainers.image.title":"other/settings.json"}}`,
			layers:      []string{"other"},
			wantErr:     "other/settings.json: overlaps other: duplicate name",
		},
		{
			name:        "empty config title same as a layer name",
			annotations: `{"$config":{"org.opencontainers.image.title":"hi.txt"}}`,
			wantErr:     `layer "hi.txt" has the same name as the "$config" title`,
		},
		{
			name:        "empty config title with another spelling of a layer name",
			annotations: `{"$config":{"org.opencontainers.image.title":"./hi.txt"}}`,
			wantErr:     `layer "hi.txt" has the same name as the "$config" title`,
		},
		{
			name:        "empty config title same as a layer with the same content",
			annotations: `{"$config":{"org.opencontainers.image.title":"empty.json"}}`,
			layers:      []string{"empty.json"},
			wantTitle:   "empty.json",
			wantConfig:  `{}`,
		},
		{
			name:        "config file titled $config also attached as a layer",
			config:      "./$config",
			annotations: `{"$config":{"org.opencontainers.image.title":"$config"}}`,
			layers:      []string{"./$config", "hi.txt"},
			wantTitle:   "$config",
			wantConfig:  `{"foo":"bar"}`,
			wantLayers:  []string{"$config", "hi.txt"},
		},
		{
			name:        "different file with literal $config title",
			config:      "other/config.json",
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
				"empty.json":        `{}`,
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

			// prepare the subject in an OCI image layout
			layoutDir := filepath.Join(tmpDir, "layout")
			store, err := oci.New(layoutDir)
			if err != nil {
				t.Fatal(err)
			}
			subject, err := oras.PackManifest(ctx, store, oras.PackManifestVersion1_1, "application/example", oras.PackManifestOptions{})
			if err != nil {
				t.Fatal(err)
			}
			if err := store.Tag(ctx, subject, "v1"); err != nil {
				t.Fatal(err)
			}

			cmd := attachCmd()
			args := []string{
				"--oci-layout",
				"--artifact-type", "doc/example",
				"--annotation-file", "annotations.json",
				"--export-manifest", "manifest.json",
				layoutDir + ":v1",
			}
			if tt.config != "" {
				args = append(args, "--config", tt.config)
			}
			cmd.SetArgs(append(args, layers...))
			cmd.SetContext(ctx)
			err = cmd.Execute()
			// attaching must not write the config into the working directory
			if got, readErr := os.ReadFile("config.json"); readErr != nil || string(got) != `{"foo":"bar"}` {
				t.Errorf("config.json = %q, %v, want it unchanged", got, readErr)
			}
			if _, statErr := os.Stat("settings.json"); !errors.Is(statErr, os.ErrNotExist) {
				t.Errorf("settings.json was written to the working directory: %v", statErr)
			}
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("Execute() error = %v, want error containing %q", err, tt.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("Execute() error = %v", err)
			}

			manifestBytes, err := os.ReadFile("manifest.json")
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
			// reopen the layout to read the content written by the command
			store, err = oci.New(layoutDir)
			if err != nil {
				t.Fatal(err)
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

func Test_attachCmd_emptyConfigTitlePathAliases(t *testing.T) {
	tests := []struct {
		name      string
		title     func(workDir string) string
		layer     string
		wantErr   string
		wantTitle func(workDir string) string
	}{
		{
			name: "parent path alias of a layer",
			title: func(workDir string) string {
				return filepath.ToSlash(filepath.Join("..", filepath.Base(workDir), "hi.txt"))
			},
			layer:   "hi.txt",
			wantErr: `layer "hi.txt" has the same name as the "$config" title`,
		},
		{
			name: "absolute path alias of a layer",
			title: func(workDir string) string {
				return filepath.Join(workDir, "hi.txt")
			},
			layer:   "hi.txt",
			wantErr: `layer "hi.txt" has the same name as the "$config" title`,
		},
		{
			name: "parent path alias of a layer with empty JSON content",
			title: func(workDir string) string {
				return filepath.ToSlash(filepath.Join("..", filepath.Base(workDir), "empty.json"))
			},
			layer: "empty.json",
			wantTitle: func(workDir string) string {
				return filepath.ToSlash(filepath.Join("..", filepath.Base(workDir), "empty.json"))
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctx := t.Context()
			baseDir := t.TempDir()
			workDir := filepath.Join(baseDir, "work")
			if err := os.Mkdir(workDir, 0700); err != nil {
				t.Fatal(err)
			}
			t.Chdir(workDir)
			// Re-read cwd after Chdir so symlinks (e.g. /var -> /private/var) match filepath.Abs.
			cwd, err := os.Getwd()
			if err != nil {
				t.Fatal(err)
			}

			configTitle := tt.title(cwd)
			annBytes, err := json.Marshal(map[string]map[string]string{
				option.AnnotationConfig: {
					ocispec.AnnotationTitle: configTitle,
				},
			})
			if err != nil {
				t.Fatal(err)
			}
			for name, data := range map[string]string{
				"hi.txt":           "hello world",
				"empty.json":       `{}`,
				"annotations.json": string(annBytes),
			} {
				if err := os.WriteFile(name, []byte(data), 0600); err != nil {
					t.Fatal(err)
				}
			}

			layoutDir := filepath.Join(baseDir, "layout")
			store, err := oci.New(layoutDir)
			if err != nil {
				t.Fatal(err)
			}
			subject, err := oras.PackManifest(ctx, store, oras.PackManifestVersion1_1, "application/example", oras.PackManifestOptions{})
			if err != nil {
				t.Fatal(err)
			}
			if err := store.Tag(ctx, subject, "v1"); err != nil {
				t.Fatal(err)
			}

			cmd := attachCmd()
			cmd.SetOut(&strings.Builder{})
			cmd.SetErr(&strings.Builder{})
			cmd.SetArgs([]string{
				"--oci-layout",
				"--artifact-type", "doc/example",
				"--annotation-file", "annotations.json",
				"--export-manifest", "manifest.json",
				layoutDir + ":v1",
				tt.layer,
			})
			cmd.SetContext(ctx)
			err = cmd.Execute()
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("Execute() error = %v, want error containing %q", err, tt.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("Execute() error = %v", err)
			}

			manifestBytes, err := os.ReadFile("manifest.json")
			if err != nil {
				t.Fatal(err)
			}
			var manifest ocispec.Manifest
			if err := json.Unmarshal(manifestBytes, &manifest); err != nil {
				t.Fatal(err)
			}
			if got, want := manifest.Config.Annotations[ocispec.AnnotationTitle], tt.wantTitle(cwd); got != want {
				t.Errorf("config title = %q, want %q", got, want)
			}
		})
	}
}

func Test_attachCmd_configOnly(t *testing.T) {
	ctx := context.Background()
	tmpDir := t.TempDir()
	t.Chdir(tmpDir)
	if err := os.WriteFile("config.json", []byte(`{"foo":"bar"}`), 0600); err != nil {
		t.Fatal(err)
	}

	// prepare the subject in an OCI image layout
	layoutDir := filepath.Join(tmpDir, "layout")
	store, err := oci.New(layoutDir)
	if err != nil {
		t.Fatal(err)
	}
	subject, err := oras.PackManifest(ctx, store, oras.PackManifestVersion1_1, "application/example", oras.PackManifestOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Tag(ctx, subject, "v1"); err != nil {
		t.Fatal(err)
	}

	// attach under a parent, as the usage error names the parent command
	cmd := &cobra.Command{Use: "oras", SilenceUsage: true, SilenceErrors: true}
	cmd.AddCommand(attachCmd())
	cmd.SetArgs([]string{
		"attach",
		"--oci-layout",
		"--artifact-type", "doc/example",
		"--config", "config.json:application/vnd.example.config.v1+json",
		"--export-manifest", "manifest.json",
		layoutDir + ":v1",
	})
	cmd.SetContext(ctx)
	if err := cmd.Execute(); err != nil {
		t.Fatalf("Execute() error = %v", err)
	}

	manifestBytes, err := os.ReadFile("manifest.json")
	if err != nil {
		t.Fatal(err)
	}
	var manifest ocispec.Manifest
	if err := json.Unmarshal(manifestBytes, &manifest); err != nil {
		t.Fatal(err)
	}
	if manifest.Subject == nil || manifest.Subject.Digest != subject.Digest {
		t.Fatalf("subject = %v, want %s", manifest.Subject, subject.Digest)
	}
	if got, want := manifest.Config.MediaType, "application/vnd.example.config.v1+json"; got != want {
		t.Errorf("config media type = %q, want %q", got, want)
	}
	store, err = oci.New(layoutDir)
	if err != nil {
		t.Fatal(err)
	}
	configBytes, err := content.FetchAll(ctx, store, manifest.Config)
	if err != nil {
		t.Fatalf("failed to fetch config: %v", err)
	}
	if got, want := string(configBytes), `{"foo":"bar"}`; got != want {
		t.Errorf("config = %s, want %s", got, want)
	}
}

func Test_buildAttachPackOpts_plainSubject(t *testing.T) {
	want := content.NewDescriptorFromBytes(ocispec.MediaTypeImageManifest, []byte("{}"))
	// a subject resolved from an index entry
	subject := want
	subject.Annotations = map[string]string{ocispec.AnnotationRefName: "v1"}
	subject.ArtifactType = "application/example"
	subject.Platform = &ocispec.Platform{OS: "linux", Architecture: "amd64"}

	packOpts := buildAttachPackOpts(&attachOptions{}, subject, nil)
	if !reflect.DeepEqual(*packOpts.Subject, want) {
		t.Errorf("subject = %+v, want %+v", *packOpts.Subject, want)
	}
}

func Test_attachCmd_configMediaType(t *testing.T) {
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
			ctx := context.Background()
			tmpDir := t.TempDir()
			t.Chdir(tmpDir)
			if err := os.WriteFile("config.json", []byte("{}"), 0600); err != nil {
				t.Fatal(err)
			}

			// prepare the subject in an OCI image layout
			layoutDir := filepath.Join(tmpDir, "layout")
			store, err := oci.New(layoutDir)
			if err != nil {
				t.Fatal(err)
			}
			subject, err := oras.PackManifest(ctx, store, oras.PackManifestVersion1_1, "application/example", oras.PackManifestOptions{})
			if err != nil {
				t.Fatal(err)
			}
			if err := store.Tag(ctx, subject, "v1"); err != nil {
				t.Fatal(err)
			}

			cmd := &cobra.Command{Use: "oras", SilenceUsage: true, SilenceErrors: true}
			cmd.AddCommand(attachCmd())
			cmd.SetArgs([]string{
				"attach",
				"--oci-layout",
				"--artifact-type", "doc/example",
				"--config", "config.json" + tt.suffix,
				"--export-manifest", "manifest.json",
				layoutDir + ":v1",
			})
			cmd.SetContext(ctx)
			if err := cmd.Execute(); err != nil {
				t.Fatalf("Execute() error = %v", err)
			}

			manifestBytes, err := os.ReadFile("manifest.json")
			if err != nil {
				t.Fatal(err)
			}
			var manifest ocispec.Manifest
			if err := json.Unmarshal(manifestBytes, &manifest); err != nil {
				t.Fatal(err)
			}
			if got := manifest.Config.MediaType; got != tt.want {
				t.Errorf("config media type = %q, want %q", got, tt.want)
			}
		})
	}
}
