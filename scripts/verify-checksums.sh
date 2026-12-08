#!/usr/bin/env bash
# Verify the release archives against dist/checksums.txt.
set -euo pipefail
cd dist
sha256sum -c checksums.txt
