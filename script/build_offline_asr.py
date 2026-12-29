#!/usr/bin/env python3
# [INPUT] Pinned inference sources, runtime dependencies, and the Qwen worker patch.
# [OUTPUT] Architecture-specific OfflineASR bundle resources and build checksums.
# [POS] Offline runtime build and staging. Keep native/offline_asr/CLAUDE.md in sync.
"""Build pinned offline ASR workers and stage them as MyGo platform resources."""
from __future__ import annotations

import argparse
import fcntl
import hashlib
import json
import os
from pathlib import Path
import re
import shutil
import stat
import subprocess
import sys
import tarfile
import tempfile
import urllib.request


# Bump when changing the build recipe or the prebuilt format outside the hashed inputs.
CACHE_SCHEMA_VERSION = 1
DEPLOYMENT_TARGET = "14.2"
BUILD_TYPE = "Release"
ONNXRUNTIME_VERSION = "1.28.2"
PROTOCOL_VERSION = 3
PREBUILT_ENTRIES_PER_ARCH = 2
PATCH_NAME = "speech-host-watchdog.patch"
WORKERS = {"qwen": "speech", "native": "mimac-offline-asr-worker"}
DYLIBS = ("libonnxruntime.dylib", "libsherpa-onnx-c-api.dylib")
SOURCE_LICENSES = {
    "speech.cpp/LICENSE": "speech.cpp-MIT.txt",
    "speech.cpp/ggml/LICENSE": "speech.cpp-ggml-MIT.txt",
    "speech.cpp/vendor/cpp-httplib/LICENSE": "cpp-httplib-MIT.txt",
    "speech.cpp/vendor/miniaudio/LICENSE": "miniaudio-MIT.txt",
    "whisper.cpp/LICENSE": "whisper.cpp-MIT.txt",
    "sherpa-onnx/LICENSE": "sherpa-onnx-Apache-2.0.txt",
}
SHERPA_ASSETS = {
    "arm64": ("sherpa-onnx-v2.0.1-osx-arm64-shared-no-tts-lib.tar.bz2", "ac5594ad237db56ec4a6c4b3fc48700441b33a07bb71c235f35530a52a93f2e3"),
    "amd64": ("sherpa-onnx-v2.0.1-osx-x64-shared-no-tts-lib.tar.bz2", "b0107b8166c4131245380bc9b984345c4ea8637c65807f09ca5f501c72926be5"),
}
ORT_LICENSES = {
    "LICENSE": "2f07c72751aed99790b8a4869cf2311df85a860b22ded05fa22803587a48922c",
    "ThirdPartyNotices.txt": "0e07b95f3a8d6230037707c5c4a2b554d12c4cb67369669ac255635528ffcee2",
}


PINS = {
    "speech.cpp": ("https://github.com/nyosegawa/speech.cpp.git", "c4bdcd0e751bd29460cb1353e6d54499828a1d90"),
    "speech.cpp/ggml": (None, "cbdeccfd49ec9c702c175c273d36c47520cf4710"),
    "whisper.cpp": ("https://github.com/ggml-org/whisper.cpp.git", "96ec4d9823e9d0211944172da35f9f29134af990"),
    "sherpa-onnx": ("https://github.com/k2-fsa/sherpa-onnx.git", "af2d8d81dbfa61c4cea4c568da78f3982edca005"),
}


def run(command: list[str], *, capture: bool = False, env: dict[str, str] | None = None) -> str:
    print("+", " ".join(map(str, command)), flush=True)
    if not capture:
        subprocess.run(command, check=True, env=env)
        return ""
    result = subprocess.run(command, check=True, text=True, stdout=subprocess.PIPE, stderr=subprocess.STDOUT, env=env)
    return result.stdout


def revision(path: Path) -> str:
    return run(["git", "-C", str(path), "rev-parse", "HEAD"], capture=True).strip()


