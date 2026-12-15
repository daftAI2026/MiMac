#!/usr/bin/env python3
# [INPUT] Temporary worktrees, CMake caches, and staged runtime fixtures.
# [OUTPUT] Configure resets and verified, worktree-independent prebuilt reuse.
# [POS] Offline worker build script tests.

from contextlib import redirect_stderr, redirect_stdout
import hashlib
import io
import json
import os
from pathlib import Path
import shutil
import subprocess
import sys
import tempfile
import unittest
from unittest.mock import patch

import build_offline_asr


class ConfigureCacheTests(unittest.TestCase):
    def setUp(self) -> None:
        self.temporary = tempfile.TemporaryDirectory(prefix="mimac-offline-asr-configure-")
        self.root = Path(self.temporary.name)
        self.source = self.root / "current-worktree" / "native" / "offline_asr"
        self.source.mkdir(parents=True)
        self.old_source = self.root / "previous-worktree" / "native" / "offline_asr"
        self.old_source.mkdir(parents=True)
        self.build = self.root / "cache" / "build" / "arm64" / "worker"
        self.build.mkdir(parents=True)

    def tearDown(self) -> None:
        self.temporary.cleanup()

    def write_cache(self, value: str) -> Path:
        cache = self.build / "CMakeCache.txt"
        cache.write_text(value, encoding="utf-8")
        return cache

    def configure(self, source: Path | None = None) -> None:
        with patch.object(build_offline_asr, "run") as run:
            build_offline_asr.configure(source or self.source, self.build, "arm64", [])
        self.assertEqual(run.call_count, 1)

    def test_existing_cache_for_same_source_is_preserved(self) -> None:
        cache = self.write_cache(
            f"CMAKE_HOME_DIRECTORY:INTERNAL={self.source.resolve(strict=False)}\n"
        )
        marker = self.build / "existing-build-output"
        marker.write_text("preserve", encoding="utf-8")

        self.configure()

        self.assertTrue(cache.is_file())
        self.assertEqual(marker.read_text(encoding="utf-8"), "preserve")

    def test_cache_for_another_worktree_resets_only_its_build_directory(self) -> None:
        cache = self.write_cache(
            f"CMAKE_HOME_DIRECTORY:INTERNAL={self.old_source}\n"
        )
        marker = self.build / "old-build-output"
        marker.write_text("discard", encoding="utf-8")
        sibling = self.build.parent / "another-build"
        sibling.mkdir()
        sibling_marker = sibling / "keep"
        sibling_marker.write_text("preserve", encoding="utf-8")
        old_source_marker = self.old_source / "keep"
        old_source_marker.write_text("preserve", encoding="utf-8")

        self.configure()

        self.assertTrue(self.build.is_dir())
        self.assertFalse(cache.exists())
        self.assertFalse(marker.exists())
        self.assertEqual(sibling_marker.read_text(encoding="utf-8"), "preserve")
        self.assertEqual(old_source_marker.read_text(encoding="utf-8"), "preserve")

    def test_missing_or_corrupt_home_directory_key_resets_the_build_directory(self) -> None:
        invalid_caches = {
            "missing key": "# generated CMake cache\nCMAKE_BUILD_TYPE:STRING=Release\n",
            "missing value": "CMAKE_HOME_DIRECTORY:INTERNAL=\n",
            "wrong type": f"CMAKE_HOME_DIRECTORY:STRING={self.source}\n",
            "duplicate key": (
                f"CMAKE_HOME_DIRECTORY:INTERNAL={self.source}\n"
                f"CMAKE_HOME_DIRECTORY:INTERNAL={self.old_source}\n"
            ),
            "relative path": "CMAKE_HOME_DIRECTORY:INTERNAL=relative/source\n",
        }
        for label, content in invalid_caches.items():
            with self.subTest(cache=label):
                self.build.mkdir(parents=True, exist_ok=True)
                cache = self.write_cache(content)
                marker = self.build / "old-build-output"
                marker.write_text("discard", encoding="utf-8")

                self.configure()

                self.assertTrue(self.build.is_dir())
                self.assertFalse(cache.exists())
                self.assertFalse(marker.exists())

    def test_missing_cache_file_does_not_clear_an_unconfigured_directory(self) -> None:
        marker = self.build / "caller-data"
        marker.write_text("preserve", encoding="utf-8")

        self.configure()

        self.assertEqual(marker.read_text(encoding="utf-8"), "preserve")

    def test_source_symlink_alias_matches_cached_home_directory(self) -> None:
        alias = self.root / "source-alias"
        alias.symlink_to(self.source, target_is_directory=True)
        cache = self.write_cache(
            f"CMAKE_HOME_DIRECTORY:INTERNAL={self.source}\n"
        )
        marker = self.build / "existing-build-output"
        marker.write_text("preserve", encoding="utf-8")

        self.configure(alias)

        self.assertTrue(cache.is_file())
        self.assertTrue(marker.is_file())

    @unittest.skipUnless(
        Path("/var").resolve(strict=False) == Path("/private/var").resolve(strict=False),
        "requires the macOS /var -> /private/var alias",
    )
    def test_var_and_private_var_source_spellings_share_the_same_cache(self) -> None:
        with tempfile.TemporaryDirectory(dir="/var/tmp", prefix="mimac-asr-var-alias-") as directory:
            source = Path(directory) / "source"
            source.mkdir()
            source_text = str(source)
            if source_text.startswith("/var/"):
                cached_source = Path(source_text.replace("/var/", "/private/var/", 1))
            elif source_text.startswith("/private/var/"):
                cached_source = Path(source_text.replace("/private/var/", "/var/", 1))
            else:
                self.fail(f"temporary directory is outside /var: {source}")

            self.assertEqual(source.resolve(strict=False), cached_source.resolve(strict=False))
            build = Path(directory) / "cache" / "worker"
            build.mkdir(parents=True)
            (build / "CMakeCache.txt").write_text(
                f"CMAKE_HOME_DIRECTORY:INTERNAL={cached_source}\n", encoding="utf-8"
            )
            marker = build / "existing-build-output"
            marker.write_text("preserve", encoding="utf-8")

            with patch.object(build_offline_asr, "run") as run:
                build_offline_asr.configure(source, build, "arm64", [])

            run.assert_called_once()
            self.assertTrue(marker.is_file())

    def test_build_symlink_is_rejected_without_touching_its_target(self) -> None:
        target = self.root / "shared-build-target"
        target.mkdir()
        marker = target / "keep"
        marker.write_text("preserve", encoding="utf-8")
        link = self.root / "build-link"
        link.symlink_to(target, target_is_directory=True)

        with patch.object(build_offline_asr, "run") as run:
            with self.assertRaises(RuntimeError):
                build_offline_asr.configure(self.source, link, "arm64", [])

        run.assert_not_called()
        self.assertEqual(marker.read_text(encoding="utf-8"), "preserve")
        self.assertTrue(link.is_symlink())

    def test_recovery_refuses_to_remove_a_directory_that_contains_the_source(self) -> None:
        build = self.root / "containing-build"
        source = build / "source"
        source.mkdir(parents=True)
        marker = source / "keep"
        marker.write_text("preserve", encoding="utf-8")
        (build / "CMakeCache.txt").write_text(
            f"CMAKE_HOME_DIRECTORY:INTERNAL={self.old_source}\n", encoding="utf-8"
        )

        with patch.object(build_offline_asr, "run") as run:
            with self.assertRaises(RuntimeError):
                build_offline_asr.configure(source, build, "arm64", [])

        run.assert_not_called()
        self.assertEqual(marker.read_text(encoding="utf-8"), "preserve")

    def test_recovery_refuses_a_source_checkout_with_a_missing_cache_key(self) -> None:
        build = self.root / "previous-worktree" / "native" / "offline_asr"
        build.mkdir(parents=True, exist_ok=True)
        (build / "CMakeLists.txt").write_text("project(source)\n", encoding="utf-8")
        (build / "CMakeCache.txt").write_text(
            "CMAKE_BUILD_TYPE:STRING=Release\n", encoding="utf-8"
        )
        marker = build / "worker.cpp"
        marker.write_text("preserve", encoding="utf-8")

        with patch.object(build_offline_asr, "run") as run:
            with self.assertRaises(RuntimeError):
                build_offline_asr.configure(self.source, build, "arm64", [])

        run.assert_not_called()
        self.assertEqual(marker.read_text(encoding="utf-8"), "preserve")


