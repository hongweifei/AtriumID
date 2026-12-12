#Requires -RunAsAdministrator
$ErrorActionPreference = "Stop"
$DataDir = Join-Path $env:ProgramData "Atrium"
$EnvFile = Join-Path $DataDir "atrium.env"
if (-not (Test-Path $EnvFile)) { throw "未找到 $EnvFile" }

$values = @{}
Get-Content $EnvFile | ForEach-Object {
    if ($_ -match '^([A-Z0-9_]+)="(.*)"$') {
        $values[$matches[1]] = $matches[2].Replace('\"', '"').Replace('\\', '\')
    }
}
$dsn = $values['ATRIUM_DATABASE_URL']
if (-not $dsn) { throw "环境文件缺少 ATRIUM_DATABASE_URL" }

$stamp = (Get-Date).ToUniversalTime().ToString("yyyyMMddTHHmmssZ")
$out = Join-Path (Split-Path -Parent $PSScriptRoot) "backups-native\$stamp"
New-Item -ItemType Directory -Force -Path $out | Out-Null

& pg_dump --clean --if-exists -f (Join-Path $out "database.sql") $dsn
if ($LASTEXITCODE -ne 0) { throw "pg_dump 失败" }
& tar.exe -C C:\ --exclude="ProgramData\Atrium\logs" -czf (Join-Path $out "config-data.tar.gz") "ProgramData\Atrium"
if ($LASTEXITCODE -ne 0) { throw "打包配置失败" }

Write-Host "备份完成：$out"
Write-Host "config-data.tar.gz 含私钥与一次性凭据，必须加密存放。"
