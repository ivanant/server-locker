param(
    [string]$ConfigPath = "config.json",
    [switch]$Release
)

$ErrorActionPreference = "Stop"
$root = Split-Path -Parent $PSScriptRoot
Set-Location $root

$embeddedDir = Join-Path $root "internal\config\embedded"
$embeddedConfig = Join-Path $embeddedDir "config.json"

if ($Release -and -not (Test-Path $ConfigPath)) {
    throw "Release build requires $ConfigPath; refusing to build with the placeholder config."
}

$ldflags = "-s -w -X server-locker/internal/version.Version=1.0.0"

try {
    if (Test-Path $ConfigPath) {
        Copy-Item $ConfigPath $embeddedConfig -Force
        Write-Host "Embedded config: $ConfigPath"
    } else {
        Write-Host "No config.json; building with config-default.json (not a release binary)."
    }

    $env:CGO_ENABLED = "0"
    New-Item -ItemType Directory -Force -Path (Join-Path $root "dist") | Out-Null

    $targets = @(
        @{ GOOS = "windows"; GOARCH = "amd64"; Output = "dist/server-locker_windows_amd64.exe" },
        @{ GOOS = "darwin";  GOARCH = "arm64"; Output = "dist/server-locker_macos_arm64" },
        @{ GOOS = "linux";   GOARCH = "amd64"; Output = "dist/server-locker_linux_amd64" }
    )

    foreach ($target in $targets) {
        $env:GOOS = $target.GOOS
        $env:GOARCH = $target.GOARCH
        Write-Host "Building $($target.GOOS)/$($target.GOARCH) -> $($target.Output)"
        go build -trimpath -ldflags $ldflags -o $target.Output ./cmd/server-locker
    }
}
finally {
    if (Test-Path $embeddedConfig) {
        Remove-Item $embeddedConfig -Force
    }
}
