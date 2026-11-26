#!/bin/sh
# Builds dist/WiFiTransfer.exe and the installer dist/WiFiTransfer-Setup-<version>.exe
# Needs: Go 1.22+, go-winres (go install github.com/tc-hib/go-winres@latest), NSIS (makensis).
set -e
cd "$(dirname "$0")"
export PATH="$PATH:$(go env GOPATH)/bin"

go run ./tools/mkicon
go-winres make --in winres/winres.json --arch amd64
mkdir -p dist
rm -f dist/WiFiTransfer-arm64.exe
GOOS=windows GOARCH=amd64 CGO_ENABLED=0 go build -trimpath -ldflags "-s -w -H windowsgui" -o dist/WiFiTransfer.exe .
LANG=en_US.UTF-8 LC_ALL=en_US.UTF-8 makensis -V2 installer/installer.nsi
(cd tv && npm install --no-fund --no-audit --silent && npm run package --silent)
ls -lh dist
