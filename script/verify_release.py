#!/usr/bin/env python3
"""Verify a preview's source and bundle identity, emitting a sidecar manifest."""

from __future__ import annotations

import argparse
import hashlib
import json
from pathlib import Path
import plistlib
import platform
import re
import subprocess

from release_version import (
    apply_release_identity,
    apply_versions,
    bundle_version,
    validate_build_number,
    validate_date,
    validate_release_id,
)
from check_native_display import inspect_library
from package_audio_component import PackageError
from verify_app_bundle import SYSMIC, SIRI, verify
import mlx_runtime


SIRI_ABI_HOST_GATE = {
    "os": "Darwin",
    "architecture": "arm64",
    "minimum_major": 26,
}
COMPONENT_PROFILES = ("core-only", "siri-glass")


def git(repo: Path, *args: str) -> str:
    return subprocess.check_output(["git", "-C", str(repo), *args], text=True)


def verify_source(
    repo: Path,
    revision: str,
    version: str | None = None,
    build_number: str | None = None,
    release_identity: str | None = None,
    offline_mlx_profile: str | None = None,
) -> dict:
    planned_release_identity = release_identity
    if release_identity is None:
        if version is None or build_number is None:
            raise ValueError("legacy release verification requires both date version and build number")
        version = validate_date(version)
        build_number = str(validate_build_number(build_number))
    else:
        release_identity = validate_release_id(release_identity)
        version = bundle_version(release_identity)
        build_number = version
    if not re.fullmatch(r"(?:[0-9a-f]{40}|[0-9a-f]{64})", revision):
        raise ValueError("expected a full Git source commit")
    if git(repo, "rev-parse", "HEAD").strip() != revision:
        raise ValueError("checkout HEAD does not match the planned source commit")
    changed = set(filter(None, git(repo, "diff", "--name-only", "-z", revision, "--").split("\0")))
    changed.update(filter(None, git(repo, "ls-files", "--others", "--exclude-standard", "-z").split("\0")))
    if changed - {"mygo.json"}:
        raise ValueError("unexpected source changes: " + ", ".join(sorted(changed - {"mygo.json"})))
    baseline = json.loads(git(repo, "show", revision + ":mygo.json"))
    product_version = baseline["version"]
    config_bytes = (repo / "mygo.json").read_bytes()
    actual = json.loads(config_bytes)
    try:
        info = actual.get("macos", {}).get("infoPlist", {})
    except AttributeError as error:
        raise ValueError("prepared mygo.json must contain macOS bundle metadata") from error
    if not isinstance(info, dict):
        raise ValueError("prepared mygo.json must contain macOS bundle metadata")
    embeds_source = any(key in info for key in ("MiMacBuildCommit", "MiMacBuildDirty"))
    embedded_release_identity = info.get("MiMacReleaseVersion")
    if planned_release_identity is None:
        expected = apply_versions(baseline, version, build_number, revision if embeds_source else None,
                                  embedded_release_identity)
    else:
        if embedded_release_identity != planned_release_identity:
            raise ValueError("prepared mygo.json release identity does not match the release plan")
        expected = apply_release_identity(baseline, planned_release_identity,
                                          revision if embeds_source else None)
    if offline_mlx_profile is not None:
        if offline_mlx_profile == mlx_runtime.PREVIEW_PROFILE:
            expected["resources"].extend(mlx_runtime.preview_resource_paths())
        elif offline_mlx_profile == mlx_runtime.RUNTIME_PREVIEW_PROFILE:
            expected["resources"].extend(mlx_runtime.runtime_preview_resource_paths())
        else:
            raise ValueError("unsupported offline MLX Preview profile")
    # Compare JSON types as well as values (Python otherwise treats True == 1).
    if json.dumps(actual, sort_keys=True) != json.dumps(expected, sort_keys=True):
        raise ValueError("prepared mygo.json differs from the planned version-only update")
    result = {
        "revision": revision,
        "prepared_config_sha256": hashlib.sha256(config_bytes).hexdigest(),
        "allowed_modified_paths": sorted(changed),
        "embedded_source": embeds_source,
        "product_version": product_version,
        "release_identity": embedded_release_identity,
    }
    if offline_mlx_profile is not None:
        if offline_mlx_profile == mlx_runtime.PREVIEW_PROFILE:
            staged = repo / mlx_runtime.PREVIEW_STAGE_RELATIVE
            mlx_files = mlx_runtime.verify_preview_payload(staged, "arm64")
            omitted_artifact_roots = ()
        else:
            staged = repo / mlx_runtime.RUNTIME_STAGE_RELATIVE
            mlx_files = mlx_runtime.verify_runtime_preview_payload(staged, "arm64")
            omitted_artifact_roots = mlx_runtime.RUNTIME_OMITTED_ARTIFACT_ROOTS
        source_licenses = mlx_runtime.verify_license_bundle(
            repo / mlx_runtime.LICENSE_DIRECTORY, staged, source_only=True,
            allow_omitted_artifact_roots=omitted_artifact_roots,
        )
        staged_licenses = mlx_runtime.verify_license_bundle(
            staged / mlx_runtime.LICENSE_DIRECTORY, staged,
            allow_omitted_artifact_roots=omitted_artifact_roots,
        )
        if source_licenses != staged_licenses:
            raise ValueError("staged OfflineMLX license bundle differs from its tracked source")
        if offline_mlx_profile == mlx_runtime.RUNTIME_PREVIEW_PROFILE:
            manifest, runtime_files = mlx_runtime._runtime_manifest(staged)
            result["offline_mlx_inputs"] = {
                "profile": offline_mlx_profile,
                "runtime_files": len(runtime_files),
                "weights_included": False,
                "source_payload_sha256": manifest["source_payload_sha256"],
                "license_manifest_sha256": source_licenses["manifest_sha256"],
            }
        else:
            result["offline_mlx_inputs"] = {
                "profile": offline_mlx_profile,
                "model_files": len(mlx_files),
                "license_manifest_sha256": source_licenses["manifest_sha256"],
            }
    return result


