#!/usr/bin/env bash
# shellcheck disable=SC2034
# Version and image pins for the live harness. Sourced by scripts/live-harness.sh
# and scripts/live-harness_test.sh, and bumped by Renovate. Keep each pin's
# renovate comment directly above its assignment.

# renovate: datasource=github-releases depName=kubernetes-sigs/kind
KIND_VERSION=v0.33.0
# renovate: datasource=github-releases depName=fluxcd/flux2
FLUX_VERSION=2.10.2
# Check the pre-built node images in the kind release notes when upgrading kind.
# renovate: datasource=docker
KIND_NODE_IMAGE=kindest/node:v1.34.11@sha256:44e222ee2132dab25ff87301682f89eb82c7880ea3a1bf543bfe9708fd08d67d
# renovate: datasource=docker
REGISTRY_IMAGE=registry:3.1.4@sha256:5899cc96578f6bebce9d7cf8a910ced5f15b42ca5914544d2552ba8e89cfb92a
