#!/usr/bin/env bash
# Fail unless the commit in GITHUB_SHA is on origin/main.
# Works in the shallow checkout actions/checkout makes for a tag push.
set -euo pipefail

if [ -z "${GITHUB_SHA:-}" ]; then
  echo "::error::GITHUB_SHA is not set"
  exit 1
fi

git fetch --no-tags origin +refs/heads/main:refs/remotes/origin/main
if ! git merge-base --is-ancestor "$GITHUB_SHA" origin/main; then
  echo "::error::the tagged commit is not on main"
  exit 1
fi