def verify_versions(info: dict, version: str, build_number: str | None = None,
                    release_identity: str | None = None) -> None:
    if release_identity is None:
        if build_number is None:
            raise ValueError("legacy release verification requires a build number")
        expected = {
            "CFBundleShortVersionString": validate_date(version),
            "CFBundleVersion": str(validate_build_number(build_number)),
        }
    else:
        numeric_version = bundle_version(validate_release_id(release_identity))
        expected = {
            "CFBundleShortVersionString": numeric_version,
            "CFBundleVersion": numeric_version,
        }
    for key, value in expected.items():
        if info.get(key) != value:
            raise ValueError(f"bundle {key} does not match release plan: expected {value!r}, got {info.get(key)!r}")


def verify_build_info(info: dict, arch: str, revision: str) -> dict:
    if not isinstance(info, dict) or info.get("Path") != "mimac.local/mimac/cmd/mimac":
        raise ValueError("binary is not the MiMac main package")
    if not isinstance(info.get("Main"), dict) or info["Main"].get("Path") != "mimac.local/mimac":
        raise ValueError("binary is not the MiMac module")
    settings = {}
    entries = info.get("Settings")
    if not isinstance(entries, list):
        raise ValueError("binary has no Go build settings")
    for item in entries:
        if not isinstance(item, dict) or not isinstance(item.get("Key"), str) or not isinstance(item.get("Value"), str):
            raise ValueError("invalid Go build setting")
        key = item["Key"]
        if key in settings:
            raise ValueError(f"duplicate Go build setting: {key}")
        settings[key] = item["Value"]
    for key, value in {"GOOS": "darwin", "GOARCH": arch, "vcs": "git", "vcs.revision": revision}.items():
        if settings.get(key) != value:
            raise ValueError(f"binary {key} does not match release plan")
    if settings.get("vcs.modified") not in {"true", "false"}:
        raise ValueError("binary has no valid vcs.modified state")
    if not isinstance(info.get("GoVersion"), str) or not info["GoVersion"].startswith("go"):
        raise ValueError("binary has no Go version")
    return {
        "go_version": info["GoVersion"],
        "revision": settings["vcs.revision"],
        # The version planner legitimately changes tracked mygo.json. Record
        # this flag; source validation above bounds the allowed changes.
        "modified": settings["vcs.modified"] == "true",
    }


def current_siri_abi_host() -> dict:
    host = {"os": platform.system(), "architecture": platform.machine()}
    if host["os"] != "Darwin":
        return {**host, "product_version": None, "build_version": None}

    product = subprocess.run(
        ["/usr/bin/sw_vers", "-productVersion"], capture_output=True, text=True, check=True
    ).stdout.strip()
    build = subprocess.run(
        ["/usr/bin/sw_vers", "-buildVersion"], capture_output=True, text=True, check=True
    ).stdout.strip()
    return {**host, "product_version": product, "build_version": build}


