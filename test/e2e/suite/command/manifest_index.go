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
	"bytes"
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/opencontainers/go-digest"
	ocispec "github.com/opencontainers/image-spec/specs-go/v1"
	"oras.land/oras/test/e2e/internal/testdata/multi_arch"
	"oras.land/oras/test/e2e/internal/testdata/nonjson_config"
	. "oras.land/oras/test/e2e/internal/utils"
)

var _ = Describe("ORAS beginners:", func() {
	When("running manifest index command", func() {
		When("running `manifest index create`", func() {
			It("should show help doc with alias", func() {
				ORAS("manifest", "index", "create", "--help").MatchKeyWords("Aliases", "pack").Exec()
			})
		})
	})

	When("running `manifest index update`", func() {
		It("should show help doc with --tag flag", func() {
			ORAS("manifest", "index", "update", "--help").MatchKeyWords("--tag", "tags for the updated index").Exec()
		})
	})
})

func indexTestRepo(subcommand string, text string) string {
	return fmt.Sprintf("command/index/%d/%s/%s", GinkgoRandomSeed(), subcommand, text)
}

func ValidateIndex(content []byte, manifests []ocispec.Descriptor) {
	var index ocispec.Index
	Expect(json.Unmarshal(content, &index)).ShouldNot(HaveOccurred())
	Expect(index.Manifests).To(Equal(manifests))
}

