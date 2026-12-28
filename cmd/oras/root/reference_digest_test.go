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
	"io"
	"os"
	"path/filepath"
	"testing"

	"github.com/oras-project/oras-go/v3/content/oci"
	"github.com/spf13/cobra"
)

func Test_layoutPathWrongDigest(t *testing.T) {
	const wrong = "sha256:0000000000000000000000000000000000000000000000000000000000000000"
	ctx := context.Background()
	dir := t.TempDir()
	filePath := filepath.Join(dir, "hi.txt")
	if err := os.WriteFile(filePath, []byte("hello"), 0600); err != nil {
		t.Fatal(err)
	}
	layout := filepath.Join(dir, "layout")
	run := func(cmd *cobra.Command, args ...string) error {
		cmd.SetArgs(args)
		cmd.SetOut(io.Discard)
		cmd.SetErr(io.Discard)
		cmd.SetContext(ctx)
		return cmd.Execute()
	}
	if err := run(pushCmd(), "--oci-layout-path", layout, "--disable-path-validation", "example.com/foo:v1", filePath); err != nil {
		t.Fatalf("push error = %v", err)
	}
	store, err := oci.New(layout)
	if err != nil {
		t.Fatal(err)
	}
	desc, err := store.Resolve(ctx, "example.com/foo:v1")
	if err != nil {
		t.Fatal(err)
	}

	tests := []struct {
		name string
		run  func(reference string) error
	}{
		{"push", func(reference string) error {
			return run(pushCmd(), "--oci-layout-path", layout, "--disable-path-validation", reference, filePath)
		}},
		{"cp", func(reference string) error {
			return run(copyCmd(), "--from-oci-layout-path", layout, "--to-oci-layout-path", filepath.Join(dir, "copy"), "example.com/foo:v1", reference)
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if err := tt.run("example.com/foo@" + wrong); err == nil {
				t.Errorf("%s to a wrong digest succeeded", tt.name)
			}
		})
	}

	t.Run("cp to the right digest", func(t *testing.T) {
		if err := run(copyCmd(), "--from-oci-layout-path", layout, "--to-oci-layout-path", filepath.Join(dir, "right"), "example.com/foo:v1", "example.com/foo@"+desc.Digest.String()); err != nil {
			t.Errorf("cp error = %v", err)
		}
	})
}
