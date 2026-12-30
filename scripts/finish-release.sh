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

# The commit the version tag points to, or nothing when the tag does not exist.
tag_commit() {
  local refs
  # The peeled ref of an annotated tag is listed last.
  refs=$(git ls-remote origin "refs/tags/$version" "refs/tags/$version^{}") || return
  tail -n1 <<< "$refs" | cut -f1
}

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
  tagged=$(tag_commit)
  if [[ $tagged == "$merge" ]]; then
    echo "Finish release cannot continue from $merge because .github/workflows differs from current main. The tag $version already exists there, so run Release on it: gh workflow run release.yml --ref refs/tags/$version" >&2
  else
    echo "The release cannot be published from $merge because .github/workflows differs from current main. GitHub refuses a tag created with the workflow token in that case. Prepare a new release candidate from current main." >&2
  fi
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
stage="existing version tag and release"
tagged=$(tag_commit)
if [[ -n $tagged && $tagged != "$merge" ]]; then
  echo "The tag $version already exists at $tagged, not at the release merge commit $merge." >&2
  exit 1
fi
release_exists=false
lookup_error=$(mktemp)
if draft=$(gh release view "$version" --repo "$GITHUB_REPOSITORY" --json isDraft --jq .isDraft 2>"$lookup_error"); then
  if [[ $draft != false ]]; then
    echo "A draft release for $version already exists. Delete it, then run Finish release again." >&2
    exit 1
  fi
  if [[ -z $tagged ]]; then
    echo "A release for $version exists without its tag." >&2
    exit 1
  fi
  release_exists=true
elif [[ $(<"$lookup_error") != "release not found" ]]; then
  cat "$lookup_error" >&2
  exit 1
fi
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
stage="GitHub release creation"
if [[ $release_exists == false ]]; then
  # Creates the tag at the merge commit too. Release attaches the assets later.
  gh release create "$version" --repo "$GITHUB_REPOSITORY" --target "$merge" \
    --title "$version" --generate-notes
fi
stage="version tag verification"
test "$(tag_commit)" = "$merge"
# A tag created with the workflow token does not trigger a push workflow.
stage="release workflow dispatch"
if ! gh workflow run release.yml --ref "refs/tags/$version"; then
  echo "The release $version exists, but Release did not start. Run Finish release again for pull request $PR, or run: gh workflow run release.yml --ref refs/tags/$version" >&2
  exit 1
fi
