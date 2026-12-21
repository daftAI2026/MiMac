import hashlib
import plistlib
from pathlib import Path
import tempfile
import unittest
from unittest.mock import patch

import verify_app_bundle as bundle_check
from test_license_bundle import stage_notices


class FrameExportContract(unittest.TestCase):
    def verify_fixture(self, with_frame, development=False, bundle_id="dev.mimac.app", with_input=True,
                       missing_export=None, overrides=None, arch="arm64"):
        with tempfile.TemporaryDirectory() as directory:
            app = Path(directory) / "MiMac.app"
            contents = app / "Contents"
            resources = contents / "Resources"
            resources.mkdir(parents=True)
            stage_notices(resources)
            (contents / "MacOS").mkdir()
            name = "MiMac Dev" if bundle_id.endswith(".dev") else "MiMac"
            info = {"CFBundleIdentifier": bundle_id, "CFBundleName": name,
                    "CFBundleDisplayName": name, "CFBundleExecutable": name}
            info.update(overrides or {})
            (contents / "MacOS" / info["CFBundleExecutable"]).write_bytes(b"fixture")
            with (contents / "Info.plist").open("wb") as file:
                plistlib.dump(info, file)
            for name in [*bundle_check.REQUIRED, bundle_check.SIRI]:
                (resources / name).write_bytes(b"fixture")

            def exports(arguments, **_):
                name = Path(arguments[-1]).name
                symbol = bundle_check.REQUIRED.get(name, "mimac_siri_glass_abi_version")
                result = "00000000 T _" + symbol + "\n"
                for extra_symbol in bundle_check.REQUIRED_EXPORTS.get(name, ()):
                    if extra_symbol != missing_export:
                        result += "00000004 T _" + extra_symbol + "\n"
                if name == bundle_check.SIRI and with_frame:
                    result += "00000004 T _mimac_siri_glass_update_frame\n"
                if name == bundle_check.SIRI and with_input:
                    result += "00000008 T _mimac_siri_glass_update\n"
                return result

            inspected = []

            def command(arguments, **_):
                if arguments[0] == "/usr/bin/lipo":
                    self.assertTrue(Path(arguments[1]).is_file())
                    inspected.append(str(Path(arguments[1]).relative_to(contents)))
                    native = {"arm64": "arm64", "amd64": "x86_64"}[arch]
                    self.assertEqual(arguments[2:], ["-verify_arch", native])

            with patch.object(bundle_check.subprocess, "run", side_effect=command), patch.object(bundle_check.subprocess, "check_output", side_effect=exports):
                result = bundle_check.verify(app, arch, require_siri=True, development=development)
            self.assertCountEqual(inspected, [p for p in result["sha256"] if p.endswith(".dylib") or p.startswith("MacOS/")])
            return result

    def test_identity_must_match_requested_lane(self):
        for arch in ("arm64", "amd64"):
            for dev in (False, True):
                bundle_id = "dev.mimac.app.dev" if dev else "dev.mimac.app"
                with self.subTest(arch=arch, development=dev):
                    self.verify_fixture(True, development=dev, bundle_id=bundle_id, arch=arch)
        with self.assertRaisesRegex(ValueError, "expected MiMac bundle identifier"):
            self.verify_fixture(True, development=False, bundle_id="dev.mimac.app.dev")
        with self.assertRaisesRegex(ValueError, "expected MiMac bundle identifier"):
            self.verify_fixture(True, development=True)

    def test_old_library_is_rejected_before_launch(self):
        with self.assertRaisesRegex(ValueError, "missing typed frame export"):
            self.verify_fixture(False)

    def test_dev_cannot_use_daily_display_or_executable_name(self):
        for key in ("CFBundleDisplayName", "CFBundleExecutable"):
            with self.subTest(key=key), self.assertRaisesRegex(ValueError, key):
                self.verify_fixture(True, development=True, bundle_id="dev.mimac.app.dev",
                                    overrides={key: "MiMac"})

    def test_matching_library_is_accepted(self):
        self.assertIsNotNone(self.verify_fixture(True))

    def test_missing_input_update_is_rejected(self):
        with self.assertRaisesRegex(ValueError, "missing input update export"):
            self.verify_fixture(True, with_input=False)

    def test_missing_voice_dot_model_export_is_rejected(self):
        with self.assertRaisesRegex(ValueError, "missing export mi_dot_model_cancel"):
            self.verify_fixture(True, missing_export="mi_dot_model_cancel")


class AudioInstallerChecksumContract(unittest.TestCase):
    def test_reads_standard_sha256sum_sidecar(self):
        with tempfile.TemporaryDirectory() as directory:
            resources = Path(directory)
            package = resources / "MiMacAudio.pkg"
            package.write_bytes(b"product package bytes")
            digest = hashlib.sha256(package.read_bytes()).hexdigest()
            (resources / "MiMacAudio.pkg.sha256").write_text(f"{digest}  MiMacAudio.pkg\n", encoding="ascii")

            result = bundle_check.verify_audio_installer(resources, "arm64")

            self.assertEqual(result, {"sha256": digest})

    def test_required_installer_checks_packager_receipt_for_app_arch(self):
        with tempfile.TemporaryDirectory() as directory:
            resources = Path(directory)
            package = resources / "MiMacAudio.pkg"
            package.write_bytes(b"product package bytes")
            digest = hashlib.sha256(package.read_bytes()).hexdigest()
            (resources / "MiMacAudio.pkg.sha256").write_text(f"{digest}  MiMacAudio.pkg\n", encoding="ascii")
            receipt = resources / "MiMacAudio.pkg.json"
            receipt.write_text("{}\n", encoding="utf-8")
            checked = {"architecture": "amd64", "component_version": "0.1.0"}
            with patch.object(bundle_check, "verify_product_package", return_value=checked) as verify:
                result = bundle_check.verify_audio_installer(resources, "amd64", required=True)

            verify.assert_called_once_with(package, receipt, "amd64")
            self.assertEqual(result, {**checked, "sha256": digest})

    def test_required_installer_and_sidecar_are_mandatory(self):
        with tempfile.TemporaryDirectory() as directory:
            resources = Path(directory)
            with self.assertRaisesRegex(ValueError, "missing required"):
                bundle_check.verify_audio_installer(resources, "arm64", required=True)

            package = resources / "MiMacAudio.pkg"
            package.write_bytes(b"product package bytes")
            (resources / "MiMacAudio.pkg.sha256").write_text("wrong  MiMacAudio.pkg\n", encoding="ascii")
            with self.assertRaisesRegex(ValueError, "checksum mismatch"):
                bundle_check.verify_audio_installer(resources, "arm64", required=True)


if __name__ == "__main__":
    unittest.main()
