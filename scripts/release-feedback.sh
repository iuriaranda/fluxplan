#!/usr/bin/env bash
set -euo pipefail

api="repos/$GITHUB_REPOSITORY"
marker="<!-- fluxplan-release-feedback: $TAG -->"
if [[ -z ${PR:-} ]]; then
  PR=$(gh api --paginate "$api/commits/$GITHUB_SHA/pulls" | jq -sr \
    --arg branch "release-$TAG" --arg sha "$GITHUB_SHA" --arg repo "$GITHUB_REPOSITORY" '
    first(.[][] | select(.merged_at and .base.ref == "main" and .head.ref == $branch and
      .head.repo.full_name == $repo and .merge_commit_sha == $sha) | .number) // empty')
fi

if [[ -n $PR ]]; then
  id=$(gh api --paginate "$api/issues/$PR/comments" | jq -sr --arg marker "$marker" '
    first(.[][] | select(.user.login == "github-actions[bot]" and
      (.body | split("\n") | index($marker))) | .id) // empty')
fi
if [[ $1 != started && -z ${id:-} ]]; then
  echo "Release feedback comment not found for $TAG." >&2
  exit 0
fi

case $1 in
  started) body="Release workflow started for $TAG." ;;
  failed) body="Release $TAG failed during $2." ;;
  published)
    image=$(sed -n 's/^  image: docker:\/\///p' action.yml)
    [[ $image =~ @sha256:[0-9a-f]{64}$ ]]
    body="Published [$TAG]($GITHUB_SERVER_URL/$GITHUB_REPOSITORY/releases/tag/$TAG).

- Merge commit on main: \`$GITHUB_SHA\`
- Version tag: \`$TAG\`
- Image: \`$image\`"
    ;;
  *) exit 2 ;;
esac
body="$marker

$body"
if [[ -n ${id:-} ]]; then
  gh api --method PATCH "$api/issues/comments/$id" -f body="$body" --silent
else
  gh api --method POST "$api/issues/$PR/comments" -f body="$body" --silent
fi
