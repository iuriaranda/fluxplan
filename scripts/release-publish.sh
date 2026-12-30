#!/usr/bin/env bash
# Attach the files in the dist directory to the GitHub release for the tag in TAG.
# Finish release creates that release together with the tag. A tag that has no
# release gets one here, published as a pre-release when the tag contains "-".
# Needs GH_TOKEN and GH_REPO in the environment.
set -euo pipefail

lookup_error=$(mktemp)
trap 'rm -f "$lookup_error"' EXIT
if draft=$(gh release view "$TAG" --json isDraft --jq .isDraft 2>"$lookup_error"); then
  if [[ $draft != false ]]; then
    echo "The release for $TAG is a draft. Publish or delete it, then run Release again." >&2
    exit 1
  fi
  cd dist
  # The archives are reproducible, so a rerun replaces them with the same bytes.
  gh release upload "$TAG" ./* --clobber
elif [[ $(<"$lookup_error") == "release not found" ]]; then
  flags=()
  if [[ "$TAG" == *-* ]]; then
    flags+=(--prerelease)
  fi
  cd dist
  gh release create "$TAG" ./* --verify-tag --title "$TAG" --generate-notes "${flags[@]}"
else
  cat "$lookup_error" >&2
  exit 1
fi
