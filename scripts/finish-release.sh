#!/usr/bin/env bash
set -euo pipefail
api="repos/$GITHUB_REPOSITORY"
pr=$(gh api "$api/pulls/$PR")
bot=$(gh api user --jq .login)
jq -e --arg repo "$GITHUB_REPOSITORY" --arg bot "$bot" '
  .state == "open" and .draft == false and .base.ref == "main" and
  .head.repo.full_name == $repo and .user.login == $bot' <<< "$pr" >/dev/null
branch=$(jq -r .head.ref <<< "$pr")
[[ "$branch" =~ ^release-(v[0-9]+\.[0-9]+\.[0-9]+)$ ]]
version=${BASH_REMATCH[1]}
head=$(jq -r .head.sha <<< "$pr")
base=$(git rev-parse origin/main)
git fetch --no-tags origin "refs/heads/$branch"
test "$(git rev-parse FETCH_HEAD)" = "$head"
candidate=$(git rev-list --reverse "$base..$head" | head -1)
test "$(git show -s --format=%P "$candidate")" = "$base"
git diff --quiet "$base" "$candidate"
test "$(git show -s --format=%s "$candidate")" = "chore(release): prepare $version"
digest=$(git show -s --format=%b "$candidate" | sed -n 's/^Candidate: //p')
[[ "$digest" =~ ^sha256:[0-9a-f]{64}$ ]]
if [[ "$candidate" != "$head" ]]; then
  test "$(git show -s --format=%P "$head")" = "$candidate"
fi

reviews=$(gh api --paginate --slurp "$api/pulls/$PR/reviews")
jq -e --arg head "$head" '
  [ .[][] | select(.user.login == "iuriaranda" and .state != "COMMENTED" and .state != "PENDING") ]
  | last | .state == "APPROVED" and .commit_id == $head' <<< "$reviews" >/dev/null

# GitHub can take a few seconds to register runs after the bot's push.
check_ci() {
  local sha=$1 mode=$2 state workflow
  for workflow in ci.yml live.yml; do
    while true; do
      test "$(gh api "$api/pulls/$PR" --jq .head.sha)" = "$sha" || return 1
      state=$(gh api --method GET "$api/actions/workflows/$workflow/runs" -f event=pull_request \
        -f head_sha="$sha" -f branch="$branch" --jq \
        ".workflow_runs | map(select(any(.pull_requests[]; .number == $PR))) | first | .conclusion // \"pending\"") || return 1
      case "$state" in
        success) break ;;
        pending) [[ "$mode" == wait ]] || return 1; sleep 15 ;;
        *) echo "$workflow concluded with $state" >&2; return 1 ;;
      esac
    done
  done
}
check_ci "$head" now
test -z "$(git ls-remote origin "refs/tags/$version")"
test "$(bash scripts/image-digest.sh "$IMAGE:$version-rc.1")" = "$digest"
cosign verify --certificate-identity "https://github.com/$GITHUB_REPOSITORY/.github/workflows/release-candidate.yml@refs/heads/main" \
  --certificate-oidc-issuer https://token.actions.githubusercontent.com "$IMAGE@$digest"

# Generate the entire expected tree from trusted main, including on a retry.
git switch --detach "$candidate"
python3 scripts/release-pin.py write "$version" "$digest"
git add action.yml README.md
tree=$(git write-tree)
if [[ "$head" != "$candidate" ]]; then
  test "$(git rev-parse "$head^{tree}")" = "$tree"
fi
test "$(gh api "$api/pulls/$PR" --jq .head.sha)" = "$head"
docker buildx imagetools create --tag "$IMAGE:$version" "$IMAGE@$digest"
test "$(bash scripts/image-digest.sh "$IMAGE:$version")" = "$digest"

if [[ "$head" == "$candidate" ]]; then
  git -c user.name="Release bot" -c user.email=release-bot@users.noreply.github.com \
    commit -m "chore(release): pin $version"
  head=$(git rev-parse HEAD)
  git push origin "HEAD:refs/heads/$branch"
fi

check_ci "$head" wait
test "$(gh api "$api/git/ref/heads/main" --jq .object.sha)" = "$base"
merge=$(gh api --method PUT "$api/pulls/$PR/merge" -f merge_method=squash \
  -f sha="$head" -f commit_title="chore(release): $version" --jq 'select(.merged) | .sha')
test -n "$merge"
git fetch --no-tags origin main
git merge-base --is-ancestor "$merge" FETCH_HEAD
test "$(git rev-parse "$merge^{tree}")" = "$tree"
git switch --detach "$merge"
test "$(bash scripts/image-digest.sh "$IMAGE:$version")" = "$digest"
python3 scripts/release-pin.py check "$version" "$digest"
git push origin "$merge:refs/tags/$version"
