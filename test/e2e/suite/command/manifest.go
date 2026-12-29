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
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	. "github.com/onsi/ginkgo/v2"
	"github.com/onsi/gomega"
	. "github.com/onsi/gomega"
	"github.com/onsi/gomega/gbytes"
	ocispec "github.com/opencontainers/image-spec/specs-go/v1"
	"oras.land/oras/test/e2e/internal/testdata/feature"
	"oras.land/oras/test/e2e/internal/testdata/foobar"
	"oras.land/oras/test/e2e/internal/testdata/multi_arch"
	. "oras.land/oras/test/e2e/internal/utils"
	"oras.land/oras/test/e2e/internal/utils/match"
)

func prepare(src string, dst string) {
	ORAS("cp", src, dst).WithDescription("prepare test env").Exec()
}

// annotatedLinuxAMD64Manifest returns multi_arch.LinuxAMD64Manifest with the
// annotations, given as a JSON object.
func annotatedLinuxAMD64Manifest(annotations string) string {
	return strings.TrimSuffix(multi_arch.LinuxAMD64Manifest, "}") + `,"annotations":` + annotations + "}"
}

func validateTag(repoRef string, tag string, gone bool) {
	session := ORAS("repo", "tags", repoRef).Exec()
	quoted := regexp.QuoteMeta(tag + "\n")
	if gone {
		Expect(session.Out).NotTo(gbytes.Say(quoted))
	} else {
		Expect(session.Out).To(gbytes.Say(quoted))
	}
}

