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

package repo

import (
	"bytes"
	"context"
	"errors"
	"reflect"
	"testing"

	"github.com/oras-project/oras-go/v3"
	"github.com/oras-project/oras-go/v3/content/oci"
	"github.com/oras-project/oras-go/v3/errdef"
	"oras.land/oras/cmd/oras/internal/display/displaytest"
)

func newTagsTestLayout(t *testing.T) *oci.Store {
	t.Helper()
	ctx := context.Background()
	store, err := oci.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	desc, err := oras.PackManifest(ctx, store, oras.PackManifestVersion1_1, "application/example", oras.PackManifestOptions{})
	if err != nil {
		t.Fatal(err)
	}
	for _, tag := range []string{"v1", "v2"} {
		if err := store.Tag(ctx, desc, tag); err != nil {
			t.Fatal(err)
		}
	}
	return store
}

func Test_doShowTags_handlerCalls(t *testing.T) {
	recorder := &displaytest.CallRecorder{}
	handler := &displaytest.RecordingRepoTagsHandler{Recorder: recorder}
	if err := doShowTags(context.Background(), newTagsTestLayout(t), &showTagsOptions{}, "", "", handler); err != nil {
		t.Fatal(err)
	}
	if got, want := recorder.Snapshot(), []string{"OnTagListed", "OnTagListed", "Render"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("handler calls = %v, want %v", got, want)
	}
}

func Test_doShowTags_handlerErrorSkipsRender(t *testing.T) {
	wantedErr := errors.New("tag listing failed")
	recorder := &displaytest.CallRecorder{}
	handler := &displaytest.RecordingRepoTagsHandler{Recorder: recorder, TagListedErr: wantedErr}
	if err := doShowTags(context.Background(), newTagsTestLayout(t), &showTagsOptions{}, "", "", handler); !errors.Is(err, wantedErr) {
		t.Fatalf("doShowTags() error = %v, want %v", err, wantedErr)
	}
	if got, want := recorder.Snapshot(), []string{"OnTagListed"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("handler calls = %v, want %v", got, want)
	}
}

func newScopedTagsTestLayout(t *testing.T) (root, digest string) {
	t.Helper()
	ctx := context.Background()
	root = t.TempDir()
	store, err := oci.New(root)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	desc, err := oras.PackManifest(ctx, store, oras.PackManifestVersion1_1, "application/vnd.test", oras.PackManifestOptions{})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	for _, ref := range []string{"example.com/repo:v1", "example.com/repo:v2", "other.com/other:v9"} {
		if err := store.Tag(ctx, desc, ref); err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
	}
	return root, desc.Digest.String()
}

func runShowTags(t *testing.T, args ...string) (string, error) {
	t.Helper()
	var out bytes.Buffer
	cmd := showTagsCmd()
	cmd.SetContext(context.Background())
	cmd.SetOut(&out)
	cmd.SetArgs(args)
	err := cmd.Execute()
	return out.String(), err
}

func Test_showTags_ociLayoutPathWithTagReference(t *testing.T) {
	root, _ := newScopedTagsTestLayout(t)
	out, err := runShowTags(t, "--oci-layout-path", root, "example.com/repo:v1")
	if err != nil {
		t.Fatalf("repo tags error = %v", err)
	}
	if got, want := out, "v1\nv2\n"; got != want {
		t.Errorf("repo tags output = %q, want %q", got, want)
	}
}

func Test_showTags_ociLayoutPathWithDigestReference(t *testing.T) {
	root, digest := newScopedTagsTestLayout(t)
	out, err := runShowTags(t, "--oci-layout-path", root, "example.com/repo@"+digest)
	if err != nil {
		t.Fatalf("repo tags error = %v", err)
	}
	if got, want := out, "v1\nv2\n"; got != want {
		t.Errorf("repo tags output = %q, want %q", got, want)
	}
}

func Test_showTags_ociLayoutPathWithBareDigest(t *testing.T) {
	root, digest := newScopedTagsTestLayout(t)
	out, err := runShowTags(t, "--oci-layout-path", root, digest)
	if err != nil {
		t.Fatalf("repo tags error = %v", err)
	}
	if got, want := out, "example.com/repo:v1\nexample.com/repo:v2\nother.com/other:v9\n"; got != want {
		t.Errorf("repo tags output = %q, want %q", got, want)
	}
}

func Test_showTags_ociLayoutPathWithLast(t *testing.T) {
	root, digest := newScopedTagsTestLayout(t)
	tests := []struct {
		name string
		args []string
		want string
	}{
		{
			name: "repository",
			args: []string{"example.com/repo", "--last", "v1"},
			want: "v2\n",
		},
		{
			name: "tag reference",
			args: []string{"example.com/repo:v1", "--last", "v1"},
			want: "v2\n",
		},
		{
			name: "digest reference",
			args: []string{"example.com/repo@" + digest, "--last", "v1"},
			want: "v2\n",
		},
		{
			name: "bare digest",
			args: []string{digest, "--last", "example.com/repo:v1"},
			want: "example.com/repo:v2\nother.com/other:v9\n",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			out, err := runShowTags(t, append([]string{"--oci-layout-path", root}, tt.args...)...)
			if err != nil {
				t.Fatalf("repo tags error = %v", err)
			}
			if out != tt.want {
				t.Errorf("repo tags output = %q, want %q", out, tt.want)
			}
		})
	}
}

func Test_showTags_ociLayoutPathWithRepository(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	store, err := oci.New(root)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	desc, err := oras.PackManifest(ctx, store, oras.PackManifestVersion1_1, "application/vnd.test", oras.PackManifestOptions{})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	for _, ref := range []string{"localhost:5000/hello:v1", "localhost:5000/hello:v2", "localhost:5000/other:v3"} {
		if err := store.Tag(ctx, desc, ref); err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
	}

	var out bytes.Buffer
	cmd := showTagsCmd()
	cmd.SetContext(ctx)
	cmd.SetOut(&out)
	cmd.SetArgs([]string{"--oci-layout-path", root, "localhost:5000/hello"})
	if err := cmd.Execute(); err != nil {
		t.Fatalf("repo tags error = %v", err)
	}
	if got, want := out.String(), "v1\nv2\n"; got != want {
		t.Errorf("repo tags output = %q, want %q", got, want)
	}
}

func Test_showTags_ociLayoutPathWithMissingDigest(t *testing.T) {
	root, _ := newScopedTagsTestLayout(t)
	missing := "sha256:0000000000000000000000000000000000000000000000000000000000000000"
	for _, ref := range []string{"example.com/repo@" + missing, missing} {
		if _, err := runShowTags(t, "--oci-layout-path", root, ref); !errors.Is(err, errdef.ErrNotFound) {
			t.Errorf("repo tags %s error = %v, want %v", ref, err, errdef.ErrNotFound)
		}
	}
}
