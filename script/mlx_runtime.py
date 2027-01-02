# [INPUT] The reviewed offline arm64 runtime and its matched local Qwen weights.
# [OUTPUT] Build input and sealed file identities shared by Dev and acceptance.
# [POS] Optional Dev resources. No installers, subprocess discovery or network.
"""Bind one exact Python 3.12 / MLX 0.33 macOS 15 payload to local Dev builds."""
import hashlib
import json
import os
from pathlib import Path
import shutil
import subprocess
import re
from pathlib import PurePosixPath


DIRECTORY = "OfflineMLX"
# Root of the ordered path -> file SHA-256 map, including signed native code,
# stdlib, local packages, licenses, Metal library, tokenizer and weights.
PAYLOAD_SHA256 = "c18c6c652b93f98d821a6425237a40a9875c37cc3dbec5689d7ea777ab23c57a"


def verified_files(folder):
    if folder.is_symlink() or not folder.is_dir() or not os.access(folder / "bin/python", os.X_OK):
        raise ValueError("missing or redirected MLX runtime")
    files = {}
    for path in folder.rglob("*"):
        if path.is_symlink():
            raise ValueError("MLX runtime contains a symlink")
        if path.is_dir():
            continue
        if not path.is_file():
            raise ValueError("invalid MLX resource")
        with path.open("rb") as stream:
            files[path.relative_to(folder).as_posix()] = hashlib.file_digest(stream, "sha256").hexdigest()
    encoded = json.dumps(files, sort_keys=True, separators=(",", ":")).encode()
    if hashlib.sha256(encoded).hexdigest() != PAYLOAD_SHA256:
        raise ValueError("MLX runtime does not match the pinned payload")
    return files


DRAFT = "OfflineDraft"
DRAFT_FILES = {
    "config.json": "de349d2f8494363a3a3641ca6554a3841e001f769de089974a5349c9580931da",
    "model.safetensors": "bbfc427b9e57cb3663d23ab796d05ca82070bbdfe4c42dc9a5813430a0ace219",
}


LARGE = "OfflineMLXLarge"
LARGE_DRAFT = "OfflineDraftLarge"
LARGE_FILES = {
    "chat_template.json": "75a8cfca24f00de72d796fbfed6858fc9614ef3dabd8696684cc3bc03a9c58ff",
    "config.json": "1b76b3b6c655fc54595da025f7a96474ad9fa86363303fbdd61a7d8483ccfaf7",
    "generation_config.json": "1da527824d81e07118facff437e03f2e24a23311e3bdeb2368973fe77e5f275c",
    "merges.txt": "8831e4f1a044471340f7c0a83d7bd71306a5b867e95fd870f74d0c5308a904d5",
    "model.safetensors": "bf304b009cc7eca79283056f787b44c952d24ac22cec787b39732bba3c23c13c",
    "model.safetensors.index.json": "0a5d0ec11188602242ff81a9969883d0fdeb98cd5d85cd1413089d897c201af5",
    "preprocessor_config.json": "45e120a4eda2c20c5d7f2ea9354e63536bf35e27aa573fb7cdf78017b378770d",
    "tokenizer_config.json": "4942d005604266809309cabc9f4e9cb89ce855d59b14681fdc0e1cc62ea26c4c",
    "vocab.json": "ca10d7e9fb3ed18575dd1e277a2579c16d108e32f27439684afa0e10b1440910"
}
LARGE_DRAFT_FILES = {
    "config.json": "890b34fd509f74fa8aeceaaea921d5d9a7110f177b75185aa54d4edb9f6af4e1",
    "model.safetensors": "00c32b078e3613073c0437e69519eb7811cbf97fcbd0066d05d62be7273670b8"
}
VAD = "OfflineVAD"
VAD_FILES = {
    "config.json": "9fe1befb9692a0d4135adadc33f8075ef6d350bd2391b88d750f2c233f97fa0b",
    "model.safetensors": "65b6c5f0293cbc44d109e58bef78b474d9c65dedbee814cf0b90ef5f0d9150ff",
}
OPTIONAL = {VAD: "offline_vad", DRAFT: "offline_draft", LARGE: "offline_mlx_large", LARGE_DRAFT: "offline_draft_large"}

