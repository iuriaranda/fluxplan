#!/usr/bin/env bash
set -euo pipefail
api="repos/$GITHUB_REPOSITORY"
version=${BRANCH#release-}
stage="merged release pull request verification"
report_failure() {
  status=$?
  if (( status != 0 )); then
    echo "Release $version failed during $stage." >&2
    TAG=$version bash scripts/release-feedback.sh failed "$stage"
  fi
  exit "$status"
}
trap report_failure EXIT

pr=$(gh api "$api/pulls/$PR")
jq -e --arg repo "$GITHUB_REPOSITORY" --arg branch "$BRANCH" '
  .merged == true and .base.ref == "main" and
  .head.ref == $branch and .head.repo.full_name == $repo and .user.login == "github-actions[bot]"' <<< "$pr" >/dev/null
stage="release branch name verification"
[[ "$BRANCH" =~ ^release-v[0-9]+\.[0-9]+\.[0-9]+$ ]]
head=$(jq -r .head.sha <<< "$pr")
stage="repository owner approval (the latest review must approve the merged head)"
reviews=$(gh api --paginate --slurp "$api/pulls/$PR/reviews")
jq -e --arg head "$head" '
  [ .[][] | select(.author_association == "OWNER" and .state != "COMMENTED" and .state != "PENDING") ]
  | last | .state == "APPROVED" and .commit_id == $head' <<< "$reviews" >/dev/null

merge=$(jq -r .merge_commit_sha <<< "$pr")
stage="merge commit membership on main"
git fetch --no-tags origin main
git merge-base --is-ancestor "$merge" FETCH_HEAD
base=$(git rev-parse "$merge^1")
stage="candidate head and parent verification"
git fetch --no-tags origin "refs/pull/$PR/head"
test "$(git rev-parse FETCH_HEAD)" = "$head"
test "$(git show -s --format=%P "$head")" = "$base"
stage="candidate commit subject verification"
test "$(git show -s --format=%s "$head")" = "chore(release): prepare $version"
stage="recorded candidate digest verification"
digest=$(git show -s --format=%b "$head" | sed -n 's/^Candidate: //p')
[[ "$digest" =~ ^sha256:[0-9a-f]{64}$ ]]

for workflow in ci.yml live.yml; do
  stage="$workflow success on the merged head"
  state=$(gh api --method GET "$api/actions/workflows/$workflow/runs" -f event=pull_request \
    -f head_sha="$head" -f branch="$BRANCH" --jq \
    ".workflow_runs | map(select(any(.pull_requests[]; .number == $PR))) | first | select(.status == \"completed\") | .conclusion")
  if [[ "$state" != success ]]; then
    echo "$workflow has no successful completed pull_request run on $head" >&2
    exit 1
  fi
done
stage="version tag availability"
existing=$(git ls-remote origin "refs/tags/$version")
test -z "$existing"
stage="release-candidate image digest verification"
test "$(bash scripts/image-digest.sh "$IMAGE:$version-rc.1")" = "$digest"
stage="release-candidate signature verification"
cosign verify --certificate-identity "https://github.com/$GITHUB_REPOSITORY/.github/workflows/release-candidate.yml@refs/heads/main" \
  --certificate-oidc-issuer https://token.actions.githubusercontent.com "$IMAGE@$digest"

# Reproduce the approved changes from main as it stood immediately before the merge.
stage="candidate tree verification"
git switch --detach "$base"
python3 scripts/release-pin.py write "$version" "$digest"
git add action.yml README.md
tree=$(git write-tree)
test "$(git rev-parse "$head^{tree}")" = "$tree"
stage="merged tree verification"
test "$(git rev-parse "$merge^{tree}")" = "$tree"
git restore --source=HEAD --staged --worktree action.yml README.md
git switch --detach "$merge"
stage="merged action pin verification"
python3 scripts/release-pin.py check "$version" "$digest"

stage="image promotion"
docker buildx imagetools create --tag "$IMAGE:$version" "$IMAGE@$digest"
stage="published image digest verification"
test "$(bash scripts/image-digest.sh "$IMAGE:$version")" = "$digest"
stage="version tagging"
git push --force-with-lease="refs/tags/$version:" origin "$merge:refs/tags/$version"
stage="release workflow dispatch"
gh workflow run release.yml --ref "refs/tags/$version"
