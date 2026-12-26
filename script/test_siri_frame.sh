#!/bin/sh
set -eu
ROOT_DIR=$(CDPATH= cd -- "$(dirname -- "$0")/.." && pwd)
NATIVE_DIR="$ROOT_DIR/internal/platform/siriglass/native"
LIB_DIR=$(python3 "$ROOT_DIR/script/build_siri_bridge.py" "$NATIVE_DIR")
TEST_DIR=$(mktemp -d "${TMPDIR:-/tmp}/mimac-frame-contract.XXXXXX")
trap 'rm -rf "$TEST_DIR"' EXIT HUP INT TERM
if [ -d "$LIB_DIR/SiriGlassBridge.swiftmodule" ]; then
    MAPS="$LIB_DIR/../../Intermediates.noindex/GeneratedModuleMaps"
    set -- -I "$LIB_DIR" -Xcc "-fmodule-map-file=$MAPS/CGlassPrivateABI.modulemap" \
        -Xcc "-fmodule-map-file=$MAPS/CGlassCompatibility.modulemap"
else
    set -- -I "$LIB_DIR/Modules" -I "$LIB_DIR/CGlassPrivateABI.build" -I "$LIB_DIR/CGlassCompatibility.build"
fi
xcrun swiftc -parse-as-library "$@" -L "$LIB_DIR" -lSiriGlassBridge \
    -Xlinker -rpath -Xlinker "$LIB_DIR" \
    "$NATIVE_DIR/Contracts/FrameContract.swift" -o "$TEST_DIR/frame-contract"
"$TEST_DIR/frame-contract"
