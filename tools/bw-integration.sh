#!/usr/bin/env bash
# Runs the credential broker against the official Bitwarden CLI and a throwaway
# Vaultwarden container (DESIGN §32.11). Everything lives under $MADO_BW_ROOT
# (default /tmp/mado-bw); the test removes its container and scratch dir itself.
#   tools/bw-integration.sh [extra go test flags]
#   MADO_BW_BULK=300 tools/bw-integration.sh      # timings with a few hundred items
set -euo pipefail
cd "$(dirname "$0")/.."

BW_VERSION=2026.11.1
BW_ZIP="bw-bit-linux-${BW_VERSION}.zip"
BW_SHA256=4c074b8d7a4365075d6628a224f65f29e6797d806b0896850973997464346622 # the release's published asset digest
BW_URL="https://github.com/bitwarden/clients/releases/download/cli-v${BW_VERSION}/${BW_ZIP}"
# The image pin lives in the Go helper; read it from there so the two cannot drift.
IMAGE=$(sed -n 's/^const Image = "\(.*\)"$/\1/p' internal/vault/vaulttest/vwtest/server.go)
ROOT=${MADO_BW_ROOT:-/tmp/mado-bw}
GO=${GO:-$HOME/.local/go-sdk/go/bin/go}
[ -x "$GO" ] || GO=go

cli="$ROOT/cli-$BW_VERSION"
if [ ! -x "$cli/bw" ]; then
  mkdir -p "$ROOT/download"
  dl=$(mktemp -d "$ROOT/download/XXXXXX")
  curl -fsSL -o "$dl/$BW_ZIP" "$BW_URL"
  echo "$BW_SHA256  $dl/$BW_ZIP" | sha256sum -c -
  mkdir -p "$cli"
  python3 -I -m zipfile -e "$dl/$BW_ZIP" "$cli"
  chmod 0755 "$cli/bw"
  rm -rf "$dl"
fi
if ! docker image inspect "$IMAGE" >/dev/null 2>&1; then
  docker pull "$IMAGE"
fi
mkdir -p "$ROOT"
MADO_BW_INTEGRATION=1 MADO_BW_BIN="$cli/bw" \
  "$GO" test -count=1 -timeout 20m -run TestIntegrationRealBW -v "$@" ./internal/vault/
