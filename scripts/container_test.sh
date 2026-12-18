#!/usr/bin/env bash
# Verify the native image, then test the flate executable copied out of it.
set -euo pipefail
cd "$(dirname "$0")/.."
source scripts/flate-pin.sh
version=${1:?expected fluxplan version}
arch=${2:?expected architecture}
module=github.com/home-operations/flate
image=fluxplan:tested
work=$(mktemp -d)
container=$(docker create "$image")
trap 'docker rm "$container" >/dev/null; rm -rf "$work"' EXIT
fail() { echo "FAIL: $*" >&2; exit 1; }

[[ $(docker inspect --format '{{.Os}}/{{.Architecture}}' "$image") == "linux/$arch" ]] || fail "unexpected platform"
[[ $(docker run --rm "$image" version) == "$version" ]] || fail "unexpected fluxplan version"
docker cp "$container:/usr/local/bin/flate" "$work/flate"
docker cp "$container:/usr/share/licenses/flate/." "$work/"
curl -fsSL --retry 3 "https://raw.githubusercontent.com/home-operations/flate/$FLATE_VERSION/LICENSE" -o "$work/source.LICENSE"
cmp "$work/source.LICENSE" "$work/LICENSE"
[[ $(docker run --rm --entrypoint flate "$image" --version) == "flate version ${FLATE_VERSION#v}" ]] || fail "unexpected flate version"
grep -Fq 'AGPL-3.0' "$work/NOTICE" || fail "missing AGPL notice"
grep -Fxq "Source: https://$module/tree/$FLATE_VERSION" "$work/NOTICE" || fail "wrong source pointer"
go version -m "$work/flate" | awk -v module="$module" -v version="$FLATE_VERSION" \
  '$1 == "mod" && $2 == module && $3 == version {found=1} END {exit !found}' || fail "wrong flate module version"
export FLATE_BIN="$work/flate"
go test -tags flate -count=1 ./test/...
go test -tags flate -count=1 ./internal/cli -run '^TestFlateStripAttrDefaults$'
