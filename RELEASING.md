# Releasing ORAS CLI

ORAS CLI releases are managed by [`scripts/release.sh`](scripts/release.sh), which automates preparation, tagging, validation, and publishing.

## Prerequisites

Before starting a release:

- Install the GitHub CLI (`gh`) v2.68.0 or later and authenticate it. `validate` uses `gh attestation verify` with `--source-ref`, which older versions do not have.
- Ensure the `GPG_PRIVATE_KEY` and `GPG_PASSPHRASE` GitHub Actions secrets are configured for release signing, and that the `release` Environment holds the `RELEASE_APP_CLIENT_ID` variable and `RELEASE_APP_KEY` secret of the release GitHub App.
- Configure Git commit and tag signing (GPG or SSH).
- Install `gpg`; `publish` uses it to verify artifact signatures even if you sign with SSH.
- Ensure the ORAS project release public key is available in [`KEYS`](KEYS) for artifact signature verification.
- Before releasing, update the Go version in `go.mod` and the relevant GitHub Actions workflows when the project moves to a new Go version.
- Make sure the branch you are releasing from (`main`, or the maintenance branch for a backport release) is in a releasable state and that fixes for applicable critical and high CVEs have landed on it.

## Release process

Run commands from the repository root. Replace `VERSION` and `COMMIT_SHA` with the intended release version and commit SHA.

### 1. Prepare the release

On the 15th of each month at 14:00 UTC, two weeks after oras-go releases on the 1st, the [`release-pr`](.github/workflows/release-pr.yml) workflow opens the release pull request for `main`. It runs [`scripts/release-pr.sh`](scripts/release-pr.sh), which:

- Skips the month if `main` has no commits since the latest stable tag, or if a pull request with the `release` label and a `release:` title is already open. Dependency updates count as changes, so most months get a release.
- Picks the next version from the latest stable `vX.Y.Z` tag, ignoring release candidates and other tags. Any `feat` commit or breaking change (`!:` or a `BREAKING CHANGE:` footer) since then gives a minor release, anything else a patch release. A breaking change does not block the release or change the title. It is listed first in the notes.
- Sets the version in `internal/version/version.go` and opens `release: ORAS CLI vX.Y.Z` from `chore/release-vX.Y.Z` with the `release` label, as the `oras-project-release-bot` GitHub App. The commit is signed and signed off.
- Writes draft release notes into the pull request description, grouped by commit type. Each pull request entry ends with `by @login` for that pull request's author when `gh` can look the login up. Bots, including Dependabot, are not mentioned; Dependabot updates stay as one Dependencies entry. Commits without a pull request, such as security fixes merged from an advisory fork, are listed as TODOs to replace with advisory links. A comment on the pull request lists the commits that decided the version.

Before approving, check the version, since a pushed tag cannot be deleted. Then edit the notes into their final form: fill in Highlights, and move entries under Experimental, Behavior changes or Release and packaging where they fit. Just before merging, compare the previous release tag with `main` again and add anything new: the draft is written when the pull request opens, so pull requests merged later are missing from it. Replace any security-fix TODOs with advisory links before merging, since the description is published as the release notes. The bot is not a maintainer, so its pull request needs the full number of approvals.

To preview a run, start the workflow by hand with `dry_run` checked (the default), or run `scripts/release-pr.sh --dry-run` in a clone with full history and tags. `scripts/release-pr_test.sh` tests the script.

To prepare a release by hand, for example a release candidate or a patch release on a `release-X.Y` branch, run:

```sh
scripts/release.sh prep VERSION
```

The script validates the version and release branch, updates `internal/version/version.go`, creates a signed-off (DCO) release-preparation commit, pushes a branch, and opens a pull request titled `release: ORAS CLI vVERSION` with the `release` label.

The pull request description starts empty and is published word for word as the release notes. Write the notes into it during review, or leave it empty to use GoReleaser's default changelog. Call the release vote in Slack `#oras-maintainers` by hand; the pull request must pass CI and be approved on its latest commit by [maintainers](MAINTAINERS.md) before merging: 2 votes for a patch release, 4 for a minor or major release, where a maintainer who opened the pull request counts as one vote. Pre-releases have no approval threshold.

Releases for the current series and new minor versions are prepared from `main`. Patch releases for older series must use their corresponding `release-X.Y` branch. Set `ORAS_MAIN_RELEASE_VERSION` to override the release series detected for `main` when necessary.

### 2. Tag the release

Merging the labelled pull request into `main` tags the release. The [`release-tag`](.github/workflows/release-tag.yml) workflow finds the merged pull request, checks that its title and `internal/version/version.go` agree on the version, that `BuildMetadata` is empty, and, for a stable release, that enough maintainers approved the pull request's head commit, and pushes a `vVERSION` tag signed with the ORAS project release key. The tag is pushed with the `oras-project-release-bot` GitHub App token from the `release` Environment, since, of the workflow tokens, only the App can bypass the tag ruleset, and a tag pushed with `GITHUB_TOKEN` would not start the release workflows. Organization admins and repository maintainers and admins can also bypass the tag ruleset, so run `scripts/release.sh tag` (below) as someone with one of those roles.

