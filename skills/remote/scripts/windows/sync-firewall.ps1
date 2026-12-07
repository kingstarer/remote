#!/usr/bin/env pwsh
# sync-firewall.ps1 —— 让 9135 的入站规则与 config.json 里的客户机列表一致。
# 需管理员权限。幂等:每次都是「先删后建」，随时可重跑。
#
# 这是「三层纵深」的第一层(另外两层是应用层 IP 白名单和每请求签名)。它**不由程序
# 自动维护**:一个未签名的二进制自己改防火墙，是杀毒静态 ML 判木马的典型特征之一。
# 所以 `remoted client add/rm/enable/disable`、`deny add/rm` 之后请手动跑一次本脚本
# ——那些命令执行完也会提示你。
#
# 规则语义(与 config.json 严格对应):
#   · 拒绝规则先建:block 优先于 allow，所以 denyIPs 里的地址即便撞上 any 也进不来
#   · 允许规则只含 **未 disabled** 的客户机;disable 一台，跑一次本脚本它就被挡在外面
#   · 任一客户机的 ip 是 ""/any/0.0.0.0/0.0.0.0/0 → remoteip=any(退化成「只认签名」)
#   · 一台启用的客户机都没有 → 不建允许规则，端口对外完全关闭

[CmdletBinding()]
param(
  [string]$ConfigPath,          # 默认 %ProgramData%\remote\config.json
  [string]$Exe,                 # 默认 %ProgramData%\remote\remoted.exe
  [switch]$WhatIfOnly           # 只打印将要执行的 netsh 命令，不改动
)

$ErrorActionPreference = 'Stop'

$allowRule = 'remote-inbound'
$denyRule  = 'remote-inbound-deny'
$dataDir   = Join-Path $env:ProgramData 'remote'
if (-not $ConfigPath) { $ConfigPath = Join-Path $dataDir 'config.json' }
if (-not $Exe)        { $Exe        = Join-Path $dataDir 'remoted.exe' }

if (-not $WhatIfOnly -and -not ([Security.Principal.WindowsPrincipal][Security.Principal.WindowsIdentity]::GetCurrent()).IsInRole('Administrators')) {
  throw '需要管理员权限(改防火墙)。只想看会执行什么，加 -WhatIfOnly。'
}
if (-not (Test-Path -LiteralPath $ConfigPath)) { throw "找不到配置:$ConfigPath" }

$cfg  = Get-Content -LiteralPath $ConfigPath -Raw | ConvertFrom-Json
$port = ($cfg.listen -split ':')[-1]
if (-not $port) { throw "config.json 的 listen 解析不出端口:$($cfg.listen)" }

function Test-AnyRule([string]$r) {
  $r = "$r".Trim()
  return ($r -eq '' -or $r -ieq 'any' -or $r -eq '0.0.0.0' -or $r -eq '0.0.0.0/0')
}

$cmds = New-Object System.Collections.Generic.List[string[]]
$cmds.Add(@('advfirewall','firewall','delete','rule',"name=$allowRule"))
$cmds.Add(@('advfirewall','firewall','delete','rule',"name=$denyRule"))

$deny = @($cfg.denyIPs | Where-Object { "$_".Trim() })
if ($deny.Count -gt 0) {
  $cmds.Add(@('advfirewall','firewall','add','rule',"name=$denyRule",'dir=in','action=block',
              'protocol=TCP',"localport=$port","remoteip=$($deny -join ',')","program=$Exe",'enable=yes'))
}

$anySource = $false
$ips = @()
foreach ($c in @($cfg.clients)) {
  if ($c.disabled) { continue }
  if (Test-AnyRule $c.ip) { $anySource = $true } else { $ips += "$($c.ip)".Trim() }
}
if ($anySource -or $ips.Count -gt 0) {
  $remoteip = if ($anySource) { 'any' } else { $ips -join ',' }
  $cmds.Add(@('advfirewall','firewall','add','rule',"name=$allowRule",'dir=in','action=allow',
              'protocol=TCP',"localport=$port","remoteip=$remoteip","program=$Exe",'enable=yes'))
} else {
  Write-Host '没有已启用的客户机 —— 不建允许规则，端口对外关闭。'
}

foreach ($c in $cmds) {
  if ($WhatIfOnly) { Write-Host "netsh $($c -join ' ')"; continue }
  # 删除不存在的规则会返回非 0，这是正常的，不当成错误。
  $null = & netsh @c 2>&1
}

if (-not $WhatIfOnly) {
  # 回显用 cmdlet，不去解析 netsh 的输出:它的字段名随系统显示语言变（中文版是「远程 IP」
  # 而不是 RemoteIP），按英文字段名去 Select-String 在非英文系统上会静默匹配不到。
  Write-Host "已同步:port=$port program=$Exe"
  foreach ($n in $allowRule, $denyRule) {
    $r = Get-NetFirewallRule -DisplayName $n -ErrorAction SilentlyContinue
    if ($r) {
      $addr = (($r | Get-NetFirewallAddressFilter).RemoteAddress -join ',')
      Write-Host ("  {0,-20} {1,-5} from {2}" -f $n, $r.Action, $addr)
    } else {
      Write-Host ("  {0,-20} (无此规则)" -f $n)
    }
  }
}
