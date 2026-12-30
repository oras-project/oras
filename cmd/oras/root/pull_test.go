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
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/opencontainers/go-digest"
	"github.com/opencontainers/image-spec/specs-go"
	ocispec "github.com/opencontainers/image-spec/specs-go/v1"
	"github.com/oras-project/oras-go/v3"
	"github.com/oras-project/oras-go/v3/content"
	"github.com/oras-project/oras-go/v3/content/file"
	"github.com/oras-project/oras-go/v3/content/memory"
	"github.com/oras-project/oras-go/v3/content/oci"
	"github.com/oras-project/oras-go/v3/errdef"
	"github.com/spf13/cobra"
	"oras.land/oras/cmd/oras/internal/display/displaytest"
	"oras.land/oras/cmd/oras/internal/display/metadata"
	"oras.land/oras/cmd/oras/internal/display/metadata/structured"
	"oras.land/oras/cmd/oras/internal/display/status"
	orerrors "oras.land/oras/cmd/oras/internal/errors"
	"oras.land/oras/cmd/oras/internal/option"
	"oras.land/oras/cmd/oras/internal/output"
)

type pullMetadataHandler struct{}

func (pullMetadataHandler) Render() error { return nil }

func (pullMetadataHandler) OnLayerSkipped(ocispec.Descriptor) error { return nil }

func (pullMetadataHandler) OnFilePulled(string, string, ocispec.Descriptor, string) error {
	return nil
}

func (pullMetadataHandler) OnPulled(*option.Target, ocispec.Descriptor) {}

func Test_runPull_errType(t *testing.T) {
	// prepare
	cmd := &cobra.Command{}
	cmd.SetContext(context.Background())

	// test
	opts := &pullOptions{
		Format: option.Format{
			Type: "unknown",
		},
	}
	got := runPull(cmd, opts).Error()
	want := orerrors.UnsupportedFormatTypeError(opts.Format.Type).Error()
	if got != want {
		t.Fatalf("got %v, want %v", got, want)
	}
}

func TestNewPullCleanup(t *testing.T) {
	output := filepath.Join(t.TempDir(), "output")

	cleanup, err := newPullCleanup(output)
	if err != nil {
		t.Fatalf("newPullCleanup() error = %v", err)
	}

	wantRoot, err := filepath.Abs(output)
	if err != nil {
		t.Fatalf("filepath.Abs() error = %v", err)
	}
	if cleanup.root != wantRoot {
		t.Fatalf("newPullCleanup() root = %q, want %q", cleanup.root, wantRoot)
	}
	if len(cleanup.seen) != 0 {
		t.Fatalf("newPullCleanup() seen = %d, want 0", len(cleanup.seen))
	}
	if len(cleanup.created) != 0 {
		t.Fatalf("newPullCleanup() created = %d, want 0", len(cleanup.created))
	}
}

func TestDoPull_StopsBeforeCopyWhenTrackingFails(t *testing.T) {
	wantedErr := errors.New("track target failed")
	recorder := &displaytest.CallRecorder{}
	statusHandler := &displaytest.RecordingPullStatusHandler{Recorder: recorder, TrackErr: wantedErr}
	cleanup, err := newPullCleanup(t.TempDir())
	if err != nil {
		t.Fatalf("newPullCleanup() error = %v", err)
	}

	_, err = doPull(
		context.Background(),
		memory.New(),
		memory.New(),
		oras.CopyOptions{},
		pullMetadataHandler{},
		statusHandler,
		&pullOptions{},
		cleanup,
	)
	if !errors.Is(err, wantedErr) {
		t.Fatalf("doPull() error = %v, want %v", err, wantedErr)
	}
	if got, want := recorder.Snapshot(), []string{"TrackTarget"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("status handler calls = %v, want %v", got, want)
	}
}

func TestDoPull_TracksFilePath(t *testing.T) {
	ctx := context.Background()

	src := memory.New()
	output := t.TempDir()

	dst, err := file.New(output)
	if err != nil {
		t.Fatalf("file.New() error = %v", err)
	}

	content := []byte("test content\n")
	filePath := "tool"

	layerDesc := ocispec.Descriptor{
		MediaType: "application/octet-stream",
		Digest:    digest.FromBytes(content),
		Size:      int64(len(content)),
		Annotations: map[string]string{
			ocispec.AnnotationTitle: filePath,
		},
	}

	if err := src.Push(ctx, layerDesc, bytes.NewReader(content)); err != nil {
		t.Fatalf("Push() layer error = %v", err)
	}

	skippedContent := []byte("unnamed layer\n")
	skippedLayer := ocispec.Descriptor{
		MediaType: "application/octet-stream",
		Digest:    digest.FromBytes(skippedContent),
		Size:      int64(len(skippedContent)),
	}
	if err := src.Push(ctx, skippedLayer, bytes.NewReader(skippedContent)); err != nil {
		t.Fatalf("Push() skipped layer error = %v", err)
	}

	manifest := ocispec.Manifest{
		Versioned: specs.Versioned{
			SchemaVersion: 2,
		},
		MediaType: ocispec.MediaTypeImageManifest,
		Config: ocispec.Descriptor{
			MediaType: ocispec.MediaTypeImageConfig,
			Digest:    ocispec.DescriptorEmptyJSON.Digest,
			Size:      ocispec.DescriptorEmptyJSON.Size,
		},
		Layers: []ocispec.Descriptor{
			layerDesc,
			skippedLayer,
		},
	}

	manifestBytes, err := json.Marshal(manifest)
	if err != nil {
		t.Fatalf("json.Marshal() error = %v", err)
	}

	manifestDesc := ocispec.Descriptor{
		MediaType: ocispec.MediaTypeImageManifest,
		Digest:    digest.FromBytes(manifestBytes),
		Size:      int64(len(manifestBytes)),
	}

	if err := src.Push(ctx, manifestDesc, bytes.NewReader(manifestBytes)); err != nil {
		t.Fatalf("Push() manifest error = %v", err)
	}
	if err := src.Tag(ctx, manifestDesc, "test"); err != nil {
		t.Fatalf("Tag() error = %v", err)
	}

	cleanup, err := newPullCleanup(output)
	if err != nil {
		t.Fatalf("newPullCleanup() error = %v", err)
	}

	recorder := &displaytest.CallRecorder{}
	statusHandler := &displaytest.RecordingPullStatusHandler{Recorder: recorder}
	metadataHandler := &pullMetadataHandler{}

	po := &pullOptions{
		Target: option.Target{
			Reference: "test",
		},
		output: output,
	}

	_, err = doPull(
		ctx,
		src,
		dst,
		oras.CopyOptions{},
		metadataHandler,
		statusHandler,
		po,
		cleanup,
	)
	if err != nil {
		t.Fatalf("doPull() error = %v", err)
	}

	pulledPath := filepath.Join(output, filePath)
	data, err := os.ReadFile(pulledPath)
	if err != nil {
		t.Fatalf("ReadFile() error = %v", err)
	}
	if string(data) != string(content) {
		t.Fatalf("pulled content = %q, want %q", data, content)
	}
	wantCalls := []string{"TrackTarget", "OnNodeDownloading", "OnNodeProcessing", "OnNodeSkipped", "OnNodeDownloading", "OnNodeDownloaded", "OnNodeDownloaded", "StopTrackTarget"}
	got := recorder.Snapshot()
	if !reflect.DeepEqual(got, wantCalls) {
		t.Fatalf("status handler calls = %v, want %v", got, wantCalls)
	}
}

