#!/usr/bin/env python3
# [INPUT] Bundle identity, native binaries and declared resources.
# [OUTPUT] Verified launch receipt covering documents and packaged workers.
# [POS] Development and release bundle verification.
# [PROTOCOL]: 变更时更新此头部，然后检查 CLAUDE.md
"""Reject incomplete native bundles before launching or packaging MiMac."""
import argparse
import hashlib
import json
import os
from pathlib import Path
import plistlib
import subprocess

import build_offline_asr as asr
import mlx_runtime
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


PRIVACY = "PRIVACY.md"
NOTICE_INDEX = "third-party-notices.json"
SOURCE_ROOT = Path(__file__).resolve().parents[1]


def notice_hash(path, root):
    if (path.is_symlink() or not path.is_file() or not path.resolve().is_relative_to(root.resolve())):
        raise ValueError(f"missing or invalid notice {path}")
    data = path.read_bytes()
    if not data.decode("utf-8").strip():
        raise ValueError(f"empty notice {path}")
    return hashlib.sha256(data).hexdigest()


def verify_notices(resources, paths=None, *, source_root=SOURCE_ROOT):
    if paths is None:
        paths = asr.read_json(source_root / "mygo.json")["resources"]
    # MyGo flattens explicit resources, including files outside Assets/Licenses.
    # These paths have their own pinned MLX provenance manifest and are checked
    # by mlx_runtime.verify_license_bundle; they are never generic notices.
    mlx_paths = set(mlx_runtime.preview_resource_paths())
    mlx_paths.update(mlx_runtime.runtime_preview_resource_paths())
    notice_paths = [item for item in paths if item not in mlx_paths]
    sources = {Path(item).name: source_root / item for item in notice_paths}
    if len({name.casefold() for name in sources}) != len(notice_paths):
        raise ValueError("duplicate resource basename")
    if sources.pop(NOTICE_INDEX, None) != source_root / "Assets/Licenses" / NOTICE_INDEX:
        raise ValueError("missing notice index in mygo.json")
    hashes = {}

    def compare(name, source):
        digest = notice_hash(resources / name, resources)
        if digest != notice_hash(source, source_root):
            raise ValueError(f"notice hash mismatch: {name}")
        hashes["Resources/" + name] = digest

    # Privacy participates in basename checks but is not a third-party notice.
    if sources.pop(PRIVACY, None) != source_root / PRIVACY:
        raise ValueError(f"missing {PRIVACY} in mygo.json")
    compare(PRIVACY, source_root / PRIVACY)
    index = source_root / "Assets/Licenses" / NOTICE_INDEX
    compare(NOTICE_INDEX, index)
    entries = json.loads(index.read_text(encoding="utf-8"))
    if not isinstance(entries, list) or not entries:
        raise ValueError("empty or invalid notice index")
    ids = set()
    go_hashes = set()
    for item in entries:
        if (not isinstance(item, dict) or set(item) != {"id", "name", "version", "group", "source", "file"}
                or not all(isinstance(v, str) and v.strip() for v in item.values())
                or item["group"] not in ("开源软件", "图标与商标")
                or item["id"] in ids or item["file"] not in sources):
            raise ValueError(f"invalid or duplicate notice entry: {item}")
        ids.add(item["id"])
        name = item["file"]
        compare(name, sources.pop(name))
        if item["id"] == "go-runtime" or item["id"].startswith(("go-x-", "go-vendor-")):
            go_hashes.add(hashes["Resources/" + name])
    if "go-runtime" not in ids or len(go_hashes) != 1:
        raise ValueError("merged Go notices must share the same copyright and license text")
    if sources:
        raise ValueError(f"unindexed notices: {sorted(sources)}")
    return hashes


def verify_offline_notices(root, arch):
    path = root / "manifest.json"
    notice_hash(path, root)
    manifest = asr.read_json(path)
    expected = asr.license_index()
    files = manifest.get("files")
    names = {item["file"] for item in expected}
    if (manifest.get("licenses") != expected or not isinstance(files, dict)
            or {name for name in files if name.startswith("licenses/")} != names
            or {str(p.relative_to(root)) for p in (root / "licenses").rglob("*") if p.is_file()} != names):
        raise ValueError("incomplete or unexpected offline ASR licenses")
    if (manifest.get("architecture") != arch or manifest.get("onnxruntime_version") != asr.ONNXRUNTIME_VERSION
            or manifest.get("source_revisions") != {key: pin[1] for key, pin in asr.PINS.items()}):
        raise ValueError("offline ASR license source mismatch")
    for name in names:
        if notice_hash(root / name, root) != files[name]:
            raise ValueError(f"offline ASR license hash mismatch: {name}")


