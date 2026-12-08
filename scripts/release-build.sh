#!/usr/bin/env bash
# Build the standalone fluxplan release archives and checksums for a v tag.
# Usage: scripts/release-build.sh TAG OUTPUT_DIR
# Produces fluxplan_TAG_{linux,darwin}_{amd64,arm64}.tar.gz and checksums.txt.
# Requires GNU tar (--sort, --owner, --mtime) and sha256sum, so it does not run on stock macOS.
set -euo pipefail
cd "$(dirname "$0")/.."

tag=${1:-}
out=${2:-dist}
ident='(0|[1-9][0-9]*|[0-9]*[A-Za-z-][0-9A-Za-z-]*)'
semver="^v(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)(-${ident}(\.${ident})*)?$"
if [[ ! $tag =~ $semver ]]; then
  echo "release-build: tag must be a v-prefixed Semantic Version such as v1.2.3 or v1.2.3-rc.1" >&2
  exit 1
fi

mkdir -p "$out"
out=$(cd "$out" && pwd)
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

for target in linux/amd64 linux/arm64 darwin/amd64 darwin/arm64; do
  os=${target%/*}
  arch=${target#*/}
  name="fluxplan_${tag}_${os}_${arch}"
  stage="$work/$name"
  mkdir -p "$stage"
  CGO_ENABLED=0 GOOS=$os GOARCH=$arch go build -trimpath -buildvcs=false \
    -ldflags "-s -w -X main.version=$tag" -o "$stage/fluxplan" ./cmd/fluxplan
  cp LICENSE README.md "$stage/"
  tar --sort=name --mtime='UTC 1970-01-01' --owner=0 --group=0 --numeric-owner \
    -cf - -C "$work" "$name" | gzip -n > "$out/$name.tar.gz"
done

(cd "$out" && sha256sum fluxplan_"$tag"_*.tar.gz > checksums.txt)
