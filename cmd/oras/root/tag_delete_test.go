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
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	ocispec "github.com/opencontainers/image-spec/specs-go/v1"
	"github.com/oras-project/oras-go/v3"
	"github.com/oras-project/oras-go/v3/content/oci"
	"github.com/spf13/cobra"
)

// runTagDelete runs the tag command and returns its output and error text.
func runTagDelete(t *testing.T, stdin string, args ...string) (string, error) {
	t.Helper()
	var out bytes.Buffer
	cmd := &cobra.Command{Use: "oras"}
	cmd.AddCommand(tagCmd())
	cmd.SetContext(context.Background())
	cmd.SetIn(strings.NewReader(stdin))
	cmd.SetOut(&out)
	cmd.SetErr(&out)
	cmd.SetArgs(append([]string{"tag"}, args...))
	err := cmd.Execute()
	return out.String(), err
}

// tagDeleteServer serves one manifest for every reference except "missing", and
// answers a DELETE with status and body. It returns the host and the paths of
// the DELETE requests.
func tagDeleteServer(t *testing.T, status int, body string) (string, *[]string) {
	t.Helper()
	var deleted []string
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/missing"):
			w.WriteHeader(http.StatusNotFound)
		case r.Method == http.MethodHead:
			w.Header().Set("Content-Type", ocispec.MediaTypeImageManifest)
			w.Header().Set("Docker-Content-Digest", ocispec.DescriptorEmptyJSON.Digest.String())
			w.Header().Set("Content-Length", "2")
		case r.Method == http.MethodDelete:
			deleted = append(deleted, r.URL.Path)
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(status)
			_, _ = w.Write([]byte(body))
		default:
			w.WriteHeader(http.StatusInternalServerError)
		}
	}))
	t.Cleanup(ts.Close)
	return strings.TrimPrefix(ts.URL, "http://"), &deleted
}

func Test_deleteTag_remote(t *testing.T) {
	host, deleted := tagDeleteServer(t, http.StatusAccepted, "")
	out, err := runTagDelete(t, "", "--plain-http", "--delete", "--force", host+"/test:bad")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if want := []string{"/v2/test/manifests/bad"}; !slices.Equal(*deleted, want) {
		t.Errorf("DELETE paths = %v, want %v", *deleted, want)
	}
	want := fmt.Sprintf("Deleted tag [registry] %s/test:bad\nDigest: %s\n", host, ocispec.DescriptorEmptyJSON.Digest)
	if !strings.Contains(out, want) {
		t.Errorf("output = %q, want it to contain %q", out, want)
	}
}

func Test_deleteTag_checksManifest(t *testing.T) {
	for _, tt := range []struct {
		name   string
		status int
		want   string
	}{
		{"kept", http.StatusOK, ""},
		{"also deleted", http.StatusNotFound, "the registry also deleted the manifest " + ocispec.DescriptorEmptyJSON.Digest.String()},
		{"unknown", http.StatusForbidden, "unable to check that the manifest"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method == http.MethodDelete {
					w.WriteHeader(http.StatusAccepted)
					return
				}
				w.Header().Set("Content-Type", ocispec.MediaTypeImageManifest)
				w.Header().Set("Docker-Content-Digest", ocispec.DescriptorEmptyJSON.Digest.String())
				w.Header().Set("Content-Length", "2")
				if strings.Contains(r.URL.Path, "sha256:") {
					w.WriteHeader(tt.status)
				}
			}))
			defer ts.Close()
			out, err := runTagDelete(t, "", "--plain-http", "--delete", "--force", strings.TrimPrefix(ts.URL, "http://")+"/test:bad")
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if !strings.Contains(out, "Deleted tag") {
				t.Errorf("output = %q, want it to report the deleted tag", out)
			}
			if tt.want == "" && strings.Contains(out, "manifest") {
				t.Errorf("output = %q, want no warning", out)
			}
			if !strings.Contains(out, tt.want) {
				t.Errorf("output = %q, want it to contain %q", out, tt.want)
			}
		})
	}
}

func Test_deleteTag_missingLayout(t *testing.T) {
	ref := filepath.Join(t.TempDir(), "none") + ":bad"
	if _, err := runTagDelete(t, "", "--delete", "--oci-layout", ref); err == nil {
		t.Error("expected an error without --force")
	}
	out, err := runTagDelete(t, "", "--delete", "--force", "--oci-layout", ref)
	if err != nil {
		t.Fatalf("unexpected error with --force: %v", err)
	}
	if !strings.Contains(out, "Missing "+ref) {
		t.Errorf("output = %q, want it to report the missing tag", out)
	}
}

func Test_deleteTag_confirmation(t *testing.T) {
	for _, tt := range []struct {
		stdin string
		want  int
	}{{"y\n", 1}, {"n\n", 0}, {"", 0}} {
		host, deleted := tagDeleteServer(t, http.StatusAccepted, "")
		if _, err := runTagDelete(t, tt.stdin, "--plain-http", "--delete", host+"/test:bad"); err != nil {
			t.Fatalf("answer %q: unexpected error: %v", tt.stdin, err)
		}
		if len(*deleted) != tt.want {
			t.Errorf("answer %q: got %d DELETE requests, want %d", tt.stdin, len(*deleted), tt.want)
		}
	}
}

