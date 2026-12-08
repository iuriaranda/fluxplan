#!/usr/bin/env bash
# Tests for scripts/verify-checksums.sh. Run: bash scripts/verify-checksums_test.sh
set -euo pipefail
here=$(cd "$(dirname "$0")" && pwd)
script="$here/verify-checksums.sh"
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
fail() { echo "FAIL: $*" >&2; exit 1; }

mkdir "$tmp/dist"
echo archive > "$tmp/dist/fluxplan_v1.2.3_linux_amd64.tar.gz"
(cd "$tmp/dist" && sha256sum fluxplan_v1.2.3_linux_amd64.tar.gz > checksums.txt)

(cd "$tmp" && bash "$script") >/dev/null 2>&1 || fail "valid checksums must pass"
echo "ok: matching checksums pass"

echo tampered >> "$tmp/dist/fluxplan_v1.2.3_linux_amd64.tar.gz"
if (cd "$tmp" && bash "$script") >/dev/null 2>&1; then
  fail "a tampered archive must fail"
fi
echo "ok: a tampered archive fails"
