# [INPUT] A staged copy of the declared bundle resources.
# [OUTPUT] Privacy source, digest and basename regression checks.
# [POS] Bundle verification tests.
# [PROTOCOL]: 变更时更新此头部，然后检查 CLAUDE.md
import hashlib
import json
from pathlib import Path
import tempfile
import unittest

from test_license_bundle import ROOT, stage_notices
from verify_app_bundle import verify_notices


class PrivacyBundleTests(unittest.TestCase):
    def setUp(self):
        directory = tempfile.TemporaryDirectory()
        self.addCleanup(directory.cleanup)
        self.resources = Path(directory.name)
        stage_notices(self.resources)

    def test_privacy_matches_source(self):
        hashes = verify_notices(self.resources)
        self.assertEqual(hashes["Resources/PRIVACY.md"],
                         hashlib.sha256((ROOT / "PRIVACY.md").read_bytes()).hexdigest())
        path = self.resources / "PRIVACY.md"
        path.unlink()
        for data in (None, b"", b"truncated"):
            if data is not None:
                path.write_bytes(data)
            with self.subTest(data=data), self.assertRaisesRegex(ValueError, "PRIVACY.md"):
                verify_notices(self.resources)

    def test_privacy_is_unique_and_required(self):
        paths = json.loads((ROOT / "mygo.json").read_text())["resources"]
        with self.assertRaisesRegex(ValueError, "basename"):
            verify_notices(self.resources, paths + ["other/privacy.MD"])
        paths.remove("PRIVACY.md")
        for extra in ([], ["other/PRIVACY.md"]):
            with self.subTest(extra=extra), self.assertRaisesRegex(ValueError, "PRIVACY.md"):
                verify_notices(self.resources, paths + extra)
