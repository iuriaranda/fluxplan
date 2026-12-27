"""Update and verify the action and documentation for a release."""
import argparse
from pathlib import Path
import re


def update(root, version, digest, check=False):
    if not re.fullmatch(r"v(?:0|[1-9]\d*)(?:\.(?:0|[1-9]\d*)){2}", version):
        raise ValueError("Expected a release version")
    if not re.fullmatch(r"sha256:[0-9a-f]{64}", digest):
        raise ValueError("Expected a SHA-256 digest")

    def replace(text, pattern, replacement, count=1):
        result, matches = re.subn(pattern, lambda _: replacement, text, flags=re.M)
        if matches != count:
            raise ValueError(f"Expected {count} matches for {pattern}, found {matches}")
        return result

    action = root / "action.yml"
    readme = root / "README.md"
    pin = replace(action.read_text(), r"(?<=^  # renovate: datasource=docker currentValue=)v\S+$", version)
    pin = replace(pin, r"(?<=^  image: docker://ghcr\.io/iuriaranda/fluxplan@)sha256:[0-9a-f]{64}$", digest)
    doc = readme.read_text().replace("Pin the action to the full commit that contains \x60action.yml\x60.\n"
                                     "The v0.1.0 tag contains the image source but predates the action.\n"
                                     "Let Renovate track the action commit pin in each caller.",
                                     "The release tag points to the commit that pins its signed image.")
    doc = doc.replace("      # f808d8c adds the signed container action (PR #114).\n", "")
    doc = replace(doc, r"(?<=- uses: iuriaranda/fluxplan@)\S+$", version, 2)
    doc = replace(doc, r"(?<=github\.com/iuriaranda/fluxplan/blob/)[^/]+(?=/action\.yml$)", version)
    doc = replace(doc, r'(?<=\$workflow@refs/tags/)v[^"]+', version)
    doc = replace(doc, r"^digest=[0-9a-f]+\n(?:digest=\$\{digest\}[0-9a-f]+\n)?",
                  f"digest={digest[7:]}\n")
    doc = doc.replace(" (split here\nfor readability)", "")
    doc = replace(doc, r"^tag=v\S+$", f"tag={version}")
    for path, updated in ((action, pin), (readme, doc)):
        if check:
            if updated != path.read_text():
                raise ValueError(f"{path} does not match {version} at {digest}")
        else:
            path.write_text(updated)


if __name__ == "__main__":
    parser = argparse.ArgumentParser()
    parser.add_argument("mode", choices=["write", "check"])
    parser.add_argument("version")
    parser.add_argument("digest")
    args = parser.parse_args()
    update(Path.cwd(), args.version, args.digest, args.mode == "check")
