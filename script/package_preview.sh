#!/usr/bin/env bash
# Build a local, source-identifiable preview from a clean checkout.
set -euo pipefail

root="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
output_root="$HOME/Downloads"
offline_mlx=0
mlx_runtime=0
while [[ "$#" -gt 0 ]]; do
  case "$1" in
    --output)
      [[ "$#" -ge 2 && -n "$2" ]] || { echo "usage: package_preview.sh [--output DIRECTORY] [--offline-mlx | --mlx-runtime]" >&2; exit 2; }
      output_root="$2"
      shift 2
      ;;
    --offline-mlx)
      [[ "$offline_mlx" == 0 ]] || { echo "--offline-mlx may be specified only once" >&2; exit 2; }
      offline_mlx=1
      shift
      ;;
    --mlx-runtime)
      [[ "$mlx_runtime" == 0 ]] || { echo "--mlx-runtime may be specified only once" >&2; exit 2; }
      mlx_runtime=1
      shift
      ;;
    *) echo "usage: package_preview.sh [--output DIRECTORY] [--offline-mlx | --mlx-runtime]; do not pass a build number" >&2; exit 2 ;;
  esac
done
[[ "$offline_mlx" == 0 || "$mlx_runtime" == 0 ]] || { echo "choose one MLX profile" >&2; exit 2; }
packaging_python="${MIMAC_PACKAGING_PYTHON:-python3}"
profile="${MIMAC_PREVIEW_PROFILE:-core-only}"
case "$profile" in
  core-only|siri-glass) ;;
  *) echo "Expected core-only or siri-glass for MIMAC_PREVIEW_PROFILE" >&2; exit 2 ;;
esac
case "$(uname -m)" in
  arm64) arch=arm64 ;;
  x86_64) arch=amd64 ;;
  *) echo "Unsupported macOS architecture" >&2; exit 2 ;;
esac
[[ "$profile" != siri-glass || "$arch" == arm64 ]] || { echo "Siri glass requires arm64" >&2; exit 2; }
if [[ "$offline_mlx" == 1 ]]; then
  [[ "$(uname -s)" == Darwin ]] || { echo "offline MLX Preview requires macOS" >&2; exit 2; }
  [[ "$arch" == arm64 ]] || { echo "offline MLX Preview requires a local arm64 host" >&2; exit 2; }
  [[ "$profile" == core-only ]] || { echo "offline MLX Preview is currently limited to the core-only component profile" >&2; exit 2; }
elif [[ "$mlx_runtime" == 1 ]]; then
  [[ "$(uname -s)" == Darwin ]] || { echo "MLX runtime Preview requires macOS" >&2; exit 2; }
  [[ "$arch" == arm64 ]] || { echo "MLX runtime Preview requires a local arm64 host" >&2; exit 2; }
  [[ "$profile" == core-only ]] || { echo "MLX runtime Preview is currently limited to the core-only component profile" >&2; exit 2; }
fi
if [[ "$offline_mlx" == 1 || "$mlx_runtime" == 1 ]]; then
  [[ -z "${GITHUB_ACTIONS:-}" && ( -z "${CI:-}" || "${CI:-}" == false || "${CI:-}" == 0 ) ]] || {
    if [[ "$offline_mlx" == 1 ]]; then
      echo "offline MLX Preview is local-only and unavailable in CI" >&2
    else
      echo "MLX runtime Preview is local-only and unavailable in CI" >&2
    fi
    exit 2
  }
fi
cd "$root"
[[ -z "$(git status --porcelain)" ]] || { echo "Commit the source changes before packaging" >&2; exit 2; }
revision="$(git rev-parse HEAD)"
"$packaging_python" -c 'import ds_store, mac_alias'
mkdir -p "$output_root"
output_root="$(cd "$output_root" && pwd -P)"
train="$(python3 script/release_naming.py train)"
preview_revision="${MIMAC_PREVIEW_REVISION:-$(python3 script/release_naming.py next-preview-revision "$train" "$output_root")}"
release_identity="$(python3 script/release_naming.py identity "$train" "$preview_revision" --channel preview)"
version="$(python3 script/release_naming.py bundle-version "$release_identity")"
stem="$(python3 script/release_naming.py stem "$arch")"
output_dir="$(python3 script/release_naming.py reserve-preview "$output_root" "$release_identity")"
stage=""
cleanup() {
  if [[ -n "$stage" && -d "$stage/source" ]]; then
    git -C "$root" worktree remove --force "$stage/source"
  fi
  if [[ -n "$stage" ]]; then rm -rf "$stage"; fi
  rmdir "$output_dir" 2>/dev/null || true
}
trap cleanup EXIT
for suffix in dmg json dmg.sha256; do
  [[ ! -e "$output_dir/$stem.$suffix" && ! -L "$output_dir/$stem.$suffix" ]] || {
    echo "Already exists: $output_dir/$stem.$suffix" >&2
    exit 2
  }
done

stage="$(mktemp -d "$output_dir/.mimac-preview.XXXXXX")"
git worktree add --detach "$stage/source" "$revision"
cd "$stage/source"