var _ = Describe("ORAS beginners:", func() {
	repoFmt := fmt.Sprintf("command/manifest/%%s/%d/%%s", GinkgoRandomSeed())
	When("running manifest command", func() {
		When("running `manifest push`", func() {
			It("should show help doc with feature flags", func() {
				out := ORAS("manifest", "push", "--help").MatchKeyWords(ExampleDesc).Exec().Out
				gomega.Expect(out).Should(gbytes.Say("--distribution-spec string\\s+%s", regexp.QuoteMeta(feature.Preview.Mark)))
			})

			It("should have flag for prettifying JSON output", func() {
				ORAS("manifest", "push", "--help").
					MatchKeyWords("--pretty", "prettify JSON").
					Exec()
			})

			It("should not show --verbose in help doc", func() {
				out := ORAS("push", "--help").MatchKeyWords(ExampleDesc).Exec().Out
				gomega.Expect(out).ShouldNot(gbytes.Say("--verbose"))
			})

			It("should show deprecation message and print unnamed status output for --verbose", func() {
				manifest := `{"schemaVersion":2,"mediaType":"application/vnd.oci.image.manifest.v1+json","config":{"mediaType":"application/vnd.oci.image.config.v1+json","digest":"sha256:fe9dbc99451d0517d65e048c309f0b5afb2cc513b7a3d456b6cc29fe641386c5","size":53},"layers":[]}`
				manifestDigest := "sha256:bc1a59d49fc7c7b0a31f22ca0c743ecdabdb736777e3d9672fa9d97b4fe323f4"

				tag := "test-verbose"
				ORAS("manifest", "push", RegistryRef(ZOTHost, ImageRepo, tag), "-", "--verbose").
					WithInput(strings.NewReader(manifest)).
					MatchErrKeyWords(feature.DeprecationMessageVerboseFlag).
					MatchKeyWords("Pushed", RegistryRef(ZOTHost, ImageRepo, tag), "Digest:", manifestDigest).
					MatchStatus([]match.StateKey{{Digest: "bc1a59d49fc7", Name: "application/vnd.oci.image.manifest.v1+json"}}, true, 1).
					Exec()
			})

			It("should show deprecation message and should NOT print unnamed status output for --verbose=false", func() {
				manifest := `{"schemaVersion":2,"mediaType":"application/vnd.oci.image.manifest.v1+json","config":{"mediaType":"application/vnd.oci.image.config.v1+json","digest":"sha256:fe9dbc99451d0517d65e048c309f0b5afb2cc513b7a3d456b6cc29fe641386c5","size":53},"layers":[]}`
				manifestDigest := "sha256:bc1a59d49fc7c7b0a31f22ca0c743ecdabdb736777e3d9672fa9d97b4fe323f4"

				tag := "test-verbose-false"
				out := ORAS("manifest", "push", RegistryRef(ZOTHost, ImageRepo, tag), "-", "--verbose=false").
					WithInput(strings.NewReader(manifest)).
					MatchErrKeyWords(feature.DeprecationMessageVerboseFlag).
					MatchKeyWords("Pushed", RegistryRef(ZOTHost, ImageRepo, tag), "Digest:", manifestDigest).
					Exec().Out
				// should not print status output for unnamed blobs
				gomega.Expect(out).ShouldNot(gbytes.Say("application/vnd.oci.image.manifest.v1+json"))
			})

			It("should fail and show detailed error description if no argument provided", func() {
				err := ORAS("manifest", "push").ExpectFailure().Exec().Err
				gomega.Expect(err).Should(gbytes.Say("Error"))
				gomega.Expect(err).Should(gbytes.Say("\nUsage: oras manifest push"))
				gomega.Expect(err).Should(gbytes.Say("\n"))
				gomega.Expect(err).Should(gbytes.Say(`Run "oras manifest push -h"`))
			})

			It("should fail pushing with a manifest from stdin with password read from stdin", func() {
				tag := "from-stdin"
				ORAS("manifest", "push", RegistryRef(ZOTHost, ImageRepo, tag), "-", "--password-stdin", "--media-type", "application/vnd.oci.image.manifest.v1+json").
					ExpectFailure().
					MatchErrKeyWords("`-`", "`--password-stdin`", " cannot be both used").Exec()
			})

			It("should fail pushing with a manifest from stdin with identity token read from stdin", func() {
				tag := "from-stdin"
				ORAS("manifest", "push", RegistryRef(ZOTHost, ImageRepo, tag), "-", "--identity-token-stdin", "--media-type", "application/vnd.oci.image.manifest.v1+json").
					ExpectFailure().
					MatchErrKeyWords("`-`", "`--identity-token-stdin`", " cannot be both used").Exec()
			})

			It("should fail if given an invalid value for concurrency", func() {
				for _, val := range []string{"0", "-1"} {
					ORAS("manifest", "push", RegistryRef(ZOTHost, ImageRepo, "invalid-concurrency"), "manifest.json", "--concurrency", val).
						ExpectFailure().
						MatchErrKeyWords("Error:", "concurrency value should be at least 1").
						Exec()
				}
			})
		})

		When("running `manifest fetch`", func() {
			It("should call sub-commands with alias get", func() {
				ORAS("manifest", "get", "--help").
					MatchKeyWords(ExampleDesc, "Aliases:", "fetch, get, show").Exec()
			})

			It("should call sub-commands with alias show", func() {
				ORAS("manifest", "show", "--help").
					MatchKeyWords(ExampleDesc, "Aliases:", "fetch, get, show").Exec()
			})

			It("should show text as default format type in help doc", func() {
				MatchDefaultFlagValue("format", "text", "manifest", "fetch")
			})

			It("should show deprecation message when running with --verbose flag", func() {
				ORAS("manifest", "fetch", RegistryRef(ZOTHost, ImageRepo, foobar.Tag), "--verbose").MatchErrKeyWords(feature.DeprecationMessageVerboseFlag).Exec()
			})

			It("should fail and show detailed error description if no argument provided", func() {
				err := ORAS("manifest", "fetch").ExpectFailure().Exec().Err
				gomega.Expect(err).Should(gbytes.Say("Error"))
				gomega.Expect(err).Should(gbytes.Say("\nUsage: oras manifest fetch"))
				gomega.Expect(err).Should(gbytes.Say("\n"))
				gomega.Expect(err).Should(gbytes.Say(`Run "oras manifest fetch -h"`))
			})

			It("should fail with suggestion if no tag or digest is provided", func() {
				ORAS("manifest", "fetch", RegistryRef(ZOTHost, ImageRepo, "")).ExpectFailure().MatchErrKeyWords("Error:", "no tag or digest specified", "oras manifest fetch [flags] <name>{:<tag>|@<digest>}", "Please specify a reference").Exec()
			})

			It("should fail if stdout is used inpropriately", func() {
				ORAS("manifest", "fetch", RegistryRef(ZOTHost, ImageRepo, foobar.Tag), "--output", "-", "--format", "json").
					ExpectFailure().Exec()
				ORAS("manifest", "fetch", RegistryRef(ZOTHost, ImageRepo, foobar.Tag), "--descriptor", "--format", "json").
					ExpectFailure().Exec()
				ORAS("manifest", "fetch", RegistryRef(ZOTHost, ImageRepo, foobar.Tag), "--output", "-", "--descriptor").
					ExpectFailure().Exec()
				ORAS("manifest", "fetch", RegistryRef(ZOTHost, ImageRepo, foobar.Tag), "--format", "json", "--pretty").
					ExpectFailure().Exec()
			})
		})

		When("running `manifest delete`", func() {
			It("should show help doc with feature flags", func() {
				out := ORAS("manifest", "delete", "--help").MatchKeyWords(ExampleDesc).Exec().Out
				gomega.Expect(out).Should(gbytes.Say("--distribution-spec string\\s+%s", regexp.QuoteMeta(feature.Preview.Mark)))
			})

			It("should fail and show detailed error description if no argument provided", func() {
				err := ORAS("manifest", "delete").ExpectFailure().Exec().Err
				gomega.Expect(err).Should(gbytes.Say("Error"))
				gomega.Expect(err).Should(gbytes.Say("\nUsage: oras manifest delete"))
				gomega.Expect(err).Should(gbytes.Say("\n"))
				gomega.Expect(err).Should(gbytes.Say(`Run "oras manifest delete -h"`))
			})

			tempTag := "to-delete"
			It("should cancel deletion without confirmation", func() {
				dstRepo := fmt.Sprintf(repoFmt, "delete", "no-confirm")
				prepare(RegistryRef(ZOTHost, ImageRepo, foobar.Tag), RegistryRef(ZOTHost, dstRepo, tempTag))
				ORAS("manifest", "delete", RegistryRef(ZOTHost, dstRepo, tempTag)).
					MatchKeyWords("Operation cancelled.", "Are you sure you want to delete the manifest ", " and all tags associated with it?").Exec()
				validateTag(RegistryRef(ZOTHost, dstRepo, ""), tempTag, false)
			})

			It("should fail if descriptor flag is provided without confirmation flag", func() {
				dstRepo := fmt.Sprintf(repoFmt, "delete", "descriptor-without-confirm")
				prepare(RegistryRef(ZOTHost, ImageRepo, foobar.Tag), RegistryRef(ZOTHost, dstRepo, tempTag))
				ORAS("manifest", "delete", RegistryRef(ZOTHost, dstRepo, tempTag), "--descriptor").ExpectFailure().Exec()
			})

			It("should fail to delete a non-existent manifest via digest without force flag set", func() {
				toDeleteRef := RegistryRef(ZOTHost, ImageRepo, invalidDigest)
				ORAS("manifest", "delete", toDeleteRef).
					ExpectFailure().
					MatchErrKeyWords(toDeleteRef, "the specified manifest does not exist").
					Exec()
			})

			It("should fail to delete a non-existent manifest and output descriptor via digest, with force flag set", func() {
				toDeleteRef := RegistryRef(ZOTHost, ImageRepo, invalidDigest)
				ORAS("manifest", "delete", toDeleteRef, "--force", "--descriptor").
					ExpectFailure().
					MatchErrKeyWords(toDeleteRef, "the specified manifest does not exist").
					Exec()
			})

			It("should fail to delete a non-existent manifest and output descriptor via tag, without force flag set", func() {
				toDeleteRef := RegistryRef(ZOTHost, ImageRepo, "this.tag.should-not.be-existed")
				ORAS("manifest", "delete", toDeleteRef, "--force", "--descriptor").
					ExpectFailure().
					MatchErrKeyWords(toDeleteRef, "the specified manifest does not exist").
					Exec()
			})

			It("should fail if no manifest reference provided", func() {
				dstRepo := fmt.Sprintf(repoFmt, "delete", "no-reference")
				prepare(RegistryRef(ZOTHost, ImageRepo, foobar.Tag), RegistryRef(ZOTHost, dstRepo, tempTag))
				ORAS("manifest", "delete").ExpectFailure().Exec()
			})

			It("should fail if no digest provided", func() {
				dstRepo := fmt.Sprintf(repoFmt, "delete", "no-reference")
				prepare(RegistryRef(ZOTHost, ImageRepo, foobar.Tag), RegistryRef(ZOTHost, dstRepo, ""))
				ORAS("manifest", "delete", RegistryRef(ZOTHost, dstRepo, "")).ExpectFailure().MatchErrKeyWords("Error:", "no tag or digest specified", "oras manifest delete [flags] <name>{:<tag>|@<digest>}", "Please specify a reference").Exec()

			})
		})

		When("running `manifest update`", func() {
			It("should show the side effects in the help doc", func() {
				ORAS("manifest", "update", "--help").
					MatchKeyWords("Signatures", "Other tags", "subject", "oras attach", "--annotation", "--remove-annotation", "--tag", "--output").Exec()
			})

			It("should fail and show detailed error description if no argument provided", func() {
				err := ORAS("manifest", "update").ExpectFailure().Exec().Err
				gomega.Expect(err).Should(gbytes.Say("Error"))
				gomega.Expect(err).Should(gbytes.Say("\nUsage: oras manifest update"))
				gomega.Expect(err).Should(gbytes.Say("\n"))
				gomega.Expect(err).Should(gbytes.Say(`Run "oras manifest update -h"`))
			})

			It("should fail if no tag or digest is provided", func() {
				ORAS("manifest", "update", RegistryRef(ZOTHost, ImageRepo, ""), "--annotation", "version=v1").
					ExpectFailure().MatchErrKeyWords("Error:", "no tag or digest specified", "oras manifest update").Exec()
			})

			It("should fail if an annotation is both set and removed", func() {
				ORAS("manifest", "update", RegistryRef(ZOTHost, ImageRepo, foobar.Tag), "--annotation", "version=", "--remove-annotation", "version").
					ExpectFailure().MatchErrKeyWords("Error:", `annotation "version" cannot be both set and removed`).Exec()
			})

			It("should fail if --tag and --output are used together", func() {
				ORAS("manifest", "update", RegistryRef(ZOTHost, ImageRepo, foobar.Tag), "--annotation", "version=v1", "--tag", "v1", "--output", "-").
					ExpectFailure().MatchErrKeyWords("Error:", "--tag, --output cannot be used at the same time").Exec()
			})

			It("should tell user nothing to update if no update flags are used", func() {
				ORAS("manifest", "update", RegistryRef(ZOTHost, ImageRepo, foobar.Tag)).
					MatchKeyWords("nothing to update").Exec()
			})
		})

		When("running `manifest fetch-config`", func() {
			It("should show preview hint in the doc", func() {
				ORAS("manifest", "fetch-config", "--help").
					MatchKeyWords(ExampleDesc, "\nUsage:").Exec()
			})

			It("should fail and show detailed error description if no argument provided", func() {
				err := ORAS("manifest", "fetch-config").ExpectFailure().Exec().Err
				gomega.Expect(err).Should(gbytes.Say("Error"))
				gomega.Expect(err).Should(gbytes.Say("\nUsage: oras manifest fetch-config"))
				gomega.Expect(err).Should(gbytes.Say("\n"))
				gomega.Expect(err).Should(gbytes.Say(`Run "oras manifest fetch-config -h"`))
			})

			It("should fail if provided reference does not exist", func() {
				ORAS("manifest", "fetch-config", RegistryRef(ZOTHost, ImageRepo, "this-tag-should-not-exist")).ExpectFailure().Exec()
			})
			It("should fail fetching a config of non-image manifest type", func() {
				ORAS("manifest", "fetch-config", RegistryRef(ZOTHost, ImageRepo, multi_arch.Tag)).ExpectFailure().Exec()
			})
		})
	})
})