func TestDoPull_OnNodeProcessingError(t *testing.T) {
	ctx := context.Background()
	src := memory.New()
	output := t.TempDir()
	dst, err := file.New(output)
	if err != nil {
		t.Fatalf("file.New() error = %v", err)
	}

	layer := []byte("test content\n")
	layerDesc := ocispec.Descriptor{
		MediaType: ocispec.MediaTypeImageLayer,
		Digest:    digest.FromBytes(layer),
		Size:      int64(len(layer)),
		Annotations: map[string]string{
			ocispec.AnnotationTitle: "tool",
		},
	}
	if err := src.Push(ctx, layerDesc, bytes.NewReader(layer)); err != nil {
		t.Fatalf("Push() layer error = %v", err)
	}
	manifest := ocispec.Manifest{
		Versioned: specs.Versioned{SchemaVersion: 2},
		MediaType: ocispec.MediaTypeImageManifest,
		Config:    ocispec.DescriptorEmptyJSON,
		Layers:    []ocispec.Descriptor{layerDesc},
	}
	manifestBytes, err := json.Marshal(manifest)
	if err != nil {
		t.Fatalf("json.Marshal() error = %v", err)
	}
	manifestDesc := ocispec.Descriptor{
		MediaType: ocispec.MediaTypeImageManifest,
		Digest:    digest.FromBytes(manifestBytes),
		Size:      int64(len(manifestBytes)),
	}
	if err := src.Push(ctx, manifestDesc, bytes.NewReader(manifestBytes)); err != nil {
		t.Fatalf("Push() manifest error = %v", err)
	}
	if err := src.Tag(ctx, manifestDesc, "test"); err != nil {
		t.Fatalf("Tag() error = %v", err)
	}

	wantedErr := errors.New("processing failed")
	recorder := &displaytest.CallRecorder{}
	statusHandler := &displaytest.RecordingPullStatusHandler{Recorder: recorder, NodeProcessingErr: wantedErr}
	cleanup, err := newPullCleanup(output)
	if err != nil {
		t.Fatalf("newPullCleanup() error = %v", err)
	}
	po := &pullOptions{Target: option.Target{Reference: "test"}, output: output}
	_, err = doPull(ctx, src, dst, oras.CopyOptions{}, pullMetadataHandler{}, statusHandler, po, cleanup)
	if !errors.Is(err, wantedErr) {
		t.Fatalf("doPull() error = %v, want %v", err, wantedErr)
	}
	wantCalls := []string{"TrackTarget", "OnNodeDownloading", "OnNodeProcessing", "StopTrackTarget"}
	got := recorder.Snapshot()
	if !reflect.DeepEqual(got, wantCalls) {
		t.Fatalf("status handler calls = %v, want %v", got, wantCalls)
	}
	if _, err := os.Stat(filepath.Join(output, "tool")); !os.IsNotExist(err) {
		t.Fatalf("output file exists after processing failed")
	}
}

// newJSONPullHandler returns the metadata handler of pull --format json.
func newJSONPullHandler(out io.Writer, path string) metadata.PullHandler {
	return structured.NewPullHandler(out, output.PrintPrettyJSON, path)
}

func TestDoPull_CleansUpDuplicateFile(t *testing.T) {
	ctx := context.Background()

	src := memory.New()
	output := t.TempDir()

	dst, err := file.New(output)
	if err != nil {
		t.Fatalf("file.New() error = %v", err)
	}

	content1 := []byte("first content\n")
	content2 := []byte("second content\n")
	filePath := "tool"

	layer1 := ocispec.Descriptor{
		MediaType: "application/octet-stream",
		Digest:    digest.FromBytes(content1),
		Size:      int64(len(content1)),
		Annotations: map[string]string{
			ocispec.AnnotationTitle: filePath,
		},
	}

	layer2 := ocispec.Descriptor{
		MediaType: "application/octet-stream",
		Digest:    digest.FromBytes(content2),
		Size:      int64(len(content2)),
		Annotations: map[string]string{
			ocispec.AnnotationTitle: filePath,
		},
	}

	if err := src.Push(ctx, layer1, bytes.NewReader(content1)); err != nil {
		t.Fatalf("Push() layer1 error = %v", err)
	}
	if err := src.Push(ctx, layer2, bytes.NewReader(content2)); err != nil {
		t.Fatalf("Push() layer2 error = %v", err)
	}

	manifest := ocispec.Manifest{
		Versioned: specs.Versioned{
			SchemaVersion: 2,
		},
		MediaType: ocispec.MediaTypeImageManifest,
		Config: ocispec.Descriptor{
			MediaType: ocispec.MediaTypeImageConfig,
			Digest:    ocispec.DescriptorEmptyJSON.Digest,
			Size:      ocispec.DescriptorEmptyJSON.Size,
		},
		Layers: []ocispec.Descriptor{
			layer1,
			layer2,
		},
	}

	manifestBytes, err := json.Marshal(manifest)
	if err != nil {
		t.Fatalf("json.Marshal() error = %v", err)
	}

	manifestDesc := ocispec.Descriptor{
		MediaType: ocispec.MediaTypeImageManifest,
		Digest:    digest.FromBytes(manifestBytes),
		Size:      int64(len(manifestBytes)),
	}

	if err := src.Push(ctx, manifestDesc, bytes.NewReader(manifestBytes)); err != nil {
		t.Fatalf("Push() manifest error = %v", err)
	}
	if err := src.Tag(ctx, manifestDesc, "test"); err != nil {
		t.Fatalf("Tag() error = %v", err)
	}

	cleanup, err := newPullCleanup(output)
	if err != nil {
		t.Fatalf("newPullCleanup() error = %v", err)
	}

	statusHandler := status.NewDiscardHandler()
	metadataHandler := newJSONPullHandler(&bytes.Buffer{}, output)

	po := &pullOptions{
		Target: option.Target{
			Reference: "test",
		},
		output: output,
	}

	_, err = doPull(
		ctx,
		src,
		dst,
		oras.CopyOptions{},
		metadataHandler,
		statusHandler,
		po,
		cleanup,
	)
	if !errors.Is(err, file.ErrDuplicateName) {
		t.Fatalf("doPull() error = %v, want duplicate-name error", err)
	}

	if _, ok := cleanup.created[filepath.Join(output, filePath)]; !ok {
		t.Fatalf("cleanup did not track %q", filePath)
	}
	if cleanupErr := cleanup.cleanup(); cleanupErr != nil {
		t.Fatalf("cleanup() error = %v", cleanupErr)
	}

	if _, err := os.Stat(filepath.Join(output, filePath)); !os.IsNotExist(err) {
		t.Fatalf("partial output exists, want it removed")
	}
}