PREVIEW_PROFILE = "offline-mlx-0.6b"
PREVIEW_DIRECTORIES = (DIRECTORY, DRAFT, VAD)
PREVIEW_STAGE_RELATIVE = Path(".mygo/offline-mlx-payload")
RUNTIME_PREVIEW_PROFILE = "mlx-runtime-only"
RUNTIME_MANIFEST_DIRECTORY = "OfflineMLXRuntimeManifest"
RUNTIME_MANIFEST_NAME = "manifest.json"
RUNTIME_STAGE_RELATIVE = Path(".mygo/offline-mlx-runtime-payload")
LICENSE_DIRECTORY = "OfflineMLXLicenses"
LICENSE_MANIFEST_SHA256 = "9c3ed0a5956073375c6b2c0f5c7a4ad04e5f78610a91c198c764cf09a7896ae8"
LICENSE_GITATTRIBUTES_SHA256 = "a93ea98455bcb95e48b41f32d6446439a581754f2c110bbb070ce75c5c859f3c"
RUNTIME_OMITTED_ARTIFACT_ROOTS = ("OfflineMLX/model", DRAFT, VAD)


def optional_files(resources):
    pairs = {VAD: VAD_FILES, DRAFT: DRAFT_FILES, LARGE: LARGE_FILES, LARGE_DRAFT: LARGE_DRAFT_FILES}
    if os.path.lexists(resources / LARGE_DRAFT) and not os.path.lexists(resources / LARGE):
        raise ValueError("large draft requires the matching ASR model")
    for directory, expected in pairs.items():
        folder = resources / directory
        if not os.path.lexists(folder):
            continue
        if folder.is_symlink() or not folder.is_dir() or {p.name for p in folder.iterdir()} != expected.keys():
            raise ValueError(f"unexpected {directory} resources")
        for name, digest in expected.items():
            path = folder / name
            if path.is_symlink() or not path.is_file():
                raise ValueError(f"redirected {directory} resource")
            with path.open("rb") as stream:
                if hashlib.file_digest(stream, "sha256").hexdigest() != digest:
                    raise ValueError(f"{directory} checksum mismatch")
        yield folder, {f"Resources/{directory}/{name}": sha for name, sha in expected.items()}


def add_dev_resources(config, arch, license_destination=None, *, runtime_only=False):
    if arch != "arm64":
        if runtime_only:
            raise ValueError("the MLX runtime-only Dev profile requires arm64")
        return False
    resources = Path.home() / "Library/Developer/MiMac"
    folder = resources / DIRECTORY
    if not os.path.lexists(folder):
        if runtime_only:
            raise ValueError("requested MLX runtime-only Dev input is missing")
        if any(os.path.lexists(resources / name) for name in OPTIONAL):
            raise ValueError("model resources require the matching MLX runtime")
        return False
    if runtime_only:
        project_root = Path(__file__).resolve().parents[1]
        destination = project_root / RUNTIME_STAGE_RELATIVE
        if os.path.lexists(destination):
            verify_runtime_preview_payload(destination, arch)
        else:
            stage_runtime_preview_payload(resources, destination, arch)
        license_source = project_root / LICENSE_DIRECTORY
        license_destination = destination / LICENSE_DIRECTORY
        staged_licenses = stage_preview_licenses(license_source, license_destination, resources, development=True)
        config["resources"].extend(str(destination / name)
                                   for name in (DIRECTORY, RUNTIME_MANIFEST_DIRECTORY))
        config["resources"].append(str(staged_licenses))
        return True
    verified_files(folder)
    config["resources"].extend([str(folder)] + [str(d) for d, _ in optional_files(resources)])
    license_source = Path(__file__).resolve().parents[1] / LICENSE_DIRECTORY
    if license_destination is None:
        license_destination = (license_source.parent / ".mygo"
                               / f"offline-mlx-licenses-{LICENSE_MANIFEST_SHA256[:12]}" / LICENSE_DIRECTORY)
    staged_licenses = stage_preview_licenses(license_source, license_destination, resources, development=True)
    config["resources"].append(str(staged_licenses))
    return True


