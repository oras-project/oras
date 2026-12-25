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
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/opencontainers/go-digest"
	"github.com/opencontainers/image-spec/specs-go"
	ocispec "github.com/opencontainers/image-spec/specs-go/v1"
	"github.com/oras-project/oras-go/v3"
	"github.com/oras-project/oras-go/v3/content"
	"github.com/oras-project/oras-go/v3/content/oci"
	"github.com/oras-project/oras-go/v3/registry/remote"
	"oras.land/oras/cmd/oras/internal/display/metadata/model"
	"oras.land/oras/cmd/oras/internal/display/status"
)

func mustMarshal(t *testing.T, v any) []byte {
	t.Helper()
	data, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

// summaryFixture is an OCI layout holding an index tagged "v1" with three
// platforms. The amd64 manifest has a referrer, which has a referrer itself.
type summaryFixture struct {
	path     string
	index    ocispec.Descriptor
	amd64    ocispec.Descriptor
	configs  int64 // size of the image configs
	layers   int64 // size of the image layers
	manifest int64 // size of the image manifests
	// size of the referrers, including the blobs only they reference
	referrers int64
}

func newSummaryFixture(t *testing.T) summaryFixture {
	t.Helper()
	ctx := context.Background()
	f := summaryFixture{path: filepath.Join(t.TempDir(), "src")}
	store, err := oci.New(f.path)
	if err != nil {
		t.Fatal(err)
	}
	push := func(mediaType string, blob []byte) ocispec.Descriptor {
		desc, err := oras.PushBytes(ctx, store, mediaType, blob)
		if err != nil {
			t.Fatal(err)
		}
		return desc
	}

	shared := push(ocispec.MediaTypeImageLayer, []byte("shared layer"))
	f.layers = shared.Size
	index := ocispec.Index{Versioned: specs.Versioned{SchemaVersion: 2}, MediaType: ocispec.MediaTypeImageIndex}
	for _, arch := range []string{"amd64", "arm64", "s390x"} {
		config := push(ocispec.MediaTypeImageConfig, []byte(`{"os":"linux","architecture":"`+arch+`"}`))
		layer := push(ocispec.MediaTypeImageLayer, []byte("layer for "+arch))
		manifest := push(ocispec.MediaTypeImageManifest, mustMarshal(t, ocispec.Manifest{
			Versioned: specs.Versioned{SchemaVersion: 2},
			MediaType: ocispec.MediaTypeImageManifest,
			Config:    config,
			Layers:    []ocispec.Descriptor{shared, layer},
		}))
		f.configs += config.Size
		f.layers += layer.Size
		f.manifest += manifest.Size
		manifest.Platform = &ocispec.Platform{OS: "linux", Architecture: arch}
		index.Manifests = append(index.Manifests, manifest)
	}
	f.amd64 = index.Manifests[0]
	f.index = push(ocispec.MediaTypeImageIndex, mustMarshal(t, index))
	if err := store.Tag(ctx, f.index, "v1"); err != nil {
		t.Fatal(err)
	}

	// Both referrers use the same empty config blob.
	empty := push(ocispec.MediaTypeEmptyJSON, []byte("{}"))
	f.referrers = empty.Size
	subject := content.NewDescriptorFromBytes(f.amd64.MediaType, nil)
	subject.Digest, subject.Size = f.amd64.Digest, f.amd64.Size
	for _, name := range []string{"sbom", "signature"} {
		layer := push("application/octet-stream", []byte(name))
		referrer := push(ocispec.MediaTypeImageManifest, mustMarshal(t, ocispec.Manifest{
			Versioned:    specs.Versioned{SchemaVersion: 2},
			MediaType:    ocispec.MediaTypeImageManifest,
			ArtifactType: "application/" + name,
			Config:       empty,
			Layers:       []ocispec.Descriptor{layer},
			Subject:      &subject,
		}))
		f.referrers += layer.Size + referrer.Size
		subject = referrer
	}
	return f
}

// runCopyCommand runs the cp command between OCI layouts, and returns its
// standard output.
func runCopyCommand(t *testing.T, args ...string) string {
	t.Helper()
	cmd := copyCmd()
	cmd.SetContext(context.Background())
	var stdout bytes.Buffer
	cmd.SetOut(&stdout)
	cmd.SetErr(&bytes.Buffer{})
	cmd.SetArgs(append([]string{"--from-oci-layout", "--to-oci-layout", "--no-tty"}, args...))
	if err := cmd.Execute(); err != nil {
		t.Fatalf("cp %v error = %v", args, err)
	}
	return stdout.String()
}

var (
	spacesPattern = regexp.MustCompile(`\s+`)
	sizePattern   = regexp.MustCompile(` \([\d.]+ K?B\)$`)
)

// summaryLines returns the lines of the summary but the duration. The summary
// must be followed by only the Copied and Digest lines.
func summaryLines(t *testing.T, stdout string) []string {
	t.Helper()
	_, summary, ok := strings.Cut(stdout, "Summary:\n")
	if !ok {
		t.Fatalf("no summary in standard output %q", stdout)
	}
	lines := strings.Split(strings.TrimSpace(summary), "\n")
	n := len(lines) - 2
	if n < 0 || !strings.HasPrefix(lines[n], "Copied ") || !strings.HasPrefix(lines[n+1], "Digest: sha256:") {
		t.Fatalf("standard output %q does not end with the Copied and Digest lines", stdout)
	}
	lines = lines[:n]
	for i := range lines {
		lines[i] = spacesPattern.ReplaceAllString(strings.TrimSpace(lines[i]), " ")
	}
	withoutDuration := slices.DeleteFunc(slices.Clone(lines), func(line string) bool {
		return strings.HasPrefix(line, "Duration: ")
	})
	if len(withoutDuration) != len(lines)-1 {
		t.Fatalf("want one duration in summary %q", summary)
	}
	return withoutDuration
}

func Test_copyCmd_summary(t *testing.T) {
	f := newSummaryFixture(t)
	from := "[oci-layout] " + f.path + ":v1"
	tests := []struct {
		name   string
		flags  []string
		dstRef string
		before []string // flags of an earlier copy to the same destination
		want   []string
	}{
		{
			name:   "index",
			dstRef: ":v1",
			want:   []string{"Copied: 4 manifests, 7 blobs"},
		},
		{
			name: "no destination tag",
			want: []string{"Copied: 4 manifests, 7 blobs"},
		},
		{
			name:   "include referrers",
			flags:  []string{"--include-referrers"},
			dstRef: ":v1",
			want:   []string{"Copied: 4 manifests, 7 blobs", "Referrers: 2 manifests, 3 blobs"},
		},
		{
			name:  "referrers only",
			flags: []string{"--referrers-only"},
			want:  []string{"Referrers: 2 manifests, 3 blobs"},
		},
		{
			name:   "one platform",
			flags:  []string{"--platform", "linux/amd64"},
			dstRef: ":v1",
			want:   []string{"Copied: 1 manifest, 3 blobs"},
		},
		{
			name:   "all platforms",
			flags:  []string{"--platform", "linux/amd64,linux/arm64,linux/s390x"},
			dstRef: ":v1",
			want:   []string{"Copied: 4 manifests, 7 blobs"},
		},
		{
			name:   "subset of platforms",
			flags:  []string{"--platform", "linux/amd64,linux/arm64"},
			dstRef: ":v1",
			want:   []string{"Copied: 3 manifests, 5 blobs"},
		},
		{
			name:   "subset of platforms with referrers",
			flags:  []string{"--platform", "linux/amd64,linux/arm64", "--include-referrers"},
			dstRef: ":v1",
			want:   []string{"Copied: 3 manifests, 5 blobs", "Referrers: 2 manifests, 3 blobs"},
		},
		{
			name:   "no referrers to include",
			flags:  []string{"--platform", "linux/arm64", "--include-referrers"},
			dstRef: ":v1",
			want:   []string{"Copied: 1 manifest, 3 blobs", "Referrers: 0 manifests, 0 blobs"},
		},
		{
			name:  "referrers only without referrers",
			flags: []string{"--platform", "linux/arm64", "--referrers-only"},
			want:  []string{"Referrers: 0 manifests, 0 blobs"},
		},
		{
			name:   "artifact exists without its referrers",
			flags:  []string{"--include-referrers"},
			dstRef: ":v1",
			before: []string{},
			// Both the index and the subject of the referrer exist.
			want: []string{"Copied: 0 manifests, 0 blobs", "Referrers: 2 manifests, 3 blobs", "Exists: 2 manifests (their content is not counted)"},
		},
		{
			name:   "everything exists",
			dstRef: ":v1",
			before: []string{},
			want:   []string{"Copied: 0 manifests, 0 blobs", "Exists: 1 manifest (its content is not counted)"},
		},
		{
			name:   "one platform exists",
			dstRef: ":v1",
			before: []string{"--platform", "linux/amd64"},
			// The shared layer is found through the other manifests.
			want: []string{"Copied: 3 manifests, 4 blobs", "Exists: 1 manifest (its content is not counted), 1 blob"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dst := filepath.Join(t.TempDir(), "dst") + tt.dstRef
			if tt.before != nil {
				runCopyCommand(t, append(tt.before, f.path+":v1", dst)...)
			}
			stdout := runCopyCommand(t, append(tt.flags, f.path+":v1", dst)...)

			lines := summaryLines(t, stdout)
			for i, line := range lines {
				// sizes are checked by Test_doCopy_summary
				lines[i] = sizePattern.ReplaceAllString(line, "")
			}
			want := append(tt.want, "Source: "+from, "Destination: [oci-layout] "+dst)
			if !slices.Equal(lines, want) {
				t.Errorf("summary = %q, want %q", lines, want)
			}

			if copied := "\nCopied " + from + " => [oci-layout] " + dst + "\nDigest: "; !strings.Contains(stdout, copied) {
				t.Errorf("standard output %q does not contain %q", stdout, copied)
			}
		})
	}
}

// Test_copyCmd_summaryMissingArtifact copies an artifact whose referrers are
// already at the destination. The artifact is not copied then, and the summary
// must not claim that it exists.
func Test_copyCmd_summaryMissingArtifact(t *testing.T) {
	f := newSummaryFixture(t)
	dst := filepath.Join(t.TempDir(), "dst")
	src := f.path + "@" + f.amd64.Digest.String()
	runCopyCommand(t, "--referrers-only", src, dst)
	stdout := runCopyCommand(t, "--include-referrers", src, dst)
	// The one existing manifest is the outermost referrer.
	if got, want := summaryLines(t, stdout)[2], "Exists: 1 manifest (its content is not counted)"; got != want {
		t.Errorf("summary line = %q, want %q", got, want)
	}
}

func Test_doCopy_summary(t *testing.T) {
	f := newSummaryFixture(t)
	src, err := oci.New(f.path)
	if err != nil {
		t.Fatal(err)
	}
	dst, err := oci.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	opts := &copyOptions{recursive: true}
	opts.From.Reference = "v1"
	opts.To.Reference = "v1"
	handler := discardCopyHandler{DiscardHandler: status.NewDiscardHandler()}
	desc, got, err := doCopy(context.Background(), handler, src, dst, opts)
	if err != nil {
		t.Fatal(err)
	}
	if desc.Digest != f.index.Digest {
		t.Errorf("doCopy() digest = %s, want %s", desc.Digest, f.index.Digest)
	}
	if got.Duration <= 0 {
		t.Errorf("duration = %v, want a positive duration", got.Duration)
	}
	got.Duration = 0
	want := model.CopySummary{
		ArtifactRequested:  true,
		ReferrersRequested: true,
		Copied:             model.CopyCount{Manifests: 4, Blobs: 7, Bytes: f.index.Size + f.manifest + f.configs + f.layers},
		Referrers:          model.CopyCount{Manifests: 2, Blobs: 3, Bytes: f.referrers},
	}
	if got != want {
		t.Errorf("summary = %+v, want %+v", got, want)
	}
}

// Test_doCopy_summaryResetOnMountFallback mounts one blob and is denied mounting
// the other, so that the copy starts over with a blob already mounted.
func Test_doCopy_summaryResetOnMountFallback(t *testing.T) {
	config := content.NewDescriptorFromBytes(ocispec.MediaTypeImageConfig, []byte("{}"))
	layer := content.NewDescriptorFromBytes(ocispec.MediaTypeImageLayer, []byte("layer"))
	manifestBytes := mustMarshal(t, ocispec.Manifest{
		Versioned: specs.Versioned{SchemaVersion: 2},
		MediaType: ocispec.MediaTypeImageManifest,
		Config:    config,
		Layers:    []ocispec.Descriptor{layer},
	})
	manifest := content.NewDescriptorFromBytes(ocispec.MediaTypeImageManifest, manifestBytes)

	var configMounted atomic.Bool
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mount := r.URL.Query().Get("mount")
		switch {
		case r.URL.Path == "/v2/src/manifests/"+manifest.Digest.String():
			w.Header().Set("Content-Type", manifest.MediaType)
			w.Header().Set("Content-Length", strconv.Itoa(len(manifestBytes)))
			if r.Method == http.MethodGet {
				_, _ = w.Write(manifestBytes)
			}
		case r.URL.Path == "/v2/src/blobs/"+layer.Digest.String() && r.Method == http.MethodGet:
			_, _ = w.Write([]byte("layer"))
		case r.URL.Path == "/v2/dst/blobs/"+config.Digest.String() && r.Method == http.MethodHead && configMounted.Load():
			w.Header().Set("Content-Length", strconv.FormatInt(config.Size, 10))
		case r.Method == http.MethodHead:
			w.WriteHeader(http.StatusNotFound)
		case r.Method == http.MethodPost && mount == config.Digest.String():
			configMounted.Store(true)
			w.Header().Set("Location", "/v2/dst/blobs/"+mount)
			w.WriteHeader(http.StatusCreated)
		case r.Method == http.MethodPost && mount != "":
			w.WriteHeader(http.StatusForbidden)
		case r.Method == http.MethodPost:
			w.Header().Set("Location", "/v2/dst/blobs/uploads/session")
			w.WriteHeader(http.StatusAccepted)
		case r.Method == http.MethodPut:
			w.WriteHeader(http.StatusCreated)
		default:
			w.WriteHeader(http.StatusNotAcceptable)
		}
	}))
	defer ts.Close()

	newRepository := func(name string) *remote.Repository {
		repo, err := remote.NewRepository(strings.TrimPrefix(ts.URL, "http://") + "/" + name)
		if err != nil {
			t.Fatal(err)
		}
		repo.Registry.PlainHTTP = true
		return repo
	}
	opts := &copyOptions{}
	opts.Concurrency.Concurrency = 1 // copy the config before the layer
	opts.From.Reference = manifest.Digest.String()
	handler := discardCopyHandler{DiscardHandler: status.NewDiscardHandler()}
	_, got, err := doCopy(context.Background(), handler, newRepository("src"), newRepository("dst"), opts)
	if err != nil {
		t.Fatal(err)
	}
	if !configMounted.Load() {
		t.Fatal("the config was not mounted before the fallback")
	}
	got.Duration = 0
	want := model.CopySummary{
		ArtifactRequested: true,
		Copied:            model.CopyCount{Manifests: 1, Blobs: 1, Bytes: manifest.Size + layer.Size},
		Existing:          model.CopyCount{Blobs: 1, Bytes: config.Size},
	}
	if got != want {
		t.Errorf("summary = %+v, want %+v", got, want)
	}
}

