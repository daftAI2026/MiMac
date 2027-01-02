"""Hardware-independent cases for the optional Dev payload."""
import hashlib
import json
from pathlib import Path
import subprocess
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
        self.enterContext(patch("mlx_runtime.subprocess.run"))
        self.license_files = {"Resources/OfflineMLXLicenses/manifest.json": "7" * 64}
        self.enterContext(patch("mlx_runtime.verify_license_bundle", return_value={
            "manifest_sha256": mlx.LICENSE_MANIFEST_SHA256,
            "files": 1,
            "sha256": self.license_files,
        }))
        self.enterContext(patch("mlx_runtime.stage_preview_licenses", side_effect=lambda source, destination, artifact_root, *, development: Path(destination)))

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
        self.assertEqual(Path(config["resources"][0]).name, mlx.DIRECTORY)
        self.assertEqual(Path(config["resources"][1]).name, mlx.LICENSE_DIRECTORY)
        self.assertEqual(list(mlx.bundle_files(self.resources, "arm64", True)),
                         ["Resources/OfflineMLX/bin/python", "Resources/OfflineMLXLicenses/manifest.json"])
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
            self.assertEqual([Path(item).name for item in cfg["resources"]],
                             [mlx.DIRECTORY, mlx.DRAFT, mlx.LICENSE_DIRECTORY])
            self.assertEqual(len(mlx.bundle_files(self.resources, "arm64", True)), 3)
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
        self.assertEqual([Path(item).name for item in config["resources"]],
                         [mlx.DIRECTORY, mlx.LARGE, mlx.LARGE_DRAFT, mlx.LICENSE_DIRECTORY])
        self.assertEqual(len(mlx.bundle_files(self.resources, "arm64", True)), 4)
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
            self.assertEqual(Path(config["resources"][-1]).name, mlx.LICENSE_DIRECTORY)
            self.assertIn("Resources/OfflineVAD/model", mlx.bundle_files(self.resources, "arm64", True))
            (directory / "model").write_bytes(b"changed")
            with self.assertRaises(ValueError):
                mlx.bundle_files(self.resources, "arm64", True)

    def provision_preview(self):
        self.provision()
        draft = self.resources / mlx.DRAFT
        vad = self.resources / mlx.VAD
        draft.mkdir()
        vad.mkdir()
        (draft / "config.json").write_bytes(b"draft config")
        (draft / "model.safetensors").write_bytes(b"draft weights")
        (vad / "config.json").write_bytes(b"vad config")
        (vad / "model.safetensors").write_bytes(b"vad weights")
        self.enterContext(patch.object(mlx, "DRAFT_FILES", {
            "config.json": hashlib.sha256(b"draft config").hexdigest(),
            "model.safetensors": hashlib.sha256(b"draft weights").hexdigest(),
        }))
        self.enterContext(patch.object(mlx, "VAD_FILES", {
            "config.json": hashlib.sha256(b"vad config").hexdigest(),
            "model.safetensors": hashlib.sha256(b"vad weights").hexdigest(),
        }))

    def provision_runtime_source(self):
        self.provision()
        model = self.folder / "model"
        model.mkdir()
        (model / "config.json").write_bytes(b"fixture model config")
        (model / "model.safetensors").write_bytes(b"fixture model weights")
        files = {
            "bin/python": hashlib.sha256(self.python.read_bytes()).hexdigest(),
            "model/config.json": hashlib.sha256(b"fixture model config").hexdigest(),
            "model/model.safetensors": hashlib.sha256(b"fixture model weights").hexdigest(),
        }
        key = hashlib.sha256(json.dumps(files, sort_keys=True, separators=(",", ":")).encode()).hexdigest()
        self.enterContext(patch.object(mlx, "PAYLOAD_SHA256", key))
        self.assertEqual(mlx.verified_files(self.folder), files)
        return files

    def test_preview_profile_requires_exact_small_runtime_draft_and_vad(self):
        self.provision_preview()
        files = mlx.verify_preview_payload(self.resources, "arm64")
        self.assertEqual(len(files), 5)
        self.assertEqual(mlx.preview_resource_paths(), [
            ".mygo/offline-mlx-payload/OfflineMLX",
            ".mygo/offline-mlx-payload/OfflineDraft",
            ".mygo/offline-mlx-payload/OfflineVAD",
            ".mygo/offline-mlx-payload/OfflineMLXLicenses",
        ])
        bundled = mlx.bundle_files(self.resources, "arm64", False, mlx.PREVIEW_PROFILE)
        self.assertEqual(bundled, files | self.license_files)
        for arch in ("amd64",):
            with self.assertRaisesRegex(ValueError, "requires arm64"):
                mlx.bundle_files(self.resources, arch, False, mlx.PREVIEW_PROFILE)
        with self.assertRaisesRegex(ValueError, "outside the arm64 Dev lane"):
            mlx.bundle_files(self.resources, "arm64", False)

    def test_preview_profile_rejects_large_models_and_missing_small_components(self):
        self.provision_preview()
        (self.resources / mlx.LARGE).mkdir()
        with self.assertRaisesRegex(ValueError, "extra=.*OfflineMLXLarge"):
            mlx.verify_preview_payload(self.resources, "arm64")
        (self.resources / mlx.LARGE).rmdir()
        (self.resources / mlx.DRAFT / "model.safetensors").unlink()
        with self.assertRaisesRegex(ValueError, "unexpected OfflineDraft resources"):
            mlx.verify_preview_payload(self.resources, "arm64")

    def test_preview_staging_copies_only_allowlisted_payload_and_rechecks_hashes(self):
        self.provision_preview()
        source = self.resources
        destination = self.home / "staging" / "offline-mlx-payload"
        mlx.stage_preview_payload(source, destination, "arm64")
        self.assertEqual(mlx.verify_preview_payload(destination, "arm64"),
                         mlx.verify_preview_payload(source, "arm64"))
        with self.assertRaisesRegex(ValueError, "already exists"):
            mlx.stage_preview_payload(source, destination, "arm64")

    def test_runtime_only_preview_stages_signed_runtime_without_any_weights(self):
        source_files = self.provision_runtime_source()
        source = self.resources
        destination = self.home / "staging" / "mlx-runtime-payload"
        mlx.stage_runtime_preview_payload(source, destination, "arm64")

        runtime = destination / mlx.DIRECTORY
        self.assertTrue((runtime / "bin/python").is_file())
        self.assertFalse((runtime / "model").exists())
        self.assertFalse((destination / mlx.DRAFT).exists())
        self.assertFalse((destination / mlx.VAD).exists())
        files = mlx.verify_runtime_preview_payload(destination, "arm64")
        self.assertEqual(set(files), {
            "Resources/OfflineMLX/bin/python",
            f"Resources/{mlx.RUNTIME_MANIFEST_DIRECTORY}/{mlx.RUNTIME_MANIFEST_NAME}",
        })
        manifest = json.loads((destination / mlx.RUNTIME_MANIFEST_DIRECTORY / mlx.RUNTIME_MANIFEST_NAME).read_text())
        self.assertEqual(manifest["source_payload_sha256"], mlx.PAYLOAD_SHA256)
        self.assertEqual(manifest["source_files"], source_files)
        self.assertEqual(mlx.runtime_preview_resource_paths(), [
            f"{mlx.RUNTIME_STAGE_RELATIVE.as_posix()}/{mlx.DIRECTORY}",
            f"{mlx.RUNTIME_STAGE_RELATIVE.as_posix()}/{mlx.RUNTIME_MANIFEST_DIRECTORY}",
            f"{mlx.RUNTIME_STAGE_RELATIVE.as_posix()}/{mlx.LICENSE_DIRECTORY}",
        ])

    def test_runtime_only_preview_rejects_symlink_and_extra_weight_files(self):
        self.provision_runtime_source()
        destination = self.home / "staging" / "mlx-runtime-payload"
        mlx.stage_runtime_preview_payload(self.resources, destination, "arm64")
        python = destination / mlx.DIRECTORY / "bin/python"
        python.unlink()
        python.symlink_to(self.python)
        with self.assertRaisesRegex(ValueError, "symlink|redirect"):
            mlx.verify_runtime_preview_payload(destination, "arm64")

        python.unlink()
        python.write_bytes(b"synthetic")
        python.chmod(0o700)
        model = destination / mlx.DIRECTORY / "model"
        model.mkdir()
        (model / "model.safetensors").write_bytes(b"must not be packaged")
        with self.assertRaisesRegex(ValueError, "differ|unexpected|weight"):
            mlx.verify_runtime_preview_payload(destination, "arm64")

    def test_runtime_only_preview_rejects_a_redirected_manifest_and_optional_model_resources(self):
        self.provision_runtime_source()
        destination = self.home / "staging" / "mlx-runtime-payload"
        mlx.stage_runtime_preview_payload(self.resources, destination, "arm64")
        manifest = destination / mlx.RUNTIME_MANIFEST_DIRECTORY / mlx.RUNTIME_MANIFEST_NAME
        contents = manifest.read_bytes()
        manifest.unlink()
        manifest.symlink_to(self.python)
        with self.assertRaisesRegex(ValueError, "manifest|redirect"):
            mlx.verify_runtime_preview_payload(destination, "arm64")
        manifest.unlink()
        manifest.write_bytes(contents)

        tampered = json.loads(contents)
        tampered["source_files"]["model/model.safetensors"] = "0" * 64
        manifest.write_text(json.dumps(tampered), encoding="utf-8")
        with self.assertRaisesRegex(ValueError, "pinned source payload"):
            mlx.verify_runtime_preview_payload(destination, "arm64")
        manifest.write_bytes(contents)

        (destination / mlx.DRAFT).mkdir()
        with self.assertRaisesRegex(ValueError, "fixed profile"):
            mlx.verify_runtime_preview_payload(destination, "arm64")

    def test_dev_can_build_and_verify_the_runtime_only_profile_from_the_same_input(self):
        self.provision_runtime_source()
        config = {"resources": []}
        # Mocking Path.home isolates the input, but the real Dev stages
        # relative to the checkout. Never read or seed that build cache.
        destination = self.home / "staging" / "runtime-only"
        with patch.object(mlx, "RUNTIME_STAGE_RELATIVE", destination):
            self.assertTrue(mlx.add_dev_resources(config, "arm64", runtime_only=True))
        self.assertEqual(Path(config["resources"][0]).parent, destination)
        self.assertEqual([Path(path).name for path in config["resources"]], [
            mlx.DIRECTORY, mlx.RUNTIME_MANIFEST_DIRECTORY, mlx.LICENSE_DIRECTORY,
        ])
        staged = Path(config["resources"][0]).parent
        files = mlx.bundle_files(staged, "arm64", True, mlx.RUNTIME_PREVIEW_PROFILE)
        self.assertIn(f"Resources/{mlx.RUNTIME_MANIFEST_DIRECTORY}/{mlx.RUNTIME_MANIFEST_NAME}", files)
        self.assertFalse(any(path.startswith("Resources/OfflineDraft/") or path.startswith("Resources/OfflineVAD/") for path in files))

    def test_pinned_runtime_native_code_checks_signature_and_arm64_slice(self):
        self.provision()
        extension = self.folder / "lib/python3.12/site-packages/mlx/core.so"
        extension.parent.mkdir(parents=True)
        extension.write_bytes(b"extension")
        calls = []

        def run(command, check):
            calls.append(command)
            self.assertTrue(check)

        with patch("mlx_runtime.subprocess.run", side_effect=run):
            self.assertEqual(mlx.verify_mlx_code(self.resources, "arm64"), [
                "bin/python",
                "lib/python3.12/site-packages/mlx/core.so",
            ])
        self.assertEqual([call[0] for call in calls], [
            "/usr/bin/lipo", "/usr/bin/codesign", "/usr/bin/lipo", "/usr/bin/codesign",
        ])
        self.assertTrue(all("arm64" in call for call in calls if call[0] == "/usr/bin/lipo"))
        with patch("mlx_runtime.subprocess.run", side_effect=subprocess.CalledProcessError(1, ["codesign"])):
            with self.assertRaises(subprocess.CalledProcessError):
                mlx.verify_mlx_code(self.resources, "arm64")