def preview_resource_paths() -> list[str]:
    return [(PREVIEW_STAGE_RELATIVE / name).as_posix() for name in (*PREVIEW_DIRECTORIES, LICENSE_DIRECTORY)]


def runtime_preview_resource_paths() -> list[str]:
    return [(RUNTIME_STAGE_RELATIVE / name).as_posix()
            for name in (DIRECTORY, RUNTIME_MANIFEST_DIRECTORY, LICENSE_DIRECTORY)]


def _file_map_sha256(files):
    return hashlib.sha256(json.dumps(files, sort_keys=True, separators=(",", ":")).encode()).hexdigest()


def _runtime_manifest(resources):
    directory = Path(resources) / RUNTIME_MANIFEST_DIRECTORY
    manifest_path = directory / RUNTIME_MANIFEST_NAME
    if (directory.is_symlink() or not directory.is_dir()
            or {item.name for item in directory.iterdir()} != {RUNTIME_MANIFEST_NAME}
            or manifest_path.is_symlink() or not manifest_path.is_file()):
        raise ValueError("missing or redirected MLX runtime manifest")
    try:
        manifest = json.loads(manifest_path.read_bytes())
    except (UnicodeDecodeError, json.JSONDecodeError) as error:
        raise ValueError("invalid MLX runtime manifest") from error
    if (not isinstance(manifest, dict)
            or set(manifest) != {"schema_version", "profile", "source_payload_sha256", "source_files"}
            or manifest.get("schema_version") != 1
            or manifest.get("profile") != RUNTIME_PREVIEW_PROFILE
            or manifest.get("source_payload_sha256") != PAYLOAD_SHA256):
        raise ValueError("MLX runtime manifest identity mismatch")
    source_files = manifest.get("source_files")
    if not isinstance(source_files, dict) or not source_files:
        raise ValueError("invalid MLX runtime source file manifest")
    for name, digest in source_files.items():
        relative = PurePosixPath(name) if isinstance(name, str) else None
        if (relative is None or not name or "\\" in name or relative.is_absolute()
                or relative.as_posix() != name or any(part in {"", ".", ".."} for part in relative.parts)
                or not isinstance(digest, str) or not re.fullmatch(r"[0-9a-f]{64}", digest)):
            raise ValueError("invalid MLX runtime source file manifest")
    if _file_map_sha256(source_files) != PAYLOAD_SHA256:
        raise ValueError("MLX runtime manifest does not match the pinned source payload")
    model_files = [name for name in source_files if name.startswith("model/")]
    runtime_files = {name: digest for name, digest in source_files.items() if not name.startswith("model/")}
    if not model_files or "bin/python" not in runtime_files:
        raise ValueError("MLX runtime manifest is missing its model or interpreter identity")
    return manifest, runtime_files


def verify_runtime_preview_payload(resources, arch):
    """Verify the signed runtime profile, bound to a full-payload source manifest."""
    resources = Path(resources)
    if arch != "arm64":
        raise ValueError("the MLX runtime-only profile requires arm64")
    if resources.is_symlink() or not resources.is_dir():
        raise ValueError("missing or redirected MLX runtime-only resources")
    present = {name for name in (DIRECTORY, *OPTIONAL, RUNTIME_MANIFEST_DIRECTORY) if os.path.lexists(resources / name)}
    expected = {DIRECTORY, RUNTIME_MANIFEST_DIRECTORY}
    if present != expected:
        missing = sorted(expected - present)
        extra = sorted(present - expected)
        raise ValueError(f"MLX runtime-only resources differ from the fixed profile (missing={missing}, extra={extra})")
    _, expected_files = _runtime_manifest(resources)
    folder = resources / DIRECTORY
    if folder.is_symlink() or not folder.is_dir() or not os.access(folder / "bin/python", os.X_OK):
        raise ValueError("missing or redirected MLX runtime")
    if os.path.lexists(folder / "model"):
        raise ValueError("MLX runtime-only profile must not contain model weights")
    actual_files = {}
    for path in folder.rglob("*"):
        if path.is_symlink():
            raise ValueError("MLX runtime-only payload contains a symlink")
        if path.is_dir():
            continue
        if not path.is_file():
            raise ValueError("invalid MLX runtime-only resource")
        with path.open("rb") as stream:
            actual_files[path.relative_to(folder).as_posix()] = hashlib.file_digest(stream, "sha256").hexdigest()
    if actual_files.keys() != expected_files.keys():
        raise ValueError("MLX runtime-only files differ from the pinned source manifest")
    for name, digest in actual_files.items():
        if expected_files[name] != digest:
            raise ValueError(f"MLX runtime-only checksum mismatch: {name}")
    manifest_path = resources / RUNTIME_MANIFEST_DIRECTORY / RUNTIME_MANIFEST_NAME
    manifest_digest = hashlib.sha256(manifest_path.read_bytes()).hexdigest()
    return {
        **{f"Resources/{DIRECTORY}/{name}": digest for name, digest in actual_files.items()},
        f"Resources/{RUNTIME_MANIFEST_DIRECTORY}/{RUNTIME_MANIFEST_NAME}": manifest_digest,
    }


