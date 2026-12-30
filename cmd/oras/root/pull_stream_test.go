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
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/opencontainers/image-spec/specs-go"
	ocispec "github.com/opencontainers/image-spec/specs-go/v1"
	"github.com/oras-project/oras-go/v3"
	"github.com/oras-project/oras-go/v3/content"
	"github.com/oras-project/oras-go/v3/content/oci"
	"oras.land/oras/internal/docker"
)

func runPullStreamCmd(t *testing.T, args ...string) (stdout, stderr string, err error) {
	t.Helper()
	var out, errOut bytes.Buffer
	cmd := pullCmd()
	cmd.SetArgs(append([]string{"--output", "-"}, args...))
	cmd.SetOut(&out)
	cmd.SetErr(&errOut)
	cmd.SilenceErrors = true
	cmd.SilenceUsage = true
	cmd.SetContext(context.Background())
	err = cmd.Execute()
	return out.String(), errOut.String(), err
}

// streamLayout is an OCI image layout to pull from.
type streamLayout struct {
	t     *testing.T
	path  string
	store *oci.Store
}

func newStreamLayout(t *testing.T) *streamLayout {
	t.Helper()
	path := t.TempDir()
	store, err := oci.New(path)
	if err != nil {
		t.Fatal(err)
	}
	return &streamLayout{t: t, path: path, store: store}
}

func (l *streamLayout) push(mediaType, title, blob string) ocispec.Descriptor {
	l.t.Helper()
	ctx := context.Background()
	desc := content.NewDescriptorFromBytes(mediaType, []byte(blob))
	exists, err := l.store.Exists(ctx, desc)
	if err != nil {
		l.t.Fatal(err)
	}
	if !exists {
		if err := l.store.Push(ctx, desc, strings.NewReader(blob)); err != nil {
			l.t.Fatal(err)
		}
	}
	if title != "" {
		desc.Annotations = map[string]string{ocispec.AnnotationTitle: title}
	}
	return desc
}

func (l *streamLayout) pushJSON(mediaType string, v any) ocispec.Descriptor {
	l.t.Helper()
	blob, err := json.Marshal(v)
	if err != nil {
		l.t.Fatal(err)
	}
	return l.push(mediaType, "", string(blob))
}

func (l *streamLayout) image(arch string, layers ...ocispec.Descriptor) ocispec.Descriptor {
	l.t.Helper()
	config := l.pushJSON(ocispec.MediaTypeImageConfig, ocispec.Platform{OS: "linux", Architecture: arch})
	// a named config is still not a layer
	config.Annotations = map[string]string{ocispec.AnnotationTitle: "config.json"}
	desc := l.pushJSON(ocispec.MediaTypeImageManifest, ocispec.Manifest{
		Versioned: specs.Versioned{SchemaVersion: 2},
		MediaType: ocispec.MediaTypeImageManifest,
		Config:    config,
		Layers:    layers,
	})
	desc.Platform = &ocispec.Platform{OS: "linux", Architecture: arch}
	return desc
}

// tag tags desc and returns the arguments that pull it.
func (l *streamLayout) tag(desc ocispec.Descriptor) []string {
	l.t.Helper()
	if err := l.store.Tag(context.Background(), desc, "v1"); err != nil {
		l.t.Fatal(err)
	}
	return []string{"--oci-layout", l.path + ":v1"}
}