A merged pull request cannot be replayed, so if the workflow fails, or the release was merged into a `release-X.Y` branch, tag the merged commit by hand:

```sh
scripts/release.sh tag VERSION COMMIT_SHA
```

The script verifies that the commit records the requested version, then creates and pushes a signed `vVERSION` tag. Maintenance branches (`release-X.Y`) are created manually when a backport to an older release series is needed.

The tag triggers the `release-github` and `release-ghcr` workflows.

#### Container image tags

[`release-ghcr`](.github/workflows/release-ghcr.yml) publishes the ORAS image to `ghcr.io/oras-project/oras`:

- Every pushed `v*` tag publishes an image tagged with that exact tag, for example `v1.4.0-rc.1`.
- Every push to `main` publishes the `main` image tag.
- Only stable release tags (`vX.Y.Z`, with no pre-release suffix) can move the rolling tags. Each rolling tag is decided on its own:
  - `vX.Y` moves if the release is the highest stable `vX.Y.*` tag.
  - `vX` moves if the release is the highest stable `vX.*.*` tag.
  - `latest` moves if the release is the highest stable tag overall.

The rolling tags are recalculated from all tags in the repository each time the workflow runs. So a pre-release or a backport to an older series does not move rolling tags backwards, and neither does re-running an older release workflow. The behavior is the same whether the release is tagged from `main` or from a `release-X.Y` branch.

| Tag pushed | Image tags published |
|---|---|
| `v1.4.0-rc.1` (pre-release) | `v1.4.0-rc.1` |
| `v1.4.0` (newest stable) | `v1.4.0`, `v1.4`, `v1`, `latest` |
| `v1.3.5` (backport while `v1.4.0` exists) | `v1.3.5`, `v1.3` |
| `v1.9.2` (backport while `v2.0.0` exists) | `v1.9.2`, `v1.9`, `v1` |

### 3. Validate the release

The tag starts [`release-github`](.github/workflows/release-github.yml). Its `build` job runs GoReleaser, which signs the artifacts and uploads them to a draft GitHub Release. It then attests the archives and the checksums file, and uploads the same files as the `release-files` workflow artifact.

The `validate` job checks that copy with [`scripts/release-verify.sh`](scripts/release-verify.sh). It has read-only permissions and:

- Checks that the tag is `vX.Y.Z` or `vX.Y.Z-<pre-release>`.
- For a stable release, runs the maintainer approval check from `release-tag` again, so a tag pushed by hand needs the votes too. A tag without a merged `release: ORAS CLI vVERSION` pull request fails here. Pre-releases are not checked.
- Waits for the tag's own `release-ghcr` run to pass. The `main` run builds the same commit and does not count.
- Checks every file in the checksums file, the `.asc` signature of every archive and of the checksums file against the ORAS project release key from [`KEYS`](KEYS), and that the linux/amd64 binary reports exactly `Version: VERSION` and `Git commit:` the tagged commit.
- Verifies the build provenance attestations of every archive and the checksums file, made by `release-github.yml` for `refs/tags/vVERSION` on a GitHub-hosted runner.
- Records the SHA-256 of every validated file for `publish`.

Every check fails when it finds nothing to check.

### 4. Publish the release

A stable release publishes as soon as `validate` passes: the vote on the release pull request is the gate, and `validate` has checked it again. A pre-release has no vote, so its `publish` job waits for one maintainer to approve the deployment in the `publish` Environment. Review the draft release notes before approving. The job:

- Finds the one draft release for `vVERSION` by ID. It fails if there is none or more than one, for example when a re-run of `build` left a second draft.
- Checks that the draft's assets are exactly the validated files, by name and SHA-256 digest.
- Adds the Verification section to the release notes unless they already have one.
- Publishes the release. A pre-release is marked as a pre-release. A stable release becomes the latest release only if it sorts at or above the current latest release, so a backport to an older series does not.
- Checks that `vVERSION` resolves to the published release, then starts [`release-snap`](.github/workflows/release-snap.yml) for the tag (with `isStable=false` for pre-releases).

Stable releases run in the `publish-stable` Environment, which has a deployment rule for `v*` tags, no required reviewers and no secrets. Pre-releases run in the `publish` Environment, which has the maintainers as required reviewers, a deployment rule for `v*` tags, and no secrets. Prevent self-review is off.

A failed job can be re-run. A re-run of `publish` after the release went out only starts the Snap workflow again.

#### Manual fallback

If `validate` or `publish` keeps failing, or an emergency release does not have the votes, validate and publish by hand. `validate` waits up to 30 minutes for the tag-triggered workflows to finish:

```sh
scripts/release.sh validate VERSION
scripts/release.sh publish VERSION
```

