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
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/oras-project/oras-go/v3/registry/remote"
	"github.com/spf13/cobra"
	"oras.land/oras/cmd/oras/internal/display/displaytest"
)

func Test_emitRepositories_filtersAndStopsOnError(t *testing.T) {
	wantedErr := errors.New("listing failed")
	recorder := &displaytest.CallRecorder{}
	handler := &displaytest.RecordingRepoListHandler{Recorder: recorder, RepositoryListedErr: wantedErr}
	err := emitRepositories([]string{"other/b", "example/a", "example/c"}, "example/", handler)
	if !errors.Is(err, wantedErr) {
		t.Fatalf("emitRepositories() error = %v, want %v", err, wantedErr)
	}
	if got, want := recorder.Snapshot(), []string{"OnRepositoryListed:example/a"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("handler calls = %v, want %v", got, want)
	}
}

func newCatalogTestRegistry(t *testing.T) *remote.Registry {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v2/_catalog" {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write([]byte(`{"repositories":["example/a","other/b"]}`))
	}))
	t.Cleanup(server.Close)
	reg, err := remote.NewRegistry(strings.TrimPrefix(server.URL, "http://"))
	if err != nil {
		t.Fatal(err)
	}
	reg.PlainHTTP = true
	return reg
}

func Test_doListRepository_handlerCalls(t *testing.T) {
	recorder := &displaytest.CallRecorder{}
	handler := &displaytest.RecordingRepoListHandler{Recorder: recorder}
	if err := doListRepository(context.Background(), newCatalogTestRegistry(t), "", "example/", handler, 0); err != nil {
		t.Fatal(err)
	}
	if got, want := recorder.Snapshot(), []string{"OnRepositoryListed:example/a", "Render"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("handler calls = %v, want %v", got, want)
	}
}

func Test_doListRepository_handlerErrorSkipsRender(t *testing.T) {
	wantedErr := errors.New("listing failed")
	recorder := &displaytest.CallRecorder{}
	handler := &displaytest.RecordingRepoListHandler{Recorder: recorder, RepositoryListedErr: wantedErr}
	if err := doListRepository(context.Background(), newCatalogTestRegistry(t), "", "", handler, 0); !errors.Is(err, wantedErr) {
		t.Fatalf("doListRepository() error = %v, want %v", err, wantedErr)
	}
	if got, want := recorder.Snapshot(), []string{"OnRepositoryListed:example/a"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("handler calls = %v, want %v", got, want)
	}
}

func Test_doListRepository_lastUnderNamespace(t *testing.T) {
	repos := []string{"alpha", "ns/a", "ns/b", "ns/c", "zeta"}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v2/_catalog" {
			http.NotFound(w, r)
			return
		}
		last := r.URL.Query().Get("last")
		var listed []string
		for _, repo := range repos {
			if repo > last {
				listed = append(listed, repo)
			}
		}
		_ = json.NewEncoder(w).Encode(map[string][]string{"repositories": listed})
	}))
	t.Cleanup(server.Close)
	reg, err := remote.NewRegistry(strings.TrimPrefix(server.URL, "http://"))
	if err != nil {
		t.Fatal(err)
	}
	reg.PlainHTTP = true

	tests := []struct {
		name string
		last string
	}{
		{"repository under the namespace", "a"},
		{"full repository name", "ns/a"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			recorder := &displaytest.CallRecorder{}
			handler := &displaytest.RecordingRepoListHandler{Recorder: recorder}
			if err := doListRepository(context.Background(), reg, tt.last, "ns/", handler, 0); err != nil {
				t.Fatal(err)
			}
			want := []string{"OnRepositoryListed:ns/b", "OnRepositoryListed:ns/c", "Render"}
			if got := recorder.Snapshot(); !reflect.DeepEqual(got, want) {
				t.Fatalf("handler calls = %v, want %v", got, want)
			}
		})
	}
}

type testTagLister []string

func (l testTagLister) Tags(_ context.Context, _ string, fn func(tags []string) error) error {
	return fn(l)
}

