# WorkBuddy2API Panel 一键停止（Windows，PowerShell）
# 用法：右键「使用 PowerShell 运行」，或 powershell -ExecutionPolicy Bypass -File stop.ps1
$ErrorActionPreference = 'Stop'
Set-Location -Path $PSScriptRoot

$pidFile = Join-Path $PSScriptRoot 'data\wb2api.pid'
if (Test-Path $pidFile) {
    $pid = [int]((Get-Content $pidFile -Raw).Trim())
    $proc = Get-Process -Id $pid -ErrorAction SilentlyContinue
    if ($proc -and $proc.ProcessName -like 'wb2api*') {
        Stop-Process -Id $pid -Force
        Write-Host "[OK] 已停止 PID $pid"
    } else {
        Write-Host "[INFO] PID $pid 已不在或不是 wb2api"
    }
    Remove-Item $pidFile -Force
}

$config = Join-Path $PSScriptRoot 'config.json'
$port = 8766
if (Test-Path $config) {
    try {
        $cfg = Get-Content $config -Raw | ConvertFrom-Json
        if ($cfg.listen) { $port = [int](($cfg.listen -split ':')[-1]) }
    } catch {}
}
$existing = Get-NetTCPConnection -LocalPort $port -State Listen -ErrorAction SilentlyContinue
if ($existing) {
    $pids = $existing.OwningProcess | Sort-Object -Unique
    foreach ($p in $pids) {
        $proc = Get-Process -Id $p -ErrorAction SilentlyContinue
        if ($proc -and $proc.ProcessName -like 'wb2api*') {
            Stop-Process -Id $p -Force
            Write-Host "[OK] 已停止残留监听 PID $p"
        } else {
            Write-Host "[WARN] 端口 $port 被非 wb2api 进程占用 (pid=$p)，未处理"
        }
    }
}
Write-Host '[DONE]'
