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

# Tests scripts/release-verify.sh against fixture files, a throwaway GPG key
# and a fake gh that serves canned API responses.
#
# Usage: scripts/release-verify_test.sh

set -euo pipefail

script="$(cd "$(dirname "$0")" && pwd)/release-verify.sh"
work=$(mktemp -d)
export GNUPGHOME="$work/gnupg"
mkdir -m 700 "$GNUPGHOME"
trap 'gpgconf --kill gpg-agent >/dev/null 2>&1 || true; rm -rf "$work"' EXIT
unset GITHUB_REPOSITORY RELEASE_SIGNING_KEY
export RELEASE_WAIT_SECONDS=0

failures=0
current=""
fail() {
  echo "FAIL [$current]: $*" >&2
  failures=$((failures + 1))
}
assert_contains() {
  [[ $1 == *"$2"* ]] || fail "expected output to contain: $2"$'\n'"--- output ---"$'\n'"$1"
}
assert_status() {
  [[ $status -eq $1 ]] || fail "expected exit status $1, got $status"$'\n'"--- output ---"$'\n'"$out"
}
run() {
  status=0
  out=$("$script" "$@" 2>&1) || status=$?
}
run_stdin() {
  local input=$1
  shift
  status=0
  out=$("$script" "$@" <"$input" 2>&1) || status=$?
}

# The fake gh answers "gh api <path>" from $fixtures/<path with / ? & = as _>
# and applies --jq like gh does. "gh attestation verify" fails for $BAD_ATTESTATION.
fixtures="$work/fixtures"
mkdir -p "$work/bin" "$fixtures"
cat >"$work/bin/gh" <<'EOF'
#!/usr/bin/env bash
echo "gh $*" >>"$GH_LOG"
if [[ $1 == attestation ]]; then
  [[ $(basename "$3") != "${BAD_ATTESTATION:-}" ]]
  exit
