#!/usr/bin/env bash
set -euo pipefail
root=$(pwd)
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
cd "$tmp"
mkdir repo bin owner
git init -q --bare owner/project.git
cd repo
git init -q -b main
git config user.email tester@example.org
git config user.name Tester
mkdir scripts
cp "$root"/scripts/{finish-release.sh,release-feedback.sh,release-pin.py,image-digest.sh} scripts
cp "$root"/{action.yml,README.md} .
git add .
git commit -qm base
export IMAGE=example/image PR=17 GITHUB_REPOSITORY=owner/project
export GITHUB_EVENT_PATH="$tmp/event.json" GITHUB_OUTPUT="$tmp/outputs" PATH="$tmp/bin:$PATH"
digest=sha256:$(printf index | sha256sum | cut -d' ' -f1)
version=v1.2.3
git switch -qc candidate
python3 scripts/release-pin.py write "$version" "$digest"
git commit -qam "chore(release): prepare $version" -m "Candidate: $digest"
head=$(git rev-parse HEAD)
export head
git switch -q main
git merge --squash candidate >/dev/null
git commit -qm "Prepare the release"
merge=$(git rev-parse HEAD)
git remote add origin "$tmp/$GITHUB_REPOSITORY.git"
git push -q origin main "$head:refs/pull/$PR/head" "$head:refs/heads/release-$version"
jq -n --arg head "$head" --arg merge "$merge" '{pull_request:{
  merged:true, base:{ref:"main"},user:{login:"github-actions[bot]"},
  head:{sha:$head,ref:"release-v1.2.3",repo:{full_name:"owner/project"}},merge_commit_sha:$merge
}}' > "$GITHUB_EVENT_PATH"

cat > "$tmp/bin/gh" <<'STUB'
#!/usr/bin/env bash
set -eu
case "$*" in
  "auth setup-git") ;;
  *"/reviews")
    if [[ $REVIEW == missing ]]; then
      echo '[[]]'
    else
      jq -n --arg head "$head" '[[{author_association:"OWNER",state:"APPROVED",commit_id:$head}]]'
    fi ;;
  *"/runs "*) echo success ;;
  *"--paginate "*"comments") echo '[]' ;;
  *"POST "*"comments "*) ;;
  "workflow run release.yml --ref refs/tags/v1.2.3") touch "$GITHUB_OUTPUT.dispatched" ;;
  *) exit 1 ;;
esac
STUB
printf '#!/bin/sh\nprintf index\n' > "$tmp/bin/skopeo"
printf '#!/bin/sh\ntest "$1" = verify\n' > "$tmp/bin/cosign"
printf '#!/bin/sh\necho "$*" > "$GITHUB_OUTPUT.promotion"\n' > "$tmp/bin/docker"
chmod +x "$tmp"/bin/*

if REVIEW=missing bash scripts/finish-release.sh; then
  echo "Expected the missing owner approval to block publication" >&2
  exit 1
fi
grep -Fx 'failed_check=repository owner approval on the merged head' "$GITHUB_OUTPUT"
test ! -e "$GITHUB_OUTPUT.promotion"
test ! -e "$GITHUB_OUTPUT.dispatched"
test -z "$(git ls-remote origin "refs/tags/$version")"

REVIEW=APPROVED bash scripts/finish-release.sh
grep -Fx "buildx imagetools create --tag $IMAGE:$version $IMAGE@$digest" "$GITHUB_OUTPUT.promotion"
test "$(git ls-remote origin "refs/tags/$version" | cut -f1)" = "$merge"
test -f "$GITHUB_OUTPUT.dispatched"

# Exercise the publication cleanup against the same isolated remote.
cleanup=$(python3 - "$root/.github/workflows/release.yml" <<'PYTHON'
import sys
import yaml

with open(sys.argv[1]) as workflow:
    steps = yaml.safe_load(workflow)["jobs"]["publish"]["steps"]
print(next(step["run"] for step in steps if step.get("id") == "cleanup"))
PYTHON
)
export TAG="$version"
if RELEASE_HEAD="$merge" bash -eu -c "$cleanup"; then
  echo "Expected cleanup to preserve a branch at a different commit" >&2
  exit 1
fi
test "$(git ls-remote origin "refs/heads/release-$version" | cut -f1)" = "$head"
RELEASE_HEAD="$head" bash -eu -c "$cleanup"
test -z "$(git ls-remote origin "refs/heads/release-$version")"
