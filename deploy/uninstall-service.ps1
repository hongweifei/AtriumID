#Requires -RunAsAdministrator
param([string]$DataDir = "", [switch]$Purge)
$ErrorActionPreference = "Stop"
$InstallDir = "C:\Program Files\Atrium"
if (-not $DataDir) { $DataDir = "data" }
if (-not [System.IO.Path]::IsPathRooted($DataDir)) { $DataDir = Join-Path $InstallDir $DataDir }
$DataDir = [System.IO.Path]::GetFullPath($DataDir)

foreach ($name in @("atrium-identityd", "atrium-syncsd", "atrium-archiver")) {
    sc.exe stop $name 2>$null | Out-Null
    sc.exe delete $name 2>$null | Out-Null
}
Get-NetFirewallRule -DisplayName "Atrium-HTTPS" -ErrorAction SilentlyContinue | Remove-NetFirewallRule

if ($Purge) {
    Remove-Item -Recurse -Force $InstallDir, $DataDir -ErrorAction SilentlyContinue
    Write-Host "服务与数据已删除。"
} else {
    Write-Host "服务已卸载；数据保留在 $DataDir。"
    Write-Host "如需删除数据，重新执行：.\uninstall-service.ps1 -Purge"
}
