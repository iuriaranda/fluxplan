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

# 5. Numeric pre-release identifiers must not have leading zeros.
for bad in v1.2.3-01 v1.2.3-rc.01 v1.2.3-00; do
  if bash scripts/release-build.sh "$bad" "$tmp/zero" >/dev/null 2>&1; then
    fail "accepted tag with a leading zero in the pre-release: '$bad'"
  fi
done
for good in v1.2.3-0 v1.2.3-rc.0 v1.2.3-0a v1.2.3-alpha.10; do
  bash scripts/release-build.sh "$good" "$tmp/good" >/dev/null || fail "rejected valid pre-release tag '$good'"
done
pass "leading zeros in numeric pre-release identifiers are rejected"

# 6. An untracked file does not change the archives (no VCS stamping).
cp -r . "$tmp/copy"
rm -rf "$tmp/copy/.git"
cd "$tmp/copy"
git init -q
git -c user.email=t@example.com -c user.name=t add -A
git -c user.email=t@example.com -c user.name=t commit -qm base
bash scripts/release-build.sh v1.2.3 "$tmp/clean" >/dev/null
echo untracked > "$tmp/copy/untracked.txt"
bash scripts/release-build.sh v1.2.3 "$tmp/dirty" >/dev/null
diff <(cd "$tmp/clean" && sha256sum *) <(cd "$tmp/dirty" && sha256sum *) >/dev/null || fail "an untracked file changed the archives"
cd - >/dev/null
pass "untracked files do not change the archives"

# 7. The script header says it needs GNU tar and sha256sum.
head -n 8 scripts/release-build.sh | grep -q "GNU tar" || fail "header does not mention GNU tar"
head -n 8 scripts/release-build.sh | grep -q "sha256sum" || fail "header does not mention sha256sum"
pass "header notes the GNU tar and sha256sum requirement"