func Test_doListLayoutRepository(t *testing.T) {
	tags := testTagLister{
		"v1",
		"bar.example.com/dev/hello-world:v1",
		"bar.example.com/dev/hello-world:v2",
		"bar.example.com/dev/zoo:v1",
		"bar.example.com/something/else:latest",
		"foo.example.com/test:v1",
	}
	tests := []struct {
		name      string
		hostname  string
		last      string
		namespace string
		want      []string
	}{
		{"all", "", "", "", []string{"bar.example.com/dev/hello-world", "bar.example.com/dev/zoo", "bar.example.com/something/else", "foo.example.com/test"}},
		{"registry", "bar.example.com", "", "", []string{"dev/hello-world", "dev/zoo", "something/else"}},
		{"namespace", "bar.example.com", "", "dev/", []string{"dev/hello-world", "dev/zoo"}},
		{"namespace with last", "bar.example.com", "hello-world", "dev/", []string{"dev/zoo"}},
		{"namespace with full last", "bar.example.com", "dev/hello-world", "dev/", []string{"dev/zoo"}},
		{"last", "", "bar.example.com/something/else", "", []string{"foo.example.com/test"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			recorder := &displaytest.CallRecorder{}
			handler := &displaytest.RecordingRepoListHandler{Recorder: recorder}
			if err := doListLayoutRepository(context.Background(), tags, tt.hostname, tt.last, tt.namespace, handler, 0); err != nil {
				t.Fatal(err)
			}
			var want []string
			for _, repo := range tt.want {
				want = append(want, "OnRepositoryListed:"+repo)
			}
			want = append(want, "Render")
			if got := recorder.Snapshot(); !reflect.DeepEqual(got, want) {
				t.Fatalf("handler calls = %v, want %v", got, want)
			}
		})
	}
}

func runListRepos(t *testing.T, args ...string) (string, error) {
	t.Helper()
	var out bytes.Buffer
	// run under a parent command, as the CLI does, since argument errors
	// include the parent command path
	parent := &cobra.Command{Use: "repo", SilenceUsage: true}
	parent.AddCommand(listCmd())
	parent.SetContext(context.Background())
	parent.SetOut(&out)
	parent.SetErr(&bytes.Buffer{})
	parent.SetArgs(append([]string{"ls"}, args...))
	err := parent.Execute()
	return out.String(), err
}

func Test_listCmd_ociLayoutPath(t *testing.T) {
	root, _ := newScopedTagsTestLayout(t)
	notTar := filepath.Join(t.TempDir(), "layout.tar")
	if err := os.WriteFile(notTar, []byte("not a tar"), 0600); err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		name    string
		args    []string
		want    string
		wantErr bool
	}{
		{"all", []string{"--oci-layout-path", root}, "example.com/repo\nother.com/other\n", false},
		{"registry", []string{"--oci-layout-path", root, "example.com"}, "repo\n", false},
		{"too many args", []string{"--oci-layout-path", root, "a.com", "b.com"}, "", true},
		{"invalid registry", []string{"--oci-layout-path", root, "example.com/repo:v1"}, "", true},
		{"missing path", []string{"--oci-layout-path", filepath.Join(root, "missing")}, "", true},
		{"not a tar", []string{"--oci-layout-path", notTar}, "", true},
		{"no registry without layout", []string{}, "", true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := runListRepos(t, tt.args...)
			if (err != nil) != tt.wantErr {
				t.Fatalf("repo ls error = %v, wantErr %v", err, tt.wantErr)
			}
			if !tt.wantErr && got != tt.want {
				t.Errorf("repo ls output = %q, want %q", got, tt.want)
			}
		})
	}
}

func Test_listCmd_ociLayoutPath_missingPath(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "missing")
	_, err := runListRepos(t, "--oci-layout-path", missing)
	if !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("repo ls error = %v, want %v", err, os.ErrNotExist)
	}
	if want := "invalid argument"; !strings.Contains(err.Error(), want) || !strings.Contains(err.Error(), "failed to find path") {
		t.Errorf("repo ls error = %q, want it to contain %q and \"failed to find path\"", err, want)
	}
}