fi
path="" filter=""
while [[ $# -gt 0 ]]; do
  case $1 in
    --jq) filter=$2; shift ;;
    -H) shift ;;
    repos/*) path=$1 ;;
  esac
  shift
done
file="$GH_FIXTURES/$(tr '/?&=' '____' <<<"$path")"
[[ -f $file ]] || { echo "gh: Not Found (HTTP 404) $path" >&2; exit 1; }
if [[ -n $filter ]]; then jq -r "$filter" "$file"; else cat "$file"; fi
EOF
chmod +x "$work/bin/gh"
export PATH="$work/bin:$PATH" GH_FIXTURES="$fixtures" GH_LOG="$work/gh.log"
fixture() {
  cat >"$fixtures/$(tr '/?&=' '____' <<<"repos/oras-project/oras/$1")"
}

sha=1111111111111111111111111111111111111111
head=2222222222222222222222222222222222222222
parent=3333333333333333333333333333333333333333

### approvals

fixture "commits/${sha}" <<EOF
{"parents": [{"sha": "${parent}"}]}
EOF
fixture "contents/MAINTAINERS.md?ref=${parent}" <<'EOF'
# Maintainers
- Alice A (@alice)
- Bob B (@Bob)
EOF
fixture "contents/OWNERS.md?ref=${parent}" <<'EOF'
# Owners
- Carol C (@carol)
- Dave D (@dave)

Emeritus:
- Erin E (@erin)
EOF
# release_pr <title> <author>: the merged release PR for $sha.
release_pr() {
  fixture "commits/${sha}/pulls" <<EOF
[{"number": 7, "title": "$1", "merged_at": "2026-12-01T00:00:00Z", "merge_commit_sha": "${sha}",
  "head": {"sha": "${head}", "repo": {"full_name": "oras-project/oras"}},
  "labels": [{"name": "release"}], "user": {"login": "$2"}}]
EOF
}
# reviews <login:state:commit>...
reviews() {
  local r user state commit n=0
  {
    echo "["
    for r in "$@"; do
      IFS=: read -r user state commit <<<"$r"
      [[ $n -gt 0 ]] && echo ","
      n=$((n + 1))
      echo "{\"user\": {\"login\": \"$user\"}, \"state\": \"$state\", \"commit_id\": \"$commit\", \"submitted_at\": \"2026-12-01T00:0${n}:00Z\"}"
    done
    echo "]"
  } | fixture "pulls/7/reviews"
}

current="approvals: pre-release"
run approvals 1.5.0-rc.1 "$sha"
assert_status 0
assert_contains "$out" "pre-release"

current="approvals: no release PR"
echo '[]' | fixture "commits/${sha}/pulls"
run approvals 1.4.1 "$sha"
assert_status 1
assert_contains "$out" "no merged 'release: ORAS CLI v1.4.1' PR"

current="approvals: title for another version"
release_pr "release: ORAS CLI v1.4.2" "oras-project-release-bot[bot]"
run approvals 1.4.1 "$sha"
assert_status 1
assert_contains "$out" "no merged 'release: ORAS CLI v1.4.1' PR"

current="approvals: bot patch with 2 maintainers"
release_pr "release: ORAS CLI v1.4.1" "oras-project-release-bot[bot]"
reviews "alice:APPROVED:$head" "bob:APPROVED:$head"
run approvals 1.4.1 "$sha"
assert_status 0
assert_contains "$out" "2 of 2 required"

current="approvals: stale, emeritus and outside approvals do not count"
reviews "alice:APPROVED:$head" "bob:APPROVED:$parent" "erin:APPROVED:$head" "mallory:APPROVED:$head"
run approvals 1.4.1 "$sha"
assert_status 1
assert_contains "$out" "needs 2 maintainer approvals on PR #7's head commit, found 1"

current="approvals: a later request for changes replaces an approval"
reviews "alice:APPROVED:$head" "bob:APPROVED:$head" "bob:CHANGES_REQUESTED:$head"
run approvals 1.4.1 "$sha"
assert_status 1
assert_contains "$out" "found 1"

current="approvals: maintainer author counts as one vote"
release_pr "release: ORAS CLI v1.4.1" "Carol"
reviews "alice:APPROVED:$head"
run approvals 1.4.1 "$sha"
assert_status 0
assert_contains "$out" "2 of 2 required"

current="approvals: minor needs 4"
release_pr "release: ORAS CLI v1.5.0" "carol"
reviews "alice:APPROVED:$head" "bob:APPROVED:$head"
run approvals 1.5.0 "$sha"
assert_status 1
assert_contains "$out" "needs 4 maintainer approvals"
reviews "alice:APPROVED:$head" "bob:APPROVED:$head" "dave:APPROVED:$head"
run approvals 1.5.0 "$sha"
assert_status 0
assert_contains "$out" "4 of 4 required"

### wait-ghcr

# runs <head_branch:path:status:conclusion>...
runs() {
  local r branch path state conclusion n=0
  {
    echo '{"workflow_runs": ['
    for r in "$@"; do
      IFS=: read -r branch path state conclusion <<<"$r"
      [[ $n -gt 0 ]] && echo ","
      n=$((n + 1))
      echo "{\"head_branch\": \"$branch\", \"path\": \"$path\", \"status\": \"$state\", \"conclusion\": \"$conclusion\", \"created_at\": \"2026-12-01T00:0${n}:00Z\"}"
    done
    echo "]}"
  } | fixture "actions/runs?event=push&head_sha=${sha}"
}
ghcr=.github/workflows/release-ghcr.yml

current="wait-ghcr: the tag run passed"
runs "main:$ghcr:completed:failure" "v1.4.1:$ghcr:completed:success"
run wait-ghcr v1.4.1 "$sha"
assert_status 0
assert_contains "$out" "completed success"

current="wait-ghcr: a later passing main run does not count"
runs "v1.4.1:$ghcr:completed:failure" "main:$ghcr:completed:success"
run wait-ghcr v1.4.1 "$sha"
assert_status 1
assert_contains "$out" "completed failure"

current="wait-ghcr: other workflows on the tag do not count"
runs "main:$ghcr:completed:success" "v1.4.1:.github/workflows/release-github.yml:completed:success"
run wait-ghcr v1.4.1 "$sha"
assert_status 1
assert_contains "$out" "timed out"

### assets and attestations

gpg --batch --pinentry-mode loopback --passphrase '' --quick-gen-key 'Release Test <release@example.com>' ed25519 sign never 2>/dev/null
key=$(gpg --batch --with-colons --list-keys release@example.com 2>/dev/null | awk -F: '$1 == "fpr" { print $10; exit }')

# new_dist <name> <binary version> <binary commit>: a signed v1.4.1 release.
new_dist() {
  current=$1
  dist="$work/$1"
  mkdir -p "$dist/bin"
  cat >"$dist/bin/oras" <<EOF
#!/usr/bin/env bash
echo "Version:        $2"
echo "Go version:     go1.26.0"
echo "OS/Arch:        linux/amd64"
echo "Git commit:     $3"
echo "Git tree state: clean"
EOF
  chmod +x "$dist/bin/oras"
  tar -czf "$dist/oras_1.4.1_linux_amd64.tar.gz" -C "$dist/bin" oras
  tar -czf "$dist/oras_1.4.1_darwin_arm64.tar.gz" -C "$dist/bin" oras
  echo "{}" >"$dist/oras_1.4.1_linux_amd64.tar.gz.sbom.json"
  rm -rf "${dist:?}/bin"
  local sums
  sums=$(
    cd "$dist"
    if command -v sha256sum >/dev/null; then sha256sum oras_*; else shasum -a 256 oras_*; fi
  )
  echo "$sums" >"$dist/oras_1.4.1_checksums.txt"
  local f
  for f in "$dist"/oras_1.4.1_*; do
    gpg --batch --yes --pinentry-mode loopback --passphrase '' --local-user "$key" \
      --armor --detach-sign --output "${f}.asc" "$f" 2>/dev/null
  done
}

new_dist good 1.4.1 "$sha"
RELEASE_SIGNING_KEY=$key run assets 1.4.1 "$sha" "$dist"
assert_status 0
assert_contains "$out" "Checksums verified: 3 files"
assert_contains "$out" "Signatures verified: 4 files"
assert_contains "$out" "Binary verified: Version 1.4.1, Git commit ${sha}"

current="assets: the project key from KEYS"
run assets 1.4.1 "$sha" "$dist"
assert_status 1
assert_contains "$out" "is not signed by C6FC42F0DE84A345FAADB742F44418110791EF37"

current="attestations: every archive and the checksums file"
: >"$GH_LOG"
run attestations 1.4.1 "$dist"
assert_status 0
assert_contains "$out" "Attestations verified: 3 files"
log=$(cat "$GH_LOG")
assert_contains "$log" "attestation verify $dist/oras_1.4.1_checksums.txt --repo oras-project/oras --signer-workflow oras-project/oras/.github/workflows/release-github.yml --source-ref refs/tags/v1.4.1 --deny-self-hosted-runners"

current="attestations: one missing"
BAD_ATTESTATION=oras_1.4.1_darwin_arm64.tar.gz run attestations 1.4.1 "$dist"
assert_status 1
assert_contains "$out" "no valid build provenance attestation for oras_1.4.1_darwin_arm64.tar.gz"

new_dist tampered 1.4.1 "$sha"
echo tampered >>"$dist/oras_1.4.1_darwin_arm64.tar.gz"
RELEASE_SIGNING_KEY=$key run assets 1.4.1 "$sha" "$dist"
assert_status 1
assert_contains "$out" "checksum mismatch for oras_1.4.1_darwin_arm64.tar.gz"

new_dist empty-checksums 1.4.1 "$sha"
: >"$dist/oras_1.4.1_checksums.txt"
RELEASE_SIGNING_KEY=$key run assets 1.4.1 "$sha" "$dist"
assert_status 1
assert_contains "$out" "lists no files"

new_dist unlisted 1.4.1 "$sha"
cp "$dist/oras_1.4.1_darwin_arm64.tar.gz" "$dist/oras_1.4.1_windows_amd64.zip"
RELEASE_SIGNING_KEY=$key run assets 1.4.1 "$sha" "$dist"
assert_status 1
assert_contains "$out" "oras_1.4.1_windows_amd64.zip is not in the checksums file"

new_dist unsigned 1.4.1 "$sha"
rm "$dist/oras_1.4.1_darwin_arm64.tar.gz.asc"
RELEASE_SIGNING_KEY=$key run assets 1.4.1 "$sha" "$dist"
assert_status 1
assert_contains "$out" "oras_1.4.1_darwin_arm64.tar.gz has no signature"

new_dist bad-signature 1.4.1 "$sha"
cp "$dist/oras_1.4.1_checksums.txt.asc" "$dist/oras_1.4.1_linux_amd64.tar.gz.asc"
RELEASE_SIGNING_KEY=$key run assets 1.4.1 "$sha" "$dist"
assert_status 1
assert_contains "$out" "bad signature on oras_1.4.1_linux_amd64.tar.gz"

new_dist build-metadata "1.4.1+unreleased" "$sha"
RELEASE_SIGNING_KEY=$key run assets 1.4.1 "$sha" "$dist"
assert_status 1
assert_contains "$out" "reports Version '1.4.1+unreleased', want '1.4.1'"

new_dist other-commit 1.4.1 "$head"
RELEASE_SIGNING_KEY=$key run assets 1.4.1 "$sha" "$dist"
assert_status 1
assert_contains "$out" "reports Git commit '${head}', want '${sha}'"

current="attestations: nothing to check"
mkdir -p "$work/empty"
run attestations 1.4.1 "$work/empty"
assert_status 1
assert_contains "$out" "no archives"

### manifest, draft-id and digests

current="manifest"
dist="$work/good"
run manifest 1.4.1 "$dist"
assert_status 0
manifest="$work/manifest.txt"
echo "$out" >"$manifest"
[[ $(wc -l <"$manifest") -eq 8 ]] || fail "expected 8 release files, got"$'\n'"$out"
run manifest 1.4.1 "$work/empty"
assert_status 1

# release_json <jq filter on the assets>: the draft as the API returns it.
release_json() {
  sed 's/^\([0-9a-f]*\)  \(.*\)$/{"name": "\2", "digest": "sha256:\1"}/' "$manifest" |
    jq -s "{id: 42, draft: true, assets: (. | $1)}" >"$work/release.json"
}

current="digests: the draft matches"
release_json .
run_stdin "$work/release.json" digests "$manifest"
assert_status 0
assert_contains "$out" "match the validated files: 8"

current="digests: a changed asset"
release_json '(.[0].digest) = "sha256:0000"'
run_stdin "$work/release.json" digests "$manifest"
assert_status 1
assert_contains "$out" "do not match"

current="digests: an extra asset"
release_json '. + [{name: "oras_1.4.1_extra.txt", digest: "sha256:0000"}]'
run_stdin "$work/release.json" digests "$manifest"
assert_status 1
assert_contains "$out" "oras_1.4.1_extra.txt"

current="digests: a missing asset"
release_json '.[1:]'
run_stdin "$work/release.json" digests "$manifest"
assert_status 1

current="digests: an asset without a digest"
release_json '(.[0].digest) = null'
run_stdin "$work/release.json" digests "$manifest"
assert_status 1
assert_contains "$out" "no-digest"

current="draft-id"
cat >"$work/releases.json" <<'EOF'
[{"id": 1, "draft": false, "tag_name": "v1.4.0"},
 {"id": 2, "draft": true, "tag_name": "v1.4.1"},
 {"id": 3, "draft": false, "tag_name": "v1.4.1"},
 {"id": 4, "draft": true, "tag_name": "v1.5.0-rc.1"}]
EOF
run_stdin "$work/releases.json" draft-id v1.4.1
assert_status 0
[[ $out == 2 ]] || fail "expected draft 2, got $out"
run_stdin "$work/releases.json" draft-id v1.4.2
assert_status 1
assert_contains "$out" "found: none"
jq '. + [{"id": 5, "draft": true, "tag_name": "v1.4.1"}]' "$work/releases.json" >"$work/two-drafts.json"
run_stdin "$work/two-drafts.json" draft-id v1.4.1
assert_status 1
assert_contains "$out" "found: 2 5"

### make-latest and notes

current="make-latest"
for c in "1.4.1 v1.4.0 true" "1.4.1 v1.4.1 true" "1.10.0 v1.9.3 true" "1.3.5 v1.4.0 false" \
  "1.5.0-rc.1 v1.4.0 false" "2.0.0-alpha v1.9.0 false" "1.0.0 '' true"; do
  eval "set -- $c"
  run make-latest "$1" "$2"
  [[ $status -eq 0 && $out == "$3" ]] || fail "make-latest $1 over '$2': want $3, got $out"
done
run make-latest v1.4.1 v1.4.0
assert_status 1
assert_contains "$out" "invalid version: v1.4.1"

current="notes"
run notes 1.4.1
assert_status 0
assert_contains "$out" "## Verification"
assert_contains "$out" "gh attestation verify oras_1.4.1_linux_amd64.tar.gz --repo oras-project/oras"

manual=$work/manual
scripts=${script%/*}
mkdir -p "$manual/scripts"
git init -q "$manual"
cp -p "$scripts"/{version-file,release-verify}.sh "$manual/scripts/"
sed "s/^RELEASE_SIGNING_KEY=.*/RELEASE_SIGNING_KEY=$key/" \
  "$scripts/release.sh" >"$manual/scripts/release.sh"