def source(name: str, cache: Path, source_root: Path | None) -> Path:
    url, pinned = PINS[name]
    env_name = {"speech.cpp": "MIMAC_ASR_SPEECH_CPP_SOURCE",
                "whisper.cpp": "MIMAC_ASR_WHISPER_CPP_SOURCE",
                "sherpa-onnx": "MIMAC_ASR_SHERPA_ONNX_SOURCE"}.get(name)
    explicit = Path(os.environ[env_name]).expanduser() if env_name and os.environ.get(env_name) else None
    supplied = explicit or (source_root / name if source_root and (source_root / name).exists() else source_root)
    if supplied and supplied.is_dir() and (supplied / ".git").exists():
        actual = revision(supplied)
        if actual != pinned:
            raise RuntimeError(f"{name} source is {actual}; expected {pinned}")
        dirty = run(["git", "-C", str(supplied), "status", "--porcelain"], capture=True).strip()
        if dirty:
            raise RuntimeError(f"{name} source at {supplied} has local changes")
        return supplied.resolve()
    if not url:
        raise RuntimeError(f"missing pinned submodule {name}; set MIMAC_ASR_SOURCE_ROOT")
    target = cache / "sources" / name.replace("/", "_")
    if not target.exists():
        target.parent.mkdir(parents=True, exist_ok=True)
        run(["git", "clone", "--no-checkout", "--filter=blob:none", url, str(target)])
    if not (target / "CMakeLists.txt").is_file():
        run(["git", "-C", str(target), "fetch", "origin", pinned])
        run(["git", "-C", str(target), "checkout", "--detach", pinned])
    elif revision(target) != pinned:
        dirty = run(["git", "-C", str(target), "status", "--porcelain"], capture=True).strip()
        if dirty:
            raise RuntimeError(f"cached {name} source at {target} has local changes")
        run(["git", "-C", str(target), "fetch", "origin", pinned])
        run(["git", "-C", str(target), "checkout", "--detach", pinned])
    if revision(target) != pinned:
        raise RuntimeError(f"failed to check out {name} at {pinned}")
    dirty = run(["git", "-C", str(target), "status", "--porcelain"], capture=True).strip()
    if dirty:
        raise RuntimeError(f"cached {name} source at {target} has local changes")
    run(["git", "-C", str(target), "submodule", "update", "--init", "--recursive"])
    return target.resolve()


def sha256(path: Path) -> str:
    digest = hashlib.sha256()
    with path.open("rb") as file:
        for chunk in iter(lambda: file.read(1024 * 1024), b""):
            digest.update(chunk)
    return digest.hexdigest()


def sherpa_libraries(arch: str, cache: Path, build_root: Path) -> Path:
    filename, expected = SHERPA_ASSETS[arch]
    root = Path(os.environ.get("MIMAC_ASR_SHERPA_ASSETS", cache / "sherpa-assets")).expanduser().resolve()
    archive = root / filename
    if not archive.is_file():
        root.mkdir(parents=True, exist_ok=True)
        url = f"https://github.com/k2-fsa/sherpa-onnx/releases/download/v2.0.1/{filename}"
        print("Downloading pinned Sherpa release:", url, flush=True)
        urllib.request.urlretrieve(url, archive)
    actual = sha256(archive)
    if actual != expected:
        raise RuntimeError(f"Sherpa archive checksum mismatch: {filename} ({actual})")
    extracted = build_root / filename.removesuffix(".tar.bz2")
    library_dir = extracted / "lib"
    with tarfile.open(archive, "r:bz2") as package:
        members = package.getmembers()
        for member in members:
            item = Path(member.name)
            if item.is_absolute() or ".." in item.parts:
                raise RuntimeError("unsafe path in pinned Sherpa release archive")
        package.extractall(build_root)
    if not all((library_dir / name).is_file() for name in DYLIBS):
        raise RuntimeError(f"pinned Sherpa release is missing required libraries under {library_dir}")
    return library_dir


