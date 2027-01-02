import hashlib
import json
from pathlib import Path
import shutil
import tempfile
import unittest

import build_offline_asr as asr
import verify_app_bundle as check


ROOT = Path(__file__).resolve().parents[1]
INDEX = "third-party-notices.json"


def stage_notices(resources):
    for relative in json.loads((ROOT / "mygo.json").read_text())["resources"]:
        shutil.copyfile(ROOT / relative, resources / Path(relative).name)


def stage_offline_notices(root, arch):
    manifest = {"licenses": asr.license_index(), "files": {}, "architecture": arch,
                "source_revisions": {k: v[1] for k, v in asr.PINS.items()},
                "onnxruntime_version": asr.ONNXRUNTIME_VERSION}
    for entry in manifest["licenses"]:
        path = root / entry["file"]
        path.write_text(entry["source"])
        manifest["files"][entry["file"]] = hashlib.sha256(path.read_bytes()).hexdigest()
    (root / "manifest.json").write_text(json.dumps(manifest))


class LicenseTests(unittest.TestCase):
    def setUp(self):
        temp = tempfile.TemporaryDirectory()
        self.addCleanup(temp.cleanup)
        self.resources = Path(temp.name)
        stage_notices(self.resources)

    def test_missing_and_truncated(self):
        path = self.resources / "go-plist.txt"
        path.unlink()
        for data in (None, b"", b"truncated"):
            if data is not None:
                path.write_bytes(data)
            with self.subTest(data=data), self.assertRaisesRegex(ValueError, "go-plist"):
                check.verify_notices(self.resources)

    def test_go_group_requires_every_original_and_identical_text(self):
        config = json.loads((ROOT / "mygo.json").read_text())
        source = self.resources / "source"
        source.mkdir()
        (source / "mygo.json").write_text(json.dumps(config))
        for item in config["resources"]:
            path = source / item
            path.parent.mkdir(parents=True, exist_ok=True)
            shutil.copyfile(ROOT / item, path)
        name = "go-x-net.txt"
        (self.resources / name).unlink()
        with self.assertRaisesRegex(ValueError, name):
            check.verify_notices(self.resources)
        for path in (self.resources / name, source / "Assets/Licenses" / name):
            path.write_text("a different license")
        with self.assertRaisesRegex(ValueError, "Go notices"):
            check.verify_notices(self.resources, source_root=source)

    def test_runtime_only_preview_uses_separate_notice_manifest(self):
        paths = json.loads((ROOT / "mygo.json").read_text())["resources"]
        staged = paths + list(check.mlx_runtime.runtime_preview_resource_paths())
        self.assertEqual(check.verify_notices(self.resources, staged),
                         check.verify_notices(self.resources, paths))

    def test_basename_collision(self):
        paths = json.loads((ROOT / "mygo.json").read_text())["resources"]
        with self.assertRaisesRegex(ValueError, "basename"):
            check.verify_notices(self.resources, paths + ["another/notice.MD"])

    def test_index_digest(self):
        (self.resources / INDEX).write_text("[]")
        with self.assertRaisesRegex(ValueError, INDEX):
            check.verify_notices(self.resources)

    def test_offline_manifest(self):
        root = self.resources
        (root / "licenses").mkdir()
        stage_offline_notices(root, "arm64")
        check.verify_offline_notices(root, "arm64")
        path = root / "manifest.json"
        manifest = json.loads(path.read_text())
        name = manifest["licenses"][-1]["file"]
        manifest["files"][name] = "0" * 64
        path.write_text(json.dumps(manifest))
        with self.assertRaisesRegex(ValueError, "hash"):
            check.verify_offline_notices(root, "arm64")
        (root / name).unlink()
        manifest["licenses"].pop()
        del manifest["files"][name]
        path.write_text(json.dumps(manifest))
        with self.assertRaisesRegex(ValueError, "licenses"):
            check.verify_offline_notices(root, "arm64")
