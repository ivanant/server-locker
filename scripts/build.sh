#!/usr/bin/env bash
set -euo pipefail

ROOT="$(cd "$(dirname "$0")/.." && pwd)"
cd "$ROOT"

CONFIG_PATH="${CONFIG_PATH:-config.json}"
RELEASE="${RELEASE:-0}"
EMBEDDED="internal/config/embedded/config.json"
LDFLAGS="-s -w -X server-locker/internal/version.Version=1.0.0"

cleanup() {
  rm -f "$EMBEDDED"
}
trap cleanup EXIT

if [[ "$RELEASE" == "1" && ! -f "$CONFIG_PATH" ]]; then
  echo "Release build requires $CONFIG_PATH" >&2
  exit 1
fi

if [[ -f "$CONFIG_PATH" ]]; then
  cp "$CONFIG_PATH" "$EMBEDDED"
  echo "Embedded config: $CONFIG_PATH"
else
  echo "No config.json; building with config-default.json (not a release binary)."
fi

mkdir -p dist

build_one() {
  local goos="$1" goarch="$2" output="$3"
  echo "Building $goos/$goarch -> $output"
  CGO_ENABLED=0 GOOS="$goos" GOARCH="$goarch" \
    go build -trimpath -ldflags "$LDFLAGS" -o "$output" ./cmd/server-locker
}

build_one windows amd64 dist/server-locker_windows_amd64.exe
build_one darwin arm64 dist/server-locker_macos_arm64
build_one linux amd64 dist/server-locker_linux_amd64

# macOS rejects downloads that lost their exec bit; tar on a Unix host stores the
# real mode, so the extracted binary runs without a chmod on the receiving Mac.
package_macos() {
  local bin="dist/server-locker_macos_arm64"
  local out="dist/server-locker-macos-arm64.tar.gz"
  chmod 755 "$bin"
  rm -f "$out"
  tar -czf "$out" -C dist server-locker_macos_arm64
  echo "macOS archive: $out"
}

package_macos
