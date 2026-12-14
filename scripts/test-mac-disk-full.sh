#!/bin/bash
set -euo pipefail
root=$(cd "$(dirname "$0")/.." && pwd)
mkdir -p "$root/out/v3-build"
work=$(mktemp -d "$root/out/v3-build/disk-XXXXXX")
mkdir "$work/mount"
hdiutil create -quiet -size 32m -fs HFS+ -volname SpeakSlowTest "$work/test.dmg"
hdiutil attach -quiet -nobrowse -mountpoint "$work/mount" "$work/test.dmg"
trap 'hdiutil detach -quiet "$work/mount"' EXIT
cd "$root/desktop"
goexe=${GO:-go}
if ! command -v "$goexe" >/dev/null && test -x "$root/out/v3-tools/go/bin/go"; then goexe="$root/out/v3-tools/go/bin/go"; fi
export GOCACHE="${GOCACHE:-$root/out/go-cache}" GOMODCACHE="${GOMODCACHE:-$root/out/go-mod}"
if [[ -z "${SPEAKSLOW_TEST_APP_RESOURCES:-}" && -x "$root/out/v3-build/current.app/Contents/Resources/apple-speech" ]]; then
  export SPEAKSLOW_TEST_APP_RESOURCES="$root/out/v3-build/current.app/Contents/Resources"
fi
SPEAKSLOW_TEST_SMALL_VOLUME="$work/mount" "$goexe" test -count=1 -v -run '^TestDiskFull' .
