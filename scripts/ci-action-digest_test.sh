#!/usr/bin/env bash
set -euo pipefail
root=$(pwd)
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
real_git=$(command -v git)
signed=$(printf '%064d' 1)
candidate=$(printf 'candidate index' | sha256sum | cut -d' ' -f1)
other=$(printf '%064d' 2)

cat > "$tmp/cosign" <<'STUB'
#!/usr/bin/env bash
set -eu
printf '%s\n' "$*" >> "$COSIGN_LOG"
[[ "$1" == verify && "$2" == --certificate-identity && "$3" == "$IDENTITY" &&
   "$4" == --certificate-oidc-issuer && "$5" == https://token.actions.githubusercontent.com &&
   "$6" == "ghcr.io/iuriaranda/fluxplan@sha256:$SIGNED" ]]
STUB
cat > "$tmp/skopeo" <<'STUB'
#!/usr/bin/env bash
set -eu
[[ "$*" == 'inspect --raw docker://ghcr.io/iuriaranda/fluxplan:v1.2.3-rc.1' ]]
printf 'candidate index'
STUB
cat > "$tmp/git" <<STUB
#!/usr/bin/env bash
set -eu
if [[ \$1 == ls-remote ]]; then
  printf '%s\n' "\$*" >> "\$LSREMOTE_LOG"
  if [[ -f "\$TAG_FILE" ]]; then
    printf 'abc123\trefs/tags/v1.2.3\n'
  fi
  exit 0
fi
exec "$real_git" "\$@"
STUB
printf '#!/bin/sh\nexit 0\n' > "$tmp/sleep"
chmod +x "$tmp"/cosign "$tmp"/skopeo "$tmp"/git "$tmp"/sleep

export PATH="$tmp:$PATH" COSIGN_LOG="$tmp/cosign.log" LSREMOTE_LOG="$tmp/ls-remote.log" TAG_FILE="$tmp/tag-present"
mkdir "$tmp/repo"
cd "$tmp/repo"
git init -q -b main
git config user.email tester@example.org
git config user.name Tester
mkdir scripts
cp "$root"/scripts/{ci-action-digest.sh,check-action-digest.py,image-digest.sh,release-pin.py} scripts
cp "$root"/{action.yml,README.md} .
git add .
git commit -qm base
python3 scripts/release-pin.py write v1.2.3 "sha256:$candidate"
git commit -qam "chore(release): prepare v1.2.3"
# Keep a parent commit so the pin-changing push path can diff action.yml.
git checkout -q HEAD^ -- action.yml
git commit -qam "restore previous pin"
git checkout -q HEAD@{1} -- action.yml
git commit -qam "pin v1.2.3"

reset_logs() {
  rm -f "$COSIGN_LOG" "$LSREMOTE_LOG" "$TAG_FILE"
  : > "$COSIGN_LOG"
  : > "$LSREMOTE_LOG"
}

run_check() {
  reset_logs
  env "$@" bash scripts/ci-action-digest.sh
}

# Release-branch pull requests keep the candidate identity and rc.1 digest match.
IDENTITY=https://github.com/iuriaranda/fluxplan/.github/workflows/release-candidate.yml@refs/heads/main
SIGNED=$candidate
export IDENTITY SIGNED
run_check RELEASE_BRANCH=release-v1.2.3 GITHUB_EVENT_NAME=pull_request
grep -Fq -- "--certificate-identity $IDENTITY" "$COSIGN_LOG"
grep -Fq -- "ghcr.io/iuriaranda/fluxplan@sha256:$candidate" "$COSIGN_LOG"

# A pull request while the pin is untagged accepts the candidate signature.
run_check RELEASE_BRANCH= GITHUB_EVENT_NAME=pull_request
grep -Fq -- "ls-remote origin refs/tags/v1.2.3" "$LSREMOTE_LOG"
grep -Fq -- "--certificate-identity $IDENTITY" "$COSIGN_LOG"

# The same untagged pin is accepted on a push that does not change action.yml.
run_check RELEASE_BRANCH= GITHUB_EVENT_NAME=push
grep -Fq -- "--certificate-identity $IDENTITY" "$COSIGN_LOG"

# The pinned digest must equal the candidate tag.
python3 scripts/release-pin.py write v1.2.3 "sha256:$other"
SIGNED=$other
if run_check RELEASE_BRANCH= GITHUB_EVENT_NAME=pull_request; then
  echo "Expected a digest that does not match rc.1 to fail" >&2
  exit 1
fi
python3 scripts/release-pin.py write v1.2.3 "sha256:$candidate"
SIGNED=$candidate

# Once the version tag exists, the candidate signature is no longer accepted.
reset_logs
touch "$TAG_FILE"
IDENTITY=https://github.com/iuriaranda/fluxplan/.github/workflows/release-candidate.yml@refs/heads/main
SIGNED=$candidate
if env RELEASE_BRANCH= GITHUB_EVENT_NAME=pull_request bash scripts/ci-action-digest.sh; then
  echo "Expected the candidate signature to be rejected after the version tag exists" >&2
  exit 1
fi
grep -Fq -- "ls-remote origin refs/tags/v1.2.3" "$LSREMOTE_LOG"

# After the tag exists, CI requires the release workflow signature.
reset_logs
touch "$TAG_FILE"
IDENTITY=https://github.com/iuriaranda/fluxplan/.github/workflows/release.yml@refs/tags/v1.2.3
SIGNED=$candidate
export IDENTITY SIGNED
env RELEASE_BRANCH= GITHUB_EVENT_NAME=pull_request bash scripts/ci-action-digest.sh
grep -Fq -- "--certificate-identity $IDENTITY" "$COSIGN_LOG"

# Push that changes the pin retries until the release signature exists.
git checkout -q HEAD^ -- action.yml
git commit -qam "unpin"
python3 scripts/release-pin.py write v1.2.3 "sha256:$candidate"
git commit -qam "pin v1.2.3 again"
reset_logs
touch "$TAG_FILE"
IDENTITY=https://github.com/iuriaranda/fluxplan/.github/workflows/release.yml@refs/tags/v1.2.3
env RELEASE_BRANCH= GITHUB_EVENT_NAME=push bash scripts/ci-action-digest.sh
grep -Fq -- "--certificate-identity $IDENTITY" "$COSIGN_LOG"

# Before the tag exists, a pin-changing push accepts the candidate signature.
reset_logs
IDENTITY=https://github.com/iuriaranda/fluxplan/.github/workflows/release-candidate.yml@refs/heads/main
env RELEASE_BRANCH= GITHUB_EVENT_NAME=push bash scripts/ci-action-digest.sh
grep -Fq -- "--certificate-identity $IDENTITY" "$COSIGN_LOG"

# After the tag exists, a pin-changing push still requires the release signature.
reset_logs
touch "$TAG_FILE"
IDENTITY=https://github.com/iuriaranda/fluxplan/.github/workflows/release-candidate.yml@refs/heads/main
if env RELEASE_BRANCH= GITHUB_EVENT_NAME=push bash scripts/ci-action-digest.sh; then
  echo "Expected a tagged pin-changing push to reject the candidate signature" >&2
  exit 1
fi
