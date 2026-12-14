#!/bin/bash
set -euo pipefail
archive=false
if [[ $# -eq 1 && "$1" == "--archive" ]]; then
  archive=true
elif [[ $# -ne 0 ]]; then
  echo "usage: $0 [--archive]" >&2
  exit 2
fi
root=$(cd "$(dirname "$0")/.." && pwd)
cd "$root"
test "$(uname -sm)" = "Darwin arm64"
build="$root/out/v3-build"
mkdir -p "$build"
stage=$(mktemp -d "$build/stage.XXXXXX")
app="$stage/SpeakSlow 3 Candidate.app"
mkdir -p "$app/Contents/MacOS" "$app/Contents/Resources"
goexe=${GO:-go}
if ! command -v "$goexe" >/dev/null && test -x "$root/out/v3-tools/go/bin/go"; then goexe="$root/out/v3-tools/go/bin/go"; fi
export GOCACHE="${GOCACHE:-$root/out/go-cache}" GOMODCACHE="${GOMODCACHE:-$root/out/go-mod}" GOTELEMETRY=off GOTOOLCHAIN=local
(cd desktop && "$goexe" build -mod=readonly -trimpath -o "$app/Contents/MacOS/SpeakSlow" .)
xcrun swiftc -module-cache-path "$build/swift-cache" -parse-as-library -O -target arm64-apple-macos27.0 native/AppleSpeech.swift -o "$app/Contents/Resources/apple-speech"
xcrun swiftc -module-cache-path "$build/swift-cache" -parse-as-library -O -target arm64-apple-macos27.0 native/AppleFoundationModels.swift -o "$app/Contents/Resources/apple-foundation-models"
codesign --force --sign - "$app/Contents/Resources/apple-foundation-models"
xcrun swiftc -module-cache-path "$build/swift-cache" -parse-as-library -O -target arm64-apple-macos27.0 native/MediaPCM.swift -o "$app/Contents/Resources/media-pcm"
codesign --force --sign - "$app/Contents/Resources/media-pcm"
xcrun swiftc -module-cache-path "$build/swift-cache" -parse-as-library -O -target arm64-apple-macos27.0 native/TextConvert.swift -o "$app/Contents/Resources/text-convert"
codesign --force --sign - "$app/Contents/Resources/text-convert"
gzip -dc desktop/third_party/opencc-js/cn2t.js.gz > "$app/Contents/Resources/opencc-cn2t.js"
cp src/helpers/builtinEmojis.json "$app/Contents/Resources/builtinEmojis.json"
licenses="$app/Contents/Resources/Licenses/opencc-js"
mkdir -p "$licenses"
cp desktop/third_party/opencc-js/{LICENSE,Apache-2.0.txt,THIRD_PARTY_LICENSES.md,SOURCE.txt} "$licenses/"
cp src/fonts/{GenWanMin2TC-M.otf,jf-openhuninn-2.1.ttf} "$app/Contents/Resources/"
cp src/fonts/SIL_Open_Font_License_1.1.txt "$app/Contents/Resources/Licenses/"
cp assets/icon.icns assets/trayTemplate{,@2x}.png "$app/Contents/Resources/"
cp desktop/Info.plist "$app/Contents/Info.plist"
codesign --force --sign - "$app/Contents/Resources/apple-speech"
codesign --force --sign - "$app"
codesign --verify --strict --deep "$app"
if [[ "$archive" == true ]]; then
  # The archive lives beside this unique build, away from installed apps.
  revision=$("$goexe" version -m "$app/Contents/MacOS/SpeakSlow" | sed -n 's/.*vcs.revision=//p')
  suffix="${revision:0:7}"
  if "$goexe" version -m "$app/Contents/MacOS/SpeakSlow" | grep -F 'vcs.modified=true' >/dev/null; then
    suffix="${suffix:-local}-dirty"
  fi
  zipfile="$stage/SpeakSlow-3.0-candidate-mac-arm64-${suffix:-local}.zip"
  ditto -c -k --keepParent "$app" "$zipfile"
  verify=$(mktemp -d "${TMPDIR:-/tmp}/speakslow-verify.XXXXXX")
  trap 'rm -rf "$verify"' EXIT
  ditto -x -k "$zipfile" "$verify"
  extracted="$verify/${app##*/}"
  codesign --verify --strict --deep "$extracted"
  diff -qr "$app/Contents" "$extracted/Contents"
  shasum -a 256 "$zipfile"
fi
# Keep distinct build directories so a rebuild never replaces a running app.
ln -sfn "$app" "$build/current.app"
printf '%s\n' "$app"