func Test_deleteTag_missing(t *testing.T) {
	host, deleted := tagDeleteServer(t, http.StatusAccepted, "")
	ref := host + "/test:missing"
	if _, err := runTagDelete(t, "", "--plain-http", "--delete", ref); err == nil || !strings.HasSuffix(err.Error(), ref+": the specified tag does not exist") {
		t.Errorf("error = %v, want a missing tag error", err)
	}
	out, err := runTagDelete(t, "", "--plain-http", "--delete", "--force", ref)
	if err != nil {
		t.Fatalf("unexpected error with --force: %v", err)
	}
	if !strings.Contains(out, "Missing "+ref) {
		t.Errorf("output = %q, want it to report the missing tag", out)
	}
	if len(*deleted) != 0 {
		t.Errorf("unexpected DELETE requests: %v", *deleted)
	}
}

func Test_deleteTag_registryError(t *testing.T) {
	const hint = "may not support deleting tags"
	for _, tt := range []struct {
		status   int
		body     string
		wantHint bool
	}{
		{http.StatusBadRequest, `{"errors":[{"code":"DIGEST_INVALID","message":"provided digest did not match"}]}`, true},
		{http.StatusMethodNotAllowed, `{"errors":[{"code":"UNSUPPORTED","message":"unsupported"}]}`, true},
		{http.StatusForbidden, `{"errors":[{"code":"DENIED","message":"denied"}]}`, false},
	} {
		host, _ := tagDeleteServer(t, tt.status, tt.body)
		_, err := runTagDelete(t, "", "--plain-http", "--delete", "--force", host+"/test:bad")
		if err == nil {
			t.Fatalf("status %d: expected an error", tt.status)
		}
		if got := strings.Contains(err.Error(), hint); got != tt.wantHint {
			t.Errorf("status %d: error = %q, contains hint = %v, want %v", tt.status, err, got, tt.wantHint)
		}
	}
}

func Test_deleteTag_ociLayout(t *testing.T) {
	ctx := context.Background()
	root := filepath.Join(t.TempDir(), "layout")
	store, err := oci.New(root)
	if err != nil {
		t.Fatal(err)
	}
	desc, err := oras.PackManifest(ctx, store, oras.PackManifestVersion1_1, "application/vnd.test", oras.PackManifestOptions{})
	if err != nil {
		t.Fatal(err)
	}
	tags := []string{"good", "bad", "example.com/foo:good", "example.com/foo:bad"}
	for _, tag := range tags {
		if err := store.Tag(ctx, desc, tag); err != nil {
			t.Fatal(err)
		}
	}
	for _, args := range [][]string{
		{"--oci-layout", root + ":bad"},
		{"--oci-layout-path", root, "example.com/foo:bad"},
	} {
		if _, err := runTagDelete(t, "", append([]string{"--delete", "--force"}, args...)...); err != nil {
			t.Fatalf("%v: unexpected error: %v", args, err)
		}
	}

	store, err = oci.New(root)
	if err != nil {
		t.Fatal(err)
	}
	for i, tag := range tags {
		got, err := store.Resolve(ctx, tag)
		if kept := i%2 == 0; kept != (err == nil) {
			t.Errorf("Resolve(%q) error = %v, want kept = %v", tag, err, kept)
		} else if kept && got.Digest != desc.Digest {
			t.Errorf("Resolve(%q) = %v, want %v", tag, got.Digest, desc.Digest)
		}
	}
}

func Test_deleteTag_invalidArguments(t *testing.T) {
	digest := ocispec.DescriptorEmptyJSON.Digest.String()
	for _, tt := range []struct {
		name string
		args []string
		want string
	}{
		{"digest", []string{"--delete", "--force", "localhost:5000/test@" + digest}, "a digest is not a tag"},
		{"digest with --oci-layout-path", []string{"--delete", "--force", "--oci-layout-path", "layout", "example.com/foo@" + digest}, "a digest is not a tag"},
		{"no tag", []string{"--delete", "--force", "localhost:5000/test"}, "no tag specified\nUsage: oras tag --delete [flags] <name>:<tag>\nPlease specify a reference in the form of \"<name>:<tag>\"."},
		{"two arguments", []string{"--delete", "localhost:5000/test:a", "b"}, "exactly 1 argument but got 2\nUsage: oras tag --delete [flags] <name>:<tag>\n"},
		{"tagging usage", []string{"localhost:5000/test:a"}, "Usage: oras tag [flags] <name>{:<tag>|@<digest>} <new_tag> [...]\n"},
		{"with concurrency", []string{"--delete", "--concurrency", "2", "localhost:5000/test:a"}, "cannot be used at the same time"},
		{"force without delete", []string{"--force", "localhost:5000/test:a", "b"}, "--force can only be used with --delete"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if _, err := runTagDelete(t, "", tt.args...); err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Errorf("error = %v, want it to contain %q", err, tt.want)
			}
		})
	}
}