class LicenseBundleTests(unittest.TestCase):
    def setUp(self):
        temporary = tempfile.TemporaryDirectory()
        self.addCleanup(temporary.cleanup)
        self.root = Path(temporary.name)
        self.source = self.root / "OfflineMLXLicenses"
        self.source.mkdir()
        self.artifacts = self.root / "payload"
        artifact = self.artifacts / "OfflineMLX/model/model.safetensors"
        artifact.parent.mkdir(parents=True)
        artifact.write_bytes(b"fixed model fixture")
        license_text = self.source / "Apache-2.0.txt"
        license_text.write_text("fixture Apache license\n", encoding="utf-8")
        attributes = b"*.txt -text -diff\n"
        (self.source / ".gitattributes").write_bytes(attributes)
        (self.source / "README.md").write_text("source only\n", encoding="utf-8")
        license_sha = hashlib.sha256(license_text.read_bytes()).hexdigest()
        artifact_sha = hashlib.sha256(artifact.read_bytes()).hexdigest()
        manifest = {
            "schema_version": 1,
            "architecture": "arm64",
            "license_files": {"Apache-2.0.txt": license_sha},
            "entries": [{
                "id": "model.fixture",
                "group": "weights",
                "name": "Fixture model",
                "version": "1",
                "spdx": "Apache-2.0",
                "source_url": "https://example.invalid/model",
                "source_revision": "fixture-revision",
                "license_files": ["Apache-2.0.txt"],
                "artifacts": [{"path": "OfflineMLX/model/model.safetensors", "sha256": artifact_sha}],
            }],
        }
        manifest_bytes = (json.dumps(manifest, indent=2) + "\n").encode()
        (self.source / "manifest.json").write_bytes(manifest_bytes)
        self.enterContext(patch.object(mlx, "LICENSE_MANIFEST_SHA256",
                                       hashlib.sha256(manifest_bytes).hexdigest()))
        self.enterContext(patch.object(mlx, "LICENSE_GITATTRIBUTES_SHA256",
                                       hashlib.sha256(attributes).hexdigest()))

    def test_dev_can_omit_optional_resources_without_relaxing_preview(self):
        file = self.source / "manifest.json"
        manifest = json.loads(file.read_bytes())
        for directory in (mlx.DRAFT, mlx.VAD):
            manifest["entries"][0]["artifacts"].append({
                "path": directory + "/config.json", "sha256": hashlib.sha256(b"fixed").hexdigest(),
            })
        file.write_text(json.dumps(manifest))
        with patch.object(mlx, "LICENSE_MANIFEST_SHA256", hashlib.sha256(file.read_bytes()).hexdigest()):
            with self.assertRaisesRegex(ValueError, "artifact"):
                mlx.verify_license_bundle(self.source, self.artifacts, source_only=True)
            (self.artifacts / mlx.LARGE).mkdir()
            dest = self.root / "dev" / mlx.LICENSE_DIRECTORY
            mlx.stage_preview_licenses(self.source, dest, self.artifacts, development=True)
            for directory in (mlx.DRAFT, mlx.VAD):
                (self.artifacts / directory).mkdir()
                opt = self.artifacts / directory / "config.json"
                opt.write_bytes(b"changed")
                with self.assertRaisesRegex(ValueError, "hash mismatch"):
                    mlx.verify_license_bundle(dest, self.artifacts, development=True)
                opt.write_bytes(b"fixed")
            mlx.verify_license_bundle(dest, self.artifacts, development=True)
            with self.assertRaisesRegex(ValueError, "Large"):
                mlx.verify_license_bundle(dest, self.artifacts)

    def test_source_manifest_stages_only_declared_license_material(self):
        source_receipt = mlx.verify_license_bundle(self.source, self.artifacts, source_only=True)
        destination = self.root / "stage" / mlx.LICENSE_DIRECTORY
        destination.parent.mkdir()
        mlx.stage_preview_licenses(self.source, destination, self.artifacts)
        staged_receipt = mlx.verify_license_bundle(destination, self.artifacts)
        self.assertEqual(source_receipt, staged_receipt)
        self.assertFalse((destination / "README.md").exists())
        self.assertFalse((destination / ".gitattributes").exists())
        self.assertEqual(sorted(path.relative_to(destination).as_posix()
                                for path in destination.rglob("*") if path.is_file()),
                         ["Apache-2.0.txt", "manifest.json"])

    def test_license_hash_artifact_hash_and_extra_files_are_rejected(self):
        license_path = self.source / "Apache-2.0.txt"
        license_path.write_text("tampered\n", encoding="utf-8")
        with self.assertRaisesRegex(ValueError, "license checksum mismatch"):
            mlx.verify_license_bundle(self.source, self.artifacts, source_only=True)
        license_path.write_text("fixture Apache license\n", encoding="utf-8")
        artifact = self.artifacts / "OfflineMLX/model/model.safetensors"
        artifact.write_bytes(b"changed model")
        with self.assertRaisesRegex(ValueError, "artifact hash mismatch"):
            mlx.verify_license_bundle(self.source, self.artifacts, source_only=True)
        artifact.write_bytes(b"fixed model fixture")
        (self.source / "unlisted.txt").write_text("extra\n", encoding="utf-8")
        with self.assertRaisesRegex(ValueError, "differ from the pinned manifest"):
            mlx.verify_license_bundle(self.source, self.artifacts, source_only=True)

    def test_runtime_only_license_bundle_keeps_all_notices_and_rejects_omitted_artifacts(self):
        runtime_only = self.root / "runtime-only"
        runtime_only.mkdir()
        omitted = ("OfflineMLX/model",)
        source_receipt = mlx.verify_license_bundle(
            self.source, runtime_only, source_only=True, allow_omitted_artifact_roots=omitted
        )
        destination = runtime_only / mlx.LICENSE_DIRECTORY
        mlx.stage_preview_licenses(self.source, destination, self.artifacts)
        staged_receipt = mlx.verify_license_bundle(
            destination, runtime_only, allow_omitted_artifact_roots=omitted
        )
        self.assertEqual(source_receipt, staged_receipt)
        self.assertEqual(sorted(path.name for path in destination.iterdir()), ["Apache-2.0.txt", "manifest.json"])

        artifact = runtime_only / "OfflineMLX/model/model.safetensors"
        artifact.parent.mkdir(parents=True)
        artifact.write_bytes(b"fixed model fixture")
        with self.assertRaisesRegex(ValueError, "unexpected omitted"):
            mlx.verify_license_bundle(destination, runtime_only, allow_omitted_artifact_roots=omitted)