func Test_copyCounter(t *testing.T) {
	newDesc := func(mediaType, body string) ocispec.Descriptor {
		return content.NewDescriptorFromBytes(mediaType, []byte(body))
	}
	ctx := context.Background()
	root := newDesc(ocispec.MediaTypeImageManifest, "root")
	blob := newDesc(ocispec.MediaTypeImageLayer, "blob")
	newCounter := func() *copyCounter {
		return newCopyCounter(discardCopyHandler{DiscardHandler: status.NewDiscardHandler()})
	}
	summarize := func(c *copyCounter, referrersOnly bool) model.CopySummary {
		summary := c.summarize(root, &copyOptions{referrersOnly: referrersOnly})
		summary.Duration = 0
		return summary
	}

	t.Run("unreported root exists only if tagged", func(t *testing.T) {
		existing := model.CopyCount{Manifests: 1, Bytes: root.Size}
		for _, tt := range []struct {
			reference string
			recursive bool
			want      model.CopyCount
		}{
			{reference: "v1", want: existing},
			{reference: "v1", recursive: true, want: existing},
			{reference: root.Digest.String(), want: existing},
			{reference: root.Digest.String(), recursive: true},
			{reference: "", recursive: true},
		} {
			opts := &copyOptions{recursive: tt.recursive}
			opts.To.Reference = tt.reference
			if got := newCounter().summarize(root, opts).Existing; got != tt.want {
				t.Errorf("existing with reference %q and recursive %t = %+v, want %+v", tt.reference, tt.recursive, got, tt.want)
			}
		}
	})
	t.Run("root is not reported when only copying referrers", func(t *testing.T) {
		if got := summarize(newCounter(), true); got != (model.CopySummary{ReferrersRequested: true}) {
			t.Errorf("summary = %+v, want an empty summary", got)
		}
	})
	t.Run("content copied then found counts as copied", func(t *testing.T) {
		c := newCounter()
		c.successors[root.Digest] = []digest.Digest{blob.Digest}
		_ = c.PostCopy(ctx, blob)
		_ = c.OnCopySkipped(ctx, blob)
		_ = c.PostCopy(ctx, root)
		want := model.CopySummary{ArtifactRequested: true, Copied: model.CopyCount{Manifests: 1, Blobs: 1, Bytes: root.Size + blob.Size}}
		if got := summarize(c, false); got != want {
			t.Errorf("summary = %+v, want %+v", got, want)
		}
	})
	t.Run("reset drops the records and restarts the timer", func(t *testing.T) {
		c := newCounter()
		_ = c.PostCopy(ctx, blob)
		start := c.start.Add(-1)
		c.start = start
		c.reset()
		if !c.start.After(start) {
			t.Error("reset() did not restart the timer")
		}
		if got := summarize(c, true); got != (model.CopySummary{ReferrersRequested: true}) {
			t.Errorf("summary = %+v, want an empty summary", got)
		}
	})
	t.Run("concurrent events", func(t *testing.T) {
		c := newCounter()
		var wg sync.WaitGroup
		for i := range 100 {
			wg.Add(1)
			go func() {
				defer wg.Done()
				_ = c.OnMounted(ctx, newDesc(ocispec.MediaTypeImageLayer, strings.Repeat("x", i+1)))
			}()
		}
		wg.Wait()
		want := model.CopySummary{ReferrersRequested: true, Mounted: model.CopyCount{Blobs: 100, Bytes: 5050}}
		if got := summarize(c, true); got != want {
			t.Errorf("summary = %+v, want %+v", got, want)
		}
	})
}
