import copy
import json
from pathlib import Path
import unittest
import tempfile
from unittest.mock import patch

import build_dev
from dev_bundle_path import development_bundle_path, development_output_root


class DevelopmentBuildIsolation(unittest.TestCase):
    def test_runtime_only_mlx_is_an_explicit_dev_option(self):
        self.assertFalse(build_dev.parse_arguments(["build"])[1].mlx_runtime)
        self.assertTrue(build_dev.parse_arguments(["--mlx-runtime", "build"])[1].mlx_runtime)
        self.assertTrue(build_dev.parse_arguments(["build", "--mlx-runtime"])[1].mlx_runtime)
        self.assertEqual(build_dev.parse_arguments(["run", "--", "--mlx-runtime"])[1].app_args,
                         ["--mlx-runtime"])
        with self.assertRaises(SystemExit):
            build_dev.parse_arguments(["build", "--mlx-runtime", "--mlx-runtime"])

    def test_dev_selects_export_only_when_layer_compiler_is_unavailable(self):
        root = Path(__file__).resolve().parent.parent
        original = json.loads((root / "mygo.json").read_text())
        saved = copy.deepcopy(original)
        env = {"DEVELOPER_DIR": "/selected"}
        for available in (True, False):
            dev = build_dev.development_config(original, root)
            with self.subTest(available=available), patch("build_dev.subprocess.run") as probe:
                probe.return_value.returncode = 0 if available else 72
                build_dev.select_dev_icon(dev, env)
                self.assertEqual(probe.call_args.args[0], ["/usr/bin/xcrun", "--find", "actool"])
                self.assertEqual(probe.call_args.kwargs["env"], env)
                self.assertEqual(dev["icon"], str(root / original["icon"]))
                if available:
                    self.assertEqual(dev["macos"]["icon"], str(root / original["macos"]["icon"]))
                else:
                    self.assertNotIn("icon", dev["macos"])
        self.assertEqual(original, saved)

    def test_precompiled_dev_icons_bypass_tool_lookup(self):
        with patch("build_dev.subprocess.run") as probe:
            for options in ({}, {"icon": "Assets.car"}, {"icon": "AppIcon.icns"}):
                config = {"macos": options.copy()}
                build_dev.select_dev_icon(config, {})
                self.assertEqual(config["macos"], options)
            probe.assert_not_called()

    def test_dev_cannot_skip_a_missing_icon_source_or_export(self):
        root = Path(__file__).resolve().parent.parent
        original = json.loads((root / "mygo.json").read_text())
        with patch("build_dev.subprocess.run") as probe:
            probe.return_value.returncode = 72
            for layer in (True, False):
                dev = build_dev.development_config(original, root)
                if layer:
                    dev["macos"]["icon"] = str(root / "missing.icon")
                else:
                    dev["icon"] = str(root / "missing.png")
                with self.subTest(layer=layer), self.assertRaisesRegex(ValueError, "icon"):
                    build_dev.select_dev_icon(dev, {})

    def test_native_bridge_build_uses_the_same_pure_go_environment(self):
        environment = build_dev.development_environment(
            "/toolchain/go/bin/go",
            {"PATH": "/usr/bin", "CGO_ENABLED": "1", "GOWORK": "/other/go.work"},
        )
        self.assertEqual(environment["PATH"], "/toolchain/go/bin:/usr/bin")
        self.assertEqual(environment["CGO_ENABLED"], "0")
        self.assertEqual(environment["GOWORK"], "/other/go.work")

    def test_derived_configuration_preserves_production_and_points_at_same_source(self):
        root = Path(__file__).resolve().parent.parent
        original = json.loads((root / "mygo.json").read_text())
        saved = copy.deepcopy(original)
        with patch.dict(build_dev.os.environ, {"MIMAC_RELEASE_TRAIN": "2026.11.20.08.17"}):
            dev = build_dev.development_config(original, root)
        self.assertEqual(original, saved)
        self.assertEqual(dev["identifier"], "dev.mimac.app.dev")
        self.assertEqual(dev["name"], "MiMac Dev")
        self.assertEqual(dev["out"], str(development_output_root(root)))
        self.assertEqual(Path(dev["main"]).resolve(), (root / original["main"]).resolve())
        self.assertTrue(all(Path(item).is_file() for item in dev["resources"]))
        self.assertEqual(dev["version"], "0.2026.11.20.08.17.00")
        self.assertEqual(dev["macos"]["infoPlist"], {
            **original["macos"]["infoPlist"],
            "CFBundleVersion": "0.2026.11.20.08.17.00",
            "MiMacReleaseVersion": "v0.2026.11.20.08.17.dev_00",
        })

    def test_protected_desktop_source_uses_stable_cache_output_and_bundle_tail(self):
        with tempfile.TemporaryDirectory() as directory:
            home = Path(directory).resolve()
            root = home / "Desktop" / "web" / "mimac"
            root.mkdir(parents=True)
            source_root = Path(__file__).resolve().parent.parent
            original = json.loads((source_root / "mygo.json").read_text())
            with patch.object(build_dev.Path, "home", return_value=home):
                first = development_output_root(root)
                second = development_output_root(root / ".")
                bundle = development_bundle_path(root, "arm64")
                config = build_dev.development_config(original, root)
            self.assertEqual(first, second)
            self.assertEqual(config["out"], str(first))
            self.assertEqual(bundle, first / "darwin-arm64" / "MiMac Dev.app")
            self.assertTrue(bundle.is_relative_to(home / "Library/Caches/MiMac/dev-builds"))

    def test_documents_and_downloads_sources_also_use_user_cache(self):
        with tempfile.TemporaryDirectory() as directory:
            home = Path(directory).resolve()
            with patch.object(build_dev.Path, "home", return_value=home):
                for folder in ("Documents", "Downloads"):
                    with self.subTest(folder=folder):
                        root = home / folder / "source"
                        root.mkdir(parents=True)
                        output = development_output_root(root)
                        self.assertTrue(output.is_relative_to(home / "Library/Caches/MiMac/dev-builds"))
                        self.assertEqual(output.parts[-2:], (".mygo", "dev"))

    def test_unprotected_source_keeps_checkout_local_output(self):
        with tempfile.TemporaryDirectory() as directory:
            home = Path(directory).resolve()
            root = home / "Work" / "source"
            root.mkdir(parents=True)
            with patch.object(build_dev.Path, "home", return_value=home):
                self.assertEqual(development_output_root(root), root / ".mygo/dev")

    def test_daily_running_refuses_device_handoff(self):
        for count in ("1", "2"):
            with self.subTest(count=count), patch.object(build_dev.subprocess, "check_output", return_value=count):
                with self.assertRaisesRegex(RuntimeError, "Quit daily MiMac"):
                    build_dev.require_device_handoff()
        with tempfile.TemporaryDirectory() as directory, patch.object(build_dev.Path, "home", return_value=Path(directory)), patch.object(build_dev.subprocess, "check_output", return_value="0"):
            build_dev.require_device_handoff()

    def test_unreleased_daily_mapping_refuses_device_handoff(self):
        with tempfile.TemporaryDirectory() as directory, patch.object(build_dev.Path, "home", return_value=Path(directory)), patch.object(build_dev.subprocess, "check_output", return_value="0"):
            recovery = Path(directory) / "Library/Application Support/MiMac/voice-mapping-recovery.plist"
            recovery.parent.mkdir(parents=True)
            recovery.write_bytes(b"retained device mapping")
            with self.assertRaisesRegex(RuntimeError, "Restore daily MiMac"):
                build_dev.require_device_handoff()
            self.assertEqual(recovery.read_bytes(), b"retained device mapping")

    def test_go_boolean_spellings_use_the_same_handoff_gate(self):
        for value in ('--device-access', '-device-access', '--device-access=true', '-device-access=1', '--device-access=True'):
            self.assertTrue(build_dev.device_access_requested([value]))
        self.assertFalse(build_dev.device_access_requested(['--device-access=false']))
        self.assertFalse(build_dev.device_access_requested(['--device-access', '--device-access=false']))

    def test_stop_scope_uses_full_executable_path(self):
        daily = "/Applications/MiMac.app/Contents/MacOS/MiMac"
        dev = Path("/tmp/app/.mygo/dev/darwin-arm64/MiMac Dev.app/Contents/MacOS/MiMac Dev")
        other = "/tmp/other/MiMac Dev.app/Contents/MacOS/MiMac Dev"
        rows = f"100 {daily}\n101 {dev}\n102 {other}\n"
        with patch.object(build_dev.subprocess, "check_output", return_value=rows):
            self.assertEqual(build_dev.owned_pids(dev), [101])

    def test_primary_repository_root_comes_from_git_common_directory(self):
        with tempfile.TemporaryDirectory() as directory:
            base = Path(directory).resolve()
            root = base / "web" / "mimac"
            (root / "mygo.json").parent.mkdir(parents=True)
            (root / "mygo.json").write_text(json.dumps({"identifier": "dev.mimac.app", "name": "MiMac"}) + "\n")
            common_dir = root / ".git"
            common_dir.mkdir()
            checkout = base / "web" / "mimac-research" / "permission-entry" / "worktree"
            checkout.mkdir(parents=True)
            with patch.object(build_dev.subprocess, "check_output", return_value=str(common_dir) + "\n") as query:
                self.assertEqual(build_dev.primary_repository_root(checkout), root)

        self.assertEqual(query.call_args.args[0], ["git", "rev-parse", "--path-format=absolute", "--git-common-dir"])
        self.assertEqual(query.call_args.kwargs["cwd"], checkout)

    def test_launch_registration_and_device_handoff_precede_launch_services(self):
        events = []
        bundle = Path("/fixed/project/.mygo/dev/darwin-arm64/MiMac Dev.app")
        root = Path("/fixed/project")
        primary_root = Path("/primary/mimac")

        def record_registration(*args):
            events.append(("registration", args))

        def record_handoff():
            events.append(("device_handoff",))

        def record_open(command, **kwargs):
            events.append(("open", command, kwargs))

        with patch.object(build_dev, "primary_repository_root", return_value=primary_root), \
                patch.object(build_dev, "ensure_current_dev_registration", side_effect=record_registration), \
                patch.object(build_dev, "require_device_handoff", side_effect=record_handoff), \
                patch.object(build_dev.subprocess, "run", side_effect=record_open):
            build_dev.launch_development(
                bundle, root, "arm64", ["-n"], ["--device-access"], device_access=True
            )

        self.assertEqual([event[0] for event in events], ["registration", "device_handoff", "open"])
        self.assertEqual(events[0][1], (bundle, root, "arm64", primary_root))
        self.assertEqual(events[2][1], ["/usr/bin/open", "-n", str(bundle), "--args", "--device-access"])
        self.assertEqual(events[2][2], {"check": True})

    def test_verify_launch_keeps_background_wait_and_smoke_arguments(self):
        bundle = Path("/fixed/project/.mygo/dev/darwin-arm64/MiMac Dev.app")
        root = Path("/fixed/project")
        primary_root = Path("/primary/mimac")
        events = []

        with patch.object(build_dev, "primary_repository_root", return_value=primary_root), \
                patch.object(build_dev, "ensure_current_dev_registration") as select_registration, \
                patch.object(build_dev.subprocess, "run", side_effect=lambda command, **kwargs: events.append((command, kwargs))):
            build_dev.launch_development(
                bundle,
                root,
                "arm64",
                ["-g", "-n", "-W"],
                ["--show-settings=false", "--smoke-duration", "1s", "--host-report", "/tmp/host.json"],
                timeout=15,
            )

        select_registration.assert_called_once_with(bundle, root, "arm64", primary_root)
        self.assertEqual(events, [(
            ["/usr/bin/open", "-g", "-n", "-W", str(bundle), "--args",
             "--show-settings=false", "--smoke-duration", "1s", "--host-report", "/tmp/host.json"],
            {"check": True, "timeout": 15},
        )])


if __name__ == "__main__":
    unittest.main()
