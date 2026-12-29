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
package blob

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/opencontainers/go-digest"
	"github.com/oras-project/oras-go/v3/content"
	"github.com/oras-project/oras-go/v3/registry/remote"
	"github.com/sirupsen/logrus"
	logrustest "github.com/sirupsen/logrus/hooks/test"
	"oras.land/oras/cmd/oras/internal/display/status/console"
	oerrors "oras.land/oras/cmd/oras/internal/errors"
	"oras.land/oras/cmd/oras/internal/output"
	"oras.land/oras/internal/testutils"
)

// blobServer serves a single blob and records the GET requests for it.
type blobServer struct {
	blob         []byte
	ignoreRange  bool // reply 200 with the whole blob to range requests
	rangeStatus  int  // reply this status to range requests
	dropRange    bool // close the connection on range requests
	badDigest    bool // send a wrong Docker-Content-Digest header on range requests
	badDigestAll bool // send a wrong Docker-Content-Digest header on every GET
	cutAt        int  // drop the connection before this blob offset if positive

	// onGet is called in each GET request, if set
	onGet func()

	mu     sync.Mutex
	ranges []string
}

func (s *blobServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if !strings.Contains(r.URL.Path, "/blobs/") {
		w.WriteHeader(http.StatusOK)
		return
	}
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Accept-Ranges", "bytes") // even if ranges are ignored
	if r.Method == http.MethodHead {
		w.Header().Set("Content-Length", strconv.Itoa(len(s.blob)))
		return
	}
	requested := r.Header.Get("Range")
	s.mu.Lock()
	s.ranges = append(s.ranges, requested)
	s.mu.Unlock()
	if s.onGet != nil {
		s.onGet()
	}
	start := 0
	if requested != "" && s.dropRange {
		panic(http.ErrAbortHandler)
	}
	if requested != "" && s.rangeStatus != 0 {
		w.WriteHeader(s.rangeStatus)
		return
	}
	if (requested != "" && s.badDigest) || s.badDigestAll {
		w.Header().Set("Docker-Content-Digest", digest.FromBytes([]byte("wrong")).String())
	}
	status := http.StatusOK
	if requested != "" && !s.ignoreRange {
		if _, err := fmt.Sscanf(requested, "bytes=%d-", &start); err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, len(s.blob)-1, len(s.blob)))
		status = http.StatusPartialContent
	}
	w.Header().Set("Content-Length", strconv.Itoa(len(s.blob)-start))
	w.WriteHeader(status)
	end := len(s.blob)
	if s.cutAt > 0 {
		end = max(s.cutAt, start)
	}
	_, _ = w.Write(s.blob[start:end])
}

// requestedRanges returns the Range header of each GET request so far.
func (s *blobServer) requestedRanges() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.ranges)
}

// resumeFixture is an output path to fetch the blob of a server to.
type resumeFixture struct {
	server  *blobServer
	origin  *remote.Repository
	opts    fetchBlobOptions
	logger  logrus.FieldLogger
	logs    *logrustest.Hook
	output  string
	partial string
}

func newResumeFixture(t *testing.T) *resumeFixture {
	t.Helper()
	t.Setenv("ORAS_CACHE", "")
	cacheDir := testutils.SetUserCacheDir(t)
	server := &blobServer{blob: bytes.Repeat([]byte("0123456789"), 10)}
	ts := httptest.NewServer(server)
	t.Cleanup(ts.Close)
	repo, err := remote.NewRepository(strings.TrimPrefix(ts.URL, "http://") + "/test")
	if err != nil {
		t.Fatal(err)
	}
	repo.Registry.PlainHTTP = true
	dgst := digest.FromBytes(server.blob)
	f := &resumeFixture{server: server, origin: repo, output: filepath.Join(t.TempDir(), "blob")}
	f.logger, f.logs = logrustest.NewNullLogger()
	f.partial = filepath.Join(cacheDir, "oras", "partial", "sha256-"+dgst.Encoded()+".partial")
	f.opts.Reference = dgst.String()
	f.opts.outputPath = f.output
	f.opts.resume = true
	return f
}

func (f *resumeFixture) fetch(t *testing.T) error {
	t.Helper()
	blobs := f.origin.Blobs()
	src, err := f.opts.CachedTarget(blobs)
	if err != nil {
		t.Fatal(err)
	}
	_, err = f.opts.doResumableFetch(t.Context(), src, blobs, f.logger)
	return err
}