type errTagLister struct{ err error }

func (l errTagLister) Tags(context.Context, string, func([]string) error) error {
	return l.err
}

func Test_doListLayoutRepository_errors(t *testing.T) {
	wantedErr := errors.New("listing failed")
	handler := &displaytest.RecordingRepoListHandler{Recorder: &displaytest.CallRecorder{}}
	if err := doListLayoutRepository(context.Background(), errTagLister{wantedErr}, "", "", "", handler, 0); !errors.Is(err, wantedErr) {
		t.Errorf("doListLayoutRepository() error = %v, want %v", err, wantedErr)
	}
	handler = &displaytest.RecordingRepoListHandler{Recorder: &displaytest.CallRecorder{}, RepositoryListedErr: wantedErr}
	if err := doListLayoutRepository(context.Background(), testTagLister{"a.com/b:v1"}, "", "", "", handler, 0); !errors.Is(err, wantedErr) {
		t.Errorf("doListLayoutRepository() error = %v, want %v", err, wantedErr)
	}
}

func newPaginatedCatalogTestServer(t *testing.T, pageSize int, repos []string) (*httptest.Server, *int) {
	t.Helper()
	requests := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests++
		if r.URL.Path != "/v2/_catalog" {
			http.NotFound(w, r)
			return
		}
		last := r.URL.Query().Get("last")
		var listed []string
		for _, repo := range repos {
			if repo > last {
				listed = append(listed, repo)
			}
		}
		if len(listed) > pageSize {
			listed = listed[:pageSize]
			nextLast := listed[len(listed)-1]
			w.Header().Set("Link", fmt.Sprintf("<%s/v2/_catalog?last=%s>; rel=\"next\"", "http://"+r.Host, nextLast))
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string][]string{"repositories": listed})
	}))
	t.Cleanup(server.Close)
	return server, &requests
}

func Test_doListRepository_limitZeroUnlimited(t *testing.T) {
	recorder := &displaytest.CallRecorder{}
	handler := &displaytest.RecordingRepoListHandler{Recorder: recorder}
	if err := doListRepository(context.Background(), newCatalogTestRegistry(t), "", "", handler, 0); err != nil {
		t.Fatal(err)
	}
	if got, want := recorder.Snapshot(), []string{"OnRepositoryListed:example/a", "OnRepositoryListed:other/b", "Render"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("handler calls = %v, want %v", got, want)
	}
}

func Test_doListRepository_limitPositive(t *testing.T) {
	recorder := &displaytest.CallRecorder{}
	handler := &displaytest.RecordingRepoListHandler{Recorder: recorder}
	if err := doListRepository(context.Background(), newCatalogTestRegistry(t), "", "", handler, 1); err != nil {
		t.Fatal(err)
	}
	if got, want := recorder.Snapshot(), []string{"OnRepositoryListed:example/a", "Render"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("handler calls = %v, want %v", got, want)
	}
}

func Test_doListRepository_limitBelowEqualAbove(t *testing.T) {
	repos := []string{"a", "b", "c"}
	server, _ := newPaginatedCatalogTestServer(t, 10, repos)
	reg, err := remote.NewRegistry(strings.TrimPrefix(server.URL, "http://"))
	if err != nil {
		t.Fatal(err)
	}
	reg.PlainHTTP = true
	tests := []struct {
		name  string
		limit int
		want  []string
	}{
		{"below", 2, []string{"OnRepositoryListed:a", "OnRepositoryListed:b", "Render"}},
		{"equal", 3, []string{"OnRepositoryListed:a", "OnRepositoryListed:b", "OnRepositoryListed:c", "Render"}},
		{"above", 10, []string{"OnRepositoryListed:a", "OnRepositoryListed:b", "OnRepositoryListed:c", "Render"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			recorder := &displaytest.CallRecorder{}
			handler := &displaytest.RecordingRepoListHandler{Recorder: recorder}
			if err := doListRepository(context.Background(), reg, "", "", handler, tt.limit); err != nil {
				t.Fatal(err)
			}
			if got := recorder.Snapshot(); !reflect.DeepEqual(got, tt.want) {
				t.Fatalf("handler calls = %v, want %v", got, tt.want)
			}
		})
	}
}

