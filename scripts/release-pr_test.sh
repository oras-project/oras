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

# Tests scripts/release-pr.sh against throwaway git repositories.
#
# Usage: scripts/release-pr_test.sh

set -euo pipefail

script="$(cd "$(dirname "$0")" && pwd)/release-pr.sh"
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
unset GITHUB_OUTPUT GITHUB_STEP_SUMMARY RELEASE_PR_HEAD RELEASE_NOTES_FILE RELEASE_COMMENT_FILE

failures=0
current=""
fail() {
  echo "FAIL [$current]: $*" >&2
  failures=$((failures + 1))
}
assert_contains() {
  [[ $1 == *"$2"* ]] || fail "expected output to contain: $2"$'\n'"--- output ---"$'\n'"$1"
}
assert_not_contains() {
  [[ $1 != *"$2"* ]] || fail "expected output not to contain: $2"$'\n'"--- output ---"$'\n'"$1"
}
assert_status() {
  [[ $status -eq $1 ]] || fail "expected exit status $1, got $status"$'\n'"--- output ---"$'\n'"$out"
}

# new_repo <name>: a repo whose main has the version file and a v1.4.0 tag.
new_repo() {
  current=$1
  repo_dir="$work/$1"
  git init -q -b main "$repo_dir"
  cd "$repo_dir"
  git config user.name tester
  git config user.email tester@example.com
  git config commit.gpgsign false
  git config tag.gpgsign false
  mkdir -p internal/version
  cat >internal/version/version.go <<'EOF'
package version

var (
	// Version is the current version of the oras.
	Version = "1.4.0"
	// BuildMetadata is the extra build time data
	BuildMetadata = "unreleased"
)
EOF
  git add internal
  git commit -q -m "initial"
  git tag -a v1.4.0 -m v1.4.0
}
commit() {
  git commit -q --allow-empty -m "$1"
}
dependabot() {
  git commit -q --allow-empty --author 'dependabot[bot] <49699333+dependabot[bot]@users.noreply.github.com>' -m "$1"
}
fork_merge() {
  git checkout -q -b advisory
  commit "fix: escape the path"
  git checkout -q main
  git merge -q --no-ff -m "Merge commit from fork" advisory
  git branch -q -D advisory
}
run() {
  status=0
  out=$("$script" "$@" 2>&1) || status=$?
}

new_repo feat
commit "fix(push): keep the tag (#10)"
commit "feat(check): add --format (#11)"
commit "docs: fix a typo (#12)"
run --dry-run
assert_status 0
assert_contains "$out" "version=v1.5.0"
assert_contains "$out" "reason=minor: 1 feat and 0 breaking commit(s) since v1.4.0"
assert_contains "$out" "feat(check): add --format (#11)"
assert_contains "$out" "### Changes since v1.4.0"
assert_contains "$out" $'#### New features\n\n- feat(check): add --format (#11)'
assert_contains "$out" $'#### Bug fixes\n\n- fix(push): keep the tag (#10)'
assert_contains "$out" $'#### Other\n\n- docs: fix a typo (#12)'
assert_contains "$out" 'Dry run: would open "release: ORAS CLI v1.5.0" against main from chore/release-v1.5.0.'
assert_contains "$(cat internal/version/version.go)" 'Version = "1.4.0"'

new_repo fix-only
commit "fix: one (#20)"
commit "test: two (#21)"
run --dry-run
assert_status 0
assert_contains "$out" "version=v1.4.1"
assert_contains "$out" "reason=patch: 2 commit(s) since v1.4.0, none of them feat or breaking"
assert_not_contains "$out" "#### New features"

new_repo breaking
commit "fix: one (#30)"
commit "feat(restore)!: restore to a namespace (#31)"
run --dry-run
assert_status 0
assert_contains "$out" "version=v1.5.0"
assert_contains "$out" "reason=minor: 0 feat and 1 breaking commit(s) since v1.4.0"
assert_contains "$out" $'#### Breaking changes\n\n- feat(restore)!: restore to a namespace (#31)'
assert_not_contains "$out" "#### New features"
assert_contains "$out" '"release: ORAS CLI v1.5.0"'

new_repo breaking-footer
git commit -q --allow-empty -m "fix: drop the old flag (#40)" -m "BREAKING CHANGE: --old is gone"
run --dry-run
assert_status 0
assert_contains "$out" "version=v1.5.0"
assert_contains "$out" $'#### Breaking changes\n\n- fix: drop the old flag (#40)'
assert_not_contains "$out" "#### Bug fixes"

