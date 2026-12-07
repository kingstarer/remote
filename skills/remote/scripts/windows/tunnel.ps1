#!/usr/bin/env pwsh
# tunnel.ps1 —— 被控机不在控制机同一网段时，由**被控机主动**建立 SSH 反向隧道。
# 背景与安全权衡见 references/tunnel.md。
#
# 两种用法：
#   1) 直接跑（前台，Ctrl-C 结束）——先这样跑通，确认能连上再说：
#        pwsh -File tunnel.ps1 -SshHost <控制机IP> -SshUser <用户>
#   2) 做成登录计划任务常驻（**需要你显式加 -RegisterTask，安装脚本不会替你做**）：
#        pwsh -File tunnel.ps1 -SshHost <控制机IP> -SshUser <用户> -RegisterTask
#
# 为什么不在 install.ps1 里自动建这个任务：建持久化计划任务是改机器的动作，一律由你
# 看过脚本之后显式执行；而且是否需要隧道取决于网络拓扑，装机时并不知道。
#
# Linux 对应做法：systemd user unit + autossh，或 `ssh -R` 配 Restart=always。

[CmdletBinding()]
param(
  [Parameter(Mandatory = $true)][string]$SshHost,  # 控制机地址（隧道的落地机，跑着 sshd）
  [string]$SshUser,                                # 控制机上的登录用户；省略则用 ssh 配置里的默认
  [int]$ControlPort = 19135,                       # 控制机上的落地端口，客户端连它
  [int]$LocalPort   = 9135,                        # 本机 remoted 的端口
  [string]$IdentityFile,                           # 私钥路径；省略用 ssh 默认的
  [int]$RetrySeconds = 15,                         # 断线后隔多久重连（ssh -R 自己不会重连）
  [switch]$AcceptNewHostKey,                       # 首次连接自动接受主机密钥（见下方说明，默认关）
  [switch]$RegisterTask,                           # 建登录计划任务常驻，而不是前台跑
  [string]$TaskName = 'remote-tunnel'
)

$ErrorActionPreference = 'Stop'

$target = if ($SshUser) { "$SshUser@$SshHost" } else { $SshHost }
$fwd    = "${ControlPort}:127.0.0.1:${LocalPort}"

$sshArgs = @(
  '-N', '-T',                       # 不执行命令、不要 tty，只做转发
  '-R', $fwd,
  # 端口被占时明着失败，而不是「连上了但没转发」——后者会让你以为隧道在、实际连不通
  '-o', 'ExitOnForwardFailure=yes',
  # 让断线能被及时发现，否则挂死的连接会一直占着
  '-o', 'ServerAliveInterval=30',
  '-o', 'ServerAliveCountMax=3',
  '-o', 'BatchMode=yes'             # 绝不弹密码提示：没配好免密就直接失败，而不是挂住
)
if ($AcceptNewHostKey) { $sshArgs += @('-o', 'StrictHostKeyChecking=accept-new') }
if ($IdentityFile)     { $sshArgs += @('-i', $IdentityFile) }
$sshArgs += $target

# ── 建计划任务（只有显式 -RegisterTask 才走这里）───────────────────────────
if ($RegisterTask) {
  $dataDir = Join-Path $env:ProgramData 'remote'
  $dest    = Join-Path $dataDir 'tunnel.ps1'
  New-Item -ItemType Directory -Force -Path $dataDir | Out-Null
  if ((Resolve-Path -LiteralPath $PSCommandPath).Path -ne $dest) {
    Copy-Item -LiteralPath $PSCommandPath -Destination $dest -Force
  }

  $pwshExe = (Get-Process -Id $PID).Path
  $inner   = "-NoProfile -NonInteractive -ExecutionPolicy Bypass -File `"$dest`"" +
             " -SshHost $SshHost -ControlPort $ControlPort -LocalPort $LocalPort -RetrySeconds $RetrySeconds"
  if ($SshUser)         { $inner += " -SshUser $SshUser" }
  if ($IdentityFile)    { $inner += " -IdentityFile `"$IdentityFile`"" }
  if ($AcceptNewHostKey){ $inner += ' -AcceptNewHostKey' }

  schtasks /Create /TN $TaskName /SC ONLOGON /DELAY 0000:15 /TR "`"$pwshExe`" $inner" /F | Out-Null

  # 这个任务和 remoted 那个不一样：隧道进程要一直活着，schtasks 默认的 72 小时
  # ExecutionTimeLimit 会真的把它杀掉。remoted 的登录任务不受影响是因为 `remoted start`
  # 派生子进程后立即退出、任务实例一秒就结束，这里不是。
  $t = Get-ScheduledTask -TaskName $TaskName
  $t.Settings.ExecutionTimeLimit         = 'PT0S'   # 不限时
  $t.Settings.DisallowStartIfOnBatteries = $false
  $t.Settings.StopIfGoingOnBatteries     = $false
  $t.Settings.StartWhenAvailable         = $true
  $t.Settings.MultipleInstances          = 'IgnoreNew'
  Set-ScheduledTask -InputObject $t | Out-Null

  Write-Host "已建任务 $TaskName（登录触发，延迟 15 秒，不限时长，断线自动重连）"
  Write-Host "  脚本 -> $dest"
  Write-Host "  转发 -> 控制机 $target 的 127.0.0.1:$ControlPort  =>  本机 127.0.0.1:$LocalPort"
  Write-Host ''
  Write-Host '现在就起一次（不必等下次登录）:'
  Write-Host "  schtasks /Run /TN $TaskName"
  Write-Host '控制机那边建档案:'
  Write-Host "  remote server add <名> --addr 127.0.0.1:$ControlPort --host $env:COMPUTERNAME"
  Write-Host '再在本机登记该控制机的公钥（注意 --ip 127.0.0.1，且不要带 --mac）:'
  Write-Host "  remoted client add --name tunnel-<控制机名> --ip 127.0.0.1 --pubkey <对方 keygen 的公钥>"
  return
}

# ── 前台运行：断了就重连 ────────────────────────────────────────────────
# BatchMode=yes 意味着免密没配好会立刻失败而不是卡住。首次连接如果控制机不在
# known_hosts 里，ssh 会拒绝而不是提示 yes/no —— 先手工 ssh 一次把主机密钥记下来，
# 或者明确接受风险加 -AcceptNewHostKey。
$logDir = Join-Path $env:ProgramData 'remote\logs'
New-Item -ItemType Directory -Force -Path $logDir | Out-Null
$log = Join-Path $logDir 'tunnel.log'

function Write-Log([string]$msg) {
  $line = "{0} {1}" -f (Get-Date -Format 'yyyy-MM-ddTHH:mm:sszzz'), $msg
  Write-Host $line
  Add-Content -LiteralPath $log -Value $line
}

Write-Log "tunnel start: -R $fwd $target"
while ($true) {
  & ssh @sshArgs
  $code = $LASTEXITCODE
  Write-Log "ssh exited ($code); retrying in ${RetrySeconds}s"
  Start-Sleep -Seconds $RetrySeconds
}