cp -r "$work/good" "$manual/_dist"
fixture releases <<<'[{"id":2,"tag_name":"v1.4.1","draft":true}]'
fixture releases/2 <<<'{"id":2,"body":"Old notes"}'
fixture releases/latest <<<'{"tag_name":"v1.5.0"}'
run_publish() {
  current=$1
  fixture releases/tags/v1.4.1 <<<"$2"
  : >"$GH_LOG"
  status=0
  out=$(cd "$manual" && bash scripts/release.sh publish 1.4.1 2>&1) || status=$?
  log=$(<"$GH_LOG")
  assert_contains "$log" releases/tags/v1.4.1
}
run_publish publish-wrong-id '{"id":99,"draft":false}'
assert_status 1
[[ $log != *"workflow run"* ]] || fail "unexpected workflow"
run_publish publish-backport '{"id":2,"draft":false}'
assert_status 0
[[ $(grep -c PATCH <<<"$log" || true) -eq 1 ]] || fail "expected 1 PATCH"
patch=$(awk '/^gh /{p=/PATCH/} p' <<<"$log")
for field in releases/2 "-f tag_name=v1.4.1" "-F draft=false" \
  "-F prerelease=false" "-f make_latest=false" "-f body=Old notes" \
  "## Verification"
do
  assert_contains "$patch" "$field"
