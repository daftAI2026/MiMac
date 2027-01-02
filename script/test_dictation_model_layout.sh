#!/bin/bash
# Exercise the actual macOS form without showing, activating or scrolling a user's window.
set -eu
cd "$(dirname "$0")/.."
dir="$(mktemp -d "${TMPDIR:-/tmp}/mimac-form.XXXXXX")"
trap 'rm -rf "$dir"' EXIT
# Keep the private SwiftUI view types private in the application.
cat internal/platform/preferences/native/SettingsForm.swift script/fixtures/DictationFormLayout.swift >"$dir/Probe.swift"
xcrun swiftc -swift-version 5 -parse-as-library "$dir/Probe.swift" -o "$dir/Probe"
"$dir/Probe"