new_repo fork-merge
fork_merge
run --dry-run
assert_status 0
assert_contains "$out" "version=v1.4.1"
assert_contains "$out" "#### Security fixes"
assert_contains "$out" "- TODO: describe and link the advisory for $(git rev-parse --short HEAD) (Merge commit from fork)"
assert_not_contains "$out" "escape the path"

new_repo fork-merge-and-feat
commit "feat: new thing (#50)"
fork_merge
run --dry-run
assert_status 0
assert_contains "$out" "version=v1.5.0"
assert_contains "$out" "#### Security fixes"
assert_contains "$out" "- feat: new thing (#50)"

new_repo no-changes
run --dry-run
assert_status 0
assert_contains "$out" "skip=true"
assert_contains "$out" "reason=no commits on main since v1.4.0"

new_repo release-commit-only
commit "release: ORAS CLI v1.4.0 (#60)"
run --dry-run
assert_status 0
assert_contains "$out" "skip=true"

new_repo dependabot-only
dependabot "build(deps): bump golang.org/x/term from 0.47.0 to 0.48.0 (#12)"
dependabot "build(deps): bump actions/checkout from 6 to 7 (#3)"
run --dry-run
assert_status 0
assert_contains "$out" "version=v1.4.1"
assert_contains "$out" $'#### Dependencies\n\n- Dependency updates from Dependabot (#3, #12)'
assert_not_contains "$out" "#### Other"

new_repo rc-and-untagged
commit "feat: one (#70)"
git tag -a v1.5.0-rc.1 -m rc
commit "fix: two (#71)"
git tag untagged-82326db59e6888e8f3fd
run --dry-run
assert_status 0
assert_contains "$out" "### Changes since v1.4.0"
assert_contains "$out" "version=v1.5.0"
assert_contains "$out" "- feat: one (#70)"

new_repo tag-exists
commit "fix: one (#80)"
git tag -a v1.4.1 -m v1.4.1 HEAD~1
run --dry-run
assert_status 1
assert_contains "$out" "error: tag v1.4.1 already exists but is not reachable"

new_repo patch-on-patch
commit "fix: one (#90)"
git tag -a v1.4.1 -m v1.4.1
commit "fix: two (#91)"
run --dry-run
assert_status 0
assert_contains "$out" "version=v1.4.2"
assert_not_contains "$out" "fix: one"

new_repo write
commit "feat: one (#100)"
export RELEASE_NOTES_FILE="$work/notes.md" RELEASE_COMMENT_FILE="$work/comment.md" GITHUB_OUTPUT="$work/output"
: >"$GITHUB_OUTPUT"
run
assert_status 0
assert_contains "$(cat internal/version/version.go)" 'Version = "1.5.0"'
assert_contains "$(cat internal/version/version.go)" 'BuildMetadata = ""'
assert_contains "$(cat "$RELEASE_NOTES_FILE")" "- feat: one (#100)"
assert_not_contains "$(cat "$RELEASE_NOTES_FILE")" "Commits that decided"
assert_contains "$(cat "$RELEASE_COMMENT_FILE")" "**v1.5.0**: minor: 1 feat and 0 breaking commit(s) since v1.4.0."
assert_contains "$(cat "$RELEASE_COMMENT_FILE")" "- $(git rev-parse --short HEAD) feat: one (#100)"
assert_contains "$(cat "$GITHUB_OUTPUT")" $'skip=false\nversion=v1.5.0\nsha='"$(git rev-parse HEAD)"
unset RELEASE_NOTES_FILE RELEASE_COMMENT_FILE GITHUB_OUTPUT

new_repo write-wrong-checkout
commit "fix: one (#110)"
git checkout -q HEAD~1
run
assert_status 1
assert_contains "$out" "error: check out"
assert_contains "$(cat internal/version/version.go)" 'Version = "1.4.0"'

new_repo pinned-head
commit "fix: one (#120)"
planned=$(git rev-parse HEAD)
commit "feat: after the plan (#121)"
RELEASE_PR_HEAD=$planned run --dry-run
assert_status 0
assert_contains "$out" "version=v1.4.1"
assert_contains "$out" "sha=$planned"

new_repo title-injection
# shellcheck disable=SC2016 # the title must reach the script unexpanded
commit 'fix: handle $(touch pwned) and `touch pwned2` (#130)'
run --dry-run
assert_status 0
# shellcheck disable=SC2016
assert_contains "$out" '- fix: handle $(touch pwned) and `touch pwned2` (#130)'
[[ ! -e pwned && ! -e pwned2 ]] || fail "a commit title was executed"

new_repo bad-args
run --bogus
assert_status 2
assert_contains "$out" "usage:"

if [[ $failures -ne 0 ]]; then
  echo "$failures failure(s)" >&2
  exit 1
fi
echo "All release-pr.sh tests passed."
