#!/usr/bin/env python3
# [INPUT] Pinned inference sources, runtime dependencies, and the Qwen worker patch.
# [OUTPUT] Architecture-specific OfflineASR bundle resources and build checksums.
# [POS] Offline runtime build and staging. Keep native/offline_asr/CLAUDE.md in sync.
"""Build pinned offline ASR workers and stage them as MyGo platform resources."""
from __future__ import annotations

import argparse
import hashlib
import json
import os
from pathlib import Path
import shutil
import subprocess
import sys
import tarfile
import tempfile
import urllib.request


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


def sherpa_libraries(arch: str, cache: Path) -> Path:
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
    extracted = root / filename.removesuffix(".tar.bz2")
    library_dir = extracted / "lib"
    required = (library_dir / "libsherpa-onnx-c-api.dylib", library_dir / "libonnxruntime.dylib")
    if not all(path.is_file() for path in required):
        root.mkdir(parents=True, exist_ok=True)
        with tarfile.open(archive, "r:bz2") as package:
            members = package.getmembers()
            for member in members:
                item = Path(member.name)
                if item.is_absolute() or ".." in item.parts:
                    raise RuntimeError("unsafe path in pinned Sherpa release archive")
            package.extractall(root)
    if not all(path.is_file() for path in required):
        raise RuntimeError(f"pinned Sherpa release is missing required libraries under {library_dir}")
    return library_dir


def download_ort_licenses(cache: Path) -> list[tuple[Path, str]]:
    target = cache / "licenses/onnxruntime-1.28.2"
    target.mkdir(parents=True, exist_ok=True)
    result = []
    for name, expected in ORT_LICENSES.items():
        path = target / name
        if not path.is_file():
            url = f"https://raw.githubusercontent.com/microsoft/onnxruntime/v1.28.2/{name}"
            print("Downloading pinned ONNX Runtime notice:", url, flush=True)
            urllib.request.urlretrieve(url, path)
        actual = sha256(path)
        if actual != expected:
            raise RuntimeError(f"ONNX Runtime {name} checksum mismatch ({actual})")
        result.append((path, f"onnxruntime-{name.lower()}"))
    return result


def patched_speech_source(source_path: Path, patch_path: Path, cache: Path) -> tuple[Path, str, str]:
    patch_hash = sha256(patch_path)
    target = cache / "patched-sources" / f"speech.cpp-{patch_hash[:16]}"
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
    patched_files = ["src/api/speech.cpp", "tools/worker/worker.cpp"]
    changed = run(git + ["status", "--porcelain", "--untracked-files=all", "--ignore-submodules=none"], capture=True).splitlines()
    if [line[3:] for line in changed] != patched_files:
        raise RuntimeError("cached speech.cpp build copy differs from its worker watchdog and opt-in Qwen timing patch")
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

    target_arch = "x86_64" if arch == "amd64" else "arm64"
    run(["cmake", "-S", str(src), "-B", str(build), "-G", "Ninja",
         "-DCMAKE_BUILD_TYPE=Release", f"-DCMAKE_OSX_ARCHITECTURES={target_arch}",
         "-DCMAKE_OSX_DEPLOYMENT_TARGET=14.2", *extra])


def copy_licenses(destination: Path, sources: list[tuple[Path, str]]) -> list[dict[str, str]]:
    licenses = destination / "licenses"
    licenses.mkdir(parents=True, exist_ok=True)
    index = []
    for source_path, name in sources:
        if not source_path.is_file():
            raise RuntimeError(f"required offline-ASR license or notice is missing: {source_path}")
        shutil.copy2(source_path, licenses / name)
        index.append({"file": f"licenses/{name}", "source": source_path.name})
    return index


