#!/usr/bin/env bash
set -euo pipefail

verify_candidate() {
  local tree candidate
  tree=$(git rev-parse 'HEAD^{tree}')
  while IFS= read -r candidate; do
    if git merge-base --is-ancestor "$candidate" HEAD &&
      [[ "$(git rev-parse "$candidate^{tree}")" == "$tree" ]]; then
      printf 'Verified pre-master candidate %s, tree %s\n' "$candidate" "$tree"
      return
    fi
  done < <(gh api --method GET "repos/$GITHUB_REPOSITORY/actions/workflows/check.yml/runs" \
    -f branch=pre-master -f event=push -f status=success -F per_page=30 --jq '.workflow_runs[].head_sha')
  echo 'No successful pre-master push has the same source tree. Validate the final tree on pre-master before retrying.' >&2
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
  if [[ "$GITHUB_REF" != refs/heads/master || "$GITHUB_EVENT_NAME" != push && "$GITHUB_EVENT_NAME" != workflow_dispatch ]]; then
    echo 'Only trusted master events can publish.' >&2
    return 1
  fi
  if ! current_master; then
    echo 'Superseded master run. The current release will publish its own images.'
    return
  fi
  printf '%s' "$GH_TOKEN" | docker login ghcr.io --username "$GITHUB_ACTOR" --password-stdin
  local name image local_image tag digest
  local -a references=()
  for name in "$@"; do
    local_image="$name:local"
    if [[ "$name" == admin ]]; then local_image=librecosta-admin:local; fi
    image="ghcr.io/librecosta/$name"
    tag="$image:sha-$GITHUB_SHA"
    docker tag "$local_image" "$tag"
    docker push "$tag"
    docker image rm "$tag"
    docker pull --platform linux/amd64 "$tag"
    digest=$(docker image inspect --format '{{range .RepoDigests}}{{println .}}{{end}}' "$tag" | grep -F "$image@")
    [[ "$(docker image inspect --format '{{.Os}}/{{.Architecture}}' "$tag")" == linux/amd64 ]]
    [[ "$(docker image inspect --format '{{index .Config.Labels "org.opencontainers.image.revision"}}' "$tag")" == "$GITHUB_SHA" ]]
    [[ "$(docker image inspect --format '{{index .Config.Labels "org.opencontainers.image.source"}}' "$tag")" == "https://github.com/$GITHUB_REPOSITORY" ]]
    [[ "$(docker image inspect --format '{{index .Config.Labels "org.opencontainers.image.version"}}' "$tag")" == "$RELEASE_VERSION" ]]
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
  verify-candidate) verify_candidate ;;
  version) version ;;
  publish) shift; publish "$@" ;;
  *) exit 2 ;;
esac
