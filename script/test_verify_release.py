#!/usr/bin/env python3

import copy
import hashlib
from contextlib import ExitStack
from itertools import permutations
import json
from pathlib import Path
import plistlib
import subprocess
import tempfile
import unittest
from unittest.mock import patch

from test_license_bundle import ROOT, stage_notices, stage_offline_notices
import mlx_runtime
from release_version import apply_release_identity, apply_versions, bundle_version
from verify_app_bundle import OFFLINE_ASR_LIBRARIES, OFFLINE_ASR_WORKERS, REQUIRED, REQUIRED_EXPORTS, SIRI, SYSMIC
from verify_release import SIRI_ABI_HOST_GATE, verify_build_info, verify_release, verify_source, verify_upgrade_identity, verify_versions


RELEASE_DATE = "2026.11.01"
BUILD_NUMBER = "42"
REVISION = "0123456789abcdef0123456789abcdef01234567"
SUPPORTED_HOST = {"os": "Darwin", "architecture": "arm64", "product_version": "27.2.1", "build_version": "fixture-build"}
FIXTURE_RUNTIME_SHA256 = hashlib.sha256(b"fixture MLX Python").hexdigest()
FIXTURE_MLX_PAYLOAD_SHA256 = hashlib.sha256(json.dumps(
    {"bin/python": FIXTURE_RUNTIME_SHA256}, sort_keys=True, separators=(",", ":")
).encode()).hexdigest()
FIXTURE_DRAFT_FILES = {
    "config.json": hashlib.sha256(b"fixture draft config").hexdigest(),
    "model.safetensors": hashlib.sha256(b"fixture draft model").hexdigest(),
}
FIXTURE_VAD_FILES = {
    "config.json": hashlib.sha256(b"fixture VAD config").hexdigest(),
    "model.safetensors": hashlib.sha256(b"fixture VAD model").hexdigest(),
}


def git(repo: Path, *args: str) -> str:
    result = subprocess.run(
        ["git", "-C", str(repo), *args],
        check=True,
        capture_output=True,
        text=True,
        encoding="utf-8",
    )
    return result.stdout.strip()


def fixture_config(version: str = "0.1.0", build_number: str | None = None) -> dict:
    info_plist = {"LSUIElement": True}
    if build_number is not None:
        info_plist["CFBundleVersion"] = build_number
    return {
        "name": "MiMac",
        "identifier": "dev.mimac.app",
        "version": version,
        "main": "./cmd/mimac",
        "macos": {
            "minimumSystemVersion": "14.2",
            "signingIdentity": "-",
            "infoPlist": info_plist,
        },
        "resources": ["Assets/Social/NOTICE.md"],
    }


def write_json(path: Path, value: dict) -> None:
    path.write_text(json.dumps(value, ensure_ascii=False, indent=2) + "\n", encoding="utf-8")


def make_repo(root: Path, config: dict | None = None) -> tuple[Path, Path, str]:
    root.mkdir(parents=True)
    git(root, "init", "-q")
    git(root, "config", "user.email", "verify-release@example.invalid")
    git(root, "config", "user.name", "MiMac release verifier test")
    git(root, "config", "commit.gpgsign", "false")

    (root / ".gitignore").write_text("resources/darwin-*/\n.mygo/\n", encoding="utf-8")
    config_path = root / "mygo.json"
    write_json(config_path, config or fixture_config())
    source_path = root / "cmd" / "mimac" / "main.go"
    source_path.parent.mkdir(parents=True)
    source_path.write_text("package main\n", encoding="utf-8")

    git(root, "add", ".gitignore", "mygo.json", "cmd/mimac/main.go")
    git(root, "commit", "-q", "-m", "fixture source")
    return root, config_path, git(root, "rev-parse", "HEAD")


def prepare_versions(config_path: Path, version: str = RELEASE_DATE, build_number: str = BUILD_NUMBER) -> None:
    config = json.loads(config_path.read_text(encoding="utf-8"))
    write_json(config_path, apply_versions(config, version, build_number))


def build_info(arch: str = "arm64", revision: str = REVISION, modified: str = "true") -> dict:
    return {
        "Path": "mimac.local/mimac/cmd/mimac",
        "Main": {"Path": "mimac.local/mimac"},
        "GoVersion": "go1.27.3",
        "Settings": [
            {"Key": "GOOS", "Value": "darwin"},
            {"Key": "GOARCH", "Value": arch},
            {"Key": "vcs", "Value": "git"},
            {"Key": "vcs.revision", "Value": revision},
            {"Key": "vcs.modified", "Value": modified},
        ],
    }


def set_build_setting(info: dict, key: str, value: str) -> None:
    for setting in info["Settings"]:
        if setting["Key"] == key:
            setting["Value"] = value
            return
    info["Settings"].append({"Key": key, "Value": value})


