#!/bin/sh
# SPDX-License-Identifier: Apache-2.0
set -eu

if [ "$#" -ne 1 ] || [ "$(uname -s)" != Darwin ]; then
    echo 'Usage on macOS: sh scripts/guest-usb-assistant/build.sh OUTPUT.app' >&2
    exit 2
fi

src=$(CDPATH='' cd "$(dirname "$0")" && pwd -P)
repo=$(CDPATH='' cd "$src/../.." && pwd -P)
out_dir=$(CDPATH='' cd "$(dirname "$1")" && pwd -P)
out="$out_dir/$(basename "$1")"
case "$out" in
    *.app) ;;
    *) echo 'The output must end in .app.' >&2; exit 2 ;;
esac
if [ -e "$out" ] || [ -L "$out" ]; then
    echo 'The output already exists.' >&2
    exit 2
fi

stage=$(mktemp -d "$out_dir/.reims-usb-assistant.XXXXXXXX")
trap 'rm -rf "$stage"' EXIT
trap 'exit 130' INT
trap 'exit 143' TERM
export TMPDIR="$stage/"
app="$stage/Reims USB Assistant.app"
contents="$app/Contents"
bin="$contents/MacOS/ReimsUSBAssistant"
resources="$contents/Resources"
mkdir -p "$contents/MacOS" "$resources/zh-Hans.lproj"

for arch in x86_64 arm64; do
    /usr/bin/xcrun swiftc -parse-as-library -O -target "$arch-apple-macos13.0" \
        -module-cache-path "$stage/cache-$arch" \
        "$src/USB Assistant.swift" "$src/USBDevice.swift" -o "$stage/assistant-$arch"
done
/usr/bin/lipo -create "$stage/assistant-x86_64" "$stage/assistant-arm64" -output "$bin"
chmod 755 "$bin"

cp "$src/Info.plist" "$contents/"
cp "$src/usb-devices.sh" "$repo/LICENSE" "$repo/NOTICE.md" "$resources/"
cp "$src/zh-Hans.lproj/Localizable.strings" "$resources/zh-Hans.lproj/"

iconset="$stage/ReimsUSBAssistant.iconset"
mkdir "$iconset"
for points in 16 32 128 256 512; do
    retina=$((points * 2))
    /usr/bin/sips -z "$points" "$points" "$repo/build/appicon.png" \
        --out "$iconset/icon_${points}x${points}.png" >/dev/null
    /usr/bin/sips -z "$retina" "$retina" "$repo/build/appicon.png" \
        --out "$iconset/icon_${points}x${points}@2x.png" >/dev/null
done
/usr/bin/iconutil -c icns "$iconset" -o "$resources/ReimsUSBAssistant.icns"

/usr/bin/plutil -lint "$contents/Info.plist" "$resources/zh-Hans.lproj/Localizable.strings"
/usr/bin/lipo -verify_arch x86_64 arm64 "$bin"
/usr/bin/codesign --force --sign - --timestamp=none "$app"
/usr/bin/codesign --verify --strict "$app"
mv "$app" "$out"
printf '%s\n' "$out"