def download_ort_licenses(cache: Path) -> list[tuple[Path, str]]:
    target = cache / "licenses" / f"onnxruntime-{ONNXRUNTIME_VERSION}"
    target.mkdir(parents=True, exist_ok=True)
    result = []
    for name, expected in ORT_LICENSES.items():
        path = target / name
        if not path.is_file():
            url = f"https://raw.githubusercontent.com/microsoft/onnxruntime/v{ONNXRUNTIME_VERSION}/{name}"
            print("Downloading pinned ONNX Runtime notice:", url, flush=True)
            urllib.request.urlretrieve(url, path)
        actual = sha256(path)
        if actual != expected:
            raise RuntimeError(f"ONNX Runtime {name} checksum mismatch ({actual})")
        result.append((path, f"onnxruntime-{name.lower()}"))
    return result


def patched_speech_source(source_path: Path, patch_path: Path, cache: Path) -> tuple[Path, str, str]:
    patch_hash = sha256(patch_path)
    patch_key = hashlib.sha256(f'{PINS["speech.cpp"][1]}:{PINS["speech.cpp/ggml"][1]}:{patch_hash}'.encode()).hexdigest()
    target = cache / "patched-sources" / f"speech.cpp-{patch_key[:16]}"
    if target.is_symlink():
        raise RuntimeError(f"refusing symlinked patched source: {target}")
    if not target.exists():
        target.parent.mkdir(parents=True, exist_ok=True)
        run(["git", "clone", "--local", "--no-hardlinks", "--no-checkout", str(source_path), str(target)])
        run(["git", "-C", str(target), "checkout", "--detach", PINS["speech.cpp"][1]])
        run(["git", "-C", str(target), "submodule", "update", "--init", "--recursive"])
        run(["git", "-C", str(target), "apply", "--check", str(patch_path)])
        run(["git", "-C", str(target), "apply", str(patch_path)])
    if revision(target) != PINS["speech.cpp"][1]:
        raise RuntimeError("patched speech.cpp build copy has the wrong base revision")
    git = ["git", "-C", str(target)]
    patched_files = [
        "src/api/speech.cpp",
        "src/families/qwen3-asr/encoder.cpp",
        "src/families/qwen3-asr/prefix-windows.h",
        "src/families/qwen3-asr/recognizer.cpp",
        "tools/worker/inbox.cpp",
        "tools/worker/inbox.h",
        "tools/worker/worker.cpp",
    ]
    changed = run(git + ["status", "--porcelain", "--untracked-files=all", "--ignore-submodules=none"], capture=True).splitlines()
    if sorted(line[3:] for line in changed) != patched_files:
        raise RuntimeError("cached speech.cpp build copy differs from the pinned worker patch")
    if revision(target / "ggml") != PINS["speech.cpp/ggml"][1]:
        raise RuntimeError("patched speech.cpp build copy has the wrong ggml revision")

    # Reconstruct the exact patched tree in an isolated index. A reverse-patch
    # check only verifies the patch hunks and can miss edits elsewhere.
    with tempfile.TemporaryDirectory(prefix="mimac-speech-index-") as scratch:
        env = dict(os.environ, GIT_INDEX_FILE=str(Path(scratch) / "index"))
        run(git + ["read-tree", "HEAD"], env=env)
        run(git + ["apply", "--cached", str(patch_path)], env=env)
        for name in patched_files:
            path = target / name
            expected = subprocess.check_output(git + ["show", f":{name}"], env=env)
            if path.is_symlink() or path.read_bytes() != expected:
                raise RuntimeError(f"cached speech.cpp file {name} differs from the pinned source and patch")
        expected_tree = run(git + ["write-tree"], capture=True, env=env).strip()
    return target.resolve(), patch_hash, expected_tree



def cached_cmake_source(build: Path) -> Path | None:
    cache = build / "CMakeCache.txt"
    if not cache.is_file():
        return None

    try:
        lines = cache.read_text(encoding="utf-8").splitlines()
    except UnicodeError:
        return None

    key = "CMAKE_HOME_DIRECTORY"
    value: str | None = None
    for line in lines:
        entry = line.lstrip()
        if not (entry == key or entry.startswith(f"{key}:") or entry.startswith(f"{key}=")):
            continue
        if value is not None:
            return None
        name, separator, candidate = entry.partition("=")
        if not separator or name != f"{key}:INTERNAL" or not candidate:
            return None
        if not Path(candidate).is_absolute():
            return None
        value = candidate

    if value is None:
        return None
    try:
        return Path(value).resolve(strict=False)
    except (OSError, RuntimeError, ValueError):
        return None