var _ = Describe("1.1 registry users:", func() {
	repoFmt := fmt.Sprintf("command/manifest/%%s/%d/%%s", GinkgoRandomSeed())
	When("running `manifest fetch`", func() {
		It("should fetch manifest list with digest", func() {
			ORAS("manifest", "fetch", RegistryRef(ZOTHost, ImageRepo, multi_arch.Digest)).
				MatchContent(multi_arch.Manifest).Exec()
		})

		It("should fetch manifest list with tag", func() {
			ORAS("manifest", "fetch", RegistryRef(ZOTHost, ImageRepo, multi_arch.Tag)).
				MatchContent(multi_arch.Manifest).Exec()
		})

		It("should fetch manifest list to stdout", func() {
			ORAS("manifest", "fetch", RegistryRef(ZOTHost, ImageRepo, multi_arch.Tag), "--output", "-").
				MatchContent(multi_arch.Manifest).Exec()
		})

		It("should fetch manifest to file and output descriptor to stdout", func() {
			fetchPath := filepath.Join(GinkgoT().TempDir(), "fetchedImage")
			ORAS("manifest", "fetch", RegistryRef(ZOTHost, ImageRepo, multi_arch.Tag), "--output", fetchPath, "--descriptor").
				MatchContent(multi_arch.Descriptor).Exec()
			MatchFile(fetchPath, multi_arch.Manifest, DefaultTimeout)
		})

		It("should ignore --pretty when fetching manifest to a file", func() {
			fetchPath := filepath.Join(GinkgoT().TempDir(), "fetchedImage")
			ORAS("manifest", "fetch", RegistryRef(ZOTHost, ImageRepo, multi_arch.Tag), "--output", fetchPath, "--pretty").
				Exec()
			MatchFile(fetchPath, multi_arch.Manifest, DefaultTimeout)
		})

		It("should fetch manifest to file and output json", func() {
			fetchPath := filepath.Join(GinkgoT().TempDir(), "fetchedImage")
			digest := multi_arch.LinuxAMD64.Digest.String()
			ref := RegistryRef(ZOTHost, ImageRepo, digest)
			// test
			out := ORAS("manifest", "fetch", ref, "--output", fetchPath, "--format", "json").Exec().Out.Contents()
			// validate
			var content = struct{ Content any }{}
			Expect(json.Unmarshal(out, &content)).ShouldNot(HaveOccurred())
			MatchFile(fetchPath, multi_arch.LinuxAMD64Manifest, DefaultTimeout)
		})

		It("should fetch manifest and output json", func() {
			ref := RegistryRef(ZOTHost, ImageRepo, multi_arch.LinuxAMD64.Digest.String())
			// test
			out := ORAS("manifest", "fetch", ref, "--format", "json").Exec().Out.Contents()
			// validate
			var content = struct{ Content any }{}
			Expect(json.Unmarshal(out, &content)).ShouldNot(HaveOccurred())
		})

		It("should fetch manifest via tag with platform selection", func() {
			ORAS("manifest", "fetch", RegistryRef(ZOTHost, ImageRepo, multi_arch.Tag), "--platform", "linux/amd64").
				MatchContent(multi_arch.LinuxAMD64Manifest).Exec()
		})

		It("should fetch manifest via digest with platform selection", func() {
			ORAS("manifest", "fetch", RegistryRef(ZOTHost, ImageRepo, multi_arch.Digest), "--platform", "linux/amd64").
				MatchContent(multi_arch.LinuxAMD64Manifest).Exec()
		})

		It("should fetch manifest with platform validation", func() {
			ORAS("manifest", "fetch", RegistryRef(ZOTHost, ImageRepo, multi_arch.LinuxAMD64.Digest.String()), "--platform", "linux/amd64").
				MatchContent(multi_arch.LinuxAMD64Manifest).Exec()
		})

		It("should fetch manifest with platform validation and output content", func() {
			out := ORAS("manifest", "fetch", RegistryRef(ZOTHost, ImageRepo, multi_arch.Tag), "--platform", "linux/amd64", "--format", "go-template={{toJson .content}}").
				Exec().Out.Contents()
			Expect(out).To(MatchJSON(multi_arch.LinuxAMD64Manifest))
		})

		It("should fetch manifest and format output", func() {
			ORAS("manifest", "fetch", RegistryRef(ZOTHost, ImageRepo, multi_arch.LinuxAMD64.Digest.String()), "--format", "go-template={{(first .content.layers).digest}}").
				MatchContent(multi_arch.LayerDigest).
				Exec()
		})

		It("should fetch descriptor via digest", func() {
			ORAS("manifest", "fetch", RegistryRef(ZOTHost, ImageRepo, multi_arch.Digest), "--descriptor").
				MatchContent(multi_arch.Descriptor).Exec()
		})

		It("should fetch descriptor via digest with platform selection", func() {
			ORAS("manifest", "fetch", RegistryRef(ZOTHost, ImageRepo, multi_arch.Digest), "--platform", "linux/amd64", "--descriptor").
				MatchContent(multi_arch.LinuxAMD64IndexDesc).Exec()
		})

		It("should fetch descriptor via digest with platform validation", func() {
			ORAS("manifest", "fetch", RegistryRef(ZOTHost, ImageRepo, multi_arch.LinuxAMD64.Digest.String()), "--platform", "linux/amd64", "--descriptor").
				MatchContent(multi_arch.LinuxAMD64DescStr).Exec()
		})

		It("should fetch descriptor via tag", func() {
			ORAS("manifest", "fetch", RegistryRef(ZOTHost, ImageRepo, multi_arch.Tag), "--descriptor").
				MatchContent(multi_arch.Descriptor).Exec()
		})

		It("should fetch descriptor via tag with platform selection", func() {
			ORAS("manifest", "fetch", RegistryRef(ZOTHost, ImageRepo, multi_arch.Tag), "--platform", "linux/amd64", "--descriptor").
				MatchContent(multi_arch.LinuxAMD64IndexDesc).Exec()
		})

		It("should fetch index content with media type assertion", func() {
			ORAS("manifest", "fetch", RegistryRef(ZOTHost, ImageRepo, multi_arch.Digest), "--media-type", "application/vnd.oci.image.index.v1+json").
				MatchContent(multi_arch.Manifest).Exec()
		})

		It("should fetch index descriptor with media type assertion", func() {
			ORAS("manifest", "fetch", RegistryRef(ZOTHost, ImageRepo, multi_arch.Digest), "--media-type", "application/vnd.oci.image.index.v1+json", "--descriptor").
				MatchContent(multi_arch.Descriptor).Exec()
		})

		It("should fetch image content with media type assertion and platform selection", func() {
			ORAS("manifest", "fetch", RegistryRef(ZOTHost, ImageRepo, multi_arch.Tag), "--platform", "linux/amd64", "--media-type", "application/vnd.oci.image.index.v1+json,application/vnd.oci.image.manifest.v1+json").
				MatchContent(multi_arch.LinuxAMD64Manifest).Exec()
			ORAS("manifest", "fetch", RegistryRef(ZOTHost, ImageRepo, multi_arch.Digest), "--platform", "linux/amd64", "--media-type", "application/vnd.oci.image.index.v1+json,application/vnd.oci.image.manifest.v1+json", "--descriptor").
				MatchContent(multi_arch.LinuxAMD64IndexDesc).Exec()
		})

		It("should fetch image descriptor with media type assertion and platform selection", func() {
			ORAS("manifest", "fetch", RegistryRef(ZOTHost, ImageRepo, multi_arch.Tag), "--platform", "linux/amd64", "--media-type", "application/vnd.oci.image.index.v1+json,application/vnd.oci.image.manifest.v1+json", "--descriptor").
				MatchContent(multi_arch.LinuxAMD64IndexDesc).Exec()
			ORAS("manifest", "fetch", RegistryRef(ZOTHost, ImageRepo, multi_arch.Digest), "--platform", "linux/amd64", "--media-type", "application/vnd.oci.image.index.v1+json,application/vnd.oci.image.manifest.v1+json", "--descriptor").
				MatchContent(multi_arch.LinuxAMD64IndexDesc).Exec()
		})

		It("should fetch image content with media type assertion and platform validation", func() {
			ORAS("manifest", "fetch", RegistryRef(ZOTHost, ImageRepo, multi_arch.LinuxAMD64.Digest.String()), "--platform", "linux/amd64", "--media-type", "application/vnd.oci.image.manifest.v1+json").
				MatchContent(multi_arch.LinuxAMD64Manifest).Exec()
		})

		It("should fetch image descriptor with media type assertion and platform validation", func() {
			ORAS("manifest", "fetch", RegistryRef(ZOTHost, ImageRepo, multi_arch.LinuxAMD64.Digest.String()), "--platform", "linux/amd64", "--media-type", "application/vnd.oci.image.manifest.v1+json", "--descriptor").
				MatchContent(multi_arch.LinuxAMD64DescStr).Exec()
		})

		It("should fail if no manifest tag or digest is provided", func() {
			ORAS("manifest", "fetch", RegistryRef(ZOTHost, ImageRepo, "")).ExpectFailure().MatchErrKeyWords("Error:", "no tag or digest specified", "oras manifest fetch [flags] <name>{:<tag>|@<digest>}", "Please specify a reference").Exec()
		})
	})

	When("running `manifest push`", func() {
		manifest := `{"schemaVersion":2,"mediaType":"application/vnd.oci.image.manifest.v1+json","config":{"mediaType":"application/vnd.oci.image.config.v1+json","digest":"sha256:fe9dbc99451d0517d65e048c309f0b5afb2cc513b7a3d456b6cc29fe641386c5","size":53},"layers":[]}`
		manifestWithoutMediaType := `{"schemaVersion":2,"mediaType":"","config":{"mediaType":"application/vnd.oci.image.config.v1+json","digest":"sha256:fe9dbc99451d0517d65e048c309f0b5afb2cc513b7a3d456b6cc29fe641386c5","size":53},"layers":[]}`
		digest := "sha256:bc1a59d49fc7c7b0a31f22ca0c743ecdabdb736777e3d9672fa9d97b4fe323f4"
		descriptor := "{\"mediaType\":\"application/vnd.oci.image.manifest.v1+json\",\"digest\":\"sha256:bc1a59d49fc7c7b0a31f22ca0c743ecdabdb736777e3d9672fa9d97b4fe323f4\",\"size\":247}"

		It("should push a manifest from stdin without media type flag", func() {
			tag := "from-stdin"
			ORAS("manifest", "push", RegistryRef(ZOTHost, ImageRepo, tag), "-").
				MatchKeyWords("Pushed", RegistryRef(ZOTHost, ImageRepo, tag), "Digest:", digest).
				WithInput(strings.NewReader(manifest)).Exec()
		})

		It("should push a manifest and output descriptor", func() {
			tag := "from-stdin"
			ORAS("manifest", "push", RegistryRef(ZOTHost, ImageRepo, tag), "-", "--descriptor").
				MatchContent(descriptor).
				WithInput(strings.NewReader(manifest)).Exec()
		})

		It("should push a manifest and add multiple tags to it", func() {
			repo := fmt.Sprintf(repoFmt, "push", "multi-tags")
			CopyZOTRepo(ImageRepo, repo)
			// test
			ORAS("manifest", "push", fmt.Sprintf("%s,t2,t3", RegistryRef(ZOTHost, repo, "t1")), "-").
				WithInput(strings.NewReader(manifest)).
				Exec()
			// verify
			ORAS("manifest", "fetch", RegistryRef(ZOTHost, repo, "t1")).Exec()
			ORAS("manifest", "fetch", RegistryRef(ZOTHost, repo, "t2")).Exec()
			ORAS("manifest", "fetch", RegistryRef(ZOTHost, repo, "t3")).Exec()
		})

		It("should push a manifest from file", func() {
			manifestPath := WriteTempFile("manifest.json", manifest)
			tag := "from-file"
			ORAS("manifest", "push", RegistryRef(ZOTHost, ImageRepo, tag), manifestPath, "--media-type", "application/vnd.oci.image.manifest.v1+json").
				MatchKeyWords("Pushed", RegistryRef(ZOTHost, ImageRepo, tag), "Digest:", digest).
				WithInput(strings.NewReader(manifest)).Exec()
		})

		It("should fail to push manifest without media type with suggestion", func() {
			manifestPath := WriteTempFile("manifest.json", manifestWithoutMediaType)
			tag := "from-file"
			ORAS("manifest", "push", RegistryRef(ZOTHost, ImageRepo, tag), manifestPath).
				WithInput(strings.NewReader(manifest)).ExpectFailure().MatchErrKeyWords("Error:", " media type is not specified", "oras manifest push").Exec()
		})
	})

	When("running `manifest fetch-config`", func() {
		It("should fetch a config via a tag", func() {
			ORAS("manifest", "fetch-config", RegistryRef(ZOTHost, ImageRepo, foobar.Tag)).
				MatchContent("{}").Exec()
		})

		It("should show deprecation message when running with --verbose flag", func() {
			ORAS("manifest", "fetch-config", RegistryRef(ZOTHost, ImageRepo, foobar.Tag), "--verbose").
				MatchErrKeyWords(feature.DeprecationMessageVerboseFlag).Exec()
		})

		It("should fetch a config descriptor via a tag", func() {
			ORAS("manifest", "fetch-config", "--descriptor", RegistryRef(ZOTHost, ImageRepo, foobar.Tag)).
				MatchContent(foobar.ImageConfigDesc).Exec()
		})

		It("should fetch a config via digest", func() {
			ORAS("manifest", "fetch-config", RegistryRef(ZOTHost, ImageRepo, foobar.Tag)).
				MatchContent("{}").Exec()
		})

		It("should fetch a config descriptor via a digest", func() {
			ORAS("manifest", "fetch-config", "--descriptor", RegistryRef(ZOTHost, ImageRepo, foobar.Digest)).
				MatchContent(foobar.ImageConfigDesc).Exec()
		})

		It("should fetch a config of a specific platform", func() {
			ORAS("manifest", "fetch-config", "--platform", "linux/amd64", RegistryRef(ZOTHost, ImageRepo, multi_arch.Tag)).
				MatchContent(multi_arch.LinuxAMD64Config).Exec()
		})

		It("should fetch a config descriptor of a specific platform", func() {
			ORAS("manifest", "fetch-config", "--descriptor", "--platform", "linux/amd64", RegistryRef(ZOTHost, ImageRepo, multi_arch.Tag)).
				MatchContent(multi_arch.LinuxAMD64ConfigDesc).Exec()
		})
		It("should fail if no manifest tag or digest is provided", func() {
			ORAS("manifest", "fetch-config", RegistryRef(ZOTHost, ImageRepo, "")).ExpectFailure().MatchErrKeyWords("Error:", "no tag or digest specified", "oras manifest fetch-config").Exec()
		})
	})

	When("running `manifest delete`", func() {
		tempTag := "to-delete"
		It("should do confirmed deletion via input", func() {
			dstRepo := fmt.Sprintf(repoFmt, "delete", "confirm-input")
			prepare(RegistryRef(ZOTHost, ImageRepo, foobar.Tag), RegistryRef(ZOTHost, dstRepo, tempTag))
			ORAS("manifest", "delete", RegistryRef(ZOTHost, dstRepo, tempTag)).
				WithInput(strings.NewReader("y")).Exec()
			validateTag(RegistryRef(ZOTHost, dstRepo, ""), tempTag, true)
		})

		It("should show deprecation message when running with --verbose flag", func() {
			dstRepo := fmt.Sprintf(repoFmt, "delete", "verbose-flag")
			prepare(RegistryRef(ZOTHost, ImageRepo, foobar.Tag), RegistryRef(ZOTHost, dstRepo, tempTag))
			ORAS("manifest", "delete", RegistryRef(ZOTHost, dstRepo, tempTag), "--verbose").
				MatchErrKeyWords(feature.DeprecationMessageVerboseFlag).Exec()
		})

		It("should do confirmed deletion via flag", func() {
			dstRepo := fmt.Sprintf(repoFmt, "delete", "confirm-flag")
			prepare(RegistryRef(ZOTHost, ImageRepo, foobar.Tag), RegistryRef(ZOTHost, dstRepo, tempTag))
			ORAS("manifest", "delete", RegistryRef(ZOTHost, dstRepo, tempTag), "-f").Exec()
			validateTag(RegistryRef(ZOTHost, dstRepo, ""), tempTag, true)
		})

		It("should do forced deletion and output descriptor", func() {
			dstRepo := fmt.Sprintf(repoFmt, "delete", "output-descriptor")
			prepare(RegistryRef(ZOTHost, ImageRepo, foobar.Tag), RegistryRef(ZOTHost, dstRepo, tempTag))
			ORAS("manifest", "delete", RegistryRef(ZOTHost, dstRepo, tempTag), "-f", "--descriptor").
				MatchContent("{\"mediaType\":\"application/vnd.oci.image.manifest.v1+json\",\"digest\":\"sha256:fd6ed2f36b5465244d5dc86cb4e7df0ab8a9d24adc57825099f522fe009a22bb\",\"size\":851}").
				WithDescription("cancel without confirmation").Exec()
			validateTag(RegistryRef(ZOTHost, dstRepo, ""), tempTag, true)
		})

		It("should succeed when deleting a non-existent manifest with force flag set", func() {
			toDeleteRef := RegistryRef(ZOTHost, ImageRepo, invalidDigest)
			ORAS("manifest", "delete", toDeleteRef, "--force").
				MatchKeyWords("Missing", toDeleteRef).
				Exec()
		})
	})

	When("running `manifest update`", func() {
		amd64 := multi_arch.LinuxAMD64.Digest.String()

		It("should set, overwrite and preserve annotations", func() {
			ref := RegistryRef(ZOTHost, fmt.Sprintf(repoFmt, "update", "annotations"), "v1")
			prepare(RegistryRef(ZOTHost, ImageRepo, amd64), ref)
			ORAS("manifest", "update", ref, "--annotation", "version=v1", "--annotation", "source=ci").
				MatchKeyWords("Digest:").
				MatchErrKeyWords("Updated", "Pushed", ref).Exec()
			ORAS("manifest", "update", ref, "--annotation", "version=", "--annotation", "url=https://example.com?a&b").Exec()
			ORAS("manifest", "fetch", ref).
				MatchContent(annotatedLinuxAMD64Manifest(`{"source":"ci","version":"","url":"https://example.com?a&b"}`)).Exec()
		})

		It("should remove annotations and restore the original manifest", func() {
			ref := RegistryRef(ZOTHost, fmt.Sprintf(repoFmt, "update", "remove-annotations"), "v1")
			prepare(RegistryRef(ZOTHost, ImageRepo, amd64), ref)
			ORAS("manifest", "update", ref, "--annotation", "version=v1", "--annotation", "source=ci").Exec()
			ORAS("manifest", "update", ref, "--remove-annotation", "source").Exec()
			ORAS("manifest", "fetch", ref).MatchContent(annotatedLinuxAMD64Manifest(`{"version":"v1"}`)).Exec()
			ORAS("manifest", "update", ref, "--remove-annotation", "version").MatchKeyWords(amd64).Exec()
			ORAS("manifest", "fetch", ref).MatchContent(multi_arch.LinuxAMD64Manifest).Exec()
		})

		It("should update by digest, tag the updated manifest and keep the original", func() {
			dstRepo := fmt.Sprintf(repoFmt, "update", "by-digest")
			prepare(RegistryRef(ZOTHost, ImageRepo, amd64), RegistryRef(ZOTHost, dstRepo, "original"))
			ORAS("manifest", "update", RegistryRef(ZOTHost, dstRepo, amd64), "--annotation", "version=v1", "--tag", "v1", "--tag", "latest").
				MatchKeyWords("Tagged v1", "Tagged latest").Exec()
			for _, tag := range []string{"v1", "latest"} {
				ORAS("manifest", "fetch", RegistryRef(ZOTHost, dstRepo, tag)).
					MatchContent(annotatedLinuxAMD64Manifest(`{"version":"v1"}`)).Exec()
			}
			ORAS("manifest", "fetch", RegistryRef(ZOTHost, dstRepo, "original")).MatchContent(multi_arch.LinuxAMD64Manifest).Exec()
		})

		It("should not push if the annotations are unchanged", func() {
			dstRepo := fmt.Sprintf(repoFmt, "update", "unchanged")
			ref := RegistryRef(ZOTHost, dstRepo, "v1")
			prepare(RegistryRef(ZOTHost, ImageRepo, amd64), ref)
			ORAS("manifest", "update", ref, "--annotation", "version=v1").Exec()
			updated := string(ORAS("resolve", ref).Exec().Out.Contents())
			ORAS("manifest", "update", ref, "--annotation", "version=v1").
				MatchKeyWords("nothing to update", strings.TrimSpace(updated)).Exec()
			ORAS("manifest", "update", ref, "--annotation", "version=v1", "--tag", "v2").MatchKeyWords("Tagged v2").Exec()
			ORAS("resolve", RegistryRef(ZOTHost, dstRepo, "v2")).MatchContent(updated).Exec()
		})

		It("should output the updated manifest without pushing it", func() {
			updated := annotatedLinuxAMD64Manifest(`{"version":"v1"}`)
			filePath := filepath.Join(GinkgoT().TempDir(), "manifest.json")
			ref := RegistryRef(ZOTHost, fmt.Sprintf(repoFmt, "update", "output"), "v1")
			prepare(RegistryRef(ZOTHost, ImageRepo, amd64), ref)
			ORAS("manifest", "update", ref, "--annotation", "version=v1", "--output", "-").MatchContent(updated).Exec()
			ORAS("manifest", "update", ref, "--annotation", "version=v1", "--output", filePath).Exec()
			MatchFile(filePath, updated, DefaultTimeout)
			ORAS("manifest", "fetch", ref).MatchContent(multi_arch.LinuxAMD64Manifest).Exec()
		})

		It("should fail to remove an annotation that does not exist", func() {
			ref := RegistryRef(ZOTHost, fmt.Sprintf(repoFmt, "update", "remove-missing"), "v1")
			prepare(RegistryRef(ZOTHost, ImageRepo, amd64), ref)
			ORAS("manifest", "update", ref, "--annotation", "version=v1", "--remove-annotation", "missing").
				ExpectFailure().MatchErrKeyWords("Error:", `annotation "missing" does not exist`).Exec()
			ORAS("manifest", "fetch", ref).MatchContent(multi_arch.LinuxAMD64Manifest).Exec()
		})

		It("should fail to update an index", func() {
			ORAS("manifest", "update", RegistryRef(ZOTHost, ImageRepo, multi_arch.Tag), "--annotation", "version=v1").
				ExpectFailure().MatchErrKeyWords("Error:", "is an index", "oras manifest index update").Exec()
		})
	})
})