def stage_runtime_preview_payload(source, destination, arch):
    """Verify the full local input, then stage only its signed runtime and hash manifest."""
    source = Path(source)
    destination = Path(destination)
    if source.is_symlink() or not source.is_dir():
        raise ValueError("missing or redirected offline MLX payload root")
    if arch != "arm64":
        raise ValueError("the MLX runtime-only profile requires arm64")
    full_files = verified_files(source / DIRECTORY)
    if os.path.lexists(destination):
        raise ValueError("offline MLX runtime staging destination already exists")
    destination.parent.mkdir(parents=True, exist_ok=True)
    try:
        def ignore_model(directory, names):
            if Path(directory) == source / DIRECTORY:
                return {"model"} if "model" in names else set()
            return set()

        shutil.copytree(source / DIRECTORY, destination / DIRECTORY, symlinks=True, ignore=ignore_model)
        manifest_directory = destination / RUNTIME_MANIFEST_DIRECTORY
        manifest_directory.mkdir()
        manifest = {
            "schema_version": 1,
            "profile": RUNTIME_PREVIEW_PROFILE,
            "source_payload_sha256": PAYLOAD_SHA256,
            "source_files": full_files,
        }
        (manifest_directory / RUNTIME_MANIFEST_NAME).write_text(
            json.dumps(manifest, sort_keys=True, separators=(",", ":")) + "\n", encoding="utf-8"
        )
        verify_runtime_preview_payload(destination, arch)
    except BaseException:
        shutil.rmtree(destination, ignore_errors=True)
        raise
    return destination


def verify_preview_payload(resources, arch):
    """Verify the exact small MLX release profile, without accepting large-model extras."""
    resources = Path(resources)
    if arch != "arm64":
        raise ValueError("the offline-mlx-0.6b profile requires arm64")
    present = {name for name in (DIRECTORY, *OPTIONAL) if os.path.lexists(resources / name)}
    expected = set(PREVIEW_DIRECTORIES)
    if present != expected:
        missing = sorted(expected - present)
        extra = sorted(present - expected)
        raise ValueError(f"offline-mlx-0.6b resources differ from the fixed profile (missing={missing}, extra={extra})")
    runtime = verified_files(resources / DIRECTORY)
    files = {f"Resources/{DIRECTORY}/{name}": digest for name, digest in runtime.items()}
    for folder, additional in optional_files(resources):
        if folder.name in expected:
            files.update(additional)
    if not any(name.startswith(f"Resources/{DRAFT}/") for name in files):
        raise ValueError("offline-mlx-0.6b requires its matched OfflineDraft")
    if not any(name.startswith(f"Resources/{VAD}/") for name in files):
        raise ValueError("offline-mlx-0.6b requires its matched OfflineVAD")
    return files


