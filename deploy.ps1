#!/usr/bin/env pwsh
# deploy.ps1 —— 在被控机本机:现编 remoted → 停 → 覆盖已安装的 exe → 重启 → 查状态。
# 放在 remote 模块根(与 go.mod、build.ps1 同级)。前提:已 `remoted install` 过。
# 只更新服务端 remoted;客户端 remote.exe 由 build.ps1 一并编好在 skills/remote/bin,自行 scp 分发。
$ErrorActionPreference = 'Stop'
$root    = $PSScriptRoot
$dataDir = Join-Path $env:ProgramData 'remote'          # 安装目录 = %ProgramData%\remote
$install = Join-Path $dataDir 'remoted.exe'

if (-not (Test-Path (Join-Path $dataDir 'config.json'))) {
  throw "尚未安装:$dataDir 下无 config.json。请先跑一次:remoted install --client-ip <hubIP> --client-name <名>"
}

# 测试闸:单测不过就不部署(先测,免得测挂了还把 daemon 停了)。
Write-Host '== test ==' -ForegroundColor Cyan
$go = (Get-Command go -ErrorAction SilentlyContinue).Source
if (-not $go) {
  foreach ($c in @('C:\Program Files\Go\bin\go.exe', "$env:LOCALAPPDATA\Programs\Go\bin\go.exe")) {
    if (Test-Path $c) { $go = $c; break }
  }
}
if (-not $go) { throw '找不到 go,无法跑测试' }
Push-Location $root
& $go test ./...
$testsOK = ($LASTEXITCODE -eq 0)
Pop-Location
if (-not $testsOK) { throw '单元测试未通过,已中止部署(未停机、未覆盖)。修好再来。' }

Write-Host '== build ==' -ForegroundColor Cyan
& (Join-Path $root 'build.ps1')
$fresh = Join-Path $root 'skills\remote\bin\remoted.exe'
if (-not (Test-Path $fresh)) { throw "没编出 $fresh" }

Write-Host '== stop (释放文件占用) ==' -ForegroundColor Cyan
if (Test-Path $install) { try { & $install stop 2>&1 | Out-Null } catch {} }
Get-Process remoted -ErrorAction SilentlyContinue | Stop-Process -Force
Start-Sleep -Seconds 1

Write-Host '== overwrite ==' -ForegroundColor Cyan
Copy-Item $fresh $install -Force
Write-Host "  $fresh`n  -> $install"

Write-Host '== start ==' -ForegroundColor Cyan
& $install start
& $install status
