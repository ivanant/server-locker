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

# Windows has no Unix mode bits, so bsdtar records 0666 for everything it packs.
# Rewrite each regular-file header to 0755 and recompute the header checksum, so
# the archive extracts on macOS with the executable bit already set.
function New-MacOSArchive {
    param(
        [Parameter(Mandatory = $true)][string]$Source,
        [Parameter(Mandatory = $true)][string]$Destination
    )

    if (-not (Get-Command tar -ErrorAction SilentlyContinue)) {
        Write-Warning "tar not found; skipped $Destination (recipients would need chmod +x)."
        return
    }

    $tmpTar = Join-Path ([IO.Path]::GetTempPath()) ("server-locker-" + [guid]::NewGuid().ToString("N") + ".tar")
    try {
        & tar -cf $tmpTar -C (Split-Path -Parent $Source) (Split-Path -Leaf $Source)
        if ($LASTEXITCODE -ne 0) {
            throw "tar failed with exit code $LASTEXITCODE"
        }

        $bytes = [IO.File]::ReadAllBytes($tmpTar)
        $offset = 0
        $patched = 0

        while ($offset + 512 -le $bytes.Length) {
            $name = [Text.Encoding]::ASCII.GetString($bytes, $offset, 100).Trim([char]0)
            if ([string]::IsNullOrEmpty($name)) {
                break
            }

            $type = $bytes[$offset + 156]
            $size = [Convert]::ToInt64(
                [Text.Encoding]::ASCII.GetString($bytes, $offset + 124, 12).Trim([char]0, ' '), 8)

            if ($type -eq [byte][char]'0' -or $type -eq 0) {
                [Array]::Copy([Text.Encoding]::ASCII.GetBytes("0000755"), 0, $bytes, $offset + 100, 7)
                $bytes[$offset + 107] = 0

                for ($i = 148; $i -lt 156; $i++) { $bytes[$offset + $i] = 32 }
                $sum = 0
                for ($i = 0; $i -lt 512; $i++) { $sum += $bytes[$offset + $i] }
                $octal = [Convert]::ToString($sum, 8).PadLeft(6, '0')
                [Array]::Copy([Text.Encoding]::ASCII.GetBytes($octal), 0, $bytes, $offset + 148, 6)
                $bytes[$offset + 154] = 0
                $bytes[$offset + 155] = 32
                $patched++
            }

            $offset += 512 + ([math]::Ceiling($size / 512) * 512)
        }

        [IO.File]::WriteAllBytes($tmpTar, $bytes)

        $input = [IO.File]::OpenRead($tmpTar)
        try {
            $output = [IO.File]::Create($Destination)
            try {
                $gzip = New-Object IO.Compression.GZipStream($output, [IO.Compression.CompressionLevel]::Optimal)
                try { $input.CopyTo($gzip) } finally { $gzip.Dispose() }
            }
            finally { $output.Dispose() }
        }
        finally { $input.Dispose() }

        Write-Host "macOS archive: $Destination ($patched entries at 0755)"
    }
    finally {
        Remove-Item $tmpTar -Force -ErrorAction SilentlyContinue
    }
}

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
        if ($LASTEXITCODE -ne 0) {
            throw "go build failed for $($target.GOOS)/$($target.GOARCH) (exit $LASTEXITCODE)"
        }
    }

    New-MacOSArchive `
        -Source (Join-Path $root "dist/server-locker_macos_arm64") `
        -Destination (Join-Path $root "dist/server-locker-macos-arm64.tar.gz")
}
finally {
    if (Test-Path $embeddedConfig) {
        Remove-Item $embeddedConfig -Force
    }
}