def make_bundle(root: Path, include_siri: bool, arch: str = "arm64", *,
                version: str = RELEASE_DATE, build_number: str = BUILD_NUMBER,
                release_identity: str | None = None, include_mlx: bool = False,
                include_mlx_runtime: bool = False) -> Path:
    bundle = root / "MiMac.app"
    contents = bundle / "Contents"
    resources = contents / "Resources"
    (contents / "MacOS").mkdir(parents=True)
    resources.mkdir(parents=True)
    info = {
        "CFBundleIdentifier": "dev.mimac.app",
        "CFBundleExecutable": "MiMac",
        "CFBundleShortVersionString": version,
        "CFBundleVersion": build_number,
    }
    if release_identity is not None:
        info["MiMacReleaseVersion"] = release_identity
    (contents / "Info.plist").write_bytes(plistlib.dumps(info))
    (contents / "MacOS" / "MiMac").write_bytes(b"fixture executable")
    for name in REQUIRED:
        (resources / name).write_bytes(("fixture " + name).encode())
    offline = resources / "OfflineASR"
    (offline / "lib").mkdir(parents=True)
    (offline / "licenses").mkdir()
    for name in OFFLINE_ASR_WORKERS:
        worker = offline / name
        worker.write_bytes(("fixture " + name).encode())
        worker.chmod(0o755)
    for name in OFFLINE_ASR_LIBRARIES:
        (offline / "lib" / name).write_bytes(("fixture " + name).encode())
    stage_notices(resources)
    stage_offline_notices(offline, arch)
    if include_mlx:
        runtime = resources / mlx_runtime.DIRECTORY
        python = runtime / "bin/python"
        python.parent.mkdir(parents=True)
        python.write_bytes(b"fixture MLX Python")
        python.chmod(0o755)
        for folder_name, files in (
            (mlx_runtime.DRAFT, {"config.json": b"fixture draft config", "model.safetensors": b"fixture draft model"}),
            (mlx_runtime.VAD, {"config.json": b"fixture VAD config", "model.safetensors": b"fixture VAD model"}),
        ):
            folder = resources / folder_name
            folder.mkdir()
            for name, data in files.items():
                (folder / name).write_bytes(data)
    if include_mlx_runtime:
        runtime = resources / mlx_runtime.DIRECTORY
        python = runtime / "bin/python"
        python.parent.mkdir(parents=True)
        python.write_bytes(b"fixture MLX runtime only")
        python.chmod(0o755)
        source_files = {
            "bin/python": hashlib.sha256(python.read_bytes()).hexdigest(),
            "model/config.json": hashlib.sha256(b"fixture excluded model config").hexdigest(),
            "model/model.safetensors": hashlib.sha256(b"fixture excluded model weights").hexdigest(),
        }
        source_payload_sha256 = hashlib.sha256(json.dumps(
            source_files, sort_keys=True, separators=(",", ":")
        ).encode()).hexdigest()
        manifest = {
            "schema_version": 1,
            "profile": mlx_runtime.RUNTIME_PREVIEW_PROFILE,
            "source_payload_sha256": source_payload_sha256,
            "source_files": source_files,
        }
        manifest_path = resources / mlx_runtime.RUNTIME_MANIFEST_DIRECTORY / mlx_runtime.RUNTIME_MANIFEST_NAME
        manifest_path.parent.mkdir()
        write_json(manifest_path, manifest)
    if include_siri:
        (resources / SIRI).write_bytes(b"fixture Siri bridge")
    installer = resources / "MiMacAudio.pkg"
    installer.write_bytes(b"fixture audio installer " + arch.encode())
    (resources / "MiMacAudio.pkg.sha256").write_text(
        hashlib.sha256(installer.read_bytes()).hexdigest() + "  MiMacAudio.pkg\n",
        encoding="ascii",
    )
    write_json(resources / "MiMacAudio.pkg.json", {"architecture": arch})
    return bundle


