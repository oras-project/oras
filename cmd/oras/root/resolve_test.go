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
	"errors"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/opencontainers/go-digest"
	ocispec "github.com/opencontainers/image-spec/specs-go/v1"
	"github.com/oras-project/oras-go/v3"
	"github.com/oras-project/oras-go/v3/content/memory"
	"oras.land/oras/cmd/oras/internal/display/displaytest"
)

func Test_doResolve_callsInjectedHandler(t *testing.T) {
	ctx := context.Background()
	target := memory.New()
	desc, err := oras.PackManifest(ctx, target, oras.PackManifestVersion1_1, "application/example", oras.PackManifestOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if err := target.Tag(ctx, desc, "source"); err != nil {
		t.Fatal(err)
	}
	recorder := &displaytest.CallRecorder{}
	handler := &displaytest.RecordingResolveHandler{Recorder: recorder, Err: errors.New("resolve output failed")}
	err = doResolve(ctx, target, "source", oras.DefaultResolveOptions, handler)
	if !errors.Is(err, handler.Err) {
		t.Fatalf("doResolve() error = %v, want %v", err, handler.Err)
	}
	if got, want := recorder.Snapshot(), []string{"OnResolved"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("handler calls = %v, want %v", got, want)
	}
	if desc.Digest == "" {
		t.Fatal("PackManifest returned empty digest")
	}
}

func Test_doResolve_resolveError(t *testing.T) {
	err := doResolve(context.Background(), memory.New(), "missing", oras.DefaultResolveOptions, &displaytest.RecordingResolveHandler{Recorder: &displaytest.CallRecorder{}})
	if err == nil || !strings.Contains(err.Error(), "failed to resolve digest") {
		t.Fatalf("doResolve() error = %v, want wrapped resolve error", err)
	}
}

func Test_resolveCmd_debugLogsEachRetry(t *testing.T) {
	const failures = 2
	manifest := []byte(`{"schemaVersion":2}`)
	manifestDigest := digest.FromBytes(manifest).String()
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodHead || r.URL.Path != "/v2/test/manifests/v1" {
			t.Errorf("unexpected request %s %s", r.Method, r.URL)
			w.WriteHeader(http.StatusNotFound)
			return
		}
		if requests.Add(1) <= failures {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		w.Header().Set("Content-Type", ocispec.MediaTypeImageManifest)
		w.Header().Set("Docker-Content-Digest", manifestDigest)
		http.ServeContent(w, r, "", time.Time{}, bytes.NewReader(manifest))
	}))
	defer server.Close()

	t.Setenv("DOCKER_CONFIG", t.TempDir())
	var stdout, stderr bytes.Buffer
	cmd := resolveCmd()
	cmd.SetArgs([]string{"--debug", "--plain-http", strings.TrimPrefix(server.URL, "http://") + "/test:v1"})
	cmd.SetOut(&stdout)
	cmd.SetErr(&stderr)
	if err := cmd.ExecuteContext(context.Background()); err != nil {
		t.Fatalf("resolve error = %v", err)
	}
	if got := strings.TrimSpace(stdout.String()); got != manifestDigest {
		t.Errorf("stdout = %q, want %q", got, manifestDigest)
	}

	for _, tt := range []struct {
		text string
		want int
	}{
		{"[DEBUG]: HEAD\n", failures + 1},
		{"[DEBUG]: Response\n", failures + 1},
		{"  status=503 Service Unavailable\n", failures},
		{"  status=200 OK\n", 1},
	} {
		if got := strings.Count(stderr.String(), tt.text); got != tt.want {
			t.Errorf("got %d of %q in the debug log, want %d:\n%s", got, tt.text, tt.want, stderr.String())
		}
	}
}
