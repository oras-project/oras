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

# Plans the monthly release PR for main, as described in RELEASING.md.
#
# Usage: scripts/release-pr.sh [--dry-run]
#
# Picks the next version from the latest stable tag, prints the commits that
# decided it, and drafts release notes from the commit history. Without
# --dry-run it also sets that version in internal/version/version.go, which
# must be checked out at the planned commit. The release-pr workflow opens the
# PR. The version comes from git. Author credits come from the pull request
# author, looked up with gh when it is authenticated. Without gh, jq, or a
# token, the notes omit the credits and the run still succeeds.
#
# Environment:
#   RELEASE_PR_HEAD         commit to release (default origin/main, or main if
#                           there is no remote-tracking ref)
#   RELEASE_NOTES_FILE      if set, the draft notes (the PR body) are written to it
#   RELEASE_COMMENT_FILE    if set, the version decision (a PR comment) is written to it
#   RELEASE_PR_AUTHORS_FILE if set, "<number> <login>" lines replace the gh lookup
#   GITHUB_REPOSITORY       owner/repo for the lookup (default oras-project/oras)
#   GITHUB_OUTPUT           if set, skip, version, sha and reason are written to it
#   GITHUB_STEP_SUMMARY     if set, the decision and notes are appended to it
#
# Requires bash and git. The clone needs full history and tags. Crediting
# authors also needs gh and jq, unless RELEASE_PR_AUTHORS_FILE is set.

set -euo pipefail

# shellcheck source=scripts/version-file.sh
source "$(dirname "${BASH_SOURCE[0]}")/version-file.sh"

version_file="internal/version/version.go"

usage() {
  echo "usage: $0 [--dry-run]" >&2
  exit 2
}

die() {
  echo "error: $*" >&2
  exit 1
}

output() {
  echo "$1=$2"
  if [[ -n ${GITHUB_OUTPUT:-} ]]; then
    echo "$1=$2" >>"$GITHUB_OUTPUT"
  fi
}

summary() {
  if [[ -n ${GITHUB_STEP_SUMMARY:-} ]]; then
    printf '%s\n' "$@" >>"$GITHUB_STEP_SUMMARY"
  fi
}

# "<number>\t<login>" lines. Empty until load_pr_authors runs.
pr_authors=""

# Login for PR number, or empty when it was not looked up.
author_of() {
  local number=$1 n login
  while IFS=$'\t' read -r n login; do
    [[ $n == "$number" ]] || continue
    printf '%s' "$login"
    return 0
  done <<<"$pr_authors"
  return 0
}

# " by @login", or nothing for a bot, a deleted account, or a login that is
# not safe to mention. The GitHub contributors list is built from these mentions.
mention() {
  local login=$1
  [[ -n $login && $login != ghost && $login != *'[bot]' ]] || return 0
  [[ $login =~ ^[A-Za-z0-9][A-Za-z0-9-]{0,38}$ ]] || return 0
  printf ' by @%s' "$login"
}

# A failed lookup omits credits; it does not fail the release. stderr_file, when
# given and non-empty, is the gh or jq error that explains the failure.
warn_credits() {
  local stderr_file="${2:-}"
  echo "warning: $1; omitting credits" >&2
  [[ -z $stderr_file || ! -s $stderr_file ]] || cat "$stderr_file" >&2
}

