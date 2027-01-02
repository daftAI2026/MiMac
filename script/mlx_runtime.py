# [INPUT] The reviewed offline arm64 runtime and its matched local Qwen weights.
# [OUTPUT] Build input and sealed file identities shared by Dev and acceptance.
# [POS] Optional Dev resources. No installers, subprocess discovery or network.
"""Bind one exact Python 3.12 / MLX 0.33 macOS 15 payload to local Dev builds."""
import hashlib
import json
import os
from pathlib import Path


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


def add_dev_resources(config, arch):
    if arch != "arm64":
        return False
    resources = Path.home() / "Library/Developer/MiMac"
    folder = resources / DIRECTORY
    if not os.path.lexists(folder):
        if any(os.path.lexists(resources / name) for name in OPTIONAL):
            raise ValueError("model resources require the matching MLX runtime")
        return False
    verified_files(folder)
    config["resources"].extend([str(folder)] + [str(d) for d, _ in optional_files(resources)])
    return True


def bundle_files(resources, arch, development):
    folder = resources / DIRECTORY
    if not os.path.lexists(folder):
        if any(os.path.lexists(resources / name) for name in OPTIONAL):
            raise ValueError("model resources require the matching MLX runtime")
        return {}
    if not development or arch != "arm64":
        raise ValueError("development MLX resources outside the arm64 Dev lane")
    files = {f"Resources/{DIRECTORY}/{k}": v for k, v in verified_files(folder).items()}
    for _, additional in optional_files(resources):
        files.update(additional)
    return files