var _ = Describe("OCI image layout users:", func() {
	When("running `manifest fetch`", func() {
		It("should fetch manifest list with digest", func() {
			root := PrepareTempOCI(ImageRepo)
			ORAS("manifest", "fetch", Flags.Layout, LayoutRef(root, multi_arch.Digest)).
				MatchContent(multi_arch.Manifest).Exec()
		})
		It("should fetch manifest list with tag", func() {
			root := PrepareTempOCI(ImageRepo)
			ORAS("manifest", "fetch", Flags.Layout, LayoutRef(root, multi_arch.Tag)).
				MatchContent(multi_arch.Manifest).Exec()
		})
		It("should fetch manifest list to stdout", func() {
			root := PrepareTempOCI(ImageRepo)
			ORAS("manifest", "fetch", Flags.Layout, LayoutRef(root, multi_arch.Tag), "--output", "-").
				MatchContent(multi_arch.Manifest).Exec()
		})
		It("should fetch manifest to file and output descriptor to stdout", func() {
			root := PrepareTempOCI(ImageRepo)
			fetchPath := filepath.Join(GinkgoT().TempDir(), "fetchedImage")
			ORAS("manifest", "fetch", Flags.Layout, LayoutRef(root, multi_arch.Digest), "--output", fetchPath, "--descriptor").
				MatchContent(multi_arch.Descriptor).Exec()
			MatchFile(fetchPath, multi_arch.Manifest, DefaultTimeout)
		})
		It("should fetch manifest via tag with platform selection", func() {
			root := PrepareTempOCI(ImageRepo)
			ORAS("manifest", "fetch", Flags.Layout, LayoutRef(root, multi_arch.Tag), "--platform", "linux/amd64").
				MatchContent(multi_arch.LinuxAMD64Manifest).Exec()
		})
		It("should fetch manifest via digest with platform selection", func() {
			root := PrepareTempOCI(ImageRepo)
			ORAS("manifest", "fetch", Flags.Layout, LayoutRef(root, multi_arch.Digest), "--platform", "linux/amd64").
				MatchContent(multi_arch.LinuxAMD64Manifest).Exec()
		})
		It("should fetch manifest with platform validation", func() {
			root := PrepareTempOCI(ImageRepo)
			ORAS("manifest", "fetch", Flags.Layout, LayoutRef(root, multi_arch.Digest), "--platform", "linux/amd64").
				MatchContent(multi_arch.LinuxAMD64Manifest).Exec()
		})
		It("should fetch descriptor via digest", func() {
			root := PrepareTempOCI(ImageRepo)
			ORAS("manifest", "fetch", Flags.Layout, LayoutRef(root, multi_arch.Digest), "--descriptor").
				MatchContent(multi_arch.Descriptor).Exec()
		})
		It("should fetch descriptor via digest with platform selection", func() {
			root := PrepareTempOCI(ImageRepo)
			ORAS("manifest", "fetch", Flags.Layout, LayoutRef(root, multi_arch.Digest),
				"--platform", "linux/amd64", "--descriptor").
				MatchContent(multi_arch.LinuxAMD64IndexDesc).Exec()
		})
		It("should fetch descriptor via digest with platform validation", func() {
			root := PrepareTempOCI(ImageRepo)
			ORAS("manifest", "fetch", Flags.Layout, LayoutRef(root, multi_arch.LinuxAMD64.Digest.String()),
				"--platform", "linux/amd64", "--descriptor").
				MatchContent(multi_arch.LinuxAMD64DescStr).Exec()
		})
		It("should fetch descriptor via tag", func() {
			root := PrepareTempOCI(ImageRepo)
			ORAS("manifest", "fetch", Flags.Layout, LayoutRef(root, multi_arch.Tag), "--descriptor").
				MatchContent(multi_arch.AnnotatedDescriptor).Exec()
		})
		It("should fetch descriptor via tag with platform selection", func() {
			root := PrepareTempOCI(ImageRepo)
			ORAS("manifest", "fetch", Flags.Layout, LayoutRef(root, multi_arch.Tag),
				"--platform", "linux/amd64", "--descriptor").
				MatchContent(multi_arch.LinuxAMD64IndexDesc).Exec()
		})
		It("should fail to fetch image if media type assertion is used", func() {
			root := PrepareTempOCI(ImageRepo)
			ORAS("manifest", "fetch", Flags.Layout, LayoutRef(root, multi_arch.Digest), "--media-type", "application/vnd.oci.image.manifest.v1+json").
				ExpectFailure().
				MatchErrKeyWords("Error", "--media-type", "--oci-layout").Exec()
		})
		It("should fail with suggestion if no tag or digest is provided", func() {
			root := PrepareTempOCI(ImageRepo)
			ORAS("manifest", "fetch", Flags.Layout, root).ExpectFailure().
				MatchErrKeyWords("Error:", "no tag or digest specified", "oras manifest fetch [flags] <name>{:<tag>|@<digest>}", "Please specify a reference").Exec()
		})
	})

	When("running `manifest fetch-config`", func() {
		prepare := func(tag string) string {
			tmpRoot := GinkgoT().TempDir()
			cpPath := tmpRoot
			from := RegistryRef(ZOTHost, ImageRepo, tag)
			cpPath = fmt.Sprintf("%s:%s", tmpRoot, tag)
			ORAS("cp", from, Flags.ToLayout, cpPath).WithDescription("prepare image from registry to OCI layout").Exec()
			return tmpRoot
		}
		It("should fetch a config via a tag", func() {
			root := prepare(foobar.Tag)
			ORAS("manifest", "fetch-config", Flags.Layout, LayoutRef(root, foobar.Tag)).
				MatchContent("{}").Exec()
		})
		It("should fetch a config descriptor via a tag", func() {
			root := prepare(foobar.Tag)
			ORAS("manifest", "fetch-config", "--descriptor", Flags.Layout, LayoutRef(root, foobar.Tag)).
				MatchContent(foobar.ImageConfigDesc).Exec()
		})
		It("should fetch a config via digest", func() {
			root := prepare(foobar.Tag)
			ORAS("manifest", "fetch-config", Flags.Layout, LayoutRef(root, foobar.Digest)).
				MatchContent("{}").Exec()
		})
		It("should fetch a config descriptor via a digest", func() {
			root := prepare(foobar.Tag)
			ORAS("manifest", "fetch-config", "--descriptor", Flags.Layout, LayoutRef(root, foobar.Digest)).
				MatchContent(foobar.ImageConfigDesc).Exec()
		})
		It("should fetch a config of a specific platform", func() {
			root := prepare(multi_arch.Tag)
			ORAS("manifest", "fetch-config", "--platform", "linux/amd64", Flags.Layout, LayoutRef(root, multi_arch.Tag)).
				MatchContent(multi_arch.LinuxAMD64Config).Exec()
		})
		It("should fetch a config descriptor of a specific platform", func() {
			root := prepare(multi_arch.Tag)
			ORAS("manifest", "fetch-config", "--descriptor", "--platform", "linux/amd64", Flags.Layout, LayoutRef(root, multi_arch.Tag)).
				MatchContent(multi_arch.LinuxAMD64ConfigDesc).Exec()
		})
		It("should fail if no manifest tag or digest is provided", func() {
			root := prepare(foobar.Tag)
			ORAS("manifest", "fetch-config", Flags.Layout, root).ExpectFailure().MatchErrKeyWords("Error:", "no tag or digest specified", "oras manifest fetch-config").Exec()
		})
	})

	When("running `manifest delete`", func() {
		It("should do confirmed deletion via input", func() {
			// prepare
			toDeleteRef := LayoutRef(PrepareTempOCI(ImageRepo), foobar.Tag)
			// test
			ORAS("manifest", "delete", Flags.Layout, toDeleteRef).
				WithInput(strings.NewReader("y")).Exec()
			// validate
			ORAS("manifest", "fetch", Flags.Layout, toDeleteRef).ExpectFailure().MatchErrKeyWords(": not found").Exec()
		})

		It("should do confirmed deletion via flag", func() {
			// prepare
			toDeleteRef := LayoutRef(PrepareTempOCI(ImageRepo), foobar.Tag)
			// test
			ORAS("manifest", "delete", Flags.Layout, toDeleteRef, "-f").Exec()
			// validate
			ORAS("manifest", "fetch", Flags.Layout, toDeleteRef).ExpectFailure().MatchErrKeyWords(": not found").Exec()
		})

		It("should do forced deletion and output descriptor", func() {
			// prepare
			toDeleteRef := LayoutRef(PrepareTempOCI(ImageRepo), foobar.Tag)
			// test
			ORAS("manifest", "delete", Flags.Layout, toDeleteRef, "-f", "--descriptor").
				MatchContent("{\"mediaType\":\"application/vnd.oci.image.manifest.v1+json\",\"digest\":\"sha256:fd6ed2f36b5465244d5dc86cb4e7df0ab8a9d24adc57825099f522fe009a22bb\",\"size\":851,\"annotations\":{\"org.opencontainers.image.ref.name\":\"foobar\"}}").
				Exec()
			// validate
			ORAS("manifest", "fetch", Flags.Layout, toDeleteRef).MatchErrKeyWords(": not found").ExpectFailure().Exec()
		})

		It("should succeed when deleting a non-existent manifest with force flag set", func() {
			// prepare
			toDeleteRef := LayoutRef(PrepareTempOCI(ImageRepo), invalidDigest)
			ORAS("manifest", "delete", Flags.Layout, toDeleteRef, "--force").
				MatchKeyWords("Missing", toDeleteRef).
				Exec()
		})
	})

	When("running `manifest update`", func() {
		It("should set and remove annotations", func() {
			ref := LayoutRef(PrepareTempOCI(ImageRepo), "v1")
			ORAS("manifest", "push", Flags.Layout, ref, "-").WithInput(strings.NewReader(multi_arch.LinuxAMD64Manifest)).Exec()
			ORAS("manifest", "update", Flags.Layout, ref, "--annotation", "version=v1").
				MatchKeyWords("Digest:").
				MatchErrKeyWords("Updated", "Pushed", ref).Exec()
			ORAS("manifest", "fetch", Flags.Layout, ref).MatchContent(annotatedLinuxAMD64Manifest(`{"version":"v1"}`)).Exec()
			ORAS("manifest", "update", Flags.Layout, ref, "--remove-annotation", "version").Exec()
			ORAS("manifest", "fetch", Flags.Layout, ref).MatchContent(multi_arch.LinuxAMD64Manifest).Exec()
		})

		It("should update by digest and tag the updated manifest", func() {
			root := PrepareTempOCI(ImageRepo)
			ORAS("manifest", "update", Flags.Layout, LayoutRef(root, multi_arch.LinuxAMD64.Digest.String()), "--annotation", "version=v1", "--tag", "v1").
				MatchKeyWords("Tagged v1").Exec()
			ORAS("manifest", "fetch", Flags.Layout, LayoutRef(root, "v1")).
				MatchContent(annotatedLinuxAMD64Manifest(`{"version":"v1"}`)).Exec()
			ORAS("manifest", "fetch", Flags.Layout, LayoutRef(root, multi_arch.LinuxAMD64.Digest.String())).
				MatchContent(multi_arch.LinuxAMD64Manifest).Exec()
		})

		It("should fail to update a docker manifest", func() {
			ref := LayoutRef(PrepareTempOCI(ImageRepo), "docker")
			manifest := `{"schemaVersion":2,"mediaType":"application/vnd.docker.distribution.manifest.v2+json","config":{"mediaType":"application/vnd.docker.container.image.v1+json","digest":"sha256:44136fa355b3678a1146ad16f7e8649e94fb4fc21fe77e8310c060f61caaff8a","size":2},"layers":[]}`
			ORAS("manifest", "push", Flags.Layout, ref, "-").WithInput(strings.NewReader(manifest)).Exec()
			ORAS("manifest", "update", Flags.Layout, ref, "--annotation", "version=v1").
				ExpectFailure().MatchErrKeyWords("Error:", "does not support annotations").Exec()
		})
	})
})

