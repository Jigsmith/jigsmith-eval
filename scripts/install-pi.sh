#!/bin/sh
# Match Jigsmith's Dockerfile, including the baseline x64 build and checksums.
set -eu
cd "$(dirname -- "$0")/.."
version=1.3.1
case "$(uname -s)-$(uname -m)" in
    Linux-x86_64)
        archive=pi-bolt-linux-x64-baseline
        sha256=a94d397e1ed4754fbf43c6867131c0d12411c2744633c3dfe1117c7f0a43f75d ;;
    Linux-aarch64|Linux-arm64)
        archive=pi-bolt-linux-arm64
        sha256=ddbf1d8c237cbb5d74f2f860dbbdf1ecba7878ed153070fe12f364e48f684660 ;;
    *) echo "Set PI_BIN to the Pi executable from a compatible Pi Bolt installation." >&2; exit 1 ;;
esac
if [ -x bin/pi-bolt/pi ] && [ "$(cat bin/pi-bolt/.archive-sha256 2>/dev/null)" = "$sha256" ]; then
    exit 0
fi
if [ -e bin/pi-bolt ]; then
    echo "Move the existing bin/pi-bolt aside before installing version $version." >&2
    exit 1
fi
mkdir -p bin
tmp=$(mktemp -d bin/.pi.XXXXXX)
trap 'rm -rf "$tmp"' EXIT
curl --fail --silent --show-error --location --retry 3 \
    "https://github.com/opensec-git/Pi-Bolt/releases/download/bolt-v$version/$archive.tar.xz" \
    -o "$tmp/pi.tar.xz"
printf '%s  %s\n' "$sha256" "$tmp/pi.tar.xz" | sha256sum --check --strict
mkdir "$tmp/runtime"
tar -xJf "$tmp/pi.tar.xz" -C "$tmp/runtime" --strip-components=1
test -x "$tmp/runtime/pi"
printf '%s\n' "$sha256" > "$tmp/runtime/.archive-sha256"
mv "$tmp/runtime" bin/pi-bolt