func TestDoPull_ReportsConfigFile(t *testing.T) {
	t.Run("untitled config", func(t *testing.T) {
		testDoPullReportsConfigFile(t, "")
	})
	t.Run("matching title", func(t *testing.T) {
		testDoPullReportsConfigFile(t, "config.json")
	})
	t.Run("different title", func(t *testing.T) {
		testDoPullReportsConfigFile(t, "original.json")
	})
}

func testDoPullReportsConfigFile(t *testing.T, title string) {
	t.Helper()
	ctx := context.Background()
	src := memory.New()
	output := t.TempDir()
	dst, err := file.New(output)
	if err != nil {
		t.Fatalf("file.New() error = %v", err)
	}

	config := []byte(`{"key":"value"}`)
	configDesc := ocispec.Descriptor{
		MediaType: "application/vnd.test.config",
		Digest:    digest.FromBytes(config),
		Size:      int64(len(config)),
	}
	if title != "" {
		configDesc.Annotations = map[string]string{ocispec.AnnotationTitle: title}
	}
	if err := src.Push(ctx, configDesc, bytes.NewReader(config)); err != nil {
		t.Fatalf("Push() config error = %v", err)
	}
	layer := []byte("test content\n")
	layerDesc := ocispec.Descriptor{
		MediaType: ocispec.MediaTypeImageLayer,
		Digest:    digest.FromBytes(layer),
		Size:      int64(len(layer)),
		Annotations: map[string]string{
			ocispec.AnnotationTitle: "tool",
		},
	}
	if err := src.Push(ctx, layerDesc, bytes.NewReader(layer)); err != nil {
		t.Fatalf("Push() layer error = %v", err)
	}
	manifest := ocispec.Manifest{
		Versioned: specs.Versioned{SchemaVersion: 2},
		MediaType: ocispec.MediaTypeImageManifest,
		Config:    configDesc,
		Layers:    []ocispec.Descriptor{layerDesc},
	}
	manifestBytes, err := json.Marshal(manifest)
	if err != nil {
		t.Fatalf("json.Marshal() error = %v", err)
	}
	manifestDesc := ocispec.Descriptor{
		MediaType: ocispec.MediaTypeImageManifest,
		Digest:    digest.FromBytes(manifestBytes),
		Size:      int64(len(manifestBytes)),
	}
	if err := src.Push(ctx, manifestDesc, bytes.NewReader(manifestBytes)); err != nil {
		t.Fatalf("Push() manifest error = %v", err)
	}
	if err := src.Tag(ctx, manifestDesc, "test"); err != nil {
		t.Fatalf("Tag() error = %v", err)
	}

	cleanup, err := newPullCleanup(output)
	if err != nil {
		t.Fatalf("newPullCleanup() error = %v", err)
	}
	var out bytes.Buffer
	metadataHandler := newJSONPullHandler(&out, "src")
	po := &pullOptions{
		Target:            option.Target{Reference: "test"},
		output:            output,
		manifestConfigRef: "config.json",
	}
	desc, err := doPull(ctx, src, dst, oras.CopyOptions{}, metadataHandler, status.NewDiscardHandler(), po, cleanup)
	if err != nil {
		t.Fatalf("doPull() error = %v", err)
	}
	metadataHandler.OnPulled(&po.Target, desc)
	if err := metadataHandler.Render(); err != nil {
		t.Fatalf("Render() error = %v", err)
	}

	if got, err := os.ReadFile(filepath.Join(output, "config.json")); err != nil || !bytes.Equal(got, config) {
		t.Fatalf("config.json = %q, %v, want %q", got, err, config)
	}
	var pulled struct {
		Files []struct {
			Path      string `json:"path"`
			MediaType string `json:"mediaType"`
		} `json:"files"`
	}
	if err := json.Unmarshal(out.Bytes(), &pulled); err != nil {
		t.Fatalf("json.Unmarshal() error = %v, output = %s", err, out.String())
	}
	got := make(map[string]string)
	for _, f := range pulled.Files {
		if _, ok := got[f.Path]; ok {
			t.Fatalf("file %q reported more than once", f.Path)
		}
		got[f.Path] = f.MediaType
	}
	want := map[string]string{
		filepath.Join(output, "config.json"): configDesc.MediaType,
		filepath.Join(output, "tool"):        layerDesc.MediaType,
	}
	if title != "" {
		configPath := filepath.Join(output, title)
		if got, err := os.ReadFile(configPath); err != nil || !bytes.Equal(got, config) {
			t.Fatalf("%s = %q, %v, want %q", title, got, err, config)
		}
		want[configPath] = configDesc.MediaType
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("pulled files = %v, want %v", got, want)
	}
}

// configIndexOrderHandler holds the first manifest's copy fetch until the
// second manifest has been copied.
type configIndexOrderHandler struct {
	status.DiscardHandler
	first, second digest.Digest
	secondCopied  chan struct{}
	ctx           context.Context
}

func (h configIndexOrderHandler) OnNodeDownloading(desc ocispec.Descriptor) error {
	if desc.Digest == h.first {
		select {
		case <-h.secondCopied:
		case <-h.ctx.Done():
			return h.ctx.Err()
		}
	}
	return nil
}

func (h configIndexOrderHandler) OnNodeDownloaded(desc ocispec.Descriptor) error {
	if desc.Digest == h.second {
		close(h.secondCopied)
	}
	return nil
}

