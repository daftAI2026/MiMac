#!/usr/bin/env python3
"""Exercise Preview CLI parsing without building or touching an app."""

import os
from pathlib import Path
import subprocess
import tempfile
import unittest


SCRIPT = Path(__file__).with_name("package_preview.sh")


class PackagePreviewCLITests(unittest.TestCase):
    def run_script(self, *args: str, extra_env: dict[str, str] | None = None) -> subprocess.CompletedProcess:
        env = {**os.environ, "MIMAC_PREVIEW_PROFILE": "invalid-test-profile", **(extra_env or {})}
        return subprocess.run(["/bin/bash", str(SCRIPT), *args], env=env,
                              capture_output=True, text=True, check=False)

    def test_no_arguments_uses_default_output_and_reaches_profile_validation(self):
        result = self.run_script()
        self.assertEqual(result.returncode, 2)
        self.assertIn("Expected core-only or siri-glass", result.stderr)
        self.assertNotIn("usage:", result.stderr)

    def test_output_option_is_accepted_without_building(self):
        with tempfile.TemporaryDirectory() as directory:
            output = Path(directory) / "preview"
            result = self.run_script("--output", str(output))
            self.assertEqual(result.returncode, 2)
            self.assertIn("Expected core-only or siri-glass", result.stderr)
            self.assertNotIn("usage:", result.stderr)
            self.assertFalse(output.exists())

    def test_old_positional_build_number_is_rejected(self):
        result = self.run_script("62")
        self.assertEqual(result.returncode, 2)
        self.assertIn("do not pass a build number", result.stderr)

    def test_offline_mlx_flag_is_explicit_and_not_an_environment_default(self):
        result = self.run_script("--offline-mlx")
        self.assertEqual(result.returncode, 2)
        self.assertIn("Expected core-only or siri-glass", result.stderr)
        self.assertNotIn("usage:", result.stderr)

        env_only = self.run_script(extra_env={"MIMAC_PREVIEW_PROFILE": "offline-mlx-0.6b"})
        self.assertEqual(env_only.returncode, 2)
        self.assertIn("Expected core-only or siri-glass", env_only.stderr)

    def test_explicit_flag_does_not_accept_a_custom_payload_path_or_duplicate(self):
        duplicate = self.run_script("--offline-mlx", "--offline-mlx")
        self.assertEqual(duplicate.returncode, 2)
        self.assertIn("may be specified only once", duplicate.stderr)

        with tempfile.TemporaryDirectory() as directory:
            output = Path(directory) / "preview"
            result = self.run_script("--offline-mlx", str(output))
            self.assertEqual(result.returncode, 2)
            self.assertIn("do not pass a build number", result.stderr)
            self.assertFalse(output.exists())

    def test_offline_mlx_rejects_ci_even_on_arm64(self):
        result = self.run_script("--offline-mlx", extra_env={
            "MIMAC_PREVIEW_PROFILE": "core-only",
            "CI": "true",
        })
        self.assertEqual(result.returncode, 2)
        self.assertIn("local-only and unavailable in CI", result.stderr)

    def test_offline_mlx_keeps_the_component_profile_narrow(self):
        result = self.run_script("--offline-mlx", extra_env={
            "MIMAC_PREVIEW_PROFILE": "siri-glass",
            "CI": "",
        })
        self.assertEqual(result.returncode, 2)
        self.assertIn("limited to the core-only component profile", result.stderr)


if __name__ == "__main__":
    unittest.main()
