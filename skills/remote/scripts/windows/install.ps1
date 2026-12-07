#!/usr/bin/env pwsh
# install.ps1 —— 把 remoted 装成「登录即启动」的后台守护进程。需管理员权限。
#
# ─ 为什么这些动作在脚本里、而不在 remoted.exe 里 ─────────────────────────────
# 「把自己复制到 ProgramData」+「建登录持久化计划任务」+「改防火墙」这几样凑在一个
# 未签名、低流行度的二进制里，是杀毒软件静态 ML 模型看重的信号(本项目 2026-09-15
# 被 Windows Defender 判成 Trojan:Win32/Bearfoos.A!ml 隔离过一次;不过那类判定会随
# 模型更新自行改变，不必预期它必然发生)。
# 更主要的理由是:放在脚本里，你能在提权执行前把每一行看完;程序本身只做建目录、
# 写配置、监听、跑命令、写日志这些常规动作。
#
# ─ 本脚本做什么(全部幂等，重复跑安全) ───────────────────────────────────────
#   1. 复制 remoted.exe 到 %ProgramData%\remote\ —— 计划任务需要一个稳定路径
#   2. 给该目录设 ACL(当前用户 + SYSTEM，允许继承)，之后程序写进去的 config.json
#      自动继承，程序本身不必再调 icacls
#   3. 调 `remoted init` 写 config.json 并登记第一台控制机(唯一碰配置的一步)
#   4. 建两个计划任务:remote(登录触发 → remoted start)
#                     remote-watchdog(SYSTEM，每 5 分钟 → watchdog.ps1)
#
# 防火墙不在这里:装完按末尾提示单独跑 sync-firewall.ps1。分开是刻意的——改防火墙
# 应该永远是一个你明确点头的动作，而不是安装的副作用。
#
# Linux 对应做法(服务端支持 Linux 后补 scripts/linux/):计划任务 → systemd user
# unit(必须 --user，同样因为需要图形会话)，netsh → nftables/ufw，icacls → chmod。
#
# 例:
#   pwsh -File install.ps1 -ClientIP 192.0.2.135 -ClientName client-a `
#        -ClientPubkey <控制机 keygen 打印的公钥> -ClientMAC 00-00-5E-00-53-2A

[CmdletBinding()]
param(
  [Parameter(Mandatory = $true)][string]$ClientIP,  # 允许连入的控制机 LAN IP(可 CIDR，或 any 表示不限来源)
  [string]$ClientName = 'client-a',                 # 给那台控制机起的名字
  [string]$ClientPubkey,                            # 控制机 `remote --server <名> keygen` 打印的公钥
  [string]$ClientMAC,                               # 控制机 MAC，证书模式下绑定用
  [string]$Listen,                                  # 监听地址，默认 0.0.0.0:9135
  [string]$Exe,                                     # remoted.exe 源文件，默认取本脚本的 ..\..\bin\remoted.exe
  [string]$LogonDelay = '0000:10',                  # 登录后等多久再起（schtasks 的 mmmm:ss 格式）
  [switch]$Force                                    # 已有 config.json 时也重写
)

$ErrorActionPreference = 'Stop'

if (-not ([Security.Principal.WindowsPrincipal][Security.Principal.WindowsIdentity]::GetCurrent()).IsInRole('Administrators')) {
  throw '需要管理员权限:建计划任务和设 ACL 都要提权。'
}

$taskName     = 'remote'
$watchdogName = 'remote-watchdog'
$dataDir      = Join-Path $env:ProgramData 'remote'
$dest         = Join-Path $dataDir 'remoted.exe'
$watchdogDest = Join-Path $dataDir 'watchdog.ps1'

$skillRoot = Split-Path -Parent (Split-Path -Parent $PSScriptRoot)   # …\skills\remote
if (-not $Exe) { $Exe = Join-Path $skillRoot 'bin\remoted.exe' }
if (-not (Test-Path -LiteralPath $Exe)) { throw "找不到 remoted.exe:$Exe(用 -Exe 指定)" }

$watchdogSrc = Join-Path $PSScriptRoot 'watchdog.ps1'
if (-not (Test-Path -LiteralPath $watchdogSrc)) { throw "找不到 watchdog.ps1:$watchdogSrc" }

# 1) 放一份到稳定路径。计划任务不能指向仓库/技能包里的副本——那个位置会被重新部署、
#    移动或删除，任务就会静默失效。
New-Item -ItemType Directory -Force -Path $dataDir | Out-Null

