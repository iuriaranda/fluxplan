#!/usr/bin/env bash
# Build a native image using the same Go toolchain as the standalone archives.
set -euo pipefail
cd "$(dirname "$0")/.."
source scripts/flate-pin.sh
version=${1:?expected fluxplan version}
module=github.com/home-operations/flate
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

CGO_ENABLED=0 go build -trimpath -ldflags "-s -w -X main.version=$version" -o "$work/fluxplan" ./cmd/fluxplan
archive="flate_${FLATE_VERSION#v}_linux_$(go env GOARCH).tar.gz"
url="https://$module/releases/download/$FLATE_VERSION/$archive"
curl -fsSL --retry 3 "$url" -o "$work/$archive"
curl -fsSL --retry 3 "$url.sigstore.json" -o "$work/bundle.json"
cosign verify-blob --bundle "$work/bundle.json" \
  --certificate-identity "https://$module/.github/workflows/goreleaser.yaml@refs/tags/$FLATE_VERSION" \
  --certificate-oidc-issuer https://token.actions.githubusercontent.com "$work/$archive"
tar -xzf "$work/$archive" -C "$work" flate LICENSE
rm "$work/$archive" "$work/bundle.json"
cp LICENSE "$work/fluxplan.LICENSE"
printf 'flate is licensed under AGPL-3.0.\nSource: https://%s/tree/%s\n' "$module" "$FLATE_VERSION" > "$work/NOTICE"
docker build --provenance=false --tag fluxplan:tested -f Dockerfile "$work"
