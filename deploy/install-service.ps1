﻿#Requires -RunAsAdministrator
# 注册 Windows 原生服务；首次启动后在浏览器完成安装。
param([string]$DataDir = "")
$ErrorActionPreference = "Stop"

$Source = Split-Path -Parent $MyInvocation.MyCommand.Path
$InstallDir = "C:\Program Files\Atrium"
# 数据目录跟随程序目录；可用 -DataDir 指定绝对路径或相对安装目录的路径。
if (-not $DataDir) {
    $DataDir = Join-Path $InstallDir "data"
} elseif (-not [System.IO.Path]::IsPathRooted($DataDir)) {
    $DataDir = Join-Path $InstallDir $DataDir
}
$DataDir = [System.IO.Path]::GetFullPath($DataDir)
$EnvFile = Join-Path $DataDir "atrium.env"

$IdentityExe = Join-Path $InstallDir "identityd.exe"
if (-not (Test-Path $IdentityExe)) {
    throw "缺少 identityd.exe：$Source"
}

New-Item -ItemType Directory -Force -Path $InstallDir, $DataDir | Out-Null
Copy-Item (Join-Path $Source "identityd.exe") $IdentityExe -Force
$SyncExe = Join-Path $InstallDir "syncsd.exe"
if (Test-Path (Join-Path $Source "syncsd.exe")) { Copy-Item (Join-Path $Source "syncsd.exe") $SyncExe -Force }
$ArchiveExe = Join-Path $InstallDir "archiver.exe"
if (Test-Path (Join-Path $Source "archiver.exe")) { Copy-Item (Join-Path $Source "archiver.exe") $ArchiveExe -Force }
if (Test-Path (Join-Path $Source "matrix")) {
    New-Item -ItemType Directory -Force -Path (Join-Path $InstallDir "matrix") | Out-Null
    Copy-Item (Join-Path $Source "matrix\*") (Join-Path $InstallDir "matrix") -Recurse -Force
}
icacls $DataDir /inheritance:r /grant:r "*S-1-5-18:(OI)(CI)F" "*S-1-5-32-544:(OI)(CI)F" /T | Out-Null

function Install-Service($Name, $Display, $BinPath, $Start) {
    $existing = sc.exe query $Name 2>$null
    if ($LASTEXITCODE -eq 0) {
        sc.exe stop $Name | Out-Null
        sc.exe config $Name binPath= $BinPath start= $Start | Out-Null
    } else {
        sc.exe create $Name binPath= $BinPath start= $Start obj= LocalSystem DisplayName= $Display | Out-Null
    }
    sc.exe description $Name $Display | Out-Null
    sc.exe failure $Name reset= 86400 actions= restart/5000/restart/10000/restart/30000 | Out-Null
}

$IdentityBin = '"' + $IdentityExe + '" --env-file "' + $EnvFile + '"'
Install-Service "atrium-identityd" "Atrium 账号服务器" $IdentityBin "auto"
if (Test-Path $SyncExe) {
    $SyncBin = '"' + $SyncExe + '" --env-file "' + $EnvFile + '"'
    Install-Service "atrium-syncsd" "Atrium Matrix 同步服务" $SyncBin "demand"
}
if (Test-Path $ArchiveExe) {
    $ArchiveBin = '"' + $ArchiveExe + '" --env-file "' + $EnvFile + '"'
    Install-Service "atrium-archiver" "Atrium 组织归档参与者" $ArchiveBin "demand"
}

if (-not (Get-NetFirewallRule -DisplayName "Atrium-HTTPS" -ErrorAction SilentlyContinue)) {
    New-NetFirewallRule -DisplayName "Atrium-HTTPS" -Direction Inbound -Action Allow -Protocol TCP -LocalPort 8443 | Out-Null
}

sc.exe start atrium-identityd | Out-Null

Write-Host ""
Write-Host "服务已注册并启动。"
Write-Host "首次安装：http://127.0.0.1:8090/"
Write-Host "安装完成后管理控制台：https://<域名>/console/"
Write-Host "服务：atrium-identityd、atrium-syncsd、atrium-archiver"
Write-Host "配置：$EnvFile（首次安装后生成）"
