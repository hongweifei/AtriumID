#Requires -Version 5.1
<#
.SYNOPSIS
Builds the Windows server bundle.

.DESCRIPTION
Builds identityd.exe and syncsd.exe, copies the service scripts and the
Matrix application-service template into a self-contained directory, and
optionally creates a zip archive.

.PARAMETER OutputDir
Destination directory. The directory is replaced on every build.

.PARAMETER Zip
Create <OutputDir>.zip next to the bundle directory.

.EXAMPLE
.\build-windows.ps1

.EXAMPLE
.\build-windows.ps1 -Zip
#>
[CmdletBinding()]
param(
    [string]$OutputDir = "",
    [switch]$Zip
)

Set-StrictMode -Version Latest
$ErrorActionPreference = "Stop"

$root = $PSScriptRoot
if (-not $OutputDir) {
    $OutputDir = Join-Path $root "dist\atrium-windows-amd64"
}
$deploy = Join-Path $root "deploy"

if (-not (Get-Command go -ErrorAction SilentlyContinue)) {
    throw "go was not found in PATH. Install Go 1.27 or newer."
}
if (-not (Test-Path (Join-Path $deploy "install-service.ps1"))) {
    throw "deploy\install-service.ps1 is missing. Run this script from the repository root."
}

$required = @(
    "deploy\install-service.ps1",
    "deploy\uninstall-service.ps1",
    "deploy\backup-native.ps1",
    "deploy\restore-native.ps1",
    "deploy\matrix\appservice.yaml"
)
foreach ($item in $required) {
    if (-not (Test-Path (Join-Path $root $item))) {
        throw "Missing required file: $item"
    }
}

if (Test-Path $OutputDir) {
    Remove-Item -LiteralPath $OutputDir -Recurse -Force
}
New-Item -ItemType Directory -Force -Path $OutputDir | Out-Null
New-Item -ItemType Directory -Force -Path (Join-Path $OutputDir "matrix") | Out-Null

Push-Location $root
$oldGOOS = $env:GOOS
$oldGOARCH = $env:GOARCH
$oldCGO = $env:CGO_ENABLED
try {
    $env:GOOS = "windows"
    $env:GOARCH = "amd64"
    $env:CGO_ENABLED = "0"

    Write-Host "Building identityd.exe and syncsd.exe..." -ForegroundColor Cyan
    & go build -trimpath -ldflags "-s -w" -o ($OutputDir + "\") ./cmd/identityd ./cmd/syncsd
    if ($LASTEXITCODE -ne 0) {
        throw "go build failed with exit code $LASTEXITCODE."
    }

    Copy-Item -LiteralPath (Join-Path $deploy "install-service.ps1") -Destination $OutputDir
    Copy-Item -LiteralPath (Join-Path $deploy "uninstall-service.ps1") -Destination $OutputDir
    Copy-Item -LiteralPath (Join-Path $deploy "backup-native.ps1") -Destination $OutputDir
    Copy-Item -LiteralPath (Join-Path $deploy "restore-native.ps1") -Destination $OutputDir
    Copy-Item -LiteralPath (Join-Path $deploy "matrix\appservice.yaml") -Destination (Join-Path $OutputDir "matrix")
}
finally {
    if ($null -eq $oldGOOS) { Remove-Item Env:\GOOS -ErrorAction SilentlyContinue } else { $env:GOOS = $oldGOOS }
    if ($null -eq $oldGOARCH) { Remove-Item Env:\GOARCH -ErrorAction SilentlyContinue } else { $env:GOARCH = $oldGOARCH }
    if ($null -eq $oldCGO) { Remove-Item Env:\CGO_ENABLED -ErrorAction SilentlyContinue } else { $env:CGO_ENABLED = $oldCGO }
    Pop-Location
}

$bundle = (Resolve-Path -LiteralPath $OutputDir).Path
Write-Host ""
Write-Host "Windows bundle created: $bundle" -ForegroundColor Green
Get-ChildItem -LiteralPath $bundle -Recurse -File |
    Sort-Object FullName |
    ForEach-Object {
        $relative = $_.FullName.Substring($bundle.Length).TrimStart("\")
        $stream = [System.IO.File]::OpenRead($_.FullName)
        $sha = $null
        try {
            $sha = [System.Security.Cryptography.SHA256]::Create()
            $digest = [System.BitConverter]::ToString($sha.ComputeHash($stream)).Replace("-", "")
        }
        finally {
            $stream.Dispose()
            if ($sha) { $sha.Dispose() }
        }
        "{0}  {1,10:N0}  {2}" -f $digest, $_.Length, $relative
    }

if ($Zip) {
    $zipPath = $OutputDir.TrimEnd("\") + ".zip"
    if (Test-Path $zipPath) {
        Remove-Item -LiteralPath $zipPath -Force
    }
    Add-Type -AssemblyName System.IO.Compression.FileSystem
    [System.IO.Compression.ZipFile]::CreateFromDirectory(
        $bundle,
        $zipPath,
        [System.IO.Compression.CompressionLevel]::Optimal,
        $false
    )
    Write-Host ""
    Write-Host "Zip archive created: $zipPath" -ForegroundColor Green
}

Write-Host ""
Write-Host "Copy the bundle to the Windows server, then run as administrator:"
Write-Host "  .\install-service.ps1"
Write-Host "Open http://127.0.0.1:8090/ to complete the installation."