`validate` downloads the release artifacts, checks their SHA-256 checksums, verifies the build provenance attestations of every archive and the checksums file, and verifies the binary version and available commit information. A tag on a maintenance branch must include the attestation step in `release-github.yml`, or `validate` fails. Review the release notes and verify that the GitHub Release is associated with the intended `vVERSION` tag and commit, not a GoReleaser placeholder tag such as `untagged-<hash>`.

`publish` verifies the artifact signatures against the ORAS project release key, adds the same Verification section to the release notes, publishes the GitHub Release, and triggers the Snap publishing workflow (with `isStable=false` for pre-releases).

## Dry runs

Use `--dry-run` to preview the `prep` and `tag` phases without changing the repository:

```sh
scripts/release.sh --dry-run prep VERSION
scripts/release.sh --dry-run tag VERSION COMMIT_SHA
```

`validate` and `publish` need a real tag and the `_dist/` directory downloaded by `validate`, so they cannot be dry-run before a release. The same goes for the `validate` and `publish` jobs. `scripts/release-verify_test.sh` tests their checks against fixture files.

## Post-release tasks

- Review and merge the [oras-www](https://github.com/oras-project/oras-www) pull requests that its [`sync-oras-releases`](https://github.com/oras-project/oras-www/blob/main/.github/workflows/sync-oras-releases.yml) workflow opens as the `oras-project-release-bot` GitHub App. The workflow runs daily; to get the pull request sooner, start it with `workflow_dispatch`, set `release` to `VERSION`, and set `dry_run` to false. Start it by hand only before the pull request exists, since a run with `release` set rebuilds an open pull request and drops the fixes pushed to it. Replace `X.Y` with the release series:
  - For a new minor release (`X.Y.0`), `automation/docs-X.Y` adds the `X.Y` docs version, or promotes `X.Y-preview`, bumps the pinned versions and the homepage installation snippet, and regenerates the command reference. If `X.Y.0` was not published and the first release is `X.Y.1`, add the docs version by hand. While a minor pull request is open, the workflow plans no other minor; close an unwanted one to move on.
  - For a patch release, `automation/docs-X.Y-patch` updates `versions-map`, the pinned versions, the homepage installation snippet if needed, and the command reference of `X.Y`.
  - After a new minor version is merged, `automation/retire-docs` removes the oldest docs version so that three minor versions remain.
  - Each pull request lists what the workflow cannot fill in, such as the sample `oras version` output, the "Go X or later" line, the signature time and attestation digest in `verifying_binaries.mdx`, and whether WinGet and setup-oras already offer the release. Fix those on the pull request before merging it.
  - Link the pull requests from the release-vote or announcement thread.
  - The release is not finished until its minor or patch pull request is open and reviewed; the retire pull request follows once the minor one merges. If the workflow does not open one within a day of the release, start it by hand or open the pull request yourself.
- For a pre-release, the workflow opens no pull request. To publish preview docs, add an `X.Y-preview` version by hand in oras-www, following [`tools/genclidoc/README.md`](https://github.com/oras-project/oras-www/blob/main/tools/genclidoc/README.md).
- In oras-www, publish a blog post for a minor release; a blog post is optional for a patch release. Update or add pages for new features and for features that are no longer experimental.
- Announce the release in Slack `#oras`.
- Publish applicable security advisories only after the release has shipped, because publishing discloses the vulnerability.
  - For the `go` ecosystem, set `package` to `oras.land/oras` (the Go module path that OSV and govulncheck match), use a bounded `vulnerable_version_range` such as `>= X, < VERSION`, and set `patched_versions` to `VERSION`.
  - Publishing does not request a CVE; request one separately with **Request CVE** on the advisory.
  - Update an existing advisory with:
    ```sh
    gh api -X PATCH repos/oras-project/oras/security-advisories/<GHSA-ID> --input advisory.json
    ```

## Verifying release artifacts

Users can verify a downloaded release in two ways.

With GPG, import the public key from [`KEYS`](KEYS) and check the detached signature that is attached to the release:

```sh
gpg --import KEYS
gpg --verify oras_VERSION_linux_amd64.tar.gz.asc oras_VERSION_linux_amd64.tar.gz
```

With the GitHub CLI, check the build provenance attestation:

```sh
gh attestation verify oras_VERSION_linux_amd64.tar.gz --repo oras-project/oras
```

The attestations are Sigstore bundles, so they can also be downloaded with `gh attestation download` and checked with `cosign verify-blob-attestation`.

## Implementation references

- [`scripts/release.sh`](scripts/release.sh)
- [`scripts/release-pr.sh`](scripts/release-pr.sh) and [`release-pr.yml`](.github/workflows/release-pr.yml)
- [`release-tag.yml`](.github/workflows/release-tag.yml)
- [`scripts/release-verify.sh`](scripts/release-verify.sh) and [`release-github.yml`](.github/workflows/release-github.yml)
- [`.goreleaser.yml`](.goreleaser.yml)
- [Release workflows](.github/workflows)
