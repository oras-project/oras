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

package command

import (
	"os"
	"path/filepath"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"oras.land/oras/test/e2e/internal/testdata/foobar"
	"oras.land/oras/test/e2e/internal/testdata/multi_arch"
	. "oras.land/oras/test/e2e/internal/utils"
)

// invalidLayoutTag contains a space, so it is not a valid tag.
const invalidLayoutTag = "EVIL TAG"

// expectIndexUnchanged runs fn against an existing OCI layout at root and
// verifies that index.json is byte-for-byte unchanged afterwards.
func expectIndexUnchanged(root string, fn func()) {
	indexPath := filepath.Join(root, "index.json")
	before, err := os.ReadFile(indexPath)
	Expect(err).ShouldNot(HaveOccurred())
	fn()
	after, err := os.ReadFile(indexPath)
	Expect(err).ShouldNot(HaveOccurred())
	Expect(after).Should(Equal(before))
}

var _ = Describe("OCI image layout users:", func() {
	When("using an invalid tag", func() {
		It("should reject it in `push --oci-layout` and not create the layout", func() {
			tempDir := PrepareTempFiles()
			layoutDir := filepath.Join(tempDir, "layout")
			ORAS("push", Flags.Layout, LayoutRef(layoutDir, invalidLayoutTag), foobar.FileBarName).
				WithWorkDir(tempDir).
				ExpectFailure().
				MatchErrKeyWords("Error:", "invalid reference", invalidLayoutTag).
				Exec()
			Expect(layoutDir).ShouldNot(BeADirectory())
		})

		It("should reject it in `push --oci-layout-path` and not create or modify the layout", func() {
			tempDir := PrepareTempFiles()
			for _, ref := range []string{invalidLayoutTag, "example.com/repo:" + invalidLayoutTag} {
				layoutDir := filepath.Join(tempDir, "layout-new")
				Expect(os.RemoveAll(layoutDir)).Should(Succeed())
				ORAS("push", ociLayoutPath, layoutDir, ref, foobar.FileBarName).
					WithWorkDir(tempDir).
					ExpectFailure().
					MatchErrKeyWords("Error:", "invalid reference", invalidLayoutTag).
					Exec()
				Expect(layoutDir).ShouldNot(BeADirectory())

				existing := PrepareTempOCI(ImageRepo)
				expectIndexUnchanged(existing, func() {
					ORAS("push", ociLayoutPath, existing, ref, foobar.FileBarName).
						WithWorkDir(tempDir).
						ExpectFailure().
						MatchErrKeyWords("Error:", "invalid reference", invalidLayoutTag).
						Exec()
				})
			}
		})

		It("should reject it in `cp --to-oci-layout` and not create or modify the layout", func() {
			src := PrepareTempOCI(ImageRepo)
			dstDir := filepath.Join(GinkgoT().TempDir(), "dst")
			ORAS("cp", Flags.FromLayout, LayoutRef(src, multi_arch.Tag), Flags.ToLayout, LayoutRef(dstDir, invalidLayoutTag)).
				ExpectFailure().
				MatchErrKeyWords("Error:", "invalid reference", invalidLayoutTag).
				Exec()
			Expect(dstDir).ShouldNot(BeADirectory())

			existing := PrepareTempOCI(ImageRepo)
			expectIndexUnchanged(existing, func() {
				ORAS("cp", Flags.FromLayout, LayoutRef(src, multi_arch.Tag), Flags.ToLayout, LayoutRef(existing, invalidLayoutTag)).
					ExpectFailure().
					MatchErrKeyWords("Error:", "invalid reference", invalidLayoutTag).
					Exec()
			})
		})

		It("should reject it in `cp --to-oci-layout-path` and not create or modify the layout", func() {
			src := PrepareTempOCI(ImageRepo)
			for _, ref := range []string{invalidLayoutTag, "example.com/repo:" + invalidLayoutTag} {
				dstDir := filepath.Join(GinkgoT().TempDir(), "dst")
				ORAS("cp", Flags.FromLayout, LayoutRef(src, multi_arch.Tag), Flags.ToLayoutPath, dstDir, ref).
					ExpectFailure().
					MatchErrKeyWords("Error:", "invalid reference", invalidLayoutTag).
					Exec()
				Expect(dstDir).ShouldNot(BeADirectory())

				existing := PrepareTempOCI(ImageRepo)
				expectIndexUnchanged(existing, func() {
					ORAS("cp", Flags.FromLayout, LayoutRef(src, multi_arch.Tag), Flags.ToLayoutPath, existing, ref).
						ExpectFailure().
						MatchErrKeyWords("Error:", "invalid reference", invalidLayoutTag).
						Exec()
				})
			}
		})

		It("should reject it in `tag --oci-layout` and leave the layout unchanged", func() {
			root := PrepareTempOCI(ImageRepo)
			expectIndexUnchanged(root, func() {
				ORAS("tag", Flags.Layout, LayoutRef(root, multi_arch.Tag), invalidLayoutTag).
					ExpectFailure().
					MatchErrKeyWords("Error:", "invalid reference").
					Exec()
			})
			expectIndexUnchanged(root, func() {
				ORAS("tag", Flags.Layout, LayoutRef(root, multi_arch.Tag), "valid-tag", invalidLayoutTag).
					ExpectFailure().
					MatchErrKeyWords("Error:", "invalid reference", invalidLayoutTag).
					Exec()
			})
		})

		It("should reject it in `manifest push --oci-layout` and `--oci-layout-path` without creating or modifying the layout", func() {
			tempDir := GinkgoT().TempDir()
			manifestPath := filepath.Join(tempDir, "manifest.json")
			manifestBody := []byte(`{"schemaVersion":2,"mediaType":"application/vnd.oci.image.manifest.v1+json","config":{"mediaType":"application/vnd.oci.empty.v1+json","digest":"sha256:44136fa355b3678a1146ad16f7e8649e94fb4fc21fe77e8310c060f61caaff8a","size":2},"layers":[]}`)
			Expect(os.WriteFile(manifestPath, manifestBody, 0o600)).Should(Succeed())

			layoutDir := filepath.Join(tempDir, "layout-new")
			ORAS("manifest", "push", Flags.Layout, LayoutRef(layoutDir, invalidLayoutTag), manifestPath).
				ExpectFailure().
				MatchErrKeyWords("Error:", "invalid reference", invalidLayoutTag).
				Exec()
			Expect(layoutDir).ShouldNot(BeADirectory())

			existing := PrepareTempOCI(ImageRepo)
			expectIndexUnchanged(existing, func() {
				ORAS("manifest", "push", Flags.Layout, LayoutRef(existing, invalidLayoutTag), manifestPath).
					ExpectFailure().
					MatchErrKeyWords("Error:", "invalid reference", invalidLayoutTag).
					Exec()
			})

			for _, ref := range []string{invalidLayoutTag, "example.com/repo:" + invalidLayoutTag} {
				pathDir := filepath.Join(tempDir, "layout-path-new")
				Expect(os.RemoveAll(pathDir)).Should(Succeed())
				ORAS("manifest", "push", ociLayoutPath, pathDir, ref, manifestPath).
					ExpectFailure().
					MatchErrKeyWords("Error:", "invalid reference", invalidLayoutTag).
					Exec()
				Expect(pathDir).ShouldNot(BeADirectory())

				existingPath := PrepareTempOCI(ImageRepo)
				expectIndexUnchanged(existingPath, func() {
					ORAS("manifest", "push", ociLayoutPath, existingPath, ref, manifestPath).
						ExpectFailure().
						MatchErrKeyWords("Error:", "invalid reference", invalidLayoutTag).
						Exec()
				})
			}
		})

		It("should reject it in `manifest index create --oci-layout` and `--oci-layout-path` without creating or modifying the layout", func() {
			layoutDir := filepath.Join(GinkgoT().TempDir(), "layout-new")
			ORAS("manifest", "index", "create", Flags.Layout, LayoutRef(layoutDir, invalidLayoutTag), multi_arch.Tag).
				ExpectFailure().
				MatchErrKeyWords("Error:", "invalid reference", invalidLayoutTag).
				Exec()
			Expect(layoutDir).ShouldNot(BeADirectory())

			existing := PrepareTempOCI(ImageRepo)
			expectIndexUnchanged(existing, func() {
				ORAS("manifest", "index", "create", Flags.Layout, LayoutRef(existing, invalidLayoutTag), multi_arch.Tag).
					ExpectFailure().
					MatchErrKeyWords("Error:", "invalid reference", invalidLayoutTag).
					Exec()
			})
			expectIndexUnchanged(existing, func() {
				ORAS("manifest", "index", "create", ociLayoutPath, existing, "example.com/repo:"+invalidLayoutTag, multi_arch.Tag).
					ExpectFailure().
					MatchErrKeyWords("Error:", "invalid reference", invalidLayoutTag).
					Exec()
			})
		})
	})
})
