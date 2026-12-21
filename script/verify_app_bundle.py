#!/usr/bin/env python3
"""Reject incomplete native bundles before launching or packaging MiMac."""
import argparse
import hashlib
import json
import os
from pathlib import Path
import plistlib
import subprocess

from package_audio_component import verify_product_package


SYSMIC = "libMiMacSysMic.dylib"
REQUIRED = {
    SYSMIC: "MiMacSysMicCreate",
    "libMiMacSettings.dylib": "MiMacPreferencesCreate",
    "libMiMacATVV.dylib": "MiMacATVVTransportCreate",
    "libMiMacProcessTap.dylib": "MiMacProcessTapCreate",
    "libMiMacReadyIndicator.dylib": "MiMacReadyIndicatorABIVersion",
    "libMiMacSpeech.dylib": "MiMacAppleSpeechIsAvailable",
    "libMiMacVoiceDots.dylib": "mi_dot_model_abi_version",
}
REQUIRED_EXPORTS = {
    SYSMIC: (
        "MiMacSysMicDevices",
        "MiMacSysMicStart",
        "MiMacSysMicStop",
        "MiMacSysMicCheck",
        "MiMacSysMicClose",
    ),
    "libMiMacATVV.dylib": (
        "MiMacATVVTransportRequestStop",
        "MiMacATVVTransportClose",
        "MiMacATVVTransportReadConnectedBattery",
        "MiMacATVVTransportCancelBatteryRead",
    ),
    "libMiMacSpeech.dylib": (
        "MiMacAppleSpeechCreateWithPartials",
        "MiMacAppleSpeechWaitPartial",
    ),
    "libMiMacVoiceDots.dylib": (
        "mi_dot_model_create",
        "mi_dot_model_destroy",
        "mi_dot_model_set_dimensions",
        "mi_dot_model_start",
        "mi_dot_model_meter_rms",
        "mi_dot_model_submit",
        "mi_dot_model_done",
        "mi_dot_model_fail",
        "mi_dot_model_cancel",
        "mi_dot_model_step",
    ),
}
SIRI = "libSiriGlassBridge.dylib"
OFFLINE_ASR_WORKERS = ("speech", "mimac-offline-asr-worker")
OFFLINE_ASR_LIBRARIES = ("libsherpa-onnx-c-api.dylib", "libonnxruntime.dylib")


def verify_offline_asr(resources, arch, required=False):
    root = resources / "OfflineASR"
    if not root.exists() and not required:
        return None
    if not root.is_dir() or not root.resolve().is_relative_to(resources.resolve()):
        raise ValueError("missing or invalid offline ASR runtime directory")
    workers = [root / name for name in OFFLINE_ASR_WORKERS]
    libraries = sorted((root / "lib").glob("*.dylib"))
    licenses = sorted(file for file in (root / "licenses").rglob("*") if file.is_file())
    for name in OFFLINE_ASR_LIBRARIES:
        if root / "lib" / name not in libraries:
            raise ValueError(f"missing offline ASR library {name}")
    if not licenses:
        raise ValueError("missing offline ASR licenses")
    root_path = root.resolve()
    for file in workers + libraries + licenses:
        if not file.is_file() or not file.resolve().is_relative_to(root_path) or file.stat().st_size == 0:
            raise ValueError(f"missing or invalid offline ASR resource {file.name}")
    for worker in workers:
        if not os.access(worker, os.X_OK):
            raise ValueError(f"offline ASR worker is not executable: {worker.name}")
    native_arch = "x86_64" if arch == "amd64" else arch
    for file in workers + libraries:
        subprocess.run(["/usr/bin/lipo", str(file), "-verify_arch", native_arch], check=True)
        subprocess.run(["/usr/bin/codesign", "--verify", "--strict", str(file)], check=True)
        links = subprocess.check_output(["/usr/bin/otool", "-arch", native_arch, "-L", str(file)], text=True)
        for line in links.splitlines()[1:]:
            dependency = line.strip().split(" (compatibility version", 1)[0]
            if dependency.startswith(("/System/Library/", "/usr/lib/")):
                continue
            if dependency.startswith("@loader_path/"):
                targets = [file.parent / dependency.removeprefix("@loader_path/")]
            elif dependency.startswith("@executable_path/"):
                targets = [root / dependency.removeprefix("@executable_path/")]
            elif dependency.startswith("@rpath/"):
                name = dependency.removeprefix("@rpath/")
                targets = [file.parent / name, root / "lib" / name]
            else:
                targets = []
            if not any(target.is_file() and target.resolve().is_relative_to(root_path) for target in targets):
                raise ValueError(f"offline ASR resource {file.name} has an unavailable dependency {dependency}")
    return {
        "workers": [file.name for file in workers],
        "libraries": [file.name for file in libraries],
        "sha256": {str(file.relative_to(resources)): hashlib.sha256(file.read_bytes()).hexdigest()
                   for file in sorted(root.rglob("*")) if file.is_file() and file.resolve().is_relative_to(root_path)},
    }


