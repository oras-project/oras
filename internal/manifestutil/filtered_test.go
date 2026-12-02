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

package manifestutil

import (
	"bytes"
	"context"
	"io"
	"testing"

	"github.com/opencontainers/go-digest"
	ocispec "github.com/opencontainers/image-spec/specs-go/v1"
	"github.com/oras-project/oras-go/v3/content"
	"github.com/oras-project/oras-go/v3/content/memory"
)

type testReferrerSource struct {
	*memory.Store
	called bool
}

func (s *testReferrerSource) Referrers(_ context.Context, _ ocispec.Descriptor, _ string, fn func([]ocispec.Descriptor) error) error {
	s.called = true
	return fn(nil)
}

func TestFilteredIndexSource_Target(t *testing.T) {
	root := ocispec.Descriptor{MediaType: ocispec.MediaTypeImageIndex, Digest: digest.FromString("root"), Size: 4}
	underlying := &testReferrerSource{Store: memory.New()}
	base := NewFilteredIndexSource(underlying)
	base.Add("", root, []byte("root"))
	wrapped, ok := base.Target().(*filteredIndexReferrerSource)
	if !ok {
		t.Fatalf("Target() = %T, want *filteredIndexReferrerSource", base.Target())
	}
	if plain := NewFilteredIndexSource(memory.New()); plain.Target() != plain {
		t.Fatal("Target() wrapped a source without the Referrers API")
	}

	if got := wrapped.Unwrap(); got != underlying {
		t.Fatal("Unwrap() did not return the underlying source")
	}
	if err := wrapped.Referrers(context.Background(), root, "", func([]ocispec.Descriptor) error { return nil }); err != nil {
		t.Fatal(err)
	}
	if underlying.called {
		t.Fatal("root referrers should be suppressed for a filtered root")
	}
	other := ocispec.Descriptor{MediaType: ocispec.MediaTypeImageManifest, Digest: digest.FromString("other"), Size: 5}
	if err := wrapped.Referrers(context.Background(), other, "", func([]ocispec.Descriptor) error { return nil }); err != nil {
		t.Fatal(err)
	}
	if !underlying.called {
		t.Fatal("underlying Referrers API was not used for a child")
	}
}

func TestFilteredIndexSource_delegatesNonRootOperations(t *testing.T) {
	ctx := context.Background()
	underlying := memory.New()
	childContent := []byte("child")
	child := content.NewDescriptorFromBytes("application/octet-stream", childContent)
	if err := underlying.Push(ctx, child, bytes.NewReader(childContent)); err != nil {
		t.Fatal(err)
	}
	if err := underlying.Tag(ctx, child, "child"); err != nil {
		t.Fatal(err)
	}
	rootContent := []byte(`{"schemaVersion":2,"manifests":[]}`)
	root := content.NewDescriptorFromBytes(ocispec.MediaTypeImageIndex, rootContent)
	source := NewFilteredIndexSource(underlying)
	source.Add("source", root, rootContent)

	if got, err := source.Resolve(ctx, "source"); err != nil || !content.Equal(got, root) {
		t.Fatalf("Resolve(source) = %v, %v, want %v, nil", got, err, root)
	}
	if got, err := source.Resolve(ctx, "child"); err != nil || !content.Equal(got, child) {
		t.Fatalf("Resolve(child) = %v, %v, want %v, nil", got, err, child)
	}
	reader, err := source.Fetch(ctx, root)
	if err != nil {
		t.Fatal(err)
	}
	gotRootContent, err := io.ReadAll(reader)
	_ = reader.Close()
	if err != nil || !bytes.Equal(gotRootContent, rootContent) {
		t.Fatalf("Fetch(root) = %q, %v, want %q, nil", gotRootContent, err, rootContent)
	}
	reader, err = source.Fetch(ctx, child)
	if err != nil {
		t.Fatal(err)
	}
	gotChildContent, err := io.ReadAll(reader)
	_ = reader.Close()
	if err != nil || !bytes.Equal(gotChildContent, childContent) {
		t.Fatalf("Fetch(child) = %q, %v, want %q, nil", gotChildContent, err, childContent)
	}
	for _, target := range []ocispec.Descriptor{root, child} {
		if exists, err := source.Exists(ctx, target); err != nil || !exists {
			t.Fatalf("Exists(%v) = %v, %v, want true, nil", target.Digest, exists, err)
		}
	}
	if exists, err := source.Exists(ctx, ocispec.Descriptor{Digest: digest.FromString("missing")}); err != nil || exists {
		t.Fatalf("Exists(missing) = %v, %v, want false, nil", exists, err)
	}
	if predecessors, err := source.Predecessors(ctx, root); err != nil || predecessors != nil {
		t.Fatalf("Predecessors(root) = %v, %v, want nil, nil", predecessors, err)
	}
	if predecessors, err := source.Predecessors(ctx, child); err != nil || predecessors != nil {
		t.Fatalf("Predecessors(child) = %v, %v, want nil, nil", predecessors, err)
	}
}
