#!/usr/bin/env bash
# Helpers for the release workflows: create the next v* release tag from a
# dev -> main merge, and verify an existing release tag before publishing.
set -euo pipefail

REMOTE="${REMOTE:-origin}"
MAIN_REF="${MAIN_REF:-${REMOTE}/main}"
RELEASE_TAG_REGEX='^v(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)$'

RELEASE_TYPE=""
NEXT_VERSION=""

fail() {
  echo "ERROR: $*" >&2
  exit 1
}

write_summary() {
  if [[ -n "${GITHUB_STEP_SUMMARY:-}" ]]; then
    printf '%s\n' "$*" >> "$GITHUB_STEP_SUMMARY"
  fi
}

fetch_main_and_tags() {
  git fetch "$REMOTE" "+refs/heads/main:refs/remotes/${REMOTE}/main" --tags --force >/dev/null
}

# Sets RELEASE_TYPE for a release merge commit. A missing Release-Type anywhere
# leaves RELEASE_TYPE empty. Any malformed or misplaced trailer fails the run.
detect_release_type() {
  local sha="$1"
  local message occurrences parents parent_count
  message="$(git show -s --format=%B "$sha")"
  occurrences="$(printf '%s\n' "$message" | grep -c 'Release-Type' || true)"
  RELEASE_TYPE=""
  if [[ "$occurrences" -eq 0 ]]; then
    return 0
  fi

  [[ "$occurrences" -eq 1 ]] || fail "commit $sha contains multiple Release-Type lines"
  parents="$(git show -s --format=%P "$sha")"
  parent_count="$(wc -w <<<"$parents" | tr -d ' ')"
  [[ "$parent_count" -ge 2 ]] || fail "commit $sha is not a merge commit created with --no-ff"

  local -a lines=()
  mapfile -t lines < <(printf '%s\n' "$message" | sed -e 's/\r$//' -e 's/[[:space:]]*$//')
  while [[ "${#lines[@]}" -gt 0 && -z "${lines[${#lines[@]}-1]}" ]]; do
    unset 'lines[${#lines[@]}-1]'
  done
  local last_index=$(( ${#lines[@]} - 1 ))
  [[ "$last_index" -ge 3 ]] || fail "commit $sha is missing the merge body or the Release-Type trailer"
  [[ -z "${lines[$((last_index - 1))]}" ]] || fail "Release-Type must be the last paragraph after a blank line"

  local has_body=false i
  for ((i = 1; i < last_index - 1; i++)); do
    if [[ -n "${lines[$i]}" ]]; then
      has_body=true
      break
    fi
  done
  [[ "$has_body" == "true" ]] || fail "merge commit $sha must describe the source branch and changes"

  local trailer="${lines[$last_index]}"
  [[ "$trailer" =~ ^Release-Type:\ (minor|patch|major)$ ]] || fail "invalid Release-Type trailer: $trailer"
  RELEASE_TYPE="${BASH_REMATCH[1]}"
}

# Sets LATEST_TAG to the highest stable v* tag reachable from the given commit.
find_latest_tag() {
  local rev="$1" tag sorted
  LATEST_TAG="v0.0.0"
  while IFS= read -r tag; do
    [[ "$tag" =~ $RELEASE_TAG_REGEX ]] || continue
    sorted="$(printf '%s\n%s\n' "$LATEST_TAG" "$tag" | sort -V | tail -n 1)"
    if [[ "$sorted" == "$tag" ]]; then
      LATEST_TAG="$tag"
    fi
  done < <(git tag -l 'v*' --merged "$rev")
}

compute_next_version() {
  local type="$1" base="$2" major minor patch
  IFS='.' read -r major minor patch <<< "${base#v}"
  case "$type" in
    major) NEXT_VERSION="v$((major + 1)).0.0" ;;
    minor) NEXT_VERSION="v${major}.$((minor + 1)).0" ;;
    patch) NEXT_VERSION="v${major}.${minor}.$((patch + 1))" ;;
    *) fail "unsupported Release-Type: $type" ;;
  esac
}