def verify_audio_installer(resources, arch, required=False):
    resources = Path(resources)
    installer = resources / "MiMacAudio.pkg"
    if not installer.is_file():
        if required:
            raise ValueError("missing required MiMac audio installer")
        return None
    digest = hashlib.sha256(installer.read_bytes()).hexdigest()
    expected = (resources / "MiMacAudio.pkg.sha256").read_text(encoding="ascii").split()
    if expected != [digest, installer.name]:
        raise ValueError("optional audio installer checksum mismatch")
    if not required:
        return {"sha256": digest}
    receipt = resources / "MiMacAudio.pkg.json"
    verified = verify_product_package(installer, receipt, arch)
    return {**verified, "sha256": digest}


def verify(bundle, arch, require_siri=False, development=False, require_audio_installer=False, require_offline_asr=False):
    contents = bundle / "Contents"
    with (contents / "Info.plist").open("rb") as file:
        info = plistlib.load(file)
    expected_id = "dev.mimac.app.dev" if development else "dev.mimac.app"
    if info.get("CFBundleIdentifier") != expected_id:
        raise ValueError("expected MiMac bundle identifier " + expected_id)
    if development:
        for key in ("CFBundleName", "CFBundleDisplayName", "CFBundleExecutable"):
            if info.get(key) != "MiMac Dev":
                raise ValueError(f"expected development {key} to be MiMac Dev")
    executable = contents / "MacOS" / info["CFBundleExecutable"]
    resources = contents / "Resources"
    libraries = dict(REQUIRED)
    if require_siri or (resources / SIRI).exists():
        libraries[SIRI] = "mimac_siri_glass_abi_version"
    missing = [name for name in libraries if not (resources / name).is_file()]
    if missing:
        raise ValueError("missing native libraries: " + ", ".join(missing))
    native_arch = "x86_64" if arch == "amd64" else arch
    files = [executable] + [resources / name for name in libraries]
    hashes = {}
    for path in files:
        # Apple's lipo consumes every argument after -verify_arch as an arch.
        # Put the input first; LLVM lipo also accepts this canonical ordering.
        subprocess.run(["/usr/bin/lipo", str(path), "-verify_arch", native_arch], check=True)
        hashes[str(path.relative_to(contents))] = hashlib.sha256(path.read_bytes()).hexdigest()
    for name, symbol in libraries.items():
        exports = subprocess.check_output(["/usr/bin/nm", "-gU", str(resources / name)], text=True)
        if name == SIRI and not any(line.split()[-1:] == ["_mimac_siri_glass_update_frame"] for line in exports.splitlines()):
            raise ValueError("missing typed frame export in " + name)
        if name == SIRI and not any(line.split()[-1:] == ["_mimac_siri_glass_update"] for line in exports.splitlines()):
            raise ValueError("missing input update export in " + name)
        if not any(line.split()[-1:] == ["_" + symbol] for line in exports.splitlines()):
            raise ValueError(f"missing export {symbol} in {name}")
        for symbol in REQUIRED_EXPORTS.get(name, ()):
            if not any(line.split()[-1:] == ["_" + symbol] for line in exports.splitlines()):
                raise ValueError(f"missing export {symbol} in {name}")
    audio_installer = verify_audio_installer(resources, arch, require_audio_installer)
    if audio_installer is not None:
        installer = resources / "MiMacAudio.pkg"
        hashes[str(installer.relative_to(contents))] = audio_installer["sha256"]
        hashes[str((resources / "MiMacAudio.pkg.sha256").relative_to(contents))] = hashlib.sha256((resources / "MiMacAudio.pkg.sha256").read_bytes()).hexdigest()
        if require_audio_installer:
            receipt = resources / "MiMacAudio.pkg.json"
            hashes[str(receipt.relative_to(contents))] = hashlib.sha256(receipt.read_bytes()).hexdigest()
    offline_asr = verify_offline_asr(resources, arch, require_offline_asr)
    if offline_asr is not None:
        hashes.update({"Resources/" + path: sha for path, sha in offline_asr["sha256"].items()})
    subprocess.run(["/usr/bin/codesign", "--verify", "--strict", str(bundle)], check=True)
    result = {"bundle": str(bundle.resolve()), "arch": arch, "native_libraries": len(libraries), "sha256": hashes, "audio_installer": audio_installer}
    if offline_asr is not None:
        result["offline_asr"] = {key: offline_asr[key] for key in ("workers", "libraries")}
    return result


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("bundle", type=Path)
    parser.add_argument("--arch", choices=["arm64", "amd64"], required=True)
    parser.add_argument("--require-siri", action="store_true")
    parser.add_argument("--development", action="store_true")
    parser.add_argument("--require-audio-installer", action="store_true")
    parser.add_argument("--require-offline-asr", action="store_true")
    args = parser.parse_args()
    try:
        result = verify(args.bundle, args.arch, args.require_siri, args.development,
                        args.require_audio_installer, args.require_offline_asr)
    except (OSError, ValueError, KeyError, subprocess.CalledProcessError) as error:
        parser.exit(1, f"MiMac bundle verification failed: {error}\n")
    print(json.dumps(result, indent=2))


if __name__ == "__main__":
    main()