func Test_doListRepository_limitSpanningPages(t *testing.T) {
	repos := []string{"a", "b", "c", "d", "e"}
	server, _ := newPaginatedCatalogTestServer(t, 2, repos)
	reg, err := remote.NewRegistry(strings.TrimPrefix(server.URL, "http://"))
	if err != nil {
		t.Fatal(err)
	}
	reg.PlainHTTP = true
	recorder := &displaytest.CallRecorder{}
	handler := &displaytest.RecordingRepoListHandler{Recorder: recorder}
	if err := doListRepository(context.Background(), reg, "", "", handler, 3); err != nil {
		t.Fatal(err)
	}
	want := []string{"OnRepositoryListed:a", "OnRepositoryListed:b", "OnRepositoryListed:c", "Render"}
	if got := recorder.Snapshot(); !reflect.DeepEqual(got, want) {
		t.Fatalf("handler calls = %v, want %v", got, want)
	}
}

func Test_doListRepository_noAdditionalPageRequestAfterLimit(t *testing.T) {
	repos := []string{"a", "b", "c", "d", "e"}
	server, requests := newPaginatedCatalogTestServer(t, 2, repos)
	reg, err := remote.NewRegistry(strings.TrimPrefix(server.URL, "http://"))
	if err != nil {
		t.Fatal(err)
	}
	reg.PlainHTTP = true
	recorder := &displaytest.CallRecorder{}
	handler := &displaytest.RecordingRepoListHandler{Recorder: recorder}
	if err := doListRepository(context.Background(), reg, "", "", handler, 2); err != nil {
		t.Fatal(err)
	}
	if *requests != 1 {
		t.Fatalf("requests = %d, want 1", *requests)
	}
}

func Test_doListRepository_counterNotResetBetweenPages(t *testing.T) {
	repos := []string{"a", "b", "c", "d", "e"}
	server, _ := newPaginatedCatalogTestServer(t, 2, repos)
	reg, err := remote.NewRegistry(strings.TrimPrefix(server.URL, "http://"))
	if err != nil {
		t.Fatal(err)
	}
	reg.PlainHTTP = true
	recorder := &displaytest.CallRecorder{}
	handler := &displaytest.RecordingRepoListHandler{Recorder: recorder}
	if err := doListRepository(context.Background(), reg, "", "", handler, 3); err != nil {
		t.Fatal(err)
	}
	want := []string{"OnRepositoryListed:a", "OnRepositoryListed:b", "OnRepositoryListed:c", "Render"}
	if got := recorder.Snapshot(); !reflect.DeepEqual(got, want) {
		t.Fatalf("handler calls = %v, want %v", got, want)
	}
}

func Test_doListRepository_namespaceFilteringWithLimit(t *testing.T) {
	recorder := &displaytest.CallRecorder{}
	handler := &displaytest.RecordingRepoListHandler{Recorder: recorder}
	if err := doListRepository(context.Background(), newCatalogTestRegistry(t), "", "example/", handler, 1); err != nil {
		t.Fatal(err)
	}
	if got, want := recorder.Snapshot(), []string{"OnRepositoryListed:example/a", "Render"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("handler calls = %v, want %v", got, want)
	}
}

