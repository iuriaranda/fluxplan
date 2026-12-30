#!/usr/bin/env bash
set -euo pipefail
root=$(pwd)
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
cd "$tmp"
mkdir repo bin owner
git init -q --bare owner/project.git
# Tags may only be created by the release flow, which the fake gh does with
# update-ref. A push of any tag ref is refused.
cat > owner/project.git/hooks/pre-receive <<'HOOK'
#!/bin/sh
while read -r _ _ ref; do
  case $ref in refs/tags/*) echo "direct tag push: $ref" >&2; exit 1 ;; esac
done
HOOK
chmod +x owner/project.git/hooks/pre-receive
cd repo
git init -q -b main
git config user.email tester@example.org
git config user.name Tester
mkdir -p scripts .github/workflows
cp "$root"/scripts/{finish-release.sh,release-feedback.sh,release-pin.py,image-digest.sh} scripts
cp "$root"/{action.yml,README.md} .
printf 'name: CI\n' > .github/workflows/ci.yml
git add .
git commit -qm base
export IMAGE=example/image PR=17 GITHUB_REPOSITORY=owner/project
export GITHUB_EVENT_PATH="$tmp/event.json" GITHUB_OUTPUT="$tmp/outputs" PATH="$tmp/bin:$PATH"
export GITHUB_EVENT_NAME=pull_request GITHUB_REF=refs/pull/17/merge
digest=sha256:$(printf index | sha256sum | cut -d' ' -f1)
version=v1.2.3
git switch -qc candidate
python3 scripts/release-pin.py write "$version" "$digest"
git commit -qam "chore(release): prepare $version" -m "Candidate: $digest"
head=$(git rev-parse HEAD)
export head
git switch -q main
git merge --squash candidate >/dev/null
git commit -qm "chore(release): $version"
merge=$(git rev-parse HEAD)
export merge
test "$(git rev-parse "$merge^1")" = "$(git rev-parse HEAD~1)"
test "$(git rev-parse "$head^{tree}")" = "$(git rev-parse "$merge^{tree}")"
git remote add origin "$tmp/$GITHUB_REPOSITORY.git"
git push -q origin main "$head:refs/pull/$PR/head" "$head:refs/heads/release-$version"
# Automatic deletion of the merged head branch must not block finish or resume.
git push -q origin ":refs/heads/release-$version"

write_event() {
  jq -n --arg head "$head" --arg merge "$merge" --argjson merged "${1:-true}" \
    --arg base "${2:-main}" --arg ref "${3:-release-v1.2.3}" \
    --arg repo "${4:-owner/project}" --arg user "${5:-github-actions[bot]}" \
    '{pull_request:{
      merged:$merged, base:{ref:$base}, user:{login:$user},
      head:{sha:$head, ref:$ref, repo:{full_name:$repo}}, merge_commit_sha:$merge
    }}' > "$GITHUB_EVENT_PATH"
}

write_pr() {
  jq -n --arg head "$head" --arg merge "$merge" --argjson merged "${1:-true}" \
    --arg base "${2:-main}" --arg ref "${3:-release-v1.2.3}" \
    --arg repo "${4:-owner/project}" --arg user "${5:-github-actions[bot]}" \
    '{
      number: 17, merged:$merged, state: (if $merged then "closed" else "open" end),
      base:{ref:$base}, user:{login:$user},
      head:{sha:$head, ref:$ref, repo:{full_name:$repo}}, merge_commit_sha:$merge
    }' > "$tmp/pr.json"
}

write_runs() {
  local workflow=$1 status=$2 conclusion=$3
  if [[ $status == missing ]]; then
    jq -n '{total_count:0, workflow_runs:[]}' > "$tmp/runs-$workflow.json"
    return
  fi
  jq -n --arg head "$head" --arg status "$status" --arg conclusion "$conclusion" \
    '{total_count:1, workflow_runs:[{
      id: 1, status:$status, conclusion: (if $conclusion == "" then null else $conclusion end),
      event:"pull_request", head_sha:$head, head_branch:"release-v1.2.3",
      pull_requests:[]
    }]}' > "$tmp/runs-$workflow.json"
}

reset_runs() {
  write_runs ci.yml completed success
  write_runs live.yml completed success
}

cat > "$tmp/bin/gh" <<'STUB'
#!/usr/bin/env bash
set -euo pipefail
printf '%s\n' "$*" >> "$GH_LOG"
apply_jq() {
  local payload=$1
  shift
  local expr=""
  while (($#)); do
    case $1 in
      --jq) expr=$2; shift 2 ;;
      --jq=*) expr=${1#--jq=}; shift ;;
      *) shift ;;
    esac
  done
  if [[ -n $expr ]]; then
    jq -r "$expr" <<< "$payload"
  else
    printf '%s\n' "$payload"
  fi
}
case "$*" in
  "auth setup-git") ;;
  *"/reviews"*)
    if [[ ${REVIEW:-APPROVED} == missing ]]; then
      apply_jq '[[]]' "$@"
    else
      apply_jq "$(jq -n --arg head "$head" '[[{author_association:"OWNER",state:"APPROVED",commit_id:$head}]]')" "$@"
    fi ;;
  *"/actions/workflows/ci.yml/runs"*)
    apply_jq "$(cat "$RUNS_CI")" "$@" ;;
  *"/actions/workflows/live.yml/runs"*)
    apply_jq "$(cat "$RUNS_LIVE")" "$@" ;;
  *"/pulls/"[0-9]*)
    apply_jq "$(cat "$PR_JSON")" "$@" ;;
  *"--paginate "*"comments"*) echo '[]' ;;
  *"POST "*"comments "*) ;;
  "release view v1.2.3 --repo owner/project --json isDraft --jq .isDraft")
    if [[ ${RELEASE_VIEW:-} == error ]]; then
      echo "HTTP 502: Bad Gateway" >&2
      exit 1
    fi
    [[ -f $RELEASE_STATE ]] || { echo "release not found" >&2; exit 1; }
    cat "$RELEASE_STATE" ;;
  "release create "*)
    [[ ${RELEASE_CREATE:-} != error ]] || { echo "HTTP 403: Forbidden" >&2; exit 1; }
    [[ ! -f $RELEASE_STATE ]] || { echo "release already exists" >&2; exit 1; }
    tag=$3
    target=""
    while (($#)); do
      [[ $1 != --target ]] || target=$2
      shift
    done
    # GitHub creates a missing tag at the target and ignores it otherwise.
    git --git-dir="$REMOTE" rev-parse -q --verify "refs/tags/$tag" >/dev/null ||
      git --git-dir="$REMOTE" update-ref "refs/tags/$tag" "$target"
    echo false > "$RELEASE_STATE" ;;
  "workflow run release.yml --ref refs/tags/v1.2.3")
    [[ ${DISPATCH:-} != error ]] || { echo "HTTP 500" >&2; exit 1; }
    touch "$GITHUB_OUTPUT.dispatched" ;;
  *) echo "unexpected gh invocation: $*" >&2; exit 1 ;;
esac
STUB
printf '#!/bin/sh\nprintf index\n' > "$tmp/bin/skopeo"
cat > "$tmp/bin/cosign" <<'STUB'
#!/usr/bin/env bash
set -eu
printf '%s\n' "$*" >> "$GITHUB_OUTPUT.cosign"
test "$1" = verify
STUB
printf '#!/bin/sh\necho "$*" >> "$GITHUB_OUTPUT.promotion"\n' > "$tmp/bin/docker"
chmod +x "$tmp"/bin/*

export GH_LOG="$tmp/gh.log" RUNS_CI="$tmp/runs-ci.yml.json" RUNS_LIVE="$tmp/runs-live.yml.json" PR_JSON="$tmp/pr.json"
export REMOTE="$tmp/$GITHUB_REPOSITORY.git" RELEASE_STATE="$tmp/release"
create_line="release create $version --repo $GITHUB_REPOSITORY --target $merge --title $version --generate-notes"

tag_sha() { git --git-dir="$REMOTE" rev-parse -q --verify "refs/tags/$version^{commit}" || true; }
set_tag() { git --git-dir="$REMOTE" update-ref "refs/tags/$version" "$1"; }
reset_release() {
  git --git-dir="$REMOTE" update-ref -d "refs/tags/$version"
  rm -f "$RELEASE_STATE"
}
creates() { grep -c '^release create ' "$GH_LOG" || true; }
no_create() { [[ $(creates) == 0 ]]; }

write_event
write_pr
reset_runs

reset_outputs() {
  rm -f "$GITHUB_OUTPUT" "$GITHUB_OUTPUT.promotion" "$GITHUB_OUTPUT.dispatched" "$GITHUB_OUTPUT.cosign" "$GH_LOG"
  : > "$GITHUB_OUTPUT"
  : > "$GH_LOG"
}

run_refused() {
  local label=$1
  shift
  reset_outputs
  if env "$@" bash scripts/finish-release.sh 2>"$tmp/finish.err"; then
    echo "Expected finish-release to refuse: $label" >&2
    exit 1
  fi
}

fail_finish() {
  run_refused "$@"
  no_create
  test ! -e "$GITHUB_OUTPUT.promotion"
  test ! -e "$GITHUB_OUTPUT.dispatched"
}

succeed_finish() {
  reset_outputs
  env "$@" bash scripts/finish-release.sh
  grep -Fxq "buildx imagetools create --tag $IMAGE:$version $IMAGE@$digest" "$GITHUB_OUTPUT.promotion"
  grep -Fq -- "--certificate-identity https://github.com/$GITHUB_REPOSITORY/.github/workflows/release-candidate.yml@refs/heads/main" "$GITHUB_OUTPUT.cosign"
  grep -Fq -- "$IMAGE@$digest" "$GITHUB_OUTPUT.cosign"
  test "$(tag_sha)" = "$merge"
  test -f "$RELEASE_STATE"
  test -f "$GITHUB_OUTPUT.dispatched"
  grep -Fq "actions/workflows/ci.yml/runs" "$GH_LOG"
  grep -Fq "head_sha=$head" "$GH_LOG"
  grep -Fq "branch=release-$version" "$GH_LOG"
}

# Realistic gh --jq against merged-PR runs whose pull_requests list is empty.
REVIEW=APPROVED succeed_finish
# The tag and release are created together, before Release is dispatched.
[[ $(creates) == 1 ]]
grep -Fxq -- "$create_line" "$GH_LOG"
test "$(grep -n '^release create ' "$GH_LOG" | cut -d: -f1)" -lt \
  "$(grep -n '^workflow run ' "$GH_LOG" | cut -d: -f1)"

# Resuming when the release already exists only dispatches Release.
succeed_finish
no_create
reset_release

write_runs ci.yml completed failure
fail_finish "failed CI on the merged pull request head"
grep -Fx 'failed_check=ci.yml success on the release pull request head' "$GITHUB_OUTPUT"

reset_runs
write_runs live.yml completed failure
fail_finish "failed Live integration on the merged pull request head"
grep -Fx 'failed_check=live.yml success on the release pull request head' "$GITHUB_OUTPUT"

reset_runs
write_runs ci.yml missing ""
fail_finish "missing CI run"

reset_runs
write_runs live.yml in_progress ""
fail_finish "incomplete Live integration run"

reset_runs
REVIEW=missing fail_finish "missing owner approval"
grep -Fx 'failed_check=repository owner approval on the merged head' "$GITHUB_OUTPUT"

REVIEW=APPROVED
test -z "$(git ls-remote origin "refs/tags/$version")"
write_event false
fail_finish "pull request is not merged"
write_event true develop
fail_finish "pull request is not based on main"
write_event true main feature
fail_finish "pull request is not from a release branch"
write_event true main release-v1.2.3 other/project
fail_finish "pull request is not from this repository"
write_event true main release-v1.2.3 owner/project someone
fail_finish "pull request was not opened by github-actions[bot]"
test -z "$(git ls-remote origin "refs/tags/$version")"
write_event

# A tag on another commit is never moved or released.
set_tag "$head"
fail_finish "version tag points to another commit"
grep -Fx 'failed_check=existing version tag and release' "$GITHUB_OUTPUT"
grep -F "The tag $version already exists at $head, not at the release merge commit $merge" "$tmp/finish.err"
test "$(tag_sha)" = "$head"
echo false > "$RELEASE_STATE"
fail_finish "release exists for another commit"
reset_release

echo true > "$RELEASE_STATE"
fail_finish "a draft release exists for the version"
grep -F 'draft release' "$tmp/finish.err"
reset_release

fail_finish "the release lookup fails" RELEASE_VIEW=error
grep -F 'HTTP 502' "$tmp/finish.err"

run_refused "release creation fails" RELEASE_CREATE=error
grep -Fx 'failed_check=GitHub release creation' "$GITHUB_OUTPUT"
test ! -e "$GITHUB_OUTPUT.dispatched"
test -z "$(tag_sha)"

# A tag left without a release, lightweight or annotated, gets one.
set_tag "$merge"
succeed_finish
grep -Fxq -- "$create_line" "$GH_LOG"
reset_release
git --git-dir="$REMOTE" -c user.name=Tester -c user.email=tester@example.org \
  tag -a -m "$version" "$version" "$merge"
succeed_finish
grep -Fxq -- "$create_line" "$GH_LOG"
reset_release

# A failed dispatch prints the recovery step, and Finish release can resume it.
run_refused "the dispatch of Release fails" DISPATCH=error
grep -Fx 'failed_check=release workflow dispatch' "$GITHUB_OUTPUT"
grep -F "gh workflow run release.yml --ref refs/tags/$version" "$tmp/finish.err"
test "$(tag_sha)" = "$merge"
write_pr
succeed_finish GITHUB_EVENT_NAME=workflow_dispatch GITHUB_REF=refs/heads/main
no_create
reset_release

# Resume a merged release from workflow_dispatch after the head branch is gone.
write_pr
succeed_finish GITHUB_EVENT_NAME=workflow_dispatch GITHUB_REF=refs/heads/main
grep -Fq "api repos/$GITHUB_REPOSITORY/pulls/$PR" "$GH_LOG"

write_pr false
fail_finish "dispatch resume of an unmerged pull request" GITHUB_EVENT_NAME=workflow_dispatch GITHUB_REF=refs/heads/main
write_pr true develop
fail_finish "dispatch resume of a pull request not based on main" GITHUB_EVENT_NAME=workflow_dispatch GITHUB_REF=refs/heads/main
write_pr true main feature
fail_finish "dispatch resume of a non-release branch" GITHUB_EVENT_NAME=workflow_dispatch GITHUB_REF=refs/heads/main
write_pr true main release-v1.2.3 other/project
fail_finish "dispatch resume of a fork pull request" GITHUB_EVENT_NAME=workflow_dispatch GITHUB_REF=refs/heads/main
write_pr true main release-v1.2.3 owner/project someone
fail_finish "dispatch resume of a pull request not opened by github-actions[bot]" GITHUB_EVENT_NAME=workflow_dispatch GITHUB_REF=refs/heads/main
write_pr
fail_finish "dispatch resume from a ref other than main" GITHUB_EVENT_NAME=workflow_dispatch GITHUB_REF=refs/heads/release-v1.2.3

# Exercise the publication cleanup against the same isolated remote.
git push -q origin "$head:refs/heads/release-$version"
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

# GitHub refuses a GITHUB_TOKEN tag push when workflow files differ from main.
git switch -q main
printf 'name: CI changed\n' > .github/workflows/ci.yml
git commit -qam "change workflow files on main"
git push -q origin main
reset_release
fail_finish "release workflow files differ from main"
grep -Fx 'failed_check=workflow files matching current main' "$GITHUB_OUTPUT"
grep -F 'cannot be published from' "$tmp/finish.err"
grep -F 'Prepare a new release candidate from current main' "$tmp/finish.err"
test -z "$(tag_sha)"
# Refused before any write, including the start comment.
if grep -Eq 'POST|PATCH|^release |^workflow run' "$GH_LOG"; then exit 1; fi

# Once the tag exists, the message points at Release instead of a new candidate.
set_tag "$merge"
fail_finish "workflow files differ after the tag was created"
grep -F "gh workflow run release.yml --ref refs/tags/$version" "$tmp/finish.err"
if grep -F 'Prepare a new release candidate' "$tmp/finish.err"; then exit 1; fi