# Fills pr_authors. A failed lookup omits the credits it could not resolve;
# it does not fail the release.
load_pr_authors() {
  local numbers
  numbers=$(
    while IFS=$'\t' read -r _ _ subject; do
      [[ $subject =~ \(#([0-9]+)\)$ ]] || continue
      printf '%s\n' "${BASH_REMATCH[1]}"
    done <<<"$log" | sort -u
  )
  [[ -n $numbers ]] || return 0

  if [[ -n ${RELEASE_PR_AUTHORS_FILE:-} ]]; then
    [[ -f $RELEASE_PR_AUTHORS_FILE ]] || die "RELEASE_PR_AUTHORS_FILE not found: ${RELEASE_PR_AUTHORS_FILE}"
    local line n login
    while IFS= read -r line || [[ -n $line ]]; do
      line=${line%$'\r'}
      [[ $line =~ ^[[:space:]]*(#|$) ]] && continue
      read -r n login <<<"$line"
      [[ $n =~ ^[0-9]+$ ]] || die "RELEASE_PR_AUTHORS_FILE: want '<number> <login>', got: ${line}"
      pr_authors+="${n}"$'\t'"${login}"$'\n'
    done <"$RELEASE_PR_AUTHORS_FILE"
    return 0
  fi

  if ! command -v gh >/dev/null 2>&1 || ! command -v jq >/dev/null 2>&1; then
    echo "warning: gh and jq are required to credit pull request authors; omitting credits" >&2
    return 0
  fi

  local repo_slug owner name query n resp err_file
  repo_slug=${GITHUB_REPOSITORY:-oras-project/oras}
  [[ $repo_slug =~ ^[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+$ ]] || {
    echo "warning: GITHUB_REPOSITORY '${repo_slug}' is not owner/repo; omitting credits" >&2
    return 0
  }
  owner=${repo_slug%%/*}
  name=${repo_slug#*/}
  query="query { repository(owner: \"${owner}\", name: \"${name}\") {"
  while IFS= read -r n; do
    [[ $n =~ ^[0-9]+$ ]] || continue
    query+=" pr${n}: pullRequest(number: ${n}) { author { login __typename } }"
  done <<<"$numbers"
  query+=" } }"

  err_file=$(mktemp)
  if ! resp=$(gh api graphql -f query="$query" 2>"$err_file"); then
    # A number that is not a pull request fails the call but keeps the others.
    if ! jq -e '.data.repository | type == "object"' <<<"$resp" >/dev/null 2>&1; then
      warn_credits "could not look up pull request authors" "$err_file"
      rm -f "$err_file"
      return 0
    fi
    echo "warning: some pull request authors could not be looked up" >&2
    cat "$err_file" >&2
  fi
  if ! pr_authors=$(jq -r '
    .data.repository // {}
    | to_entries[]
    | select(.key | startswith("pr"))
    | "\(.key[2:])\t\(.value | if type == "object" then (.author // {} | if .__typename == "Bot" then "" else (.login // "") end) else "" end)"
  ' <<<"$resp" 2>"$err_file"); then
    warn_credits "could not read pull request authors" "$err_file"
    rm -f "$err_file"
    pr_authors=""
    return 0
  fi
  rm -f "$err_file"
  if [[ -z $pr_authors ]]; then
    warn_credits "pull request author lookup returned nothing"
  fi
}

# Ends the run without a release, which is not an error.
skip() {
  output skip true
  output reason "$1"
  summary "Skipped: $1"
  exit 0
}

dry_run=false
for arg in "$@"; do
  case $arg in
    --dry-run) dry_run=true ;;
    *) usage ;;
  esac
done

if [[ -n ${RELEASE_PR_HEAD:-} ]]; then
  head=$(git rev-parse -q --verify "${RELEASE_PR_HEAD}^{commit}") ||
    die "RELEASE_PR_HEAD '$RELEASE_PR_HEAD' is not a commit in this clone"
elif ! head=$(git rev-parse -q --verify "refs/remotes/origin/main^{commit}") &&
  ! head=$(git rev-parse -q --verify "refs/heads/main^{commit}"); then
  die "main not found in this clone"
fi

# --exclude '*-*' skips release candidates, and --match keeps out other tags
# such as GoReleaser's untagged-<hash>.
prev=$(git describe --tags --abbrev=0 --match 'v*' --exclude '*-*' "$head" 2>/dev/null) ||
  die "no stable vX.Y.Z tag is reachable from $head"
[[ $prev =~ ^v([0-9]+)\.([0-9]+)\.([0-9]+)$ ]] || die "latest tag '$prev' is not vX.Y.Z"
prev_major=${BASH_REMATCH[1]} prev_minor=${BASH_REMATCH[2]} prev_patch=${BASH_REMATCH[3]}

# First parent: squash merges plus one "Merge commit from fork" per advisory.
# Tab-separated sha, author, subject. A release commit alone needs no release.
log=$(git log --first-parent --format='%H%x09%an%x09%s' "${prev}..${head}" |
  grep -Ev $'^[0-9a-f]+\t[^\t]*\trelease: ORAS CLI v[0-9]' || true)
[[ -n $log ]] || skip "no commits on main since $prev"

short() { git rev-parse --short "$1"; }

# Lines of the log, rendered as "- <short sha> <subject>".
list() {
  local sha subject
  while IFS=$'\t' read -r sha _ subject; do
    [[ -n $sha ]] || continue
    echo "- $(short "$sha") ${subject}"
  done <<<"$1"
}

breaking_re='^[a-z]+(\([^)]*\))?!:'
feat_re='^feat(\([^)]*\))?:'
fix_re='^fix(\([^)]*\))?!?:'

# A breaking change is a "!" before the colon or a BREAKING CHANGE footer.
footer_shas=$(git log --first-parent -E --grep='^BREAKING[ -]CHANGE:' --format='%H' "${prev}..${head}")
breaking="" feats=""
while IFS=$'\t' read -r sha author subject; do
  if [[ $subject =~ $breaking_re ]] || grep -qx "$sha" <<<"$footer_shas"; then
    breaking+="${sha}"$'\t'"${author}"$'\t'"${subject}"$'\n'
  elif [[ $subject =~ $feat_re ]]; then
    feats+="${sha}"$'\t'"${author}"$'\t'"${subject}"$'\n'
  fi
done <<<"$log"
count=$(grep -c . <<<"$log")

# Breaking changes do not block the release or change its title. Like a feat,
# they bump the minor and are listed first in the notes.
if [[ -n $breaking || -n $feats ]]; then
  next="v${prev_major}.$((prev_minor + 1)).0"
  reason="minor: $(grep -c . <<<"${feats}" || true) feat and $(grep -c . <<<"${breaking}" || true) breaking commit(s) since $prev"
  decision=$(list "${breaking}${feats}")
else
  next="v${prev_major}.${prev_minor}.$((prev_patch + 1))"
  reason="patch: $count commit(s) since $prev, none of them feat or breaking"
  decision=$(list "$log")
fi

if git rev-parse -q --verify "refs/tags/${next}" >/dev/null; then
  die "tag $next already exists but is not reachable from $head"
fi

# Draft notes grouped by conventional-commit prefix. Commits without "(#N)"
# have no PR: today these are the security fixes merged from advisory forks.
# %an groups Dependabot. The @mention is the pull request author's login.
load_pr_authors
breaking_notes="" features="" fixes="" security="" others="" deps=""
while IFS=$'\t' read -r sha author subject; do
  [[ -n $sha ]] || continue
  if [[ ! $subject =~ ^(.*)\ \(#([0-9]+)\)$ ]]; then
    security+="- TODO: describe and link the advisory for $(short "$sha") (${subject})"$'\n'
    continue
  fi
  title=${BASH_REMATCH[1]} number=${BASH_REMATCH[2]}
  if [[ $author == "dependabot[bot]" ]]; then
    deps+="${number}"$'\n'
    continue
  fi
  line="- ${title} (#${number})$(mention "$(author_of "$number")")"
  if [[ $title =~ $breaking_re ]] || grep -qx "$sha" <<<"$footer_shas"; then
    breaking_notes+="${line}"$'\n'
  elif [[ $title =~ $feat_re ]]; then
    features+="${line}"$'\n'
  elif [[ $title =~ $fix_re ]]; then
    fixes+="${line}"$'\n'
  else
    others+="${line}"$'\n'
  fi
done <<<"$log"
if [[ -n $deps ]]; then
  deps="- Dependency updates from Dependabot ($(sort -n <<<"$deps" | grep . | sed 's/^/#/' | paste -sd, - | sed 's/,/, /g'))"$'\n'
fi

section() {
  if [[ -n $2 ]]; then
    printf '\n#### %s\n\n%s' "$1" "$2"
  fi
}

notes=$(
  printf '### Changes since %s\n\n#### Highlights\n\n' "$prev"
  printf '<!-- Summarize the release here. Move entries under Experimental, Behavior changes or Release and packaging where they fit, as in the v1.4.0 notes. This description is published word for word as the release notes. -->\n'
  section "Breaking changes" "$breaking_notes"
  section "New features" "$features"
  section "Bug fixes" "$fixes"
  section "Security fixes" "$security"
  section "Dependencies" "$deps"
  section "Other" "$others"
)

comment=$(
  printf 'Opened by the monthly release workflow. **%s**: %s.\n\n' "$next" "$reason"
  printf 'Commits that decided the version:\n\n%s\n\n' "$decision"
  printf 'Before approving, check the version (a pushed tag cannot be deleted), fill in Highlights, edit the draft notes into their final form, and replace any security-fix TODOs with advisory links. The PR description is published word for word as the release notes.\n'
)

output skip false
output version "$next"
output sha "$head"
output reason "$reason"
echo "Commits that decided the version:"
echo "$decision"
echo
echo "Draft release notes:"
echo "$notes"
summary "## ${next}" "" "${reason}" "" "$decision" "" "<details><summary>Draft notes</summary>" "" "$notes" "" "</details>"

if $dry_run; then
  echo "Dry run: would open \"release: ORAS CLI ${next}\" against main from chore/release-${next}."
  exit 0
fi

[[ $(git rev-parse HEAD) == "$head" ]] || die "check out $head before setting the version"
[[ -f $version_file ]] || die "$version_file not found; run from the repository root"
set_release_version "$version_file" "${next#v}"
if [[ -n ${RELEASE_NOTES_FILE:-} ]]; then
  printf '%s\n' "$notes" >"$RELEASE_NOTES_FILE"
fi
if [[ -n ${RELEASE_COMMENT_FILE:-} ]]; then
  printf '%s\n' "$comment" >"$RELEASE_COMMENT_FILE"
fi
echo "Set ${version_file} to ${next#v}"