# 2) 目录 ACL:只给当前用户和 SYSTEM，并允许继承。程序之后原子重写 config.json
#    (临时文件 + 改名)时新文件从目录继承，所以程序自己不需要调 icacls。
$me = if ($env:USERNAME) { $env:USERNAME } else { '*S-1-5-32-544' }  # 兜底:Administrators
icacls $dataDir /inheritance:r /grant:r '*S-1-5-18:(OI)(CI)F' "${me}:(OI)(CI)F" | Out-Null
Write-Host "acl  -> $dataDir(仅 $me + SYSTEM，子文件继承)"

if ((Resolve-Path -LiteralPath $Exe).Path -ne $dest) {
  Copy-Item -LiteralPath $Exe -Destination $dest -Force
}
Copy-Item -LiteralPath $watchdogSrc -Destination $watchdogDest -Force
Write-Host "exe  -> $dest"
Write-Host "wdog -> $watchdogDest"

# 3) 写配置 + 登记第一台控制机。这步交给程序自己做:它要校验公钥/MAC 格式、必要时
#    生成过渡期共享密钥、并与已有配置合并。
$initArgs = @('init', '--client-ip', $ClientIP, '--client-name', $ClientName)
if ($ClientPubkey) { $initArgs += @('--client-pubkey', $ClientPubkey) }
if ($ClientMAC)    { $initArgs += @('--client-mac',    $ClientMAC) }
if ($Listen)       { $initArgs += @('--listen',        $Listen) }
if ($Force)        { $initArgs += '--force' }
& $dest @initArgs
if ($LASTEXITCODE) { throw "remoted init 失败(退出码 $LASTEXITCODE)" }

# 4) 计划任务。
#    登录触发而不是开机触发是刻意的:截图和剪贴板需要交互会话，守护进程不可能早于
#    登录起来。装成 Windows 服务会落到 session 0，截图全黑、剪贴板读不到。
$pwshExe = (Get-Process -Id $PID).Path   # 用当前这个 PowerShell，避免假设 pwsh 在 PATH
#    /DELAY 是为了等会话铺好再起:登录那一刻，映射的网络盘、用户 PATH、profile 环境变量
#    都还没就绪。守护进程若抢在前面启动，这些在它**以及它派生的每一条命令**里都看不到，
#    表现是「昨天还好好的，今天这个盘符不见了」这类难查的偶发问题。-LogonDelay 可调。
schtasks /Create /TN $taskName /SC ONLOGON /DELAY $LogonDelay /RL HIGHEST /TR "`"$dest`" start" /F | Out-Null
schtasks /Create /TN $watchdogName /SC MINUTE /MO 5 /RU SYSTEM /RL HIGHEST `
         /TR "`"$pwshExe`" -NoProfile -NonInteractive -ExecutionPolicy Bypass -File `"$watchdogDest`"" /F | Out-Null

#    schtasks 有两个默认值对守护进程是错的，而且在台式机上永远看不出来:
#      · 电池条件默认「用电池时不启动 / 转到电池就停」——笔记本拔掉电源后 remoted
#        会干脆起不来。台式机没有电池、读作「接着交流电」，所以最容易漏。
#      · StartWhenAvailable 默认 false——睡眠期间错过的看门狗周期会被丢弃，而不是
#        唤醒后补跑(任务计划日志里的事件 153)。
foreach ($n in $taskName, $watchdogName) {
  $t = Get-ScheduledTask -TaskName $n
  $t.Settings.DisallowStartIfOnBatteries = $false
  $t.Settings.StopIfGoingOnBatteries     = $false
  $t.Settings.StartWhenAvailable         = $true
  Set-ScheduledTask -InputObject $t | Out-Null
}
Write-Host "task -> $taskName(登录触发) + $watchdogName(SYSTEM，每 5 分钟探活自愈)"

Write-Host ''
Write-Host '装好了。现在启动:'
Write-Host "  & '$dest' start"
Write-Host ''
Write-Host '建议再加一层纵深:把该端口的入站限定到已登记的客户机源 IP + 本程序。'
Write-Host '规则由 config.json 生成，脚本幂等，随时可重跑:'
Write-Host "  pwsh -File '$(Join-Path $PSScriptRoot 'sync-firewall.ps1')'"
Write-Host '以后每次 client add / rm / enable / disable / deny 之后再跑一次，规则就不会漂。'

Write-Host ''
Write-Host '如果控制机和本机不在同一网段，直连连不上，可以让本机主动建 SSH 反向隧道。'
Write-Host '同样是你自己决定要不要建、什么时候建，本脚本不会替你做:'
Write-Host "  pwsh -File '$(Join-Path $PSScriptRoot 'tunnel.ps1')' -SshHost <控制机IP> -SshUser <用户>"
Write-Host '  先这样前台跑通，确认连得上；再加 -RegisterTask 做成登录计划任务常驻。'
Write-Host '  背景与安全权衡见技能文档 references/tunnel.md。'
