# WorkBuddy2API Panel 一键启动（Windows，PowerShell）
# 用法：右键「使用 PowerShell 运行」，或 powershell -ExecutionPolicy Bypass -File start.ps1
# 后台启动 wb2api.exe，日志写到 data\wb2api.log，不弹 cmd 窗口。
$ErrorActionPreference = 'Stop'
Set-Location -Path $PSScriptRoot

$config = Join-Path $PSScriptRoot 'config.json'
$port = 8766
$key = ''
if (Test-Path $config) {
    try {
        $cfg = Get-Content $config -Raw | ConvertFrom-Json
        if ($cfg.listen) { $port = [int](($cfg.listen -split ':')[-1]) }
        if ($cfg.api_key) { $key = $cfg.api_key }
    } catch { Write-Host "[WARN] config.json 解析失败，用默认端口 $port" }
}

# 已有监听则只开面板（不重复启动）
$existing = Get-NetTCPConnection -LocalPort $port -State Listen -ErrorAction SilentlyContinue
if ($existing) {
    Write-Host "[OK] 服务已在运行（pid: $(($existing.OwningProcess | Sort-Object -Unique) -join ', ')）"
    Write-Host "[OK] 面板: http://127.0.0.1:$port/panel/"
    if ($key) { Write-Host "[KEY] 面板密钥: $key" }
    exit 0
}

$exe = Join-Path $PSScriptRoot 'wb2api.exe'
# 源码比二进制新则自动重编译（二进制不存在也编译）。
# 只判断 Test-Path 会导致「源码改了但旧 exe 还在 → 永远启动旧程序」。
$needBuild = -not (Test-Path $exe)
if (-not $needBuild) {
    $exeStamp = (Get-Item $exe).LastWriteTimeUtc
    $srcDirs = @('cmd', 'internal')
    foreach ($d in $srcDirs) {
        $dir = Join-Path $PSScriptRoot $d
        if (Test-Path $dir) {
            $newer = Get-ChildItem -Path $dir -Recurse -File -Filter '*.go' -ErrorAction SilentlyContinue |
                Where-Object { $_.LastWriteTimeUtc -gt $exeStamp -and $_.Name -notlike '*_test.go' } | Select-Object -First 1
            if ($newer) { $needBuild = $true; break }
        }
    }
    if (-not $needBuild) {
        foreach ($f in @('go.mod', 'go.sum')) {
            $p = Join-Path $PSScriptRoot $f
            if ((Test-Path $p) -and ((Get-Item $p).LastWriteTimeUtc -gt $exeStamp)) { $needBuild = $true; break }
        }
    }
}
if ($needBuild) {
    Write-Host '[BUILD] 源码已更新，编译中...'
    # 注入版本（与 Release tag 同格式 YYYY.M.D.HHMM），使面板可比较/可升级。
    $buildVer = [System.TimeZoneInfo]::ConvertTimeBySystemTimeZoneId([DateTime]::UtcNow, 'China Standard Time').ToString('yyyy.M.d.HHmm')
    go build -ldflags="-X main.appVersion=$buildVer" -o wb2api.exe ./cmd/server
    if ($LASTEXITCODE -ne 0) { Write-Error '编译失败，已停止启动（避免启动旧二进制）'; exit 1 }
}

New-Item -ItemType Directory -Force -Path (Join-Path $PSScriptRoot 'data') | Out-Null
$log = Join-Path $PSScriptRoot 'data\wb2api.log'
Write-Host "[START] 启动服务，日志 -> $log"
$proc = Start-Process -FilePath $exe -WorkingDirectory $PSScriptRoot `
    -RedirectStandardOutput $log -RedirectStandardError $log -PassThru -WindowStyle Hidden
$proc.Id | Out-File -FilePath (Join-Path $PSScriptRoot 'data\wb2api.pid') -Encoding ascii -NoNewline

for ($i = 0; $i -lt 60; $i++) {
    if (Get-NetTCPConnection -LocalPort $port -State Listen -ErrorAction SilentlyContinue) {
        Write-Host "[OK] 面板: http://127.0.0.1:$port/panel/"
        if ($key) { Write-Host "[KEY] 面板密钥: $key" }
        exit 0
    }
    Start-Sleep -Milliseconds 500
}
Write-Host '[FAIL] 启动超时，日志末尾：'
Get-Content $log -Tail 40
exit 1
