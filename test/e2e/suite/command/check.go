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
	"strings"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"oras.land/oras/test/e2e/internal/testdata/foobar"
	ma "oras.land/oras/test/e2e/internal/testdata/multi_arch"
	. "oras.land/oras/test/e2e/internal/utils"
)

// checkJSON is the part of the JSON result of oras check that the tests read.
type checkJSON struct {
	OK        bool `json:"ok"`
	Complete  bool `json:"complete"`
	Artifacts []struct {
		OK       bool     `json:"ok"`
		Digest   string   `json:"digest"`
		Tags     []string `json:"tags"`
		Verified int      `json:"verified"`
		Failures []struct {
			Class  string `json:"class"`
			Digest string `json:"digest"`
		} `json:"failures"`
	} `json:"artifacts"`
}

// blobFile returns the path of a blob in the OCI layout at root.
func blobFile(root, dgst string) string {
	algorithm, encoded, _ := strings.Cut(dgst, ":")
	return filepath.Join(root, "blobs", algorithm, encoded)
}

// replaceBlob replaces the content of a blob in the OCI layout at root. The
// blobs of a prepared layout are hard links to the test data, so the file is
// removed first; writing through the link would change the test data.
func replaceBlob(root, dgst string, content []byte) {
	path := blobFile(root, dgst)
	Expect(os.Remove(path)).To(Succeed())
	Expect(os.WriteFile(path, content, 0o644)).To(Succeed())
}

func checkTestRepo(text string) string {
	return fmt.Sprintf("command/check/%d/%s", GinkgoRandomSeed(), text)
}

var _ = Describe("ORAS beginners:", func() {
	When("running check command", func() {
		It("should show help description with the experimental notice", func() {
			ORAS("check", "--help").
				MatchKeyWords("[Experimental]", ExampleDesc, "--concurrency", "--include-referrers", "--distribution-spec", "--platform", "--oci-layout").
				Exec()
		})

		It("should fail when --include-referrers is used without an artifact reference", func() {
			ORAS("check", Flags.IncludeReferrers, Flags.Layout, GinkgoT().TempDir()).ExpectFailure().
				MatchErrKeyWords("Error:", "--include-referrers needs an artifact reference").Exec()
		})

		It("should fail when no artifact reference is given", func() {
			ORAS("check").ExpectFailure().MatchErrKeyWords("Error:", "the artifact reference to check").Exec()
		})

		It("should fail when a registry reference has no tag or digest", func() {
			ORAS("check", ZOTHost+"/"+ArtifactRepo).ExpectFailure().
				MatchErrKeyWords("Error:", "no tag or digest specified").Exec()
		})

		It("should fail when the layout path does not exist", func() {
			ORAS("check", Flags.Layout, LayoutRef(filepath.Join(GinkgoT().TempDir(), "missing"), foobar.Tag)).ExpectFailure().
				MatchErrKeyWords("Error:", "invalid argument").Exec()
		})

		It("should fail when the tag is not in the layout", func() {
			ORAS("check", Flags.Layout, LayoutRef(PrepareTempOCI(ArtifactRepo), InvalidTag)).ExpectFailure().
				MatchErrKeyWords("Error:", "failed to resolve").Exec()
		})
	})
})

