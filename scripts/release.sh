#!/usr/bin/env bash
# Builds a release: the panel, then one Linux binary with the panel inside.
#   scripts/release.sh [version] [arch]   → dist/passifyd-linux-<arch>
set -euo pipefail
cd "$(dirname "$0")/.."
VERSION="${1:-$(date -u +%Y.%m.%d-%H%M)}"
ARCH="${2:-amd64}"
( cd web && npm run build --silent )
mkdir -p dist
OUT="dist/passifyd-linux-$ARCH"
CGO_ENABLED=0 GOOS=linux GOARCH="$ARCH" go build -trimpath -tags embedpanel \
  -ldflags "-s -w -X main.version=$VERSION" -o "$OUT" ./cmd/passifyd
CGO_ENABLED=0 GOOS=linux GOARCH="$ARCH" go build -trimpath \
  -ldflags "-s -w" -o "dist/passify-mcp-linux-$ARCH" ./cmd/passify-mcp
sha256sum "$OUT" | tee "$OUT.sha256"
echo "Built $OUT ($VERSION)"