create_tag() {
  local event="${EVENT_NAME:-push}"
  local target
  fetch_main_and_tags

  if [[ "$event" == "push" ]]; then
    [[ -n "${PUSH_SHA:-}" ]] || fail "PUSH_SHA is required for push events"
    target="$PUSH_SHA"
  else
    target="${INPUT_COMMIT:-$(git rev-parse "$MAIN_REF")}"
  fi
  target="$(git rev-parse --verify "${target}^{commit}")" || fail "target $target is not a commit"
  git merge-base --is-ancestor "$target" "$MAIN_REF" || fail "commit $target is not on $MAIN_REF"

  detect_release_type "$target"
  if [[ -z "$RELEASE_TYPE" ]]; then
    echo "No Release-Type trailer on $target; skipping release tag creation."
    write_summary "No Release-Type trailer on \`$target\`; skipped release."
    return 0
  fi

  if [[ "$RELEASE_TYPE" == "major" ]]; then
    if [[ "$event" != "workflow_dispatch" || "${AUTHORIZE_MAJOR:-false}" != "true" ]]; then
      fail "major releases require an explicit workflow_dispatch with authorize_major=true"
    fi
  fi

  find_latest_tag "${target}^1"
  compute_next_version "$RELEASE_TYPE" "$LATEST_TAG"

  if git rev-parse -q --verify "refs/tags/$NEXT_VERSION" >/dev/null 2>&1; then
    fail "tag $NEXT_VERSION already exists locally"
  fi
  local remote_tag
  remote_tag="$(git ls-remote --tags "$REMOTE" "refs/tags/$NEXT_VERSION")" || fail "failed to check remote tag $NEXT_VERSION"
  [[ -z "$remote_tag" ]] || fail "tag $NEXT_VERSION already exists on $REMOTE"

  git -c user.name="github-actions[bot]" \
    -c user.email="41898282+github-actions[bot]@users.noreply.github.com" \
    tag -a "$NEXT_VERSION" -m "MCPProxy $NEXT_VERSION" "$target"
  if ! git push "$REMOTE" "refs/tags/$NEXT_VERSION"; then
    git tag -d "$NEXT_VERSION" >/dev/null 2>&1 || true
    fail "failed to push tag $NEXT_VERSION"
  fi

  echo "Created $NEXT_VERSION ($RELEASE_TYPE from $LATEST_TAG) at $target"
  gh workflow run release-publish.yml --ref main -f "tag=$NEXT_VERSION"
  write_summary "Created release tag \`$NEXT_VERSION\` at \`$target\` and dispatched \`release-publish.yml\`."
}

verify_tag() {
  local tag="${TAG:-}"
  [[ "$tag" =~ $RELEASE_TAG_REGEX ]] || fail "TAG must match vMAJOR.MINOR.PATCH"
  fetch_main_and_tags

  local object_type sha
  object_type="$(git cat-file -t "refs/tags/$tag" 2>/dev/null || true)"
  [[ "$object_type" == "tag" ]] || fail "tag $tag must be an annotated tag"
  sha="$(git rev-parse --verify "${tag}^{commit}")" || fail "tag $tag does not point to a commit"
  git merge-base --is-ancestor "$sha" "$MAIN_REF" || fail "tag $tag commit $sha is not on $MAIN_REF"

  detect_release_type "$sha"
  [[ -n "$RELEASE_TYPE" ]] || fail "release commit $sha has no valid Release-Type trailer"
  find_latest_tag "${sha}^1"
  compute_next_version "$RELEASE_TYPE" "$LATEST_TAG"
  if [[ "$tag" != "$NEXT_VERSION" ]]; then
    fail "tag $tag does not match expected $NEXT_VERSION ($RELEASE_TYPE after $LATEST_TAG)"
  fi

  if [[ -n "${GITHUB_OUTPUT:-}" ]]; then
    echo "sha=$sha" >> "$GITHUB_OUTPUT"
  fi
  echo "Verified $tag ($RELEASE_TYPE) at $sha on $MAIN_REF"
}

case "${1:-}" in
  create-tag) create_tag ;;
  verify-tag) verify_tag ;;
  *) fail "usage: $0 {create-tag|verify-tag}" ;;
esac