def stage_preview_payload(source, destination, arch):
    """Copy only the pinned 0.6B payload into a fresh, ignored build staging directory."""
    source = Path(source)
    destination = Path(destination)
    if source.is_symlink() or not source.is_dir():
        raise ValueError("missing or redirected offline MLX payload root")
    verify_preview_payload(source, arch)
    if os.path.lexists(destination):
        raise ValueError("offline MLX staging destination already exists")
    destination.parent.mkdir(parents=True, exist_ok=True)
    try:
        for name in PREVIEW_DIRECTORIES:
            shutil.copytree(source / name, destination / name, symlinks=True)
        verify_preview_payload(destination, arch)
    except BaseException:
        shutil.rmtree(destination, ignore_errors=True)
        raise
    return destination


def verify_license_bundle(directory, artifact_root, *, source_only=False, development=False,
                          allow_omitted_artifact_roots=()):
    """Verify the pinned provenance manifest, all declared notices and their payload links."""
    directory = Path(directory)
    artifact_root = Path(artifact_root)
    if directory.is_symlink() or not directory.is_dir():
        raise ValueError("missing or redirected OfflineMLXLicenses directory")
    manifest_path = directory / "manifest.json"
    if manifest_path.is_symlink() or not manifest_path.is_file():
        raise ValueError("missing or redirected OfflineMLX license manifest")
    manifest_bytes = manifest_path.read_bytes()
    manifest_digest = hashlib.sha256(manifest_bytes).hexdigest()
    if manifest_digest != LICENSE_MANIFEST_SHA256:
        raise ValueError("OfflineMLX license manifest does not match the pinned revision")
    try:
        manifest = json.loads(manifest_bytes)
    except (UnicodeDecodeError, json.JSONDecodeError) as error:
        raise ValueError("invalid OfflineMLX license manifest") from error
    if (not isinstance(manifest, dict) or manifest.get("schema_version") != 1
            or manifest.get("architecture") != "arm64"):
        raise ValueError("OfflineMLX license manifest identity mismatch")
    license_files = manifest.get("license_files")
    entries = manifest.get("entries")
    if not isinstance(license_files, dict) or not license_files or not isinstance(entries, list) or not entries:
        raise ValueError("OfflineMLX license manifest has no declared files or entries")

    def relative_path(value, label):
        if not isinstance(value, str) or not value or "\\" in value:
            raise ValueError(f"invalid {label} path")
        relative = PurePosixPath(value)
        if relative.is_absolute() or relative.as_posix() != value or any(part in {"", ".", ".."} for part in relative.parts):
            raise ValueError(f"unsafe {label} path: {value}")
        return relative

    expected = {"manifest.json": manifest_digest}
    for name, digest in license_files.items():
        relative = relative_path(name, "license")
        if not isinstance(digest, str) or not re.fullmatch(r"[0-9a-f]{64}", digest):
            raise ValueError(f"invalid OfflineMLX license hash: {name}")
        path = directory.joinpath(*relative.parts)
        if path.is_symlink() or not path.is_file():
            raise ValueError(f"missing or redirected OfflineMLX license file: {name}")
        actual = hashlib.sha256(path.read_bytes()).hexdigest()
        if actual != digest:
            raise ValueError(f"OfflineMLX license checksum mismatch: {name}")
        expected[name] = digest

    required_entry_keys = {"id", "group", "name", "version", "spdx", "source_url", "source_revision", "license_files"}
    entry_ids = set()
    referenced_licenses = set()
    artifact_pairs = set()
    expected_artifact_paths = set()
    for entry in entries:
        if not isinstance(entry, dict) or not required_entry_keys <= set(entry):
            raise ValueError("invalid OfflineMLX license entry")
        if (entry["group"] not in {"weights", "runtime", "dependency"}
                or not all(isinstance(entry[key], str) and entry[key].strip()
                           for key in ("id", "name", "version", "spdx", "source_url", "source_revision"))
                or entry["id"] in entry_ids):
            raise ValueError("invalid or duplicate OfflineMLX license identity")
        entry_ids.add(entry["id"])
        names = entry["license_files"]
        if not isinstance(names, list) or not names:
            raise ValueError("OfflineMLX license entry has no license files")
        for name in names:
            relative_path(name, "license")
            if name not in license_files:
                raise ValueError(f"OfflineMLX license entry references an undeclared file: {name}")
            referenced_licenses.add(name)
        artifacts = entry.get("artifacts", [])
        if not isinstance(artifacts, list):
            raise ValueError("invalid OfflineMLX payload artifact list")
        for artifact in artifacts:
            if (not isinstance(artifact, dict) or set(artifact) != {"path", "sha256"}
                    or not isinstance(artifact["sha256"], str)
                    or not re.fullmatch(r"[0-9a-f]{64}", artifact["sha256"])):
                raise ValueError("invalid OfflineMLX payload artifact record")
            path = relative_path(artifact["path"], "artifact")
            key = (artifact["path"], artifact["sha256"])
            if key in artifact_pairs:
                raise ValueError("duplicate OfflineMLX payload artifact record")
            artifact_pairs.add(key)
            # A Dev install can omit a whole optional model. If present it
            # must match, including its own optional_files() fingerprint.
            if (development and path.parts[0] in (DRAFT, VAD)
                    and not os.path.lexists(artifact_root / path.parts[0])):
                continue
            omitted = any(path.as_posix() == root or path.as_posix().startswith(root + "/")
                          for root in allow_omitted_artifact_roots)
            if omitted:
                if os.path.lexists(artifact_root.joinpath(*path.parts)):
                    artifact_path = artifact["path"]
                    raise ValueError(f"unexpected omitted OfflineMLX payload artifact: {artifact_path}")
                continue
            expected_artifact_paths.add(artifact["path"])
            target = artifact_root.joinpath(*path.parts)
            if target.is_symlink() or not target.is_file():
                raise ValueError(f"missing or redirected OfflineMLX payload artifact: {artifact['path']}")
            with target.open("rb") as stream:
                digest = hashlib.file_digest(stream, "sha256").hexdigest()
            if digest != artifact["sha256"]:
                raise ValueError(f"OfflineMLX payload artifact hash mismatch: {artifact['path']}")
    if referenced_licenses != set(license_files):
        raise ValueError("OfflineMLX license manifest has unreferenced license texts")
    actual_artifact_paths = set()
    for directory_name in ("OfflineMLX/model", DRAFT, VAD):
        model_root = artifact_root / directory_name
        if not os.path.lexists(model_root):
            continue
        if model_root.is_symlink() or not model_root.is_dir():
            raise ValueError(f"redirected OfflineMLX payload artifact directory: {directory_name}")
        for path in model_root.rglob("*"):
            if path.is_symlink():
                raise ValueError("OfflineMLX model payload contains a symlink")
            if path.is_file():
                actual_artifact_paths.add(path.relative_to(artifact_root).as_posix())
    if not expected_artifact_paths <= actual_artifact_paths:
        raise ValueError("OfflineMLX license manifest references a missing model artifact")
    if not development and any(os.path.lexists(artifact_root / name) for name in (LARGE, LARGE_DRAFT)):
        raise ValueError("OfflineMLX Large payloads do not have a pinned license manifest")

    actual_files = set()
    for path in directory.rglob("*"):
        if path.is_symlink():
            raise ValueError("OfflineMLX license bundle contains a symlink")
        if path.is_file():
            actual_files.add(path.relative_to(directory).as_posix())
    allowed = set(expected)
    if source_only:
        for name in ("README.md", ".gitattributes"):
            metadata = directory / name
            if metadata.is_symlink() or not metadata.is_file():
                raise ValueError(f"missing OfflineMLX license source metadata: {name}")
            allowed.add(name)
        attributes = hashlib.sha256((directory / ".gitattributes").read_bytes()).hexdigest()
        if attributes != LICENSE_GITATTRIBUTES_SHA256:
            raise ValueError("OfflineMLX license source attributes differ from the pinned metadata")
    if actual_files != allowed:
        raise ValueError("OfflineMLX license files differ from the pinned manifest")
    return {
        "manifest_sha256": manifest_digest,
        "files": len(expected),
        "sha256": {f"Resources/{LICENSE_DIRECTORY}/{name}": digest for name, digest in expected.items()},
    }


