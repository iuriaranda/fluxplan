#!/usr/bin/env bash
set -euo pipefail
api="repos/$GITHUB_REPOSITORY"
pr=$(gh api "$api/pulls/$PR")
jq -e --arg repo "$GITHUB_REPOSITORY" '
  .state == "open" and .draft == false and .base.ref == "main" and
  .head.repo.full_name == $repo and .user.login == "github-actions[bot]"' <<< "$pr" >/dev/null
branch=$(jq -r .head.ref <<< "$pr")
[[ "$branch" =~ ^release-(v[0-9]+\.[0-9]+\.[0-9]+)$ ]]
version=${BASH_REMATCH[1]}
head=$(jq -r .head.sha <<< "$pr")
base=$(git rev-parse origin/main)
git fetch --no-tags origin "refs/heads/$branch"
test "$(git rev-parse FETCH_HEAD)" = "$head"
test "$(git show -s --format=%P "$head")" = "$base"
test "$(git show -s --format=%s "$head")" = "chore(release): prepare $version"
digest=$(git show -s --format=%b "$head" | sed -n 's/^Candidate: //p')
[[ "$digest" =~ ^sha256:[0-9a-f]{64}$ ]]

reviews=$(gh api --paginate --slurp "$api/pulls/$PR/reviews")
jq -e --arg head "$head" '
  [ .[][] | select(.author_association == "OWNER" and .state != "COMMENTED" and .state != "PENDING") ]
  | last | .state == "APPROVED" and .commit_id == $head' <<< "$reviews" >/dev/null

for workflow in ci.yml live.yml; do
  state=$(gh api --method GET "$api/actions/workflows/$workflow/runs" -f event=pull_request \
    -f head_sha="$head" -f branch="$branch" --jq \
    ".workflow_runs | map(select(any(.pull_requests[]; .number == $PR))) | first | select(.status == \"completed\") | .conclusion")
  if [[ "$state" != success ]]; then
    echo "$workflow has no successful completed pull_request run on $head" >&2
    exit 1
  fi
done
test -z "$(git ls-remote origin "refs/tags/$version")"
test "$(bash scripts/image-digest.sh "$IMAGE:$version-rc.1")" = "$digest"
cosign verify --certificate-identity "https://github.com/$GITHUB_REPOSITORY/.github/workflows/release-candidate.yml@refs/heads/main" \
  --certificate-oidc-issuer https://token.actions.githubusercontent.com "$IMAGE@$digest"

# Generate the entire expected tree from trusted main, and compare it to the approved commit.
git switch --detach "$base"
python3 scripts/release-pin.py write "$version" "$digest"
git add action.yml README.md
tree=$(git write-tree)
test "$(git rev-parse "$head^{tree}")" = "$tree"
git restore --source=HEAD --staged --worktree action.yml README.md
test "$(gh api "$api/pulls/$PR" --jq .head.sha)" = "$head"
test "$(gh api "$api/git/ref/heads/main" --jq .object.sha)" = "$base"
TAG=$version bash scripts/release-feedback.sh started
stage="image promotion"
report_failure() {
  status=$?
  if (( status != 0 )); then
    TAG=$version bash scripts/release-feedback.sh failed "$stage"
  fi
  exit "$status"
}
trap report_failure EXIT

docker buildx imagetools create --tag "$IMAGE:$version" "$IMAGE@$digest"
test "$(bash scripts/image-digest.sh "$IMAGE:$version")" = "$digest"

stage="squash merge"
test "$(gh api "$api/git/ref/heads/main" --jq .object.sha)" = "$base"
merge=$(gh api --method PUT "$api/pulls/$PR/merge" -f merge_method=squash \
  -f sha="$head" -f commit_title="chore(release): $version" --jq 'select(.merged) | .sha')
test -n "$merge"
stage="merge verification"
git fetch --no-tags origin main
git merge-base --is-ancestor "$merge" FETCH_HEAD
test "$(git rev-parse "$merge^{tree}")" = "$tree"
git switch --detach "$merge"
test "$(bash scripts/image-digest.sh "$IMAGE:$version")" = "$digest"
python3 scripts/release-pin.py check "$version" "$digest"
stage="version tagging"
git push origin "$merge:refs/tags/$version"
stage="release workflow dispatch"
gh workflow run release.yml --ref "refs/tags/$version"