func TestDoPull_ConfigInIndex(t *testing.T) {
	ctx := context.Background()
	src := memory.New()
	push := func(mediaType string, data []byte, annotations map[string]string) ocispec.Descriptor {
		t.Helper()
		desc := ocispec.Descriptor{
			MediaType:   mediaType,
			Digest:      digest.FromBytes(data),
			Size:        int64(len(data)),
			Annotations: annotations,
		}
		if err := src.Push(ctx, desc, bytes.NewReader(data)); err != nil {
			t.Fatalf("Push() error = %v", err)
		}
		return desc
	}
	pushJSON := func(mediaType string, v any) ocispec.Descriptor {
		t.Helper()
		data, err := json.Marshal(v)
		if err != nil {
			t.Fatalf("json.Marshal() error = %v", err)
		}
		return push(mediaType, data, nil)
	}
	configs := map[string][]byte{
		"application/vnd.test.a": []byte(`{"config":"a"}`),
		"application/vnd.test.b": []byte(`{"config":"b"}`),
	}
	manifests := make(map[string]ocispec.Descriptor)
	for _, name := range []string{"a", "b"} {
		configType := "application/vnd.test." + name
		manifests[name] = pushJSON(ocispec.MediaTypeImageManifest, ocispec.Manifest{
			Versioned: specs.Versioned{SchemaVersion: 2},
			MediaType: ocispec.MediaTypeImageManifest,
			Config:    push(configType, configs[configType], nil),
			Layers: []ocispec.Descriptor{
				push(ocispec.MediaTypeImageLayer, []byte(name), map[string]string{ocispec.AnnotationTitle: name + ".txt"}),
			},
		})
	}
	// Titled manifests are fetched by their own workers, without the
	// unnamed-node check fetching them during the index's traversal.
	for name, manifest := range manifests {
		manifest.Annotations = map[string]string{ocispec.AnnotationTitle: name}
		manifests[name] = manifest
	}
	a, b := manifests["a"], manifests["b"]
	pushIndex := func(manifests ...ocispec.Descriptor) ocispec.Descriptor {
		t.Helper()
		return pushJSON(ocispec.MediaTypeImageIndex, ocispec.Index{
			Versioned: specs.Versioned{SchemaVersion: 2},
			MediaType: ocispec.MediaTypeImageIndex,
			Manifests: manifests,
		})
	}
	index := pushIndex(a, b)

	// The bytes of manifest b as an opaque file, unnamed in a layer of the
	// first manifest or named in the index.
	bData, err := content.FetchAll(ctx, src, b)
	if err != nil {
		t.Fatalf("FetchAll() error = %v", err)
	}
	opaque := push("application/octet-stream", bData, nil)
	carrier := pushJSON(ocispec.MediaTypeImageManifest, ocispec.Manifest{
		Versioned: specs.Versioned{SchemaVersion: 2},
		MediaType: ocispec.MediaTypeImageManifest,
		Config:    push("application/vnd.test.carrier", []byte(`{"config":"carrier"}`), nil),
		Layers:    []ocispec.Descriptor{opaque},
	})
	namedOpaque := opaque
	namedOpaque.Annotations = map[string]string{ocispec.AnnotationTitle: "b.json"}
	for _, tt := range []struct {
		name, mediaType string
		want            []byte
		index           ocispec.Descriptor
	}{
		{name: "index order", want: configs["application/vnd.test.a"], index: index},
		{name: "nested index order", want: configs["application/vnd.test.a"], index: pushIndex(pushIndex(a), b)},
		{name: "filter first", mediaType: "application/vnd.test.a", want: configs["application/vnd.test.a"], index: index},
		{name: "filter second", mediaType: "application/vnd.test.b", want: configs["application/vnd.test.b"], index: index},
		{name: "manifest also an unnamed layer", mediaType: "application/vnd.test.b", want: configs["application/vnd.test.b"], index: pushIndex(carrier, b)},
		{name: "manifest also a named file", mediaType: "application/vnd.test.b", want: configs["application/vnd.test.b"], index: pushIndex(namedOpaque, b)},
		{name: "no match", mediaType: "application/vnd.test.missing", index: index},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if err := src.Tag(ctx, tt.index, "index"); err != nil {
				t.Fatalf("Tag() error = %v", err)
			}
			output := t.TempDir()
			dst, err := file.New(output)
			if err != nil {
				t.Fatalf("file.New() error = %v", err)
			}
			cleanup, err := newPullCleanup(output)
			if err != nil {
				t.Fatalf("newPullCleanup() error = %v", err)
			}
			po := &pullOptions{
				Target:            option.Target{Reference: "index"},
				output:            output,
				manifestConfigRef: "config.json",
			}
			copyOpts := oras.CopyOptions{}
			copyOpts.Concurrency = 1
			var handler status.PullHandler = status.NewDiscardHandler()
			ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
			defer cancel()
			if tt.mediaType == "" {
				handler = configIndexOrderHandler{
					first: a.Digest, second: b.Digest,
					secondCopied: make(chan struct{}), ctx: ctx,
				}
				copyOpts.Concurrency = 2
			} else {
				po.manifestConfigRef += ":" + tt.mediaType
			}
			if _, err := doPull(ctx, src, dst, copyOpts, pullMetadataHandler{}, handler, po, cleanup); err != nil {
				t.Fatalf("doPull() error = %v", err)
			}
			got, err := os.ReadFile(filepath.Join(output, "config.json"))
			if tt.want == nil {
				if !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("config.json = %q, %v, want no file", got, err)
				}
			} else if err != nil || !bytes.Equal(got, tt.want) {
				t.Fatalf("config.json = %q, %v, want %q", got, err, tt.want)
			}
		})
	}
}

// configFirstHandler holds the pull of a manifest with an unnamed layer until
// the file named shared.json is being copied.
type configFirstHandler struct {
	metadata.PullHandler
	status.DiscardHandler
	copying chan struct{}
}

func (h configFirstHandler) OnLayerSkipped(ocispec.Descriptor) error {
	select {
	case <-h.copying:
		return nil
	case <-time.After(10 * time.Second):
		return errors.New("shared.json is not being copied")
	}
}

func (h configFirstHandler) OnNodeDownloading(desc ocispec.Descriptor) error {
	if desc.Annotations[ocispec.AnnotationTitle] == "shared.json" {
		close(h.copying)
	}
	return nil
}

