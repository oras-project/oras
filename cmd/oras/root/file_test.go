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
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/opencontainers/go-digest"
	ocispec "github.com/opencontainers/image-spec/specs-go/v1"
	"github.com/oras-project/oras-go/v3"
	"github.com/oras-project/oras-go/v3/content"
	"github.com/oras-project/oras-go/v3/content/file"
)

func Test_loadConfig(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	blob := []byte(`{"key":"value"}`)
	if err := os.WriteFile(path, blob, 0600); err != nil {
		t.Fatal(err)
	}
	titled := map[string]string{ocispec.AnnotationTitle: "my-config", "key": "value"}
	tests := []struct {
		name          string
		configRef     string
		annotations   map[string]string
		wantMediaType string
		wantTitle     string
	}{
		{"default media type", path, nil, oras.MediaTypeUnknownConfig, ""},
		{"empty media type", path + ":", nil, oras.MediaTypeUnknownConfig, ""},
		{"custom media type", path + ":application/test+json", nil, "application/test+json", ""},
		{"annotations without title", path, map[string]string{"key": "value"}, oras.MediaTypeUnknownConfig, ""},
		{"title", path, titled, oras.MediaTypeUnknownConfig, "my-config"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctx := context.Background()
			store, err := file.New(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = store.Close() }()

			got, config, err := loadConfig(ctx, store, tt.configRef, tt.annotations)
			if err != nil {
				t.Fatalf("loadConfig() error = %v", err)
			}
			want := ocispec.Descriptor{
				MediaType:   tt.wantMediaType,
				Digest:      digest.FromBytes(blob),
				Size:        int64(len(blob)),
				Annotations: tt.annotations,
			}
			if !reflect.DeepEqual(got, want) {
				t.Errorf("loadConfig() = %v, want %v", got, want)
			}
			if tt.wantTitle == "" {
				if config != nil {
					t.Errorf("titled config = %v, want nil", config)
				}
			} else if wantConfig := (&titledConfig{title: tt.wantTitle, path: path, desc: want}); !reflect.DeepEqual(config, wantConfig) {
				t.Errorf("titled config = %v, want %v", config, wantConfig)
			}
			// the store must find the content by the returned descriptor
			if fetched, err := content.FetchAll(ctx, store, got); err != nil || string(fetched) != string(blob) {
				t.Errorf("FetchAll() = %q, %v, want %q", fetched, err, blob)
			}
		})
	}
}

func Test_loadConfig_error(t *testing.T) {
	store, err := file.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = store.Close() }()
	_, _, err = loadConfig(context.Background(), store, filepath.Join(t.TempDir(), "missing.json"), nil)
	if !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("loadConfig() error = %v, want %v", err, fs.ErrNotExist)
	}
}
