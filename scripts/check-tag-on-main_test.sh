#!/usr/bin/env bash
# Tests for scripts/check-tag-on-main.sh. Run: bash scripts/check-tag-on-main_test.sh
set -euo pipefail
here=$(cd "$(dirname "$0")" && pwd)
script="$here/check-tag-on-main.sh"
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
fail() { echo "FAIL: $*" >&2; exit 1; }
pass() { echo "ok: $*"; }
g() { git -c user.email=t@example.com -c user.name=t -c commit.gpgsign=false "$@"; }

# origin: main has two commits, a side branch has one commit not on main.
git init -q --bare "$tmp/origin.git"
git init -q -b main "$tmp/src"
cd "$tmp/src"
g commit -q --allow-empty -m one
older_main=$(git rev-parse HEAD)
g tag v0.9.0 "$older_main"
g tag -a -m annotated v0.9.1 "$older_main"
g commit -q --allow-empty -m two
main_tip=$(git rev-parse HEAD)
g tag v1.0.0
g tag -a -m annotated v1.0.1
g checkout -q -b side HEAD~1
g commit -q --allow-empty -m side
side_tip=$(git rev-parse HEAD)
g tag v2.0.0-side
g tag -a -m annotated v2.0.1-side
git remote add origin "$tmp/origin.git"
g push -q origin main side --tags
cd "$tmp"

# Shallow clone of one tag, the way actions/checkout checks out a tag push.
shallow() { # tag dir
  git clone -q --depth 1 --branch "$1" "file://$tmp/origin.git" "$2"
}

expect() { # want_exit tag
  local dir="$tmp/clone-$2"
  rm -rf "$dir"
  shallow "$2" "$dir"
  local sha
  sha=$(git -C "$dir" rev-parse "$2^{commit}")
  local got=0
  (cd "$dir" && GITHUB_SHA=$sha bash "$script") >"$tmp/log" 2>&1 || got=$?
  [ "$got" -eq "$1" ] || { cat "$tmp/log"; fail "tag $2: expected exit $1, got $got"; }
}

expect 0 v1.0.0
expect 0 v1.0.1
pass "a lightweight and an annotated tag on main pass in a shallow clone"
expect 1 v2.0.0-side
expect 1 v2.0.1-side
pass "a lightweight and an annotated tag off main fail in a shallow clone"

expect 0 v0.9.0
expect 0 v0.9.1
pass "a lightweight and an annotated tag on an older main commit pass in a shallow clone"