def stage_preview_licenses(source, destination, artifact_root, *, development=False):
    """Stage only the fixed license manifest and its declared texts, excluding source README."""
    source = Path(source)
    destination = Path(destination)
    source_receipt = verify_license_bundle(source, artifact_root, source_only=True, development=development)
    if os.path.lexists(destination):
        staged_receipt = verify_license_bundle(destination, artifact_root, development=development)
        if staged_receipt != source_receipt:
            raise ValueError("existing OfflineMLX license staging differs from its source")
        return destination
    destination.mkdir(parents=True)
    try:
        shutil.copy2(source / "manifest.json", destination / "manifest.json")
        manifest = json.loads((source / "manifest.json").read_text(encoding="utf-8"))
        for name in manifest["license_files"]:
            relative = PurePosixPath(name)
            target = destination.joinpath(*relative.parts)
            target.parent.mkdir(parents=True, exist_ok=True)
            shutil.copy2(source.joinpath(*relative.parts), target)
        staged_receipt = verify_license_bundle(destination, artifact_root, development=development)
        if staged_receipt != source_receipt:
            raise ValueError("OfflineMLX staged license receipt differs from its source")
    except BaseException:
        shutil.rmtree(destination, ignore_errors=True)
        raise
    return destination


def verify_mlx_code(resources, arch):
    """Check the arm64 slices and nested code signatures for the pinned Python runtime."""
    root = Path(resources) / DIRECTORY
    if arch != "arm64":
        raise ValueError("MLX runtime requires arm64")
    candidates = {root / "bin/python"}
    candidates.update(path for path in root.rglob("*") if path.is_file() and path.suffix.lower() in {".so", ".dylib"})
    code_files = sorted(candidates, key=lambda path: path.relative_to(root).as_posix())
    for path in code_files:
        if path.is_symlink() or not path.is_file():
            raise ValueError("MLX runtime contains redirected native code")
        subprocess.run(["/usr/bin/lipo", str(path), "-verify_arch", "arm64"], check=True)
        subprocess.run(["/usr/bin/codesign", "--verify", "--strict", str(path)], check=True)
    return [path.relative_to(root).as_posix() for path in code_files]


