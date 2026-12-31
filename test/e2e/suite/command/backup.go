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
	"net"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	. "github.com/onsi/ginkgo/v2"
	"github.com/onsi/gomega"
	"github.com/opencontainers/go-digest"
	ocispec "github.com/opencontainers/image-spec/specs-go/v1"

	. "github.com/onsi/gomega"
	"github.com/onsi/gomega/gbytes"
	"github.com/oras-project/oras-go/v3"
	"oras.land/oras/test/e2e/internal/testdata/feature"
	"oras.land/oras/test/e2e/internal/testdata/foobar"
	ma "oras.land/oras/test/e2e/internal/testdata/multi_arch"
	. "oras.land/oras/test/e2e/internal/utils"
	"oras.land/oras/test/e2e/internal/utils/match"
)

func verifyBackupDirectoryStructure(backupPath string) {
	Expect(backupPath).To(BeADirectory())
	Expect(filepath.Join(backupPath, "ingest")).ToNot(BeAnExistingFile())
}

func verifyBackupTarStructure(tarPath string) {
	Expect(tarPath).To(BeAnExistingFile())
	Expect(tarPath).NotTo(BeADirectory())
}

// ociLayoutPath is the flag that reads an OCI layout at a path, taking the
// reference as a separate argument.
const ociLayoutPath = "--oci-layout-path"

// compareBackupRef compares the manifest of srcRef with the manifest stored
// under layoutRef in the backup at layoutPath. Backups store tagged artifacts
// under their full reference (e.g. localhost:5000/repo:v1), which the
// --oci-layout <path>:<tag> form cannot address, so the backup is read with
// --oci-layout-path. layoutRef is a full reference or a digest.
func compareBackupRef(srcRef, layoutPath, layoutRef string) {
	srcManifest := ORAS("manifest", "fetch", srcRef).WithDescription("fetch from source to validate").Exec().Out.Contents()
	dstManifest := ORAS("manifest", "fetch", ociLayoutPath, layoutPath, layoutRef).WithDescription("fetch from destination OCI layout to validate").Exec().Out.Contents()
	Expect(srcManifest).To(Equal(dstManifest))
}

// backupReferrers returns the digests of the referrers of layoutRef in the
// backup at layoutPath.
func backupReferrers(layoutPath, layoutRef string) []string {
	referrers := ORAS("discover", ociLayoutPath, layoutPath, layoutRef, "--format", "go-template={{range .referrers}}{{println .digest}}{{end}}").Exec().Out.Contents()
	return strings.Split(strings.TrimSpace(string(referrers)), "\n")
}

func backupTestRepo(text string) string {
	return fmt.Sprintf("command/backup/%d/%s", GinkgoRandomSeed(), text)
}

// prepareBackupCopyFailureRepo pushes a unique artifact, then deletes its blob.
// Tag resolve still succeeds, and the later copy fails when the blob is fetched.
// The payload is unique so an earlier repository cannot satisfy the copy from
// blobs already stored in the destination. The repository is stored on Host
// because Zot rejects manifests with missing blobs and denies blob deletion.
func prepareBackupCopyFailureRepo(repo string) string {
	workDir := GinkgoT().TempDir()
	payload := []byte("backup copy failure " + repo)
	Expect(os.WriteFile(filepath.Join(workDir, "payload"), payload, 0o600)).To(Succeed())
	ref := RegistryRef(Host, repo, "broken")
	ORAS("push", ref, "payload:application/vnd.oras.backup.test.v1").
		WithWorkDir(workDir).
		Exec()
	ORAS("blob", "delete", RegistryRef(Host, repo, digest.FromBytes(payload).String()), "--force").Exec()
	return ref
}

var _ = Describe("ORAS beginners:", func() {
	When("running backup command", func() {
		It("should show help description with experimental flag", func() {
			out := ORAS("backup", "--help").MatchKeyWords(ExampleDesc).Exec().Out
			gomega.Expect(out).Should(gbytes.Say(regexp.QuoteMeta(feature.Experimental.Mark)))
		})

		It("should fail when no reference provided", func() {
			ORAS("backup").ExpectFailure().MatchErrKeyWords("Error:").Exec()
		})

		It("should fail when no output path provided", func() {
			ORAS("backup", RegistryRef(ZOTHost, ImageRepo, foobar.Tag)).ExpectFailure().
				MatchErrKeyWords("Error:", `required flag(s) "output" not set`).Exec()
		})

		It("should fail when the output path is empty", func() {
			ORAS("backup", RegistryRef(ZOTHost, ImageRepo, foobar.Tag), "-o", "").ExpectFailure().
				MatchErrKeyWords("Error:", `the output path cannot be empty`).Exec()
		})

		It("should fail when source doesn't exist", func() {
			tmpDir := GinkgoT().TempDir()
			defer os.RemoveAll(tmpDir)

			ORAS("backup", "--output", tmpDir, RegistryRef(ZOTHost, ImageRepo, InvalidTag)).ExpectFailure().
				MatchErrKeyWords("Error:", InvalidTag).Exec()
		})

		It("should fail with appropriate error when digest is provided", func() {
			tmpDir := GinkgoT().TempDir()
			outDir := filepath.Join(tmpDir, "digest-reference")

			// Test with a malformed reference
			ORAS("backup", "--output", outDir, "invalid/format@sha256:digest").ExpectFailure().
				MatchErrKeyWords("Error:", "digest references are not supported").Exec()
		})

		It("should fail with appropriate error when invalid tag format provided", func() {
			tmpDir := GinkgoT().TempDir()
			outDir := filepath.Join(tmpDir, "invalid-tag")

			// Test with invalid tag format
			ORAS("backup", "--output", outDir, "localhost:5000/repo:invalid+tag").ExpectFailure().
				MatchErrKeyWords("Error:").Exec()
		})

		It("should fail with appropriate error when tag is provided with digest", func() {
			tmpDir := GinkgoT().TempDir()
			outDir := filepath.Join(tmpDir, "invalid-reference")

			// Test with a malformed reference
			ORAS("backup", "--output", outDir, "invalid/format:v1,@sha256:123abc").ExpectFailure().
				MatchErrKeyWords("Error:", "digest references are not supported").Exec()
		})

		It("should fail if given an invalid value for concurrency", func() {
			tmpDir := GinkgoT().TempDir()
			outDir := filepath.Join(tmpDir, "invalid-concurrency")
			for _, val := range []string{"0", "-1"} {
				ORAS("backup", "--output", outDir, RegistryRef(ZOTHost, ImageRepo, foobar.Tag), "--concurrency", val).
					ExpectFailure().
					MatchErrKeyWords("Error:", "concurrency value should be at least 1").
					Exec()
			}
		})
	})
})