func Test_doListRepository_lastCombinedWithLimit(t *testing.T) {
	repos := []string{"ns/a", "ns/b", "ns/c"}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v2/_catalog" {
			http.NotFound(w, r)
			return
		}
		last := r.URL.Query().Get("last")
		var listed []string
		for _, repo := range repos {
			if repo > last {
				listed = append(listed, repo)
			}
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string][]string{"repositories": listed})
	}))
	t.Cleanup(server.Close)
	reg, err := remote.NewRegistry(strings.TrimPrefix(server.URL, "http://"))
	if err != nil {
		t.Fatal(err)
	}
	reg.PlainHTTP = true
	recorder := &displaytest.CallRecorder{}
	handler := &displaytest.RecordingRepoListHandler{Recorder: recorder}
	if err := doListRepository(context.Background(), reg, "ns/a", "ns/", handler, 1); err != nil {
		t.Fatal(err)
	}
	want := []string{"OnRepositoryListed:ns/b", "Render"}
	if got := recorder.Snapshot(); !reflect.DeepEqual(got, want) {
		t.Fatalf("handler calls = %v, want %v", got, want)
	}
}

func Test_doListRepository_handlerErrorPropagatesWithLimit(t *testing.T) {
	wantedErr := errors.New("listing failed")
	recorder := &displaytest.CallRecorder{}
	handler := &displaytest.RecordingRepoListHandler{Recorder: recorder, RepositoryListedErr: wantedErr}
	if err := doListRepository(context.Background(), newCatalogTestRegistry(t), "", "", handler, 2); !errors.Is(err, wantedErr) {
		t.Fatalf("doListRepository() error = %v, want %v", err, wantedErr)
	}
	if got, want := recorder.Snapshot(), []string{"OnRepositoryListed:example/a"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("handler calls = %v, want %v", got, want)
	}
}

func Test_doListLayoutRepository_limit(t *testing.T) {
	tags := testTagLister{
		"bar.example.com/dev/hello-world:v1",
		"bar.example.com/dev/hello-world:v2",
		"bar.example.com/dev/zoo:v1",
	}
	recorder := &displaytest.CallRecorder{}
	handler := &displaytest.RecordingRepoListHandler{Recorder: recorder}
	if err := doListLayoutRepository(context.Background(), tags, "bar.example.com", "", "", handler, 1); err != nil {
		t.Fatal(err)
	}
	want := []string{"OnRepositoryListed:dev/hello-world", "Render"}
	if got := recorder.Snapshot(); !reflect.DeepEqual(got, want) {
		t.Fatalf("handler calls = %v, want %v", got, want)
	}
}

func Test_listCmd_limitNegative(t *testing.T) {
	_, err := runListRepos(t, "localhost:5000", "--limit", "-1")
	if err == nil {
		t.Fatal("expected error for negative limit")
	}
	if !strings.Contains(err.Error(), "must be non-negative") {
		t.Fatalf("error = %q, want contains %q", err, "must be non-negative")
	}
}

func Test_listCmd_limitJSONOutput(t *testing.T) {
	root, _ := newScopedTagsTestLayout(t)
	got, err := runListRepos(t, "--oci-layout-path", root, "--limit", "1", "--format", "json")
	if err != nil {
		t.Fatal(err)
	}
	var out struct {
		Repositories []string `json:"repositories"`
	}
	if err := json.Unmarshal([]byte(got), &out); err != nil {
		t.Fatalf("failed to unmarshal JSON: %v", err)
	}
	if len(out.Repositories) != 1 {
		t.Errorf("repositories = %v, want length 1", out.Repositories)
	} else if out.Repositories[0] != "example.com/repo" {
		t.Errorf("repositories = %v, want [example.com/repo]", out.Repositories)
	}
}

func Test_doListLayoutRepository_namespaceFilteringWithLimit(t *testing.T) {
	tags := testTagLister{
		"zzz.example.com/aaa/repo:v1",
		"zzz.example.com/ns/repo:v1",
		"zzz.example.com/ns/other:v1",
	}
	recorder := &displaytest.CallRecorder{}
	handler := &displaytest.RecordingRepoListHandler{Recorder: recorder}
	if err := doListLayoutRepository(context.Background(), tags, "zzz.example.com", "", "ns/", handler, 1); err != nil {
		t.Fatal(err)
	}
	want := []string{"OnRepositoryListed:ns/other", "Render"}
	if got := recorder.Snapshot(); !reflect.DeepEqual(got, want) {
		t.Fatalf("handler calls = %v, want %v", got, want)
	}
}
