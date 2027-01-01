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
	"fmt"
	"path/filepath"
	"regexp"
	"strings"

	. "github.com/onsi/ginkgo/v2"
	"github.com/onsi/gomega"
	"github.com/onsi/gomega/gbytes"
	"oras.land/oras/test/e2e/internal/testdata/feature"
	"oras.land/oras/test/e2e/internal/testdata/foobar"
	"oras.land/oras/test/e2e/internal/testdata/multi_arch"
	. "oras.land/oras/test/e2e/internal/utils"
)

var _ = Describe("ORAS beginners:", func() {
	When("running repo command", func() {
		It("should fail when no manifest reference provided", func() {
			ORAS("tag").ExpectFailure().MatchErrKeyWords("Error:").Exec()
		})

		It("should fail when provided manifest reference is not found", func() {
			ORAS("tag", RegistryRef(ZOTHost, ImageRepo, InvalidTag), "tagged").ExpectFailure().MatchErrKeyWords(RegistryErrorPrefix).Exec()
		})

		It("should fail when the given reference is invalid", func() {
			ORAS("tag", fmt.Sprintf("%s/%s:%s", ZOTHost, InvalidRepo, "test"), "latest").ExpectFailure().MatchErrKeyWords("Error:", "unable to add tag", "invalid reference").Exec()
		})

		It("should fail and show detailed error description if no argument provided", func() {
			err := ORAS("tag").ExpectFailure().Exec().Err
			gomega.Expect(err).Should(gbytes.Say("Error"))
			gomega.Expect(err).Should(gbytes.Say("\nUsage: oras tag"))
			gomega.Expect(err).Should(gbytes.Say("\n"))
			gomega.Expect(err).Should(gbytes.Say(`Run "oras tag -h"`))
		})

		It("should fail with suggestion if calling with `tag list`", func() {
			ORAS("tag", "list").ExpectFailure().MatchErrKeyWords("Error:", `there is no "list" sub-command for "oras tag" command`, "repository", "oras repo tags").Exec()
			ORAS("tag", "list", Flags.Layout).ExpectFailure().MatchErrKeyWords("Error:", `there is no "list" sub-command for "oras tag" command`, "OCI Image Layout", "oras repo tags").Exec()
		})

		It("should fail if given an invalid value for concurrency", func() {
			for _, val := range []string{"0", "-1"} {
				ORAS("tag", RegistryRef(ZOTHost, ImageRepo, foobar.Tag), "tagged", "--concurrency", val).
					ExpectFailure().
					MatchErrKeyWords("Error:", "concurrency value should be at least 1").
					Exec()
			}
		})
	})
})

func tagAndValidate(reg string, repo string, tagOrDigest string, digestText string, tags ...string) {
	out := ORAS(append([]string{"tag", RegistryRef(reg, repo, tagOrDigest)}, tags...)...).MatchKeyWords(tags...).Exec().Out
	hint := regexp.QuoteMeta(fmt.Sprintf("Tagging [registry] %s", RegistryRef(reg, repo, digestText)))
	gomega.Expect(out).To(gbytes.Say(hint))
	gomega.Expect(out).NotTo(gbytes.Say(hint)) // should only say hint once
	ORAS("repo", "tags", RegistryRef(reg, repo, "")).MatchKeyWords(tags...).Exec()
}

var _ = Describe("1.1 registry users:", func() {
	When("running `tag`", func() {
		It("should show deprecation message when running with --verbose flag", func() {
			ORAS("tag", RegistryRef(ZOTHost, ImageRepo, multi_arch.Tag), "latest", "--verbose").MatchErrKeyWords(feature.DeprecationMessageVerboseFlag).Exec()
		})
		It("should add a tag to an existent manifest when providing tag reference", func() {
			tagAndValidate(ZOTHost, ImageRepo, multi_arch.Tag, multi_arch.Digest, "tag-via-tag")
		})
		It("should add a tag to an existent manifest when providing digest reference", func() {
			tagAndValidate(ZOTHost, ImageRepo, multi_arch.Digest, multi_arch.Digest, "tag-via-digest")
		})
		It("should add multiple tags to an existent manifest when providing digest reference", func() {
			tagAndValidate(ZOTHost, ImageRepo, multi_arch.Digest, multi_arch.Digest, "tag1-via-digest", "tag2-via-digest", "tag3-via-digest")
		})
		It("should add multiple tags to an existent manifest when providing tag reference", func() {
			tagAndValidate(ZOTHost, ImageRepo, multi_arch.Tag, multi_arch.Digest, "tag1-via-tag", "tag1-via-tag", "tag1-via-tag")
		})
		It("should tag a referrer without tag schema", func() {
			// parepare:
			repo := fmt.Sprintf("command/tag/%d/referrers", GinkgoRandomSeed())
			ORAS("cp", "--include-referrers", RegistryRef(ZOTHost, ArtifactRepo, foobar.Tag), "--to-distribution-spec", "v1.1-referrers-api", RegistryRef(ZOTHost, repo, foobar.Tag)).Exec()
			// test
			referrerDigest := foobar.SBOMImageReferrer.Digest.String()
			tagAndValidate(ZOTHost, repo, referrerDigest, referrerDigest, "tagged-referrer")
			// ensure no referrer index is created
			ref := RegistryRef(ZOTHost, repo, strings.Replace(foobar.Digest, ":", "-", 1))
			ORAS("manifest", "fetch", ref).
				MatchErrKeyWords(fmt.Sprintf("%s: not found", ref)).
				ExpectFailure().
				Exec()
		})
	})
})