var _ = Describe("1.0 registry users:", func() {
	When("running `manifest fetch`", func() {
		It("should fail to fetch image if media type assertion fails", func() {
			ORAS("manifest", "fetch", RegistryRef(FallbackHost, ImageRepo, multi_arch.LinuxAMD64.Digest.String()), "--media-type", "this.will.not.be.found").
				ExpectFailure().
				MatchErrKeyWords(multi_arch.LinuxAMD64.Digest.String(), RegistryErrorPrefix, "not found").Exec()
		})
	})

	When("running `manifest push`", func() {
		repoFmt := fmt.Sprintf("command/manifest/%%s/%d/%%s", GinkgoRandomSeed())
		It("should push a manifest from stdin with media type flag", func() {
			dstRepo := fmt.Sprintf(repoFmt, "push", "no-media-type")
			manifest := `{"schemaVersion":2,"config":{"mediaType":"application/vnd.oci.image.config.v1+json","digest":"sha256:44136fa355b3678a1146ad16f7e8649e94fb4fc21fe77e8310c060f61caaff8a","size":53}}`
			digest := "sha256:ed83217a266b93461f3d98c4184ddeacf5991482752c3bafd2a4170a58028e91"
			tag := "mediatype-flag"
			// prepare
			ORAS("cp", RegistryRef(FallbackHost, ArtifactRepo, foobar.Tag), RegistryRef(FallbackHost, dstRepo, foobar.Tag)).Exec()
			ORAS("manifest", "push", RegistryRef(FallbackHost, dstRepo, tag), "-", "--media-type", "application/vnd.oci.image.manifest.v1+json").
				MatchKeyWords("Pushed", RegistryRef(FallbackHost, dstRepo, tag), "Digest:", digest).
				WithInput(strings.NewReader(manifest)).Exec()

			ORAS("manifest", "push", RegistryRef(FallbackHost, dstRepo, ""), "-").
				WithInput(strings.NewReader(manifest)).
				ExpectFailure().
				WithDescription("fail if no media type flag provided").Exec()
		})
	})
})
var _ = Describe("OCI image layout users:", func() {
	When("running `manifest push`", func() {
		scratchSize := 2
		scratchDigest := "sha256:44136fa355b3678a1146ad16f7e8649e94fb4fc21fe77e8310c060f61caaff8a"
		manifest := fmt.Sprintf(`{"schemaVersion":2,"mediaType":"application/vnd.oci.image.manifest.v1+json","config":{"mediaType":"application/vnd.oci.image.config.v1+json","digest":"%s","size":%d},"layers":[]}`, scratchDigest, scratchSize)
		manifestDigest := "sha256:f20c43161d73848408ef247f0ec7111b19fe58ffebc0cbcaa0d2c8bda4967268"
		prepare := func(layoutRoot string) {
			ORAS("blob", "push", Flags.Layout, LayoutRef(layoutRoot, scratchDigest), "--size", "2", "-").
				WithInput(strings.NewReader("{}")).Exec()
		}
		validate := func(root string, digest string, tag string) {
			path := filepath.Join(root, "index.json")
			Expect(path).To(BeAnExistingFile())
			content, err := os.ReadFile(path)
			Expect(err).NotTo(HaveOccurred())
			var index ocispec.Index
			Expect(json.Unmarshal(content, &index)).ShouldNot(HaveOccurred())
			for _, m := range index.Manifests {
				if m.Digest.String() == digest &&
					(tag == "" || tag == m.Annotations["org.opencontainers.image.ref.name"]) {
					return
				}
			}
			Fail(fmt.Sprintf("Failed to find manifest with digest %q and tag %q in index.json: \n%s", digest, tag, string(content)))
		}
		descriptor := "{\"mediaType\":\"application/vnd.oci.image.manifest.v1+json\",\"digest\":\"sha256:f20c43161d73848408ef247f0ec7111b19fe58ffebc0cbcaa0d2c8bda4967268\",\"size\":246}"

		It("should push a manifest from stdin", func() {
			root := GinkgoT().TempDir()
			prepare(root)
			ORAS("manifest", "push", Flags.Layout, root, "-").
				MatchKeyWords("Pushed", root, "Digest:", manifestDigest).
				WithInput(strings.NewReader(manifest)).Exec()
			validate(root, manifestDigest, "")
		})
		It("should push a manifest from stdin and tag", func() {
			tag := "from-stdin"
			root := GinkgoT().TempDir()
			ref := LayoutRef(root, tag)
			ORAS("manifest", "push", Flags.Layout, ref, "-").
				MatchKeyWords("Pushed", ref, "Digest:", manifestDigest).
				WithInput(strings.NewReader(manifest)).Exec()
			validate(root, manifestDigest, tag)
		})

		It("should push a manifest and output descriptor", func() {
			root := GinkgoT().TempDir()
			prepare(root)
			ORAS("manifest", "push", Flags.Layout, root, "-", "--descriptor").
				MatchContent(descriptor).
				WithInput(strings.NewReader(manifest)).Exec()
			validate(root, manifestDigest, "")
		})

		It("should push a manifest from file", func() {
			manifestPath := WriteTempFile("manifest.json", manifest)
			root := filepath.Dir(manifestPath)
			prepare(root)
			tag := "from-file"
			ref := LayoutRef(root, tag)
			ORAS("manifest", "push", Flags.Layout, ref, manifestPath).
				MatchKeyWords("Pushed", ref, "Digest:", manifestDigest).
				WithInput(strings.NewReader(manifest)).Exec()
			validate(root, manifestDigest, tag)
		})

		It("should push a manifest from stdin, only when media type flag is set", func() {
			manifest := fmt.Sprintf(`{"schemaVersion":2,"config":{"mediaType":"application/vnd.oci.image.config.v1+json","digest":"%s","size":%d}}`, scratchDigest, scratchSize)
			manifestDigest := "sha256:8fc649142bbc0a2aa5015d5ef5a922df9d2d7f2dcf3095dbebfaf7c271eca444"

			root := GinkgoT().TempDir()
			prepare(root)
			tag := "mediatype-flag"
			ref := LayoutRef(root, tag)
			ORAS("manifest", "push", Flags.Layout, ref, "-", "--media-type", "application/vnd.oci.image.manifest.v1+json").
				MatchKeyWords("Pushed", ref, "Digest:", manifestDigest).
				WithInput(strings.NewReader(manifest)).Exec()
			validate(root, manifestDigest, tag)

			ORAS("manifest", "push", Flags.Layout, ref, "-").
				WithInput(strings.NewReader(manifest)).
				ExpectFailure().
				WithDescription("fail if no media type flag provided").Exec()
		})
	})
})
