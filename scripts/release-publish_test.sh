#!/usr/bin/env bash
# Tests for scripts/release-publish.sh. Run: bash scripts/release-publish_test.sh
set -euo pipefail
here=$(cd "$(dirname "$0")" && pwd)
script="$here/release-publish.sh"
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
fail() { echo "FAIL: $*" >&2; exit 1; }
pass() { echo "ok: $*"; }

mkdir -p "$tmp/bin" "$tmp/work/dist"
echo archive > "$tmp/work/dist/fluxplan_v1.2.3_linux_amd64.tar.gz"
echo sums > "$tmp/work/dist/checksums.txt"
cat > "$tmp/bin/gh" <<'STUB'
#!/usr/bin/env bash
printf '%s\n' "$@" > "$GH_STUB_ARGS"
pwd > "$GH_STUB_PWD"
STUB
chmod +x "$tmp/bin/gh"

run() { # tag
  rm -f "$tmp/args" "$tmp/pwd"
  (cd "$tmp/work" && PATH="$tmp/bin:$PATH" GH_STUB_ARGS="$tmp/args" GH_STUB_PWD="$tmp/pwd" TAG="$1" bash "$script")
}

has_assets() {
  grep -qx -- './fluxplan_v1.2.3_linux_amd64.tar.gz' "$tmp/args" && grep -qx -- './checksums.txt' "$tmp/args"
}
has_flag() { grep -qx -- '--prerelease' "$tmp/args"; }
in_dist() { [ "$(cat "$tmp/pwd")" = "$tmp/work/dist" ]; }

run v1.2.3-rc.1
has_flag || fail "a tag with '-' must be published as a pre-release"
in_dist || fail "the release must be created from dist (cwd: $(cat "$tmp/pwd"))"
pass "a pre-release tag passes --prerelease and runs in dist"

run v1.2.3
has_flag && fail "a stable tag must not be published as a pre-release"
in_dist || fail "the release must be created from dist"
grep -qx -- 'v1.2.3' "$tmp/args" || fail "the tag is not passed to gh"
grep -qx -- '--verify-tag' "$tmp/args" || fail "--verify-tag is missing"
pass "a stable tag gets no --prerelease and runs in dist"

run v1.2.3-0
has_flag || fail "a numeric pre-release tag must be published as a pre-release"
pass "a numeric pre-release tag passes --prerelease"

run v1.2.3
has_assets || { cat "$tmp/args"; fail "the archives and checksums.txt in dist must be passed to gh"; }
pass "the files in dist are passed to gh"
