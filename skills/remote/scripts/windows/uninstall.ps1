#!/usr/bin/env pwsh
# uninstall.ps1 —— 撤掉 install.ps1 做过的机器改动。需管理员权限。
#
# 默认**保留** %ProgramData%\remote 下的配置与密钥(重装后照常能用);要连它们一起
# 删，加 -Purge。和 install.ps1 一样，这些动作放在脚本里而不在程序里。
#
# 例:
#   pwsh -File uninstall.ps1              # 删计划任务 + 防火墙规则，留配置
#   pwsh -File uninstall.ps1 -Purge       # 连配置、密钥、日志一起删

[CmdletBinding()]
param(
  [switch]$Purge   # 连 %ProgramData%\remote 整个目录一起删
)

$ErrorActionPreference = 'Stop'

if (-not ([Security.Principal.WindowsPrincipal][Security.Principal.WindowsIdentity]::GetCurrent()).IsInRole('Administrators')) {
  throw '需要管理员权限:删计划任务和防火墙规则都要提权。'
}

$taskName     = 'remote'
$watchdogName = 'remote-watchdog'
$allowRule    = 'remote-inbound'
$denyRule     = 'remote-inbound-deny'
$dataDir      = Join-Path $env:ProgramData 'remote'
$exe          = Join-Path $dataDir 'remoted.exe'

# 先停守护进程，否则文件占用会让 -Purge 删不干净。
if (Test-Path -LiteralPath $exe) {
  try { & $exe stop 2>&1 | Out-Null } catch { Write-Host "stop 失败(可能本来就没跑):$_" }
}

foreach ($n in $taskName, $watchdogName) {
  # 任务不存在时 schtasks 返回非 0，属正常。
  $null = schtasks /Delete /TN $n /F 2>&1
  Write-Host "task -  $n"
}

foreach ($r in $allowRule, $denyRule) {
  $null = netsh advfirewall firewall delete rule name=$r 2>&1
  Write-Host "fw   -  $r"
}

if ($Purge) {
  if (Test-Path -LiteralPath $dataDir) {
    Remove-Item -LiteralPath $dataDir -Recurse -Force
    Write-Host "data -  $dataDir(已连配置和密钥一起删除)"
  }
} else {
  Write-Host ''
  Write-Host "配置与密钥保留在 $dataDir —— 重装后可直接沿用。要一并删除:-Purge"
}