// A layer with the same content as the config can be copied first, and content
// is copied only once. The file given by --config-output must be written and reported
// anyway.
func TestDoPull_ConfigSharesContentWithLayer(t *testing.T) {
	ctx := context.Background()
	src := memory.New()
	push := func(mediaType string, data []byte, title string) ocispec.Descriptor {
		t.Helper()
		desc := ocispec.Descriptor{MediaType: mediaType, Digest: digest.FromBytes(data), Size: int64(len(data))}
		if err := src.Push(ctx, desc, bytes.NewReader(data)); err != nil && !errors.Is(err, errdef.ErrAlreadyExists) {
			t.Fatalf("Push() error = %v", err)
		}
		if title != "" {
			desc.Annotations = map[string]string{ocispec.AnnotationTitle: title}
		}
		return desc
	}
	pushJSON := func(mediaType string, v any) ocispec.Descriptor {
		t.Helper()
		data, err := json.Marshal(v)
		if err != nil {
			t.Fatalf("json.Marshal() error = %v", err)
		}
		return push(mediaType, data, "")
	}
	pushManifest := func(config ocispec.Descriptor, layers ...ocispec.Descriptor) ocispec.Descriptor {
		t.Helper()
		return pushJSON(ocispec.MediaTypeImageManifest, ocispec.Manifest{
			Versioned: specs.Versioned{SchemaVersion: 2},
			MediaType: ocispec.MediaTypeImageManifest,
			Config:    config,
			Layers:    layers,
		})
	}

	content := []byte(`{"shared":true}`)
	config := push("application/json", content, "")
	layer := push("application/json", content, "shared.json")
	unnamed := push(ocispec.MediaTypeImageLayer, []byte("unnamed"), "")
	empty := push(ocispec.MediaTypeEmptyJSON, []byte("{}"), "")
	configFirst := pushJSON(ocispec.MediaTypeImageIndex, ocispec.Index{
		Versioned: specs.Versioned{SchemaVersion: 2},
		MediaType: ocispec.MediaTypeImageIndex,
		Manifests: []ocispec.Descriptor{pushManifest(config), pushManifest(empty, layer)},
	})
	for _, tt := range []struct {
		name        string
		root        ocispec.Descriptor
		concurrency int
		configPath  string
		absolute    bool // pass configPath as an absolute path
	}{
		// With one worker, the layer is copied before the config.
		{"same manifest", pushManifest(config, layer), 1, "config.json", false},
		{"same manifest and file", pushManifest(config, layer), 1, "./shared.json", false},
		// The config is copied with the first manifest, before the layer.
		{"config first and same file", configFirst, 1, "./shared.json", false},
		{"config first and same absolute file", configFirst, 1, "shared.json", true},
		// The unnamed layer holds the first manifest until the second one
		// copies the layer.
		{"index", pushJSON(ocispec.MediaTypeImageIndex, ocispec.Index{
			Versioned: specs.Versioned{SchemaVersion: 2},
			MediaType: ocispec.MediaTypeImageIndex,
			Manifests: []ocispec.Descriptor{
				pushManifest(config, unnamed),
				pushManifest(empty, layer),
			},
		}), 2, "config.json", false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if err := src.Tag(ctx, tt.root, "test"); err != nil {
				t.Fatalf("Tag() error = %v", err)
			}
			output := t.TempDir()
			dst, err := file.New(output)
			if err != nil {
				t.Fatalf("file.New() error = %v", err)
			}
			cleanup, err := newPullCleanup(output)
			if err != nil {
				t.Fatalf("newPullCleanup() error = %v", err)
			}
			configPath := tt.configPath
			if tt.absolute {
				configPath = filepath.Join(output, configPath)
			}
			po := &pullOptions{
				Target:            option.Target{Reference: "test"},
				output:            output,
				manifestConfigRef: configPath + ":application/json",
			}
			dst.DisableOverwrite = true // as with --keep-old-files
			copyOpts := oras.CopyOptions{}
			copyOpts.Concurrency = tt.concurrency
			var out bytes.Buffer
			h := configFirstHandler{
				PullHandler: newJSONPullHandler(&out, "src"),
				copying:     make(chan struct{}),
			}
			desc, err := doPull(ctx, src, dst, copyOpts, h, h, po, cleanup)
			if err != nil {
				t.Fatalf("doPull() error = %v", err)
			}
			h.OnPulled(&po.Target, desc)
			if err := h.Render(); err != nil {
				t.Fatalf("Render() error = %v", err)
			}
			want := make(map[string][]string)
			for _, name := range []string{tt.configPath, "shared.json"} {
				path := filepath.Join(output, name)
				if got, err := os.ReadFile(path); err != nil || !bytes.Equal(got, content) {
					t.Errorf("%s = %q, %v, want %q", name, got, err, content)
				}
				// If both names have one path, the name of the layer is listed.
				want[path] = []string{name}
			}
			if got := reportedFiles(t, out.Bytes()); !reflect.DeepEqual(got, want) {
				t.Errorf("reported files = %v, want %v", got, want)
			}
		})
	}
}

// reportedFiles returns the titles listed for each path in the JSON output of a
// pull.
func reportedFiles(t *testing.T, out []byte) map[string][]string {
	t.Helper()
	var pulled struct {
		Files []struct {
			Path        string            `json:"path"`
			Annotations map[string]string `json:"annotations"`
		} `json:"files"`
	}
	if err := json.Unmarshal(out, &pulled); err != nil {
		t.Fatalf("json.Unmarshal() error = %v, output = %s", err, out)
	}
	files := make(map[string][]string)
	for _, f := range pulled.Files {
		files[f.Path] = append(files[f.Path], f.Annotations[ocispec.AnnotationTitle])
	}
	return files
}