var _ = Describe("ORAS users:", func() {
	When("backing up a single tag", func() {
		It("should successfully backup an image to a directory", func() {
			tmpDir := GinkgoT().TempDir()
			outDir := filepath.Join(tmpDir, "backup-single-tag")
			srcRef := RegistryRef(ZOTHost, ImageRepo, foobar.Tag)
			foobarStates := append(foobar.ImageLayerStateKeys, foobar.ManifestStateKey, foobar.ImageConfigStateKey(oras.MediaTypeUnknownConfig))

			ORAS("backup", "--output", outDir, srcRef).
				MatchStatus(foobarStates, true, len(foobarStates)).
				MatchKeyWords("Successfully backed up 1 tag(s)").
				Exec()

			// Verify backup output structure
			verifyBackupDirectoryStructure(outDir)

			// Verify backed up content
			compareBackupRef(srcRef, outDir, srcRef)
		})

		It("should backup an artifact with its referrers to a directory", func() {
			tmpDir := GinkgoT().TempDir()
			outDir := filepath.Join(tmpDir, "backup-single-tag-referrers")
			srcRef := RegistryRef(ZOTHost, ArtifactRepo, foobar.Tag)
			foobarStates := append(append(foobar.ImageLayerStateKeys, foobar.ManifestStateKey, foobar.ImageReferrerConfigStateKeys[0]), foobar.ImageReferrersStateKeys...)

			ORAS("backup", "--output", outDir, Flags.IncludeReferrers, srcRef).
				MatchStatus(foobarStates, true, len(foobarStates)).
				MatchKeyWords("2 referrer(s)").
				MatchKeyWords("Successfully backed up 1 tag(s)").
				Exec()

			// Verify backup output structure
			verifyBackupDirectoryStructure(outDir)

			// Verify backed up content
			compareBackupRef(srcRef, outDir, srcRef)
			for _, referrerDgst := range backupReferrers(outDir, srcRef) {
				compareBackupRef(RegistryRef(ZOTHost, ArtifactRepo, referrerDgst), outDir, referrerDgst)
			}
		})

		It("should successfully backup a multi-arch artifact to a directory", func() {
			tmpDir := GinkgoT().TempDir()
			outDir := filepath.Join(tmpDir, "backup-multi-arch")
			srcRef := RegistryRef(ZOTHost, ArtifactRepo, ma.Tag)
			stateKeys := ma.IndexStateKeys

			ORAS("backup", "--output", outDir, srcRef).
				MatchStatus(stateKeys, true, len(stateKeys)).
				MatchKeyWords("Successfully backed up 1 tag(s)").
				Exec()

			// Verify backup output structure
			verifyBackupDirectoryStructure(outDir)

			// Verify backed up content
			compareBackupRef(srcRef, outDir, srcRef)
		})

		It("should successfully backup a multi-arch artifact with referrers to a directory", func() {
			tmpDir := GinkgoT().TempDir()
			outDir := filepath.Join(tmpDir, "backup-multi-arch-referrers")
			srcRef := RegistryRef(ZOTHost, ArtifactRepo, ma.Tag)
			stateKeys := append(ma.IndexStateKeys, ma.IndexZOTReferrerStateKey, ma.LinuxAMD64ReferrerConfigStateKey)

			ORAS("backup", "--output", outDir, Flags.IncludeReferrers, srcRef).
				MatchStatus(stateKeys, true, len(stateKeys)).
				MatchKeyWords("3 referrer(s)").
				MatchKeyWords("Successfully backed up 1 tag(s)").
				Exec()

			// Verify backup output structure
			verifyBackupDirectoryStructure(outDir)

			// Verify backed up content
			compareBackupRef(srcRef, outDir, srcRef)
			for _, referrerDgst := range backupReferrers(outDir, srcRef) {
				compareBackupRef(RegistryRef(ZOTHost, ArtifactRepo, referrerDgst), outDir, referrerDgst)
			}
		})

		It("should back up a multi-arch image (itself has no referrers), child images and referrers of the child images, to a directory", func() {
			tag := "v1.3.8"
			srcRef := RegistryRef(ZOTHost, ArtifactRepo, tag)
			tmpDir := GinkgoT().TempDir()
			outDir := filepath.Join(tmpDir, "backup-index-without-referrers")
			stateKeys := []match.StateKey{
				{Digest: "44136fa355b3", Name: "application/vnd.oci.empty.v1+json"},
				{Digest: "01fa0c3558d5", Name: "arm64"},
				{Digest: "2960eae76dd7", Name: "amd64"},
				{Digest: "ab01d6e284e8", Name: "application/vnd.oci.image.manifest.v1+json"},
				{Digest: "6aa11331ce0c", Name: "application/vnd.oci.image.manifest.v1+json"},
				{Digest: "58e0d01dbd27", Name: "signature"},
				{Digest: "ecbd32686867", Name: "referrerimage"},
				{Digest: "02746a135c9e", Name: "sbom"},
				{Digest: "553c18eccc8b", Name: "application/vnd.oci.image.index.v1+json"},
			}

			ORAS("backup", "--output", outDir, Flags.IncludeReferrers, srcRef).
				MatchStatus(stateKeys, true, len(stateKeys)).
				MatchKeyWords("3 referrer(s)").
				MatchKeyWords("Successfully backed up 1 tag(s)").
				Exec()

				// Verify backup output structure
			verifyBackupDirectoryStructure(outDir)

			// Verify backed up content
			// validate that the index is copied
			compareBackupRef(srcRef, outDir, srcRef)
			// validate that the child images are copied
			compareBackupRef(RegistryRef(ZOTHost, ArtifactRepo, "sha256:ab01d6e284e843d51fb5e753904a540f507a62361a5fd7e434e4f27b285ca5c9"), outDir, "sha256:ab01d6e284e843d51fb5e753904a540f507a62361a5fd7e434e4f27b285ca5c9")
			compareBackupRef(RegistryRef(ZOTHost, ArtifactRepo, "sha256:6aa11331ce0c766d6333b60dac98d584d98eea45fa93bbfc9b5bdb915ce3a43f"), outDir, "sha256:6aa11331ce0c766d6333b60dac98d584d98eea45fa93bbfc9b5bdb915ce3a43f")
			// validate that the referrers of the child images are copied
			compareBackupRef(RegistryRef(ZOTHost, ArtifactRepo, "sha256:359bac7f6a262e0f36e83b6b78ee3cc7a0bb8813e04d330328ca7ca9785e1e0b"), outDir, "sha256:359bac7f6a262e0f36e83b6b78ee3cc7a0bb8813e04d330328ca7ca9785e1e0b")
			compareBackupRef(RegistryRef(ZOTHost, ArtifactRepo, "sha256:938419ae89a9947476bbed93abc5eb7abf7d5708be69679fe6cc4b22afe8fdd5"), outDir, "sha256:938419ae89a9947476bbed93abc5eb7abf7d5708be69679fe6cc4b22afe8fdd5")
			compareBackupRef(RegistryRef(ZOTHost, ArtifactRepo, "sha256:20e7d3a6ce087c54238c18a3428853b50cdaf4478a9d00caa8304119b58ae8a9"), outDir, "sha256:20e7d3a6ce087c54238c18a3428853b50cdaf4478a9d00caa8304119b58ae8a9")
		})

		It("should successfully backup an image to tar file", func() {
			tmpDir := GinkgoT().TempDir()
			outTar := filepath.Join(tmpDir, "backup-single-tag.tar")
			srcRef := RegistryRef(ZOTHost, ImageRepo, foobar.Tag)
			foobarStates := append(foobar.ImageLayerStateKeys, foobar.ManifestStateKey, foobar.ImageConfigStateKey(oras.MediaTypeUnknownConfig))

			ORAS("backup", "--output", outTar, srcRef).
				MatchStatus(foobarStates, true, len(foobarStates)).
				Exec()

			// Verify backup structure
			verifyBackupTarStructure(outTar)

			// Verify backed up content
			compareBackupRef(srcRef, outTar, srcRef)
		})

		It("should successfully backup an image to tar file (case insensitive)", func() {
			tmpDir := GinkgoT().TempDir()
			outTar := filepath.Join(tmpDir, "backup-single-tag.tAr")
			srcRef := RegistryRef(ZOTHost, ImageRepo, foobar.Tag)
			foobarStates := append(foobar.ImageLayerStateKeys, foobar.ManifestStateKey, foobar.ImageConfigStateKey(oras.MediaTypeUnknownConfig))

			ORAS("backup", "--output", outTar, srcRef).
				MatchStatus(foobarStates, true, len(foobarStates)).
				Exec()

			// Verify backup structure
			verifyBackupTarStructure(outTar)

			// Verify backed up content
			compareBackupRef(srcRef, outTar, srcRef)
		})
	})

	When("backing up multiple tags", func() {
		It("should backup all specified tags", func() {
			tmpDir := GinkgoT().TempDir()
			outDir := filepath.Join(tmpDir, "backup-multiple-tags")
			srcTags := []string{foobar.Tag, ma.Tag}
			srcRefs := fmt.Sprintf("%s/%s:%s", ZOTHost, ArtifactRepo, strings.Join(srcTags, ","))
			// foobar state keys
			stateKeys := append(foobar.ImageLayerStateKeys, foobar.ManifestStateKey)
			// ma state keys
			stateKeys = append(stateKeys, ma.IndexStateKeys...)

			// Specify multiple tags in format: repo:tag1,tag2
			ORAS("backup", "--output", outDir, srcRefs).
				MatchStatus(stateKeys, true, len(stateKeys)).
				MatchKeyWords("Successfully backed up 2 tag(s)").
				Exec()

			// Verify backup output structure
			verifyBackupDirectoryStructure(outDir)

			// Verify backed up content
			for _, tag := range srcTags {
				srcRef := RegistryRef(ZOTHost, ArtifactRepo, tag)
				compareBackupRef(srcRef, outDir, srcRef)
			}
		})

		It("should backup all specified tags with referrers", func() {
			tmpDir := GinkgoT().TempDir()
			outDir := filepath.Join(tmpDir, "backup-multiple-tags-referrers")
			srcTags := []string{foobar.Tag, ma.Tag}
			srcRefs := fmt.Sprintf("%s/%s:%s", ZOTHost, ArtifactRepo, strings.Join(srcTags, ","))
			// foobar state keys
			foobarStateKeys := append(append(foobar.ImageLayerStateKeys, foobar.ManifestStateKey, foobar.ImageReferrerConfigStateKeys[0]), foobar.ImageReferrersStateKeys...)
			// ma state keys
			maStateKeys := append(ma.IndexStateKeys, ma.IndexZOTReferrerStateKey, ma.LinuxAMD64ReferrerConfigStateKey)
			// combined state keys
			stateKeys := append(foobarStateKeys, maStateKeys...)

			ORAS("backup", "--output", outDir, Flags.IncludeReferrers, srcRefs).
				MatchStatus(stateKeys, true, len(stateKeys)).
				MatchKeyWords("Successfully backed up 2 tag(s)").
				Exec()

			// Verify backup output structure
			verifyBackupDirectoryStructure(outDir)

			// Verify backed up content
			for _, tag := range srcTags {
				srcRef := RegistryRef(ZOTHost, ArtifactRepo, tag)
				compareBackupRef(srcRef, outDir, srcRef)
				for _, referrerDgst := range backupReferrers(outDir, srcRef) {
					compareBackupRef(RegistryRef(ZOTHost, ArtifactRepo, referrerDgst), outDir, referrerDgst)
				}
			}
		})

		It("should auto-discover and back up all tags when no tag is specified", func() {
			tmpDir := GinkgoT().TempDir()
			outDir := filepath.Join(tmpDir, "backup-discovered-tags")
			srcTags := []string{foobar.Tag, ma.Tag}
			// foobar state keys
			stateKeys := append(foobar.ImageLayerStateKeys, foobar.ManifestStateKey)
			// ma state keys
			stateKeys = append(stateKeys, ma.IndexStateKeys...)

			// prepare test repo
			testRepo := backupTestRepo("backup-discovered-tags")
			for _, tag := range srcTags {
				prepare(RegistryRef(ZOTHost, ArtifactRepo, tag), RegistryRef(ZOTHost, testRepo, tag))
			}

			// test
			srcRefs := fmt.Sprintf("%s/%s", ZOTHost, testRepo)
			ORAS("backup", "--output", outDir, srcRefs).
				MatchStatus(stateKeys, true, len(stateKeys)).
				MatchKeyWords("Successfully backed up 2 tag(s)").
				Exec()

			// Verify backup output structure
			verifyBackupDirectoryStructure(outDir)

			// Verify backed up content
			for _, tag := range srcTags {
				compareBackupRef(RegistryRef(ZOTHost, ArtifactRepo, tag), outDir, RegistryRef(ZOTHost, testRepo, tag))
			}
		})

		It("should auto-discover and backup all tags with referrers when no tag is specified", func() {
			tmpDir := GinkgoT().TempDir()
			outDir := filepath.Join(tmpDir, "backup-discovered-tags-referrers")
			srcTags := []string{foobar.Tag, ma.Tag}
			// foobar state keys
			foobarStateKeys := append(append(foobar.ImageLayerStateKeys, foobar.ManifestStateKey, foobar.ImageReferrerConfigStateKeys[0]), foobar.ImageReferrersStateKeys...)
			// ma state keys
			maStateKeys := append(ma.IndexStateKeys, ma.IndexZOTReferrerStateKey, ma.LinuxAMD64ReferrerConfigStateKey)
			// combined state keys
			stateKeys := append(foobarStateKeys, maStateKeys...)

			// prepare test repo
			testRepo := backupTestRepo("backup-discovered-tags-referrers")
			for _, tag := range srcTags {
				ORAS("cp", RegistryRef(ZOTHost, ArtifactRepo, tag), RegistryRef(ZOTHost, testRepo, tag), "--include-referrers").
					WithDescription("copying tag to test repo").
					Exec()
			}

			srcRefs := fmt.Sprintf("%s/%s", ZOTHost, testRepo)
			ORAS("backup", "--output", outDir, Flags.IncludeReferrers, srcRefs).
				MatchStatus(stateKeys, true, len(stateKeys)).
				MatchKeyWords("Successfully backed up 2 tag(s)").
				Exec()

			// Verify backup output structure
			verifyBackupDirectoryStructure(outDir)

			// Verify backed up content
			for _, tag := range srcTags {
				srcRef := RegistryRef(ZOTHost, ArtifactRepo, tag)
				layoutRef := RegistryRef(ZOTHost, testRepo, tag)
				compareBackupRef(srcRef, outDir, layoutRef)
				for _, referrerDgst := range backupReferrers(outDir, layoutRef) {
					compareBackupRef(RegistryRef(ZOTHost, ArtifactRepo, referrerDgst), outDir, referrerDgst)
				}
			}
		})
	})

	When("backing up with --platform", func() {
		maArm64Digest := ma.LinuxARM64.Digest.String()

		It("should back up only the matching manifest of a multi-arch artifact", func() {
			outDir := filepath.Join(GinkgoT().TempDir(), "backup-platform")
			srcRef := RegistryRef(ZOTHost, ArtifactRepo, ma.Tag)

			session := ORAS("backup", "--output", outDir, "--platform", "linux/amd64", srcRef).
				MatchKeyWords("Successfully backed up 1 tag(s)").
				Exec()
			// without --include-referrers, the index's referrers are neither listed nor warned about
			Expect(string(session.Err.Contents())).NotTo(ContainSubstring("multi-platform index"))

			verifyBackupDirectoryStructure(outDir)
			// the stored tag points at the linux/amd64 manifest, not the index
			stored := ORAS("manifest", "fetch", ociLayoutPath, outDir, srcRef).Exec().Out.Contents()
			Expect(string(stored)).To(Equal(ma.LinuxAMD64Manifest))
			ORAS("manifest", "fetch", ociLayoutPath, outDir, ma.Digest).ExpectFailure().Exec()
		})

		It("should back up the referrers of the matching manifest only", func() {
			outDir := filepath.Join(GinkgoT().TempDir(), "backup-platform-referrers")
			srcRef := RegistryRef(ZOTHost, ArtifactRepo, ma.Tag)

			ORAS("backup", "--output", outDir, "--platform", "linux/amd64", Flags.IncludeReferrers, srcRef).
				MatchKeyWords("Successfully backed up 1 tag(s)").
				MatchErrKeyWords("referrer(s)", "of the multi-platform index are not backed up with --platform", ma.LinuxAMD64.Digest.String()).
				Exec()

			verifyBackupDirectoryStructure(outDir)
			compareBackupRef(RegistryRef(ZOTHost, ArtifactRepo, ma.LinuxAMD64Referrer.Digest.String()), outDir, ma.LinuxAMD64Referrer.Digest.String())
			// referrers of the index are not kept
			ORAS("manifest", "fetch", ociLayoutPath, outDir, ma.IndexReferrerDigest).ExpectFailure().Exec()
		})

		It("should fail when a named tag has no manifest for the platform", func() {
			outDir := filepath.Join(GinkgoT().TempDir(), "backup-platform-mismatch")
			srcRef := RegistryRef(ZOTHost, ArtifactRepo, ma.Tag)

			ORAS("backup", "--output", outDir, "--platform", "linux/s390x", srcRef).
				ExpectFailure().
				MatchErrKeyWords("no manifest for the requested platform").
				Exec()
		})

		It("should back up an artifact without a platform in full", func() {
			outDir := filepath.Join(GinkgoT().TempDir(), "backup-platform-artifact")
			srcRef := RegistryRef(ZOTHost, ArtifactRepo, foobar.Tag)

			ORAS("backup", "--output", outDir, "--platform", "linux/amd64", srcRef).
				MatchKeyWords("Successfully backed up 1 tag(s)").
				Exec()

			verifyBackupDirectoryStructure(outDir)
			compareBackupRef(srcRef, outDir, srcRef)
		})

		It("should back up a whole repository with images and artifacts", func() {
			testRepo := backupTestRepo("backup-platform-repo")
			for _, tag := range []string{foobar.Tag, ma.Tag} {
				prepare(RegistryRef(ZOTHost, ArtifactRepo, tag), RegistryRef(ZOTHost, testRepo, tag))
			}
			srcRepo := fmt.Sprintf("%s/%s", ZOTHost, testRepo)

			By("keeping the matching manifest of the image and the artifact in full")
			outDir := filepath.Join(GinkgoT().TempDir(), "backup-platform-repo")
			ORAS("backup", "--output", outDir, "--platform", "linux/arm64", srcRepo).
				MatchKeyWords("Successfully backed up 2 tag(s)").
				Exec()
			compareBackupRef(RegistryRef(ZOTHost, ArtifactRepo, foobar.Tag), outDir, RegistryRef(ZOTHost, testRepo, foobar.Tag))
			compareBackupRef(RegistryRef(ZOTHost, ArtifactRepo, maArm64Digest), outDir, RegistryRef(ZOTHost, testRepo, ma.Tag))

			By("skipping the image when it has no manifest for the platform")
			outDir = filepath.Join(GinkgoT().TempDir(), "backup-platform-repo-skip")
			ORAS("backup", "--output", outDir, "--platform", "linux/s390x", srcRepo).
				MatchKeyWords("Successfully backed up 1 tag(s)").
				MatchErrKeyWords("skipping tag", ma.Tag).
				Exec()
			compareBackupRef(RegistryRef(ZOTHost, ArtifactRepo, foobar.Tag), outDir, RegistryRef(ZOTHost, testRepo, foobar.Tag))
		})

		It("should restore what it backed up", func() {
			backupDir := filepath.Join(GinkgoT().TempDir(), "backup-platform-round-trip")
			ORAS("backup", "--output", backupDir, "--platform", "linux/amd64", RegistryRef(ZOTHost, ArtifactRepo, ma.Tag)).Exec()

			testRepo := backupTestRepo("restore-platform")
			ORAS("restore", "--input", backupDir, Flags.IncludeReferrers+"=false", fmt.Sprintf("%s/%s", ZOTHost, testRepo)).Exec()

			// the backup records the source repository, which is restored under the target
			restored := ORAS("manifest", "fetch", RegistryRef(ZOTHost, testRepo+"/"+ArtifactRepo, ma.Tag)).Exec().Out.Contents()
			Expect(string(restored)).To(Equal(ma.LinuxAMD64Manifest))
		})

		It("should back up and restore two platforms as a filtered index", func() {
			backupDir := filepath.Join(GinkgoT().TempDir(), "backup-platforms-round-trip")
			srcRef := RegistryRef(ZOTHost, ArtifactRepo, ma.Tag)
			ORAS("backup", "--output", backupDir, "--platform", "linux/amd64,linux/arm64", srcRef).
				MatchKeyWords("Successfully backed up 1 tag(s)").
				Exec()
			verifyBackupDirectoryStructure(backupDir)

			testRepo := backupTestRepo("restore-platforms")
			ORAS("restore", "--input", backupDir, Flags.IncludeReferrers+"=false", fmt.Sprintf("%s/%s", ZOTHost, testRepo)).Exec()

			restored := ORAS("manifest", "fetch", RegistryRef(ZOTHost, testRepo+"/"+ArtifactRepo, ma.Tag)).Exec().Out.Contents()
			var index ocispec.Index
			Expect(json.Unmarshal(restored, &index)).ShouldNot(HaveOccurred())
			Expect(index.Manifests).To(HaveLen(2))
			Expect(index.Manifests[0].Digest).To(Equal(ma.LinuxAMD64.Digest))
			Expect(index.Manifests[1].Digest).To(Equal(ma.LinuxARM64.Digest))
		})

		It("should warn when restore replaces a multi-arch tag with a platform manifest", func() {
			backupDir := filepath.Join(GinkgoT().TempDir(), "backup-platform-warning")
			srcRef := RegistryRef(ZOTHost, ArtifactRepo, ma.Tag)
			ORAS("backup", "--output", backupDir, "--platform", "linux/amd64", srcRef).Exec()

			testRepo := backupTestRepo("restore-platform-warning")
			restoredRef := RegistryRef(ZOTHost, testRepo+"/"+ArtifactRepo, ma.Tag)
			prepare(srcRef, restoredRef)

			ORAS("restore", "--input", backupDir, Flags.IncludeReferrers+"=false", fmt.Sprintf("%s/%s", ZOTHost, testRepo)).
				MatchErrKeyWords("currently points to multi-platform index", ma.Digest, "restoring replaces it with a single-platform manifest").
				Exec()

			restored := ORAS("manifest", "fetch", restoredRef).Exec().Out.Contents()
			Expect(string(restored)).To(Equal(ma.LinuxAMD64Manifest))
		})
	})

	When("using registries.conf referrers-api", func() {
		It("should backup using referrers API with referrers-api supported", func() {
			WriteE2ERegistriesDropIn("oras-e2e-referrers-api.conf", E2ERegistryDropIn(ZOTHost, `referrers-api = "supported"`))
			tmpDir := GinkgoT().TempDir()
			outDir := filepath.Join(tmpDir, "backup-referrers-api")
			srcRef := RegistryRef(ZOTHost, ArtifactRepo, foobar.Tag)

			ORAS("backup", "--output", outDir, Flags.IncludeReferrers, srcRef).
				MatchKeyWords("2 referrer(s)").
				Exec()

			// Verify backup output structure
			verifyBackupDirectoryStructure(outDir)

			// Verify backed up content
			compareBackupRef(srcRef, outDir, srcRef)
			for _, referrerDgst := range backupReferrers(outDir, srcRef) {
				compareBackupRef(RegistryRef(ZOTHost, ArtifactRepo, referrerDgst), outDir, referrerDgst)
			}
		})

		It("should backup using tag schema with referrers-api unsupported", func() {
			WriteE2ERegistriesDropIn("oras-e2e-referrers-tag.conf", E2ERegistryDropIn(FallbackHost, `referrers-api = "unsupported"`))
			tmpDir := GinkgoT().TempDir()
			outDir := filepath.Join(tmpDir, "backup-referrers-tag")
			srcRef := RegistryRef(FallbackHost, ArtifactRepo, foobar.Tag)

			ORAS("backup", "--output", outDir, Flags.IncludeReferrers, srcRef).
				MatchKeyWords("2 referrer(s)").
				Exec()

			// Verify backup output structure
			verifyBackupDirectoryStructure(outDir)

			// Verify backed up content
			compareBackupRef(srcRef, outDir, srcRef)
			for _, referrerDgst := range backupReferrers(outDir, srcRef) {
				compareBackupRef(RegistryRef(ZOTHost, ArtifactRepo, referrerDgst), outDir, referrerDgst)
			}
		})
	})

	When("using --concurrency flag", func() {
		It("should successfully backup with custom concurrency level", func() {
			tmpDir := GinkgoT().TempDir()
			outDir := filepath.Join(tmpDir, "concurrency")
			src := RegistryRef(ZOTHost, ImageRepo, ma.Tag)

			stateKeys := ma.IndexStateKeys

			ORAS("backup", "--output", outDir, "--concurrency", "1", src).
				MatchStatus(stateKeys, true, len(stateKeys)).
				Exec()

			// Verify directory structure was created correctly
			verifyBackupDirectoryStructure(outDir)
			// Verify backed up content
			compareBackupRef(src, outDir, src)
		})
	})

	When("using --dry-run", func() {
		It("should report the tags and referrers without writing the output", func() {
			for _, name := range []string{"dry-run", "dry-run.tar"} {
				output := filepath.Join(GinkgoT().TempDir(), name)
				srcRef := RegistryRef(ZOTHost, ArtifactRepo, foobar.Tag)

				ORAS("backup", "--output", output, "--dry-run", Flags.IncludeReferrers, srcRef).
					MatchKeyWords("Dry run: would pull tag", "with 2 referrer(s)", "Estimated backup size:", "Dry run complete: 1 tag(s)", "(no data written)").
					Exec()

				// Verify the output was not created
				_, err := os.Stat(output)
				Expect(os.IsNotExist(err)).To(BeTrue(), "dry run created %s", output)
			}
		})

		It("should report the referrers of a multi-arch artifact and its child images as a backup does", func() {
			output := filepath.Join(GinkgoT().TempDir(), "dry-run-multi-arch")
			srcRef := RegistryRef(ZOTHost, ArtifactRepo, ma.Tag)

			ORAS("backup", "--output", output, "--dry-run", Flags.IncludeReferrers, srcRef).
				MatchKeyWords("with 3 referrer(s)", "Dry run complete: 1 tag(s)").
				Exec()

			_, err := os.Stat(output)
			Expect(os.IsNotExist(err)).To(BeTrue(), "dry run created %s", output)
		})

		It("should fail when a tag does not exist", func() {
			output := filepath.Join(GinkgoT().TempDir(), "dry-run-missing")
			ORAS("backup", "--output", output, "--dry-run", RegistryRef(ZOTHost, ArtifactRepo, InvalidTag)).ExpectFailure().
				MatchErrKeyWords("Error:", InvalidTag).
				Exec()

			_, err := os.Stat(output)
			Expect(os.IsNotExist(err)).To(BeTrue(), "dry run created %s", output)
		})
	})

	When("verifying the reference annotation", func() {
		It("should store the full reference in org.opencontainers.image.ref.name", func() {
			tmpDir := GinkgoT().TempDir()
			outDir := filepath.Join(tmpDir, "backup-full-reference")
			repo := backupTestRepo("full-reference")
			tag := "v1.0"
			srcRef := RegistryRef(ZOTHost, repo, tag)

			prepare(RegistryRef(ZOTHost, ArtifactRepo, foobar.Tag), srcRef)

			ORAS("backup", "--output", outDir, srcRef).Exec()

			verifyBackupDirectoryStructure(outDir)

			// Read and verify index.json annotations
			indexPath := filepath.Join(outDir, "index.json")
			indexBytes, err := os.ReadFile(indexPath)
			Expect(err).ToNot(HaveOccurred())

			var index ocispec.Index
			err = json.Unmarshal(indexBytes, &index)
			Expect(err).ToNot(HaveOccurred())
			Expect(index.Manifests).ToNot(BeEmpty())

			// Verify the full reference is stored in ref.name and no title is set
			annotations := index.Manifests[0].Annotations
			expectedFullRef := fmt.Sprintf("%s/%s:%s", ZOTHost, repo, tag)
			Expect(annotations[ocispec.AnnotationRefName]).To(Equal(expectedFullRef))
			Expect(annotations).ToNot(HaveKey(ocispec.AnnotationTitle))
		})
	})

	When("backing up several repositories", func() {
		It("should back up several repositories into one output and restore them", func() {
			// two repositories holding the same image, so they share all their blobs
			srcRef := RegistryRef(ZOTHost, ImageRepo, foobar.Tag)
			repoA, repoB := backupTestRepo("multi-repo-a"), backupTestRepo("multi-repo-b")
			ORAS("cp", srcRef, RegistryRef(ZOTHost, repoA, foobar.Tag)).Exec()
			ORAS("cp", srcRef, RegistryRef(ZOTHost, repoB, foobar.Tag)).Exec()

			tmpDir := GinkgoT().TempDir()
			singleDir := filepath.Join(tmpDir, "backup-single-repo")
			ORAS("backup", "--output", singleDir, RegistryRef(ZOTHost, repoA, foobar.Tag)).Exec()
			multiDir := filepath.Join(tmpDir, "backup-multi-repo")
			ORAS("backup", "--output", multiDir, RegistryRef(ZOTHost, repoA, foobar.Tag), fmt.Sprintf("%s/%s", ZOTHost, repoB)).
				MatchKeyWords("Backing up 2 repositories", "[1/2]", "[2/2]", "Successfully backed up 2 tag(s) from 2 repository(ies)").
				Exec()

			// both full references are stored, and the shared blobs are stored once
			verifyBackupDirectoryStructure(multiDir)
			compareBackupRef(srcRef, multiDir, RegistryRef(ZOTHost, repoA, foobar.Tag))
			compareBackupRef(srcRef, multiDir, RegistryRef(ZOTHost, repoB, foobar.Tag))
			singleBlobs, err := os.ReadDir(filepath.Join(singleDir, "blobs", "sha256"))
			Expect(err).ToNot(HaveOccurred())
			multiBlobs, err := os.ReadDir(filepath.Join(multiDir, "blobs", "sha256"))
			Expect(err).ToNot(HaveOccurred())
			Expect(multiBlobs).To(HaveLen(len(singleBlobs)))

			// restore every repository
			dstRepo := backupTestRepo("multi-repo-restore")
			ORAS("restore", "--input", multiDir, fmt.Sprintf("%s/%s", ZOTHost, dstRepo)).
				MatchKeyWords("Successfully restored 2 tag(s)").
				Exec()
			CompareRef(srcRef, RegistryRef(ZOTHost, dstRepo+"/"+repoA, foobar.Tag))
			CompareRef(srcRef, RegistryRef(ZOTHost, dstRepo+"/"+repoB, foobar.Tag))

			// restore only one repository with --include
			includeRepo := backupTestRepo("multi-repo-restore-include")
			ORAS("restore", "--input", multiDir, "--include", repoA, fmt.Sprintf("%s/%s", ZOTHost, includeRepo)).
				MatchKeyWords("Selected 1 of 2 tag(s)", "Successfully restored 1 tag(s)").
				Exec()
			CompareRef(srcRef, RegistryRef(ZOTHost, includeRepo+"/"+repoA, foobar.Tag))
			ORAS("manifest", "fetch", RegistryRef(ZOTHost, includeRepo+"/"+repoB, foobar.Tag)).
				ExpectFailure().
				MatchErrKeyWords("Error response from registry:", "not found").
				Exec()
		})

		It("should fail before copying when a later repository tag cannot be resolved", func() {
			srcRef := RegistryRef(ZOTHost, ImageRepo, foobar.Tag)
			repoA := backupTestRepo("partial-a")
			ORAS("cp", srcRef, RegistryRef(ZOTHost, repoA, foobar.Tag)).Exec()

			outDir := filepath.Join(GinkgoT().TempDir(), "backup-partial")
			missing := RegistryRef(ZOTHost, backupTestRepo("partial-missing"), InvalidTag)
			ORAS("backup", "--output", outDir, RegistryRef(ZOTHost, repoA, foobar.Tag), missing).
				ExpectFailure().
				MatchKeyWords("Backup failed", repoA, "not backed up").
				MatchErrKeyWords("Error:", InvalidTag).
				Exec()

			ORAS("manifest", "fetch", ociLayoutPath, outDir, RegistryRef(ZOTHost, repoA, foobar.Tag)).
				ExpectFailure().
				Exec()
		})

		It("should keep a partial backup when a later repository fails", func() {
			srcRef := RegistryRef(ZOTHost, ImageRepo, foobar.Tag)
			repoA := backupTestRepo("partial-copy-a")
			repoB := backupTestRepo("partial-copy-b")
			ORAS("cp", srcRef, RegistryRef(ZOTHost, repoA, foobar.Tag)).Exec()
			broken := prepareBackupCopyFailureRepo(repoB)

			outDir := filepath.Join(GinkgoT().TempDir(), "backup-partial-copy")
			ORAS("backup", "--output", outDir, RegistryRef(ZOTHost, repoA, foobar.Tag), broken).
				ExpectFailure().
				MatchKeyWords("Partial backup created", repoA, "backed up successfully", repoB).
				MatchErrKeyWords("Error:").
				Exec()

			verifyBackupDirectoryStructure(outDir)
			compareBackupRef(srcRef, outDir, RegistryRef(ZOTHost, repoA, foobar.Tag))
		})

		It("should keep an existing tar archive when a later repository tag cannot be resolved", func() {
			srcRef := RegistryRef(ZOTHost, ImageRepo, foobar.Tag)
			repoA := backupTestRepo("partial-tar-a")
			ORAS("cp", srcRef, RegistryRef(ZOTHost, repoA, foobar.Tag)).Exec()

			outTar := filepath.Join(GinkgoT().TempDir(), "backup-partial.tar")
			ORAS("backup", "--output", outTar, RegistryRef(ZOTHost, repoA, foobar.Tag)).Exec()
			before, err := os.ReadFile(outTar)
			Expect(err).ToNot(HaveOccurred())

			missing := RegistryRef(ZOTHost, backupTestRepo("partial-tar-missing"), InvalidTag)
			ORAS("backup", "--output", outTar, RegistryRef(ZOTHost, repoA, foobar.Tag), missing).
				ExpectFailure().
				MatchKeyWords("Backup failed", repoA, "not backed up").
				MatchErrKeyWords("Error:", InvalidTag).
				Exec()

			after, err := os.ReadFile(outTar)
			Expect(err).ToNot(HaveOccurred())
			Expect(after).To(Equal(before))
			compareBackupRef(srcRef, outTar, RegistryRef(ZOTHost, repoA, foobar.Tag))
		})

		It("should keep an existing tar archive when a later repository fails", func() {
			srcRef := RegistryRef(ZOTHost, ImageRepo, foobar.Tag)
			repoA := backupTestRepo("partial-tar-copy-a")
			ORAS("cp", srcRef, RegistryRef(ZOTHost, repoA, foobar.Tag)).Exec()

			outTar := filepath.Join(GinkgoT().TempDir(), "backup-partial-copy.tar")
			ORAS("backup", "--output", outTar, RegistryRef(ZOTHost, repoA, foobar.Tag)).Exec()
			before, err := os.ReadFile(outTar)
			Expect(err).ToNot(HaveOccurred())

			repoB := backupTestRepo("partial-tar-copy-b")
			broken := prepareBackupCopyFailureRepo(repoB)
			ORAS("backup", "--output", outTar, RegistryRef(ZOTHost, repoA, foobar.Tag), broken).
				ExpectFailure().
				MatchKeyWords("Partial backup not written", repoA, "backed up successfully", repoB).
				MatchErrKeyWords("Error:").
				Exec()

			after, err := os.ReadFile(outTar)
			Expect(err).ToNot(HaveOccurred())
			Expect(after).To(Equal(before))
			compareBackupRef(srcRef, outTar, RegistryRef(ZOTHost, repoA, foobar.Tag))
		})

		It("should back up several repositories with their own referrers", func() {
			repoA := backupTestRepo("multi-ref-a")
			repoB := backupTestRepo("multi-ref-b")
			src := RegistryRef(ZOTHost, ImageRepo, foobar.Tag)
			refA := RegistryRef(ZOTHost, repoA, foobar.Tag)
			refB := RegistryRef(ZOTHost, repoB, foobar.Tag)
			ORAS("cp", src, refA).Exec()
			ORAS("cp", src, refB).Exec()
			tempDir := PrepareTempFiles()
			ORAS("attach", "--artifact-type", "application/vnd.example.sig", refA, fmt.Sprintf("%s:%s", foobar.AttachFileName, foobar.AttachFileMedia)).
				WithWorkDir(tempDir).Exec()

			outDir := filepath.Join(GinkgoT().TempDir(), "backup-multi-repo-referrers")
			ORAS("backup", "--output", outDir, Flags.IncludeReferrers, refA, refB).
				MatchKeyWords("Successfully backed up 2 tag(s)", repoA, repoB, "with 1 referrer(s)", "with 0 referrer(s)").
				Exec()

			dstRepo := backupTestRepo("multi-ref-restore")
			ORAS("restore", "--input", outDir, fmt.Sprintf("%s/%s", ZOTHost, dstRepo)).
				MatchKeyWords("Successfully restored 2 tag(s)", refA+" to ", "with 1 referrer(s)", refB+" to ", "with 0 referrer(s)").
				Exec()
			restoredA := RegistryRef(ZOTHost, dstRepo+"/"+repoA, foobar.Tag)
			restoredB := RegistryRef(ZOTHost, dstRepo+"/"+repoB, foobar.Tag)
			discover := func(ref string) string {
				return strings.TrimSpace(string(ORAS("discover", ref, "--format", "go-template={{len .referrers}}").Exec().Out.Contents()))
			}
			Expect(discover(restoredA)).To(Equal("1"))
			Expect(discover(restoredB)).To(Equal("0"))
		})

		It("should restore a referrer shared by several repositories into each of them", func() {
			repoA := backupTestRepo("multi-shared-ref-a")
			repoB := backupTestRepo("multi-shared-ref-b")
			refA := RegistryRef(ZOTHost, repoA, foobar.Tag)
			refB := RegistryRef(ZOTHost, repoB, foobar.Tag)
			ORAS("cp", RegistryRef(ZOTHost, ImageRepo, foobar.Tag), refA).Exec()
			tempDir := PrepareTempFiles()
			ORAS("attach", "--artifact-type", "application/vnd.example.sig", refA, fmt.Sprintf("%s:%s", foobar.AttachFileName, foobar.AttachFileMedia)).
				WithWorkDir(tempDir).Exec()
			// copy the image with its referrer, so both repositories hold the same referrer
			ORAS("cp", Flags.IncludeReferrers, refA, refB).Exec()

			outDir := filepath.Join(GinkgoT().TempDir(), "backup-multi-repo-shared-referrer")
			ORAS("backup", "--output", outDir, Flags.IncludeReferrers, refA, refB).
				MatchKeyWords(repoA, repoB, "with 1 referrer(s)").
				Exec()

			dstRepo := backupTestRepo("multi-shared-ref-restore")
			ORAS("restore", "--input", outDir, fmt.Sprintf("%s/%s", ZOTHost, dstRepo)).
				MatchKeyWords("Successfully restored 2 tag(s)").
				Exec()
			referrers := func(ref string) []string {
				return strings.Fields(string(ORAS("discover", ref, "--format", "go-template={{range .referrers}}{{println .digest}}{{end}}").Exec().Out.Contents()))
			}
			wantReferrers := referrers(refA)
			Expect(wantReferrers).To(HaveLen(1))
			for _, repo := range []string{repoA, repoB} {
				restored := dstRepo + "/" + repo
				Expect(referrers(RegistryRef(ZOTHost, restored, foobar.Tag))).To(Equal(wantReferrers))
				// the registry has the Referrers API, so the referrer lists are not pushed as tags
				tags := ORAS("repo", "tags", fmt.Sprintf("%s/%s", ZOTHost, restored)).Exec().Out.Contents()
				Expect(strings.Fields(string(tags))).To(Equal([]string{foobar.Tag}))
			}
		})

		It("should keep a referrer of a referrer with its repository", func() {
			repoA := backupTestRepo("multi-nested-ref-a")
			repoB := backupTestRepo("multi-nested-ref-b")
			src := RegistryRef(ZOTHost, ImageRepo, foobar.Tag)
			refA := RegistryRef(ZOTHost, repoA, foobar.Tag)
			refB := RegistryRef(ZOTHost, repoB, foobar.Tag)
			ORAS("cp", src, refA).Exec()
			ORAS("cp", src, refB).Exec()
			// a signature on an SBOM of the image, in repository A only
			tempDir := PrepareTempFiles()
			sbomDigest := strings.TrimSpace(string(ORAS("attach", "--artifact-type", "application/vnd.example.sbom", refA, fmt.Sprintf("%s:%s", foobar.AttachFileName, foobar.AttachFileMedia), "--format", "go-template={{.digest}}").
				WithWorkDir(tempDir).Exec().Out.Contents()))
			ORAS("attach", "--artifact-type", "application/vnd.example.sig", RegistryRef(ZOTHost, repoA, sbomDigest), fmt.Sprintf("%s:%s", foobar.AttachFileName, foobar.AttachFileMedia)).
				WithWorkDir(tempDir).Exec()

			outDir := filepath.Join(GinkgoT().TempDir(), "backup-multi-repo-nested-referrers")
			ORAS("backup", "--output", outDir, Flags.IncludeReferrers, refA, refB).
				MatchKeyWords(repoA, repoB, "with 2 referrer(s)", "with 0 referrer(s)").
				Exec()

			dstRepo := backupTestRepo("multi-nested-ref-restore")
			ORAS("restore", "--input", outDir, fmt.Sprintf("%s/%s", ZOTHost, dstRepo)).
				MatchKeyWords("Successfully restored 2 tag(s)", "with 2 referrer(s)", "with 0 referrer(s)").
				Exec()
			discover := func(ref string) string {
				return strings.TrimSpace(string(ORAS("discover", ref, "--format", "go-template={{len .referrers}}").Exec().Out.Contents()))
			}
			// both levels are restored into A only
			Expect(discover(RegistryRef(ZOTHost, dstRepo+"/"+repoA, foobar.Tag))).To(Equal("1"))
			Expect(discover(RegistryRef(ZOTHost, dstRepo+"/"+repoA, sbomDigest))).To(Equal("1"))
			Expect(discover(RegistryRef(ZOTHost, dstRepo+"/"+repoB, foobar.Tag))).To(Equal("0"))
		})

		It("should back up repositories from more than one registry", func() {
			outDir := filepath.Join(GinkgoT().TempDir(), "backup-multi-registry")
			zotRef := RegistryRef(ZOTHost, ImageRepo, foobar.Tag)
			fallbackRef := RegistryRef(FallbackHost, ArtifactRepo, foobar.Tag)
			ORAS("backup", "--output", outDir, zotRef, fallbackRef).
				MatchKeyWords("Backing up 2 repositories", "Repository complete").
				Exec()
			verifyBackupDirectoryStructure(outDir)
			compareBackupRef(zotRef, outDir, zotRef)
			compareBackupRef(fallbackRef, outDir, fallbackRef)
		})

		It("should reject removed global registry flags", func() {
			ORAS("backup", "--output", filepath.Join(GinkgoT().TempDir(), "removed-flag"), "--plain-http", RegistryRef(ZOTHost, ImageRepo, foobar.Tag)).
				ExpectFailure().
				MatchErrKeyWords("Error:", "oras login", "--registry-config", "registries.conf").
				Exec()
		})

		It("should back up from an HTTP registry marked insecure in registries.conf", func() {
			aliasHost := "oras-e2e-http.example:5000"
			WriteE2ERegistriesDropIn("oras-e2e-insecure-http.conf", fmt.Sprintf("[[registry]]\nlocation = %q\ninsecure = true\n", aliasHost))
			hostname, port, err := net.SplitHostPort(ZOTHost)
			Expect(err).NotTo(HaveOccurred())
			addrs, err := net.LookupIP(hostname)
			Expect(err).NotTo(HaveOccurred())
			var ip string
			for _, addr := range addrs {
				if v4 := addr.To4(); v4 != nil {
					ip = v4.String()
					break
				}
			}
			Expect(ip).NotTo(BeEmpty())
			resolve := fmt.Sprintf("%s:%s:%s", aliasHost, ip, port)

			ORAS("login", aliasHost, "-u", Username, "-p", Password, "--plain-http", "--resolve", resolve).Exec()

			tmpDir := GinkgoT().TempDir()
			outDir := filepath.Join(tmpDir, "backup-insecure-http")
			srcRef := RegistryRef(ZOTHost, ImageRepo, foobar.Tag)
			aliasRef := RegistryRef(aliasHost, ImageRepo, foobar.Tag)
			ORAS("backup", "--output", outDir, "--resolve", resolve, aliasRef).
				Exec()
			verifyBackupDirectoryStructure(outDir)
			compareBackupRef(srcRef, outDir, aliasRef)
		})
	})

	When("handling error cases", func() {
		It("should fail when output directory cannot be created", func() {
			// Create a file that will conflict with our output path
			tmpDir := GinkgoT().TempDir()
			conflictFile := filepath.Join(tmpDir, "backup-conflict-file")
			defer func() {
				_ = os.RemoveAll(conflictFile)
			}()

			// Create a file (not a directory)
			fp, err := os.Create(conflictFile)
			Expect(err).ToNot(HaveOccurred())
			_ = fp.Close()

			// Try to use the file as an output directory
			ORAS("backup", "--output", conflictFile, RegistryRef(ZOTHost, ArtifactRepo, foobar.Tag)).
				ExpectFailure().MatchErrKeyWords("Error:").Exec()
		})

		It("should fail with appropriate error when output path is a directory but tar file expected", func() {
			// Create a directory that will conflict with the tar output path
			tmpDir := GinkgoT().TempDir()
			tarDirPath := filepath.Join(tmpDir, "backup-dir-conflict.tar")

			// Create a directory with the .tar extension
			err := os.MkdirAll(tarDirPath, 0755)
			Expect(err).ToNot(HaveOccurred())
			defer func() {
				_ = os.RemoveAll(tarDirPath)
			}()

			// Try to use the directory as a tar output file
			ORAS("backup", "--output", tarDirPath, RegistryRef(ZOTHost, ImageRepo, foobar.Tag)).
				ExpectFailure().
				MatchErrKeyWords("Error:", "already exists and is a directory").
				MatchErrKeyWords("To back up to a tar archive, please specify a different output file name or remove the existing directory.").
				Exec()
		})

		It("should fail when the repository doesn't exist", func() {
			tmpDir := GinkgoT().TempDir()
			outDir := filepath.Join(tmpDir, "backup-nonexistent-repo")

			// Use a repository name that definitely doesn't exist
			nonexistentRepo := fmt.Sprintf("nonexistent-repo-%d-%d", GinkgoRandomSeed(), time.Now().UnixNano())
			srcRef := fmt.Sprintf("%s/%s", ZOTHost, nonexistentRepo)

			ORAS("backup", "--output", outDir, srcRef).ExpectFailure().
				MatchErrKeyWords("Error response from registry:").Exec()
		})

		It("should fail when no tags are found in the repository", func() {
			tmpDir := GinkgoT().TempDir()
			outDir := filepath.Join(tmpDir, "backup-no-tags")

			// Setup a test repository with no tags
			testRepo := backupTestRepo("backup-repo-no-tags")
			srcRef := fmt.Sprintf("%s/%s", ZOTHost, testRepo)
			prepare(RegistryRef(ZOTHost, ArtifactRepo, foobar.Digest), RegistryRef(ZOTHost, testRepo, foobar.Digest))

			ORAS("backup", "--output", outDir, srcRef).ExpectFailure().
				MatchErrKeyWords("Error:", "no tags found").
				MatchErrKeyWords("oras repo tags"). // test recommendation
				Exec()
		})

		It("should fail when a specified tag doesn't exist", func() {
			tmpDir := GinkgoT().TempDir()
			outDir := filepath.Join(tmpDir, "backup-nonexistent-tag")

			// Try to backup a nonexistent tag from this repo
			srcRef := RegistryRef(ZOTHost, ImageRepo, InvalidTag)

			ORAS("backup", "--output", outDir, srcRef).ExpectFailure().
				MatchErrKeyWords("Error:", InvalidTag, "not found").Exec()
		})
	})
})
