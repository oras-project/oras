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
	"context"
	"io"
	"os"
	"path/filepath"
	"testing"

	"github.com/opencontainers/go-digest"
	"github.com/spf13/cobra"
)

func Test_blobCmds_layoutPathNameAndDigest(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	content := []byte("hello")
	filePath := filepath.Join(dir, "hi.txt")
	if err := os.WriteFile(filePath, content, 0600); err != nil {
		t.Fatal(err)
	}
	layout := filepath.Join(dir, "layout")
	reference := "example.com/foo@" + digest.FromBytes(content).String()
	run := func(cmd *cobra.Command, args ...string) error {
		cmd.SetArgs(args)
		cmd.SetOut(io.Discard)
		cmd.SetErr(io.Discard)
		cmd.SetContext(ctx)
		return cmd.Execute()
	}

	if err := run(pushCmd(), "--oci-layout-path", layout, "example.com/foo", filePath); err != nil {
		t.Fatalf("blob push by name error = %v", err)
	}
	if err := run(pushCmd(), "--oci-layout-path", layout, "my-blob", filePath); err != nil {
		t.Fatalf("blob push by short name error = %v", err)
	}
	if err := run(pushCmd(), "--oci-layout-path", layout, "sha256:abc", filePath); err == nil {
		t.Fatal("blob push to a mistyped digest succeeded")
	}
	if err := run(pushCmd(), "--oci-layout-path", layout, reference, filePath); err != nil {
		t.Fatalf("blob push by name@digest error = %v", err)
	}
	out := filepath.Join(dir, "out")
	if err := run(fetchCmd(), "--oci-layout-path", layout, reference, "--output", out); err != nil {
		t.Fatalf("blob fetch error = %v", err)
	}
	got, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != string(content) {
		t.Errorf("fetched %q, want %q", got, content)
	}
	if err := run(deleteCmd(), "--force", "--oci-layout-path", layout, reference); err != nil {
		t.Fatalf("blob delete error = %v", err)
	}
	blobPath := filepath.Join(layout, "blobs", "sha256", digest.FromBytes(content).Encoded())
	if _, err := os.Stat(blobPath); !os.IsNotExist(err) {
		t.Errorf("blob still exists, stat error = %v", err)
	}
}
