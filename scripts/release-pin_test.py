import runpy
import shutil
import tempfile
import unittest
from pathlib import Path

update = runpy.run_path("scripts/release-pin.py")["update"]


class ReleasePinTest(unittest.TestCase):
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