def verify_component_profile(component_profile: str, arch: str) -> tuple[bool, dict]:
    if component_profile not in COMPONENT_PROFILES:
        raise ValueError("component profile must be one of: " + ", ".join(COMPONENT_PROFILES))

    selection = "required" if component_profile == "siri-glass" else "excluded"
    gate = {
        "required": SIRI_ABI_HOST_GATE,
        "status": "not-required",
        "observed": None,
    }
    require_siri = component_profile == "siri-glass"
    if require_siri:
        if arch != "arm64":
            raise ValueError("siri-glass component profile is supported only for arm64 releases")
        observed = current_siri_abi_host()
        version = str(observed.get("product_version") or "")
        major = version.split(".", 1)[0]
        if (observed.get("os") != "Darwin" or observed.get("architecture") != "arm64"
                or not major.isdecimal() or int(major) < SIRI_ABI_HOST_GATE["minimum_major"]):
            raise ValueError(
                "siri-glass component profile requires host Darwin arm64 macOS 26 or later; found "
                + json.dumps(observed, sort_keys=True)
            )
        gate = {"required": SIRI_ABI_HOST_GATE, "status": "requires-native-check", "observed": observed}

    return require_siri, {
        "profile": component_profile,
        "siri_glass": {
            "selection": selection,
            "private_abi_host_gate": gate,
        },
    }


def verify_release(
    bundle: Path,
    arch: str,
    repo: Path,
    revision: str,
    version: str | None = None,
    build_number: str | None = None,
    component_profile: str | None = None,
    expected_release_identity: str | None = None,
    *,
    release_identity: str | None = None,
    offline_mlx_profile: str | None = None,
) -> dict:
    is_new_identity = release_identity is not None
    if not is_new_identity and expected_release_identity is not None:
        is_new_identity = bool(re.fullmatch(r"v0\.[0-9]{4}(?:\.[0-9]{2}){4}\.(?:dev|preview|stable)_[0-9]{2}", expected_release_identity))
    planned_identity = release_identity or (expected_release_identity if is_new_identity else None)
    legacy_expected_identity = expected_release_identity if not is_new_identity else None
    if component_profile is None:
        raise ValueError("component profile is required")
    if planned_identity is not None:
        planned_identity = validate_release_id(planned_identity)
        version = bundle_version(planned_identity)
        build_number = version
    elif version is None or build_number is None:
        raise ValueError("release identity or legacy version and build number are required")
    source = verify_source(repo, revision, version, build_number, planned_identity, offline_mlx_profile)
    require_siri, component_contract = verify_component_profile(component_profile, arch)
    contents = bundle / "Contents"
    with (contents / "Info.plist").open("rb") as stream:
        info = plistlib.load(stream)
    verify_versions(info, version, build_number, planned_identity)
    release_identity = source.get("release_identity")
    if ((planned_identity is not None and release_identity != planned_identity)
            or (legacy_expected_identity is not None and release_identity != legacy_expected_identity)
            or info.get("MiMacReleaseVersion") != release_identity):
        raise ValueError("bundle release identity does not match the release plan")
    if source["embedded_source"] and (info.get("MiMacBuildCommit") != revision or info.get("MiMacBuildDirty") is not False):
        raise ValueError("bundle embedded identity does not match the clean release source")
    executable_name = info.get("CFBundleExecutable")
    if not isinstance(executable_name, str) or executable_name in {"", ".", ".."} or Path(executable_name).name != executable_name:
        raise ValueError("invalid bundle executable name")
    executable = contents / "MacOS" / executable_name
    build_info = json.loads(subprocess.check_output(["go", "version", "-m", "-json", str(executable)], text=True))
    binary = verify_build_info(build_info, arch, revision)
    native = verify(bundle, arch, require_siri, require_audio_installer=True, require_offline_asr=True,
                    source_root=repo, offline_mlx_profile=offline_mlx_profile)
    if (offline_mlx_profile is None) != (native.get("offline_mlx") is None):
        raise ValueError("offline MLX contents do not match the explicit Preview selection")
    audio_installer = native.get("audio_installer")
    if audio_installer is None or audio_installer.get("architecture") != arch:
        raise ValueError("release app is missing a matching architecture audio installer")
    hashes = dict(native["sha256"])
    hashes["Info.plist"] = hashlib.sha256((contents / "Info.plist").read_bytes()).hexdigest()
    siri_library_sha256 = native["sha256"].get("Resources/" + SIRI)
    siri_included = siri_library_sha256 is not None
    selected_siri = component_contract["siri_glass"]["selection"] == "required"
    if siri_included != selected_siri:
        expected = "required" if selected_siri else "forbidden"
        raise ValueError(f"{component_profile} component profile requires Siri glass to be {expected}")
    if require_siri:
        capability = inspect_library(contents / "Resources" / SIRI)
        if capability["library_sha256"] != siri_library_sha256:
            raise ValueError("native display library changed during capability validation")
        component_contract["siri_glass"]["private_abi_check"] = capability
        component_contract["siri_glass"]["private_abi_host_gate"]["status"] = "satisfied"
    component_contract["siri_glass"]["included"] = siri_included
    component_contract["siri_glass"]["sha256"] = siri_library_sha256
    return {
        "schema_version": 4,
        "bundle": bundle.name,
        "identifier": info["CFBundleIdentifier"],
        "executable": executable_name,
        "arch": arch,
        "version": version,
        "build_number": (bundle_version(planned_identity) if planned_identity is not None
                         else str(validate_build_number(build_number))),
        **({"release_identity": planned_identity or legacy_expected_identity} if planned_identity or legacy_expected_identity else {}),
        "source": source,
        "binary": binary,
        "native_libraries": native["native_libraries"],
        "sha256": hashes,
        "system_microphone": {
            "library": SYSMIC,
            "included": True,
            "sha256": native["sha256"]["Resources/" + SYSMIC],
        },
        "component_contract": component_contract,
        "optional_components": {
            "siri_glass": {"included": siri_included},
            "offline_mlx": {"included": native.get("offline_mlx") is not None},
        },
        "audio_installer": audio_installer,
        "offline_asr": native["offline_asr"],
        "offline_mlx": native.get("offline_mlx"),
        "distribution": "preview; not a Developer ID or notarization attestation",
    }