def verify_offline_asr(resources, arch, required=False):
    root = resources / "OfflineASR"
    if not root.exists() and not required:
        return None
    if not root.is_dir() or not root.resolve().is_relative_to(resources.resolve()):
        raise ValueError("missing or invalid offline ASR runtime directory")
    workers = [root / name for name in OFFLINE_ASR_WORKERS]
    libraries = sorted((root / "lib").glob("*.dylib"))
    for name in OFFLINE_ASR_LIBRARIES:
        if root / "lib" / name not in libraries:
            raise ValueError(f"missing offline ASR library {name}")
    verify_offline_notices(root, arch)
    root_path = root.resolve()
    for file in workers + libraries:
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


def verify(bundle, arch, require_siri=False, development=False, require_audio_installer=False, require_offline_asr=False,
           *, source_root=SOURCE_ROOT, offline_mlx_profile=None):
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
    hashes.update(verify_notices(resources, source_root=source_root))
    audio_installer = verify_audio_installer(resources, arch, require_audio_installer)
    if audio_installer is not None:
        installer = resources / "MiMacAudio.pkg"
        hashes[str(installer.relative_to(contents))] = audio_installer["sha256"]
        hashes[str((resources / "MiMacAudio.pkg.sha256").relative_to(contents))] = hashlib.sha256((resources / "MiMacAudio.pkg.sha256").read_bytes()).hexdigest()
        if require_audio_installer:
            receipt = resources / "MiMacAudio.pkg.json"
            hashes[str(receipt.relative_to(contents))] = hashlib.sha256(receipt.read_bytes()).hexdigest()
    mlx_files, licenses, mlx_code = mlx_runtime.verify_bundle(resources, arch, development, offline_mlx_profile)
    hashes.update(mlx_files)
    offline_asr = verify_offline_asr(resources, arch, require_offline_asr)
    if offline_asr is not None:
        hashes.update({"Resources/" + path: sha for path, sha in offline_asr["sha256"].items()})
    subprocess.run(["/usr/bin/codesign", "--verify", "--strict", str(bundle)], check=True)
    result = {"bundle": str(bundle.resolve()), "arch": arch, "native_libraries": len(libraries), "sha256": hashes, "audio_installer": audio_installer}
    if mlx_files:
        count = sum(k.startswith(f"Resources/{mlx_runtime.DIRECTORY}/") for k in mlx_files)
        if offline_mlx_profile == mlx_runtime.RUNTIME_PREVIEW_PROFILE:
            manifest, runtime_files = mlx_runtime._runtime_manifest(resources)
            mlx_receipt = {
                "files": count,
                "sha256": mlx_runtime._file_map_sha256(runtime_files),
                "source_payload_sha256": manifest["source_payload_sha256"],
                "weights_included": False,
            }
        else:
            mlx_receipt = {"files": count, "sha256": mlx_runtime.PAYLOAD_SHA256}
        mlx_receipt["licenses"] = {
            "manifest_sha256": licenses["manifest_sha256"],
            "files": licenses["files"],
        }
        mlx_receipt["code"] = {
            "architecture": arch,
            "architecture_check": "passed",
            "signature_check": "passed",
            "files": mlx_code,
        }
        if offline_mlx_profile is not None:
            mlx_receipt["profile"] = offline_mlx_profile
        result["offline_mlx"] = mlx_receipt
        for folder, key in mlx_runtime.OPTIONAL.items():
            n = sum(k.startswith(f"Resources/{folder}/") for k in mlx_files)
            if n:
                result[key] = {"files": n}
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
    parser.add_argument("--offline-mlx-profile", choices=[mlx_runtime.PREVIEW_PROFILE,
                                                               mlx_runtime.RUNTIME_PREVIEW_PROFILE])
    args = parser.parse_args()
    try:
        result = verify(args.bundle, args.arch, args.require_siri, args.development,
                        args.require_audio_installer, args.require_offline_asr,
                        offline_mlx_profile=args.offline_mlx_profile)
    except (OSError, ValueError, KeyError, subprocess.CalledProcessError) as error:
        parser.exit(1, f"MiMac bundle verification failed: {error}\n")
    print(json.dumps(result, indent=2))


if __name__ == "__main__":
    main()