var _ = Describe("1.1 registry users:", func() {
	When("running `manifest index create`", func() {
		It("should create index by using source manifest digests", func() {
			testRepo := indexTestRepo("create", "by-digest")
			CopyZOTRepo(ImageRepo, testRepo)
			ORAS("manifest", "index", "create", RegistryRef(ZOTHost, testRepo, "latest"),
				string(multi_arch.LinuxAMD64.Digest), string(multi_arch.LinuxARM64.Digest)).
				MatchKeyWords("Digest: sha256:cce9590b1193d8bcb70467e2381dc81e77869be4801c09abe9bc274b6a1d2001").
				MatchErrKeyWords("Fetched", "sha256:9d84a5716c66a1d1b9c13f8ed157ba7d1edfe7f9b8766728b8a1f25c0d9c14c1",
					"Fetched", "sha256:4f93460061882467e6fb3b772dc6ab72130d9ac1906aed2fc7589a5cd145433c",
					"Pushed").Exec()
			// verify
			content := ORAS("manifest", "fetch", RegistryRef(ZOTHost, testRepo, "latest")).Exec().Out.Contents()
			expectedManifests := []ocispec.Descriptor{multi_arch.LinuxAMD64, multi_arch.LinuxARM64}
			ValidateIndex(content, expectedManifests)
		})

		It("should create index by using source manifest tags", func() {
			testRepo := indexTestRepo("create", "by-tag")
			CopyZOTRepo(ImageRepo, testRepo)
			ORAS("manifest", "index", "create", RegistryRef(ZOTHost, testRepo, "latest"),
				"linux-arm64", "linux-amd64").
				MatchKeyWords("Digest: sha256:5c98cfc90e390c575679370a5dc5e37b52e854bbb7b9cb80cc1f30b56b8d183e").
				MatchErrKeyWords("Fetched", "linux-arm64",
					"Fetched", "linux-amd64",
					"Pushed").Exec()
			// verify
			content := ORAS("manifest", "fetch", RegistryRef(ZOTHost, testRepo, "latest")).Exec().Out.Contents()
			expectedManifests := []ocispec.Descriptor{multi_arch.LinuxARM64, multi_arch.LinuxAMD64}
			ValidateIndex(content, expectedManifests)
		})

		It("should create index without tagging it", func() {
			testRepo := indexTestRepo("create", "no-tag")
			CopyZOTRepo(ImageRepo, testRepo)
			ORAS("manifest", "index", "create", RegistryRef(ZOTHost, testRepo, ""),
				"linux-arm64", "linux-amd64", "sha256:58efe73e78fe043ca31b89007a025c594ce12aa7e6da27d21c7b14b50112e255").
				MatchKeyWords("Digest: sha256:820503ae4fecfdb841b5b6acc8718c8c5b298cf6b8f2259010f370052341cec8").
				MatchErrKeyWords("Pushed").Exec()
			// verify
			content := ORAS("manifest", "fetch", RegistryRef(ZOTHost, testRepo, "sha256:820503ae4fecfdb841b5b6acc8718c8c5b298cf6b8f2259010f370052341cec8")).
				Exec().Out.Contents()
			expectedManifests := []ocispec.Descriptor{multi_arch.LinuxARM64, multi_arch.LinuxAMD64, multi_arch.LinuxARMV7}
			ValidateIndex(content, expectedManifests)
		})

		It("should create index with multiple tags", func() {
			testRepo := indexTestRepo("create", "multiple-tags")
			CopyZOTRepo(ImageRepo, testRepo)
			ORAS("manifest", "index", "create", fmt.Sprintf("%s,t1,t2,t3", RegistryRef(ZOTHost, testRepo, "t0")),
				"sha256:58efe73e78fe043ca31b89007a025c594ce12aa7e6da27d21c7b14b50112e255", "linux-arm64", "linux-amd64").
				MatchKeyWords("Tagged", "sha256:bfa1728d6292d5fa7689f8f4daa145ee6f067b5779528c6e059d1132745ef508").
				MatchErrKeyWords("Fetched", "Pushed").Exec()
			// verify
			expectedManifests := []ocispec.Descriptor{multi_arch.LinuxARMV7, multi_arch.LinuxARM64, multi_arch.LinuxAMD64}
			content := ORAS("manifest", "fetch", RegistryRef(ZOTHost, testRepo, "t0")).Exec().Out.Contents()
			ValidateIndex(content, expectedManifests)
			content = ORAS("manifest", "fetch", RegistryRef(ZOTHost, testRepo, "t1")).Exec().Out.Contents()
			ValidateIndex(content, expectedManifests)
			content = ORAS("manifest", "fetch", RegistryRef(ZOTHost, testRepo, "t2")).Exec().Out.Contents()
			ValidateIndex(content, expectedManifests)
			content = ORAS("manifest", "fetch", RegistryRef(ZOTHost, testRepo, "t3")).Exec().Out.Contents()
			ValidateIndex(content, expectedManifests)
		})

		It("should copy artifactType from child manifests", func() {
			testRepo := indexTestRepo("create", "child-artifact-type")
			CopyZOTRepo(ImageRepo, testRepo)
			artifactType := "application/vnd.test-example"
			ORAS("push", "--artifact-type", artifactType,
				RegistryRef(ZOTHost, testRepo, "with-artifact-type"),
				"foobar/bar:application/octet-stream").
				WithWorkDir(PrepareTempFiles()).
				MatchKeyWords("Pushed",
					"ArtifactType", artifactType).Exec()
			ORAS("manifest", "index", "create", RegistryRef(ZOTHost, testRepo, "latest"), "with-artifact-type").
				MatchErrKeyWords("Fetched", "with-artifact-type", "Pushed").Exec()
			// verify
			content := ORAS("manifest", "fetch", RegistryRef(ZOTHost, testRepo, "latest")).Exec().Out.Contents()
			var index ocispec.Index
			Expect(json.Unmarshal(content, &index)).ShouldNot(HaveOccurred())
			Expect(index.ArtifactType).To(BeEmpty())
			Expect(index.Manifests).To(HaveLen(1))
			Expect(index.Manifests[0].ArtifactType).To(Equal(artifactType))
		})

		It("should create nested indexes", func() {
			testRepo := indexTestRepo("create", "nested-index")
			CopyZOTRepo(ImageRepo, testRepo)
			ORAS("manifest", "index", "create", RegistryRef(ZOTHost, testRepo, "nested"), "multi").Exec()
			// verify
			content := ORAS("manifest", "fetch", RegistryRef(ZOTHost, testRepo, "nested")).Exec().Out.Contents()
			expectedManifests := []ocispec.Descriptor{multi_arch.DescriptorObject}
			ValidateIndex(content, expectedManifests)
		})

		It("should create index from image with non-json config", func() {
			testRepo := indexTestRepo("create", "nonjson-config")
			CopyZOTRepo(ImageRepo, testRepo)
			ORAS("manifest", "index", "create", RegistryRef(ZOTHost, testRepo, "unusual-config"),
				"nonjson-config").Exec()
			// verify
			content := ORAS("manifest", "fetch", RegistryRef(ZOTHost, testRepo, "unusual-config")).Exec().Out.Contents()
			expectedManifests := []ocispec.Descriptor{nonjson_config.Descriptor}
			ValidateIndex(content, expectedManifests)
		})

		It("should create index with annotations", func() {
			testRepo := indexTestRepo("create", "with-annotations")
			key := "image-anno-key"
			value := "image-anno-value"
			CopyZOTRepo(ImageRepo, testRepo)
			ORAS("manifest", "index", "create", RegistryRef(ZOTHost, testRepo, "v1"), "--annotation", fmt.Sprintf("%s=%s", key, value)).Exec()
			// verify
			content := ORAS("manifest", "fetch", RegistryRef(ZOTHost, testRepo, "v1")).Exec().Out.Contents()
			var manifest ocispec.Manifest
			Expect(json.Unmarshal(content, &manifest)).ShouldNot(HaveOccurred())
			Expect(manifest.Annotations[key]).To(Equal(value))
		})

		It("should create index with platforms set by --artifact-platform", func() {
			testRepo := indexTestRepo("create", "artifact-platform")
			for _, tag := range []string{"tool-amd64", "tool-arm64"} {
				ORAS("push", RegistryRef(ZOTHost, testRepo, tag), "--artifact-type", "application/vnd.test.tool", "--annotation", "tag="+tag).Exec()
			}
			ORAS("manifest", "index", "create", RegistryRef(ZOTHost, testRepo, "v1"), "tool-amd64", "tool-arm64",
				"--artifact-platform", "tool-amd64=linux/amd64", "--artifact-platform", "tool-arm64=linux/arm64/v8").Exec()
			// verify
			for tag, platform := range map[string]string{"tool-amd64": "linux/amd64", "tool-arm64": "linux/arm64/v8"} {
				want := strings.TrimSpace(string(ORAS("resolve", RegistryRef(ZOTHost, testRepo, tag)).Exec().Out.Contents()))
				ORAS("resolve", RegistryRef(ZOTHost, testRepo, "v1"), "--platform", platform).MatchKeyWords(want).Exec()
			}
		})

		It("should fail if --artifact-platform is given for a manifest that is not a source", func() {
			testRepo := indexTestRepo("create", "artifact-platform-unknown")
			CopyZOTRepo(ImageRepo, testRepo)
			ORAS("manifest", "index", "create", RegistryRef(ZOTHost, testRepo, "v1"), "linux-amd64",
				"--artifact-platform", "linux-arm64=linux/arm64").ExpectFailure().
				MatchErrKeyWords("Error:", "linux-arm64 is not one of the manifests to add").Exec()
		})

		It("should create index with artifactType", func() {
			testRepo := indexTestRepo("create", "with-artifact-type")
			artifactType := "application/vnd.test-example"
			CopyZOTRepo(ImageRepo, testRepo)
			ORAS("manifest", "index", "create", RegistryRef(ZOTHost, testRepo, "v1"), "--artifact-type", artifactType).Exec()
			// verify
			content := ORAS("manifest", "fetch", RegistryRef(ZOTHost, testRepo, "v1")).Exec().Out.Contents()
			var index ocispec.Index
			Expect(json.Unmarshal(content, &index)).ShouldNot(HaveOccurred())
			Expect(index.ArtifactType).To(Equal(artifactType))
		})

		It("should create index with artifactType while ignoring redundant options", func() {
			testRepo := indexTestRepo("create", "with-artifact-type-multi")
			ignoredArtifactType := "application/vnd.test-ignored"
			artifactType := "application/vnd.test-example"
			CopyZOTRepo(ImageRepo, testRepo)
			ORAS("manifest", "index", "create", RegistryRef(ZOTHost, testRepo, "v1"), "--artifact-type", ignoredArtifactType, "--artifact-type", artifactType).Exec()
			// verify
			content := ORAS("manifest", "fetch", RegistryRef(ZOTHost, testRepo, "v1")).Exec().Out.Contents()
			var index ocispec.Index
			Expect(json.Unmarshal(content, &index)).ShouldNot(HaveOccurred())
			Expect(index.ArtifactType).To(Equal(artifactType))
		})

		It("should reject invalid artifactType", func() {
			root := PrepareTempOCI(ImageRepo)
			ORAS("manifest", "index", "create", Flags.Layout, LayoutRef(root, "index"),
				"--artifact-type", "invalid", string(multi_arch.LinuxAMD64.Digest)).
				ExpectFailure().MatchErrKeyWords("invalid media type").Exec()
		})

		It("should output created index to file", func() {
			testRepo := indexTestRepo("create", "output-to-file")
			CopyZOTRepo(ImageRepo, testRepo)
			filePath := filepath.Join(GinkgoT().TempDir(), "createdIndex")
			ORAS("manifest", "index", "create", RegistryRef(ZOTHost, testRepo, ""), string(multi_arch.LinuxAMD64.Digest), "--output", filePath).Exec()
			MatchFile(filePath, multi_arch.OutputIndex, DefaultTimeout)
		})

		It("should output created index to stdout", func() {
			testRepo := indexTestRepo("create", "output-to-stdout")
			CopyZOTRepo(ImageRepo, testRepo)
			ORAS("manifest", "index", "create", RegistryRef(ZOTHost, testRepo, ""), string(multi_arch.LinuxAMD64.Digest),
				"--output", "-").MatchContent(multi_arch.OutputIndex).Exec()
		})

		It("should fail if given a reference that does not exist in the repo", func() {
			testRepo := indexTestRepo("create", "nonexist-ref")
			CopyZOTRepo(ImageRepo, testRepo)
			ORAS("manifest", "index", "create", RegistryRef(ZOTHost, testRepo, ""),
				"does-not-exist").ExpectFailure().
				MatchErrKeyWords("Error", "could not find", "does-not-exist").Exec()
		})

		It("should fail if the target digest does not match the created index", func() {
			testRepo := indexTestRepo("create", "mismatched-digest")
			CopyZOTRepo(ImageRepo, testRepo)
			ORAS("manifest", "index", "create", RegistryRef(ZOTHost, testRepo, string(multi_arch.LinuxAMD64.Digest)),
				string(multi_arch.LinuxAMD64.Digest)).ExpectFailure().
				MatchErrKeyWords("Error", string(multi_arch.LinuxAMD64.Digest), "does not match the digest").Exec()
		})

		It("should fail if given annotation input of wrong format", func() {
			testRepo := indexTestRepo("create", "bad-annotations")
			CopyZOTRepo(ImageRepo, testRepo)
			ORAS("manifest", "index", "create", RegistryRef(ZOTHost, testRepo, ""),
				string(multi_arch.LinuxAMD64.Digest), "-a", "foo:bar").ExpectFailure().
				MatchErrKeyWords("Error", "annotation value doesn't match the required format").Exec()
		})
	})

	When("running `manifest index update`", func() {
		It("should update by specifying the index tag", func() {
			testRepo := indexTestRepo("update", "by-index-tag")
			CopyZOTRepo(ImageRepo, testRepo)
			// create an index for testing purpose
			ORAS("manifest", "index", "create", RegistryRef(ZOTHost, testRepo, "latest"),
				string(multi_arch.LinuxAMD64.Digest), string(multi_arch.LinuxARM64.Digest)).Exec()
			// add a manifest to the index
			ORAS("manifest", "index", "update", RegistryRef(ZOTHost, testRepo, "latest"),
				"--add", string(multi_arch.LinuxARMV7.Digest)).
				MatchKeyWords("sha256:84887718c9e61daa0f1996aad3ae2eb10db15dcbdab394e4b2dfee7967c55f2c").Exec()
			// verify
			content := ORAS("manifest", "fetch", RegistryRef(ZOTHost, testRepo, "latest")).Exec().Out.Contents()
			expectedManifests := []ocispec.Descriptor{multi_arch.LinuxAMD64, multi_arch.LinuxARM64, multi_arch.LinuxARMV7}
			ValidateIndex(content, expectedManifests)
		})

		It("should update by specifying the index digest", func() {
			testRepo := indexTestRepo("update", "by-index-digest")
			CopyZOTRepo(ImageRepo, testRepo)
			// create an index for testing purpose
			ORAS("manifest", "index", "create", RegistryRef(ZOTHost, testRepo, ""),
				string(multi_arch.LinuxAMD64.Digest), string(multi_arch.LinuxARM64.Digest)).Exec()
			// add a manifest to the index
			ORAS("manifest", "index", "update", RegistryRef(ZOTHost, testRepo, "sha256:cce9590b1193d8bcb70467e2381dc81e77869be4801c09abe9bc274b6a1d2001"),
				"--add", string(multi_arch.LinuxARMV7.Digest)).
				MatchKeyWords("sha256:84887718c9e61daa0f1996aad3ae2eb10db15dcbdab394e4b2dfee7967c55f2c").Exec()
			// verify
			content := ORAS("manifest", "fetch", RegistryRef(ZOTHost, testRepo, "sha256:84887718c9e61daa0f1996aad3ae2eb10db15dcbdab394e4b2dfee7967c55f2c")).
				Exec().Out.Contents()
			expectedManifests := []ocispec.Descriptor{multi_arch.LinuxAMD64, multi_arch.LinuxARM64, multi_arch.LinuxARMV7}
			ValidateIndex(content, expectedManifests)
		})

		It("should update by add, merge and remove flags", func() {
			testRepo := indexTestRepo("update", "all-flags")
			CopyZOTRepo(ImageRepo, testRepo)
			// create indexes for testing purpose
			ORAS("manifest", "index", "create", RegistryRef(ZOTHost, testRepo, "index01"),
				string(multi_arch.LinuxAMD64.Digest)).Exec()
			ORAS("manifest", "index", "create", RegistryRef(ZOTHost, testRepo, "index02"),
				string(multi_arch.LinuxARM64.Digest)).Exec()
			// update index with add, merge and remove flags
			ORAS("manifest", "index", "update", RegistryRef(ZOTHost, testRepo, "index01"),
				"--add", string(multi_arch.LinuxARMV7.Digest), "--merge", "index02",
				"--remove", string(multi_arch.LinuxAMD64.Digest)).Exec()
			// verify
			content := ORAS("manifest", "fetch", RegistryRef(ZOTHost, testRepo, "index01")).Exec().Out.Contents()
			expectedManifests := []ocispec.Descriptor{multi_arch.LinuxARMV7, multi_arch.LinuxARM64}
			ValidateIndex(content, expectedManifests)
		})

		It("should set the platform of an added manifest by --artifact-platform", func() {
			testRepo := indexTestRepo("update", "artifact-platform")
			CopyZOTRepo(ImageRepo, testRepo)
			ORAS("manifest", "index", "create", RegistryRef(ZOTHost, testRepo, "v1"), "linux-amd64").Exec()
			ORAS("push", RegistryRef(ZOTHost, testRepo, "tool"), "--artifact-type", "application/vnd.test.tool").Exec()
			ORAS("manifest", "index", "update", RegistryRef(ZOTHost, testRepo, "v1"), "--add", "tool",
				"--artifact-platform", "tool=darwin/arm64").Exec()
			// verify
			want := strings.TrimSpace(string(ORAS("resolve", RegistryRef(ZOTHost, testRepo, "tool")).Exec().Out.Contents()))
			ORAS("resolve", RegistryRef(ZOTHost, testRepo, "v1"), "--platform", "darwin/arm64").MatchKeyWords(want).Exec()
			ORAS("resolve", RegistryRef(ZOTHost, testRepo, "v1"), "--platform", "linux/amd64").MatchKeyWords(string(multi_arch.LinuxAMD64.Digest)).Exec()
		})

		It("should fail to set the platform of a manifest that is already in the index", func() {
			testRepo := indexTestRepo("update", "artifact-platform-listed")
			CopyZOTRepo(ImageRepo, testRepo)
			ORAS("manifest", "index", "create", RegistryRef(ZOTHost, testRepo, "v1"), "linux-amd64").Exec()
			ORAS("manifest", "index", "update", RegistryRef(ZOTHost, testRepo, "v1"), "--add", "linux-amd64",
				"--artifact-platform", "linux-amd64=darwin/amd64").ExpectFailure().
				MatchErrKeyWords("Error:", "already in the index", "--remove").Exec()
		})

		It("should update artifactType", func() {
			testRepo := indexTestRepo("update", "artifact-type")
			CopyZOTRepo(ImageRepo, testRepo)
			// source index
			ORAS("manifest", "index", "create", RegistryRef(ZOTHost, testRepo, "index"),
				string(multi_arch.LinuxAMD64.Digest)).Exec()
			// update index with artifact type
			artifactType := "application/vnd.test-example"
			ORAS("manifest", "index", "update", RegistryRef(ZOTHost, testRepo, "index"),
				"--artifact-type", artifactType).Exec()
			// verify
			content := ORAS("manifest", "fetch", RegistryRef(ZOTHost, testRepo, "index")).Exec().Out.Contents()
			var index ocispec.Index
			Expect(json.Unmarshal(content, &index)).ShouldNot(HaveOccurred())
			Expect(index.ArtifactType).To(Equal(artifactType))
		})

		It("should remove artifactType", func() {
			testRepo := indexTestRepo("update", "artifact-type-unset")
			CopyZOTRepo(ImageRepo, testRepo)
			// source index
			ORAS("manifest", "index", "create", RegistryRef(ZOTHost, testRepo, "index"),
				"--artifact-type", "application/vnd.old", string(multi_arch.LinuxAMD64.Digest)).Exec()
			// update index with artifact type
			ORAS("manifest", "index", "update", RegistryRef(ZOTHost, testRepo, "index"),
				"--artifact-type", "").Exec()
			// verify
			content := ORAS("manifest", "fetch", RegistryRef(ZOTHost, testRepo, "index")).Exec().Out.Contents()
			var index ocispec.Index
			Expect(json.Unmarshal(content, &index)).ShouldNot(HaveOccurred())
			Expect(index.ArtifactType).To(BeEmpty())
		})

		It("should set, overwrite and preserve annotations", func() {
			testRepo := indexTestRepo("update", "annotations")
			CopyZOTRepo(ImageRepo, testRepo)
			// source index
			ORAS("manifest", "index", "create", RegistryRef(ZOTHost, testRepo, "index"),
				"--annotation", "version=v1", "--annotation", "source=ci",
				string(multi_arch.LinuxAMD64.Digest), string(multi_arch.LinuxARM64.Digest)).Exec()
			// update index with annotations
			ORAS("manifest", "index", "update", RegistryRef(ZOTHost, testRepo, "index"),
				"--annotation", "version=v2", "--annotation", "channel=stable").Exec()
			// verify
			content := ORAS("manifest", "fetch", RegistryRef(ZOTHost, testRepo, "index")).Exec().Out.Contents()
			ValidateIndex(content, []ocispec.Descriptor{multi_arch.LinuxAMD64, multi_arch.LinuxARM64})
			var index ocispec.Index
			Expect(json.Unmarshal(content, &index)).ShouldNot(HaveOccurred())
			Expect(index.Annotations).To(Equal(map[string]string{"version": "v2", "source": "ci", "channel": "stable"}))
		})

		It("should update annotations by index digest and tag the updated index", func() {
			testRepo := indexTestRepo("update", "annotations-by-digest")
			CopyZOTRepo(ImageRepo, testRepo)
			// source index
			ORAS("manifest", "index", "create", RegistryRef(ZOTHost, testRepo, "source"),
				"--annotation", "version=v1",
				string(multi_arch.LinuxAMD64.Digest), string(multi_arch.LinuxARM64.Digest)).Exec()
			source := ORAS("manifest", "fetch", RegistryRef(ZOTHost, testRepo, "source")).Exec().Out.Contents()
			// update index with annotations
			ORAS("manifest", "index", "update", RegistryRef(ZOTHost, testRepo, digest.FromBytes(source).String()),
				"--annotation", "version=v2", "--tag", "release").Exec()
			// verify
			content := ORAS("manifest", "fetch", RegistryRef(ZOTHost, testRepo, "release")).Exec().Out.Contents()
			ValidateIndex(content, []ocispec.Descriptor{multi_arch.LinuxAMD64, multi_arch.LinuxARM64})
			var index ocispec.Index
			Expect(json.Unmarshal(content, &index)).ShouldNot(HaveOccurred())
			Expect(index.Annotations).To(Equal(map[string]string{"version": "v2"}))
			// the source index is unchanged
			Expect(ORAS("manifest", "fetch", RegistryRef(ZOTHost, testRepo, "source")).Exec().Out.Contents()).To(Equal(source))
		})

		It("should update annotations together with add and merge flags", func() {
			testRepo := indexTestRepo("update", "annotations-add-merge")
			CopyZOTRepo(ImageRepo, testRepo)
			// create indexes for testing purpose
			ORAS("manifest", "index", "create", RegistryRef(ZOTHost, testRepo, "index01"),
				"--annotation", "version=v1", string(multi_arch.LinuxAMD64.Digest)).Exec()
			ORAS("manifest", "index", "create", RegistryRef(ZOTHost, testRepo, "index02"),
				"--annotation", "merged=true", string(multi_arch.LinuxARM64.Digest)).Exec()
			// update index with annotation, add and merge flags
			ORAS("manifest", "index", "update", RegistryRef(ZOTHost, testRepo, "index01"),
				"--annotation", "version=v2", "--add", string(multi_arch.LinuxARMV7.Digest), "--merge", "index02").Exec()
			// verify
			content := ORAS("manifest", "fetch", RegistryRef(ZOTHost, testRepo, "index01")).Exec().Out.Contents()
			ValidateIndex(content, []ocispec.Descriptor{multi_arch.LinuxAMD64, multi_arch.LinuxARMV7, multi_arch.LinuxARM64})
			var index ocispec.Index
			Expect(json.Unmarshal(content, &index)).ShouldNot(HaveOccurred())
			// annotations of the merged index are not carried over
			Expect(index.Annotations).To(Equal(map[string]string{"version": "v2"}))
		})

		It("should preserve fields that are not defined by the OCI image spec", func() {
			testRepo := indexTestRepo("update", "unknown-fields")
			CopyZOTRepo(ImageRepo, testRepo)
			// source index
			entry := fmt.Sprintf(`{"mediaType":"%s","digest":"%s","size":%d,"x-entry":"keep"}`,
				multi_arch.LinuxAMD64.MediaType, multi_arch.LinuxAMD64.Digest, multi_arch.LinuxAMD64.Size)
			source := `{"schemaVersion":2,"mediaType":"application/vnd.oci.image.index.v1+json","x-custom":"keep","manifests":[` + entry + `]`
			ORAS("manifest", "push", RegistryRef(ZOTHost, testRepo, "index"), "-").
				WithInput(strings.NewReader(source + `}`)).Exec()
			// update index with annotations
			ORAS("manifest", "index", "update", RegistryRef(ZOTHost, testRepo, "index"), "--annotation", "key=val").Exec()
			// verify
			ORAS("manifest", "fetch", RegistryRef(ZOTHost, testRepo, "index")).
				MatchContent(source + `,"annotations":{"key":"val"}}`).Exec()
		})

		It("should remove annotations", func() {
			testRepo := indexTestRepo("update", "remove-annotations")
			CopyZOTRepo(ImageRepo, testRepo)
			// source index
			ORAS("manifest", "index", "create", RegistryRef(ZOTHost, testRepo, "index"),
				"--annotation", "version=v1", "--annotation", "source=ci",
				string(multi_arch.LinuxAMD64.Digest), string(multi_arch.LinuxARM64.Digest)).Exec()
			// update index by removing an annotation
			ORAS("manifest", "index", "update", RegistryRef(ZOTHost, testRepo, "index"),
				"--annotation", "version=v2", "--remove-annotation", "source").Exec()
			// verify
			content := ORAS("manifest", "fetch", RegistryRef(ZOTHost, testRepo, "index")).Exec().Out.Contents()
			ValidateIndex(content, []ocispec.Descriptor{multi_arch.LinuxAMD64, multi_arch.LinuxARM64})
			var index ocispec.Index
			Expect(json.Unmarshal(content, &index)).ShouldNot(HaveOccurred())
			Expect(index.Annotations).To(Equal(map[string]string{"version": "v2"}))
		})

		It("should fail to remove an annotation that does not exist", func() {
			testRepo := indexTestRepo("update", "remove-missing-annotation")
			CopyZOTRepo(ImageRepo, testRepo)
			ORAS("manifest", "index", "update", RegistryRef(ZOTHost, testRepo, multi_arch.Tag), "--remove-annotation", "missing").
				ExpectFailure().MatchErrKeyWords("Error", `annotation "missing" does not exist`).Exec()
			ORAS("resolve", RegistryRef(ZOTHost, testRepo, multi_arch.Tag)).MatchKeyWords(multi_arch.Digest).Exec()
		})

		It("should fail if an annotation is both set and removed", func() {
			ORAS("manifest", "index", "update", RegistryRef(ZOTHost, ImageRepo, "multi"),
				"--annotation", "version=v1", "--remove-annotation", "version").
				ExpectFailure().MatchErrKeyWords("Error", `annotation "version" cannot be both set and removed`).Exec()
		})

		It("should fail if given annotation input of wrong format", func() {
			ORAS("manifest", "index", "update", RegistryRef(ZOTHost, ImageRepo, "multi"), "--annotation", "foo:bar").
				ExpectFailure().MatchErrKeyWords("Error", "annotation value doesn't match the required format").Exec()
		})

		It("should fail if duplicate annotation keys are given", func() {
			ORAS("manifest", "index", "update", RegistryRef(ZOTHost, ImageRepo, "multi"),
				"--annotation", "version=v1", "--annotation", "version=v2").
				ExpectFailure().MatchErrKeyWords("Error", "duplicate annotation key", "version").Exec()
		})

		It("should update and tag the updated index by --tag flag", func() {
			testRepo := indexTestRepo("update", "tag-updated-index")
			CopyZOTRepo(ImageRepo, testRepo)
			// create an index for testing purpose
			ORAS("manifest", "index", "create", RegistryRef(ZOTHost, testRepo, ""),
				string(multi_arch.LinuxAMD64.Digest), string(multi_arch.LinuxARM64.Digest)).Exec()
			// add a manifest to the index
			ORAS("manifest", "index", "update", RegistryRef(ZOTHost, testRepo, "sha256:cce9590b1193d8bcb70467e2381dc81e77869be4801c09abe9bc274b6a1d2001"),
				"--add", string(multi_arch.LinuxARMV7.Digest), "--tag", "updated").
				MatchKeyWords("sha256:84887718c9e61daa0f1996aad3ae2eb10db15dcbdab394e4b2dfee7967c55f2c").Exec()
			// verify
			content := ORAS("manifest", "fetch", RegistryRef(ZOTHost, testRepo, "updated")).
				Exec().Out.Contents()
			expectedManifests := []ocispec.Descriptor{multi_arch.LinuxAMD64, multi_arch.LinuxARM64, multi_arch.LinuxARMV7}
			ValidateIndex(content, expectedManifests)
		})

		It("should output updated index to file", func() {
			testRepo := indexTestRepo("update", "output-to-file")
			CopyZOTRepo(ImageRepo, testRepo)
			filePath := filepath.Join(GinkgoT().TempDir(), "updatedIndex")
			// create an index for testing purpose
			ORAS("manifest", "index", "create", RegistryRef(ZOTHost, testRepo, "v1")).Exec()
			// add a manifest to the index
			ORAS("manifest", "index", "update", RegistryRef(ZOTHost, testRepo, "v1"),
				"--add", string(multi_arch.LinuxAMD64.Digest), "--output", filePath).Exec()
			MatchFile(filePath, multi_arch.OutputIndex, DefaultTimeout)
		})

		It("should output updated index to stdout", func() {
			testRepo := indexTestRepo("update", "output-to-stdout")
			CopyZOTRepo(ImageRepo, testRepo)
			// create an index for testing purpose
			ORAS("manifest", "index", "create", RegistryRef(ZOTHost, testRepo, "v1")).Exec()
			// add a manifest to the index
			ORAS("manifest", "index", "update", RegistryRef(ZOTHost, testRepo, "v1"),
				"--add", string(multi_arch.LinuxAMD64.Digest), "--output", "-").MatchContent(multi_arch.OutputIndex).Exec()
		})

		It("should tag the index by --tag flag without any other change", func() {
			testRepo := indexTestRepo("update", "tag-only")
			CopyZOTRepo(ImageRepo, testRepo)
			indexDigest := ORAS("resolve", RegistryRef(ZOTHost, testRepo, "multi")).Exec().Out.Contents()
			ORAS("manifest", "index", "update", RegistryRef(ZOTHost, testRepo, "multi"), "--tag", "tag-only").
				MatchKeyWords("Tagged tag-only").Exec()
			ORAS("resolve", RegistryRef(ZOTHost, testRepo, "tag-only")).MatchContent(string(indexDigest)).Exec()
		})

		It("should not push if the index is unchanged", func() {
			testRepo := indexTestRepo("update", "unchanged")
			CopyZOTRepo(ImageRepo, testRepo)
			// an index that is repacked would get another digest
			indented := ORAS("manifest", "fetch", RegistryRef(ZOTHost, testRepo, "multi"), "--pretty").Exec().Out.Contents()
			ORAS("manifest", "push", RegistryRef(ZOTHost, testRepo, "indented"), "-").WithInput(bytes.NewReader(indented)).Exec()
			indexDigest := string(ORAS("resolve", RegistryRef(ZOTHost, testRepo, "indented")).Exec().Out.Contents())
			ORAS("manifest", "index", "update", RegistryRef(ZOTHost, testRepo, "indented"), "--add", string(multi_arch.LinuxAMD64.Digest)).
				MatchKeyWords("nothing to update", strings.TrimSpace(indexDigest)).Exec()
			ORAS("resolve", RegistryRef(ZOTHost, testRepo, "indented")).MatchContent(indexDigest).Exec()
		})

		It("should tell user nothing to update if no update flags are used", func() {
			testRepo := indexTestRepo("update", "no-flags")
			CopyZOTRepo(ImageRepo, testRepo)
			ORAS("manifest", "index", "update", RegistryRef(ZOTHost, testRepo, "nothing-to-update")).
				MatchKeyWords("nothing to update").Exec()
		})

		It("should fail if empty reference is given", func() {
			testRepo := indexTestRepo("update", "empty-reference")
			CopyZOTRepo(ImageRepo, testRepo)
			ORAS("manifest", "index", "update", RegistryRef(ZOTHost, testRepo, ""),
				"--add", string(multi_arch.LinuxARMV7.Digest)).ExpectFailure().
				MatchErrKeyWords("Error:", "no tag or digest specified").Exec()
		})

		It("should fail if a wrong reference is given as the index to update", func() {
			testRepo := indexTestRepo("update", "wrong-index-ref")
			CopyZOTRepo(ImageRepo, testRepo)
			ORAS("manifest", "index", "update", RegistryRef(ZOTHost, testRepo, "does-not-exist"),
				"--add", string(multi_arch.LinuxARMV7.Digest)).ExpectFailure().
				MatchErrKeyWords("Error", "could not find", "does-not-exist").Exec()
		})

		It("should fail if a wrong reference is given as the manifest to add", func() {
			testRepo := indexTestRepo("update", "wrong-add-ref")
			CopyZOTRepo(ImageRepo, testRepo)
			// create an index for testing purpose
			ORAS("manifest", "index", "create", RegistryRef(ZOTHost, testRepo, "add-wrong-tag"),
				string(multi_arch.LinuxAMD64.Digest), string(multi_arch.LinuxARM64.Digest)).Exec()
			// add a manifest to the index
			ORAS("manifest", "index", "update", RegistryRef(ZOTHost, testRepo, "add-wrong-tag"),
				"--add", "does-not-exist").ExpectFailure().
				MatchErrKeyWords("Error", "could not find", "does-not-exist").Exec()
		})

		It("should fail if a wrong reference is given as the index to merge", func() {
			testRepo := indexTestRepo("update", "wrong-merge-ref")
			CopyZOTRepo(ImageRepo, testRepo)
			// create an index for testing purpose
			ORAS("manifest", "index", "create", RegistryRef(ZOTHost, testRepo, "merge-wrong-tag"),
				string(multi_arch.LinuxAMD64.Digest), string(multi_arch.LinuxARM64.Digest)).Exec()
			// add a manifest to the index
			ORAS("manifest", "index", "update", RegistryRef(ZOTHost, testRepo, "merge-wrong-tag"),
				"--merge", "does-not-exist").ExpectFailure().
				MatchErrKeyWords("Error", "could not find", "does-not-exist").Exec()
		})

		It("should fail if a non-digest reference is given as the manifest to remove", func() {
			testRepo := indexTestRepo("update", "remove-by-tag")
			CopyZOTRepo(ImageRepo, testRepo)
			// create an index for testing purpose
			ORAS("manifest", "index", "create", RegistryRef(ZOTHost, testRepo, "remove-by-tag"),
				string(multi_arch.LinuxAMD64.Digest), string(multi_arch.LinuxARM64.Digest)).Exec()
			// add a manifest to the index
			ORAS("manifest", "index", "update", RegistryRef(ZOTHost, testRepo, "remove-by-tag"),
				"--remove", "latest").ExpectFailure().
				MatchErrKeyWords("Error", "latest", "is not a digest").Exec()
		})

		It("should fail if delete a manifest that does not exist in the index", func() {
			testRepo := indexTestRepo("update", "wrong-remove-ref-index")
			CopyZOTRepo(ImageRepo, testRepo)
			// create an index for testing purpose
			ORAS("manifest", "index", "create", RegistryRef(ZOTHost, testRepo, "remove-not-exist"),
				string(multi_arch.LinuxAMD64.Digest)).Exec()
			// add a manifest to the index
			ORAS("manifest", "index", "update", RegistryRef(ZOTHost, testRepo, "remove-not-exist"),
				"--remove", string(multi_arch.LinuxARM64.Digest)).ExpectFailure().
				MatchErrKeyWords("Error", "does not exist").Exec()
		})

		It("should fail if --tag is used with --output", func() {
			testRepo := indexTestRepo("update", "tag-and-output")
			CopyZOTRepo(ImageRepo, testRepo)
			// add a manifest to the index
			ORAS("manifest", "index", "update", RegistryRef(ZOTHost, testRepo, "v1"),
				"--add", string(multi_arch.LinuxAMD64.Digest), "--output", "-", "--tag", "v2").
				ExpectFailure().MatchErrKeyWords("--tag, --output cannot be used at the same time").Exec()
		})
	})
})

