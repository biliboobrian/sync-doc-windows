#!/bin/sh
# Builds dist/SyncDoc.exe. Uses the local Go toolchain if present, Docker otherwise.
set -e
VERSION=${VERSION:-0.1.0}
cd "$(dirname "$0")"
if [ -z "$IN_DOCKER" ] && ! command -v go >/dev/null 2>&1; then
  exec docker run --rm -e IN_DOCKER=1 -e VERSION="$VERSION" -v "$(pwd -W 2>/dev/null || pwd):/src" -w /src golang:1.26-alpine sh build.sh
fi
mkdir -p dist winres
# Application icon, drawn in code (internal/icon)
go run ./tools/genicon winres/icon.png
# Windows resources: icon + manifest (common controls v6 and DPI awareness, required by walk)
go run github.com/tc-hib/go-winres@v0.3.3 simply --arch amd64 --manifest gui --icon winres/icon.png \
  --product-name SyncDoc --file-description "SyncDoc - synchronisation de fichiers" \
  --product-version "$VERSION" --file-version "$VERSION"
GOOS=windows GOARCH=amd64 CGO_ENABLED=0 go build -trimpath \
  -ldflags "-s -w -H windowsgui -X main.version=$VERSION" -o dist/SyncDoc.exe .
ls -l dist/SyncDoc.exe
