# Releasing ORAS CLI

ORAS CLI releases are managed by [`scripts/release.sh`](scripts/release.sh), which automates preparation, tagging, validation, and publishing.

## Prerequisites

Before starting a release:

- Install the GitHub CLI (`gh`) v2.68.0 or later and authenticate it. `validate` uses `gh attestation verify` with `--source-ref`, which older versions do not have.
- Ensure the `GPG_PRIVATE_KEY` and `GPG_PASSPHRASE` GitHub Actions secrets are configured for release signing, and that the `release` Environment holds the `RELEASE_APP_ID` variable and `RELEASE_APP_KEY` secret of the release GitHub App.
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
- Sets the version in `internal/version/version.go` and opens `release: vX.Y.Z` from `chore/release-vX.Y.Z` with the `release` label, as the `oras-project-release-bot` GitHub App. The commit is signed and signed off.
- Writes draft release notes into the pull request description, grouped by commit type. Commits without a pull request, such as security fixes merged from an advisory fork, are listed as TODOs to replace with advisory links. A comment on the pull request lists the commits that decided the version.

Before approving, check the version, since a pushed tag cannot be deleted. Then edit the notes into their final form: fill in Highlights, and move entries under Experimental, Behavior changes or Release and packaging where they fit. The bot is not a maintainer, so its pull request needs the full number of approvals.

To preview a run, start the workflow by hand with `dry_run` checked (the default), or run `scripts/release-pr.sh --dry-run` in a clone with full history and tags. `scripts/release-pr_test.sh` tests the script.

To prepare a release by hand, for example a release candidate or a patch release on a `release-X.Y` branch, run:

```sh
scripts/release.sh prep VERSION
```

The script validates the version and release branch, updates `internal/version/version.go`, creates a signed-off (DCO) release-preparation commit, pushes a branch, and opens a pull request titled `release: vVERSION` with the `release` label.

The pull request description starts empty and is published word for word as the release notes. Write the notes into it during review, or leave it empty to use GoReleaser's default changelog. Call the release vote in Slack `#oras-maintainers` by hand; the pull request must pass CI and be approved on its latest commit by [maintainers](MAINTAINERS.md) before merging: 2 votes for a patch release, 4 for a minor or major release, where a maintainer who opened the pull request counts as one vote. Pre-releases have no approval threshold.

Releases for the current series and new minor versions are prepared from `main`. Patch releases for older series must use their corresponding `release-X.Y` branch. Set `ORAS_MAIN_RELEASE_VERSION` to override the release series detected for `main` when necessary.

### 2. Tag the release

Merging the labelled pull request into `main` tags the release. The [`release-tag`](.github/workflows/release-tag.yml) workflow finds the merged pull request, checks that its title and `internal/version/version.go` agree on the version, that `BuildMetadata` is empty, and, for a stable release, that enough maintainers approved the pull request's head commit, and pushes a `vVERSION` tag signed with the ORAS project release key. The tag is pushed with the `oras-project-release-bot` GitHub App token from the `release` Environment, since only the App can bypass the tag ruleset and a tag pushed with `GITHUB_TOKEN` would not start the release workflows.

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

Run `validate` right after tagging; it waits up to 30 minutes for the tag-triggered workflows to finish:

```sh
scripts/release.sh validate VERSION
```

The script downloads release artifacts, checks their SHA-256 checksums, verifies the build provenance attestations of every archive and the checksums file, and verifies the binary version and available commit information. It fails if any of these has no valid attestation. A tag on a maintenance branch must include the attestation step in `release-github.yml`, or `validate` fails.

Review the release notes and verify that the GitHub Release is associated with the intended `vVERSION` tag and commit, not a GoReleaser placeholder tag such as `untagged-<hash>`.

### 4. Publish the release

After validation succeeds, run:

```sh
scripts/release.sh publish VERSION
```

The script verifies artifact signatures against the ORAS project release key, adds verification information to the release notes (the GPG instructions and the `gh attestation verify` steps), publishes the GitHub Release, and triggers the Snap publishing workflow (with `isStable=false` for pre-releases).

## Dry runs

Use `--dry-run` to preview the `prep` and `tag` phases without changing the repository:

```sh
scripts/release.sh --dry-run prep VERSION
scripts/release.sh --dry-run tag VERSION COMMIT_SHA
```

`validate` and `publish` need a real tag and the `_dist/` directory downloaded by `validate`, so they cannot be dry-run before a release.

## Post-release tasks

- Open a pull request in [oras-www](https://github.com/oras-project/oras-www) and complete the following checklist, replacing `X.Y` with the release series and `VERSION` with the full release version:
  - For a new minor or preview release, add the version to `versions.json`, `versions-map`, `versioned_docs/`, and `versioned_sidebars/`, following the preview-to-GA steps in `tools/refresh-commands.sh`.
  - In `versions-map`, set the `X.Y` line to `X.Y VERSION`, run `npm run refresh-commands`, and commit the regenerated `versioned_docs/version-X.Y/commands/` files.
  - In `versioned_docs/version-X.Y/installation.mdx`, update every pinned version, including download snippets, direct links, `go install`, the `ghcr.io/oras-project/oras` image, and the `doras` alias, then refresh the sample `oras version` output from the released binary.
  - In `versioned_docs/version-X.Y/how_to_guides/verifying_binaries.mdx`, update the example version and asset file names.
  - In `src/components/ORAS_CLI/index.jsx`, update the homepage installation snippet.
  - Publish a blog post for a minor release; a blog post is optional for a patch release.
  - Link the pull request from the release-vote or announcement thread.
  - The release is not finished until this pull request is open.
- Announce the release in Slack `#oras`.
- Publish applicable security advisories after the release has shipped.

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
- [`.goreleaser.yml`](.goreleaser.yml)
- [Release workflows](.github/workflows)
