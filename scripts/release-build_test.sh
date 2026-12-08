#!/usr/bin/env bash
# Tests for scripts/release-build.sh. Run: bash scripts/release-build_test.sh
set -euo pipefail
cd "$(dirname "$0")/.."
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
fail() { echo "FAIL: $*" >&2; exit 1; }
pass() { echo "ok: $*"; }

# 1. A valid tag builds four archives, a checksums file, and the version matches the tag.
bash scripts/release-build.sh v1.2.3 "$tmp/out" >/dev/null
for target in linux_amd64 linux_arm64 darwin_amd64 darwin_arm64; do
  archive="$tmp/out/fluxplan_v1.2.3_${target}.tar.gz"
  [ -f "$archive" ] || fail "missing $archive"
  prefix="fluxplan_v1.2.3_${target}/"
  listing=$(tar -tzf "$archive" | sort | tr '\n' ' ')
  [ "$listing" = "${prefix} ${prefix}LICENSE ${prefix}README.md ${prefix}fluxplan " ] || fail "unexpected archive contents in $target: $listing"
done
[ "$(ls "$tmp/out" | wc -l)" -eq 5 ] || fail "expected 4 archives and checksums.txt"
(cd "$tmp/out" && sha256sum -c checksums.txt >/dev/null) || fail "checksums do not verify"
mkdir "$tmp/x"
tar -xzf "$tmp/out/fluxplan_v1.2.3_linux_amd64.tar.gz" -C "$tmp/x" --strip-components=1
host_arch=$(go env GOARCH)
if [ "$(go env GOOS)" = linux ] && [ "$host_arch" = amd64 ]; then
  [ "$("$tmp/x/fluxplan" version)" = "v1.2.3" ] || fail "version output is not the tag"
fi
pass "valid tag builds four verified archives"

# 2. The archives are deterministic (same tag, same bytes).
bash scripts/release-build.sh v1.2.3 "$tmp/out2" >/dev/null
diff <(cd "$tmp/out" && sha256sum *) <(cd "$tmp/out2" && sha256sum *) >/dev/null || fail "builds are not reproducible"
pass "builds are reproducible"

# 3. Invalid tags are rejected and nothing is written.
for bad in 1.2.3 v1.2 v1.2.3.4 v01.2.3 v1.2.3+build latest 'v1.2.3;id' ''; do
  if bash scripts/release-build.sh "$bad" "$tmp/bad" >/dev/null 2>&1; then
    fail "accepted invalid tag '$bad'"
  fi
  [ ! -e "$tmp/bad" ] || fail "wrote output for invalid tag '$bad'"
done
pass "invalid tags are rejected"

# 4. Pre-release tags are accepted.
bash scripts/release-build.sh v0.1.0-rc.1 "$tmp/pre" >/dev/null
[ -f "$tmp/pre/fluxplan_v0.1.0-rc.1_darwin_arm64.tar.gz" ] || fail "pre-release tag not built"
pass "pre-release tags are accepted"
