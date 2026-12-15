#Requires -RunAsAdministrator
param([string]$DataDir = "")
$ErrorActionPreference = "Stop"
$InstallDir = "C:\Program Files\Atrium"
if (-not $DataDir) { $DataDir = "data" }
if (-not [System.IO.Path]::IsPathRooted($DataDir)) { $DataDir = Join-Path $InstallDir $DataDir }
$DataDir = [System.IO.Path]::GetFullPath($DataDir)
$EnvFile = Join-Path $DataDir "atrium.env"
if (-not (Test-Path $EnvFile)) { throw "未找到 $EnvFile" }

function Read-EnvFile {
    param([string]$Path)
    $values = @{}
    Get-Content $Path | ForEach-Object {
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
    return $values
}

$values = Read-EnvFile $EnvFile
$dsn = $values['ATRIUM_DATABASE_URL']
if (-not $dsn) { throw "环境文件缺少 ATRIUM_DATABASE_URL" }

if ($dsn -match '^(?i)postgres(ql)?://') {
    $backend = 'postgres'
} elseif ($dsn -match '^(?i)libsql://') {
    throw "远程 libSQL（Turso）由 Turso 托管备份，本脚本不提供回退。请使用 Turso 控制台、Turso 计划备份或 turso db dump 完成数据库备份，再单独备份数据目录。"
} elseif ($dsn -match '^(?i)file:' -or $dsn -match '^[A-Za-z]:[\\/]' -or $dsn -notmatch '://') {
    if ($dsn -match '^[A-Za-z][A-Za-z0-9+.-]*:' -and $dsn -notmatch '^(?i)file:' -and $dsn -notmatch '^[A-Za-z]:[\\/]') {
        throw "不支持的数据库地址协议：$dsn"
    }
    $backend = 'libsql-local'
} else {
    throw "不支持的数据库地址协议：$dsn"
}

$stamp = (Get-Date).ToUniversalTime().ToString("yyyyMMddTHHmmssZ")
$out = Join-Path (Split-Path -Parent $PSScriptRoot) "backups-native\$stamp"
New-Item -ItemType Directory -Force -Path $out | Out-Null

if ($backend -eq 'postgres') {
    & pg_dump --clean --if-exists -f (Join-Path $out "database.sql") $dsn
    if ($LASTEXITCODE -ne 0) { throw "pg_dump 失败" }
} else {
    $dbPath = $dsn
    if ($dsn -match '^(?i)file:') {
        $dbPath = $dsn.Substring(5)
        if ($dbPath -match '^///?([A-Za-z]:.*)$') { $dbPath = $matches[1] }
        elseif ($dbPath -match '^/([A-Za-z]:.*)$') { $dbPath = $matches[1] }
        $dbPath = $dbPath.Replace('/', '\')
    }
    $dbPath = [System.IO.Path]::GetFullPath($dbPath)
    if (-not (Test-Path $dbPath)) { throw "未找到本地 libSQL 数据库文件：$dbPath" }
    $dbDir = Split-Path -Parent $dbPath
    $dbBase = Split-Path -Leaf $dbPath

    $sqlite = Get-Command sqlite3 -ErrorAction SilentlyContinue
    if ($sqlite) {
        $tmp = Join-Path $dbDir (".atrium-backup-" + [Guid]::NewGuid().ToString("N") + ".db")
        & $sqlite.Source $dbPath ".backup '$tmp'"
        if ($LASTEXITCODE -ne 0) {
            if (Test-Path $tmp) { Remove-Item -Force $tmp }
            throw "sqlite3 .backup 失败"
        }
        $gzPath = Join-Path $out "database.db.gz"
        $in = [System.IO.File]::OpenRead($tmp)
        try {
            $outStream = [System.IO.File]::Create($gzPath)
            try {
                $gz = New-Object System.IO.Compression.GZipStream($outStream, [System.IO.Compression.CompressionLevel]::Optimal)
                try { $in.CopyTo($gz) } finally { $gz.Dispose() }
            } finally { $outStream.Dispose() }
        } finally { $in.Dispose() }
        Remove-Item -Force $tmp
    } else {
        $services = @("atrium-identityd", "atrium-syncsd", "atrium-archiver")
        $stopped = @()
        try {
            foreach ($name in $services) {
                $state = & sc.exe query $name 2>$null
                if ($LASTEXITCODE -eq 0 -and ($state -join "`n") -match 'RUNNING') {
                    & sc.exe stop $name | Out-Null
                    $stopped += $name
                }
            }
            Start-Sleep -Seconds 2
            $files = @()
            foreach ($suffix in @("", "-wal", "-shm")) {
                if (Test-Path (Join-Path $dbDir ($dbBase + $suffix))) { $files += ($dbBase + $suffix) }
            }
            & tar.exe -czf (Join-Path $out "database.db.tar.gz") -C $dbDir @files
            if ($LASTEXITCODE -ne 0) { throw "打包本地 libSQL 数据库失败" }
        } finally {
            foreach ($name in $stopped) { & sc.exe start $name 2>$null | Out-Null }
        }
    }
}

$DataRelative = $DataDir.Substring(3)
& tar.exe -C C:\ --exclude="$DataRelative\logs" -czf (Join-Path $out "config-data.tar.gz") $DataRelative
if ($LASTEXITCODE -ne 0) { throw "打包配置失败" }

Write-Host "备份完成：$out"
Write-Host "config-data.tar.gz 含私钥与一次性凭据，必须加密存放。"
