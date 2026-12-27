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

    def run_step(self, step_text, env, setup=None):
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            remote = root / "remote.git"
            repo = root / "repo"
            def git(*args, cwd=repo):
                return subprocess.check_output(["git", *args], cwd=cwd, text=True).strip()
            repo.mkdir()
            subprocess.run(["git", "init", "-q", "--bare", str(remote)], check=True)
            git("init", "-q", "-b", "main")
            git("config", "user.name", "tester")
            git("config", "user.email", "test@example.org")
            (repo / "scripts").mkdir()
            for path in ("action.yml", "README.md", "scripts/release-pin.py"):
                shutil.copy(path, repo / path)
            git("add", ".")
            git("commit", "-q", "-m", "initial")
            git("remote", "add", "origin", str(remote))
            git("push", "-q", "origin", "main")
            sha = git("rev-parse", "HEAD")
            if setup:
                setup(git, sha)
            gh = root / "gh"
            gh.write_text("#!/usr/bin/env bash\necho \"$GH_FAKE_OUTPUT\" >&2\nexit \"${GH_FAKE_EXIT:-0}\"\n")
            gh.chmod(0o755)
            return subprocess.run(["bash", "-e", "-c", step_text], cwd=repo, text=True, capture_output=True, env={
                **os.environ, "GITHUB_SHA": sha, "IMAGE": "example/image", "DIGEST": "sha256:" + "a" * 64,
                "PATH": str(root) + os.pathsep + os.environ["PATH"], **env,
            }), sha

    def workflow_step(self, job, match):
        workflow = yaml.safe_load(Path(".github/workflows/release-candidate.yml").read_text())
        return next(s["run"] for s in workflow["jobs"][job]["steps"] if match(s))

    def validate(self, version, setup=None):
        step = self.workflow_step("validate", lambda s: "VERSION" in s.get("env", {}))
        def with_origin(git, sha):
            if setup:
                setup(git, sha)
        # validate runs in a clone with origin pointing at the bare remote
        return self.run_step(step, {"VERSION": version}, with_origin)

    def test_validate_messages(self):
        res, _ = self.validate("v0.3.0")
        self.assertEqual(res.returncode, 0, res.stderr)
        res, _ = self.validate("0.3")
        self.assertNotEqual(res.returncode, 0)
        self.assertIn("Invalid version '0.3'", res.stdout)
        def move_main(git, sha):
            git("commit", "-q", "--allow-empty", "-m", "next")
            git("push", "-q", "origin", "main")
            self.moved = git("rev-parse", "HEAD")
        res, sha = self.validate("v0.3.0", move_main)
        self.assertNotEqual(res.returncode, 0)
        self.assertIn("main is no longer the commit this run started from", res.stdout)
        self.assertIn(sha, res.stdout)
        self.assertIn(self.moved, res.stdout)
        def tag(git, sha):
            git("tag", "v0.3.0")
            git("push", "-q", "origin", "v0.3.0")
        res, _ = self.validate("v0.3.0", tag)
        self.assertIn("The tag v0.3.0 already exists", res.stdout)
        self.assertNotEqual(res.returncode, 0)
        def branch(git, sha):
            git("push", "-q", "origin", "main:refs/heads/release-v0.3.0")
        res, _ = self.validate("v0.3.0", branch)
        self.assertIn("The release branch release-v0.3.0 already exists", res.stdout)
        self.assertNotEqual(res.returncode, 0)

    def open_pr(self, setup=None, env=None):
        step = self.workflow_step("publish-image", lambda s: s.get("name") == "Open the release pull request")
        return self.run_step(step, {"VERSION": "v0.3.0", **(env or {})}, setup)

    def test_open_pr_failure_messages(self):
        def move_main(git, sha):
            git("commit", "-q", "--allow-empty", "-m", "next")
            git("push", "-q", "origin", "main")
            self.moved = git("rev-parse", "HEAD")
        res, sha = self.open_pr(move_main)
        self.assertNotEqual(res.returncode, 0)
        self.assertIn("main moved while the candidate was built", res.stdout)
        self.assertIn(sha, res.stdout)
        self.assertIn(self.moved, res.stdout)
        def branch(git, sha):
            git("switch", "-q", "-c", "earlier")
            git("commit", "-q", "--allow-empty", "-m", "earlier attempt")
            git("push", "-q", "origin", "earlier:refs/heads/release-v0.3.0")
            git("switch", "-q", "main")
        res, _ = self.open_pr(branch)
        self.assertNotEqual(res.returncode, 0)
        self.assertIn("Pushing the release branch release-v0.3.0 was rejected", res.stdout)
        res, _ = self.open_pr(env={"GH_FAKE_EXIT": "1", "GH_FAKE_OUTPUT": "GraphQL: GitHub Actions is not permitted to create or approve pull requests (createPullRequest)"})
        self.assertNotEqual(res.returncode, 0)
        self.assertIn("Allow GitHub Actions to create and approve pull requests", res.stdout)
        res, _ = self.open_pr(env={"GH_FAKE_EXIT": "1", "GH_FAKE_OUTPUT": "boom"})
        self.assertNotEqual(res.returncode, 0)
        self.assertIn("gh pr create failed for branch release-v0.3.0", res.stdout)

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