func TestPullStream_selectsFile(t *testing.T) {
	const typeA, typeB = "application/a", "application/b"
	l := newStreamLayout(t)
	foo := l.push(typeA, "foo.txt", "foo")
	bar := l.push(typeB, "bar.txt", "bar")
	unnamed := l.push(typeA, "", "unnamed")
	fooAsB := foo
	fooAsB.MediaType = typeB
	foreign := foo
	foreign.MediaType = docker.MediaTypeForeignLayer
	foreign.Annotations = map[string]string{ocispec.AnnotationTitle: "foreign"}
	empty := l.push(ocispec.DescriptorEmptyJSON.MediaType, "", "{}")

	index := func(manifests ...ocispec.Descriptor) ocispec.Descriptor {
		return l.pushJSON(ocispec.MediaTypeImageIndex, ocispec.Index{
			Versioned: specs.Versioned{SchemaVersion: 2},
			MediaType: ocispec.MediaTypeImageIndex,
			Manifests: manifests,
		})
	}
	single := l.image("amd64", unnamed, empty, foreign, foo)
	both := l.image("amd64", foo, bar)
	subject := l.image("amd64", bar)
	withSubject := l.pushJSON(ocispec.MediaTypeImageManifest, ocispec.Manifest{
		Versioned: specs.Versioned{SchemaVersion: 2},
		MediaType: ocispec.MediaTypeImageManifest,
		Config:    empty,
		Layers:    []ocispec.Descriptor{foo},
		Subject:   &subject,
	})
	multiArch := index(l.image("amd64", foo), l.image("arm64", bar))
	twoTypes := index(l.image("amd64", foo), l.image("arm64", fooAsB))

	tests := []struct {
		name string
		root ocispec.Descriptor
		args []string
		want string
		// wantErr holds what the error says. Nothing is written to stdout then.
		wantErr []string
	}{
		{name: "only named layer", root: single, want: "foo"},
		{name: "subject is left out", root: withSubject, want: "foo"},
		{name: "several files", root: both, wantErr: []string{
			"has 2:",
			"foo.txt  " + typeA + "  " + foo.Digest.String(),
			"bar.txt  " + typeB + "  " + bar.Digest.String(),
			"`--name`", "`--media-type`", "directory",
		}},
		{name: "by name", root: both, args: []string{"--name", "bar.txt"}, want: "bar"},
		{name: "by media type", root: both, args: []string{"--media-type", typeB}, want: "bar"},
		{name: "by name and media type", root: both, args: []string{"--name", "foo.txt", "--media-type", "application/c," + typeA}, want: "foo"},
		{name: "media types that match several files", root: both, args: []string{"--media-type", typeA, "--media-type", typeB}, wantErr: []string{"has 2:"}},
		{name: "name that matches nothing", root: both, args: []string{"--name", "baz.txt"}, wantErr: []string{"no file in", "matches `--name`, the", "foo.txt", "bar.txt"}},
		{name: "media type that matches nothing", root: both, args: []string{"--media-type", "application/c"}, wantErr: []string{"no file in", "matches `--media-type`, the"}},
		{name: "name and media type of different files", root: both, args: []string{"--name", "foo.txt", "--media-type", typeB}, wantErr: []string{"no file in", "matches `--name` and `--media-type`, the"}},
		{name: "config is not a file", root: single, args: []string{"--name", "config.json"}, wantErr: []string{"no file in"}},
		{name: "no named layer", root: l.image("amd64", unnamed, empty), wantErr: []string{"no layer with a file name", "oras blob fetch"}},
		{name: "index", root: multiArch, wantErr: []string{"has 2:", "`--platform`"}},
		{name: "index with a platform", root: multiArch, args: []string{"--platform", "linux/arm64"}, want: "bar"},
		{name: "index with a name", root: multiArch, args: []string{"--name", "foo.txt"}, want: "foo"},
		{name: "nested index", root: index(index(l.image("arm64", bar))), want: "bar"},
		{name: "file shared by the manifests of an index", root: index(l.image("amd64", foo), l.image("arm64", foo)), want: "foo"},
		{name: "file with two media types", root: twoTypes, want: "foo"},
		{name: "file with two media types by the first", root: twoTypes, args: []string{"--media-type", typeA}, want: "foo"},
		{name: "file with two media types by the second", root: twoTypes, args: []string{"--media-type", typeB}, want: "foo"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Chdir(t.TempDir())
			stdout, stderr, err := runPullStreamCmd(t, append(l.tag(tt.root), tt.args...)...)
			if stdout != tt.want {
				t.Errorf("stdout = %q, want %q", stdout, tt.want)
			}
			if stderr != "" {
				t.Errorf("stderr = %q, want it empty", stderr)
			}
			if (err != nil) != (tt.wantErr != nil) {
				t.Fatalf("error = %v, want one that says %q", err, tt.wantErr)
			}
			for _, want := range tt.wantErr {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("error %q does not say %q", err, want)
				}
			}
			if entries, err := os.ReadDir("."); err != nil || len(entries) != 0 {
				t.Errorf("files were written to the working directory: %v, %v", entries, err)
			}
		})
	}
}

