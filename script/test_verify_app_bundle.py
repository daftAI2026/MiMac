"""Verify the frozen Dev receipt boundary used by permission acceptance."""

import json
from pathlib import Path
from tempfile import TemporaryDirectory
import unittest
from unittest.mock import patch

from live_acceptance import verify_fixed_dev


class FixedDevReceiptTests(unittest.TestCase):
    def setUp(self):
        directory = TemporaryDirectory()
        self.addCleanup(directory.cleanup)
        root = Path(directory.name).resolve()
        self.bundle = root / "MiMac Dev.app"
        self.bundle.mkdir()
        self.receipt = root / "bundle-verification.json"
        self.hashes = {
            "MacOS/MiMac Dev": "1" * 64,
            "Resources/libMiMacSysMic.dylib": "2" * 64,
            "Resources/PRIVACY.md": "3" * 64,
            "Resources/OfflineASR/worker": "4" * 64,
        }
        self.receipt.write_text(json.dumps({
            "arch": "arm64", "bundle": str(self.bundle), "sha256": self.hashes,
        }))
        self.enterContext(patch("live_acceptance.fixed_dev_bundle", return_value=self.bundle))
        self.verify = self.enterContext(patch("live_acceptance.verify"))

    def test_reverify_same_dev_and_complete_payload(self):
        self.verify.return_value = {"sha256": self.hashes}
        self.assertEqual(verify_fixed_dev(self.receipt), (self.bundle, "arm64"))
        self.verify.assert_called_once_with(self.bundle, "arm64", development=True, require_audio_installer=True)

    def test_reverify_runtime_only_dev_with_receipt_profile(self):
        record = json.loads(self.receipt.read_text())
        record["offline_mlx"] = {"profile": "mlx-runtime-only"}
        self.receipt.write_text(json.dumps(record))
        self.verify.return_value = record
        self.assertEqual(verify_fixed_dev(self.receipt), (self.bundle, "arm64"))
        self.verify.assert_called_once_with(self.bundle, "arm64", development=True,
                                             require_audio_installer=True, offline_mlx_profile="mlx-runtime-only")
        self.verify.return_value = {**record, "sha256": {}}
        with self.assertRaisesRegex(RuntimeError, "differs"):
            verify_fixed_dev(self.receipt)

    def test_changed_payload_rejected(self):
        for name in self.hashes:
            with self.subTest(name=name), self.assertRaisesRegex(RuntimeError, "differs"):
                self.verify.return_value = {"sha256": {**self.hashes, name: "0" * 64}}
                verify_fixed_dev(self.receipt)

    def test_other_bundle_rejected_before_verification(self):
        receipt = json.loads(self.receipt.read_text())
        receipt["bundle"] = str(self.bundle.with_name("Other.app"))
        self.receipt.write_text(json.dumps(receipt))
        with self.assertRaisesRegex(RuntimeError, "canonical bundle"):
            verify_fixed_dev(self.receipt)
        self.verify.assert_not_called()
