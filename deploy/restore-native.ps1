#Requires -RunAsAdministrator
param(
    [Parameter(Mandatory = $true)][string]$Backup,
    [string]$DataDir = "",
    [switch]$Yes
)
$ErrorActionPreference = "Stop"
if (-not (Test-Path (Join-Path $Backup "database.sql")) -or -not (Test-Path (Join-Path $Backup "config-data.tar.gz"))) {
    throw "备份目录不完整"
}
$dump = Get-Item (Join-Path $Backup "database.sql")
if ($dump.Length -le 0) { throw "database.sql 为空" }
& tar.exe -tzf (Join-Path $Backup "config-data.tar.gz") > $null
if ($LASTEXITCODE -ne 0) { throw "config-data.tar.gz 校验失败" }
if (-not $Yes) {
    $answer = Read-Host "恢复会覆盖配置、密钥与数据库，输入 yes 继续"
    if ($answer -ne "yes") { Write-Host "已取消"; exit 1 }
}

foreach ($name in @("atrium-identityd", "atrium-syncsd", "atrium-archiver")) {
    sc.exe stop $name 2>$null | Out-Null
}
& tar.exe -C C:\ -xzf (Join-Path $Backup "config-data.tar.gz")
if ($LASTEXITCODE -ne 0) { throw "恢复配置失败" }

$InstallDir = "C:\Program Files\Atrium"
if (-not $DataDir) { $DataDir = "data" }
if (-not [System.IO.Path]::IsPathRooted($DataDir)) { $DataDir = Join-Path $InstallDir $DataDir }
$DataDir = [System.IO.Path]::GetFullPath($DataDir)
$EnvFile = Join-Path $DataDir "atrium.env"
$values = @{}
Get-Content $EnvFile | ForEach-Object {
    if ($_ -match '^([A-Z0-9_]+)=(.*)$') {
        $key = $matches[1]
        $value = $matches[2]
        if ($value -match '^"(.*)"$') {
            $value = $matches[1].Replace('\"', '"').Replace('\\', '\')
        } elseif ($value -match "^'(.*)'$") {
            $value = $matches[1]
        }
        $values[$key] = $value
    }
}
icacls $DataDir /inheritance:r /grant:r "*S-1-5-18:(OI)(CI)F" "*S-1-5-32-544:(OI)(CI)F" /T | Out-Null

& psql --set ON_ERROR_STOP=1 $values['ATRIUM_DATABASE_URL'] -c "DROP SCHEMA IF EXISTS public CASCADE; CREATE SCHEMA public;"
& psql --set ON_ERROR_STOP=1 $values['ATRIUM_DATABASE_URL'] -f (Join-Path $Backup "database.sql")
if ($LASTEXITCODE -ne 0) { throw "恢复数据库失败" }

foreach ($name in @("atrium-identityd", "atrium-syncsd", "atrium-archiver")) {
    sc.exe start $name 2>$null | Out-Null
}
Write-Host "恢复完成。"