done
assert_contains "$log" "gh workflow run release-snap.yml"

current="publish-rerun"
cp -r "$work/good" "$manual/_dist"
fixture releases <<<'[{"id":2,"tag_name":"v1.4.1","draft":false}]'
: >"$GH_LOG"
status=0
out=$(cd "$manual" && bash scripts/release.sh publish 1.4.1 2>&1) || status=$?
log=$(<"$GH_LOG")
assert_status 0
[[ $log != *PATCH* ]] || fail "unexpected PATCH"
[[ $(grep -Fc "gh workflow run release-snap.yml" <<<"$log" || true) -eq 1 ]] || fail "expected 1 workflow run"
[[ ! -e "$manual/_dist" ]] || fail "_dist not cleaned"

current="publish-placeholder"
cp -r "$work/good" "$manual/_dist"
fixture releases <<<'[{"id":99,"tag_name":"v1.4.1","draft":false},{"id":2,"tag_name":"v1.4.1","draft":true}]'
: >"$GH_LOG"
status=0
out=$(cd "$manual" && bash scripts/release.sh publish 1.4.1 2>&1) || status=$?
log=$(<"$GH_LOG")
assert_status 1
assert_contains "$out" "a draft for it is left"
[[ $log != *PATCH* && $log != *"workflow run"* ]] || fail "unexpected publish"

current="usage"
run assets 1.4.1
assert_status 2

if [[ $failures -gt 0 ]]; then
  echo "${failures} check(s) failed" >&2
  exit 1
fi
echo "All release-verify.sh tests passed"