// A file referenced by more than one pulled manifest is written once, so it
// is reported once. A different name with the same content is still reported.
func TestDoPull_ReportsSharedFileOnce(t *testing.T) {
	ctx := context.Background()
	src := memory.New()
	output := t.TempDir()
	dst, err := file.New(output)
	if err != nil {
		t.Fatalf("file.New() error = %v", err)
	}

	push := func(desc ocispec.Descriptor, content []byte) {
		t.Helper()
		if err := src.Push(ctx, desc, bytes.NewReader(content)); err != nil {
			t.Fatalf("Push() error = %v", err)
		}
	}
	layer := []byte("test content\n")
	newLayer := func(name string) ocispec.Descriptor {
		return ocispec.Descriptor{
			MediaType:   ocispec.MediaTypeImageLayer,
			Digest:      digest.FromBytes(layer),
			Size:        int64(len(layer)),
			Annotations: map[string]string{ocispec.AnnotationTitle: name},
		}
	}
	tool, toolCopy := newLayer("tool"), newLayer("tool-copy")
	push(tool, layer)
	push(ocispec.DescriptorEmptyJSON, ocispec.DescriptorEmptyJSON.Data)

	var manifests []ocispec.Descriptor
	for _, layers := range [][]ocispec.Descriptor{{tool}, {tool, toolCopy}} {
		manifestBytes, err := json.Marshal(ocispec.Manifest{
			Versioned:    specs.Versioned{SchemaVersion: 2},
			MediaType:    ocispec.MediaTypeImageManifest,
			ArtifactType: "application/vnd.test",
			Config:       ocispec.DescriptorEmptyJSON,
			Layers:       layers,
		})
		if err != nil {
			t.Fatalf("json.Marshal() error = %v", err)
		}
		manifestDesc := ocispec.Descriptor{
			MediaType: ocispec.MediaTypeImageManifest,
			Digest:    digest.FromBytes(manifestBytes),
			Size:      int64(len(manifestBytes)),
		}
		push(manifestDesc, manifestBytes)
		manifests = append(manifests, manifestDesc)
	}
	indexBytes, err := json.Marshal(ocispec.Index{
		Versioned: specs.Versioned{SchemaVersion: 2},
		MediaType: ocispec.MediaTypeImageIndex,
		Manifests: manifests,
	})
	if err != nil {
		t.Fatalf("json.Marshal() error = %v", err)
	}
	indexDesc := ocispec.Descriptor{
		MediaType: ocispec.MediaTypeImageIndex,
		Digest:    digest.FromBytes(indexBytes),
		Size:      int64(len(indexBytes)),
	}
	push(indexDesc, indexBytes)
	if err := src.Tag(ctx, indexDesc, "test"); err != nil {
		t.Fatalf("Tag() error = %v", err)
	}

	cleanup, err := newPullCleanup(output)
	if err != nil {
		t.Fatalf("newPullCleanup() error = %v", err)
	}
	var out bytes.Buffer
	metadataHandler := newJSONPullHandler(&out, "src")
	po := &pullOptions{
		Target: option.Target{Reference: "test"},
		output: output,
	}
	desc, err := doPull(ctx, src, dst, oras.CopyOptions{}, metadataHandler, status.NewDiscardHandler(), po, cleanup)
	if err != nil {
		t.Fatalf("doPull() error = %v", err)
	}
	metadataHandler.OnPulled(&po.Target, desc)
	if err := metadataHandler.Render(); err != nil {
		t.Fatalf("Render() error = %v", err)
	}

	got := reportedFiles(t, out.Bytes())
	want := map[string][]string{
		filepath.Join(output, "tool"):      {"tool"},
		filepath.Join(output, "tool-copy"): {"tool-copy"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("pulled files = %v, want %v", got, want)
	}
}

// layerSkipCounter counts the layers reported as skipped.
type layerSkipCounter struct {
	pullMetadataHandler
	skipped []ocispec.Descriptor
}

func (h *layerSkipCounter) OnLayerSkipped(desc ocispec.Descriptor) error {
	h.skipped = append(h.skipped, desc)
	return nil
}

func TestDoPull_UnnamedConfigIsNotASkippedLayer(t *testing.T) {
	config := []byte(`{"key":"value"}`)
	configDesc := ocispec.Descriptor{
		MediaType: "application/vnd.test.config",
		Digest:    digest.FromBytes(config),
		Size:      int64(len(config)),
	}
	named := []byte("named content\n")
	namedDesc := ocispec.Descriptor{
		MediaType: ocispec.MediaTypeImageLayer,
		Digest:    digest.FromBytes(named),
		Size:      int64(len(named)),
		Annotations: map[string]string{
			ocispec.AnnotationTitle: "named.txt",
		},
	}
	unnamed := []byte("unnamed content\n")
	unnamedDesc := ocispec.Descriptor{
		MediaType: ocispec.MediaTypeImageLayer,
		Digest:    digest.FromBytes(unnamed),
		Size:      int64(len(unnamed)),
	}

	emptyConfigDesc := ocispec.DescriptorEmptyJSON
	emptyConfigDesc.Data = nil

	tests := []struct {
		name        string
		config      ocispec.Descriptor
		layers      []ocispec.Descriptor
		wantSkipped []ocispec.Descriptor
	}{
		{
			name:        "named layers and an unnamed config",
			config:      configDesc,
			layers:      []ocispec.Descriptor{namedDesc},
			wantSkipped: nil,
		},
		{
			name:        "an unnamed layer is still reported",
			config:      configDesc,
			layers:      []ocispec.Descriptor{namedDesc, unnamedDesc},
			wantSkipped: []ocispec.Descriptor{unnamedDesc},
		},
		{
			name:        "an unnamed layer is still reported with an empty config",
			config:      emptyConfigDesc,
			layers:      []ocispec.Descriptor{namedDesc, unnamedDesc},
			wantSkipped: []ocispec.Descriptor{unnamedDesc},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctx := t.Context()
			src := memory.New()
			for _, blob := range []struct {
				desc    ocispec.Descriptor
				content []byte
			}{{configDesc, config}, {emptyConfigDesc, ocispec.DescriptorEmptyJSON.Data}, {namedDesc, named}, {unnamedDesc, unnamed}} {
				if err := src.Push(ctx, blob.desc, bytes.NewReader(blob.content)); err != nil {
					t.Fatalf("Push() error = %v", err)
				}
			}
			manifestBytes, err := json.Marshal(ocispec.Manifest{
				Versioned: specs.Versioned{SchemaVersion: 2},
				MediaType: ocispec.MediaTypeImageManifest,
				Config:    tt.config,
				Layers:    tt.layers,
			})
			if err != nil {
				t.Fatalf("json.Marshal() error = %v", err)
			}
			manifestDesc := ocispec.Descriptor{
				MediaType: ocispec.MediaTypeImageManifest,
				Digest:    digest.FromBytes(manifestBytes),
				Size:      int64(len(manifestBytes)),
			}
			if err := src.Push(ctx, manifestDesc, bytes.NewReader(manifestBytes)); err != nil {
				t.Fatalf("Push() manifest error = %v", err)
			}
			if err := src.Tag(ctx, manifestDesc, "test"); err != nil {
				t.Fatalf("Tag() error = %v", err)
			}

			output := t.TempDir()
			dst, err := file.New(output)
			if err != nil {
				t.Fatalf("file.New() error = %v", err)
			}
			defer dst.Close()
			cleanup, err := newPullCleanup(output)
			if err != nil {
				t.Fatalf("newPullCleanup() error = %v", err)
			}
			handler := &layerSkipCounter{}
			po := &pullOptions{
				Target: option.Target{Reference: "test"},
				output: output,
			}
			if _, err := doPull(ctx, src, dst, oras.CopyOptions{}, handler, status.NewDiscardHandler(), po, cleanup); err != nil {
				t.Fatalf("doPull() error = %v", err)
			}
			if !reflect.DeepEqual(handler.skipped, tt.wantSkipped) {
				t.Fatalf("skipped layers = %v, want %v", handler.skipped, tt.wantSkipped)
			}
			entries, err := os.ReadDir(output)
			if err != nil {
				t.Fatalf("os.ReadDir() error = %v", err)
			}
			var gotFiles []string
			for _, e := range entries {
				gotFiles = append(gotFiles, e.Name())
			}
			if want := []string{"named.txt"}; !reflect.DeepEqual(gotFiles, want) {
				t.Fatalf("output directory contains %v, want %v", gotFiles, want)
			}
		})
	}
}

func TestPullCleanup_PreservesExistingFile(t *testing.T) {
	output := t.TempDir()
	filePath := "tool"
	path := filepath.Join(output, filePath)

	if err := os.WriteFile(path, []byte("existing content\n"), 0o644); err != nil {
		t.Fatalf("os.WriteFile() error = %v", err)
	}

	cleanup, err := newPullCleanup(output)
	if err != nil {
		t.Fatalf("newPullCleanup() error = %v", err)
	}

	cleanup.track(filePath)

	if _, ok := cleanup.created[path]; ok {
		t.Fatalf("cleanup tracked pre-existing file %q", filePath)
	}

	if err := cleanup.cleanup(); err != nil {
		t.Fatalf("cleanup() error = %v", err)
	}

	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("os.ReadFile() error = %v", err)
	}

	if string(got) != "existing content\n" {
		t.Fatalf("existing file changed: got %q", got)
	}
}

func TestPullCleanup_TrackRoot(t *testing.T) {
	cleanup, err := newPullCleanup(t.TempDir())
	if err != nil {
		t.Fatalf("newPullCleanup() error = %v", err)
	}

	cleanup.track(".")

	if len(cleanup.created) != 0 {
		t.Fatalf("cleanup.created = %v, want empty", cleanup.created)
	}
}

// Test_restoreDirectory_symlinkEscape verifies that directory restoration
// cannot escape the output directory through an existing symlink. A lexical
// containment check alone is not enough: os.MkdirAll follows symlinks, so an
// output directory containing "link" pointing elsewhere would let an artifact
// with directory path "link/empty" create directories outside the output
// directory. This mirrors the symlink-aware check the file store applies to
// file writes.
func Test_restoreDirectory_symlinkEscape(t *testing.T) {
	srcDir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(srcDir, "link", "empty"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(srcDir, "a.txt"), []byte("a"), 0600); err != nil {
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

	outsideDir := t.TempDir()
	outDir := t.TempDir()
	if err := os.Symlink(outsideDir, filepath.Join(outDir, "link")); err != nil {
		t.Skipf("symlinks not supported: %v", err)
	}

	err := runPullCmd(t, "--oci-layout", layoutDir+":v1", "-o", outDir)
	if err == nil || !errors.Is(err, file.ErrPathTraversalDisallowed) {
		t.Fatalf("got error %v, want %v", err, file.ErrPathTraversalDisallowed)
	}
	if _, statErr := os.Stat(filepath.Join(outsideDir, "empty")); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("directory escaped the output directory: stat outside/empty = %v", statErr)
	}
}