def reset_cmake_build_directory(build: Path, src: Path, cached_source: Path | None) -> None:
    if build.is_symlink():
        raise RuntimeError(f"refusing to reset symlinked CMake build directory: {build}")

    build_directory = build.resolve(strict=False)
    if build_directory == build_directory.parent:
        raise RuntimeError(f"refusing to reset filesystem root as a CMake build directory: {build}")
    if (build / "CMakeLists.txt").is_file() or (build / ".git").exists():
        raise RuntimeError(f"refusing to reset a directory that looks like a source checkout: {build}")

    protected_sources = [("current", src.resolve(strict=False))]
    if cached_source is not None:
        protected_sources.append(("cached", cached_source.resolve(strict=False)))
    for label, source_directory in protected_sources:
        if source_directory == build_directory or source_directory.is_relative_to(build_directory):
            raise RuntimeError(
                f"refusing to reset CMake build directory {build}: it contains the {label} source {source_directory}"
            )

    if build.exists() and not build.is_dir():
        raise RuntimeError(f"refusing to reset non-directory CMake build path: {build}")
    if build.exists():
        shutil.rmtree(build)
    build.mkdir(parents=True, exist_ok=True)


def configure(src: Path, build: Path, arch: str, extra: list[str]) -> None:
    if build.is_symlink():
        raise RuntimeError(f"refusing symlinked CMake build directory: {build}")
    if build.exists() and not build.is_dir():
        raise RuntimeError(f"CMake build path is not a directory: {build}")

    build.mkdir(parents=True, exist_ok=True)
    source_directory = src.resolve(strict=False)
    cache = build / "CMakeCache.txt"
    if cache.exists() or cache.is_symlink():
        cached_source = cached_cmake_source(build)
        if cached_source != source_directory:
            reason = "missing or invalid CMAKE_HOME_DIRECTORY"
            if cached_source is not None:
                reason = f"CMAKE_HOME_DIRECTORY points to {cached_source}"
            print(f"Resetting CMake build directory {build}: {reason}", flush=True)
            reset_cmake_build_directory(build, source_directory, cached_source)

    target_arch = "x86_64" if arch == "amd64" else arch
    run(["cmake", "-S", str(src), "-B", str(build), "-G", "Ninja",
         f"-DCMAKE_BUILD_TYPE={BUILD_TYPE}", f"-DCMAKE_OSX_ARCHITECTURES={target_arch}",
         f"-DCMAKE_OSX_DEPLOYMENT_TARGET={DEPLOYMENT_TARGET}", *extra])


def copy_licenses(destination: Path, sources: list[tuple[Path, str]]) -> None:
    licenses = destination / "licenses"
    licenses.mkdir(parents=True, exist_ok=True)
    for source_path, name in sources:
        if not source_path.is_file():
            raise RuntimeError(f"required offline-ASR license or notice is missing: {source_path}")
        shutil.copy2(source_path, licenses / name)


def toolchain_identity() -> dict:
    clang = subprocess.check_output(["/usr/bin/clang++", "--version"], text=True).strip()
    sdk = subprocess.check_output(["/usr/bin/xcrun", "--sdk", "macosx", "--show-sdk-version"], text=True).strip()
    return {
        "clang": clang, "sdk": sdk,
        "build_environment": {name: os.environ[name] for name in
                              ("CFLAGS", "CXXFLAGS", "ASMFLAGS", "LDFLAGS", "CMAKE_TOOLCHAIN_FILE")
                              if name in os.environ},
    }


def tree_entries(root: Path):
    if root.is_symlink() or not root.is_dir():
        raise ValueError(f"expected a real directory: {root}")
    pending = [root]
    while pending:
        for path in pending.pop().iterdir():
            mode = path.lstat().st_mode
            if stat.S_ISDIR(mode):
                pending.append(path)
            elif not stat.S_ISREG(mode):
                raise ValueError(f"unexpected file type: {path}")
            yield path, stat.S_ISDIR(mode)


