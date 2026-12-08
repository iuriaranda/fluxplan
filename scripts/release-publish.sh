#!/usr/bin/env bash
# Create the GitHub release for the tag in TAG from the dist directory.
# Tags containing "-" are published as pre-releases.
# Needs GH_TOKEN and GH_REPO in the environment.
set -euo pipefail

flags=()
if [[ "$TAG" == *-* ]]; then
  flags+=(--prerelease)
fi
cd dist
gh release create "$TAG" ./* --verify-tag --title "$TAG" --generate-notes "${flags[@]}"