var _ = Describe("OCI image layout users:", func() {
	When("running check command", func() {
		It("should verify an intact artifact and print a line for each node", func() {
			root := PrepareTempOCI(ArtifactRepo)
			ORAS("check", Flags.Layout, LayoutRef(root, foobar.Tag)).
				MatchKeyWords("Checked 4 nodes: 4 verified, 0 failed").
				MatchErrKeyWords("Verified", foobar.ManifestStateKey.Digest, foobar.FileBarStateKey.Digest).
				Exec()
		})

		It("should print the result in JSON", func() {
			root := PrepareTempOCI(ArtifactRepo)
			out := ORAS("check", Flags.Layout, LayoutRef(root, foobar.Tag), "--format", "json").Exec().Out.Contents()
			var result checkJSON
			Expect(json.Unmarshal(out, &result)).To(Succeed())
			Expect(result.OK).To(BeTrue())
			Expect(result.Complete).To(BeTrue())
			Expect(result.Artifacts).To(HaveLen(1))
			Expect(result.Artifacts[0].Digest).To(Equal(foobar.Digest))
			Expect(result.Artifacts[0].Tags).To(Equal([]string{foobar.Tag}))
			Expect(result.Artifacts[0].Verified).To(Equal(4))
			Expect(result.Artifacts[0].Failures).To(BeEmpty())
		})

		It("should print a failed result in JSON and the error on stderr", func() {
			root := PrepareTempOCI(ArtifactRepo)
			Expect(os.Remove(blobFile(root, foobar.BarBlobDigest))).To(Succeed())
			out := ORAS("check", Flags.Layout, LayoutRef(root, foobar.Tag), "--format", "json").ExpectFailure().
				MatchErrKeyWords("Error:", "check failed: 1 of 4 nodes did not pass").Exec().Out.Contents()
			var result checkJSON
			Expect(json.Unmarshal(out, &result)).To(Succeed())
			Expect(result.OK).To(BeFalse())
			Expect(result.Complete).To(BeTrue())
			Expect(result.Artifacts).To(HaveLen(1))
			Expect(result.Artifacts[0].Failures).To(HaveLen(1))
			Expect(result.Artifacts[0].Failures[0].Class).To(Equal("missing"))
			Expect(result.Artifacts[0].Failures[0].Digest).To(Equal(foobar.BarBlobDigest))
		})

		It("should check several tags of one artifact once", func() {
			root := PrepareTempOCI(ArtifactRepo)
			ORAS("tag", Flags.Layout, LayoutRef(root, foobar.Tag), "v2").Exec()
			out := ORAS("check", Flags.Layout, LayoutRef(root, foobar.Tag)+",v2", "--format", "json").Exec().Out.Contents()
			var result checkJSON
			Expect(json.Unmarshal(out, &result)).To(Succeed())
			Expect(result.OK).To(BeTrue())
			Expect(result.Complete).To(BeTrue())
			Expect(result.Artifacts).To(HaveLen(1))
			Expect(result.Artifacts[0].OK).To(BeTrue())
			Expect(result.Artifacts[0].Digest).To(Equal(foobar.Digest))
			Expect(result.Artifacts[0].Tags).To(Equal([]string{foobar.Tag, "v2"}))
			Expect(result.Artifacts[0].Failures).To(BeEmpty())
		})

		It("should keep checking when one of several tags is missing", func() {
			root := PrepareTempOCI(ArtifactRepo)
			out := ORAS("check", Flags.Layout, LayoutRef(root, foobar.Tag)+",not-a-real-tag", "--format", "json").ExpectFailure().
				MatchErrKeyWords("Error:", "check failed: 1 of 2 artifacts did not pass").Exec().Out.Contents()
			var result checkJSON
			Expect(json.Unmarshal(out, &result)).To(Succeed())
			Expect(result.OK).To(BeFalse())
			Expect(result.Complete).To(BeTrue())
			Expect(result.Artifacts).To(HaveLen(2))
			Expect(result.Artifacts[0].Tags).To(Equal([]string{foobar.Tag}))
			Expect(result.Artifacts[0].OK).To(BeTrue())
			Expect(result.Artifacts[0].Failures).To(BeEmpty())
			Expect(result.Artifacts[1].Tags).To(Equal([]string{"not-a-real-tag"}))
			Expect(result.Artifacts[1].OK).To(BeFalse())
			Expect(result.Artifacts[1].Failures).To(HaveLen(1))
			Expect(result.Artifacts[1].Failures[0].Class).To(Equal("missing"))
		})

		It("should report one shared failure for several tags and print JSON on failure", func() {
			root := PrepareTempOCI(ArtifactRepo)
			ORAS("tag", Flags.Layout, LayoutRef(root, foobar.Tag), "v2").Exec()
			Expect(os.Remove(blobFile(root, foobar.BarBlobDigest))).To(Succeed())
			out := ORAS("check", Flags.Layout, LayoutRef(root, foobar.Tag)+",v2", "--format", "json").ExpectFailure().
				MatchErrKeyWords("Error:", "check failed: 1 of 4 nodes did not pass").Exec().Out.Contents()
			var result checkJSON
			Expect(json.Unmarshal(out, &result)).To(Succeed())
			Expect(result.OK).To(BeFalse())
			Expect(result.Complete).To(BeTrue())
			Expect(result.Artifacts).To(HaveLen(1))
			Expect(result.Artifacts[0].Tags).To(Equal([]string{foobar.Tag, "v2"}))
			Expect(result.Artifacts[0].OK).To(BeFalse())
			Expect(result.Artifacts[0].Failures).To(HaveLen(1))
			Expect(result.Artifacts[0].Failures[0].Class).To(Equal("missing"))
			Expect(result.Artifacts[0].Failures[0].Digest).To(Equal(foobar.BarBlobDigest))
		})

		It("should reject a digest combined with other tags", func() {
			root := PrepareTempOCI(ArtifactRepo)
			ORAS("check", Flags.Layout, LayoutRef(root, foobar.Tag)+",@"+foobar.Digest).ExpectFailure().
				MatchErrKeyWords("Error:", "a digest cannot be given in a list of references").Exec()
		})

		It("should verify an artifact by digest", func() {
			root := PrepareTempOCI(ArtifactRepo)
			ORAS("check", Flags.Layout, LayoutRef(root, foobar.Digest)).
				MatchKeyWords("Checked 4 nodes: 4 verified, 0 failed").Exec()
		})

		It("should verify a whole multi-platform artifact", func() {
			root := PrepareTempOCI(ImageRepo)
			ORAS("check", Flags.Layout, LayoutRef(root, ma.Tag)).
				MatchKeyWords("Checked 8 nodes: 8 verified, 0 failed").Exec()
		})

		It("should verify one platform of a multi-platform artifact", func() {
			root := PrepareTempOCI(ImageRepo)
			ORAS("check", Flags.Layout, LayoutRef(root, ma.Tag), "--platform", "linux/amd64").
				MatchKeyWords("Checked 3 nodes: 3 verified, 0 failed").Exec()
		})

		It("should verify a manifest that is only nested in an index", func() {
			root := PrepareTempOCI(ImageRepo)
			// The linux/amd64 manifest is a member of the multi-platform index, so
			// it has to be found in the blob storage of the layout.
			ORAS("check", Flags.Layout, LayoutRef(root, string(ma.LinuxAMD64.Digest))).
				MatchKeyWords("Checked 3 nodes: 3 verified, 0 failed").Exec()
		})

		It("should verify a whole OCI image layout directory with --oci-layout and --oci-layout-path", func() {
			root := PrepareTempOCI(ArtifactRepo)
			ORAS("check", Flags.Layout, root).
				MatchKeyWords("0 failed").MatchErrKeyWords("Verified").Exec()
			ORAS("check", ociLayoutPath, root).
				MatchKeyWords("0 failed").MatchErrKeyWords("Verified").Exec()
		})

		It("should fail when --platform is used with a whole OCI image layout", func() {
			root := PrepareTempOCI(ImageRepo)
			ORAS("check", Flags.Layout, root, "--platform", "linux/amd64").ExpectFailure().
				MatchErrKeyWords("Error:", "--platform").Exec()
		})

		It("should fail on a whole OCI image layout with a corrupt blob and a stray file", func() {
			root := PrepareTempOCI(ArtifactRepo)
			replaceBlob(root, foobar.BarBlobDigest, []byte("baz"))
			Expect(os.WriteFile(filepath.Join(root, "blobs", "stray.txt"), []byte("stray"), 0o644)).To(Succeed())
			ORAS("check", Flags.Layout, root).ExpectFailure().
				MatchKeyWords(
					"Corrupt:", foobar.BarBlobDigest,
					"Unable to check: blobs/stray.txt:",
				).
				MatchErrKeyWords("Error:", "check failed:").Exec()
		})

		It("should fail and name the corrupt blob when a layer was changed", func() {
			root := PrepareTempOCI(ArtifactRepo)
			replaceBlob(root, foobar.BarBlobDigest, []byte("baz")) // same size as "bar"
			ORAS("check", Flags.Layout, LayoutRef(root, foobar.Tag)).ExpectFailure().
				MatchKeyWords(
					"Checked 4 nodes: 3 verified, 1 failed",
					"Corrupt:", foobar.BarBlobDigest,
				).
				MatchErrKeyWords("Failed").
				MatchErrKeyWords("Error:", "check failed: 1 of 4 nodes did not pass").Exec()
		})

		It("should fail and name the missing blob when a layer was removed", func() {
			root := PrepareTempOCI(ArtifactRepo)
			Expect(os.Remove(blobFile(root, foobar.BarBlobDigest))).To(Succeed())
			ORAS("check", Flags.Layout, LayoutRef(root, foobar.Tag)).ExpectFailure().
				MatchKeyWords(
					"Checked 4 nodes: 3 verified, 1 failed",
					"Missing:", foobar.BarBlobDigest,
				).
				MatchErrKeyWords("Error:", "check failed: 1 of 4 nodes did not pass").Exec()
		})

		It("should report every problem, and not stop at the first one", func() {
			root := PrepareTempOCI(ArtifactRepo)
			Expect(os.Remove(blobFile(root, foobar.BarBlobDigest))).To(Succeed())
			replaceBlob(root, foobar.FooBlobDigest, []byte("fox"))
			ORAS("check", Flags.Layout, LayoutRef(root, foobar.Tag)).ExpectFailure().
				MatchKeyWords(
					"Checked 4 nodes: 2 verified, 2 failed",
					"Missing:", foobar.BarBlobDigest,
					"Corrupt:", foobar.FooBlobDigest,
				).
				MatchErrKeyWords("check failed: 2 of 4 nodes did not pass").Exec()
		})
	})
})

