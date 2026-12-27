import os
import subprocess
import yaml
import runpy
import shutil
import tempfile
import unittest
from pathlib import Path

update = runpy.run_path("scripts/release-pin.py")["update"]


class ReleasePinTest(unittest.TestCase):
    def test_pin_is_pushed_before_pr_creation(self):
        workflow = yaml.safe_load(Path(".github/workflows/release-candidate.yml").read_text())
        steps = workflow["jobs"]["publish-image"]["steps"]
        open_pr = next(step["run"] for step in steps if step.get("name") == "Open the release pull request")
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            remote = root / "remote.git"
            repo = root / "repo"
            def git(*args):
                return subprocess.check_output(["git", *args], cwd=repo, text=True).strip()
            repo.mkdir()
            git("init", "--bare", str(remote))
            git("init", "-b", "main")
            git("config", "user.name", "tester")
            git("config", "user.email", "test@example.org")
            (repo / "scripts").mkdir()
            for path in ("action.yml", "README.md", "scripts/release-pin.py"):
                shutil.copy(path, repo / path)
            git("add", ".")
            git("commit", "-m", "initial")
            git("remote", "add", "origin", str(remote))
            git("push", "origin", "main")
            digest = "sha256:" + "a" * 64
            # Inspect the remote head at the moment the workflow opens the PR.
            gh = root / "gh"
            gh.write_text("""#!/usr/bin/env bash
set -eu
[[ "$1 $2" == "pr create" ]]
git clone --quiet --branch "release-$VERSION" "$REMOTE" "$REMOTE.review"
cd "$REMOTE.review"
git log -1 --format=%b | grep -Fx "Candidate: $DIGEST"
python3 scripts/release-pin.py check "$VERSION" "$DIGEST"
""")
            gh.chmod(0o755)
            subprocess.run(["bash", "-eu", "-c", open_pr], cwd=repo, check=True, env={
                **os.environ, "VERSION": "v1.2.3", "DIGEST": digest, "REMOTE": str(remote),
                "GITHUB_SHA": git("rev-parse", "HEAD"), "IMAGE": "example/image",
                "PATH": str(root) + os.pathsep + os.environ["PATH"],
            })

    def test_successive_releases_and_mismatch(self):
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            for path in ("action.yml", "README.md"):
                shutil.copy(path, root)
            for version, char in (("v1.2.3", "a"), ("v1.2.4", "b")):
                digest = "sha256:" + char * 64
                update(root, version, digest)
                update(root, version, digest, check=True)
                self.assertEqual((root / "README.md").read_text().count("uses: iuriaranda/fluxplan@" + version), 2)
                with self.assertRaises(ValueError):
                    update(root, version, "sha256:" + "0" * 64, check=True)
            with self.assertRaises(ValueError):
                update(root, "v1.2.3-rc.1", digest)


if __name__ == "__main__":
    unittest.main()
