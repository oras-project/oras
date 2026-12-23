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
	"errors"
	"io"
	"path/filepath"
	"strings"
	"testing"

	"github.com/opencontainers/go-digest"
	"github.com/oras-project/oras-go/v3"
	"github.com/oras-project/oras-go/v3/content/oci"
	"github.com/oras-project/oras-go/v3/errdef"
	oerrors "oras.land/oras/cmd/oras/internal/errors"
)

// Test_createCmd_digestReference checks that a digest in the target must be
// the digest of the created index.
func Test_createCmd_digestReference(t *testing.T) {
	ctx := t.Context()
	layoutDir := filepath.Join(t.TempDir(), "layout")
	store, err := oci.New(layoutDir)
	if err != nil {
		t.Fatal(err)
	}
	manifestDesc, err := oras.PackManifest(ctx, store, oras.PackManifestVersion1_1, "application/vnd.test.artifact", oras.PackManifestOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Tag(ctx, manifestDesc, "v1"); err != nil {
		t.Fatal(err)
	}
	create := func(args ...string) error {
		cmd := createCmd()
		cmd.SetArgs(append([]string{"--oci-layout"}, args...))
		cmd.SetOut(io.Discard)
		cmd.SetErr(io.Discard)
		return cmd.Execute()
	}
	resolve := func(ref string) (string, error) {
		// reopen the layout to read the index written by the command
		store, err := oci.New(layoutDir)
		if err != nil {
			t.Fatal(err)
		}
		desc, err := store.Resolve(ctx, ref)
		return desc.Digest.String(), err
	}

	// a digest that does not match fails without pushing or tagging anything
	wrong := digest.FromString("another index").String()
	err = create(layoutDir+"@"+wrong+",extra", "v1")
	var oerr *oerrors.Error
	if !errors.As(err, &oerr) || !strings.Contains(err.Error(), wrong) || !strings.Contains(err.Error(), "does not match the digest") {
		t.Fatalf("create with a mismatched digest: error = %v, want a digest mismatch", err)
	}
	if _, err := resolve("extra"); !errors.Is(err, errdef.ErrNotFound) {
		t.Errorf("Resolve(extra) error = %v, want %v", err, errdef.ErrNotFound)
	}

	// nothing is pushed with --output, so the digest is not checked
	if err := create(layoutDir+"@"+wrong, "v1", "--output", filepath.Join(t.TempDir(), "index.json")); err != nil {
		t.Errorf("create with --output: error = %v", err)
	}

	// the digest of the created index is accepted
	if err := create(layoutDir+":tagged", "v1"); err != nil {
		t.Fatal(err)
	}
	want, err := resolve("tagged")
	if err != nil {
		t.Fatal(err)
	}
	if err := create(layoutDir+"@"+want+",extra", "v1"); err != nil {
		t.Fatalf("create with a matching digest: error = %v", err)
	}
	if got, err := resolve("extra"); err != nil || got != want {
		t.Errorf("Resolve(extra) = %s, %v, want %s", got, err, want)
	}
}
