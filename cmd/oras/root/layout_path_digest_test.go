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
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"path/filepath"
	"strings"
	"testing"

	"github.com/opencontainers/go-digest"
	ocispec "github.com/opencontainers/image-spec/specs-go/v1"
	"github.com/oras-project/oras-go/v3"
	"github.com/oras-project/oras-go/v3/content/memory"
	"github.com/oras-project/oras-go/v3/content/oci"
	"github.com/oras-project/oras-go/v3/errdef"
	"oras.land/oras/cmd/oras/internal/display/metadata/model"
)

func Test_discover_layoutPathAbsentSubject(t *testing.T) {
	layoutDir := t.TempDir()
	store, err := oci.New(layoutDir)
	if err != nil {
		t.Fatal(err)
	}
	subject := ocispec.Descriptor{
		MediaType: ocispec.MediaTypeImageManifest,
		Digest:    digest.FromString("absent layout-path subject"),
		Size:      123,
	}
	sig := pushReferrer(t, store, subject, "application/vnd.test.signature")

	for _, ref := range []string{
		"example.com/repo@" + subject.Digest.String(),
		"example.com/repo:v1@" + subject.Digest.String(),
	} {
		t.Run(ref, func(t *testing.T) {
			node := runDiscoverJSON(t, layoutDir, ref)
			if node.Digest != subject.Digest {
				t.Fatalf("root digest = %s, want %s", node.Digest, subject.Digest)
			}
			assertDiscoverDigests(t, node, sig.Digest)
		})
	}

	for _, ref := range []string{
		"example.com/repo:missing",
		"example.com/repo@sha256:bad",
	} {
		t.Run("not found "+ref, func(t *testing.T) {
			cmd := discoverCmd()
			cmd.SetContext(context.Background())
			cmd.SetOut(io.Discard)
			cmd.SetErr(io.Discard)
			cmd.SetArgs([]string{"--oci-layout-path", layoutDir, "--format", "json", ref})
			err := cmd.Execute()
			if !errors.Is(err, errdef.ErrNotFound) {
				t.Fatalf("discover %q error = %v, want %v", ref, err, errdef.ErrNotFound)
			}
		})
	}
}

func Test_cp_referrersOnlyLayoutPathAbsentSubject(t *testing.T) {
	layoutDir := t.TempDir()
	store, err := oci.New(layoutDir)
	if err != nil {
		t.Fatal(err)
	}
	subject := ocispec.Descriptor{
		MediaType: ocispec.MediaTypeImageManifest,
		Digest:    digest.FromString("absent cp subject"),
		Size:      123,
	}
	sig := pushReferrer(t, store, subject, "application/vnd.test.signature")

	dst := runCopyFromOCILayoutPath(t, layoutDir, "example.com/repo@"+subject.Digest.String(), "", "--referrers-only")
	assertExists(t, dst, true, map[string]ocispec.Descriptor{"sig": sig})
	assertExists(t, dst, false, map[string]ocispec.Descriptor{"subject": subject})
}

func Test_backup_discoverAndCopyScopeReferrersByDigestReference(t *testing.T) {
	const (
		sbomType = "application/spdx+json"
		sigType  = "application/vnd.example.sig"
	)
	base := memory.New()
	manifest := packTestManifest(t, base, "application/example", nil)
	repoA, repoB := memory.New(), memory.New()
	copyTestDescriptor(t, base, repoA, manifest, "v1")
	copyTestDescriptor(t, base, repoB, manifest, "v1")
	sbom := packTestManifest(t, repoA, sbomType, &manifest)
	sig := packTestManifest(t, repoA, sigType, &manifest)
	sbomSig := packTestManifest(t, repoA, sigType, &sbom)

	backupDir := backupTestRepositories(t, true, []backupSource{
		{repository: "localhost:5000/source/a", tags: []string{"v1"}},
		{repository: "localhost:5000/source/b", tags: []string{"v1"}},
	}, map[string]oras.GraphTarget{
		"localhost:5000/source/a": repoA,
		"localhost:5000/source/b": repoB,
	})
	backupTar := tarBackupDir(t, backupDir)

	refADigest := "localhost:5000/source/a@" + manifest.Digest.String()
	refBDigest := "localhost:5000/source/b@" + manifest.Digest.String()
	refBTagDigest := "localhost:5000/source/b:v1@" + manifest.Digest.String()

	for _, tc := range []struct {
		name string
		path string
	}{
		{name: "directory", path: backupDir},
		{name: "tar", path: backupTar},
	} {
		t.Run(tc.name, func(t *testing.T) {
			nodeB, stderrB := runDiscoverJSONWithStderr(t, tc.path, refBDigest)
			assertDiscoverDigests(t, nodeB)
			if strings.Contains(stderrB, unnamedReferrersWarning) {
				t.Fatalf("discover %s stderr = %q, want no unnamed-referrers warning", refBDigest, stderrB)
			}

			nodeBTagDigest, _ := runDiscoverJSONWithStderr(t, tc.path, refBTagDigest)
			assertDiscoverDigests(t, nodeBTagDigest)

			nodeA, stderrA := runDiscoverJSONWithStderr(t, tc.path, refADigest)
			assertDiscoverDigests(t, nodeA, sbom.Digest, sig.Digest, sbomSig.Digest)
			if strings.Contains(stderrA, unnamedReferrersWarning) {
				t.Fatalf("discover %s stderr = %q, want no unnamed-referrers warning", refADigest, stderrA)
			}

			// A bare digest names no repository, so it keeps the layout-wide subject scan.
			var bareNode model.Node
			cmd := discoverCmd()
			cmd.SetContext(context.Background())
			var bareOut bytes.Buffer
			cmd.SetOut(&bareOut)
			cmd.SetErr(io.Discard)
			cmd.SetArgs([]string{"--oci-layout-path", tc.path, "--format", "json", manifest.Digest.String()})
			if err := cmd.Execute(); err != nil {
				t.Fatalf("discover bare digest failed: %v", err)
			}
			if err := json.Unmarshal(bareOut.Bytes(), &bareNode); err != nil {
				t.Fatalf("decode bare digest discover output: %v", err)
			}
			assertDiscoverDigests(t, bareNode, sbom.Digest, sig.Digest, sbomSig.Digest)

			dstB, cpStderrB := runCopyFromOCILayoutPathWithStderr(t, tc.path, refBDigest, ":v1", "--include-referrers")
			if strings.Contains(cpStderrB, unnamedReferrersWarning) {
				t.Fatalf("cp %s stderr = %q, want no unnamed-referrers warning", refBDigest, cpStderrB)
			}
			assertExists(t, dstB, true, map[string]ocispec.Descriptor{"manifest": manifest})
			assertExists(t, dstB, false, map[string]ocispec.Descriptor{"sbom": sbom, "sig": sig, "sbomSig": sbomSig})

			dstA, cpStderrA := runCopyFromOCILayoutPathWithStderr(t, tc.path, refADigest, ":v1", "--include-referrers")
			if strings.Contains(cpStderrA, unnamedReferrersWarning) {
				t.Fatalf("cp %s stderr = %q, want no unnamed-referrers warning", refADigest, cpStderrA)
			}
			assertExists(t, dstA, true, map[string]ocispec.Descriptor{"manifest": manifest, "sbom": sbom, "sig": sig, "sbomSig": sbomSig})

			dstRefB := runCopyFromOCILayoutPath(t, tc.path, refBDigest, "", "--referrers-only")
			assertExists(t, dstRefB, false, map[string]ocispec.Descriptor{"manifest": manifest, "sbom": sbom, "sig": sig, "sbomSig": sbomSig})

			dstRefA := runCopyFromOCILayoutPath(t, tc.path, refADigest, "", "--referrers-only", "--artifact-type", sbomType)
			assertExists(t, dstRefA, true, map[string]ocispec.Descriptor{"sbom": sbom})
			assertExists(t, dstRefA, false, map[string]ocispec.Descriptor{"manifest": manifest, "sig": sig, "sbomSig": sbomSig})
		})
	}
}

