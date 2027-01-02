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
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/opencontainers/go-digest"
	"github.com/opencontainers/image-spec/specs-go"
	ocispec "github.com/opencontainers/image-spec/specs-go/v1"
	"github.com/oras-project/oras-go/v3/content"
	"github.com/oras-project/oras-go/v3/content/file"
	"github.com/oras-project/oras-go/v3/errdef"
	"github.com/spf13/cobra"
	"oras.land/oras/cmd/oras/internal/display/status"
	oerrors "oras.land/oras/cmd/oras/internal/errors"
	"oras.land/oras/cmd/oras/internal/option"
	"oras.land/oras/cmd/oras/internal/output"
	"oras.land/oras/internal/descriptor"
	"oras.land/oras/internal/docker"
	"oras.land/oras/internal/graph"
)

func archiveContents(t *testing.T, filename string, wantOrder ...string) map[string]string {
	t.Helper()
	r, err := zip.OpenReader(filename)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	files := make(map[string]string)
	var names []string
	for _, f := range r.File {
		if _, ok := files[f.Name]; ok {
			t.Fatalf("duplicate entry %q", f.Name)
		}
		if !f.Modified.Equal(time.Date(1980, 1, 2, 0, 0, 0, 0, time.UTC)) || f.ModifiedDate != 34 || f.ModifiedTime != 0 {
			t.Errorf("%s: unexpected timestamp %v (DOS %d %d)", f.Name, f.Modified, f.ModifiedDate, f.ModifiedTime)
		}
		if strings.HasSuffix(f.Name, "/") && !f.Mode().IsDir() {
			t.Errorf("%s: missing directory mode", f.Name)
		}
		names = append(names, f.Name)
		rc, err := f.Open()
		if err != nil {
			t.Fatal(err)
		}
		data, err := io.ReadAll(rc)
		if err := errors.Join(err, rc.Close()); err != nil {
			t.Fatal(err)
		}
		files[f.Name] = string(data)
	}
	if wantOrder != nil && !slices.Equal(names, wantOrder) {
		t.Fatalf("entry order = %q, want %q", names, wantOrder)
	}
	return files
}

func archiveIndex(l *streamLayout, children ...ocispec.Descriptor) ocispec.Descriptor {
	return l.pushJSON(ocispec.MediaTypeImageIndex, ocispec.Index{
		Versioned: specs.Versioned{SchemaVersion: 2},
		MediaType: ocispec.MediaTypeImageIndex,
		Manifests: children,
	})
}

func archiveImage(l *streamLayout, config ocispec.Descriptor, subject *ocispec.Descriptor, layers ...ocispec.Descriptor) ocispec.Descriptor {
	return l.pushJSON(ocispec.MediaTypeImageManifest, ocispec.Manifest{
		Versioned: specs.Versioned{SchemaVersion: 2},
		MediaType: ocispec.MediaTypeImageManifest,
		Config:    config,
		Subject:   subject,
		Layers:    layers,
	})
}

func pullArchiveTo(t *testing.T, name string, args ...string) error {
	t.Helper()
	return runPullCmd(t, append([]string{"--archive", "zip", "-o", name}, args...)...)
}

func TestPullArchiveFlags(t *testing.T) {
	t.Chdir(t.TempDir())
	if err := os.WriteFile("existing", nil, 0600); err != nil {
		t.Fatal(err)
	}
	for _, tt := range []struct {
		name string
		args []string
		want string
	}{
		{"missing output", []string{"--archive=zip"}, "--output is required"},
		{"empty output", []string{"--archive=zip", "--output="}, "--output is required"},
		{"empty format", []string{"--archive=", "-o", "a"}, "use --archive zip"},
		{"unknown format", []string{"--archive=tar", "-o", "a"}, "use --archive zip"},
		{"stdout", []string{"--archive=zip", "-o", "-"}, "--output -"},
		{"directory", []string{"--archive=zip", "-o", "."}, "is a directory"},
		{"missing parent", []string{"--archive=zip", "-o", filepath.Join("missing", "dir", "x.zip")}, "does not exist"},
		{"parent is a file", []string{"--archive=zip", "-o", filepath.Join("existing", "x.zip")}, "not a directory"},
		{"keep", []string{"--archive=zip", "-o", "existing", "-k"}, "--keep-old-files"},
		{"traversal", []string{"--archive=zip", "-o", "a", "-T"}, "--allow-path-traversal"},
		{"json", []string{"--archive=zip", "-o", "a", "--format=json"}, "--format text"},
		{"template", []string{"--archive=zip", "-o", "a", "--format=go-template={{.}}"}, "--format text"},
		{"missing template", []string{"--archive=zip", "-o", "a", "--format=go-template"}, "--format text"},
		{"name", []string{"--archive=zip", "-o", "a", "--name="}, "--name"},
		{"media", []string{"--archive=zip", "-o", "a", "--media-type=text/plain"}, "--media-type"},
		{"text", []string{"--archive=zip", "-o", "existing", "--format=text"}, ""},
		{"no extension", []string{"--archive=zip", "-o", "new", "-k"}, ""},
		{"ordinary pull", []string{"-o", "."}, ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			cmd := pullCmd()
			cmd.SetOut(io.Discard)
			cmd.SetErr(io.Discard)
			cmd.SetArgs(append(tt.args, "localhost:5000/test:v1"))
			ran := false
			cmd.RunE = func(*cobra.Command, []string) error {
				ran = true
				return nil
			}
			err := cmd.Execute()
			if tt.want == "" {
				if err != nil || !ran {
					t.Fatalf("ran = %v, error = %v", ran, err)
				}
			} else if err == nil || !strings.Contains(err.Error(), tt.want) || ran {
				t.Fatalf("ran = %v, error = %v, want %q before pulling", ran, err, tt.want)
			}
		})
	}
	if got := listTree(t, "."); !slices.Equal(got, []string{"existing"}) {
		t.Fatalf("preflight changed output: %v", got)
	}
	help := pullCmd().UsageString()
	if !strings.Contains(help, "-o sources.zip --archive zip") || !strings.Contains(help, "--archive string") {
		t.Errorf("missing archive help: %s", help)
	}
}