def verify_fixture(bundle: Path, arch: str, profile: str, host: dict | None = None, *,
                   native_compatible: bool = True, release_identity: str | None = None,
                   offline_mlx_profile: str | None = None) -> dict:
    def fake_check_output(command, text=None):
        if command[:3] == ["go", "version", "-m"]:
            return json.dumps(build_info(arch))
        if command[0] == "/usr/bin/nm":
            name = Path(command[-1]).name
            if name == SIRI:
                return "_mimac_siri_glass_abi_version\n_mimac_siri_glass_update_frame\n_mimac_siri_glass_update\n"
            symbols = [REQUIRED[name], *REQUIRED_EXPORTS.get(name, ())]
            return "".join("_" + symbol + "\n" for symbol in symbols)
        if command[0] == "/usr/bin/otool":
            return command[-1] + ":\n\t/usr/lib/libSystem.B.dylib (compatibility version 1.0.0, current version 1.0.0)\n"
        raise AssertionError("unexpected command: " + " ".join(command))

    def fake_run(command, **kwargs):
        if command[0] not in {"/usr/bin/lipo", "/usr/bin/codesign"}:
            raise AssertionError("unexpected command: " + " ".join(command))
        if command[0] == "/usr/bin/lipo":
            expected_native_arch = "x86_64" if arch == "amd64" else "arm64"
            if "-verify_arch" in command:
                assert command[-1] == expected_native_arch
        return subprocess.CompletedProcess(command, 0, stdout="", stderr="")

    def fake_verify_product_package(package, receipt, expected_arch):
        if not package.is_file():
            raise FileNotFoundError(package)
        metadata = json.loads(receipt.read_text(encoding="utf-8"))
        if metadata["architecture"] != expected_arch:
            raise ValueError("audio component architecture does not match the app")
        return {
            "sha256": hashlib.sha256(package.read_bytes()).hexdigest(),
            "architecture": expected_arch,
            "component_identifier": "dev.mimac.audio.compat",
            "component_version": "0.1.0",
            "component_binary_sha256": "a" * 64,
            "install_path": "/Library/Audio/Plug-Ins/HAL/MiMacAudio.driver",
            "install_domain": "localSystem",
            "requires_restart": True,
            "payload_signature_hash_abi_verified": True,
            "bundle_abi_test": {"status": "passed", "mode": "native"},
            "signed_for_distribution": False,
            "notarized": False,
        }

    def fake_inspect_library(library):
        if not native_compatible:
            raise ValueError("installed native display capabilities are unavailable")
        return {"abi_version": 1, "compatible": True,
                "library_sha256": hashlib.sha256(library.read_bytes()).hexdigest()}

    resources = bundle / "Contents" / "Resources"
    mlx_patches = []
    runtime = resources / mlx_runtime.DIRECTORY / "bin/python"
    if runtime.is_file():
        manifest_path = resources / mlx_runtime.RUNTIME_MANIFEST_DIRECTORY / mlx_runtime.RUNTIME_MANIFEST_NAME
        payload_sha256 = FIXTURE_MLX_PAYLOAD_SHA256
        if manifest_path.is_file():
            payload_sha256 = json.loads(manifest_path.read_text(encoding="utf-8"))["source_payload_sha256"]
        mlx_patches.extend([
            patch.object(mlx_runtime, "PAYLOAD_SHA256", payload_sha256),
            patch.object(mlx_runtime, "DRAFT_FILES", FIXTURE_DRAFT_FILES),
            patch.object(mlx_runtime, "VAD_FILES", FIXTURE_VAD_FILES),
        ])

    with ExitStack() as stack:
        for mlx_patch in mlx_patches:
            stack.enter_context(mlx_patch)
        with patch("verify_release.verify_source", return_value={"revision": REVISION, "embedded_source": False,
                                                                "release_identity": release_identity}), \
             patch("mlx_runtime.verify_license_bundle", return_value={
                 "manifest_sha256": mlx_runtime.LICENSE_MANIFEST_SHA256,
                 "files": 1,
                 "sha256": {"Resources/OfflineMLXLicenses/manifest.json": "f" * 64},
             }), \
             patch("verify_release.current_siri_abi_host", return_value=host), \
             patch("verify_release.inspect_library", side_effect=fake_inspect_library), \
             patch("verify_app_bundle.verify_product_package", side_effect=fake_verify_product_package), \
             patch("verify_release.subprocess.check_output", side_effect=fake_check_output), \
             patch("verify_release.subprocess.run", side_effect=fake_run):
            if release_identity is None:
                return verify_release(bundle, arch, ROOT, REVISION, RELEASE_DATE, BUILD_NUMBER, profile,
                                      offline_mlx_profile=offline_mlx_profile)
            version = bundle_version(release_identity)
            return verify_release(bundle, arch, ROOT, REVISION, version, version, profile,
                                  release_identity=release_identity, offline_mlx_profile=offline_mlx_profile)