def build_inputs(native: Path, arch: str, toolchain: dict) -> dict:
    files = {path.relative_to(native).as_posix(): sha256(path)
             for path, is_dir in tree_entries(native) if not is_dir and path.suffix.lower() != ".md"}
    if PATCH_NAME not in files:
        raise RuntimeError(f"missing pinned speech.cpp orphan-watchdog patch: {native / PATCH_NAME}")
    return {
        "cache_schema_version": CACHE_SCHEMA_VERSION, "arch": arch,
        "deployment_target": DEPLOYMENT_TARGET, "build_type": BUILD_TYPE,
        "source_revisions": {name: pin[1] for name, pin in PINS.items()},
        "sherpa_asset": SHERPA_ASSETS[arch], "ort_licenses": ORT_LICENSES,
        "onnxruntime_version": ONNXRUNTIME_VERSION, "protocol_version": PROTOCOL_VERSION,
        "files": files, "toolchain": toolchain,
    }


def license_index() -> list[dict[str, str]]:
    index = [{"file": f"licenses/{name}", "source": Path(src).name} for src, name in SOURCE_LICENSES.items()]
    index.extend({"file": f"licenses/onnxruntime-{name.lower()}", "source": name} for name in ORT_LICENSES)
    return index


def manifest_identity(inputs: dict) -> dict:
    return {
        "manifest_version": 1, "protocol_version": inputs["protocol_version"],
        "architecture": inputs["arch"], "workers": WORKERS,
        "source_revisions": inputs["source_revisions"], "patches": {PATCH_NAME: inputs["files"][PATCH_NAME]},
        "onnxruntime_version": inputs["onnxruntime_version"], "checksum_scope": "pre-sign staged files",
        "licenses": license_index(),
    }


def read_json(path: Path) -> dict:
    def unique_object(pairs):
        result = {}
        for name, value in pairs:
            if name in result:
                raise ValueError(f"duplicate key {name!r} in {path}")
            result[name] = value
        return result

    result = json.loads(path.read_text(encoding="utf-8"), object_pairs_hook=unique_object)
    if not isinstance(result, dict):
        raise ValueError(f"expected a JSON object: {path}")
    return result


def verify_prebuilt(entry: Path, metadata: dict, inputs: dict) -> None:
    if entry.is_symlink() or not entry.is_dir() or {path.name for path in entry.iterdir()} != {"cache-key.json", "payload"}:
        raise ValueError("invalid prebuilt entry layout")
    key_path = entry / "cache-key.json"
    if not stat.S_ISREG(key_path.lstat().st_mode) or read_json(key_path) != metadata:
        raise ValueError("invalid prebuilt cache key")

    payload = entry / "payload"
    binaries = [*WORKERS.values(), *(f"lib/{name}" for name in DYLIBS)]
    expected_files = set(binaries) | {license["file"] for license in license_index()}
    manifest_name = "manifest.json"
    sums_name = "SHA256SUMS.pre-sign"
    expected_layout = {(name, False) for name in expected_files | {manifest_name, sums_name}}
    expected_layout.update({("lib", True), ("licenses", True)})
    if {(path.relative_to(payload).as_posix(), is_dir) for path, is_dir in tree_entries(payload)} != expected_layout:
        raise ValueError("prebuilt payload has missing or unexpected files")

    manifest = read_json(payload / manifest_name)
    identity = manifest_identity(inputs)
    if any(manifest.get(name) != value for name, value in identity.items()):
        raise ValueError("prebuilt manifest identity mismatch")
    trees = manifest.get("patched_source_trees")
    if (not isinstance(trees, dict) or set(trees) != {"speech.cpp"} or
            not isinstance(trees["speech.cpp"], str) or not re.fullmatch(r"[a-f0-9]{40}", trees["speech.cpp"])):
        raise ValueError("invalid patched speech.cpp tree in prebuilt manifest")
    files = manifest.get("files")
    if not isinstance(files, dict) or set(files) != expected_files:
        raise ValueError("prebuilt manifest file list mismatch")
    checksums = {}
    for line in (payload / sums_name).read_text(encoding="ascii").splitlines():
        if line.startswith("#"):
            continue
        digest, separator, name = line.partition("  ")
        if not separator or not re.fullmatch(r"[a-f0-9]{64}", digest) or name in checksums:
            raise ValueError("invalid prebuilt checksum record")
        checksums[name] = digest
    if set(checksums) != expected_files | {manifest_name}:
        raise ValueError("prebuilt checksum file list mismatch")
    for name, expected in checksums.items():
        actual = sha256(payload / name)
        if actual != expected or (name != manifest_name and actual != files[name]):
            raise ValueError(f"prebuilt checksum mismatch for {name}")

    arch = inputs["arch"]
    native_arch = "x86_64" if arch == "amd64" else arch
    for name in binaries:
        if name in WORKERS.values() and not os.access(payload / name, os.X_OK):
            raise ValueError(f"prebuilt worker is not executable: {name}")
        run(["/usr/bin/lipo", str(payload / name), "-verify_arch", native_arch])