def bundle_files(resources, arch, development, offline_mlx_profile=None):
    files, _, _ = verify_bundle(resources, arch, development, offline_mlx_profile)
    return files


def verify_bundle(resources, arch, development, offline_mlx_profile=None):
    """Return the file map, license receipt and code inventory from a single verification."""
    folder = resources / DIRECTORY
    if development and offline_mlx_profile not in (None, RUNTIME_PREVIEW_PROFILE):
        raise ValueError("Preview MLX profile cannot be selected for a Dev bundle")
    if offline_mlx_profile is not None:
        if offline_mlx_profile == PREVIEW_PROFILE:
            files = verify_preview_payload(resources, arch)
            omitted_artifact_roots = ()
        elif offline_mlx_profile == RUNTIME_PREVIEW_PROFILE:
            files = verify_runtime_preview_payload(resources, arch)
            omitted_artifact_roots = RUNTIME_OMITTED_ARTIFACT_ROOTS
        else:
            raise ValueError("unsupported offline MLX Preview profile")
    elif not os.path.lexists(folder):
        if any(os.path.lexists(resources / name) for name in OPTIONAL) or os.path.lexists(resources / LICENSE_DIRECTORY):
            raise ValueError("model resources require the matching MLX runtime")
        return {}, None, []
    else:
        if not development or arch != "arm64":
            raise ValueError("development MLX resources outside the arm64 Dev lane")
        files = {f"Resources/{DIRECTORY}/{k}": v for k, v in verified_files(folder).items()}
        for _, additional in optional_files(resources):
            files.update(additional)
        omitted_artifact_roots = ()
    code = verify_mlx_code(resources, arch)
    licenses = verify_license_bundle(resources / LICENSE_DIRECTORY, resources, development=development,
                                     allow_omitted_artifact_roots=omitted_artifact_roots)
    files.update(licenses["sha256"])
    return files, licenses, code
