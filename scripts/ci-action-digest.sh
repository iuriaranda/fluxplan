#!/usr/bin/env bash
set -euo pipefail

check() {
  if [[ ${RELEASE_BRANCH:-} == release-v* ]]; then
    python3 scripts/check-action-digest.py --release-branch "$RELEASE_BRANCH"
    return
  fi
  version=$(sed -n 's/^  # renovate: datasource=docker currentValue=\(v[0-9][0-9]*\.[0-9][0-9]*\.[0-9][0-9]*\)$/\1/p' action.yml)
  [[ $version =~ ^v[0-9]+\.[0-9]+\.[0-9]+$ ]]
  if [[ -z $(git ls-remote origin "refs/tags/$version") ]]; then
    python3 scripts/check-action-digest.py --candidate
  else
    python3 scripts/check-action-digest.py
  fi
}

if [[ ${RELEASE_BRANCH:-} == release-v* ]]; then
  check
elif [[ ${GITHUB_EVENT_NAME:-} == push ]] && ! git diff --quiet HEAD^1 HEAD -- action.yml; then
  # The merged pin can reach main before the tag workflow signs the digest.
  for attempt in {1..30}; do
    check && exit 0
    sleep 20
  done
  exit 1
else
  check
fi
