#!/usr/bin/env bash
# Copyright The ORAS Authors.
# Licensed under the Apache License, Version 2.0 (the "License");
# you may not use this file except in compliance with the License.
# You may obtain a copy of the License at
#
# http://www.apache.org/licenses/LICENSE-2.0
#
# Unless required by applicable law or agreed to in writing, software
# distributed under the License is distributed on an "AS IS" BASIS,
# WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
# See the License for the specific language governing permissions and
# limitations under the License.

# Checks a tagged release before release-github.yml publishes it, as described
# in RELEASING.md. Every check fails when it finds nothing to check.
#
# Usage: scripts/release-verify.sh <command> [args...]
#
# Commands:
#   approvals VERSION SHA      maintainer approvals on the release PR merged as SHA
#   wait-ghcr TAG SHA          wait for the release-ghcr run of TAG at SHA to pass
#   assets VERSION SHA DIR     checksums, signatures and the linux/amd64 binary in DIR
#   attestations VERSION DIR   build provenance of the archives and the checksums file
#   manifest VERSION DIR       "<sha256>  <name>" for each release file in DIR
#   draft-id TAG               the one draft release for TAG in a release list on stdin
#   digests MANIFEST           the assets of the release on stdin are exactly MANIFEST
#   make-latest VERSION LATEST "true" if VERSION should replace the LATEST release tag
#   notes VERSION              the Verification section of the release notes
#
# Environment:
#   GITHUB_REPOSITORY     owner/repo (default oras-project/oras)
#   RELEASE_SIGNING_KEY   fingerprint the .asc files must be signed with
#                         (default: the ORAS project release key)
#   RELEASE_WAIT_SECONDS  wait-ghcr poll interval, 60 polls (default 30)
#
# Requires bash, jq, gpg, the GitHub CLI and sha256sum or shasum.

set -euo pipefail

repo=${GITHUB_REPOSITORY:-oras-project/oras}
signing_key=${RELEASE_SIGNING_KEY:-C6FC42F0DE84A345FAADB742F44418110791EF37}
keys_file="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)/KEYS"
semver='(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)(-[0-9A-Za-z.-]+)?'

usage() {
  echo "usage: $0 approvals|wait-ghcr|assets|attestations|manifest|draft-id|digests|make-latest|notes [args...]" >&2
  exit 2
}

die() {
  echo "error: $*" >&2
  exit 1
}

check_version() {
  [[ $1 =~ ^${semver}$ ]] || die "invalid version: $1"
}

sha256() {
  if command -v sha256sum >/dev/null; then
    sha256sum "$1"
  else
    shasum -a 256 "$1"
  fi | cut -d' ' -f1
}

