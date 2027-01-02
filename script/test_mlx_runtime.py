"""Hardware-independent cases for the optional Dev payload."""
import hashlib
import json
from pathlib import Path
import tempfile
import unittest
from unittest.mock import patch

import mlx_runtime as mlx


class RuntimeTests(unittest.TestCase):
    def setUp(self):
        tmp = tempfile.TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        self.home = Path(tmp.name)
        self.resources = self.home / "Library/Developer/MiMac"
        self.folder = self.resources / mlx.DIRECTORY
        self.python = self.folder / "bin/python"
        self.enterContext(patch.object(Path, "home", return_value=self.home))

    def provision(self):
        self.python.parent.mkdir(parents=True)
        self.python.write_bytes(b"synthetic")
        self.python.chmod(0o700)
        tree = {"bin/python": hashlib.sha256(b"synthetic").hexdigest()}
        key = hashlib.sha256(json.dumps(tree, separators=(",", ":")).encode()).hexdigest()
        self.enterContext(patch.object(mlx, "PAYLOAD_SHA256", key))

    def test_staged_only_in_arm_dev(self):
        config = {"resources": []}
        self.assertFalse(mlx.add_dev_resources(config, "arm64"))
        self.assertEqual(mlx.bundle_files(self.resources, "arm64", True), {})
        self.provision()
        self.assertFalse(mlx.add_dev_resources(config, "amd64"))
        self.assertTrue(mlx.add_dev_resources(config, "arm64"))
        self.assertEqual(config["resources"], [str(self.folder)])
        self.assertEqual(list(mlx.bundle_files(self.resources, "arm64", True)),
                         ["Resources/OfflineMLX/bin/python"])
        for arch, dev in [("amd64", True), ("arm64", False)]:
            with self.assertRaises(ValueError):
                mlx.bundle_files(self.resources, arch, dev)

    def test_reject_changed_tree_and_redirects(self):
        self.provision()
        unknown = self.folder / "extra.py"
        unknown.write_bytes(b"")
        with self.assertRaises(ValueError):
            mlx.verified_files(self.folder)
        unknown.unlink()
        self.python.chmod(0o600)
        with self.assertRaises(ValueError):
            mlx.verified_files(self.folder)
        self.python.chmod(0o700)
        self.python.write_bytes(b"changed")
        with self.assertRaises(ValueError):
            mlx.verified_files(self.folder)
        self.python.unlink()
        self.python.symlink_to("/bin/sh")
        with self.assertRaises(ValueError):
            mlx.verified_files(self.folder)

    def test_draft_pair_is_pinned_and_dev_only(self):
        draft = self.resources / mlx.DRAFT
        draft.mkdir(parents=True)
        file = draft / "model.safetensors"
        file.write_bytes(b"draft")
        with self.assertRaises(ValueError):
            mlx.bundle_files(self.resources, "arm64", True)
        self.provision()
        with self.assertRaises(ValueError):
            mlx.add_dev_resources({"resources": []}, "arm64")
        with patch.object(mlx, "DRAFT_FILES", {file.name: hashlib.sha256(b"draft").hexdigest()}):
            cfg = {"resources": []}
            self.assertTrue(mlx.add_dev_resources(cfg, "arm64"))
            self.assertEqual(cfg["resources"], [str(self.folder), str(draft)])
            self.assertEqual(len(mlx.bundle_files(self.resources, "arm64", True)), 2)
            with self.assertRaises(ValueError):
                mlx.bundle_files(self.resources, "arm64", False)
            file.write_bytes(b"other")
            with self.assertRaises(ValueError):
                mlx.bundle_files(self.resources, "arm64", True)
            file.unlink()
            file.symlink_to(self.python)
            with self.assertRaises(ValueError):
                mlx.bundle_files(self.resources, "arm64", True)

    def test_large_draft_requires_its_own_model_and_runtime(self):
        large, draft = self.resources / mlx.LARGE, self.resources / mlx.LARGE_DRAFT
        draft.mkdir(parents=True)
        (draft / "model").write_bytes(b"large draft")
        self.enterContext(patch.object(mlx, "LARGE_DRAFT_FILES", {"model": hashlib.sha256(b"large draft").hexdigest()}))
        self.enterContext(patch.object(mlx, "LARGE_FILES", {"model": hashlib.sha256(b"large").hexdigest()}))
        for missing in ("runtime", "target"):
            with self.subTest(missing=missing), self.assertRaises(ValueError):
                mlx.add_dev_resources({"resources": []}, "arm64")
            with self.assertRaises(ValueError):
                mlx.bundle_files(self.resources, "arm64", True)
            if missing == "runtime":
                self.provision()
        large.mkdir()
        (large / "model").write_bytes(b"large")
        config = {"resources": []}
        self.assertTrue(mlx.add_dev_resources(config, "arm64"))
        self.assertEqual(config["resources"], list(map(str, (self.folder, large, draft))))
        self.assertEqual(len(mlx.bundle_files(self.resources, "arm64", True)), 3)
        (draft / "model").write_bytes(b"small draft")
        with self.assertRaises(ValueError):
            mlx.bundle_files(self.resources, "arm64", True)

    def test_vad_must_match_the_receipt(self):
        self.provision()
        directory = self.resources / mlx.VAD
        directory.mkdir()
        (directory / "model").write_bytes(b"test")
        with self.assertRaises(ValueError):
            mlx.add_dev_resources({"resources": []}, "arm64")
        with patch.object(mlx, "VAD_FILES", {"model": hashlib.sha256(b"test").hexdigest()}):
            config = {"resources": []}
            self.assertTrue(mlx.add_dev_resources(config, "arm64"))
            self.assertIn(str(directory), config["resources"])
            self.assertIn("Resources/OfflineVAD/model", mlx.bundle_files(self.resources, "arm64", True))
            (directory / "model").write_bytes(b"changed")
            with self.assertRaises(ValueError):
                mlx.bundle_files(self.resources, "arm64", True)
