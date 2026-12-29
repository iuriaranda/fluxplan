"""Verify the actual Docker action image against its release workflow identity."""
import pathlib
import re
import os
import sys
import subprocess
import argparse

import yaml

parser = argparse.ArgumentParser()
parser.add_argument("path", nargs="?", default="action.yml")
parser.add_argument("--release-branch")
parser.add_argument("--candidate", action="store_true")
args = parser.parse_args()
metadata = pathlib.Path(args.path).read_text()
runs = yaml.safe_load(metadata)["runs"]
image = runs["image"].removeprefix("docker://")
release = re.search(r"^  # renovate: datasource=docker currentValue=(v\d+\.\d+\.\d+(?:-[\w.-]+)?)$", metadata, re.M)
if (not release or runs["using"] != "docker" or runs["image"] != "docker://" + image
        or not re.fullmatch(r"ghcr\.io/iuriaranda/fluxplan@sha256:[a-f0-9]{64}", image)):
    sys.exit("Expected a digest-pinned fluxplan release in action.yml")
identity = "https://github.com/iuriaranda/fluxplan/.github/workflows/release.yml@refs/tags/"
identity += release[1]
if args.release_branch or args.candidate:
    if args.release_branch and args.release_branch != "release-" + release[1]:
        sys.exit("Release branch does not match the action version")
    repository, digest = image.split("@")
    candidate = repository + ":" + release[1] + "-rc.1"
    actual = subprocess.check_output(["bash", "scripts/image-digest.sh", candidate], text=True)
    if actual.strip() != digest:
        sys.exit("Release candidate does not match the action digest")
    identity = "https://github.com/iuriaranda/fluxplan/.github/workflows/release-candidate.yml@refs/heads/main"
os.execvp("cosign", ["cosign", "verify", "--certificate-identity", identity,
                "--certificate-oidc-issuer", "https://token.actions.githubusercontent.com", image])
