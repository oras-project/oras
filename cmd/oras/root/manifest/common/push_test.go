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

package common

import (
	"bytes"
	"context"
	"errors"
	"io"
	"slices"
	"sync"
	"testing"

	ocispec "github.com/opencontainers/image-spec/specs-go/v1"
	"github.com/oras-project/oras-go/v3"
	"github.com/oras-project/oras-go/v3/content"
	"github.com/oras-project/oras-go/v3/content/memory"
	"github.com/oras-project/oras-go/v3/errdef"
	"oras.land/oras/cmd/oras/internal/display/displaytest"
	"oras.land/oras/cmd/oras/internal/option"
)

var (
	testManifest = []byte(`{"schemaVersion":2,"mediaType":"application/vnd.oci.image.manifest.v1+json"}`)
	testDesc     = content.NewDescriptorFromBytes(ocispec.MediaTypeImageManifest, testManifest)
)

// taggingStore records the tags given to a memory store and can fail its
// operations.
type taggingStore struct {
	*memory.Store
	pushErr error
	tagErr  error

	lock sync.Mutex
	tags []string
}

func (s *taggingStore) Push(ctx context.Context, expected ocispec.Descriptor, r io.Reader) error {
	if s.pushErr != nil {
		return s.pushErr
	}
	return s.Store.Push(ctx, expected, r)
}

func (s *taggingStore) Tag(ctx context.Context, desc ocispec.Descriptor, reference string) error {
	if s.tagErr != nil {
		return s.tagErr
	}
	s.lock.Lock()
	s.tags = append(s.tags, reference)
	s.lock.Unlock()
	return s.Store.Tag(ctx, desc, reference)
}

func fetchAndCheck(t *testing.T, target oras.Target) {
	t.Helper()
	got, err := content.FetchAll(context.Background(), target, testDesc)
	if err != nil {
		t.Fatalf("failed to fetch the pushed manifest: %v", err)
	}
	if !bytes.Equal(got, testManifest) {
		t.Fatalf("pushed manifest = %s, want %s", got, testManifest)
	}
}

func TestPushManifest(t *testing.T) {
	tests := []struct {
		name      string
		reference string
		wantTags  []string
	}{
		{name: "tag", reference: "v1", wantTags: []string{"v1"}},
		{name: "no reference", reference: ""},
		{name: "digest", reference: testDesc.Digest.String()},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctx := context.Background()
			store := &taggingStore{Store: memory.New()}
			opts := &option.Target{Reference: tt.reference}

			// the second push finds the manifest in the store already
			for range 2 {
				store.tags = nil
				if err := PushManifest(ctx, store, testDesc, testManifest, opts); err != nil {
					t.Fatalf("PushManifest() error = %v", err)
				}
				fetchAndCheck(t, store)
				if !slices.Equal(store.tags, tt.wantTags) {
					t.Fatalf("tags = %v, want %v", store.tags, tt.wantTags)
				}
			}
			for _, tag := range tt.wantTags {
				got, err := store.Resolve(ctx, tag)
				if err != nil {
					t.Fatalf("Resolve(%q) error = %v", tag, err)
				}
				if !content.Equal(got, testDesc) {
					t.Fatalf("Resolve(%q) = %v, want %v", tag, got, testDesc)
				}
			}
		})
	}
}

func TestPushManifest_error(t *testing.T) {
	errPush := errors.New("push failed")
	errTag := errors.New("tag failed")
	tests := []struct {
		name      string
		reference string
		pushErr   error
		tagErr    error
		want      error
	}{
		{name: "push without reference", pushErr: errPush, want: errPush},
		{name: "push by digest", reference: testDesc.Digest.String(), pushErr: errPush, want: errPush},
		{name: "push with tag", reference: "v1", pushErr: errPush, want: errPush},
		{name: "tag", reference: "v1", tagErr: errTag, want: errTag},
		{name: "existing manifest", pushErr: errdef.ErrAlreadyExists},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			store := &taggingStore{Store: memory.New(), pushErr: tt.pushErr, tagErr: tt.tagErr}
			err := PushManifest(context.Background(), store, testDesc, testManifest, &option.Target{Reference: tt.reference})
			if !errors.Is(err, tt.want) {
				t.Fatalf("PushManifest() error = %v, want %v", err, tt.want)
			}
		})
	}
}

func TestTagManifest(t *testing.T) {
	errTag := errors.New("tag failed")
	tests := []struct {
		name      string
		extraTags []string
		tagErr    error
		wantErr   error
		wantTags  []string
		wantCalls []string
	}{
		{name: "no extra tags", tagErr: errTag},
		{
			name:      "several extra tags",
			extraTags: []string{"v1", "v2", "latest"},
			wantTags:  []string{"latest", "v1", "v2"},
			wantCalls: []string{"OnTagged:latest", "OnTagged:v1", "OnTagged:v2"},
		},
		{name: "tagging fails", extraTags: []string{"v1", "v2"}, tagErr: errTag, wantErr: errTag},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctx := context.Background()
			store := &taggingStore{Store: memory.New(), tagErr: tt.tagErr}
			recorder := &displaytest.CallRecorder{}
			handler := &displaytest.RecordingPushMetadataHandler{Recorder: recorder}

			err := TagManifest(ctx, handler, store, testDesc, testManifest, &option.Target{}, tt.extraTags)
			if !errors.Is(err, tt.wantErr) {
				t.Fatalf("TagManifest() error = %v, want %v", err, tt.wantErr)
			}
			// the tags are added concurrently
			slices.Sort(store.tags)
			if !slices.Equal(store.tags, tt.wantTags) {
				t.Fatalf("tags = %v, want %v", store.tags, tt.wantTags)
			}
			calls := recorder.Snapshot()
			slices.Sort(calls)
			if !slices.Equal(calls, tt.wantCalls) {
				t.Fatalf("handler calls = %v, want %v", calls, tt.wantCalls)
			}
			if len(tt.extraTags) == 0 {
				exists, err := store.Exists(ctx, testDesc)
				if err != nil {
					t.Fatal(err)
				}
				if exists {
					t.Fatal("TagManifest() pushed the manifest without tags to add")
				}
			}
		})
	}
}

func TestUpdatedPath(t *testing.T) {
	dgst := testDesc.Digest.String()
	tests := []struct {
		name string
		opts option.Target
		want string
	}{
		{
			name: "tag",
			opts: option.Target{Type: option.TargetTypeRemote, RawReference: "localhost:5000/hello:v1", Path: "localhost:5000/hello", Reference: "v1"},
			want: "[registry] localhost:5000/hello:v1",
		},
		{
			name: "digest",
			opts: option.Target{Type: option.TargetTypeOCILayout, RawReference: "layout@" + dgst, Path: "layout", Reference: dgst},
			want: "[oci-layout] layout",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := UpdatedPath(&tt.opts); got != tt.want {
				t.Fatalf("UpdatedPath() = %q, want %q", got, tt.want)
			}
		})
	}
}