func Test_cp_layoutPathSinglePlatformUpdatesSourceDigestDisplay(t *testing.T) {
	ctx := context.Background()
	layoutDir := filepath.Join(t.TempDir(), "src-layout")
	store, err := oci.New(layoutDir)
	if err != nil {
		t.Fatal(err)
	}
	amd64 := packTestManifest(t, store, "application/vnd.example.amd64", nil)
	arm64 := packTestManifest(t, store, "application/vnd.example.arm64", nil)
	amd64.Platform = &ocispec.Platform{OS: "linux", Architecture: "amd64"}
	arm64.Platform = &ocispec.Platform{OS: "linux", Architecture: "arm64"}
	index := pushTestIndex(t, store, amd64, arm64)
	if err := store.Tag(ctx, index, "example.com/repo:v1"); err != nil {
		t.Fatal(err)
	}

	tests := []struct {
		name    string
		args    func(dstPath string) []string
		wantSrc string
		forbid  string
	}{
		{
			name: "layout-path named digest",
			args: func(dstPath string) []string {
				return []string{
					"--from-oci-layout-path", layoutDir,
					"--to-oci-layout",
					"--platform", "linux/amd64",
					"example.com/repo@" + index.Digest.String(),
					dstPath + ":v1",
				}
			},
			wantSrc: "[oci-layout] example.com/repo@" + amd64.Digest.String(),
			forbid:  index.Digest.String(),
		},
		{
			name: "layout-path bare digest",
			args: func(dstPath string) []string {
				return []string{
					"--from-oci-layout-path", layoutDir,
					"--to-oci-layout",
					"--platform", "linux/amd64",
					index.Digest.String(),
					dstPath + ":v1",
				}
			},
			wantSrc: "[oci-layout] " + amd64.Digest.String(),
			forbid:  layoutDir + "@",
		},
		{
			name: "oci-layout digest preserves path",
			args: func(dstPath string) []string {
				return []string{
					"--from-oci-layout",
					"--to-oci-layout",
					"--platform", "linux/amd64",
					layoutDir + "@" + index.Digest.String(),
					dstPath + ":v1",
				}
			},
			wantSrc: "[oci-layout] " + layoutDir + "@" + amd64.Digest.String(),
			forbid:  index.Digest.String(),
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dstPath := filepath.Join(t.TempDir(), "dst-layout")
			cmd := copyCmd()
			cmd.SetContext(ctx)
			var out bytes.Buffer
			cmd.SetOut(&out)
			cmd.SetErr(io.Discard)
			cmd.SetArgs(tt.args(dstPath))
			if err := cmd.Execute(); err != nil {
				t.Fatalf("cp failed: %v", err)
			}
			got := out.String()
			if !strings.Contains(got, "Copied "+tt.wantSrc+" =>") {
				t.Fatalf("stdout =\n%s\nwant Copied line with %q", got, tt.wantSrc)
			}
			if !strings.Contains(got, "Source:      "+tt.wantSrc) {
				t.Fatalf("stdout =\n%s\nwant Summary Source %q", got, tt.wantSrc)
			}
			if strings.Contains(got, tt.forbid) {
				t.Fatalf("stdout =\n%s\nmust not contain %q", got, tt.forbid)
			}
		})
	}
}
