#!/usr/bin/env bash
set -euo pipefail

# Only a successful run of this repository's workflow on this exact source counts.
successful_run() {
  gh api "repos/$GITHUB_REPOSITORY/actions/workflows/check.yml/runs?event=$1&branch=develop&head_sha=$2&status=success" \
    --jq ".workflow_runs[] | select(.head_sha == \"$2\" and .head_repository.full_name == .repository.full_name) | .id"
}

verify_pr() {
  [[ "$GITHUB_HEAD_REF" == develop && "$HEAD_REPO" == "$GITHUB_REPOSITORY" ]] || {
    echo 'Use the develop branch of this repository for Release PRs.' >&2
    return 1
  }
  # Checkout is the GitHub test merge. Changes from master require a new head and validation.
  [[ "$(git show -s --format=%P HEAD)" == "$BASE_SHA $HEAD_SHA" &&
     "$(git rev-parse 'HEAD^{tree}')" == "$(git rev-parse "$HEAD_SHA^{tree}")" ]] || {
    echo 'Merge the current master into develop and validate the new tree.' >&2
    return 1
  }
  local runs id
  runs=$(successful_run push "$HEAD_SHA")
  for id in $runs; do
    if gh api "repos/$GITHUB_REPOSITORY/actions/runs/$id/jobs" \
      --jq '.jobs[] | select(.name == "check" and .conclusion == "success") | .name' | grep -qx check; then
      echo "Reusing development checks from run $id for $HEAD_SHA"
      echo 'checked=true' >> "$GITHUB_OUTPUT"
      return
    fi
  done
}

verify_release() {
  local base head extra pr runs id proof
  read -r base head extra <<< "$(git show -s --format=%P "$GITHUB_SHA")"
  [[ -n "$head" && -z "$extra" && "$(git rev-parse "$GITHUB_SHA^{tree}")" == "$(git rev-parse "$head^{tree}")" ]] || {
    echo 'Expected a two-parent merge with the exact tested develop tree.' >&2
    return 1
  }
  pr=$(gh api "repos/$GITHUB_REPOSITORY/commits/$GITHUB_SHA/pulls" \
    --jq ".[] | select(.merged_at and .merge_commit_sha == \"$GITHUB_SHA\" and .base.ref == \"master\" and .head.ref == \"develop\" and .head.sha == \"$head\" and .head.repo.full_name == .base.repo.full_name) | .number")
  [[ "$pr" =~ ^[0-9]+$ ]] || { echo 'No matching merged Release PR.' >&2; return 1; }

  runs=$(successful_run pull_request "$head")
  for id in $runs; do
    proof=$(gh api "repos/$GITHUB_REPOSITORY/actions/runs/$id/jobs" \
      --jq '.jobs[] | select(.conclusion == "success") | ("job:" + .name), (select(.name == "release") | .steps[] | select(.conclusion == "success") | .name)')
    grep -Fxq "Release PR #$pr on $base" <<< "$proof" || continue
    grep -Fxq job:release <<< "$proof" || continue
    echo "Verified Release PR #$pr, run $id, base $base, source $head, tree $(git rev-parse "$head^{tree}")"
    return
  done
  echo 'No successful Release PR validation for these exact parents.' >&2
  return 1
}

version() {
  local tags
  tags=$(git tag --points-at HEAD | sed -nE '/^v[0-9]+\.[0-9]+\.[0-9]+(-[[:alnum:].-]+)?$/p')
  if [[ "$tags" == *$'\n'* ]]; then
    echo 'Multiple release version tags point to this commit.' >&2
    return 1
  fi
  printf 'RELEASE_VERSION=%s\n' "${tags:-sha-$GITHUB_SHA}" >> "$GITHUB_ENV"
}

current_master() {
  local head
  head=$(gh api "repos/$GITHUB_REPOSITORY/git/ref/heads/master" --jq .object.sha) || exit 1
  [[ "$head" == "$GITHUB_SHA" ]]
}

publish() {
  [[ "$GITHUB_REPOSITORY" == librecosta/harvest && "$(git rev-parse HEAD)" == "$GITHUB_SHA" ]] || return 1
  if [[ "$GITHUB_REF" != refs/heads/master || "$GITHUB_EVENT_NAME" != push && "$GITHUB_EVENT_NAME" != workflow_dispatch ]]; then
    echo 'Only trusted master events can publish.' >&2
    return 1
  fi
  if [[ "$GITHUB_EVENT_NAME" == push ]] && ! current_master; then
    echo 'Superseded master run. The current release will publish its own images.'
    return
  fi
  printf '%s' "$GH_TOKEN" | docker login ghcr.io --username "$GITHUB_ACTOR" --password-stdin
  local name image local_image tag digest result version_label
  local -a references=()
  for name in "$@"; do
    local_image="$name:local"
    if [[ "$name" == admin ]]; then local_image=librecosta-admin:local; fi
    image="ghcr.io/librecosta/$name"
    tag="$image:sha-$GITHUB_SHA"
    # An interrupted publication can resume without replacing an existing SHA tag.
    if ! result=$(docker pull --platform linux/amd64 "$tag" 2>&1); then
      case "$result" in
        *"manifest unknown"*|*"$tag: not found"*|*"manifest for $tag not found"*) ;;
        *) printf '%s\n' "$result" >&2; return 1 ;;
      esac
      docker tag "$local_image" "$tag"
      docker push "$tag"
      docker image rm "$tag"
      docker pull --platform linux/amd64 "$tag"
    fi
    digest=$(docker image inspect --format '{{range .RepoDigests}}{{println .}}{{end}}' "$tag" | grep -F "$image@")
    [[ "$(docker image inspect --format '{{.Os}}/{{.Architecture}}' "$tag")" == linux/amd64 ]]
    [[ "$(docker image inspect --format '{{index .Config.Labels "org.opencontainers.image.revision"}}' "$tag")" == "$GITHUB_SHA" ]]
    [[ "$(docker image inspect --format '{{index .Config.Labels "org.opencontainers.image.source"}}' "$tag")" == "https://github.com/$GITHUB_REPOSITORY" ]]
    version_label=$(docker image inspect --format '{{index .Config.Labels "org.opencontainers.image.version"}}' "$tag")
    [[ "$version_label" == "$RELEASE_VERSION" || "$version_label" == "sha-$GITHUB_SHA" ]]
    printf 'Verified registry pull %s %s\n' "$tag" "$digest" | tee -a "$GITHUB_STEP_SUMMARY"
    references+=("$digest")
  done
  if ! current_master; then
    echo 'Superseded master run. SHA tags are available; current master will promote its own images.'
    return
  fi
  if [[ "$RELEASE_VERSION" != "sha-$GITHUB_SHA" ]]; then
    for digest in "${references[@]}"; do
      image="${digest%@*}"
      docker tag "$digest" "$image:$RELEASE_VERSION"
      docker push "$image:$RELEASE_VERSION"
    done
  fi
  for digest in "${references[@]}"; do
    image="${digest%@*}"
    docker tag "$digest" "$image:latest"
    docker push "$image:latest"
  done
}

case "$1" in
  verify-pr) verify_pr ;;
  verify-release) verify_release ;;
  version) version ;;
  publish) shift; publish "$@" ;;
  *) exit 2 ;;
esac
