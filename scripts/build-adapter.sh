#!/bin/sh
# Use a known Exhibit revision for a first run, or test a local checkout.
set -eu
root=$(CDPATH= cd -- "$(dirname -- "$0")/.." && pwd)
src=${1:-}
if [ -z "$src" ]; then
    revision=dd5331b04ae0a648195715edf111f0ea07d43792
    src=$(mktemp -d)
    trap 'rm -rf "$src"' EXIT
    git init -q "$src"
    git -C "$src" fetch --depth=1 https://github.com/momja/Exhibit.git "$revision"
    git -C "$src" checkout -q --detach "$revision"
fi
if [ ! -f "$src/cmd/exhibit-eval-adapter/main.go" ]; then
    echo "Missing cmd/exhibit-eval-adapter in $src. Use an Exhibit revision with the adapter." >&2
    exit 1
fi
make -C "$src" assets
mkdir -p "$root/bin"
(cd "$src" && go build -trimpath -o "$root/bin/exhibit-eval-adapter" ./cmd/exhibit-eval-adapter)