def verify_upgrade_identity(previous: Path, candidate: Path) -> dict:
    """Check both directions against the designated requirements of signed releases."""
    previous = previous.resolve(strict=True)
    candidate = candidate.resolve(strict=True)
    if previous == candidate:
        raise ValueError("upgrade check requires two different app bundles")
    developer_id = "anchor apple generic and certificate leaf[field.1.2.840.113635.100.6.1.13] exists"

    def requirement(bundle: Path) -> str:
        subprocess.run(["/usr/bin/codesign", "--verify", "--deep", "--strict", str(bundle)], check=True)
        subprocess.run(["/usr/bin/codesign", "--verify", "-R", "=" + developer_id, str(bundle)], check=True)
        result = subprocess.run(["/usr/bin/codesign", "--display", "-r-", str(bundle)],
                                check=True, text=True, capture_output=True)
        matches = re.findall(r"^designated => (.+)$", result.stdout + "\n" + result.stderr, re.MULTILINE)
        if len(matches) != 1:
            raise ValueError(f"no unique designated requirement in {bundle}")
        return matches[0]

    previous_requirement = requirement(previous)
    candidate_requirement = requirement(candidate)
    for bundle, expected in [(candidate, previous_requirement), (previous, candidate_requirement)]:
        subprocess.run(["/usr/bin/codesign", "--verify", "-R", "=" + expected, str(bundle)], check=True)
    return {
        "previous_designated_requirement": previous_requirement,
        "candidate_designated_requirement": candidate_requirement,
        "mutually_compatible": True,
    }


def main(argv: list[str] | None = None) -> int:
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("bundle", type=Path)
    parser.add_argument("--arch", choices=["arm64", "amd64"], required=True)
    parser.add_argument("--repo", type=Path, default=Path.cwd())
    parser.add_argument("--revision", required=True)
    parser.add_argument("--version", help="legacy date version for historical receipts")
    parser.add_argument("--build-number", help="legacy numeric build number for historical receipts")
    parser.add_argument("--release-identity")
    parser.add_argument("--output", type=Path, required=True)
    parser.add_argument("--component-profile", choices=COMPONENT_PROFILES, required=True)
    parser.add_argument("--offline-mlx-profile", choices=[mlx_runtime.PREVIEW_PROFILE,
                                                               mlx_runtime.RUNTIME_PREVIEW_PROFILE])
    parser.add_argument("--previous-signed-bundle", type=Path, help="verify mutually compatible Developer ID requirements with this prior release")
    args = parser.parse_args(argv)
    try:
        is_new_identity = args.release_identity is not None and args.release_identity.startswith("v0.")
        if not is_new_identity and (args.version is None or args.build_number is None):
            raise ValueError("provide --release-identity, or both legacy --version and --build-number")
        if is_new_identity and (args.version is not None or args.build_number is not None):
            raise ValueError("new --release-identity cannot be combined with legacy version arguments")
        manifest = verify_release(
            args.bundle,
            args.arch,
            args.repo,
            args.revision,
            args.version,
            args.build_number,
            args.component_profile,
            expected_release_identity=(args.release_identity if args.release_identity and not is_new_identity else None),
            release_identity=(args.release_identity if is_new_identity else None),
            offline_mlx_profile=args.offline_mlx_profile,
        )
        if args.previous_signed_bundle is not None:
            manifest["upgrade_identity"] = verify_upgrade_identity(args.previous_signed_bundle, args.bundle)
        # Never overwrite a previous successful manifest after a failed check.
        # The workflow uses its per-job temporary directory for these sidecars.
        with args.output.open("x", encoding="utf-8") as stream:
            json.dump(manifest, stream, indent=2)
            stream.write("\n")
    except (OSError, ValueError, KeyError, TypeError, PackageError, subprocess.CalledProcessError) as error:
        parser.exit(1, f"MiMac release verification failed: {error}\n")
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
