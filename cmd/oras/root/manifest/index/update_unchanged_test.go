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

package index

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	ocispec "github.com/opencontainers/image-spec/specs-go/v1"
	"github.com/oras-project/oras-go/v3"
	"github.com/oras-project/oras-go/v3/content/oci"
)

// unchangedIndex is not in the form that ORAS marshals, so that repacking it
// changes its digest.
const unchangedIndex = `{ "schemaVersion": 2, "mediaType": "application/vnd.oci.image.index.v1+json", "manifests": [], "unknown": "field" }`

// prepareUnchangedIndex tags unchangedIndex as v1 in a new OCI layout.
func prepareUnchangedIndex(t *testing.T) (string, ocispec.Descriptor) {
	t.Helper()
	layoutDir := filepath.Join(t.TempDir(), "layout")
	store, err := oci.New(layoutDir)
	if err != nil {
		t.Fatal(err)
	}
	desc, err := oras.TagBytes(t.Context(), store, ocispec.MediaTypeImageIndex, []byte(unchangedIndex), "v1")
	if err != nil {
		t.Fatal(err)
	}
	return layoutDir, desc
}

func Test_updateCmd_tagWithoutChange(t *testing.T) {
	for _, byDigest := range []bool{false, true} {
		t.Run(fmt.Sprintf("byDigest=%v", byDigest), func(t *testing.T) {
			layoutDir, desc := prepareUnchangedIndex(t)
			reference := layoutDir + ":v1"
			if byDigest {
				reference = layoutDir + "@" + desc.Digest.String()
			}
			if err := runUpdate([]string{"--oci-layout", reference, "--tag", "v2", "--tag", "latest"}); err != nil {
				t.Fatalf("updateCmd() error = %v", err)
			}
			store, err := oci.New(layoutDir)
			if err != nil {
				t.Fatal(err)
			}
			for _, tag := range []string{"v1", "v2", "latest"} {
				got, err := store.Resolve(t.Context(), tag)
				if err != nil {
					t.Fatalf("failed to resolve %s: %v", tag, err)
				}
				if got.Digest != desc.Digest {
					t.Errorf("%s digest = %s, want %s", tag, got.Digest, desc.Digest)
				}
			}
		})
	}
}

func Test_updateCmd_tagWithoutChange_missingIndex(t *testing.T) {
	layoutDir, _ := prepareUnchangedIndex(t)
	if err := runUpdate([]string{"--oci-layout", layoutDir + ":missing", "--tag", "v2"}); err == nil {
		t.Fatal("updateCmd() error = nil, want an error for a missing index")
	}
}

func Test_updateCmd_outputWithoutChange(t *testing.T) {
	layoutDir, _ := prepareUnchangedIndex(t)

	t.Run("file", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "index.json")
		if err := runUpdate([]string{"--oci-layout", layoutDir + ":v1", "--output", path}); err != nil {
			t.Fatalf("updateCmd() error = %v", err)
		}
		got, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if string(got) != unchangedIndex {
			t.Errorf("output = %s, want %s", got, unchangedIndex)
		}
	})
	t.Run("stdout", func(t *testing.T) {
		var out bytes.Buffer
		cmd := updateCmd()
		cmd.SetOut(&out)
		cmd.SetArgs([]string{"--oci-layout", layoutDir + ":v1", "--output", "-"})
		if err := cmd.Execute(); err != nil {
			t.Fatalf("updateCmd() error = %v", err)
		}
		if got := strings.TrimSpace(out.String()); got != unchangedIndex {
			t.Errorf("output = %s, want %s", got, unchangedIndex)
		}
	})
}

func Test_updateCmd_nothingToUpdate(t *testing.T) {
	var out bytes.Buffer
	cmd := updateCmd()
	cmd.SetOut(&out)
	cmd.SetArgs([]string{"localhost:5000/hello:v1"})
	if err := cmd.Execute(); err != nil {
		t.Fatalf("updateCmd() error = %v", err)
	}
	if want := "Nothing to update"; !strings.Contains(out.String(), want) {
		t.Errorf("output = %q, want it to contain %q", out.String(), want)
	}
}