def remove_cache_path(path: Path) -> None:
    if path.is_symlink() or not path.is_dir():
        path.unlink(missing_ok=True)
    else:
        shutil.rmtree(path)


def replace_directory(new: Path, target: Path) -> None:
    if not target.exists() and not target.is_symlink():
        os.replace(new, target)
        return
    # A populated directory cannot be overwritten by rename. Keep it until the
    # verified replacement is ready, and restore it if publication fails.
    with tempfile.TemporaryDirectory(prefix=".previous-", dir=target.parent) as scratch:
        backup = Path(scratch) / "previous"
        os.replace(target, backup)
        try:
            os.replace(new, target)
        except OSError:
            os.replace(backup, target)
            raise


def require_directory(path: Path) -> None:
    if path.is_symlink() or (path.exists() and not path.is_dir()):
        raise RuntimeError(f"expected a real directory: {path}")


def prune_prebuilt(prebuilt: Path, arch: str, current: Path) -> None:
    older = [path for path in prebuilt.iterdir()
             if path != current and re.fullmatch(rf"{arch}-[a-f0-9]{{16}}", path.name)]
    older.sort(key=lambda path: path.lstat().st_mtime_ns, reverse=True)
    for path in older[PREBUILT_ENTRIES_PER_ARCH - 1:]:
        remove_cache_path(path)