export GOWORK=off
mygo_revision=""
if [[ -n "${MIMAC_PREVIEW_MYGO_SOURCE:-}" ]]; then
  dependency="$(cd "$MIMAC_PREVIEW_MYGO_SOURCE" && pwd -P)"
  [[ -z "$(git -C "$dependency" status --porcelain)" ]] || { echo "MyGo checkout must be clean" >&2; exit 2; }
  mygo_revision="$(git -C "$dependency" rev-parse HEAD)"
  export GOWORK="$stage/local.go.work"
  python3 - "$GOWORK" "$stage/source" "$dependency" <<'PYWORK'
import json, sys
from pathlib import Path

workspace, source, dependency = sys.argv[1:]
version = next(line.split()[1] for line in (Path(source) / "go.mod").read_text().splitlines() if line.startswith("go "))
paths = "\n".join("  " + json.dumps(path, ensure_ascii=False) for path in (source, dependency))
Path(workspace).write_text(f"go {version}\n\nuse (\n{paths}\n)\n")
PYWORK
fi
export CGO_ENABLED=0

python3 script/release_version.py --train "$train" --source-revision "$revision" --preview-revision "$preview_revision" --output "$stage/version.txt"
offline_mlx_profile=""
if [[ "$offline_mlx" == 1 || "$mlx_runtime" == 1 ]]; then
  if [[ "$offline_mlx" == 1 ]]; then
    offline_mlx_profile="offline-mlx-0.6b"
  else
    offline_mlx_profile="mlx-runtime-only"
  fi
  "$packaging_python" - "$PWD" "$HOME/Library/Developer/MiMac" "$offline_mlx_profile" <<'PYMLX'
import json
import sys
from pathlib import Path

source = Path(sys.argv[1]).resolve()
payload = Path(sys.argv[2])
profile = sys.argv[3]
sys.path.insert(0, str(source / "script"))
import mlx_runtime

if profile not in (mlx_runtime.PREVIEW_PROFILE, mlx_runtime.RUNTIME_PREVIEW_PROFILE):
    raise SystemExit("unsupported offline MLX profile")
if profile == mlx_runtime.PREVIEW_PROFILE:
    staged = source / mlx_runtime.PREVIEW_STAGE_RELATIVE
    mlx_runtime.stage_preview_payload(payload, staged, "arm64")
    license_artifact_root = staged
else:
    staged = source / mlx_runtime.RUNTIME_STAGE_RELATIVE
    mlx_runtime.stage_runtime_preview_payload(payload, staged, "arm64")
    license_artifact_root = payload
license_destination = staged / mlx_runtime.LICENSE_DIRECTORY
mlx_runtime.stage_preview_licenses(source / mlx_runtime.LICENSE_DIRECTORY, license_destination,
                                   license_artifact_root,
                                   development=(profile == mlx_runtime.RUNTIME_PREVIEW_PROFILE))
config_path = source / "mygo.json"
config = json.loads(config_path.read_text(encoding="utf-8"))
paths = (mlx_runtime.preview_resource_paths() if profile == mlx_runtime.PREVIEW_PROFILE
         else mlx_runtime.runtime_preview_resource_paths())
if any(path in config["resources"] for path in paths):
    raise SystemExit("offline MLX resources are already present in the build configuration")
config["resources"].extend(paths)
config_path.write_text(json.dumps(config, indent=2, ensure_ascii=False) + "\n", encoding="utf-8")
PYMLX
fi
MIMAC_OFFLINE_ASR_ARCH="$arch" script/build_native_settings.sh
if [[ "$profile" == siri-glass ]]; then
  script/build_voice_overlay.sh siri-required
else
  script/build_voice_overlay.sh core-only
fi
python3 script/package_audio_component.py --arch "$arch"
go tool mygo build -platform "darwin/$arch" -skip-dmg -skip-notarize
[[ -z "$mygo_revision" || ( "$(git -C "$dependency" rev-parse HEAD)" == "$mygo_revision" && -z "$(git -C "$dependency" status --porcelain)" ) ]]
bundle="$stage/source/dist/darwin-$arch/MiMac.app"
verify_args=("$bundle" --arch "$arch" --revision "$revision"
  --release-identity "$release_identity" --component-profile "$profile" --output "$stage/$stem.json")
if [[ "$offline_mlx" == 1 || "$mlx_runtime" == 1 ]]; then
  verify_args+=(--offline-mlx-profile "$offline_mlx_profile")
fi
python3 script/verify_release.py "${verify_args[@]}"
if [[ -n "$mygo_revision" ]]; then
  python3 - "$stage/$stem.json" "$mygo_revision" <<'PY'
import json, sys
from pathlib import Path

receipt = Path(sys.argv[1])
manifest = json.loads(receipt.read_text())
manifest["mygo_source_revision"] = sys.argv[2]
receipt.write_text(json.dumps(manifest, indent=2) + "\n")
PY
fi
"$packaging_python" script/package_dmg.py "$bundle" --output "$stage/$stem.dmg"
hdiutil verify "$stage/$stem.dmg"
(
  cd "$stage"
  shasum -a 256 "$stem.dmg" > "$stem.dmg.sha256"
)
for suffix in json dmg.sha256 dmg; do
  # Hard-link publication keeps the final move atomic and refuses an existing file.
  ln "$stage/$stem.$suffix" "$output_dir/$stem.$suffix"
done
printf 'Local preview: %s\nRelease: %s (version %s)\nSource: %s\n' "$output_dir/$stem.dmg" "$release_identity" "$version" "$revision"
