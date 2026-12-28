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
	"context"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"testing"
	"testing/iotest"

	"github.com/opencontainers/go-digest"
	ocispec "github.com/opencontainers/image-spec/specs-go/v1"
	"github.com/oras-project/oras-go/v3"
	"github.com/oras-project/oras-go/v3/content"
	"github.com/oras-project/oras-go/v3/content/memory"
	"oras.land/oras/cmd/oras/internal/display/status/console"
	"oras.land/oras/internal/testutils"
)

func Test_fetchBlobOptions_doFetch(t *testing.T) {
	// prepare
	reader, device, err := testutils.NewPipe()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = device.Close() }()
	src := memory.New()
	content := []byte("test")
	r := bytes.NewReader(content)
	desc := ocispec.Descriptor{
		MediaType: "application/octet-stream",
		Digest:    digest.FromBytes(content),
		Size:      int64(len(content)),
	}
	tag := "blob"
	ctx := context.Background()
	if err := src.Push(ctx, desc, r); err != nil {
		t.Fatal(err)
	}
	if err := src.Tag(ctx, desc, tag); err != nil {
		t.Fatal(err)
	}
	var opts fetchBlobOptions
	opts.Reference = tag
	opts.TTY = console.NewFileTerminal(device)
	opts.outputPath = t.TempDir() + "/test"
	// test
	_, err = opts.doFetch(ctx, src)
	if err != nil {
		t.Fatal(err)
	}
	// validate
	if err = testutils.MatchPipe(reader, device, "Downloaded  ", desc.MediaType, "100.00%", desc.Digest.String()); err != nil {
		t.Fatal(err)
	}
}

// corruptedStore serves blobs whose content does not match their digest.
type corruptedStore struct {
	*memory.Store
}

func (s *corruptedStore) Fetch(_ context.Context, target ocispec.Descriptor) (io.ReadCloser, error) {
	return io.NopCloser(bytes.NewReader(bytes.Repeat([]byte("x"), int(target.Size)))), nil
}

var errInterrupted = errors.New("connection reset by peer")

// interruptedStore serves the first half of each blob and then fails.
type interruptedStore struct {
	*memory.Store
}

func (s *interruptedStore) Fetch(ctx context.Context, target ocispec.Descriptor) (io.ReadCloser, error) {
	rc, err := s.Store.Fetch(ctx, target)
	if err != nil {
		return nil, err
	}
	return struct {
		io.Reader
		io.Closer
	}{io.MultiReader(io.LimitReader(rc, target.Size/2), iotest.ErrReader(errInterrupted)), rc}, nil
}

func Test_fetchBlobOptions_doFetch_failedFetch(t *testing.T) {
	ctx := context.Background()
	src := memory.New()
	blob := []byte("test")
	desc := ocispec.Descriptor{
		MediaType: "application/octet-stream",
		Digest:    digest.FromBytes(blob),
		Size:      int64(len(blob)),
	}
	if err := src.Push(ctx, desc, bytes.NewReader(blob)); err != nil {
		t.Fatal(err)
	}
	tag := "blob"
	if err := src.Tag(ctx, desc, tag); err != nil {
		t.Fatal(err)
	}

	tests := []struct {
		name    string
		src     oras.ReadOnlyTarget
		wantErr error
	}{
		{name: "mismatched digest", src: &corruptedStore{Store: src}, wantErr: content.ErrMismatchedDigest},
		{name: "interrupted download", src: &interruptedStore{Store: src}, wantErr: errInterrupted},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			existing := filepath.Join(dir, "existing")
			if err := os.WriteFile(existing, []byte("original"), 0644); err != nil {
				t.Fatal(err)
			}
			missing := filepath.Join(dir, "missing")

			for _, path := range []string{existing, missing} {
				var opts fetchBlobOptions
				opts.Reference = tag
				opts.outputPath = path
				if _, err := opts.doFetch(ctx, tt.src); !errors.Is(err, tt.wantErr) {
					t.Fatalf("doFetch() to %s error = %v, want %v", filepath.Base(path), err, tt.wantErr)
				}
			}
			if got, err := os.ReadFile(existing); err != nil || string(got) != "original" {
				t.Fatalf("existing file = %q, %v, want it unchanged", got, err)
			}
			if _, err := os.Stat(missing); !errors.Is(err, fs.ErrNotExist) {
				t.Fatalf("stat missing file error = %v, want %v", err, fs.ErrNotExist)
			}
			entries, err := os.ReadDir(dir)
			if err != nil {
				t.Fatal(err)
			}
			if len(entries) != 1 {
				t.Fatalf("output directory has %d entries, want 1", len(entries))
			}
		})
	}

	// a successful fetch replaces an existing file
	existing := filepath.Join(t.TempDir(), "existing")
	if err := os.WriteFile(existing, []byte("original"), 0644); err != nil {
		t.Fatal(err)
	}
	var opts fetchBlobOptions
	opts.Reference = tag
	opts.outputPath = existing
	if _, err := opts.doFetch(ctx, src); err != nil {
		t.Fatal(err)
	}
	if got, err := os.ReadFile(existing); err != nil || !bytes.Equal(got, blob) {
		t.Fatalf("existing file = %q, %v, want %q", got, err, blob)
	}
}
