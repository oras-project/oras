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

package listener

import (
	"bytes"
	"context"
	"errors"
	"io"
	"testing"

	"github.com/opencontainers/go-digest"
	ocispec "github.com/opencontainers/image-spec/specs-go/v1"
	"github.com/oras-project/oras-go/v3/content/memory"
	"github.com/oras-project/oras-go/v3/registry"
	"github.com/oras-project/oras-go/v3/registry/remote"
)

func TestNewTagListener(t *testing.T) {
	failOnTagging := func(ocispec.Descriptor, string) error {
		return errors.New("tagging error")
	}
	failOnTagged := func(ocispec.Descriptor, string) error {
		return nil
	}

	target := NewTagListener(memory.New(), failOnTagging, failOnTagged)
	if listened, ok := target.(*tagListenerForTarget); !ok {
		t.Error("expected tagListenerForTarget")
	} else if err := listened.Tag(context.Background(), ocispec.Descriptor{}, "tag"); err == nil {
		t.Error("expecting tagging error but got nil")
	}

	repo, err := remote.NewRepository("oras.land/test")
	if err != nil {
		t.Fatal(err)
	}
	target = NewTagListener(repo, failOnTagging, failOnTagged)
	if listened, ok := target.(*tagListenerForRepository); !ok {
		t.Error("expected tagListenerForTarget")
	} else if err := listened.PushReference(context.Background(), ocispec.Descriptor{}, nil, "tag"); err == nil {
		t.Error("expecting tagging error but got nil")
	}
}

type mockRepository struct {
	registry.Repository
	pushedRef string
}

func (m *mockRepository) PushReference(_ context.Context, _ ocispec.Descriptor, _ io.Reader, reference string) error {
	m.pushedRef = reference
	return nil
}

func TestNewTagListener_nilOnTagged(t *testing.T) {
	payload := []byte("{}")
	desc := ocispec.Descriptor{
		MediaType: ocispec.MediaTypeImageLayer,
		Digest:    digest.FromBytes(payload),
		Size:      int64(len(payload)),
	}

	t.Run("target", func(t *testing.T) {
		store := memory.New()
		if err := store.Push(t.Context(), desc, bytes.NewReader(payload)); err != nil {
			t.Fatal(err)
		}
		var taggingCalled bool
		target := NewTagListener(store, func(ocispec.Descriptor, string) error {
			taggingCalled = true
			return nil
		}, nil)
		if err := target.Tag(t.Context(), desc, "v1"); err != nil {
			t.Fatalf("Tag() error = %v", err)
		}
		if !taggingCalled {
			t.Error("expected onTagging to be called")
		}
	})

	t.Run("repository", func(t *testing.T) {
		repo := &mockRepository{}
		var taggingCalled bool
		target := NewTagListener(repo, func(ocispec.Descriptor, string) error {
			taggingCalled = true
			return nil
		}, nil)
		rp, ok := target.(registry.ReferencePusher)
		if !ok {
			t.Fatalf("NewTagListener() = %T, want registry.ReferencePusher", target)
		}
		if err := rp.PushReference(t.Context(), desc, bytes.NewReader(payload), "v1"); err != nil {
			t.Fatalf("PushReference() error = %v", err)
		}
		if !taggingCalled || repo.pushedRef != "v1" {
			t.Errorf("taggingCalled=%v pushedRef=%q, want true and v1", taggingCalled, repo.pushedRef)
		}
	})
}