var _ = Describe("OCI image layout users:", func() {
	When("running `manifest index create`", func() {
		It("should create an index with source manifest digest", func() {
			root := PrepareTempOCI(ImageRepo)
			indexRef := LayoutRef(root, "latest")
			ORAS("manifest", "index", "create", Flags.Layout, indexRef, string(multi_arch.LinuxAMD64.Digest)).
				WithWorkDir(root).Exec()
			// verify
			content := ORAS("manifest", "fetch", Flags.Layout, indexRef).Exec().Out.Contents()
			expectedManifests := []ocispec.Descriptor{multi_arch.LinuxAMD64}
			ValidateIndex(content, expectedManifests)
		})

		It("should create an index with source manifest tag", func() {
			root := PrepareTempOCI(ImageRepo)
			indexRef := LayoutRef(root, "latest")
			ORAS("manifest", "index", "create", Flags.Layout, indexRef, "linux-amd64").
				WithWorkDir(root).Exec()
			// verify
			content := ORAS("manifest", "fetch", Flags.Layout, indexRef).Exec().Out.Contents()
			expectedManifests := []ocispec.Descriptor{multi_arch.LinuxAMD64}
			ValidateIndex(content, expectedManifests)
		})

		It("should create an index without tagging it", func() {
			root := PrepareTempOCI(ImageRepo)
			indexRef := LayoutRef(root, "")
			ORAS("manifest", "index", "create", Flags.Layout, indexRef, "linux-amd64").
				WithWorkDir(root).MatchKeyWords("Digest: sha256:c543059818cb70e6442597a33454ec1e3d3a2bdb526c17875578d33c2ddcf72e").Exec()
			// verify
			content := ORAS("manifest", "fetch", Flags.Layout, LayoutRef(root, "sha256:c543059818cb70e6442597a33454ec1e3d3a2bdb526c17875578d33c2ddcf72e")).Exec().Out.Contents()
			expectedManifests := []ocispec.Descriptor{multi_arch.LinuxAMD64}
			ValidateIndex(content, expectedManifests)
		})

		It("should create an index with multiple tags", func() {
			root := PrepareTempOCI(ImageRepo)
			indexRef := fmt.Sprintf("%s,t1,t2,t3", LayoutRef(root, "t0"))
			ORAS("manifest", "index", "create", Flags.Layout, indexRef, "linux-amd64").WithWorkDir(root).Exec()
			// verify
			expectedManifests := []ocispec.Descriptor{multi_arch.LinuxAMD64}
			content := ORAS("manifest", "fetch", Flags.Layout, LayoutRef(root, "t0")).Exec().Out.Contents()
			ValidateIndex(content, expectedManifests)
			content = ORAS("manifest", "fetch", Flags.Layout, LayoutRef(root, "t1")).Exec().Out.Contents()
			ValidateIndex(content, expectedManifests)
			content = ORAS("manifest", "fetch", Flags.Layout, LayoutRef(root, "t2")).Exec().Out.Contents()
			ValidateIndex(content, expectedManifests)
			content = ORAS("manifest", "fetch", Flags.Layout, LayoutRef(root, "t3")).Exec().Out.Contents()
			ValidateIndex(content, expectedManifests)
		})

		It("should copy artifactType from child manifests", func() {
			root := PrepareTempOCI(ImageRepo)
			artifactType := "application/vnd.test-example"
			ORAS("push", "--artifact-type", artifactType,
				Flags.Layout, LayoutRef(root, "with-artifact-type"),
				"foobar/bar:application/octet-stream").
				WithWorkDir(PrepareTempFiles()).
				MatchKeyWords("Pushed",
					"ArtifactType", artifactType).Exec()
			ORAS("manifest", "index", "create", Flags.Layout, LayoutRef(root, "latest"), "with-artifact-type").
				MatchErrKeyWords("Fetched", "with-artifact-type", "Pushed").Exec()
			// verify
			content := ORAS("manifest", "fetch", Flags.Layout, LayoutRef(root, "latest")).Exec().Out.Contents()
			var index ocispec.Index
			Expect(json.Unmarshal(content, &index)).ShouldNot(HaveOccurred())
			Expect(index.ArtifactType).To(BeEmpty())
			Expect(index.Manifests).To(HaveLen(1))
			Expect(index.Manifests[0].ArtifactType).To(Equal(artifactType))
		})

		It("should create nested indexes", func() {
			root := PrepareTempOCI(ImageRepo)
			indexRef := LayoutRef(root, "nested-index")
			ORAS("manifest", "index", "create", Flags.Layout, indexRef, "multi").WithWorkDir(root).Exec()
			// verify
			content := ORAS("manifest", "fetch", Flags.Layout, indexRef).Exec().Out.Contents()
			expectedManifests := []ocispec.Descriptor{multi_arch.DescriptorObject}
			ValidateIndex(content, expectedManifests)
		})

		It("should create index from image with non-json config", func() {
			root := PrepareTempOCI(ImageRepo)
			indexRef := LayoutRef(root, "unusual-config")
			ORAS("manifest", "index", "create", Flags.Layout, indexRef, "nonjson-config").WithWorkDir(root).Exec()
			// verify
			content := ORAS("manifest", "fetch", Flags.Layout, indexRef).Exec().Out.Contents()
			expectedManifests := []ocispec.Descriptor{nonjson_config.Descriptor}
			ValidateIndex(content, expectedManifests)
		})

		It("should create index with annotations", func() {
			root := PrepareTempOCI(ImageRepo)
			indexRef := LayoutRef(root, "with-annotations")
			key := "image-anno-key"
			value := "image-anno-value"
			ORAS("manifest", "index", "create", Flags.Layout, indexRef, "--annotation", fmt.Sprintf("%s=%s", key, value)).Exec()
			// verify
			content := ORAS("manifest", "fetch", Flags.Layout, indexRef).Exec().Out.Contents()
			var manifest ocispec.Manifest
			Expect(json.Unmarshal(content, &manifest)).ShouldNot(HaveOccurred())
			Expect(manifest.Annotations[key]).To(Equal(value))
		})

		It("should create index with artifactType", func() {
			root := PrepareTempOCI(ImageRepo)
			indexRef := LayoutRef(root, "with-artifact-type")
			artifactType := "application/vnd.test-example"
			ORAS("manifest", "index", "create", Flags.Layout, indexRef, "--artifact-type", artifactType).Exec()
			// verify
			content := ORAS("manifest", "fetch", Flags.Layout, indexRef).Exec().Out.Contents()
			var index ocispec.Index
			Expect(json.Unmarshal(content, &index)).ShouldNot(HaveOccurred())
			Expect(index.ArtifactType).To(Equal(artifactType))
		})

		It("should create index with artifactType while ignoring redundant options", func() {
			root := PrepareTempOCI(ImageRepo)
			indexRef := LayoutRef(root, "with-artifact-type-multi")
			ignoredArtifactType := "application/vnd.test-ignored"
			artifactType := "application/vnd.test-example"
			ORAS("manifest", "index", "create", Flags.Layout, indexRef, "--artifact-type", ignoredArtifactType, "--artifact-type", artifactType).Exec()
			// verify
			content := ORAS("manifest", "fetch", Flags.Layout, indexRef).Exec().Out.Contents()
			var index ocispec.Index
			Expect(json.Unmarshal(content, &index)).ShouldNot(HaveOccurred())
			Expect(index.ArtifactType).To(Equal(artifactType))
		})

		It("should output created index to file", func() {
			root := PrepareTempOCI(ImageRepo)
			indexRef := LayoutRef(root, "output-to-file")
			filePath := filepath.Join(GinkgoT().TempDir(), "createdIndex")
			ORAS("manifest", "index", "create", Flags.Layout, indexRef, string(multi_arch.LinuxAMD64.Digest), "--output", filePath).Exec()
			MatchFile(filePath, multi_arch.OutputIndex, DefaultTimeout)
		})

		It("should output created index to stdout", func() {
			root := PrepareTempOCI(ImageRepo)
			indexRef := LayoutRef(root, "output-to-stdout")
			ORAS("manifest", "index", "create", Flags.Layout, indexRef, string(multi_arch.LinuxAMD64.Digest),
				"--output", "-").MatchContent(multi_arch.OutputIndex).Exec()
		})

		It("should fail if given a reference that does not exist in the repo", func() {
			root := PrepareTempOCI(ImageRepo)
			indexRef := LayoutRef(root, "latest")
			ORAS("manifest", "index", "create", Flags.Layout, indexRef, "does-not-exist").ExpectFailure().
				MatchErrKeyWords("Error", "could not find", "does-not-exist").Exec()
		})

		It("should fail if given a digest that is not a manifest", func() {
			root := PrepareTempOCI(ImageRepo)
			indexRef := LayoutRef(root, "latest")
			ORAS("manifest", "index", "create", Flags.Layout, indexRef, "sha256:02c15a8d1735c65bb8ca86c716615d3c0d8beb87dc68ed88bb49192f90b184e2").ExpectFailure().
				MatchErrKeyWords("is not a manifest").Exec()
		})
	})

	When("running `manifest index update`", func() {
		It("should update by specifying the index tag", func() {
			root := PrepareTempOCI(ImageRepo)
			indexRef := LayoutRef(root, "latest")
			// create an index for testing purpose
			ORAS("manifest", "index", "create", Flags.Layout, indexRef,
				string(multi_arch.LinuxAMD64.Digest), string(multi_arch.LinuxARM64.Digest)).Exec()
			// add a manifest to the index
			ORAS("manifest", "index", "update", Flags.Layout, indexRef,
				"--add", string(multi_arch.LinuxARMV7.Digest)).
				MatchKeyWords("sha256:84887718c9e61daa0f1996aad3ae2eb10db15dcbdab394e4b2dfee7967c55f2c").Exec()
			// verify
			content := ORAS("manifest", "fetch", Flags.Layout, indexRef).Exec().Out.Contents()
			expectedManifests := []ocispec.Descriptor{multi_arch.LinuxAMD64, multi_arch.LinuxARM64, multi_arch.LinuxARMV7}
			ValidateIndex(content, expectedManifests)
		})

		It("should update by specifying the index digest", func() {
			root := PrepareTempOCI(ImageRepo)
			// create an index for testing purpose
			ORAS("manifest", "index", "create", Flags.Layout, LayoutRef(root, ""),
				string(multi_arch.LinuxAMD64.Digest), string(multi_arch.LinuxARM64.Digest)).Exec()
			// add a manifest to the index
			ORAS("manifest", "index", "update", Flags.Layout, LayoutRef(root, "sha256:cce9590b1193d8bcb70467e2381dc81e77869be4801c09abe9bc274b6a1d2001"),
				"--add", string(multi_arch.LinuxARMV7.Digest)).
				MatchKeyWords("sha256:84887718c9e61daa0f1996aad3ae2eb10db15dcbdab394e4b2dfee7967c55f2c").Exec()
			// verify
			content := ORAS("manifest", "fetch", Flags.Layout, LayoutRef(root, "sha256:84887718c9e61daa0f1996aad3ae2eb10db15dcbdab394e4b2dfee7967c55f2c")).
				Exec().Out.Contents()
			expectedManifests := []ocispec.Descriptor{multi_arch.LinuxAMD64, multi_arch.LinuxARM64, multi_arch.LinuxARMV7}
			ValidateIndex(content, expectedManifests)
		})

		It("should update by add, merge and remove flags", func() {
			root := PrepareTempOCI(ImageRepo)
			// create indexes for testing purpose
			ORAS("manifest", "index", "create", Flags.Layout, LayoutRef(root, "index01"),
				string(multi_arch.LinuxAMD64.Digest)).Exec()
			ORAS("manifest", "index", "create", Flags.Layout, LayoutRef(root, "index02"),
				string(multi_arch.LinuxARM64.Digest)).Exec()
			// update index with add, merge and remove flags
			ORAS("manifest", "index", "update", Flags.Layout, LayoutRef(root, "index01"),
				"--add", string(multi_arch.LinuxARMV7.Digest), "--merge", "index02",
				"--remove", string(multi_arch.LinuxAMD64.Digest)).Exec()
			// verify
			content := ORAS("manifest", "fetch", Flags.Layout, LayoutRef(root, "index01")).Exec().Out.Contents()
			expectedManifests := []ocispec.Descriptor{multi_arch.LinuxARMV7, multi_arch.LinuxARM64}
			ValidateIndex(content, expectedManifests)
		})

		It("should update artifactType", func() {
			root := PrepareTempOCI(ImageRepo)
			// source index
			ORAS("manifest", "index", "create", Flags.Layout, LayoutRef(root, "index"),
				string(multi_arch.LinuxAMD64.Digest)).Exec()
			// update index with artifact type
			artifactType := "application/vnd.test-example"
			ORAS("manifest", "index", "update", Flags.Layout, LayoutRef(root, "index"),
				"--artifact-type", artifactType).Exec()
			// verify
			content := ORAS("manifest", "fetch", Flags.Layout, LayoutRef(root, "index")).Exec().Out.Contents()
			var index ocispec.Index
			Expect(json.Unmarshal(content, &index)).ShouldNot(HaveOccurred())
			Expect(index.ArtifactType).To(Equal(artifactType))
		})

		It("should remove artifactType", func() {
			root := PrepareTempOCI(ImageRepo)
			// source index
			ORAS("manifest", "index", "create", Flags.Layout, LayoutRef(root, "index"),
				"--artifact-type", "application/vnd.old", string(multi_arch.LinuxAMD64.Digest)).Exec()
			// update index with artifact type
			ORAS("manifest", "index", "update", Flags.Layout, LayoutRef(root, "index"),
				"--artifact-type", "").Exec()
			// verify
			content := ORAS("manifest", "fetch", Flags.Layout, LayoutRef(root, "index")).Exec().Out.Contents()
			var index ocispec.Index
			Expect(json.Unmarshal(content, &index)).ShouldNot(HaveOccurred())
			Expect(index.ArtifactType).To(BeEmpty())
		})

		It("should set, overwrite and preserve annotations", func() {
			root := PrepareTempOCI(ImageRepo)
			// source index
			ORAS("manifest", "index", "create", Flags.Layout, LayoutRef(root, "index"),
				"--annotation", "version=v1", "--annotation", "source=ci",
				string(multi_arch.LinuxAMD64.Digest), string(multi_arch.LinuxARM64.Digest)).Exec()
			// update index with annotations
			ORAS("manifest", "index", "update", Flags.Layout, LayoutRef(root, "index"),
				"--annotation", "version=v2", "--annotation", "channel=stable").Exec()
			// verify
			content := ORAS("manifest", "fetch", Flags.Layout, LayoutRef(root, "index")).Exec().Out.Contents()
			ValidateIndex(content, []ocispec.Descriptor{multi_arch.LinuxAMD64, multi_arch.LinuxARM64})
			var index ocispec.Index
			Expect(json.Unmarshal(content, &index)).ShouldNot(HaveOccurred())
			Expect(index.Annotations).To(Equal(map[string]string{"version": "v2", "source": "ci", "channel": "stable"}))
		})

		It("should remove annotations", func() {
			root := PrepareTempOCI(ImageRepo)
			// source index
			ORAS("manifest", "index", "create", Flags.Layout, LayoutRef(root, "index"),
				"--annotation", "version=v1", string(multi_arch.LinuxAMD64.Digest)).Exec()
			// update index by removing the annotation
			ORAS("manifest", "index", "update", Flags.Layout, LayoutRef(root, "index"),
				"--remove-annotation", "version").Exec()
			// verify
			content := ORAS("manifest", "fetch", Flags.Layout, LayoutRef(root, "index")).Exec().Out.Contents()
			ValidateIndex(content, []ocispec.Descriptor{multi_arch.LinuxAMD64})
			var index ocispec.Index
			Expect(json.Unmarshal(content, &index)).ShouldNot(HaveOccurred())
			Expect(index.Annotations).To(BeEmpty())
		})

		It("should fail to set annotations on a docker manifest list", func() {
			root := PrepareTempOCI(ImageRepo)
			manifestList := `{"schemaVersion":2,"mediaType":"application/vnd.docker.distribution.manifest.list.v2+json","manifests":[]}`
			ORAS("manifest", "push", Flags.Layout, LayoutRef(root, "docker-list"), "-").
				WithInput(strings.NewReader(manifestList)).Exec()
			ORAS("manifest", "index", "update", Flags.Layout, LayoutRef(root, "docker-list"), "--annotation", "version=v1").
				ExpectFailure().MatchErrKeyWords("Error", "does not support annotations").Exec()
		})

		It("should preserve artifactType when not overridden", func() {
			root := PrepareTempOCI(ImageRepo)
			// source index
			ORAS("manifest", "index", "create", Flags.Layout, LayoutRef(root, "index"),
				"--artifact-type", "application/vnd.old", string(multi_arch.LinuxAMD64.Digest)).Exec()
			// update index with artifact type
			ORAS("manifest", "index", "update", Flags.Layout, LayoutRef(root, "index")).Exec()
			// verify
			content := ORAS("manifest", "fetch", Flags.Layout, LayoutRef(root, "index")).Exec().Out.Contents()
			var index ocispec.Index
			Expect(json.Unmarshal(content, &index)).ShouldNot(HaveOccurred())
			Expect(index.ArtifactType).To(Equal("application/vnd.old"))
		})

		It("should reject invalid artifactType", func() {
			root := PrepareTempOCI(ImageRepo)
			// source index
			ORAS("manifest", "index", "create", Flags.Layout, LayoutRef(root, "index"),
				"--artifact-type", "application/vnd.old", string(multi_arch.LinuxAMD64.Digest)).Exec()
			// update index with invalid artifact type
			ORAS("manifest", "index", "update", Flags.Layout, LayoutRef(root, "index"), "--artifact-type", "invalid").
				ExpectFailure().MatchErrKeyWords("invalid media type").Exec()
		})

		It("should output updated index to file", func() {
			root := PrepareTempOCI(ImageRepo)
			filePath := filepath.Join(GinkgoT().TempDir(), "updatedIndex")
			// create an index for testing purpose
			ORAS("manifest", "index", "create", Flags.Layout, LayoutRef(root, "index01")).Exec()
			// add a manifest to the index
			ORAS("manifest", "index", "update", Flags.Layout, LayoutRef(root, "index01"),
				"--add", string(multi_arch.LinuxAMD64.Digest), "--output", filePath).Exec()
			MatchFile(filePath, multi_arch.OutputIndex, DefaultTimeout)
		})

		It("should output updated index to stdout", func() {
			root := PrepareTempOCI(ImageRepo)
			// create an index for testing purpose
			ORAS("manifest", "index", "create", Flags.Layout, LayoutRef(root, "index01")).Exec()
			// add a manifest to the index
			ORAS("manifest", "index", "update", Flags.Layout, LayoutRef(root, "index01"),
				"--add", string(multi_arch.LinuxAMD64.Digest), "--output", "-").MatchContent(multi_arch.OutputIndex).Exec()
		})

		It("should tag the index by --tag flag without any other change", func() {
			root := PrepareTempOCI(ImageRepo)
			indexDigest := ORAS("resolve", Flags.Layout, LayoutRef(root, "multi")).Exec().Out.Contents()
			ORAS("manifest", "index", "update", Flags.Layout, LayoutRef(root, "multi"), "--tag", "tag-only").
				MatchKeyWords("Tagged tag-only").Exec()
			ORAS("resolve", Flags.Layout, LayoutRef(root, "tag-only")).MatchContent(string(indexDigest)).Exec()
		})

		It("should not push if the index is unchanged", func() {
			root := PrepareTempOCI(ImageRepo)
			// an index that is repacked would get another digest
			indented := ORAS("manifest", "fetch", Flags.Layout, LayoutRef(root, "multi"), "--pretty").Exec().Out.Contents()
			ORAS("manifest", "push", Flags.Layout, LayoutRef(root, "indented"), "-").WithInput(bytes.NewReader(indented)).Exec()
			indexDigest := string(ORAS("resolve", Flags.Layout, LayoutRef(root, "indented")).Exec().Out.Contents())
			ORAS("manifest", "index", "update", Flags.Layout, LayoutRef(root, "indented"), "--add", string(multi_arch.LinuxAMD64.Digest)).
				MatchKeyWords("nothing to update", strings.TrimSpace(indexDigest)).Exec()
			ORAS("resolve", Flags.Layout, LayoutRef(root, "indented")).MatchContent(indexDigest).Exec()
		})

		It("should tell user nothing to update if no update flags are used", func() {
			root := PrepareTempOCI(ImageRepo)
			indexRef := LayoutRef(root, "latest")
			ORAS("manifest", "index", "update", Flags.Layout, indexRef).
				MatchKeyWords("nothing to update").Exec()
		})

		It("should fail if empty reference is given", func() {
			root := PrepareTempOCI(ImageRepo)
			indexRef := LayoutRef(root, "")
			ORAS("manifest", "index", "update", Flags.Layout, indexRef,
				"--add", string(multi_arch.LinuxARMV7.Digest)).ExpectFailure().
				MatchErrKeyWords("Error:", "no tag or digest specified").Exec()
		})

		It("should fail if a non-index reference is given as the index to update", func() {
			root := PrepareTempOCI(ImageRepo)
			indexRef := LayoutRef(root, "linux-amd64")
			ORAS("manifest", "index", "update", Flags.Layout, indexRef,
				"--add", string(multi_arch.LinuxARMV7.Digest)).ExpectFailure().
				MatchErrKeyWords("Error", "is not an index").Exec()
		})

		It("should fail if a non-manifest reference is given as the manifest to add", func() {
			root := PrepareTempOCI(ImageRepo)
			indexRef := LayoutRef(root, "latest")
			// create an index for testing purpose
			ORAS("manifest", "index", "create", Flags.Layout, indexRef,
				string(multi_arch.LinuxAMD64.Digest), string(multi_arch.LinuxARM64.Digest)).Exec()
			// add a manifest to the index
			ORAS("manifest", "index", "update", Flags.Layout, indexRef,
				"--add", "sha256:02c15a8d1735c65bb8ca86c716615d3c0d8beb87dc68ed88bb49192f90b184e2").ExpectFailure().
				MatchErrKeyWords("Error", "is not a manifest").Exec()
		})

		It("should fail if a wrong reference is given as the index to merge", func() {
			root := PrepareTempOCI(ImageRepo)
			indexRef := LayoutRef(root, "latest")
			// create an index for testing purpose
			ORAS("manifest", "index", "create", Flags.Layout, indexRef,
				string(multi_arch.LinuxAMD64.Digest), string(multi_arch.LinuxARM64.Digest)).Exec()
			// add a manifest to the index
			ORAS("manifest", "index", "update", Flags.Layout, indexRef,
				"--merge", "linux-amd64").ExpectFailure().
				MatchErrKeyWords("Error", "is not an index").Exec()
		})
	})
})
