param(
  [string]$Version = "0.1.0",
  [switch]$SkipTests
)

$ErrorActionPreference = "Stop"
$root = Split-Path -Parent $MyInvocation.MyCommand.Path
Set-Location $root

if (-not $SkipTests) {
  Write-Host "==> go test ./..."
  go test ./...
  if ($LASTEXITCODE -ne 0) { throw "tests failed" }
}

New-Item -ItemType Directory -Force dist | Out-Null
$ldflags = "-s -w -X manis/internal/protocol.Version=$Version"
$targets = @(
  @{ Name = "manis-server"; Pkg = "./cmd/server" },
  @{ Name = "manis-agent";  Pkg = "./cmd/agent" },
  @{ Name = "manis-viewer"; Pkg = "./cmd/viewer" }
)

foreach ($t in $targets) {
  Write-Host "==> building $($t.Name).exe"
  go build -trimpath -ldflags $ldflags -o "dist\$($t.Name).exe" $t.Pkg
  if ($LASTEXITCODE -ne 0) { throw "build failed: $($t.Name)" }
}

# Linux signaling server for Docker/VPS.
Write-Host "==> building linux server"
$env:CGO_ENABLED = "0"
$env:GOOS = "linux"
$env:GOARCH = "amd64"
go build -trimpath -ldflags $ldflags -o "dist\manis-server-linux-amd64" ./cmd/server
$env:GOOS = "windows"
$env:GOARCH = "amd64"

$zip = "dist\manis-$Version-windows-amd64.zip"
if (Test-Path $zip) { Remove-Item $zip -Force }
Compress-Archive -Path "dist\manis-server.exe", "dist\manis-agent.exe", "dist\manis-viewer.exe", "README.md" -DestinationPath $zip
Write-Host "==> done: $zip"
Get-ChildItem dist | Select-Object Name, Length
