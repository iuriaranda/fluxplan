"""Verify the actual Docker action image against its release workflow identity."""
import pathlib
import re
import os
import sys

import yaml

metadata = pathlib.Path(sys.argv[1] if len(sys.argv) > 1 else "action.yml").read_text()
runs = yaml.safe_load(metadata)["runs"]
image = runs["image"].removeprefix("docker://")
release = re.search(r"^  # renovate: datasource=docker currentValue=(v\d+\.\d+\.\d+(?:-[\w.-]+)?)$", metadata, re.M)
if (not release or runs["using"] != "docker" or runs["image"] != "docker://" + image
        or not re.fullmatch(r"ghcr\.io/iuriaranda/fluxplan@sha256:[a-f0-9]{64}", image)):
    sys.exit("Expected a digest-pinned fluxplan release in action.yml")
identity = "https://github.com/iuriaranda/fluxplan/.github/workflows/release.yml@refs/tags/"
os.execvp("cosign", ["cosign", "verify", "--certificate-identity", identity + release[1],
                "--certificate-oidc-issuer", "https://token.actions.githubusercontent.com", image])