# Same lookup and thresholds as release-tag.yml, which calls this before tagging.
cmd_approvals() {
  local version=$1 sha=$2
  check_version "$version"
  if [[ $version == *-* ]]; then
    echo "v${version} is a pre-release; maintainer approvals are not checked"
    return
  fi
  local pr number required parent maintainers head_sha approvers author count
  pr=$(gh api "repos/${repo}/commits/${sha}/pulls" | jq -c \
    --arg sha "$sha" --arg repo "$repo" --arg title "release: ORAS CLI v${version}" '
    [.[] | select(
      .merged_at != null and
      .merge_commit_sha == $sha and
      .head.repo.full_name == $repo and
      .title == $title and
      any(.labels[]; .name == "release")
    )] | first // empty')
  [[ -n $pr ]] || die "no merged 'release: ORAS CLI v${version}' PR for ${sha}; release it by hand with scripts/release.sh"
  number=$(jq -r .number <<<"$pr")

  # 2 approvals for a patch, 4 for a minor or major.
  if [[ ${version##*.} != 0 ]]; then required=2; else required=4; fi
  # Read the maintainer lists from before the merge, so the release PR
  # cannot change who counts. Emeritus owners are not maintainers.
  parent=$(gh api "repos/${repo}/commits/${sha}" --jq '.parents[0].sha')
  maintainers=$(
    {
      gh api -H "Accept: application/vnd.github.raw+json" \
        "repos/${repo}/contents/MAINTAINERS.md?ref=${parent}"
      gh api -H "Accept: application/vnd.github.raw+json" \
        "repos/${repo}/contents/OWNERS.md?ref=${parent}" |
        sed '/^Emeritus:/,$d'
    } | sed -nE 's/^[[:space:]]*-.*\(@([A-Za-z0-9-]+)\).*/\1/p' |
      tr '[:upper:]' '[:lower:]' | sort -u | jq -R . | jq -sc .
  )
  head_sha=$(jq -r .head.sha <<<"$pr")
  # A reviewer's latest approve, request-changes or dismissal decides
  # their review; comments do not change it.
  approvers=$(gh api --paginate "repos/${repo}/pulls/${number}/reviews" --jq '.[]' |
    jq -sc --arg head "$head_sha" --argjson maintainers "$maintainers" '
      map(select(.user != null and (.state == "APPROVED" or .state == "CHANGES_REQUESTED" or .state == "DISMISSED")))
      | group_by(.user.login | ascii_downcase)
      | map(max_by(.submitted_at))
      | map(select(.state == "APPROVED" and .commit_id == $head
          and ((.user.login | ascii_downcase) as $u | $maintainers | index($u))))
      | map(.user.login)')
  # A maintainer who opens the release PR counts as one vote.
  author=$(jq -r '.user.login' <<<"$pr")
  approvers=$(jq -c --arg a "$author" --argjson m "$maintainers" \
    'if ($m | index($a | ascii_downcase)) then . + [$a] else . end' <<<"$approvers")
  count=$(jq length <<<"$approvers")
  echo "Maintainer approvals on ${head_sha}: ${count} of ${required} required $(jq -r 'join(", ")' <<<"$approvers")"
  if ((count < required)); then
    die "v${version} needs ${required} maintainer approvals on PR #${number}'s head commit, found ${count}"
  fi
}

cmd_wait_ghcr() {
  local tag=$1 sha=$2 interval=${RELEASE_WAIT_SECONDS:-30} attempt state
  for ((attempt = 1; attempt <= 60; attempt++)); do
    # Pushes to main build the same commit, so only the tag's own run counts.
    state=$(gh api "repos/${repo}/actions/runs?event=push&head_sha=${sha}" --jq '.workflow_runs[]' |
      jq -rs --arg tag "$tag" '
        [.[] | select(.head_branch == $tag and .path == ".github/workflows/release-ghcr.yml")]
        | sort_by(.created_at) | last // {} | "\(.status // "missing") \(.conclusion // "")"')
    case $state in
      "completed success")
        echo "release-ghcr for ${tag}: completed success"
        return
        ;;
      completed*) die "release-ghcr for ${tag}: ${state}" ;;
    esac
    echo "release-ghcr for ${tag}: ${state}, waiting ${interval}s (attempt ${attempt}/60)"
    sleep "$interval"
  done
  die "timed out waiting for release-ghcr for ${tag}"
}

check_checksums() {
  local version=$1 dir=$2 sums want name checked=0 f
  sums="${dir}/oras_${version}_checksums.txt"
  [[ -f $sums ]] || die "missing $(basename "$sums")"
  while read -r want name; do
    [[ $name != */* && -f ${dir}/${name} ]] || die "${name} is in the checksums file but not in ${dir}"
    [[ $(sha256 "${dir}/${name}") == "$want" ]] || die "checksum mismatch for ${name}"
    checked=$((checked + 1))
  done <"$sums"
  ((checked > 0)) || die "$(basename "$sums") lists no files"
  for f in "$dir"/oras_"${version}"_*.tar.gz "$dir"/oras_"${version}"_*.zip; do
    [[ -f $f ]] || continue
    awk -v n="$(basename "$f")" '$2 == n { found = 1 } END { exit !found }' "$sums" ||
      die "$(basename "$f") is not in the checksums file"
  done
  echo "Checksums verified: ${checked} files"
}

check_signatures() {
  local version=$1 dir=$2 signed=0 f asc status
  if ! gpg --batch --list-keys "$signing_key" >/dev/null 2>&1; then
    gpg --batch --import "$keys_file" >/dev/null 2>&1 || echo "warning: gpg reported problems importing ${keys_file}" >&2
    gpg --batch --list-keys "$signing_key" >/dev/null 2>&1 || die "release key ${signing_key} is not in the keyring or in KEYS"
  fi
  for f in "$dir"/oras_"${version}"_*.tar.gz "$dir"/oras_"${version}"_*.zip "$dir/oras_${version}_checksums.txt"; do
    [[ -f $f ]] || continue
    [[ -f ${f}.asc ]] || die "$(basename "$f") has no signature"
  done
  for asc in "$dir"/oras_"${version}"_*.asc; do
    [[ -f $asc ]] || continue
    f=${asc%.asc}
    [[ -f $f ]] || die "$(basename "$asc") has no matching file"
    status=$(gpg --batch --status-fd 1 --verify "$asc" "$f" 2>/dev/null) || die "bad signature on $(basename "$f")"
    grep -q "^\[GNUPG:\] VALIDSIG .*${signing_key}" <<<"$status" ||
      die "$(basename "$f") is not signed by ${signing_key}"
    signed=$((signed + 1))
  done
  ((signed > 0)) || die "no .asc signatures in ${dir}"
  echo "Signatures verified: ${signed} files signed by ${signing_key}"
}

check_binary() {
  local version=$1 sha=$2 dir=$3 archive tmp out got_version got_commit
  archive="${dir}/oras_${version}_linux_amd64.tar.gz"
  [[ -f $archive ]] || die "missing $(basename "$archive")"
  tmp=$(mktemp -d)
  tar -xzf "$archive" -C "$tmp"
  out=$("$tmp/oras" version) || {
    rm -rf "$tmp"
    die "$(basename "$archive"): 'oras version' failed"
  }
  rm -rf "$tmp"
  got_version=$(sed -nE 's/^Version:[[:space:]]+//p' <<<"$out")
  got_commit=$(sed -nE 's/^Git commit:[[:space:]]+//p' <<<"$out")
  [[ $got_version == "$version" ]] || die "the linux/amd64 binary reports Version '${got_version}', want '${version}'"
  [[ $got_commit == "$sha" ]] || die "the linux/amd64 binary reports Git commit '${got_commit}', want '${sha}'"
  echo "Binary verified: Version ${got_version}, Git commit ${got_commit}"
}

cmd_assets() {
  local version=$1 sha=$2 dir=$3
  check_version "$version"
  check_checksums "$version" "$dir"
  check_signatures "$version" "$dir"
  check_binary "$version" "$sha" "$dir"
}

cmd_attestations() {
  local version=$1 dir=$2 attested=0 f
  check_version "$version"
  for f in "$dir"/oras_"${version}"_*.tar.gz "$dir"/oras_"${version}"_*.zip "$dir/oras_${version}_checksums.txt"; do
    [[ -f $f ]] || continue
    gh attestation verify "$f" --repo "$repo" \
      --signer-workflow "${repo}/.github/workflows/release-github.yml" \
      --source-ref "refs/tags/v${version}" \
      --deny-self-hosted-runners >/dev/null ||
      die "no valid build provenance attestation for $(basename "$f")"
    attested=$((attested + 1))
  done
  ((attested > 0)) || die "no archives in ${dir} to verify attestations for"
  echo "Attestations verified: ${attested} files"
}

cmd_manifest() {
  local version=$1 dir=$2 listed=0 f
  check_version "$version"
  for f in "$dir"/oras_"${version}"_*; do
    [[ -f $f ]] || continue
    echo "$(sha256 "$f")  $(basename "$f")"
    listed=$((listed + 1))
  done
  ((listed > 0)) || die "no release files in ${dir}"
}

cmd_draft_id() {
  local tag=$1 ids
  ids=$(jq -r --arg tag "$tag" '[.[] | select(.draft and .tag_name == $tag) | .id] | map(tostring) | join(" ")')
  # Re-running the build job can leave a second draft behind.
  [[ -n $ids && $ids != *" "* ]] || die "want exactly one draft release for ${tag}, found: ${ids:-none}"
  echo "$ids"
}

cmd_digests() {
  local manifest=$1 want got
  want=$(sed 's/^/sha256:/' "$manifest" | sort)
  got=$(jq -r '.assets[] | "\(.digest // "no-digest")  \(.name)"' | sort)
  [[ -n $want ]] || die "${manifest} is empty"
  if ! diff <(echo "$want") <(echo "$got") >&2; then
    die "the draft's assets (>) do not match the validated files (<)"
  fi
  echo "Draft assets match the validated files: $(wc -l <<<"$want" | tr -d ' ')"
}

cmd_make_latest() {
  local version=$1 latest=${2#v}
  check_version "$version"
  if [[ $version == *-* ]]; then
    echo false
  elif [[ -z $latest || $(printf '%s\n%s\n' "$latest" "$version" | sort -V | tail -n 1) == "$version" ]]; then
    echo true
  else
    echo false
  fi
}

cmd_notes() {
  local version=$1
  cat <<EOF
## Verification

Release artifacts are signed with the ORAS project release key \`${signing_key}\`. Signatures (\`.asc\` files) are attached to this release.

Public keys are available in the [KEYS](https://github.com/${repo}/blob/main/KEYS) file.

Release archives and the checksums file also have GitHub build provenance attestations. Verify an archive with:

\`\`\`sh
gh attestation verify oras_${version}_linux_amd64.tar.gz --repo ${repo}
\`\`\`

The attestations are Sigstore bundles, so they can also be downloaded with \`gh attestation download\` and checked with \`cosign verify-blob-attestation\`.
EOF
}

command=${1:-}
[[ $# -gt 0 ]] && shift
case $command in
  approvals) [[ $# -eq 2 ]] || usage; cmd_approvals "$@" ;;
  wait-ghcr) [[ $# -eq 2 ]] || usage; cmd_wait_ghcr "$@" ;;
  assets) [[ $# -eq 3 ]] || usage; cmd_assets "$@" ;;
  attestations) [[ $# -eq 2 ]] || usage; cmd_attestations "$@" ;;
  manifest) [[ $# -eq 2 ]] || usage; cmd_manifest "$@" ;;
  draft-id) [[ $# -eq 1 ]] || usage; cmd_draft_id "$@" ;;
  digests) [[ $# -eq 1 ]] || usage; cmd_digests "$@" ;;
  make-latest) [[ $# -eq 2 ]] || usage; cmd_make_latest "$@" ;;
  notes) [[ $# -eq 1 ]] || usage; cmd_notes "$@" ;;
  *) usage ;;
esac