def build_arch(root: Path, arch: str, cache: Path, source_root: Path | None, jobs: int) -> None:
    speech = source("speech.cpp", cache, source_root)
    speech_patch = root / "native/offline_asr/speech-host-watchdog.patch"
    if not speech_patch.is_file():
        raise RuntimeError(f"missing pinned speech.cpp orphan-watchdog patch: {speech_patch}")
    speech_build_source, speech_patch_hash, speech_source_tree = patched_speech_source(speech, speech_patch, cache)
    whisper = source("whisper.cpp", cache, source_root)
    sherpa = source("sherpa-onnx", cache, source_root)
    ggml_revision = revision(speech / "ggml")
    if ggml_revision != PINS["speech.cpp/ggml"][1]:
        raise RuntimeError(f"speech.cpp ggml submodule is {ggml_revision}; expected {PINS['speech.cpp/ggml'][1]}")

    build_root = cache / "build" / arch
    sherpa_lib = sherpa_libraries(arch, cache)

    worker_build = build_root / "worker"
    configure(root / "native/offline_asr", worker_build, arch, [
        f"-DSHERPA_SOURCE_DIR={sherpa}", f"-DSHERPA_LIBRARY_DIR={sherpa_lib}",
        f"-DWHISPER_SOURCE_DIR={whisper}", "-DWHISPER_BUILD_TESTS=OFF",
        "-DWHISPER_BUILD_EXAMPLES=OFF", "-DWHISPER_BUILD_SERVER=OFF",
        "-DWHISPER_BUILD_BENCHMARKS=OFF", "-DWHISPER_FFMPEG=OFF", "-DWHISPER_CURL=OFF", "-DGGML_NATIVE=OFF",
        f"-DGGML_METAL={'ON' if arch == 'arm64' else 'OFF'}",
        f"-DGGML_METAL_EMBED_LIBRARY={'ON' if arch == 'arm64' else 'OFF'}",
    ])
    run(["cmake", "--build", str(worker_build), "--target", "mimac-offline-asr-worker", "--parallel", str(jobs)])

    # CMake caches the source directory in CMAKE_HOME_DIRECTORY. Keep a separate cache for each patch variant
    # so an existing build cannot silently retain or reject a different patched source tree.
    speech_build = build_root / f"speech-{speech_patch_hash[:16]}"
    configure(speech_build_source, speech_build, arch, [
        "-DBUILD_SHARED_LIBS=OFF", "-DGGML_NATIVE=OFF",
        f"-DGGML_METAL={'ON' if arch == 'arm64' else 'OFF'}",
        f"-DGGML_METAL_EMBED_LIBRARY={'ON' if arch == 'arm64' else 'OFF'}",
    ])
    run(["cmake", "--build", str(speech_build), "--target", "speech-cli", "--parallel", str(jobs)])

    destination = root / "resources" / f"darwin-{arch}" / "OfflineASR"
    if destination.exists():
        shutil.rmtree(destination)
    (destination / "lib").mkdir(parents=True, exist_ok=True)
    shutil.copy2(worker_build / "mimac-offline-asr-worker", destination / "mimac-offline-asr-worker")
    shutil.copy2(speech_build / "speech", destination / "speech")

    dylibs = [sherpa_lib / "libsherpa-onnx-c-api.dylib", sherpa_lib / "libonnxruntime.dylib"]
    if any(not path.is_file() for path in dylibs):
        raise RuntimeError(f"missing required Sherpa/ONNX Runtime dylibs in {sherpa_lib}")
    for dylib in dylibs:
        shutil.copy2(dylib, destination / "lib" / dylib.name, follow_symlinks=True)

    packaged_libs = sorted((destination / "lib").glob("*.dylib"))
    worker = destination / "mimac-offline-asr-worker"

    license_sources = [
        (speech / "LICENSE", "speech.cpp-MIT.txt"),
        (speech / "ggml/LICENSE", "speech.cpp-ggml-MIT.txt"),
        (speech / "vendor/cpp-httplib/LICENSE", "cpp-httplib-MIT.txt"),
        (speech / "vendor/miniaudio/LICENSE", "miniaudio-MIT.txt"),
        (whisper / "LICENSE", "whisper.cpp-MIT.txt"),
        (sherpa / "LICENSE", "sherpa-onnx-Apache-2.0.txt"),
    ]
    license_sources.extend(download_ort_licenses(cache))
    license_index = copy_licenses(destination, license_sources)

    native_arch = "x86_64" if arch == "amd64" else "arm64"
    for binary in [worker, destination / "speech", *packaged_libs]:
        run(["/usr/bin/lipo", str(binary), "-verify_arch", native_arch])

    files = {}
    for path in sorted(p for p in destination.rglob("*") if p.is_file() and p.name not in ("manifest.json", "SHA256SUMS.pre-sign")):
        files[path.relative_to(destination).as_posix()] = hashlib.sha256(path.read_bytes()).hexdigest()
    manifest = {
        "manifest_version": 1, "protocol_version": 3, "architecture": arch,
        "workers": {"qwen": "speech", "native": "mimac-offline-asr-worker"},
        "source_revisions": {key: value[1] for key, value in PINS.items()},
        "patches": {"speech-host-watchdog.patch": speech_patch_hash},
        "patched_source_trees": {"speech.cpp": speech_source_tree},
        "onnxruntime_version": "1.28.2", "checksum_scope": "pre-sign staged files",
        "licenses": license_index, "files": files,
    }
    manifest_path = destination / "manifest.json"
    manifest_path.write_text(json.dumps(manifest, indent=2, sort_keys=True) + "\n")
    checksums = ["# SHA-256 checksums of pre-sign staged files; MyGo may update Mach-O signatures."]
    checksums.extend(f"{value}  {name}" for name, value in files.items())
    checksums.append(f"{hashlib.sha256(manifest_path.read_bytes()).hexdigest()}  manifest.json")
    (destination / "SHA256SUMS.pre-sign").write_text("\n".join(checksums) + "\n")
    print(json.dumps({"staged": str(destination), "file_count": len(files),
                      "dylibs": [path.name for path in packaged_libs]}, indent=2), flush=True)



def main() -> None:
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--arch", choices=("arm64", "amd64"), action="append",
                        help="architecture(s) to build; default builds both")
    parser.add_argument("--jobs", type=int, default=min(8, os.cpu_count() or 4))
    args = parser.parse_args()
    root = Path(__file__).resolve().parent.parent
    cache_default = Path.home() / "Library/Caches/MiMac/offline-asr"
    cache = Path(os.environ.get("MIMAC_ASR_CACHE", str(cache_default))).expanduser().resolve()
    source_root = Path(os.environ["MIMAC_ASR_SOURCE_ROOT"]).expanduser().resolve() if os.environ.get("MIMAC_ASR_SOURCE_ROOT") else None
    arches = args.arch or ["arm64", "amd64"]
    for arch in dict.fromkeys(arches):
        build_arch(root, arch, cache, source_root, args.jobs)


if __name__ == "__main__":
    try:
        main()
    except (OSError, RuntimeError, subprocess.CalledProcessError) as error:
        print(f"offline ASR build failed: {error}", file=sys.stderr)
        raise SystemExit(1)