class PrebuiltCacheTests(unittest.TestCase):
    def setUp(self) -> None:
        temporary = self.enterContext(tempfile.TemporaryDirectory(prefix="mimac-asr-prebuilt-"))
        self.base = Path(temporary)
        self.root = self.base / "worktree"
        self.native = self.root / "native/offline_asr"
        self.native.mkdir(parents=True)
        for name in ("worker.cpp", "speech-host-watchdog.patch", "CMakeLists.txt", "CLAUDE.md"):
            (self.native / name).write_text(f"original {name}\n")
        self.cache = self.base / "cache"
        self.prebuilt = self.cache / "prebuilt"
        self.output = self.root / "resources/darwin-arm64/OfflineASR"
        self.sources = self.base / "sources"
        for name in ("speech.cpp", "speech.cpp/ggml", "speech.cpp/vendor/cpp-httplib",
                     "speech.cpp/vendor/miniaudio", "whisper.cpp", "sherpa-onnx"):
            license_path = self.sources / name / "LICENSE"
            license_path.parent.mkdir(parents=True, exist_ok=True)
            license_path.write_text(f"{name} license\n")
        ort_licenses = []
        for name in ("LICENSE", "ThirdPartyNotices.txt"):
            path = self.sources / name
            path.write_text(f"{name}\n")
            ort_licenses.append((path, f"onnxruntime-{name.lower()}"))
        self.libs = self.sources / "lib"
        self.libs.mkdir()
        for name in ("libonnxruntime.dylib", "libsherpa-onnx-c-api.dylib"):
            (self.libs / name).write_text(name)
        self.enterContext(patch.dict(os.environ, {"MIMAC_ASR_CACHE": str(self.cache),
                                                 "MIMAC_ASR_NO_PREBUILT_CACHE": ""}))
        self.toolchain = self.enterContext(patch.object(
            build_offline_asr, "toolchain_identity", return_value={"clang": "test compiler", "sdk": "test SDK"},
            create=True))
        self.source = self.enterContext(patch.object(
            build_offline_asr, "source", side_effect=lambda name, *_: self.sources / name))
        self.enterContext(patch.object(build_offline_asr, "revision", side_effect=lambda path:
                                       build_offline_asr.PINS["speech.cpp/ggml"][1]))
        self.enterContext(patch.object(build_offline_asr, "patched_speech_source", side_effect=self.patch_speech))
        self.enterContext(patch.object(build_offline_asr, "sherpa_libraries", return_value=self.libs))
        self.enterContext(patch.object(build_offline_asr, "download_ort_licenses", return_value=ort_licenses))
        self.run = self.enterContext(patch.object(build_offline_asr, "run", side_effect=self.run_build))

    def patch_speech(self, source, path, cache):
        patched = cache / "patched-sources/speech"
        patched.mkdir(parents=True, exist_ok=True)
        return patched, hashlib.sha256(path.read_bytes()).hexdigest(), "a" * 40

    def run_build(self, command, **kwargs):
        if command[:2] == ["cmake", "--build"]:
            build = Path(command[2])
            target = command[command.index("--target") + 1]
            binary = build / ("speech" if target == "speech-cli" else target)
            binary.write_bytes(target.encode())
            binary.chmod(0o755)
            (build / "worker.o").touch()

    def build(self, root=None, *, cli=None, env=None):
        self.run.reset_mock()
        self.source.reset_mock()
        stdout, stderr = io.StringIO(), io.StringIO()
        with redirect_stdout(stdout), redirect_stderr(stderr), patch.dict(os.environ, env or {}):
            if cli is None:
                build_offline_asr.build_arch(root or self.root, "arm64", self.cache, self.sources, 1)
            else:
                with patch.object(build_offline_asr, "__file__", str(self.root / "script/build_offline_asr.py")), \
                     patch.object(sys, "argv", ["build_offline_asr.py", "--arch", "arm64", *cli]):
                    build_offline_asr.main()
        return json.loads(stdout.getvalue()[stdout.getvalue().rfind('\n{') + 1:]), stderr.getvalue()

    def assert_commands(self, *, cold):
        commands = [call.args[0] for call in self.run.call_args_list]
        self.assertEqual(sum(command[:2] == ["cmake", "--build"] for command in commands), 2 if cold else 0)
        if cold:
            self.assertEqual(self.source.call_count, 3)
        else:
            self.source.assert_not_called()
            self.assertFalse(any(command[0] in ("cmake", "git") for command in commands))
        verified = {Path(command[1]).name for command in commands
                    if command[0] == "/usr/bin/lipo" and command[-2:] == ["-verify_arch", "arm64"]}
        self.assertEqual(verified, {"speech", "mimac-offline-asr-worker",
                                    "libonnxruntime.dylib", "libsherpa-onnx-c-api.dylib"})

    def assert_payload(self, destination):
        manifest = json.loads((destination / "manifest.json").read_text())
        checksums = dict(line.split("  ", 1)[::-1]
                         for line in (destination / "SHA256SUMS.pre-sign").read_text().splitlines()
                         if not line.startswith("#"))
        self.assertEqual({p.relative_to(destination).as_posix() for p in destination.rglob("*") if p.is_file()},
                         set(manifest["files"]) | {"manifest.json", "SHA256SUMS.pre-sign"})
        self.assertEqual(set(checksums), set(manifest["files"]) | {"manifest.json"})
        for name, expected in checksums.items():
            self.assertEqual(hashlib.sha256((destination / name).read_bytes()).hexdigest(), expected)
            if name != "manifest.json":
                self.assertEqual(manifest["files"][name], expected)

    def test_hit_reuses_verified_payload_across_worktrees(self):
        first, _ = self.build()
        self.assertFalse(first["cache_hit"])
        entry = self.prebuilt / f'arm64-{first["prebuilt_key"]}'
        metadata = json.loads((entry / "cache-key.json").read_text())
        self.assertRegex(metadata["input_key"], r"^[0-9a-f]{64}$")
        self.assertEqual(metadata["arch"], "arm64")
        self.assertEqual(set(p.name for p in entry.iterdir()), {"cache-key.json", "payload"})
        another = self.base / ".mimac-preview.somewhere"
        shutil.copytree(self.native, another / "native/offline_asr")
        (self.output / "speech").write_bytes(b"resource copies must not mutate the cache")
        result, _ = self.build(another)
        self.assertTrue(result["cache_hit"])
        self.assertEqual(result["prebuilt_key"], first["prebuilt_key"])
        self.assert_commands(cold=False)
        self.assert_payload(another / "resources/darwin-arm64/OfflineASR")

    def test_inputs_invalidate_and_prune_only_older_entries_for_the_same_arch(self):
        first, _ = self.build()
        other_arch = self.prebuilt / "amd64-0123456789abcdef"
        other_arch.mkdir()
        (self.native / "CLAUDE.md").write_text("edited documentation")
        document, _ = self.build()
        self.assertTrue(document["cache_hit"])
        self.assertEqual(first["prebuilt_key"], document["prebuilt_key"])
        previous = document
        for name in ("worker.cpp", "speech-host-watchdog.patch", "future/kernel.hpp"):
            with self.subTest(file=name):
                path = self.native / name
                path.parent.mkdir(exist_ok=True)
                path.write_text(f"new build input: {name}")
                current, _ = self.build()
                self.assertFalse(current["cache_hit"])
                self.assert_commands(cold=True)
                self.assertNotEqual(current["prebuilt_key"], previous["prebuilt_key"])
                self.assertEqual({p.name for p in self.prebuilt.glob("arm64-*")},
                                 {f'arm64-{x["prebuilt_key"]}' for x in (previous, current)})
                self.assertFalse((self.cache / "build/arm64").exists())
                self.assertFalse((self.cache / "patched-sources").exists())
                self.assertTrue(other_arch.is_dir())
                previous = current
        with patch.dict(build_offline_asr.PINS, {"whisper.cpp": ("test", "b" * 40)}):
            pinned, _ = self.build()
            self.assertFalse(pinned["cache_hit"])
            self.assert_commands(cold=True)
            self.assertNotEqual(pinned["prebuilt_key"], previous["prebuilt_key"])
        self.toolchain.return_value = {"clang": "changed compiler", "sdk": "test SDK"}
        compiler, _ = self.build()
        self.assertFalse(compiler["cache_hit"])
        self.assert_commands(cold=True)
        self.assertNotEqual(compiler["prebuilt_key"], previous["prebuilt_key"])

    def test_corrupted_entries_are_rejected_and_rebuilt(self):
        first, _ = self.build()
        entry = self.prebuilt / f'arm64-{first["prebuilt_key"]}'
        payload = entry / "payload"
        outside = self.base / "keep"
        outside.write_text("external file")
        manifest = payload / "manifest.json"

        def symlink_binary():
            (payload / "speech").unlink()
            (payload / "speech").symlink_to(outside)

        def change_manifest_bytes():
            with manifest.open("a") as file:
                file.write("\n")

        def symlink_entry():
            shutil.rmtree(entry)
            entry.symlink_to(outside)

        corruptions = {
            "binary bytes": lambda: (payload / "speech").write_bytes(b"altered"),
            "missing file": lambda: (payload / "speech").unlink(),
            "extra file": lambda: (payload / "unlisted").touch(),
            "symlink": symlink_binary,
            "entry symlink": symlink_entry,
            "manifest": lambda: manifest.write_text("{}"),
            "manifest checksum": change_manifest_bytes,
            "checksums": lambda: (payload / "SHA256SUMS.pre-sign").write_text("invalid"),
            "key": lambda: (entry / "cache-key.json").write_text(json.dumps(
                {"arch": "arm64", "input_key": first["prebuilt_key"] + "0" * 48})),
        }
        for label, corrupt in corruptions.items():
            with self.subTest(corruption=label):
                corrupt()
                rebuilt, warning = self.build()
                self.assertFalse(rebuilt["cache_hit"])
                self.assert_commands(cold=True)
                self.assertIn("warning", warning.lower())
                self.assertEqual(first["prebuilt_key"], rebuilt["prebuilt_key"])
                self.assert_payload(payload)
                self.assertEqual(outside.read_text(), "external file")
        self.assertTrue(self.build()[0]["cache_hit"])

    def test_wrong_binary_architecture_is_rejected_even_with_matching_checksums(self):
        self.build()

        def reject_cached_binary(command, **kwargs):
            if command[0] == "/usr/bin/lipo" and Path(command[1]).parent.parent.name.startswith("arm64-"):
                raise subprocess.CalledProcessError(1, command)
            self.run_build(command, **kwargs)

        self.run.side_effect = reject_cached_binary
        result, warning = self.build()
        self.assertFalse(result["cache_hit"])
        self.assertIn("warning", warning.lower())
        self.assert_commands(cold=True)

    def test_force_cold_with_flag_and_environment_refreshes_the_existing_entry(self):
        first, _ = self.build()
        for cli, env in ((["--no-prebuilt-cache", "--keep-build-intermediates"], {}),
                         ([], {"MIMAC_ASR_NO_PREBUILT_CACHE": "1"})):
            with self.subTest(cli=cli, env=env):
                result, _ = self.build(cli=cli, env=env)
                self.assertFalse(result["cache_hit"])
                self.assertEqual(result["prebuilt_key"], first["prebuilt_key"])
                self.assert_commands(cold=True)
                self.assertEqual((self.cache / "build/arm64/worker/worker.o").exists(), bool(cli))
                self.assertEqual((self.cache / "patched-sources").exists(), bool(cli))
        self.assertTrue(self.build()[0]["cache_hit"])


if __name__ == "__main__":
    unittest.main()