func TestPullArchiveSelection(t *testing.T) {
	l := newStreamLayout(t)
	a := l.push("text/plain", "./a.txt", "a")
	alias := a
	alias.Annotations = map[string]string{ocispec.AnnotationTitle: "sub//b.txt"}
	duplicate := a
	duplicate.MediaType = "application/octet-stream"
	duplicate.Annotations = map[string]string{ocispec.AnnotationTitle: "dir/../a.txt", "other": "different"}
	foreign := a
	foreign.MediaType = docker.MediaTypeForeignLayer
	foreign.Annotations = map[string]string{ocispec.AnnotationTitle: "foreign"}
	first := l.push("application/first", "", "first")
	second := l.push("application/config", "", "second")
	last := l.push("application/config", "", "last")
	left := archiveImage(l, first, nil, alias, foreign, a)
	left.Annotations = map[string]string{ocispec.AnnotationTitle: "manifest.json"}
	right := archiveImage(l, second, nil, duplicate, a)
	other := archiveImage(l, last, nil, a)
	index := archiveIndex(l, left, archiveIndex(l, right), other)
	subject := archiveImage(l, second, nil, l.push("text/plain", "subject", "s"))
	withSubject := archiveImage(l, first, &subject, a)
	shared := archiveImage(l, a, nil, a)
	multi := archiveIndex(l, l.image("amd64", a), l.image("arm64", alias))
	artifact := l.pushJSON(graph.MediaTypeArtifactManifest, map[string]any{
		"mediaType": graph.MediaTypeArtifactManifest,
		"blobs":     []ocispec.Descriptor{a, alias},
	})
	for _, tt := range []struct {
		name string
		root ocispec.Descriptor
		args []string
		want map[string]string
	}{
		{"aliases", index, nil, map[string]string{"a.txt": "a", "sub/b.txt": "a"}},
		{"first matching config", index, []string{"--config-output", "saved:application/config"}, map[string]string{"a.txt": "a", "sub/b.txt": "a", "saved": "second"}},
		{"no matching config", index, []string{"--config-output", "saved:application/missing"}, map[string]string{"a.txt": "a", "sub/b.txt": "a"}},
		{"config alias", index, []string{"--config", "saved"}, map[string]string{"a.txt": "a", "sub/b.txt": "a", "saved": "first"}},
		{"native config path", index, []string{"--config-output", filepath.Join("dir", "config.json")}, map[string]string{"a.txt": "a", "sub/b.txt": "a", "dir/config.json": "first"}},
		{"config shared with layer", shared, []string{"--config-output", "saved"}, map[string]string{"a.txt": "a", "saved": "a"}},
		{"artifact manifest", artifact, nil, map[string]string{"a.txt": "a", "sub/b.txt": "a"}},
		{"no subject", withSubject, []string{"--config-output", "saved:application/config"}, map[string]string{"a.txt": "a"}},
		{"subject", withSubject, []string{"--include-subject", "--config-output", "saved:application/config"}, map[string]string{"a.txt": "a", "saved": "second", "subject": "s"}},
		{"platform and named config", multi, []string{"--platform", "linux/arm64", "--config-output", "saved"}, map[string]string{
			"sub/b.txt":   "a",
			"config.json": `{"architecture":"arm64","os":"linux"}`,
			"saved":       `{"architecture":"arm64","os":"linux"}`,
		}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			out := filepath.Join(t.TempDir(), "result.tar")
			if err := pullArchiveTo(t, out, append(l.tag(tt.root), tt.args...)...); err != nil {
				t.Fatal(err)
			}
			if got := archiveContents(t, out); !maps.Equal(got, tt.want) {
				t.Errorf("files = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestPullArchiveSkipped(t *testing.T) {
	l := newStreamLayout(t)
	config := l.push("application/config", "", "config")
	file := l.push("text/plain", "payload", "file")
	unnamed := l.push("text/plain", "", "skip")
	empty := l.push(ocispec.DescriptorEmptyJSON.MediaType, "", "{}")
	nested := archiveImage(l, config, nil, file, empty, unnamed)
	root := archiveIndex(l, archiveIndex(l, nested))
	handler := &layerSkipCounter{}
	src := content.FetcherFunc(func(ctx context.Context, d ocispec.Descriptor) (io.ReadCloser, error) {
		if !descriptor.IsManifest(d) {
			t.Fatalf("planning fetched a payload: %v", d)
		}
		return l.store.Fetch(ctx, d)
	})
	items, err := collectPullArchive(t.Context(), src, root, &pullOptions{}, handler, status.DiscardHandler{})
	if err != nil || len(items) != 1 || items[0].name != "payload" {
		t.Fatalf("items = %v, error = %v", items, err)
	}
	if len(handler.skipped) != 1 || handler.skipped[0].Digest != unnamed.Digest {
		t.Errorf("skipped = %v, want only the unnamed layer", handler.skipped)
	}
}

type archiveSkipHandler struct {
	pullMetadataHandler
	status.DiscardHandler
	layerErr error
	nodeErr  error
}

func (h archiveSkipHandler) OnLayerSkipped(ocispec.Descriptor) error { return h.layerErr }

func (h archiveSkipHandler) OnNodeSkipped(ocispec.Descriptor) error { return h.nodeErr }

func TestPullArchiveCollectionErrors(t *testing.T) {
	l := newStreamLayout(t)
	named := l.push("text/plain", "file", "payload")
	unnamed := l.push("text/plain", "", "skipped")
	child := archiveImage(l, ocispec.DescriptorEmptyJSON, nil, named, unnamed)
	root := archiveIndex(l, child)
	failed := errors.New("manifest read failed")
	skipErr := errors.New("skip failed")
	for _, tt := range []struct {
		name    string
		config  string
		failAt  digest.Digest
		handler archiveSkipHandler
		want    error
	}{
		{name: "find config", config: "config.json", failAt: child.Digest, want: failed},
		{name: "read root", failAt: root.Digest, want: failed},
		{name: "read unnamed manifest", failAt: child.Digest, want: failed},
		{name: "skip layer", handler: archiveSkipHandler{layerErr: skipErr}, want: skipErr},
		{name: "skip node", handler: archiveSkipHandler{nodeErr: skipErr}, want: skipErr},
		{name: "cancel during collection", want: context.Canceled},
	} {
		t.Run(tt.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			failAt := tt.failAt
			src := content.FetcherFunc(func(ctx context.Context, d ocispec.Descriptor) (io.ReadCloser, error) {
				if d.Digest == failAt {
					// A second read would succeed if the first error were ignored.
					failAt = ""
					return nil, failed
				}
				rc, err := l.store.Fetch(ctx, d)
				if errors.Is(tt.want, context.Canceled) && d.Digest == child.Digest {
					cancel()
				}
				return rc, err
			})
			opts := &pullOptions{manifestConfigRef: tt.config}
			_, err := collectPullArchive(ctx, src, root, opts, tt.handler, tt.handler)
			if !errors.Is(err, tt.want) {
				t.Fatalf("got %v, want %v", err, tt.want)
			}
		})
	}
}

func TestPullArchiveReferenceErrors(t *testing.T) {
	l := newStreamLayout(t)
	l.tag(l.image("amd64"))
	for _, tt := range []struct {
		name   string
		ref    string
		config string
		want   string
	}{
		{"resolve", "missing", "", errdef.ErrNotFound.Error()},
		{"parse config", "v1", ":application/json", "empty file path"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			opts := &pullOptions{
				Target:            option.Target{Reference: tt.ref},
				output:            filepath.Join(dir, "archive"),
				manifestConfigRef: tt.config,
			}
			err := runPullArchive(t.Context(), l.store, opts, pullMetadataHandler{}, status.DiscardHandler{})
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("got %v, want %q", err, tt.want)
			}
			assertTree(t, dir)
		})
	}
}

func TestPullArchiveNothingToArchive(t *testing.T) {
	l := newStreamLayout(t)
	empty := l.push(ocispec.DescriptorEmptyJSON.MediaType, "", "{}")
	root := archiveImage(l, empty, nil, l.push("text/plain", "", "unnamed"))
	for _, tt := range []struct {
		args []string
		from string
	}{
		{l.tag(root), "--from-oci-layout " + l.path + ":v1"},
		{[]string{"--oci-layout-path", l.path, "v1"}, "--from-oci-layout-path " + l.path + " v1"},
	} {
		dir := t.TempDir()
		err := pullArchiveTo(t, filepath.Join(dir, "archive"), tt.args...)
		var e *oerrors.Error
		if !errors.As(err, &e) || e.Err.Error() != "no files with a title annotation to archive" ||
			e.Recommendation != "Use 'oras copy "+tt.from+" --to-oci-layout <layout-dir>' to pull all layers." {
			t.Fatalf("unexpected error: %v", err)
		}
		if files := listTree(t, dir); len(files) != 0 {
			t.Errorf("unexpected files: %v", files)
		}
	}
}

func TestPullArchiveRegistry(t *testing.T) {
	t.Setenv("ORAS_CACHE", "")
	layer := content.NewDescriptorFromBytes("text/plain", []byte("payload"))
	layer.Annotations = map[string]string{ocispec.AnnotationTitle: "a"}
	data, err := json.Marshal(ocispec.Manifest{
		Versioned: specs.Versioned{SchemaVersion: 2},
		MediaType: ocispec.MediaTypeImageManifest,
		Config:    ocispec.DescriptorEmptyJSON,
		Layers:    []ocispec.Descriptor{layer, layer},
	})
	if err != nil {
		t.Fatal(err)
	}
	root := content.NewDescriptorFromBytes(ocispec.MediaTypeImageManifest, data)
	reg := &checkRegistry{
		tags: map[string]ocispec.Descriptor{"v1": root},
		body: map[digest.Digest][]byte{root.Digest: data, layer.Digest: []byte("payload")},
	}
	server := httptest.NewServer(reg)
	defer server.Close()
	ref := strings.TrimPrefix(server.URL, "http://") + "/test/artifact:v1"
	dir := t.TempDir()
	out := filepath.Join(dir, "result")
	if err := pullArchiveTo(t, out, "--plain-http", ref, "--keep-old-files"); err != nil {
		t.Fatal(err)
	}
	if got := archiveContents(t, out); got["a"] != "payload" || reg.got(layer.Digest) != 1 {
		t.Fatalf("got %v in %d GETs", got, reg.got(layer.Digest))
	}
	reg.mu.Lock()
	reg.alter = func(d digest.Digest) ([]byte, bool) { return []byte("corrupt"), d == layer.Digest }
	reg.mu.Unlock()
	if err := pullArchiveTo(t, out, "--plain-http", ref); !errors.Is(err, content.ErrMismatchedDigest) {
		t.Fatalf("corrupt layer error = %v", err)
	}
	if got := archiveContents(t, out); got["a"] != "payload" || len(listTree(t, dir)) != 1 {
		t.Fatalf("failed pull changed the output: %v", got)
	}
}

func TestPullArchiveDirectories(t *testing.T) {
	for _, base := range []string{".", "src", "./src", "dir/../src"} {
		t.Run(base, func(t *testing.T) {
			dir := t.TempDir()
			if err := os.Mkdir(filepath.Join(dir, "empty"), 0755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(dir, "run"), []byte("hello"), 0755); err != nil {
				t.Fatal(err)
			}
			store, err := file.New(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			defer store.Close()
			desc, err := store.Add(t.Context(), base, "", dir)
			if err != nil {
				t.Fatal(err)
			}
			l := newStreamLayout(t)
			rc, err := store.Fetch(t.Context(), desc)
			if err != nil {
				t.Fatal(err)
			}
			if err := errors.Join(l.store.Push(t.Context(), desc, rc), rc.Close()); err != nil {
				t.Fatal(err)
			}
			out := filepath.Join(t.TempDir(), "archive")
			if err := pullArchiveTo(t, out, l.tag(archiveImage(l, ocispec.DescriptorEmptyJSON, nil, desc))...); err != nil {
				t.Fatal(err)
			}
			want := map[string]string{"src/": "", "src/empty/": "", "src/run": "hello"}
			if base == "." {
				want = map[string]string{"empty/": "", "run": "hello"}
			}
			if got := archiveContents(t, out); !maps.Equal(got, want) {
				t.Errorf("got %v, want %v", got, want)
			}
			assertTree(t, filepath.Dir(out), "archive")
		})
	}
}

func TestPullArchiveParentIsFile(t *testing.T) {
	parent := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(parent, nil, 0600); err != nil {
		t.Fatal(err)
	}
	err := pullArchiveTo(t, filepath.Join(parent, "out.zip"), "localhost:5000/test:v1")
	if err == nil || !strings.Contains(err.Error(), "is not a directory, choose another output file") {
		t.Errorf("error = %v", err)
	}
}

func TestPullArchiveModes(t *testing.T) {
	l := newStreamLayout(t)
	var raw bytes.Buffer
	tw := tar.NewWriter(&raw)
	for _, h := range []*tar.Header{
		{Name: "src", Typeflag: tar.TypeDir, Mode: 0700},
		{Name: "src/run.sh", Typeflag: tar.TypeReg, Mode: 0710},
		{Name: "src/secret", Typeflag: tar.TypeReg, Mode: 0600},
	} {
		if err := tw.WriteHeader(h); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(t.TempDir(), "out.zip")
	root := archiveImage(l, ocispec.DescriptorEmptyJSON, nil, archiveDirectory(l, "src", raw.Bytes()), l.push("text/plain", "a.txt", "a"))
	if err := pullArchiveTo(t, out, l.tag(root)...); err != nil {
		t.Fatal(err)
	}
	r, err := zip.OpenReader(out)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	got := make(map[string]fs.FileMode)
	for _, f := range r.File {
		got[f.Name] = f.Mode()
	}
	want := map[string]fs.FileMode{"a.txt": 0644, "src/": fs.ModeDir | 0755, "src/run.sh": 0755, "src/secret": 0644}
	if !maps.Equal(got, want) {
		t.Errorf("modes = %v, want %v", got, want)
	}
}

func TestPullArchiveRecordedDirectories(t *testing.T) {
	l := newStreamLayout(t)
	empty := archiveIndex(l)
	dir := func(name string) ocispec.Descriptor {
		child := empty
		child.Annotations = descriptor.MakeDirectoryAnnotations(name, "empty")
		return child
	}
	out := filepath.Join(t.TempDir(), "archive")
	root := archiveIndex(l, dir("./a"), dir("foo/../a"), dir("sub/b"), dir("."))
	if err := pullArchiveTo(t, out, l.tag(root)...); err != nil {
		t.Fatal(err)
	}
	if got := archiveContents(t, out); !maps.Equal(got, map[string]string{"a/": "", "sub/b/": ""}) {
		t.Errorf("recorded directories = %v", got)
	}
	for _, name := range []string{"../bad", "/bad", "a:b", "a\\b", "a\x00b"} {
		if err := pullArchiveTo(t, out, l.tag(archiveIndex(l, dir(name)))...); err == nil || !strings.Contains(err.Error(), "unsafe") {
			t.Errorf("directory %q: %v", name, err)
		}
	}
}

func TestPullArchiveNames(t *testing.T) {
	l := newStreamLayout(t)
	for _, name := range []string{"../escape", "/absolute", "C:/bad", "dir\\bad", "x:/../a", "a/../../b", "bad\x00name", ".", "a/..", "file/"} {
		layer := l.push("text/plain", name, "data")
		dir := t.TempDir()
		err := pullArchiveTo(t, filepath.Join(dir, "out"), l.tag(archiveImage(l, ocispec.DescriptorEmptyJSON, nil, layer))...)
		if err == nil || !strings.Contains(err.Error(), "unsafe") {
			t.Errorf("name %q: %v", name, err)
		}
		assertTree(t, dir)
	}
	for _, names := range [][2]string{{"same", "same"}, {"a", "dir/../a"}, {"a", "a/b"}, {"a/b", "./a"}} {
		first := l.push("text/plain", names[0], "first")
		second := l.push("text/plain", names[1], "second")
		dir := t.TempDir()
		if err := pullArchiveTo(t, filepath.Join(dir, "result"), l.tag(archiveImage(l, ocispec.DescriptorEmptyJSON, nil, first, second))...); err == nil {
			t.Fatalf("conflicting names accepted: %v", names)
		}
		assertTree(t, dir)
	}
}

func TestPullArchiveDuplicateLayers(t *testing.T) {
	l := newStreamLayout(t)
	packed := archiveDirectory(l, "src", archiveTar(t, archiveMember{"src/a", tar.TypeReg, "a"}))
	alias := func(checksum string) ocispec.Descriptor {
		d := packed
		d.Annotations = map[string]string{
			ocispec.AnnotationTitle: "./src",
			file.AnnotationUnpack:   "true",
			file.AnnotationDigest:   checksum,
		}
		return d
	}
	plain := packed
	plain.Annotations = map[string]string{ocispec.AnnotationTitle: "src"}
	short := packed
	short.Size--
	wrong := alias(digest.FromString("wrong").String())
	for _, tt := range []struct {
		name   string
		first  ocispec.Descriptor
		second ocispec.Descriptor
		want   string
	}{
		{"same directory", packed, alias(""), ""},
		{"inconsistent size", packed, short, "conflicting"},
		{"unpack differs", plain, packed, "conflicting"},
		{"disagreeing checksums", packed, wrong, "conflicting"},
		{"checksum first", wrong, alias(""), "content digest mismatch"},
		{"checksum last", alias(""), wrong, "content digest mismatch"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			out := filepath.Join(dir, "out")
			root := archiveImage(l, ocispec.DescriptorEmptyJSON, nil, tt.first, tt.second)
			err := pullArchiveTo(t, out, l.tag(root)...)
			if tt.want == "" {
				if err != nil {
					t.Fatal(err)
				}
				if files := archiveContents(t, out); files["src/a"] != "a" {
					t.Fatalf("files = %v", files)
				}
			} else if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("got %v, want %q", err, tt.want)
			} else {
				assertTree(t, dir)
			}
		})
	}
}

type archiveMember struct {
	name string
	kind byte
	data string
}

func archiveTar(t *testing.T, members ...archiveMember) []byte {
	t.Helper()
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	for _, m := range members {
		h := &tar.Header{Name: m.name, Typeflag: m.kind, Size: int64(len(m.data)), Mode: 0755, Format: tar.FormatGNU}
		if m.kind == tar.TypeLink || m.kind == tar.TypeSymlink {
			h.Linkname = "target"
		}
		if err := tw.WriteHeader(h); err != nil {
			t.Fatal(err)
		}
		if _, err := io.WriteString(tw, m.data); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func archiveGzip(t *testing.T, data []byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	if _, err := gz.Write(data); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func archiveDirectory(l *streamLayout, base string, raw []byte) ocispec.Descriptor {
	desc := l.push("application/gzip", base, string(archiveGzip(l.t, raw)))
	desc.Annotations[file.AnnotationUnpack] = "true"
	desc.Annotations[file.AnnotationDigest] = digest.FromBytes(raw).String()
	return desc
}

func TestPullArchiveReproducible(t *testing.T) {
	l := newStreamLayout(t)
	a := archiveMember{"./a", tar.TypeReg, "a"}
	z := archiveMember{"z", tar.TypeReg, "z"}
	dir := archiveMember{"b/", tar.TypeDir, ""}
	file := l.push("text/plain", "middle", "m")
	packed := archiveDirectory(l, ".", archiveTar(t, z, dir, a, a))
	var first []byte
	for i := range 3 {
		layers := []ocispec.Descriptor{file, packed}
		if i == 1 {
			slices.Reverse(layers)
		}
		root := archiveImage(l, ocispec.DescriptorEmptyJSON, nil, layers...)
		out := filepath.Join(t.TempDir(), "archive")
		if err := pullArchiveTo(t, out, append(l.tag(root), "--concurrency", fmt.Sprint(1+i))...); err != nil {
			t.Fatal(err)
		}
		if got := archiveContents(t, out, "z", "b/", "a", "middle"); !maps.Equal(got, map[string]string{"a": "a", "b/": "", "middle": "m", "z": "z"}) {
			t.Fatalf("entries = %v", got)
		}
		data, err := os.ReadFile(out)
		if err != nil {
			t.Fatal(err)
		}
		if i == 0 {
			first = data
		} else if !bytes.Equal(data, first) {
			t.Fatal("ZIP bytes changed with layer ordering or concurrency")
		}
	}
}

func TestPullArchiveInvalidMembers(t *testing.T) {
	l := newStreamLayout(t)
	for _, tt := range []struct {
		name    string
		member  archiveMember
		another string
		want    string
	}{
		{"escape", archiveMember{"../escape", tar.TypeReg, ""}, "", "unsafe"},
		{"absolute", archiveMember{"/src/file", tar.TypeReg, ""}, "", "unsafe"},
		{"outside", archiveMember{"src/../other", tar.TypeReg, ""}, "", "outside"},
		{"replaces root", archiveMember{"src", tar.TypeReg, ""}, "", "replaces"},
		{"link", archiveMember{"src/link", tar.TypeSymlink, ""}, "", "unsupported"},
		{"hard link", archiveMember{"src/hard", tar.TypeLink, ""}, "", "unsupported"},
		{"fifo", archiveMember{"src/fifo", tar.TypeFifo, ""}, "", "unsupported"},
		{"different data", archiveMember{"src/a", tar.TypeReg, "a"}, "src/./a", "conflicting"},
		{"parent file", archiveMember{"src/a/b", tar.TypeReg, "a"}, "src/a", "both a file"},
		{"directory", archiveMember{"src/dir", tar.TypeDir, ""}, "src/dir", "both a file"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			members := []archiveMember{tt.member}
			if tt.another != "" {
				members = append(members, archiveMember{tt.another, tar.TypeReg, "b"})
			}
			layer := archiveDirectory(l, "src", archiveTar(t, members...))
			dir := t.TempDir()
			err := pullArchiveTo(t, filepath.Join(dir, "out"), l.tag(archiveImage(l, ocispec.DescriptorEmptyJSON, nil, layer))...)
			if err == nil || !strings.Contains(err.Error(), tt.want) || (tt.another == "" && !strings.Contains(err.Error(), tt.member.name)) {
				t.Fatalf("entry %q: got %v, want %q", tt.member.name, err, tt.want)
			}
			assertTree(t, dir)
		})
	}
}

// Go's tar.Writer cannot emit old GNU sparse headers. Turn each single-byte
// regular file into a 4096-byte sparse file with data only at the last byte.
func archiveSparseTar(t *testing.T) []byte {
	t.Helper()
	raw := archiveTar(t, archiveMember{"a", tar.TypeReg, "a"}, archiveMember{"b", tar.TypeReg, "b"})
	for _, offset := range []int{0, 1024} {
		h := raw[offset : offset+512]
		h[156] = tar.TypeGNUSparse
		copy(h[386:410], fmt.Sprintf("%011o\x00%011o\x00", 4095, 1))
		copy(h[483:495], fmt.Sprintf("%011o\x00", 4096))
		copy(h[148:156], "        ")
		sum := 0
		for _, b := range h {
			sum += int(b)
		}
		copy(h[148:156], fmt.Sprintf("%06o\x00 ", sum))
	}
	return raw
}

func TestPullArchiveMaxUnpackSize(t *testing.T) {
	l := newStreamLayout(t)
	raw := archiveTar(t, archiveMember{"a/file", tar.TypeReg, "a"})
	a := archiveDirectory(l, "a", raw)
	padded := archiveDirectory(l, "a", append(bytes.Clone(raw), make([]byte, 512)...))
	b := archiveDirectory(l, "b", archiveTar(t, archiveMember{"b/file", tar.TypeReg, "b"}))
	sparse := archiveDirectory(l, ".", archiveSparseTar(t))
	regular := l.push("text/plain", "large", strings.Repeat("x", 4096))
	for _, tt := range []struct {
		name   string
		layers []ocispec.Descriptor
		limit  string
		fail   bool
	}{
		{"stream includes padding", []ocispec.Descriptor{a}, "2047", true},
		{"padding after end marker", []ocispec.Descriptor{padded}, "2KiB", true},
		{"per layer exact limit", []ocispec.Descriptor{a, b, regular}, "2KiB", false},
		{"logical sum", []ocispec.Descriptor{sparse}, "8191", true},
		{"sparse exact limit", []ocispec.Descriptor{sparse}, "8KiB", false},
		{"unlimited", []ocispec.Descriptor{sparse}, "0", false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			out := filepath.Join(dir, "out")
			args := l.tag(archiveImage(l, ocispec.DescriptorEmptyJSON, nil, tt.layers...))
			err := pullArchiveTo(t, out, append(args, "--max-unpack-size", tt.limit)...)
			if tt.fail {
				want := "an unpacked layer exceeds --max-unpack-size of " + tt.limit + "; the limit applies to each unpacked layer"
				if !errors.Is(err, errdef.ErrSizeExceedsLimit) || oerrors.RecommendationOf(err) != want || !strings.Contains(err.Error(), "failed to extract tar to") {
					t.Fatalf("limit error = %v, want %q", err, want)
				}
				assertTree(t, dir)
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			files := archiveContents(t, out)
			if tt.layers[0].Digest == sparse.Digest && files["b"] != strings.Repeat("\x00", 4095)+"b" {
				t.Errorf("sparse content length = %d", len(files["b"]))
			}
		})
	}
}

func TestPullArchiveDirectoryVerification(t *testing.T) {
	l := newStreamLayout(t)
	raw := archiveTar(t, archiveMember{"src/a", tar.TypeReg, "hello"})
	good := archiveGzip(t, raw)
	trailing := append(bytes.Clone(raw), 1)
	badCRC := bytes.Clone(good)
	badCRC[len(badCRC)-8] ^= 1
	legacyUnpack := file.AnnotationUnpackLegacy //nolint:staticcheck // pre-v3 artifacts
	legacyDigest := file.AnnotationDigestLegacy //nolint:staticcheck // pre-v3 artifacts
	sum := digest.FromBytes(raw).String()
	wrong := digest.FromString("wrong").String()
	for _, tt := range []struct {
		name  string
		data  []byte
		extra map[string]string
		want  string
	}{
		{"bad gzip", []byte("not gzip data"), nil, "gzip"},
		{"bad trailer", badCRC, nil, "checksum"},
		{"truncated gzip", good[:len(good)-1], nil, "unexpected EOF"},
		{"bad tar", archiveGzip(t, bytes.Repeat([]byte{1}, 1024)), nil, "tar"},
		{"truncated member", archiveGzip(t, raw[:514]), nil, "unexpected EOF"},
		{"no end blocks", archiveGzip(t, raw[:len(raw)-1024]), nil, ""},
		{"one end block", archiveGzip(t, raw[:len(raw)-512]), nil, ""},
		{"trailing tar data", archiveGzip(t, trailing), nil, ""},
		{"digest includes trailing data", archiveGzip(t, trailing), map[string]string{file.AnnotationDigest: digest.FromBytes(trailing).String()}, ""},
		{"digest excludes trailing data", archiveGzip(t, trailing), map[string]string{file.AnnotationDigest: sum}, "content digest mismatch"},
		{"wrong digest", good, map[string]string{file.AnnotationDigest: wrong}, "content digest mismatch"},
		{"invalid digest", good, map[string]string{file.AnnotationDigest: "bad"}, "digest"},
		{"conflicting digest", good, map[string]string{file.AnnotationDigest: sum, legacyDigest: wrong}, "conflicting"},
		{"conflicting unpack", good, map[string]string{legacyUnpack: "false"}, "conflicting"},
		{"wrong legacy digest", good, map[string]string{file.AnnotationUnpack: "", legacyUnpack: "true", legacyDigest: wrong}, "content digest mismatch"},
		{"legacy", good, map[string]string{file.AnnotationUnpack: "", legacyUnpack: "true", legacyDigest: sum}, ""},
		{"zero padding", archiveGzip(t, append(bytes.Clone(raw), make([]byte, 512)...)), nil, ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			out := filepath.Join(dir, "archive")
			if err := os.WriteFile(out, []byte("original"), 0600); err != nil {
				t.Fatal(err)
			}
			layer := l.push("application/gzip", "src", string(tt.data))
			layer.Annotations[file.AnnotationUnpack] = "true"
			maps.Copy(layer.Annotations, tt.extra)
			err := pullArchiveTo(t, out, l.tag(archiveImage(l, ocispec.DescriptorEmptyJSON, nil, layer))...)
			if tt.want == "" {
				if err != nil {
					t.Fatal(err)
				}
				if got := archiveContents(t, out); got["src/a"] != "hello" {
					t.Errorf("archive = %v", got)
				}
			} else {
				if err == nil || !strings.Contains(err.Error(), tt.want) {
					t.Fatalf("got %v, want %q", err, tt.want)
				}
				if got, err := os.ReadFile(out); err != nil || string(got) != "original" {
					t.Fatalf("original replaced: %q, %v", got, err)
				}
			}
			assertTree(t, dir, "archive")
		})
	}
}

type archiveTestReader struct {
	io.Reader
	closeErr error
}

func (r archiveTestReader) Close() error { return r.closeErr }

type archiveTestWriter struct{ err error }

func (w archiveTestWriter) Write([]byte) (int, error) { return 0, w.err }

type archiveStatus struct {
	status.DiscardHandler
	downloaded bool
}

func (s *archiveStatus) OnNodeDownloaded(ocispec.Descriptor) error {
	s.downloaded = true
	return nil
}

func TestPullArchiveTransferErrors(t *testing.T) {
	failed := errors.New("close failed")
	desc := content.NewDescriptorFromBytes("text/plain", []byte("expected"))
	items := []archiveItem{{name: "data", desc: desc}}
	for _, tt := range []struct {
		name     string
		payload  string
		closeErr error
		want     error
	}{
		{"digest", "corrupt!", nil, content.ErrMismatchedDigest},
		{"short", "short", nil, io.ErrUnexpectedEOF},
		{"extra", "expected!", nil, content.ErrTrailingData},
		{"close", "expected", failed, failed},
		{"cancel during fetch", "expected", nil, context.Canceled},
	} {
		t.Run(tt.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			src := content.FetcherFunc(func(context.Context, ocispec.Descriptor) (io.ReadCloser, error) {
				if errors.Is(tt.want, context.Canceled) {
					cancel()
				}
				return archiveTestReader{strings.NewReader(tt.payload), tt.closeErr}, nil
			})
			dir := t.TempDir()
			out := filepath.Join(dir, "result")
			if err := os.WriteFile(out, []byte("old"), 0600); err != nil {
				t.Fatal(err)
			}
			h := &archiveStatus{}
			err := output.WriteFileAtomic(ctx, out, false, func(w io.Writer) error {
				return writePullZIP(ctx, w, src, items, 0, h)
			})
			if !errors.Is(err, tt.want) || h.downloaded {
				t.Fatalf("got %v, downloaded = %v, want %v", err, h.downloaded, tt.want)
			}
			if got, err := os.ReadFile(out); err != nil || string(got) != "old" {
				t.Fatalf("original replaced: %q, %v", got, err)
			}
			assertTree(t, dir, "result")
		})
	}
}

func TestPullArchiveWriterFailure(t *testing.T) {
	l := newStreamLayout(t)
	plain := l.push("text/plain", "plain", "payload")
	packed := archiveDirectory(l, ".", archiveTar(t, archiveMember{"file", tar.TypeReg, "payload"}))
	// Both kinds of layer must reach the writer without using os.TempDir.
	for _, key := range []string{"TMPDIR", "TMP", "TEMP"} {
		t.Setenv(key, filepath.Join(l.path, "missing"))
	}
	failed := errors.New("write failed")
	for _, desc := range []ocispec.Descriptor{plain, packed} {
		item, err := newArchiveItem(desc)
		if err != nil {
			t.Fatal(err)
		}
		err = writePullZIP(t.Context(), archiveTestWriter{failed}, l.store, []archiveItem{item}, 0, status.DiscardHandler{})
		if !errors.Is(err, failed) {
			t.Errorf("%s: got %v, want %v", item.name, err, failed)
		}
	}
}

func TestPullArchivePackedLayerDigest(t *testing.T) {
	l := newStreamLayout(t)
	desc := archiveDirectory(l, ".", archiveTar(t, archiveMember{"a", tar.TypeReg, "a"}))
	item, err := newArchiveItem(desc)
	if err != nil {
		t.Fatal(err)
	}
	item.desc.Digest = digest.FromString("wrong outer digest")
	src := content.FetcherFunc(func(ctx context.Context, _ ocispec.Descriptor) (io.ReadCloser, error) {
		return l.store.Fetch(ctx, desc)
	})
	h := &archiveStatus{}
	err = writePullZIP(t.Context(), io.Discard, src, []archiveItem{item}, 0, h)
	if !errors.Is(err, content.ErrMismatchedDigest) || h.downloaded {
		t.Fatalf("downloaded = %v, error = %v", h.downloaded, err)
	}
}

func TestPullArchiveStreamsBlob(t *testing.T) {
	// Incompressible data fills the ZIP buffers long before EOF. A writer
	// failure must stop the transfer without reading the whole blob.
	const size = 8 << 20
	r := &io.LimitedReader{R: rand.Reader, N: size}
	src := content.FetcherFunc(func(context.Context, ocispec.Descriptor) (io.ReadCloser, error) {
		return io.NopCloser(r), nil
	})
	desc := ocispec.Descriptor{MediaType: "application/octet-stream", Size: size, Digest: digest.FromString("unused")}
	items := []archiveItem{{name: "large", desc: desc}}
	failed := errors.New("stop writing")
	err := writePullZIP(t.Context(), archiveTestWriter{failed}, src, items, 0, status.DiscardHandler{})
	if !errors.Is(err, failed) || r.N == 0 || r.N == size {
		t.Fatalf("read %d bytes, error = %v", size-r.N, err)
	}
}

func TestPullArchiveDestination(t *testing.T) {
	l := newStreamLayout(t)
	args := l.tag(archiveImage(l, ocispec.DescriptorEmptyJSON, nil, l.push("text/plain", "file", "payload")))
	preflight := func(t *testing.T, name string) error {
		t.Helper()
		cmd := pullCmd()
		cmd.SetOut(io.Discard)
		cmd.SetErr(io.Discard)
		cmd.SetArgs(append([]string{"--archive=zip", "-o", name}, args...))
		cmd.RunE = func(*cobra.Command, []string) error {
			t.Fatal("pull started with an invalid destination")
			return nil
		}
		return cmd.Execute()
	}
	t.Run("stat and lstat errors", func(t *testing.T) {
		invalid := "invalid\x00name"
		for _, name := range []string{invalid, filepath.Join(invalid, "x.zip")} {
			err := preflight(t, name)
			var pathErr *os.PathError
			if !errors.As(err, &pathErr) || pathErr.Path != invalid || errors.Is(err, os.ErrNotExist) {
				t.Fatalf("expected path error for %q, got %v", name, err)
			}
		}
	})
	t.Run("dangling symlink", func(t *testing.T) {
		dir := t.TempDir()
		link := filepath.Join(dir, "link")
		if err := os.Symlink("missing", link); err != nil {
			t.Skipf("symlinks unavailable: %v", err)
		}
		if err := preflight(t, link); !errors.Is(err, os.ErrNotExist) || !strings.Contains(err.Error(), "cannot resolve") {
			t.Fatalf("dangling link error = %v", err)
		}
		assertTree(t, dir, "link")
	})
	t.Run("non-regular output", func(t *testing.T) {
		if runtime.GOOS == "windows" {
			t.Skip("requires a Unix device file")
		}
		if err := preflight(t, os.DevNull); err == nil || !strings.Contains(err.Error(), "not a regular file") {
			t.Fatalf("device error = %v", err)
		}
	})
	t.Run("symlink", func(t *testing.T) {
		dir := t.TempDir()
		target := filepath.Join(dir, "target")
		link := filepath.Join(dir, "link")
		if err := os.WriteFile(target, []byte("old"), 0600); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink("target", link); err != nil {
			t.Skipf("symlinks unavailable: %v", err)
		}
		if err := pullArchiveTo(t, link, args...); err != nil {
			t.Fatal(err)
		}
		if info, err := os.Lstat(link); err != nil || info.Mode()&os.ModeSymlink == 0 {
			t.Fatalf("symlink replaced: %v, %v", info, err)
		}
		if info, err := os.Stat(target); err != nil || runtime.GOOS != "windows" && info.Mode().Perm() != 0600 {
			t.Fatalf("target permissions: %v, %v", info, err)
		}
		if got := archiveContents(t, target); got["file"] != "payload" {
			t.Errorf("target contents = %v", got)
		}
		assertTree(t, dir, "link", "target")
	})
	t.Run("read only", func(t *testing.T) {
		name := filepath.Join(t.TempDir(), "readonly")
		if err := os.WriteFile(name, []byte("old"), 0444); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if err := os.Chmod(name, 0600); err != nil {
				t.Error(err)
			}
		})
		if f, err := os.OpenFile(name, os.O_WRONLY, 0); err == nil {
			f.Close()
			t.Skip("user can write read-only files")
		}
		if err := pullArchiveTo(t, name, args...); !errors.Is(err, os.ErrPermission) {
			t.Fatalf("got %v, want permission error", err)
		}
		if got, err := os.ReadFile(name); err != nil || string(got) != "old" {
			t.Fatalf("original replaced: %q, %v", got, err)
		}
	})
}

func TestPullArchiveRegistryHint(t *testing.T) {
	repo, _, _ := serveTaggedRegistry(t)
	opts := &pullOptions{
		Target: option.Target{Reference: "v1", RawReference: "example.com/repo:v1"},
		output: filepath.Join(t.TempDir(), "archive"),
	}
	err := runPullArchive(t.Context(), repo, opts, pullMetadataHandler{}, status.DiscardHandler{})
	if hint := oerrors.RecommendationOf(err); hint != "Use 'oras copy example.com/repo:v1 --to-oci-layout <layout-dir>' to pull all layers." {
		t.Errorf("unexpected error: %v", err)
	}
}
