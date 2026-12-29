#!/usr/bin/env bash
set -euo pipefail

api="repos/$GITHUB_REPOSITORY"
stage="release pull request identity"
report_failure() {
  status=$?
  if (( status != 0 )); then
    echo "Release failed during $stage" >&2
    echo "failed_check=$stage" >> "$GITHUB_OUTPUT"
  fi
}
trap report_failure EXIT

if [[ ${GITHUB_EVENT_NAME:-} == workflow_dispatch ]]; then
  test "${GITHUB_REF:-}" = refs/heads/main
  [[ ${PR:-} =~ ^[1-9][0-9]*$ ]]
  pr=$(gh api "$api/pulls/$PR")
else
  pr=$(jq -e '.pull_request' "$GITHUB_EVENT_PATH")
fi
jq -e --arg repo "$GITHUB_REPOSITORY" '
  .merged and .base.ref == "main" and .head.repo.full_name == $repo and
  .user.login == "github-actions[bot]"' <<< "$pr" >/dev/null
branch=$(jq -r .head.ref <<< "$pr")
stage="release branch name"
[[ "$branch" =~ ^release-(v[0-9]+\.[0-9]+\.[0-9]+)$ ]]
version=${BASH_REMATCH[1]}
head=$(jq -r .head.sha <<< "$pr")
merge=$(jq -r .merge_commit_sha <<< "$pr")

stage="workflow files matching current main"
git fetch --no-tags origin main
if [[ $(git rev-parse "$merge:.github/workflows") != $(git rev-parse "origin/main:.github/workflows") ]]; then
  echo "The release cannot be published from $merge because .github/workflows differs from current main. GitHub refuses a tag created with the workflow token in that case. Prepare a new release candidate from current main." >&2
  exit 1
fi

stage="posting the release start comment"
TAG=$version bash scripts/release-feedback.sh started

stage="merge commit on main"
git merge-base --is-ancestor "$merge" origin/main
base=$(git rev-parse "$merge^1")
stage="release pull request head verification"
git fetch --no-tags origin "refs/pull/$PR/head"
test "$(git rev-parse FETCH_HEAD)" = "$head"
stage="candidate parent matching main before the merge"
test "$(git show -s --format=%P "$head")" = "$base"
stage="candidate commit subject"
test "$(git show -s --format=%s "$head")" = "chore(release): prepare $version"
stage="recorded candidate digest"
digest=$(git show -s --format=%b "$head" | sed -n 's/^Candidate: //p')
[[ "$digest" =~ ^sha256:[0-9a-f]{64}$ ]]

stage="repository owner approval on the merged head"
reviews=$(gh api --paginate --slurp "$api/pulls/$PR/reviews")
jq -e --arg head "$head" '
  [ .[][] | select(.author_association == "OWNER" and .state != "COMMENTED" and .state != "PENDING") ]
  | last | .state == "APPROVED" and .commit_id == $head' <<< "$reviews" >/dev/null

for workflow in ci.yml live.yml; do
  stage="$workflow success on the release pull request head"
  state=$(gh api --method GET "$api/actions/workflows/$workflow/runs" -f event=pull_request \
    -f head_sha="$head" -f branch="$branch" --jq \
    "[.workflow_runs[] | select(.event == \"pull_request\" and .head_sha == \"$head\" and .head_branch == \"$branch\")] | first | select(.status == \"completed\") | .conclusion")
  test "$state" = success
done
stage="version tag availability"
existing=$(git ls-remote origin "refs/tags/$version")
test -z "$existing"
stage="release-candidate image digest"
test "$(bash scripts/image-digest.sh "$IMAGE:$version-rc.1")" = "$digest"
stage="release-candidate image signature"
cosign verify --certificate-identity "https://github.com/$GITHUB_REPOSITORY/.github/workflows/release-candidate.yml@refs/heads/main" \
  --certificate-oidc-issuer https://token.actions.githubusercontent.com "$IMAGE@$digest"

# Reproduce the pin update on main as it stood immediately before the merge.
stage="expected release tree generation"
git switch --detach "$base"
python3 scripts/release-pin.py write "$version" "$digest"
git add action.yml README.md
tree=$(git write-tree)
stage="approved head tree verification"
test "$(git rev-parse "$head^{tree}")" = "$tree"
stage="merged release tree verification"
test "$(git rev-parse "$merge^{tree}")" = "$tree"
git switch --detach "$merge"
stage="merged action digest pin"
python3 scripts/release-pin.py check "$version" "$digest"

stage="image promotion"
docker buildx imagetools create --tag "$IMAGE:$version" "$IMAGE@$digest"
stage="promoted image digest verification"
test "$(bash scripts/image-digest.sh "$IMAGE:$version")" = "$digest"
stage="version tagging"
git push --force-with-lease="refs/tags/$version:" origin "$merge:refs/tags/$version"
stage="release workflow dispatch"
gh workflow run release.yml --ref "refs/tags/$version"