func TestPullStream_platformInErrorOnlyForIndex(t *testing.T) {
	l := newStreamLayout(t)
	args := l.tag(l.image("amd64", l.push("a/a", "foo", "foo"), l.push("a/a", "bar", "bar")))
	if _, _, err := runPullStreamCmd(t, args...); err == nil || strings.Contains(err.Error(), "--platform") {
		t.Fatalf("got %v, want an error that does not name --platform", err)
	}
}

func TestPullStream_directoryIsStreamedAsArchive(t *testing.T) {
	layout, _ := pushUnpackableLayout(t)
	stdout, stderr, err := runPullStreamCmd(t, "--oci-layout", layout+":v1")
	if err != nil {
		t.Fatal(err)
	}
	store, err := oci.New(layout)
	if err != nil {
		t.Fatal(err)
	}
	_, manifestJSON, err := oras.FetchBytes(context.Background(), store, "v1", oras.DefaultFetchBytesOptions)
	if err != nil {
		t.Fatal(err)
	}
	var manifest ocispec.Manifest
	if err := json.Unmarshal(manifestJSON, &manifest); err != nil {
		t.Fatal(err)
	}
	want, err := content.FetchAll(context.Background(), store, manifest.Layers[0])
	if err != nil {
		t.Fatal(err)
	}
	if stdout != string(want) {
		t.Errorf("streamed %d bytes, want the %d bytes of the layer", len(stdout), len(want))
	}
	if !strings.Contains(stderr, "payload is a directory") {
		t.Errorf("stderr = %q, want a note about the directory", stderr)
	}
}

func TestPullStream_corruptedContent(t *testing.T) {
	l := newStreamLayout(t)
	foo := l.push("application/a", "foo.txt", "foo")
	args := l.tag(l.image("amd64", foo))
	blob := filepath.Join(l.path, "blobs", foo.Digest.Algorithm().String(), foo.Digest.Encoded())
	if err := os.Chmod(blob, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(blob, []byte("bad"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, _, err := runPullStreamCmd(t, args...); err == nil {
		t.Fatal("pulling corrupted content succeeded")
	}
}

func TestPullStream_flagConflicts(t *testing.T) {
	for _, flag := range [][]string{
		{"--keep-old-files"},
		{"--allow-path-traversal"},
		{"--max-unpack-size", "1GiB"},
		{"--config-output", "config.json"},
		{"--config", "config.json"},
		{"--include-subject"},
		{"--format", "json"},
		{"--format", "go-template={{.}}"},
	} {
		t.Run(flag[0], func(t *testing.T) {
			_, _, err := runPullStreamCmd(t, append(flag, "--oci-layout", "layout:v1")...)
			if err == nil || !strings.Contains(err.Error(), "`--output -` cannot be used with `"+flag[0]) {
				t.Fatalf("got %v, want an error that names %s", err, flag[0])
			}
		})
	}
	if _, _, err := runPullStreamCmd(t, "--name", "", "--oci-layout", "layout:v1"); err == nil || !strings.Contains(err.Error(), "`--name` cannot be empty") {
		t.Errorf("got %v, want an error about the empty name", err)
	}
	for _, flag := range []string{"--name", "--media-type"} {
		err := runPullCmd(t, flag, "a/b", "--oci-layout", "layout:v1")
		if err == nil || !strings.Contains(err.Error(), "`"+flag+"` can only be used with `--output -`") {
			t.Errorf("got %v, want an error that names %s", err, flag)
		}
	}
}
