#!/usr/bin/env bash
set -euo pipefail
# Hash the registry's original index bytes before selecting a platform.
skopeo inspect --raw "docker://$1" | sha256sum | awk '{print "sha256:" $1}'