def compile_payload(root: Path, arch: str, cache: Path, source_root: Path | None, jobs: int,
                    destination: Path, inputs: dict) -> None:
    speech = source("speech.cpp", cache, source_root)
    whisper = source("whisper.cpp", cache, source_root)
    sherpa = source("sherpa-onnx", cache, source_root)
    ggml_revision = revision(speech / "ggml")
    if ggml_revision != PINS["speech.cpp/ggml"][1]:
        raise RuntimeError(f"speech.cpp ggml submodule is {ggml_revision}; expected {PINS['speech.cpp/ggml'][1]}")

    native = root / "native/offline_asr"
    build_root = cache / "build" / arch
    require_directory(build_root.parent)
    patched_root = cache / "patched-sources"
    require_directory(patched_root)
    for managed in (build_root, patched_root):
        for src in (native, speech, whisper, sherpa):
            if src.resolve().is_relative_to(managed.resolve()):
                raise RuntimeError(f"managed build directory {managed} contains source {src}")
    reset_cmake_build_directory(build_root, native, None)
    speech_build_source, speech_patch_hash, speech_source_tree = patched_speech_source(speech, native / PATCH_NAME, cache)
    if speech_patch_hash != inputs["files"][PATCH_NAME]:
        raise RuntimeError("speech.cpp patch changed during the build")
    sherpa_lib = sherpa_libraries(arch, cache, build_root)

    compiler_options = ["-DCMAKE_C_COMPILER=/usr/bin/clang", "-DCMAKE_CXX_COMPILER=/usr/bin/clang++",
                        "-DCMAKE_OSX_SYSROOT=macosx"]

    worker_build = build_root / "worker"
    configure(native, worker_build, arch, [
        *compiler_options,
        f"-DSHERPA_SOURCE_DIR={sherpa}", f"-DSHERPA_LIBRARY_DIR={sherpa_lib}",
        f"-DWHISPER_SOURCE_DIR={whisper}", "-DWHISPER_BUILD_TESTS=OFF",
        "-DWHISPER_BUILD_EXAMPLES=OFF", "-DWHISPER_BUILD_SERVER=OFF",
        "-DWHISPER_BUILD_BENCHMARKS=OFF", "-DWHISPER_FFMPEG=OFF", "-DWHISPER_CURL=OFF", "-DGGML_NATIVE=OFF",
        f"-DGGML_METAL={'ON' if arch == 'arm64' else 'OFF'}",
        f"-DGGML_METAL_EMBED_LIBRARY={'ON' if arch == 'arm64' else 'OFF'}",
    ])
    run(["cmake", "--build", str(worker_build), "--target", "mimac-offline-asr-worker", "--parallel", str(jobs)])

    speech_build = build_root / f"speech-{speech_patch_hash[:16]}"
    configure(speech_build_source, speech_build, arch, [
        *compiler_options,
        "-DBUILD_SHARED_LIBS=OFF", "-DGGML_NATIVE=OFF",
        f"-DGGML_METAL={'ON' if arch == 'arm64' else 'OFF'}",
        f"-DGGML_METAL_EMBED_LIBRARY={'ON' if arch == 'arm64' else 'OFF'}",
    ])
    run(["cmake", "--build", str(speech_build), "--target", "speech-cli", "--parallel", str(jobs)])

    (destination / "lib").mkdir(parents=True, exist_ok=True)
    shutil.copy2(worker_build / "mimac-offline-asr-worker", destination / "mimac-offline-asr-worker")
    shutil.copy2(speech_build / "speech", destination / "speech")

    for name in DYLIBS:
        shutil.copy2(sherpa_lib / name, destination / "lib" / name, follow_symlinks=True)

    source_paths = {"speech.cpp": speech, "whisper.cpp": whisper, "sherpa-onnx": sherpa}
    license_sources = []
    for path, name in SOURCE_LICENSES.items():
        project, relative_path = path.split("/", 1)
        license_sources.append((source_paths[project] / relative_path, name))
    license_sources.extend(download_ort_licenses(cache))
    copy_licenses(destination, license_sources)

    files = {}
    for path in sorted(path for path, is_dir in tree_entries(destination) if not is_dir):
        files[path.relative_to(destination).as_posix()] = sha256(path)
    manifest = {
        **manifest_identity(inputs),
        "patched_source_trees": {"speech.cpp": speech_source_tree},
        "files": files,
    }
    manifest_path = destination / "manifest.json"
    manifest_path.write_text(json.dumps(manifest, indent=2, sort_keys=True) + "\n")
    checksums = ["# SHA-256 checksums of pre-sign staged files; MyGo may update Mach-O signatures."]
    checksums.extend(f"{value}  {name}" for name, value in files.items())
    checksums.append(f"{sha256(manifest_path)}  manifest.json")
    (destination / "SHA256SUMS.pre-sign").write_text("\n".join(checksums) + "\n")


