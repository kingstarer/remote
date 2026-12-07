#!/usr/bin/env pwsh
# watchdog.ps1 —— 探活 + 自愈。由计划任务 remote-watchdog 以 SYSTEM 每 5 分钟调用。
# install.ps1 会把本文件复制到 %ProgramData%\remote\ 并让任务指向那一份。
#
# 为什么是脚本而不是 `remoted watchdog` 子命令:
#   触发计划任务(schtasks /Run)这类动作一律不放进二进制——连"运行一个已存在的
#   任务"也不放。这样 remoted.exe 里不出现任何 schtasks 字样，杀毒静态模型少一个
#   可疑特征；而且这段逻辑很短，放在脚本里谁都能看懂它到底会做什么。
#
# 为什么要借计划任务来重启，而不是直接跑 remoted start:
#   本脚本跑在 SYSTEM / session 0。从这里直接起进程，守护进程会落在 session 0，
#   截图全黑、剪贴板读不到。`schtasks /Run /TN remote` 触发的是那个「跑在交互用户
#   会话」的登录任务，起出来的进程才在正确的会话里。
#
# 注意:没人登录时这一步必然失败(登录任务是「仅在用户登录时运行」)，任务计划日志
#   会记一条事件 332「用户未登录」。那是预期的，不是故障——人一登录，登录触发器
#   (事件 119)自己就会把 remoted 起起来。

$ErrorActionPreference = 'Stop'

$taskName = 'remote'
$cfgPath  = Join-Path $env:ProgramData 'remote\config.json'

$port = '9135'
if (Test-Path -LiteralPath $cfgPath) {
  try {
    $listen = (Get-Content -LiteralPath $cfgPath -Raw | ConvertFrom-Json).listen
    if ($listen) { $port = ($listen -split ':')[-1] }
  } catch {
    # 配置读不出来就按默认端口探，别因为这个让看门狗整个失效
  }
}

$healthy = $false
try {
  $r = Invoke-WebRequest -Uri "http://127.0.0.1:$port/ping" -TimeoutSec 3 -UseBasicParsing
  $healthy = ($r.StatusCode -eq 200)
} catch {
  $healthy = $false
}

if ($healthy) { exit 0 }

Write-Error 'watchdog: listener down, restarting logon task' -ErrorAction Continue
schtasks /Run /TN $taskName | Out-Null
exit $LASTEXITCODE