var _ = Describe("1.0 registry users:", func() {
	When("running `tag`", func() {
		It("should tag a referrer without tag schema", func() {
			// prepare: copy to the fallback registry
			repo := fmt.Sprintf("command/tag/%d/referrers", GinkgoRandomSeed())
			ORAS("cp", "--include-referrers", RegistryRef(FallbackHost, ArtifactRepo, foobar.Tag), "--to-distribution-spec", "v1.1-referrers-api", RegistryRef(FallbackHost, repo, foobar.Tag)).Exec()
			// test
			referrerDigest := foobar.SBOMImageReferrer.Digest.String()
			tagAndValidate(FallbackHost, repo, referrerDigest, referrerDigest, "tagged-referrer")
			// ensure no referrer index is created
			indexReferrerTag := RegistryRef(FallbackHost, repo, strings.Replace(foobar.Digest, ":", "-", 1))
			ORAS("manifest", "fetch", indexReferrerTag).
				MatchErrKeyWords(fmt.Sprintf("%s: not found", indexReferrerTag)).
				ExpectFailure().
				Exec()
		})
	})
})

var _ = Describe("OCI image layout users:", func() {
	var tagAndValidate = func(root string, tagOrDigest string, digest string, tags ...string) {
		out := ORAS(append([]string{"tag", LayoutRef(root, tagOrDigest), Flags.Layout}, tags...)...).MatchKeyWords(tags...).Exec().Out
		hint := regexp.QuoteMeta(fmt.Sprintf("Tagging [oci-layout] %s", LayoutRef(root, digest)))
		gomega.Expect(out).To(gbytes.Say(hint))
		gomega.Expect(out).NotTo(gbytes.Say(hint)) // should only say hint once
		ORAS("repo", "tags", Flags.Layout, LayoutRef(root, "")).MatchKeyWords(tags...).Exec()
	}
	When("running `tag`", func() {
		It("should add a tag to an existent manifest when providing tag reference", func() {
			tagAndValidate(PrepareTempOCI(ImageRepo), multi_arch.Tag, multi_arch.Digest, "tag-via-tag")
		})
		It("should add a tag to an existent manifest when providing digest reference", func() {
			tagAndValidate(PrepareTempOCI(ImageRepo), multi_arch.Digest, multi_arch.Digest, "tag-via-digest")
		})
		It("should add multiple tags to an existent manifest when providing digest reference", func() {
			tagAndValidate(PrepareTempOCI(ImageRepo), multi_arch.Digest, multi_arch.Digest, "tag1-via-digest", "tag2-via-digest", "tag3-via-digest")
		})
		It("should add multiple tags to an existent manifest when providing tag reference", func() {
			tagAndValidate(PrepareTempOCI(ImageRepo), multi_arch.Tag, multi_arch.Digest, "tag1-via-tag", "tag1-via-tag", "tag1-via-tag")
		})
		It("should add a tag to an existent manifest when providing tag reference", func() {
			tagAndValidate(PrepareTempOCI(ImageRepo), multi_arch.Tag, multi_arch.Digest, "tag-via-tag")
		})
		It("should add a tag to an existent manifest when providing digest reference", func() {
			tagAndValidate(PrepareTempOCI(ImageRepo), multi_arch.Digest, multi_arch.Digest, "tag-via-digest")
		})
		It("should add multiple tags to an existent manifest when providing digest reference", func() {
			tagAndValidate(PrepareTempOCI(ImageRepo), multi_arch.Digest, multi_arch.Digest, "tag1-via-digest", "tag2-via-digest", "tag3-via-digest")
		})
		It("should add multiple tags to an existent manifest when providing tag reference", func() {
			tagAndValidate(PrepareTempOCI(ImageRepo), multi_arch.Tag, multi_arch.Digest, "tag1-via-tag", "tag1-via-tag", "tag1-via-tag")
		})
		It("should be able to retag a manifest at the current directory", func() {
			root := PrepareTempOCI(ImageRepo)
			dir := filepath.Dir(root)
			ref := filepath.Base(root)
			ORAS("tag", LayoutRef(ref, multi_arch.Tag), Flags.Layout, "latest").WithWorkDir(dir).MatchKeyWords("Tagging [oci-layout]", "Tagged latest").Exec()
			ORAS("tag", LayoutRef(ref, multi_arch.Tag), Flags.Layout, "tag2").WithWorkDir(dir).MatchKeyWords("Tagging [oci-layout]", "Tagged tag2").Exec()
			ORAS("repo", "tags", Flags.Layout, LayoutRef(ref, multi_arch.Tag)).WithWorkDir(dir).MatchKeyWords(multi_arch.Tag, "latest", "tag2").Exec()
		})
	})
})

