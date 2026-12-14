#!/usr/bin/env python3
# [INPUT] Temporary CMake caches, source aliases, and configure invocations.
# [OUTPUT] Cache preservation and targeted reset regressions.
# [POS] Offline worker build script tests.

from pathlib import Path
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


if __name__ == "__main__":
    unittest.main()
