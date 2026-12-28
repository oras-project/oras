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
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	ocispec "github.com/opencontainers/image-spec/specs-go/v1"
	"github.com/oras-project/oras-go/v3/content"
)

// runBlobCommand runs an "oras blob" command and returns its standard output.
func runBlobCommand(t *testing.T, args ...string) string {
	t.Helper()
	var stdout, stderr bytes.Buffer
	cmd := Cmd()
	cmd.SetOut(&stdout)
	cmd.SetErr(&stderr)
	cmd.SetArgs(args)
	if err := cmd.Execute(); err != nil {
		t.Fatalf("oras blob %v: error = %v, stderr = %s", args, err, stderr.String())
	}
	return stdout.String()
}

func Test_blobCommands_outputDescriptor(t *testing.T) {
	for _, pretty := range []bool{false, true} {
		name := "compact"
		flags := []string{"--descriptor", "--oci-layout"}
		if pretty {
			name = "pretty"
			flags = append(flags, "--pretty")
		}
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			blob := []byte("hello")
			blobPath := filepath.Join(dir, "blob")
			if err := os.WriteFile(blobPath, blob, 0o600); err != nil {
				t.Fatal(err)
			}
			layout := filepath.Join(dir, "layout")
			ref := layout + "@" + content.NewDescriptorFromBytes("", blob).Digest.String()

			// The descriptor must be the only output of each command.
			want := func(mediaType string) string {
				t.Helper()
				desc := content.NewDescriptorFromBytes(mediaType, blob)
				if pretty {
					descJSON, err := json.MarshalIndent(desc, "", "  ")
					if err != nil {
						t.Fatal(err)
					}
					return string(descJSON) + "\n"
				}
				descJSON, err := json.Marshal(desc)
				if err != nil {
					t.Fatal(err)
				}
				return string(descJSON)
			}
			run := func(subcommand string, args ...string) string {
				t.Helper()
				return runBlobCommand(t, append(append([]string{subcommand}, flags...), args...)...)
			}

			if got, want := run("push", layout, blobPath), want(ocispec.MediaTypeImageLayer); got != want {
				t.Errorf("push printed %q, want %q", got, want)
			}
			if got, want := run("fetch", ref), want("application/octet-stream"); got != want {
				t.Errorf("fetch printed %q, want %q", got, want)
			}
			outputPath := filepath.Join(dir, "output")
			if got, want := run("fetch", "--output", outputPath, ref), want("application/octet-stream"); got != want {
				t.Errorf("fetch --output printed %q, want %q", got, want)
			}
			if got, err := os.ReadFile(outputPath); err != nil || !bytes.Equal(got, blob) {
				t.Errorf("fetch --output wrote %q, %v, want %q", got, err, blob)
			}
			if got, want := run("delete", "--force", ref), want("application/octet-stream"); got != want {
				t.Errorf("delete printed %q, want %q", got, want)
			}
		})
	}
}