// Test_restoreDirectory_relativeOutputInternalSymlink verifies that a safe
// symlink inside the output directory does not trip the escape check when the
// output path is relative (the default "."). checkDirectoryEscape used to
// compare a relative resolved base against an absolute resolved target, so
// filepath.Rel failed and the pull was rejected as path traversal.
func Test_restoreDirectory_relativeOutputInternalSymlink(t *testing.T) {
	srcDir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(srcDir, "link", "empty"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(srcDir, "a.txt"), []byte("a"), 0600); err != nil {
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
	if err := os.Mkdir(filepath.Join(outDir, "real"), 0755); err != nil {
		t.Fatal(err)
	}
	// absolute symlink target that stays inside the output directory
	if err := os.Symlink(filepath.Join(outDir, "real"), filepath.Join(outDir, "link")); err != nil {
		t.Skipf("symlinks not supported: %v", err)
	}

	// pull with the default relative output "." from inside the output directory
	t.Chdir(outDir)
	if err := runPullCmd(t, "--oci-layout", layoutDir+":v1"); err != nil {
		t.Fatalf("pull with relative output: %v", err)
	}
	info, err := os.Stat(filepath.Join(outDir, "real", "empty"))
	if err != nil || !info.IsDir() {
		t.Fatalf("expected empty directory restored through internal symlink: %v", err)
	}
}

// pushUnpackableLayout pushes a directory as one layer annotated for unpacking.
// The file is zeros, so the gzip layer is far smaller than the unpacked tree.
func pushUnpackableLayout(t *testing.T) (layout string, payload []byte) {
	t.Helper()
	work := t.TempDir()
	if err := os.Mkdir(filepath.Join(work, "payload"), 0o755); err != nil {
		t.Fatal(err)
	}
	payload = bytes.Repeat([]byte{0}, 64<<10)
	if err := os.WriteFile(filepath.Join(work, "payload", "file"), payload, 0o644); err != nil {
		t.Fatal(err)
	}
	layout = filepath.Join(work, "layout")
	t.Chdir(work)
	if err := runPushCmd(t, "--oci-layout", layout+":v1", "payload"); err != nil {
		t.Fatalf("push: %v", err)
	}
	return layout, payload
}

// TestPull_unrelatedSizeLimitDoesNotNameUnpackFlag checks that a size failure
// from another cap is not reported as --max-unpack-size. The manifest is
// larger than the file store's 4 MiB fallback limit, which uses the same
// ErrSizeExceedsLimit sentinel as unpacking. The check covers the default
// and a flag that is actually set.
func TestPull_unrelatedSizeLimitDoesNotNameUnpackFlag(t *testing.T) {
	ctx := context.Background()
	layout := t.TempDir()
	store, err := oci.New(layout)
	if err != nil {
		t.Fatal(err)
	}
	desc, err := oras.PackManifest(ctx, store, oras.PackManifestVersion1_1, "application/example", oras.PackManifestOptions{
		ManifestAnnotations: map[string]string{
			"big": strings.Repeat("a", 4<<20),
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if desc.Size <= 4<<20 {
		t.Fatalf("manifest size = %d, want it over the 4 MiB fallback limit", desc.Size)
	}
	if err := store.Tag(ctx, desc, "v1"); err != nil {
		t.Fatal(err)
	}

	for _, tt := range []struct {
		name  string
		limit string
	}{
		{name: "flag unset"},
		{name: "flag set", limit: "10GiB"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			args := []string{"--oci-layout", layout + ":v1", "-o", t.TempDir()}
			if tt.limit != "" {
				args = append([]string{"--max-unpack-size", tt.limit}, args...)
			}
			err := runPullCmd(t, args...)
			if err == nil || !errors.Is(err, errdef.ErrSizeExceedsLimit) {
				t.Fatalf("got %v, want %v", err, errdef.ErrSizeExceedsLimit)
			}
			if strings.Contains(err.Error(), "--max-unpack-size") {
				t.Fatalf("unrelated size error names --max-unpack-size: %v", err)
			}
		})
	}
}

func TestPullCmd_configOutput(t *testing.T) {
	layout := newStreamLayout(t)
	args := layout.tag(layout.image("amd64", layout.push("text/plain", "hello.txt", "hello")))
	const want = `{"architecture":"amd64","os":"linux"}`

	for _, flag := range []string{"--config-output", "--config"} {
		t.Run(flag, func(t *testing.T) {
			output := t.TempDir()
			if err := runPullCmd(t, append([]string{flag, "saved.json", "--output", output}, args...)...); err != nil {
				t.Fatal(err)
			}
			got, err := os.ReadFile(filepath.Join(output, "saved.json"))
			if err != nil {
				t.Fatal(err)
			}
			if string(got) != want {
				t.Errorf("config = %s, want %s", got, want)
			}
		})
	}

	err := runPullCmd(t, append([]string{"--config-output", "a.json", "--config", "b.json", "--output", t.TempDir()}, args...)...)
	if err == nil || !strings.Contains(err.Error(), "--config-output, --config cannot be used at the same time") {
		t.Errorf("got %v, want an error that names both flags", err)
	}

	flags := pullCmd().Flags()
	if got := flags.Lookup("config").Deprecated; !strings.Contains(got, "--config-output") {
		t.Errorf("--config deprecation = %q, want it to name --config-output", got)
	}
	if got := flags.Lookup("config-output").Deprecated; got != "" {
		t.Errorf("--config-output is deprecated: %q", got)
	}
}

func TestPullCmd_invalidMaxUnpackSize(t *testing.T) {
	err := runPullCmd(t, "--max-unpack-size", "nope", "--oci-layout", "layout:v1")
	if err == nil || !strings.Contains(err.Error(), "--max-unpack-size") {
		t.Fatalf("got %v, want an error that names --max-unpack-size", err)
	}
}

func TestPull_maxUnpackSize(t *testing.T) {
	layout, payload := pushUnpackableLayout(t)

	pull := func(t *testing.T, limit string) (string, error) {
		t.Helper()
		out := filepath.Join(t.TempDir(), "out")
		args := []string{"--oci-layout", layout + ":v1", "-o", out}
		if limit != "" {
			args = append([]string{"--max-unpack-size", limit}, args...)
		}
		return out, runPullCmd(t, args...)
	}

	t.Run("over the limit", func(t *testing.T) {
		out, err := pull(t, "1KiB")
		if err == nil || !errors.Is(err, errdef.ErrSizeExceedsLimit) {
			t.Fatalf("got %v, want %v", err, errdef.ErrSizeExceedsLimit)
		}
		if !strings.Contains(err.Error(), "--max-unpack-size") {
			t.Fatalf("error %q does not name --max-unpack-size", err)
		}
		entries, readErr := os.ReadDir(out)
		if readErr != nil {
			t.Fatal(readErr)
		}
		if len(entries) != 0 {
			t.Fatalf("partial output remains: %v", entries)
		}
	})

	t.Run("under the limit", func(t *testing.T) {
		out, err := pull(t, "1MiB")
		if err != nil {
			t.Fatalf("pull: %v", err)
		}
		got, err := os.ReadFile(filepath.Join(out, "payload", "file"))
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(got, payload) {
			t.Fatalf("unpacked %d bytes, want %d", len(got), len(payload))
		}
	})

	t.Run("default unlimited", func(t *testing.T) {
		out, err := pull(t, "")
		if err != nil {
			t.Fatalf("pull: %v", err)
		}
		got, err := os.ReadFile(filepath.Join(out, "payload", "file"))
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(got, payload) {
			t.Fatalf("unpacked %d bytes, want %d", len(got), len(payload))
		}
	})
}

// TestPull_formattedPathOfLegacyDirectory pulls a directory whose layer carries
// only the unpack annotations written by ORAS CLI 1.3 and earlier. The file
// store unpacks it, so the formatted output must report it as a directory,
// with a trailing separator, as it does for a directory pushed today.
func TestPull_formattedPathOfLegacyDirectory(t *testing.T) {
	layout, _ := pushUnpackableLayout(t)
	ctx := context.Background()
	store, err := oci.New(layout)
	if err != nil {
		t.Fatal(err)
	}
	desc, content, err := oras.FetchBytes(ctx, store, "v1", oras.DefaultFetchBytesOptions)
	if err != nil {
		t.Fatal(err)
	}
	var manifest ocispec.Manifest
	if err := json.Unmarshal(content, &manifest); err != nil {
		t.Fatal(err)
	}
	for _, layer := range manifest.Layers {
		delete(layer.Annotations, file.AnnotationUnpack)
		delete(layer.Annotations, file.AnnotationDigest)
		if layer.Annotations[file.AnnotationUnpackLegacy] != "true" { //nolint:staticcheck
			t.Fatalf("layer annotations = %v, want the legacy unpack annotation", layer.Annotations)
		}
	}
	legacy, err := json.Marshal(manifest)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := oras.TagBytes(ctx, store, desc.MediaType, legacy, "legacy"); err != nil {
		t.Fatal(err)
	}

	for _, tag := range []string{"v1", "legacy"} {
		t.Run(tag, func(t *testing.T) {
			out := filepath.Join(t.TempDir(), "out")
			var stdout strings.Builder
			cmd := pullCmd()
			cmd.SetArgs([]string{"--oci-layout", layout + ":" + tag, "-o", out,
				"--format", "go-template={{range .files}}{{.path}}{{println}}{{end}}"})
			cmd.SetOut(&stdout)
			cmd.SetErr(&strings.Builder{})
			cmd.SetContext(ctx)
			if err := cmd.Execute(); err != nil {
				t.Fatalf("pull: %v", err)
			}
			if info, err := os.Stat(filepath.Join(out, "payload")); err != nil || !info.IsDir() {
				t.Fatalf("payload was not unpacked into a directory: %v", err)
			}
			want := filepath.Join(out, "payload") + string(filepath.Separator) + "\n"
			if got := stdout.String(); got != want {
				t.Fatalf("pulled paths = %q, want %q", got, want)
			}
		})
	}
}

func TestPullCleanup_SymlinkedParent(t *testing.T) {
	tests := []struct {
		name string
		// victim returns the directory the symlink will point to and the
		// relative or absolute link target to use.
		victim func(t *testing.T, output string) (dir, link string)
	}{
		{
			name: "link outside the output directory",
			victim: func(t *testing.T, _ string) (string, string) {
				t.Helper()
				dir := t.TempDir()
				return dir, dir
			},
		},
		{
			name: "link inside the output directory",
			victim: func(t *testing.T, output string) (string, string) {
				t.Helper()
				dir := filepath.Join(output, "keep")
				if err := os.Mkdir(dir, 0o755); err != nil {
					t.Fatal(err)
				}
				return dir, "../keep"
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			output := t.TempDir()
			victimDir, link := tt.victim(t, output)
			victim := filepath.Join(victimDir, "secret")
			if err := os.Mkdir(victim, 0o755); err != nil {
				t.Fatal(err)
			}

			cleanup, err := newPullCleanup(output)
			if err != nil {
				t.Fatalf("newPullCleanup() error = %v", err)
			}
			// an earlier layer unpacked a/x as a real directory, so only
			// a/x/secret is new when it is tracked
			if err := os.MkdirAll(filepath.Join(output, "a", "x"), 0o755); err != nil {
				t.Fatal(err)
			}
			cleanup.track(filepath.Join("a", "x", "secret"))
			if _, ok := cleanup.created[filepath.Join(output, "a", "x", "secret")]; !ok {
				t.Fatalf("created = %v, want a/x/secret tracked", cleanup.created)
			}

			// a later layer replaces a/x with a symlink
			if err := os.Remove(filepath.Join(output, "a", "x")); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(link, filepath.Join(output, "a", "x")); err != nil {
				t.Skipf("symlink not supported: %v", err)
			}

			if err := cleanup.cleanup(); err != nil {
				t.Fatalf("cleanup() error = %v", err)
			}
			if _, err := os.Stat(victim); err != nil {
				t.Fatalf("cleanup removed %q through a symlinked parent: %v", victim, err)
			}
		})
	}
}

func TestPullCleanup_RemovesCreatedPaths(t *testing.T) {
	output := t.TempDir()
	cleanup, err := newPullCleanup(output)
	if err != nil {
		t.Fatalf("newPullCleanup() error = %v", err)
	}
	cleanup.track(filepath.Join("a", "b", "c.txt"))
	cleanup.track("d.txt")
	if err := os.MkdirAll(filepath.Join(output, "a", "b"), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{filepath.Join("a", "b", "c.txt"), "d.txt"} {
		if err := os.WriteFile(filepath.Join(output, name), []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(output, "existing.txt"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}

	if err := cleanup.cleanup(); err != nil {
		t.Fatalf("cleanup() error = %v", err)
	}
	for _, name := range []string{"a", "d.txt"} {
		if _, err := os.Lstat(filepath.Join(output, name)); !os.IsNotExist(err) {
			t.Fatalf("%q exists after cleanup, want removed", name)
		}
	}
	if _, err := os.Stat(filepath.Join(output, "existing.txt")); err != nil {
		t.Fatalf("cleanup removed a file it did not create: %v", err)
	}
}

func TestPullCleanup_MissingOutput(t *testing.T) {
	output := filepath.Join(t.TempDir(), "missing")
	cleanup, err := newPullCleanup(output)
	if err != nil {
		t.Fatalf("newPullCleanup() error = %v", err)
	}
	cleanup.track("a.txt")
	if err := cleanup.cleanup(); err != nil {
		t.Fatalf("cleanup() error = %v, want nil", err)
	}
}
