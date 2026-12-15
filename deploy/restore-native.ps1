#Requires -RunAsAdministrator
param(
    [Parameter(Mandatory = $true)][string]$Backup,
    [string]$DataDir = "",
    [switch]$Yes
)
$ErrorActionPreference = "Stop"
$configTar = Join-Path $Backup "config-data.tar.gz"
if (-not (Test-Path $configTar)) {
    throw "备份目录不完整：缺少 config-data.tar.gz"
}

function Read-EnvMap {
    param([string[]]$Lines)
    $values = @{}
    foreach ($line in $Lines) {
        if ($line -match '^([A-Z0-9_]+)=(.*)$') {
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
    return $values
}

$InstallDir = "C:\Program Files\Atrium"
if (-not $DataDir) { $DataDir = "data" }
if (-not [System.IO.Path]::IsPathRooted($DataDir)) { $DataDir = Join-Path $InstallDir $DataDir }
$DataDir = [System.IO.Path]::GetFullPath($DataDir)
$EnvFile = Join-Path $DataDir "atrium.env"

$envLines = $null
$entry = & tar.exe -tzf $configTar 2>$null | Where-Object { $_ -match '(^|[\\/])atrium\.env$' } | Select-Object -First 1
if ($entry) {
    $envLines = & tar.exe -xOzf $configTar $entry 2>$null
}
if (-not $envLines -and (Test-Path $EnvFile)) {
    $envLines = Get-Content $EnvFile
}
if (-not $envLines) { throw "无法从备份或现有环境文件读取 atrium.env" }
$values = Read-EnvMap $envLines
$dsn = $values['ATRIUM_DATABASE_URL']
if (-not $dsn) { throw "环境文件缺少 ATRIUM_DATABASE_URL" }

$dbArtifact = $null
if ($dsn -match '^(?i)postgres(ql)?://') {
    $backend = 'postgres'
    $dbArtifact = "database.sql"
    if (-not (Test-Path (Join-Path $Backup $dbArtifact))) { throw "备份目录不完整：缺少 $dbArtifact" }
    $dump = Get-Item (Join-Path $Backup $dbArtifact)
    if ($dump.Length -le 0) { throw "database.sql 为空" }
} elseif ($dsn -match '^(?i)libsql://') {
    throw "远程 libSQL（Turso）由 Turso 托管恢复，本脚本不提供回退。请使用 Turso 控制台、Turso 时间点恢复或 turso db shell 导入备份，再单独恢复数据目录。"
} elseif ($dsn -match '^(?i)file:' -or $dsn -match '^[A-Za-z]:[\\/]' -or $dsn -notmatch '://') {
    if ($dsn -match '^[A-Za-z][A-Za-z0-9+.-]*:' -and $dsn -notmatch '^(?i)file:' -and $dsn -notmatch '^[A-Za-z]:[\\/]') {
        throw "不支持的数据库地址协议：$dsn"
    }
    $backend = 'libsql-local'
    if (Test-Path (Join-Path $Backup "database.db.gz")) {
        $dbArtifact = "database.db.gz"
    } elseif (Test-Path (Join-Path $Backup "database.db.tar.gz")) {
        $dbArtifact = "database.db.tar.gz"
    } else {
        throw "备份目录不完整：缺少 database.db.gz 或 database.db.tar.gz"
    }
} else {
    throw "不支持的数据库地址协议：$dsn"
}

& tar.exe -tzf $configTar > $null
if ($LASTEXITCODE -ne 0) { throw "config-data.tar.gz 校验失败" }
if ($backend -eq 'libsql-local' -and $dbArtifact -eq "database.db.tar.gz") {
    & tar.exe -tzf (Join-Path $Backup $dbArtifact) > $null
    if ($LASTEXITCODE -ne 0) { throw "database.db.tar.gz 校验失败" }
}
if (-not $Yes) {
    $answer = Read-Host "恢复会覆盖配置、密钥与数据库，输入 yes 继续"
    if ($answer -ne "yes") { Write-Host "已取消"; exit 1 }
}

foreach ($name in @("atrium-identityd", "atrium-syncsd", "atrium-archiver")) {
    sc.exe stop $name 2>$null | Out-Null
}
& tar.exe -C C:\ -xzf $configTar
if ($LASTEXITCODE -ne 0) { throw "恢复配置失败" }

if ($backend -eq 'postgres') {
    & psql --set ON_ERROR_STOP=1 $values['ATRIUM_DATABASE_URL'] -c "DROP SCHEMA IF EXISTS public CASCADE; CREATE SCHEMA public;"
    & psql --set ON_ERROR_STOP=1 $values['ATRIUM_DATABASE_URL'] -f (Join-Path $Backup "database.sql")
    if ($LASTEXITCODE -ne 0) { throw "恢复数据库失败" }
} else {
    $dbPath = $dsn
    if ($dsn -match '^(?i)file:') {
        $dbPath = $dsn.Substring(5)
        if ($dbPath -match '^///?([A-Za-z]:.*)$') { $dbPath = $matches[1] }
        elseif ($dbPath -match '^/([A-Za-z]:.*)$') { $dbPath = $matches[1] }
        $dbPath = $dbPath.Replace('/', '\')
    }
    $dbPath = [System.IO.Path]::GetFullPath($dbPath)
    $dbDir = Split-Path -Parent $dbPath
    if (-not (Test-Path $dbDir)) { New-Item -ItemType Directory -Force -Path $dbDir | Out-Null }
    foreach ($p in @($dbPath, "$dbPath-wal", "$dbPath-shm")) {
        if (Test-Path $p) { Remove-Item -Force $p }
    }
    if ($dbArtifact -eq "database.db.gz") {
        $tmp = Join-Path $dbDir (".atrium-restore-" + [Guid]::NewGuid().ToString("N") + ".db")
        $in = [System.IO.File]::OpenRead((Join-Path $Backup $dbArtifact))
        try {
            $outStream = [System.IO.File]::Create($tmp)
            try {
                $gz = New-Object System.IO.Compression.GZipStream($in, [System.IO.Compression.CompressionMode]::Decompress)
                try { $gz.CopyTo($outStream) } finally { $gz.Dispose() }
            } finally { $outStream.Dispose() }
        } finally { $in.Dispose() }
        Move-Item -Force $tmp $dbPath
    } else {
        & tar.exe -C $dbDir -xzf (Join-Path $Backup $dbArtifact)
        if ($LASTEXITCODE -ne 0) { throw "解包本地 libSQL 数据库失败" }
    }
}

icacls $DataDir /inheritance:r /grant:r "*S-1-5-18:(OI)(CI)F" "*S-1-5-32-544:(OI)(CI)F" /T | Out-Null

foreach ($name in @("atrium-identityd", "atrium-syncsd", "atrium-archiver")) {
    sc.exe start $name 2>$null | Out-Null
}
Write-Host "恢复完成。"