def build_arch(root: Path, arch: str, cache: Path, source_root: Path | None, jobs: int, *,
               no_prebuilt_cache: bool = False, keep_build_intermediates: bool = False) -> None:
    native = root / "native/offline_asr"
    toolchain = toolchain_identity()
    inputs = build_inputs(native, arch, toolchain)
    input_key = hashlib.sha256(json.dumps(inputs, sort_keys=True, separators=(",", ":")).encode()).hexdigest()
    metadata = {"input_key": input_key, "arch": arch, "cache_schema_version": CACHE_SCHEMA_VERSION}
    prebuilt = cache / "prebuilt"
    entry = prebuilt / f"{arch}-{input_key[:16]}"
    destination = root / "resources" / f"darwin-{arch}" / "OfflineASR"
    for path in (cache, prebuilt, destination.parent.parent, destination.parent, destination):
        require_directory(path)
    prebuilt.mkdir(parents=True, exist_ok=True)
    destination.parent.mkdir(parents=True, exist_ok=True)
    force_cold = no_prebuilt_cache or os.environ.get("MIMAC_ASR_NO_PREBUILT_CACHE") == "1"

    # Different worktrees and architectures share the cache, including patched sources.
    with os.fdopen(os.open(cache / ".build.lock", os.O_CREAT | os.O_NOFOLLOW | os.O_RDWR, 0o600), "r+") as lock:
        fcntl.flock(lock, fcntl.LOCK_EX)
        cache_hit = False
        if not force_cold and (entry.exists() or entry.is_symlink()):
            try:
                verify_prebuilt(entry, metadata, inputs)
            except (OSError, ValueError, subprocess.CalledProcessError) as error:
                print(f"warning: rejecting offline ASR prebuilt {entry.name}: {error}", file=sys.stderr)
                remove_cache_path(entry)
            else:
                cache_hit = True
                os.utime(entry, None)
        if not cache_hit:
            with tempfile.TemporaryDirectory(prefix=".stage-", dir=prebuilt) as scratch:
                staged = Path(scratch)
                compile_payload(root, arch, cache, source_root, jobs, staged / "payload", inputs)
                if build_inputs(native, arch, toolchain) != inputs:
                    raise RuntimeError("offline ASR build inputs changed during compilation")
                (staged / "cache-key.json").write_text(json.dumps(metadata, sort_keys=True) + "\n")
                verify_prebuilt(staged, metadata, inputs)
                replace_directory(staged, entry)
            prune_prebuilt(prebuilt, arch, entry)
            if not keep_build_intermediates:
                remove_cache_path(cache / "build" / arch)
                remove_cache_path(cache / "patched-sources")

        with tempfile.TemporaryDirectory(prefix=".offline-asr-", dir=destination.parent) as scratch:
            staged = Path(scratch) / "OfflineASR"
            shutil.copytree(entry / "payload", staged)
            replace_directory(staged, destination)

    print(json.dumps({"staged": str(destination), "file_count": len(WORKERS) + len(DYLIBS) + len(license_index()),
                      "dylibs": list(DYLIBS), "cache_hit": cache_hit, "prebuilt_key": input_key[:16]},
                     indent=2), flush=True)


def main() -> None:
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--arch", choices=("arm64", "amd64"), action="append",
                        help="architecture(s) to build; default builds both")
    parser.add_argument("--jobs", type=int, default=min(8, os.cpu_count() or 4))
    parser.add_argument("--no-prebuilt-cache", action="store_true",
                        help="compile from scratch and refresh the prebuilt cache")
    parser.add_argument("--keep-build-intermediates", action="store_true",
                        help="keep CMake outputs and patched sources after a cold build")
    args = parser.parse_args()
    root = Path(__file__).resolve().parent.parent
    cache_default = Path.home() / "Library/Caches/MiMac/offline-asr"
    cache = Path(os.environ.get("MIMAC_ASR_CACHE", str(cache_default))).expanduser().resolve()
    source_root = Path(os.environ["MIMAC_ASR_SOURCE_ROOT"]).expanduser().resolve() if os.environ.get("MIMAC_ASR_SOURCE_ROOT") else None
    arches = args.arch or ["arm64", "amd64"]
    for arch in dict.fromkeys(arches):
        build_arch(root, arch, cache, source_root, args.jobs, no_prebuilt_cache=args.no_prebuilt_cache,
                   keep_build_intermediates=args.keep_build_intermediates)


if __name__ == "__main__":
    try:
        main()
    except (OSError, RuntimeError, ValueError, subprocess.CalledProcessError) as error:
        print(f"offline ASR build failed: {error}", file=sys.stderr)
        raise SystemExit(1)