func (f *resumeFixture) writePartial(t *testing.T, data []byte) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(f.partial), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(f.partial, data, 0600); err != nil {
		t.Fatal(err)
	}
}

func (f *resumeFixture) checkFetched(t *testing.T) {
	t.Helper()
	if got, err := os.ReadFile(f.output); err != nil || !bytes.Equal(got, f.server.blob) {
		t.Fatalf("output = %q, %v, want %q", got, err, f.server.blob)
	}
	checkMissing(t, f.partial)
}

func (f *resumeFixture) checkRanges(t *testing.T, want ...string) {
	t.Helper()
	if got := f.server.requestedRanges(); !slices.Equal(got, want) {
		t.Fatalf("requested ranges = %q, want %q", got, want)
	}
}

func checkMissing(t *testing.T, path string) {
	t.Helper()
	if _, err := os.Stat(path); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("stat %s error = %v, want %v", path, err, fs.ErrNotExist)
	}
}

func Test_doResumableFetch_interrupted(t *testing.T) {
	f := newResumeFixture(t)

	// each interrupted run keeps what it received, not touching the output path
	for _, cut := range []int{30, 70} {
		f.server.cutAt = cut
		err := f.fetch(t)
		if err == nil || !strings.Contains(err.Error(), f.partial) {
			t.Fatalf("interrupted fetch error = %v, want it to mention %s", err, f.partial)
		}
		checkMissing(t, f.output)
		if got, err := os.ReadFile(f.partial); err != nil || !bytes.Equal(got, f.server.blob[:cut]) {
			t.Fatalf("partial file = %q, %v, want %q", got, err, f.server.blob[:cut])
		}
	}

	f.server.cutAt = 0
	if err := f.fetch(t); err != nil {
		t.Fatal(err)
	}
	f.checkFetched(t)
	f.checkRanges(t, "", "bytes=30-99", "bytes=70-99")
	if entries := f.logs.AllEntries(); len(entries) != 0 {
		t.Fatalf("got %d log entries, want none", len(entries))
	}
}

func Test_doResumableFetch_existingPartial(t *testing.T) {
	blob := bytes.Repeat([]byte("0123456789"), 10)
	tests := []struct {
		name    string
		partial []byte
		ranges  []string
	}{
		{name: "empty", partial: nil, ranges: []string{""}},
		{name: "complete", partial: blob, ranges: nil},
		{name: "larger than the blob", partial: append(bytes.Clone(blob), "extra"...), ranges: []string{""}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newResumeFixture(t)
			f.writePartial(t, tt.partial)
			if err := f.fetch(t); err != nil {
				t.Fatal(err)
			}
			f.checkFetched(t)
			f.checkRanges(t, tt.ranges...)
		})
	}
}