var _ = Describe("Common registry users:", func() {
	When("running check command", func() {
		It("should verify an artifact in a registry by tag and by digest", func() {
			repo := checkTestRepo("intact")
			root := PrepareTempOCI(ArtifactRepo)
			ORAS("cp", Flags.FromLayout, LayoutRef(root, foobar.Tag), RegistryRef(ZOTHost, repo, foobar.Tag)).Exec()

			ORAS("check", RegistryRef(ZOTHost, repo, foobar.Tag)).
				MatchKeyWords("Checked 4 nodes: 4 verified, 0 failed").Exec()
			ORAS("check", RegistryRef(ZOTHost, repo, foobar.Digest)).
				MatchKeyWords("Checked 4 nodes: 4 verified, 0 failed").Exec()
		})

		It("should verify the directory and tar output of oras backup", func() {
			repo := checkTestRepo("backup")
			root := PrepareTempOCI(ArtifactRepo)
			ref := RegistryRef(ZOTHost, repo, foobar.Tag)
			ORAS("cp", Flags.FromLayout, LayoutRef(root, foobar.Tag), ref).Exec()

			tempDir := GinkgoT().TempDir()
			backupDir := filepath.Join(tempDir, "backup-dir")
			backupTar := filepath.Join(tempDir, "backup.tar")
			ORAS("backup", ref, "-o", backupDir).Exec()
			ORAS("backup", ref, "-o", backupTar).Exec()

			ORAS("check", Flags.Layout, backupDir).
				MatchKeyWords("Checked 4 nodes: 4 verified, 0 failed").Exec()
			ORAS("check", ociLayoutPath, backupDir).
				MatchKeyWords("Checked 4 nodes: 4 verified, 0 failed").Exec()
			ORAS("check", Flags.Layout, backupTar).
				MatchKeyWords(
					"Checked 4 nodes: 4 verified, 0 failed",
					"Not checked: unreferenced blobs and stray files are not checked in a tar archive",
				).Exec()
		})

		It("should verify one platform of a multi-platform artifact in a registry", func() {
			repo := checkTestRepo("platform")
			root := PrepareTempOCI(ImageRepo)
			ORAS("cp", "--include-referrers", Flags.FromLayout, LayoutRef(root, ma.Tag), RegistryRef(ZOTHost, repo, ma.Tag)).Exec()

			ORAS("check", RegistryRef(ZOTHost, repo, ma.Tag)).
				MatchKeyWords("Checked 8 nodes: 8 verified, 0 failed").Exec()
			ORAS("check", RegistryRef(ZOTHost, repo, ma.Tag), "--platform", "linux/arm64").
				MatchKeyWords("Checked 3 nodes: 3 verified, 0 failed").Exec()
		})

		It("should check an artifact and its referrers from a registry and from a backup", func() {
			srcRef := RegistryRef(ZOTHost, ArtifactRepo, foobar.Tag)
			// ZOT serves the Referrers API. The fallback registry stores the
			// same artifact with the referrers tag schema.
			ORAS("check", Flags.IncludeReferrers, Flags.DistributionSpec, "v1.1-referrers-api", srcRef).
				MatchKeyWords("Referrers: 2", "0 failed").Exec()
			ORAS("check", Flags.IncludeReferrers, Flags.DistributionSpec, "v1.1-referrers-tag", RegistryRef(FallbackHost, ArtifactRepo, foobar.Tag)).
				MatchKeyWords("Referrers: 2", "0 failed").Exec()

			tempDir := GinkgoT().TempDir()
			backupDir := filepath.Join(tempDir, "backup-dir")
			backupTar := filepath.Join(tempDir, "backup.tar")
			plainDir := filepath.Join(tempDir, "plain-dir")
			ORAS("backup", "--output", backupDir, Flags.IncludeReferrers, srcRef).Exec()
			ORAS("backup", "--output", backupTar, Flags.IncludeReferrers, srcRef).Exec()
			ORAS("backup", "--output", plainDir, srcRef).Exec()

			// A backup records the full reference as the layout tag.
			ORAS("check", Flags.IncludeReferrers, ociLayoutPath, backupDir, srcRef).
				MatchKeyWords("Referrers: 2", "0 failed").Exec()
			ORAS("check", Flags.IncludeReferrers, ociLayoutPath, backupTar, srcRef).
				MatchKeyWords("Referrers: 2", "0 failed").Exec()
			// A backup made without referrers holds none. That is not a failed check.
			ORAS("check", Flags.IncludeReferrers, ociLayoutPath, plainDir, srcRef).
				MatchKeyWords("Referrers: 0", "0 failed").Exec()

			replaceBlob(backupDir, foobar.SignatureImageReferrer.Digest.String(), []byte("not the referrer manifest"))
			// The scan cannot read the manifest, so it cannot tell that this blob
			// is a referrer. The check fails as unable to check, not as corrupt.
			ORAS("check", Flags.IncludeReferrers, ociLayoutPath, backupDir, srcRef).ExpectFailure().
				MatchKeyWords("Unable to check:", foobar.SignatureImageReferrer.Digest.String()).Exec()
		})

		It("should check a tar backup made without referrers", func() {
			srcRef := RegistryRef(ZOTHost, ArtifactRepo, foobar.Tag)
			plainTar := filepath.Join(GinkgoT().TempDir(), "plain.tar")
			ORAS("backup", "--output", plainTar, srcRef).Exec()

			ORAS("check", Flags.IncludeReferrers, ociLayoutPath, plainTar, srcRef).
				MatchKeyWords("Referrers: 0", "0 failed").Exec()
		})

		It("should note the referrers of the index that --platform leaves out", func() {
			srcRef := RegistryRef(ZOTHost, ArtifactRepo, ma.Tag)
			note := "Note: 2 referrers of the multi-platform index are not checked with --platform"

			// The referrer of the selected manifest is checked. The two referrers of
			// the index are not, and the note says so without failing the check.
			out := ORAS("check", Flags.IncludeReferrers, "--platform", "linux/amd64", srcRef).
				MatchKeyWords("Referrers: 1", "0 failed", note).
				MatchErrKeyWords(ma.LinuxAMD64ReferrerStateKey.Digest).Exec().Out.Contents()
			Expect(string(out)).NotTo(ContainSubstring(ma.IndexZOTReferrerStateKey.Digest))

			// The note is about the index, so a manifest without referrers gets it too.
			ORAS("check", Flags.IncludeReferrers, "--platform", "linux/arm64", srcRef).
				MatchKeyWords("Referrers: 0", "0 failed", note).Exec()

			// Without --platform the index is checked as a whole, so there is no gap.
			out = ORAS("check", Flags.IncludeReferrers, srcRef).
				MatchKeyWords("Referrers: 3", "0 failed").
				MatchErrKeyWords(ma.IndexZOTReferrerStateKey.Digest).Exec().Out.Contents()
			Expect(string(out)).NotTo(ContainSubstring("Note:"))
		})

		It("should fail when the tag is not in the registry", func() {
			ORAS("check", RegistryRef(ZOTHost, ArtifactRepo, InvalidTag)).ExpectFailure().
				MatchErrKeyWords(RegistryErrorPrefix, "failed to resolve").Exec()
		})

		It("should fail when the repository name is invalid", func() {
			ORAS("check", ZOTHost+"/"+InvalidRepo+":"+foobar.Tag).ExpectFailure().
				MatchErrKeyWords("Error:", "invalid reference").Exec()
		})
	})
})
