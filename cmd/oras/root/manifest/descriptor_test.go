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

package manifest

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	ocispec "github.com/opencontainers/image-spec/specs-go/v1"
	"github.com/oras-project/oras-go/v3/content"
	"github.com/oras-project/oras-go/v3/content/oci"
)

// runManifestCommand runs an "oras manifest" command and returns its standard
// output.
func runManifestCommand(t *testing.T, args ...string) string {
	t.Helper()
	var stdout, stderr bytes.Buffer
	cmd := Cmd()
	cmd.SetOut(&stdout)
	cmd.SetErr(&stderr)
	cmd.SetArgs(args)
	if err := cmd.Execute(); err != nil {
		t.Fatalf("oras manifest %v: error = %v, stderr = %s", args, err, stderr.String())
	}
	return stdout.String()
}

func Test_manifestCommands_outputDescriptor(t *testing.T) {
	manifest := []byte(`{"schemaVersion":2,"mediaType":"application/vnd.oci.image.index.v1+json","manifests":[]}`)
	desc := content.NewDescriptorFromBytes(ocispec.MediaTypeImageIndex, manifest)
	compact, err := json.Marshal(desc)
	if err != nil {
		t.Fatal(err)
	}
	pretty, err := json.MarshalIndent(desc, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		name  string
		flags []string
		want  string
	}{
		{"compact", []string{"--descriptor", "--oci-layout"}, string(compact)},
		{"pretty", []string{"--descriptor", "--oci-layout", "--pretty"}, string(pretty) + "\n"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			manifestPath := filepath.Join(dir, "index.json")
			if err := os.WriteFile(manifestPath, manifest, 0o600); err != nil {
				t.Fatal(err)
			}
			layout := filepath.Join(dir, "layout")

			// The descriptor must be the only output, also with extra tags.
			args := append([]string{"push"}, tt.flags...)
			if got := runManifestCommand(t, append(args, layout+":v1,v2", manifestPath)...); got != tt.want {
				t.Errorf("push printed %q, want %q", got, tt.want)
			}
			store, err := oci.New(layout)
			if err != nil {
				t.Fatal(err)
			}
			for _, tag := range []string{"v1", "v2"} {
				if got, err := store.Resolve(context.Background(), tag); err != nil || got.Digest != desc.Digest {
					t.Errorf("Resolve(%q) = %v, %v, want digest %s", tag, got.Digest, err, desc.Digest)
				}
			}

			args = append([]string{"delete", "--force"}, tt.flags...)
			if got := runManifestCommand(t, append(args, layout+"@"+desc.Digest.String())...); got != tt.want {
				t.Errorf("delete printed %q, want %q", got, tt.want)
			}
		})
	}
}