class VerifyReleaseTests(unittest.TestCase):
    def test_runtime_only_source_plan_binds_the_full_pin_and_ignores_staged_weight_bytes(self):
        with tempfile.TemporaryDirectory() as directory:
            repo, config_path, revision = make_repo(Path(directory) / "repo")
            config = json.loads(config_path.read_text(encoding="utf-8"))
            config = apply_versions(config, RELEASE_DATE, BUILD_NUMBER)
            config["resources"].extend(mlx_runtime.runtime_preview_resource_paths())
            write_json(config_path, config)

            staged = repo / mlx_runtime.RUNTIME_STAGE_RELATIVE
            python = staged / mlx_runtime.DIRECTORY / "bin/python"
            python.parent.mkdir(parents=True)
            python.write_bytes(b"fixture runtime")
            python.chmod(0o755)
            source_files = {
                "bin/python": hashlib.sha256(python.read_bytes()).hexdigest(),
                "model/config.json": hashlib.sha256(b"omitted config").hexdigest(),
                "model/model.safetensors": hashlib.sha256(b"omitted weights").hexdigest(),
            }
            source_payload_sha256 = hashlib.sha256(json.dumps(
                source_files, sort_keys=True, separators=(",", ":")
            ).encode()).hexdigest()
            manifest_path = staged / mlx_runtime.RUNTIME_MANIFEST_DIRECTORY / mlx_runtime.RUNTIME_MANIFEST_NAME
            manifest_path.parent.mkdir()
            write_json(manifest_path, {
                "schema_version": 1,
                "profile": mlx_runtime.RUNTIME_PREVIEW_PROFILE,
                "source_payload_sha256": source_payload_sha256,
                "source_files": source_files,
            })

            licenses = {
                "manifest_sha256": mlx_runtime.LICENSE_MANIFEST_SHA256,
                "files": 1,
                "sha256": {"Resources/OfflineMLXLicenses/manifest.json": "f" * 64},
            }
            with patch.object(mlx_runtime, "PAYLOAD_SHA256", source_payload_sha256), \
                 patch("mlx_runtime.verify_license_bundle", return_value=licenses):
                source = verify_source(repo, revision, RELEASE_DATE, BUILD_NUMBER,
                                       offline_mlx_profile=mlx_runtime.RUNTIME_PREVIEW_PROFILE)
            self.assertEqual(source["offline_mlx_inputs"], {
                "profile": mlx_runtime.RUNTIME_PREVIEW_PROFILE,
                "runtime_files": 1,
                "weights_included": False,
                "source_payload_sha256": source_payload_sha256,
                "license_manifest_sha256": mlx_runtime.LICENSE_MANIFEST_SHA256,
            })

    def test_system_microphone_bridge_is_required_in_every_profile(self):
        with tempfile.TemporaryDirectory() as directory:
            bundle = make_bundle(Path(directory), False)
            (bundle / "Contents" / "Resources" / SYSMIC).unlink()
            with self.assertRaisesRegex(ValueError, "missing native libraries: " + SYSMIC):
                verify_fixture(bundle, "arm64", "core-only")

    def test_upgrade_checks_both_inline_requirements_on_either_output_stream(self):
        with tempfile.TemporaryDirectory() as directory:
            apps = [Path(directory).resolve() / name for name in ("old.app", "new app.app")]
            for app in apps:
                app.mkdir()
            rules = {str(app): f'identifier "{app.stem}" and anchor apple' for app in apps}
            for old, new in permutations(rules):
                for stream in ("stdout", "stderr"):
                    checks = []

                    def codesign(argv, **options):
                        self.assertTrue(options["check"])
                        output = subprocess.CompletedProcess(argv, 0, "", "")
                        if "--display" in argv:
                            setattr(output, stream, "designated => " + rules[argv[-1]])
                        if "-R" in argv:
                            checks.append((argv[-1], argv[argv.index("-R") + 1]))
                        return output

                    with self.subTest(old=old, stream=stream), patch("verify_release.subprocess.run", codesign):
                        verify_upgrade_identity(Path(old), Path(new))
                        self.assertEqual(len(checks), 4)
                        for app, other in ((old, new), (new, old)):
                            self.assertIn((app, "=" + rules[other]), checks)
                            self.assertTrue(any(path == app and rule.startswith("=anchor apple ")
                                                for path, rule in checks))

    def test_release_requires_both_signed_offline_workers_and_records_hashes(self):
        with tempfile.TemporaryDirectory() as directory:
            bundle = make_bundle(Path(directory), False)
            receipt = verify_fixture(bundle, "arm64", "core-only")
            self.assertIn("Resources/third-party-notices.json", receipt["sha256"])
            workers = receipt["offline_asr"]["workers"]
            self.assertEqual(set(workers), set(OFFLINE_ASR_WORKERS))
            for worker in workers:
                relative = "Resources/OfflineASR/" + worker
                digest = hashlib.sha256((bundle / "Contents" / relative).read_bytes()).hexdigest()
                self.assertEqual(receipt["sha256"][relative], digest)
            (bundle / "Contents/Resources/OfflineASR/speech").unlink()
            with self.assertRaisesRegex(ValueError, "offline ASR resource speech"):
                verify_fixture(bundle, "arm64", "core-only")

    def test_explicit_preview_records_fixed_mlx_profile_hashes_and_code_checks(self):
        with tempfile.TemporaryDirectory() as directory:
            bundle = make_bundle(Path(directory), False, include_mlx=True)
            receipt = verify_fixture(bundle, "arm64", "core-only",
                                     offline_mlx_profile=mlx_runtime.PREVIEW_PROFILE)
            self.assertEqual(receipt["offline_mlx"]["profile"], mlx_runtime.PREVIEW_PROFILE)
            self.assertEqual(receipt["offline_mlx"]["sha256"], FIXTURE_MLX_PAYLOAD_SHA256)
            self.assertEqual(receipt["offline_mlx"]["code"], {
                "architecture": "arm64",
                "architecture_check": "passed",
                "signature_check": "passed",
                "files": ["bin/python"],
            })
            self.assertEqual(receipt["offline_mlx"]["licenses"], {
                "manifest_sha256": mlx_runtime.LICENSE_MANIFEST_SHA256,
                "files": 1,
            })
            self.assertEqual(receipt["sha256"]["Resources/OfflineMLXLicenses/manifest.json"], "f" * 64)
            self.assertTrue(receipt["optional_components"]["offline_mlx"]["included"])
            self.assertEqual(receipt["sha256"]["Resources/OfflineDraft/config.json"], FIXTURE_DRAFT_FILES["config.json"])
            self.assertEqual(receipt["sha256"]["Resources/OfflineVAD/model.safetensors"], FIXTURE_VAD_FILES["model.safetensors"])

    def test_runtime_only_preview_binds_manifest_licenses_and_signed_code_without_weights(self):
        with tempfile.TemporaryDirectory() as directory:
            bundle = make_bundle(Path(directory), False, include_mlx_runtime=True)
            receipt = verify_fixture(bundle, "arm64", "core-only",
                                     offline_mlx_profile=mlx_runtime.RUNTIME_PREVIEW_PROFILE)
            manifest_path = f"Resources/{mlx_runtime.RUNTIME_MANIFEST_DIRECTORY}/{mlx_runtime.RUNTIME_MANIFEST_NAME}"
            self.assertEqual(receipt["offline_mlx"]["profile"], mlx_runtime.RUNTIME_PREVIEW_PROFILE)
            self.assertFalse(receipt["offline_mlx"]["weights_included"])
            self.assertEqual(receipt["offline_mlx"]["code"]["signature_check"], "passed")
            self.assertIn(manifest_path, receipt["sha256"])
            self.assertIn("Resources/OfflineMLXLicenses/manifest.json", receipt["sha256"])
            self.assertTrue(receipt["optional_components"]["offline_mlx"]["included"])
            resources = bundle / "Contents/Resources"
            self.assertFalse((resources / mlx_runtime.DIRECTORY / "model").exists())
            self.assertFalse((resources / mlx_runtime.DRAFT).exists())
            self.assertFalse((resources / mlx_runtime.VAD).exists())

    def test_runtime_only_preview_rejects_symlinked_runtime_and_wrong_arch(self):
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            wrong_arch = make_bundle(root / "wrong-arch", False, "amd64", include_mlx_runtime=True)
            with self.assertRaisesRegex(ValueError, "requires arm64"):
                verify_fixture(wrong_arch, "amd64", "core-only",
                               offline_mlx_profile=mlx_runtime.RUNTIME_PREVIEW_PROFILE)

            redirected = make_bundle(root / "redirected", False, include_mlx_runtime=True)
            runtime_python = redirected / "Contents/Resources/OfflineMLX/bin/python"
            runtime_python.unlink()
            runtime_python.symlink_to(Path(directory) / "outside-python")
            Path(directory, "outside-python").write_bytes(b"fixture MLX runtime only")
            with self.assertRaisesRegex(ValueError, "symlink|redirect"):
                verify_fixture(redirected, "arm64", "core-only",
                               offline_mlx_profile=mlx_runtime.RUNTIME_PREVIEW_PROFILE)

    def test_mlx_payload_requires_explicit_profile_and_rejects_wrong_arch_or_hash(self):
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            bundle = make_bundle(root / "unselected", False, include_mlx=True)
            with self.assertRaisesRegex(ValueError, "outside the arm64 Dev lane"):
                verify_fixture(bundle, "arm64", "core-only")

            wrong_arch = make_bundle(root / "wrong-arch", False, "amd64", include_mlx=True)
            with self.assertRaisesRegex(ValueError, "requires arm64"):
                verify_fixture(wrong_arch, "amd64", "core-only",
                               offline_mlx_profile=mlx_runtime.PREVIEW_PROFILE)

            corrupt = make_bundle(root / "corrupt", False, include_mlx=True)
            (corrupt / "Contents/Resources/OfflineVAD/model.safetensors").write_bytes(b"changed model")
            with self.assertRaisesRegex(ValueError, "checksum mismatch"):
                verify_fixture(corrupt, "arm64", "core-only",
                               offline_mlx_profile=mlx_runtime.PREVIEW_PROFILE)

    def test_new_identity_produces_equal_bundle_versions_and_manifest_fields(self):
        identity = "v0.2026.11.01.08.17.preview_04"
        numeric = bundle_version(identity)
        with tempfile.TemporaryDirectory() as directory:
            bundle = make_bundle(Path(directory), False, version=numeric, build_number=numeric,
                                 release_identity=identity)
            receipt = verify_fixture(bundle, "arm64", "core-only", release_identity=identity)
            self.assertEqual(receipt["version"], numeric)
            self.assertEqual(receipt["build_number"], numeric)
            self.assertEqual(receipt["release_identity"], identity)

        verify_versions({"CFBundleShortVersionString": numeric, "CFBundleVersion": numeric},
                        numeric, numeric, identity)
        with self.assertRaisesRegex(ValueError, "CFBundleVersion"):
            verify_versions({"CFBundleShortVersionString": numeric, "CFBundleVersion": "42"},
                            numeric, numeric, identity)

    def test_old_date_release_config_and_record_remain_accepted(self):
        legacy_identity = "v2026.11.01.preview_04"
        with tempfile.TemporaryDirectory() as directory:
            repo, config_path, revision = make_repo(Path(directory) / "repo")
            config = json.loads(config_path.read_text(encoding="utf-8"))
            prepared = apply_versions(config, RELEASE_DATE, BUILD_NUMBER, revision, legacy_identity)
            write_json(config_path, prepared)
            source = verify_source(repo, revision, RELEASE_DATE, BUILD_NUMBER)
            self.assertEqual(source["release_identity"], legacy_identity)
            verify_versions({"CFBundleShortVersionString": RELEASE_DATE,
                             "CFBundleVersion": BUILD_NUMBER}, RELEASE_DATE, BUILD_NUMBER)

    def test_source_allows_only_the_explicit_offline_mlx_resource_list(self):
        with tempfile.TemporaryDirectory() as directory:
            repo, config_path, revision = make_repo(Path(directory) / "repo")
            prepare_versions(config_path)
            config = json.loads(config_path.read_text(encoding="utf-8"))
            config["resources"].extend(mlx_runtime.preview_resource_paths())
            write_json(config_path, config)
            with patch("mlx_runtime.verify_preview_payload", return_value={"Resources/OfflineMLX/bin/python": "0" * 64}), \
                 patch("mlx_runtime.verify_license_bundle", return_value={
                     "manifest_sha256": mlx_runtime.LICENSE_MANIFEST_SHA256,
                     "files": 1,
                     "sha256": {"Resources/OfflineMLXLicenses/manifest.json": "f" * 64},
                 }):
                source = verify_source(repo, revision, RELEASE_DATE, BUILD_NUMBER,
                                       offline_mlx_profile=mlx_runtime.PREVIEW_PROFILE)
            self.assertEqual(source["allowed_modified_paths"], ["mygo.json"])

            config["resources"].append(".mygo/offline-mlx-payload/OfflineMLXLarge")
            write_json(config_path, config)
            with patch("mlx_runtime.verify_preview_payload", return_value={"Resources/OfflineMLX/bin/python": "0" * 64}), \
                 patch("mlx_runtime.verify_license_bundle", return_value={
                     "manifest_sha256": mlx_runtime.LICENSE_MANIFEST_SHA256,
                     "files": 1,
                     "sha256": {"Resources/OfflineMLXLicenses/manifest.json": "f" * 64},
                 }):
                with self.assertRaisesRegex(ValueError, "version-only update"):
                    verify_source(repo, revision, RELEASE_DATE, BUILD_NUMBER,
                                  offline_mlx_profile=mlx_runtime.PREVIEW_PROFILE)

    def test_core_source_cannot_smuggle_mlx_resource_paths(self):
        with tempfile.TemporaryDirectory() as directory:
            repo, config_path, revision = make_repo(Path(directory) / "repo")
            prepare_versions(config_path)
            config = json.loads(config_path.read_text(encoding="utf-8"))
            config["resources"].append(".mygo/offline-mlx-payload/OfflineMLX")
            write_json(config_path, config)
            with self.assertRaisesRegex(ValueError, "version-only update"):
                verify_source(repo, revision, RELEASE_DATE, BUILD_NUMBER)

    def test_manifest_records_explicit_profiles_and_component_hashes(self):
        cases = (
            ("core-only", "arm64", False, None),
            ("core-only", "amd64", False, None),
            ("siri-glass", "arm64", True, SUPPORTED_HOST),
        )
        for profile, arch, included, host in cases:
            with self.subTest(profile=profile, arch=arch), tempfile.TemporaryDirectory() as directory:
                bundle = make_bundle(Path(directory), included, arch)
                result = verify_fixture(bundle, arch, profile, host)
                siri_contract = result["component_contract"]["siri_glass"]
                siri_hash = hashlib.sha256((bundle / "Contents" / "Resources" / SIRI).read_bytes()).hexdigest() if included else None

                self.assertEqual(result["schema_version"], 4)
                sysmic_hash = hashlib.sha256((bundle / "Contents" / "Resources" / SYSMIC).read_bytes()).hexdigest()
                self.assertEqual(result["system_microphone"], {
                    "library": SYSMIC,
                    "included": True,
                    "sha256": sysmic_hash,
                })
                self.assertEqual(result["sha256"]["Resources/" + SYSMIC], sysmic_hash)
                self.assertEqual(result["component_contract"]["profile"], profile)
                self.assertEqual(siri_contract["selection"], "required" if included else "excluded")
                self.assertIs(siri_contract["included"], included)
                self.assertEqual(siri_contract["sha256"], siri_hash)
                self.assertEqual(result["sha256"].get("Resources/" + SIRI), siri_hash)
                self.assertIs(result["optional_components"]["siri_glass"]["included"], included)
                self.assertEqual(result["identifier"], "dev.mimac.app")
                self.assertEqual(result["executable"], "MiMac")
                self.assertEqual(result["audio_installer"]["architecture"], arch)
                self.assertEqual(result["audio_installer"]["install_domain"], "localSystem")
                self.assertIs(result["audio_installer"]["requires_restart"], True)
                self.assertEqual(result["sha256"]["Info.plist"], hashlib.sha256((bundle / "Contents" / "Info.plist").read_bytes()).hexdigest())
                gate = siri_contract["private_abi_host_gate"]
                self.assertEqual(gate["required"], SIRI_ABI_HOST_GATE)
                self.assertEqual(gate["status"], "satisfied" if included else "not-required")
                self.assertEqual(gate["observed"], host)

    def test_profiles_reject_component_and_host_mismatches(self):
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            siri_bundle = make_bundle(root / "with-siri", True)
            with self.assertRaisesRegex(ValueError, "Siri glass to be forbidden"):
                verify_fixture(siri_bundle, "arm64", "core-only")

            missing_siri_bundle = make_bundle(root / "without-siri", False)
            with self.assertRaisesRegex(ValueError, "missing native libraries: libSiriGlassBridge.dylib"):
                verify_fixture(missing_siri_bundle, "arm64", "siri-glass", SUPPORTED_HOST)

            with self.assertRaisesRegex(ValueError, "only for arm64"):
                verify_fixture(siri_bundle, "amd64", "siri-glass", SUPPORTED_HOST)

            unsupported_host = {**SUPPORTED_HOST, "product_version": "25.9"}
            with self.assertRaisesRegex(ValueError, "requires host"):
                verify_fixture(siri_bundle, "arm64", "siri-glass", unsupported_host)

    def test_newer_host_still_requires_actual_native_capabilities(self):
        with tempfile.TemporaryDirectory() as directory:
            bundle = make_bundle(Path(directory), True)
            host = {**SUPPORTED_HOST, "product_version": "30.1", "build_version": "new-fixture-build"}
            result = verify_fixture(bundle, "arm64", "siri-glass", host)
            self.assertTrue(result["component_contract"]["siri_glass"]["private_abi_check"]["compatible"])
            with self.assertRaisesRegex(ValueError, "capabilities are unavailable"):
                verify_fixture(bundle, "arm64", "siri-glass", host, native_compatible=False)

    def test_release_requires_installer_for_target_architecture(self):
        with tempfile.TemporaryDirectory() as directory:
            bundle = make_bundle(Path(directory), False, "arm64")
            with self.assertRaisesRegex(ValueError, "does not match the app"):
                verify_fixture(bundle, "amd64", "core-only")

            (bundle / "Contents" / "Resources" / "MiMacAudio.pkg").unlink()
            with self.assertRaisesRegex(ValueError, "missing required MiMac audio installer"):
                verify_fixture(bundle, "arm64", "core-only")

    def test_planned_version_edit_is_the_only_allowed_source_change(self):
        with tempfile.TemporaryDirectory() as directory:
            repo, config_path, revision = make_repo(Path(directory) / "repo")
            prepare_versions(config_path)
            generated = repo / "resources" / "darwin-arm64" / "libMiMacSettings.dylib"
            generated.parent.mkdir(parents=True)
            generated.write_bytes(b"ignored generated library")

            result = verify_source(repo, revision, RELEASE_DATE, BUILD_NUMBER)

            self.assertEqual(result["revision"], revision)
            self.assertEqual(
                result["prepared_config_sha256"],
                hashlib.sha256(config_path.read_bytes()).hexdigest(),
            )
            self.assertEqual(set(result["allowed_modified_paths"]), {"mygo.json"})

    def test_clean_source_with_matching_planned_versions_is_accepted(self):
        with tempfile.TemporaryDirectory() as directory:
            repo, config_path, revision = make_repo(
                Path(directory) / "repo",
                fixture_config(version=RELEASE_DATE, build_number=BUILD_NUMBER),
            )

            result = verify_source(repo, revision, RELEASE_DATE, BUILD_NUMBER)

            self.assertEqual(result["revision"], revision)
            self.assertEqual(
                result["prepared_config_sha256"],
                hashlib.sha256(config_path.read_bytes()).hexdigest(),
            )

    def test_source_only_accepts_matching_embedded_identity(self):
        with tempfile.TemporaryDirectory() as directory:
            repo, config_path, revision = make_repo(Path(directory) / "repo")
            config = json.loads(config_path.read_text(encoding="utf-8"))
            prepared = apply_versions(config, RELEASE_DATE, BUILD_NUMBER, revision)
            write_json(config_path, prepared)
            source = verify_source(repo, revision, RELEASE_DATE, BUILD_NUMBER)
            self.assertTrue(source["embedded_source"])
            self.assertEqual(source["product_version"], "0.1.0")
            prepared["macos"]["infoPlist"]["MiMacBuildDirty"] = True
            write_json(config_path, prepared)
            with self.assertRaisesRegex(ValueError, "differs from the planned"):
                verify_source(repo, revision, RELEASE_DATE, BUILD_NUMBER)

    def test_source_rejects_extra_config_change(self):
        with tempfile.TemporaryDirectory() as directory:
            repo, config_path, revision = make_repo(Path(directory) / "repo")
            prepare_versions(config_path)
            config = json.loads(config_path.read_text(encoding="utf-8"))
            config["name"] = "Unexpected name"
            write_json(config_path, config)

            with self.assertRaises(ValueError):
                verify_source(repo, revision, RELEASE_DATE, BUILD_NUMBER)

    def test_source_rejects_tracked_source_drift(self):
        with tempfile.TemporaryDirectory() as directory:
            repo, config_path, revision = make_repo(Path(directory) / "repo")
            prepare_versions(config_path)
            source_path = repo / "cmd" / "mimac" / "main.go"
            source_path.write_text("package main\n// unexpected edit\n", encoding="utf-8")

            with self.assertRaises(ValueError):
                verify_source(repo, revision, RELEASE_DATE, BUILD_NUMBER)

    def test_source_rejects_untracked_files(self):
        with tempfile.TemporaryDirectory() as directory:
            repo, config_path, revision = make_repo(Path(directory) / "repo")
            prepare_versions(config_path)
            (repo / "unexpected.txt").write_text("untracked input\n", encoding="utf-8")

            with self.assertRaises(ValueError):
                verify_source(repo, revision, RELEASE_DATE, BUILD_NUMBER)

    def test_source_rejects_revision_mismatch(self):
        with tempfile.TemporaryDirectory() as directory:
            repo, config_path, revision = make_repo(Path(directory) / "repo")
            prepare_versions(config_path)
            wrong_revision = "f" * 40
            self.assertNotEqual(revision, wrong_revision)

            with self.assertRaises(ValueError):
                verify_source(repo, wrong_revision, RELEASE_DATE, BUILD_NUMBER)

    def test_plist_versions_must_match_release_plan(self):
        valid = {
            "CFBundleShortVersionString": RELEASE_DATE,
            "CFBundleVersion": BUILD_NUMBER,
        }
        verify_versions(valid, RELEASE_DATE, BUILD_NUMBER)

        invalid_infos = (
            {**valid, "CFBundleShortVersionString": "0.1.0"},
            {**valid, "CFBundleVersion": "41"},
            {"CFBundleShortVersionString": RELEASE_DATE},
            {"CFBundleVersion": BUILD_NUMBER},
        )
        for info in invalid_infos:
            with self.subTest(info=info), self.assertRaises(ValueError):
                verify_versions(info, RELEASE_DATE, BUILD_NUMBER)

    def test_build_info_matches_source_target_and_records_dirty_state(self):
        for arch, modified in (("arm64", "true"), ("amd64", "false")):
            with self.subTest(arch=arch, modified=modified):
                result = verify_build_info(build_info(arch=arch, modified=modified), arch, REVISION)
                self.assertEqual(result["go_version"], "go1.27.3")
                self.assertEqual(result["revision"], REVISION)
                self.assertIs(result["modified"], modified == "true")

    def test_build_info_rejects_wrong_identity_or_missing_vcs_evidence(self):
        invalid_cases = (
            ("Path", "mimac.local/other/cmd/mimac"),
            ("Main.Path", "mimac.local/other"),
            ("GOOS", "linux"),
            ("GOARCH", "amd64"),
            ("vcs", "hg"),
            ("vcs.revision", "f" * 40),
            ("vcs.modified", "maybe"),
        )
        for key, value in invalid_cases:
            with self.subTest(key=key, value=value):
                info = copy.deepcopy(build_info())
                if key == "Path":
                    info["Path"] = value
                elif key == "Main.Path":
                    info["Main"]["Path"] = value
                else:
                    set_build_setting(info, key, value)
                with self.assertRaises(ValueError):
                    verify_build_info(info, "arm64", REVISION)

    def test_release_identity_is_order_independent_and_requires_one_of_each_setting(self):
        for arch in ("arm64", "amd64"):
            for modified in ("true", "false"):
                info = build_info(arch=arch, modified=modified)
                expected = {"go_version": info["GoVersion"], "revision": REVISION, "modified": modified == "true"}
                for order in permutations(info["Settings"]):
                    settings = list(order)
                    self.assertEqual(verify_build_info({**info, "Settings": settings}, arch, REVISION), expected)
                    # Permutations place every required key in the first slot.
                    for invalid in (settings[1:], settings + settings[:1]):
                        with self.assertRaises(ValueError, msg=(arch, modified, invalid)):
                            verify_build_info({**info, "Settings": invalid}, arch, REVISION)


if __name__ == "__main__":
    unittest.main()