var _ = Describe("Tag deletion:", func() {
	const deletedTag, keptTag = "deleted", "kept"
	// prepare copies an image to a new repository and gives it both tags.
	prepare := func(host, name string) string {
		repo := fmt.Sprintf("command/tag/%d/delete/%s", GinkgoRandomSeed(), name)
		ORAS("cp", RegistryRef(ZOTHost, ImageRepo, foobar.Tag), RegistryRef(host, repo, deletedTag)+","+keptTag).Exec()
		return repo
	}
	expectOnlyKept := func(host, repo string) {
		ORAS("repo", "tags", RegistryRef(host, repo, "")).MatchContent(keptTag + "\n").Exec()
	}

	When("running `tag --delete`", func() {
		It("should delete only the given tag", func() {
			for _, host := range []string{ZOTHost, Host} {
				repo := prepare(host, "only")
				ref := RegistryRef(host, repo, deletedTag)
				ORAS("tag", "--delete", ref, "--force").MatchKeyWords("Deleted tag [registry] "+ref, "Digest: "+foobar.Digest).Exec()
				expectOnlyKept(host, repo)
				ORAS("resolve", RegistryRef(host, repo, keptTag)).MatchKeyWords(foobar.Digest).Exec()
			}
		})

		It("should ask for confirmation", func() {
			repo := prepare(ZOTHost, "confirm")
			ref := RegistryRef(ZOTHost, repo, deletedTag)
			ORAS("tag", "--delete", ref).WithInput(strings.NewReader("n")).MatchKeyWords("Operation cancelled.").Exec()
			ORAS("repo", "tags", RegistryRef(ZOTHost, repo, "")).MatchKeyWords(deletedTag, keptTag).Exec()
			ORAS("tag", "--delete", ref).WithInput(strings.NewReader("y")).MatchKeyWords("Deleted tag").Exec()
			expectOnlyKept(ZOTHost, repo)
		})

		It("should report a missing tag", func() {
			ref := RegistryRef(ZOTHost, ImageRepo, InvalidTag)
			ORAS("tag", "--delete", ref).ExpectFailure().MatchErrKeyWords("the specified tag does not exist").Exec()
			ORAS("tag", "--delete", ref, "--force").MatchKeyWords("Missing " + ref).Exec()
		})

		It("should explain when the registry does not support deleting tags", func() {
			repo := prepare(FallbackHost, "unsupported")
			ORAS("tag", "--delete", RegistryRef(FallbackHost, repo, deletedTag), "--force").ExpectFailure().
				MatchErrKeyWords(RegistryErrorPrefix, "may not support deleting tags").Exec()
			ORAS("repo", "tags", RegistryRef(FallbackHost, repo, "")).MatchKeyWords(deletedTag, keptTag).Exec()
		})

		It("should fail for a digest", func() {
			ORAS("tag", "--delete", RegistryRef(ZOTHost, ImageRepo, foobar.Digest), "--force").ExpectFailure().
				MatchErrKeyWords("a digest is not a tag", "oras manifest delete").Exec()
		})

		It("should delete a tag from an OCI image layout", func() {
			root := PrepareTempOCI(ImageRepo)
			ORAS("tag", Flags.Layout, LayoutRef(root, foobar.Tag), deletedTag).Exec()
			ORAS("tag", "--delete", "--force", Flags.Layout, LayoutRef(root, deletedTag)).MatchKeyWords("Deleted tag [oci-layout]").Exec()
			ORAS("resolve", Flags.Layout, LayoutRef(root, deletedTag)).ExpectFailure().Exec()
			ORAS("resolve", Flags.Layout, LayoutRef(root, foobar.Tag)).MatchKeyWords(foobar.Digest).Exec()
		})
	})
})
