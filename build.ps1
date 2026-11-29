# Builds dist\SyncDoc.exe with a local Go toolchain (https://go.dev/dl/).
param([string]$Version = "0.1.0")
$ErrorActionPreference = "Stop"
Set-Location $PSScriptRoot
New-Item -ItemType Directory -Force dist, winres | Out-Null
go run ./tools/genicon winres/icon.png
go run github.com/tc-hib/go-winres@v0.3.3 simply --arch amd64 --manifest gui --icon winres/icon.png `
  --product-name SyncDoc --file-description "SyncDoc - synchronisation de fichiers" `
  --product-version $Version --file-version $Version
$env:GOOS = "windows"; $env:GOARCH = "amd64"; $env:CGO_ENABLED = "0"
go build -trimpath -ldflags "-s -w -H windowsgui -X main.version=$Version" -o dist/SyncDoc.exe .
Get-Item dist/SyncDoc.exe