func Test_doResumableFetch_corruptedPartial(t *testing.T) {
	f := newResumeFixture(t)
	f.writePartial(t, []byte("corrupted"))
	if err := os.WriteFile(f.output, []byte("original"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := f.fetch(t); !errors.Is(err, content.ErrMismatchedDigest) {
		t.Fatalf("fetch error = %v, want %v", err, content.ErrMismatchedDigest)
	}
	checkMissing(t, f.partial)
	if got, err := os.ReadFile(f.output); err != nil || string(got) != "original" {
		t.Fatalf("output = %q, %v, want it unchanged", got, err)
	}
	// the next run starts over
	if err := f.fetch(t); err != nil {
		t.Fatal(err)
	}
	f.checkFetched(t)
}

func Test_doResumableFetch_rangeIgnored(t *testing.T) {
	f := newResumeFixture(t)
	f.server.ignoreRange = true
	f.writePartial(t, f.server.blob[:40])

	// an interruption during the full download does not lose earlier content
	f.server.cutAt = 20
	if err := f.fetch(t); err == nil {
		t.Fatal("interrupted fetch succeeded")
	}
	if got, err := os.ReadFile(f.partial); err != nil || !bytes.Equal(got, f.server.blob[:40]) {
		t.Fatalf("partial file = %q, %v, want %q", got, err, f.server.blob[:40])
	}

	f.server.cutAt = 0
	if err := f.fetch(t); err != nil {
		t.Fatal(err)
	}
	f.checkFetched(t)
}

func Test_doResumableFetch_rangeDenied(t *testing.T) {
	f := newResumeFixture(t)
	f.server.rangeStatus = http.StatusForbidden
	f.writePartial(t, f.server.blob[:40])
	if err := f.fetch(t); err == nil {
		t.Fatal("fetch succeeded, want the registry error")
	}
	f.checkRanges(t, "bytes=40-99")
	if got, err := os.ReadFile(f.partial); err != nil || !bytes.Equal(got, f.server.blob[:40]) {
		t.Fatalf("partial file = %q, %v, want it unchanged", got, err)
	}
}

func Test_doResumableFetch_rangeNotSatisfiable(t *testing.T) {
	f := newResumeFixture(t)
	f.server.rangeStatus = http.StatusRequestedRangeNotSatisfiable
	f.writePartial(t, f.server.blob[:40])
	if err := f.fetch(t); err != nil {
		t.Fatal(err)
	}
	f.checkFetched(t)
	f.checkRanges(t, "bytes=40-99", "")
	if entry := f.logs.LastEntry(); entry == nil || entry.Level != logrus.WarnLevel || !strings.Contains(entry.Message, "byte 40") {
		t.Fatalf("last log entry = %v, want a warning about the full download", entry)
	}
}

func Test_doResumableFetch_connectionDropped(t *testing.T) {
	f := newResumeFixture(t)
	f.server.dropRange = true
	f.writePartial(t, f.server.blob[:40])
	if err := f.fetch(t); err == nil {
		t.Fatal("fetch succeeded, want the connection error")
	}
	// the request may be retried, but never for the whole blob
	if got := f.server.requestedRanges(); len(got) == 0 || slices.Contains(got, "") {
		t.Fatalf("requested ranges = %q, want only range requests", got)
	}
	if got, err := os.ReadFile(f.partial); err != nil || !bytes.Equal(got, f.server.blob[:40]) {
		t.Fatalf("partial file = %q, %v, want it unchanged", got, err)
	}
}

func Test_doResumableFetch_cache(t *testing.T) {
	t.Run("hit", func(t *testing.T) {
		f := newResumeFixture(t)
		t.Setenv("ORAS_CACHE", t.TempDir())
		if err := f.fetch(t); err != nil { // prime the cache
			t.Fatal(err)
		}
		f.checkRanges(t, "")
		if err := os.Remove(f.output); err != nil {
			t.Fatal(err)
		}

		f.writePartial(t, f.server.blob[:40])
		if err := f.fetch(t); err != nil {
			t.Fatal(err)
		}
		f.checkFetched(t)
		f.checkRanges(t, "") // no further request for the content
	})
	t.Run("miss", func(t *testing.T) {
		f := newResumeFixture(t)
		t.Setenv("ORAS_CACHE", t.TempDir())
		f.writePartial(t, f.server.blob[:40])
		if err := f.fetch(t); err != nil {
			t.Fatal(err)
		}
		f.checkFetched(t)
		f.checkRanges(t, "bytes=40-99")
	})
}

func Test_doResumableFetch_concurrent(t *testing.T) {
	f := newResumeFixture(t)
	f.writePartial(t, f.server.blob[:40])
	requested := make(chan struct{})
	proceed := make(chan struct{})
	f.server.onGet = func() {
		close(requested)
		<-proceed
	}
	first := make(chan error, 1)
	go func() { first <- f.fetch(t) }()
	select {
	case <-requested:
	case err := <-first:
		t.Fatalf("first fetch returned %v before requesting the content", err)
	}

	// the second run fails at once, without touching what the first one uses
	err := f.fetch(t)
	close(proceed)
	if err == nil || !strings.Contains(err.Error(), "another run is already downloading") {
		t.Errorf("second fetch error = %v, want it to mention the other run", err)
	}
	if err := <-first; err != nil {
		t.Fatalf("first fetch error = %v", err)
	}
	f.checkFetched(t)
	f.checkRanges(t, "bytes=40-99")
}

func Test_doResumableFetch_tty(t *testing.T) {
	reader, device, err := testutils.NewPipe()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = device.Close() }()
	f := newResumeFixture(t)
	f.opts.TTY = console.NewFileTerminal(device)
	f.server.ignoreRange = true
	f.writePartial(t, f.server.blob[:40])
	if err := f.fetch(t); err != nil {
		t.Fatal(err)
	}
	f.checkFetched(t)
	if entries := f.logs.AllEntries(); len(entries) != 1 || entries[0].Level != logrus.WarnLevel {
		t.Fatalf("log entries = %v, want one warning", entries)
	}
	if err := testutils.MatchPipe(reader, device, "Downloaded  ", "100.00%", f.opts.Reference); err != nil {
		t.Fatal(err)
	}
}

func Test_fetchCmd_resumeRequiresFile(t *testing.T) {
	for _, args := range [][]string{
		{"--resume", "--descriptor"},
		{"--resume", "--output", "-"},
	} {
		cmd := fetchCmd()
		cmd.SetArgs(append(args, "localhost:5000/test@"+digest.FromString("test").String()))
		if err := cmd.Execute(); err == nil || !strings.Contains(err.Error(), "`--resume` requires") {
			t.Errorf("%v error = %v, want a --resume usage error", args, err)
		}
	}
}

func Test_doResumableFetch_otherOutput(t *testing.T) {
	f := newResumeFixture(t)
	f.server.cutAt = 40
	if err := f.fetch(t); err == nil {
		t.Fatal("interrupted fetch succeeded")
	}

	// the partial file belongs to the blob, not to the output path
	f.server.cutAt = 0
	f.output = filepath.Join(t.TempDir(), "other")
	f.opts.outputPath = f.output
	if err := f.fetch(t); err != nil {
		t.Fatal(err)
	}
	f.checkFetched(t)
	f.checkRanges(t, "", "bytes=40-99")
}

func Test_doResumableFetch_partialDirUnusable(t *testing.T) {
	f := newResumeFixture(t)
	t.Setenv(output.PartialDirEnv, "relative")
	err := f.fetch(t)
	var oerr *oerrors.Error
	if !errors.As(err, &oerr) || !strings.Contains(oerr.Recommendation, output.PartialDirEnv) {
		t.Fatalf("fetch() error = %v, want a recommendation to set %s", err, output.PartialDirEnv)
	}
	if !errors.Is(err, output.ErrPartialDirUnusable) {
		t.Errorf("fetch() error = %v, want %v", err, output.ErrPartialDirUnusable)
	}
}

// A blob saved under its digest in the directory for partial downloads is not
// mistaken for its partial file.
func Test_doResumableFetch_outputInPartialDir(t *testing.T) {
	f := newResumeFixture(t)
	dir := filepath.Join(t.TempDir(), "data")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv(output.PartialDirEnv, dir)
	dgst := digest.FromBytes(f.server.blob)
	f.partial = filepath.Join(dir, "sha256-"+dgst.Encoded()+".partial")
	f.output = filepath.Join(dir, "sha256-"+dgst.Encoded())
	f.opts.outputPath = f.output
	if err := f.fetch(t); err != nil {
		t.Fatal(err)
	}
	f.checkFetched(t)
}

func Test_doResumableFetch_partialDirShared(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the directory is not checked on Windows")
	}
	f := newResumeFixture(t)
	dir := filepath.Join(t.TempDir(), "partial")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	// e.g. after Kubernetes applied the fsGroup of a pod to the volume
	if err := os.Chmod(dir, 0770); err != nil {
		t.Fatal(err)
	}
	t.Setenv(output.PartialDirEnv, dir)
	err := f.fetch(t)
	var oerr *oerrors.Error
	if !errors.As(err, &oerr) || !strings.Contains(oerr.Recommendation, "fsGroupChangePolicy") {
		t.Fatalf("fetch() error = %v, want a recommendation about fsGroupChangePolicy", err)
	}
}

func Test_doResumableFetch_wrongDigestHeaderFallsBack(t *testing.T) {
	f := newResumeFixture(t)
	f.server.badDigest = true
	f.writePartial(t, f.server.blob[:50])
	if err := f.fetch(t); err != nil {
		t.Fatal(err)
	}
	f.checkFetched(t)
	f.checkRanges(t, "bytes=50-99", "")
}

func Test_doResumableFetch_wrongDigestHeaderOnWholeBlobKeepsPartial(t *testing.T) {
	f := newResumeFixture(t)
	f.server.badDigest = true
	f.server.badDigestAll = true
	f.writePartial(t, f.server.blob[:50])
	err := f.fetch(t)
	if err == nil || !errors.Is(err, content.ErrMismatchedDigest) {
		t.Fatalf("fetch error = %v, want %v", err, content.ErrMismatchedDigest)
	}
	got, err := os.ReadFile(f.partial)
	if err != nil || !bytes.Equal(got, f.server.blob[:50]) {
		t.Fatalf("partial = %q, %v, want %q", got, err, f.server.blob[:50])
	}
	f.checkRanges(t, "bytes=50-99", "")
}
