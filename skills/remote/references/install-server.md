# 在被控机上部署 remoted(首次)

被控机 = 你要操控的那台 Windows(工作机/服务器)。装好 `remoted` 后,某台控制机就能用 `remote` 直连它。**只在 `remote ping` 连不上、确认该机没装 remoted 时才做这一套。**

## 前提
- 被控机是 **Windows / amd64**,你有该机**管理员**权限。
- 你有**某种现成办法**在被控机上跑命令 + 传文件来完成这次 bootstrap:物理登录、远程桌面、PsExec、或你手上别的远程通道皆可。装好 remoted 后就由 `remote` 接管,不再需要它。
- 传过去的是本技能自带的 `bin/remoted.exe`(服务端)**和 `scripts/windows/` 整个目录**——装机动作在脚本里,不在程序里(为什么见下)。客户端 `bin/remote.exe` 留在控制机。

## 需要什么
- **被控机 LAN IP**:控制机将来 `remote server add --addr <这个IP>:9135` 用。在被控机上 `ipconfig` 找那张局域网卡(别用 VMware/Hyper-V/WSL/代理的虚拟网卡)。
- **控制机的 LAN IP + 公钥 + MAC**:先在控制机上跑一次 `remote --server <名> keygen`,它会把这三样一起打印出来。**公钥是公开信息,随便怎么传都行。**

## 步骤
**① 先在控制机(控制机)上生成身份密钥**
```bash
remote server add <名> --addr <被控机IP>:9135 --host <被控机主机名> [--cwd <常用目录>]
remote --server <名> keygen        # 打印公钥 + 本机各 IP/MAC;私钥留在本机,永不外传
```

**② 再到被控机上安装(管理员)**

把技能包里的 `bin\remoted.exe` 和 `scripts\windows\` 一起传到被控机任意目录(例如 `C:\setup\remote\`),
保持 `bin\` 与 `scripts\` 的相对位置;然后**先读一遍 `install.ps1`**,再提权执行:

```powershell
pwsh -File scripts\windows\install.ps1 -ClientIP <HUB_IP> -ClientName <名> `
     -ClientPubkey <①打印的公钥> -ClientMAC <①里对应的MAC>
#   复制 exe 到 %ProgramData%\remote\、设目录 ACL、调 `remoted init` 写配置并登记这台控制机、
#   建登录计划任务 + SYSTEM 看门狗任务。可选 -Listen 0.0.0.0:9135 指定端口。
#   -ClientIP 可给 CIDR,或 any/0.0.0.0(不限来源 IP)。

& $env:ProgramData\remote\remoted.exe start    # 后台起,无控制台窗口
& $env:ProgramData\remote\remoted.exe status   # running pid=.. listen=.. version=..

pwsh -File scripts\windows\sync-firewall.ps1   # 建议:把该端口入站限定到已登记的客户机源 IP
```

> **为什么装机动作在脚本里而不在 `remoted.exe` 里**:「把自己复制进 ProgramData」+「建登录持久化
> 计划任务」+「改防火墙」这几样凑在一个未签名、低流行度的二进制里,正是杀毒软件**静态** ML 模型
> 判木马的典型画像——本工具就因此被 Windows Defender 判成 `Trojan:Win32/Bearfoos.A!ml`、连同两个
> 计划任务一起隔离过。拆到脚本里之后,这些命令连同它们的字符串都不在 exe 里了;而且你能在提权
> 执行前把每一行看完。程序自己只做建目录、写配置、监听、跑命令、写日志。
>
> 同理:`remoted init` **只写 `config.json`**,不碰机器;`remoted` 里没有 `install`/`uninstall`/
> `watchdog` 子命令了(看门狗是 `scripts/windows/watchdog.ps1`)。

> **改脚本时别去掉 UTF-8 BOM。** 这些 `.ps1` 都是**带 BOM** 的:Windows PowerShell 5.1 读
> 无 BOM 的 UTF-8 会按系统 ANSI 代码页(中文系统是 GBK)解码,中文注释变乱码、脚本直接
> 解析失败。pwsh 7 默认按 UTF-8 读,所以在它那儿完全看不出问题——很容易改完自测通过、
> 到别人机器上炸。

**③ 回控制机,直接用**
```bash
remote --server <名> run '"connected: " + $env:COMPUTERNAME'
remote server shortcut <名>        # 生成 remote<名> 包装:之后不必每次写 --server;
                                   # ① 里设过 --cwd 的话,远端短路径自动按它展开
```

> **整个过程不产生任何秘密**:`--client-pubkey` 登记的是公钥,`install` 不会打印 CLIENT KEY。私钥从头到尾没离开过控制机。
>
> 省掉 `--client-pubkey` 会走**共享密钥**路径(打印一把 key,只打印这一次)。这是长期支持的另一种凭证,不是临时方案;适合客户机上不方便先跑 `keygen` 的场景。两者的取舍见 `auth.md`。

> **不要装成 Windows 服务**:SYSTEM/session-0 会导致截图黑屏、剪贴板读不到、盘符/PATH 不对。`install.ps1` 建的是"登录触发、跑在交互用户会话"的计划任务,这是刻意的,必须有用户登录。

### 什么时候起、什么时候不起(看任务计划日志之前先读这段)

- **remoted 是「有人登录之后」才起,不是开机就起。** 这是上一条设计的直接后果:**开机到有人登录之间,`remote` 连不上——这不是故障**。想让它更早可用,只能放弃截图/剪贴板(装成服务跑 session 0),两者不可兼得。
- **日志里那条「当满足启动条件时用户 X 未登录,任务计划程序没有启动任务 `emote`」(事件 332)是预期的**,不是要修的错误:那是看门狗在登录前尝试拉起登录任务、被正确拒绝。人一登录,事件 119 就会把它起起来。照着 332 去"修"登录触发器会修错方向——先看有没有对应的 119。
- **看门狗救不了登录前的场景**:它跑在 SYSTEM,而登录任务是「仅在用户登录时运行」,所以给看门狗加开机触发器同样拉不起 remoted。它的价值是登录**之后**守护进程挂了能在 5 分钟内自愈。
- **登录任务的实例只活约一秒**:`remoted start` 派生无窗口子进程后立即退出,任务实例随即"已完成"(日志里 100/102 同秒配对)。所以**执行时限 `ExecutionTimeLimit` 对守护进程不起作用**,不用去调它——没有长跑的实例可杀。

> `install.ps1` 会自动放开两个 `schtasks` 默认值,不需要手工改:**电池条件**(默认是"用电池时不启动、转到电池就停",在**笔记本**上会让 remoted 干脆起不来;台式机没有电池、永远看不到这个问题,所以特别容易漏)和 **`StartWhenAvailable`**(睡眠期间错过的看门狗周期改为唤醒后补跑)。
>
> **不要把登录触发器绑死成某个用户名**:默认的"任何用户登录都触发"更通用,绑定之后换个账号登录就不再启动,而账号名每台机器都不一样。

> **杀毒软件偶尔会把 `remoted.exe` 当木马**(未签名的 Go 产物有已知 ML 误报 `Trojan:Win32/Bearfoos.A!ml`,本项目 2026-09-15 中过一次)。**不是必现,装机时不用做任何预防动作**——`!ml` 是机器学习判定,会随模型更新自行改变,2026-09-20 复测时当初被隔离的那一版已经扫不出来了。万一装完起不来、或用着用着服务没了,先查 Defender 威胁历史确认,再按 `troubleshooting.md`「被杀毒软件误杀」恢复;反复发生才考虑加排除(那是放宽安全配置,由机器管理员决定),根治靠代码签名。

## 再接入一台控制机(remoted 已经装好了)

上面的 `install` 只登记了第一台控制机。之后每多一台控制机,重复的是**同样的两步**(不用再动 remoted):

```bash
# ① 在新控制机上
remote server add <名> --addr <被控机IP>:9135 --host <被控机主机名> [--cwd <常用目录>]
remote --server <名> keygen     # 私钥落 ~/.remote/servers/<名>/id.key,永不出机
                                # 打印公钥 + 本机 IP/MAC 候选
# ② 在被控机(operator 执行)——等同于往 authorized_keys 追加一行
remoted client add --name <给这台控制机起个名> --ip <①里选定的IP> --mac <对应MAC> --pubkey <①的公钥>
#    热生效,几秒内该机即可登录
# ③ 被控机上跑一次 sync-firewall.ps1,让入站规则带上这台新控制机的 IP
# ④ 回新控制机:直接用,第一条命令自动登录
remote server shortcut <名>
```

**每台控制机一条独立条目、一把自己的私钥**,互不相干——没有共用钥匙,吊销一台不影响别人。

- **MAC 是严格绑定**:服务端读**自己机器上**的 ARP/邻居表核对来源 MAC;表里查不到(跨网段、条目老化)→ **直接拒绝**(绝不发 ARP 去问)。换网卡/换 IP 后要让 operator 重新登记。
- **换机器 / 重装系统 / 私钥丢失**:重新 `keygen`,operator 用 `client rotate --name ai1 --pubkey <新公钥>` 换掉,旧公钥立即失效。
- **吊销 / 暂停**:`remoted client rm --name ai1` 或 `client disable --name ai1`——**条目就是权威**,客户机手里有什么都不算数。
- **不需要续期**:凭据没有有效期。要限制时效,拧的是会话时长,不是再加一层长效凭据。
- **跨网段 / 移动办公的机器**:MAC 必然查不到 → 登记时不带 `--mac`(只绑 IP,或 `--ip any`),风险自负。

## 管理已登记的机器(`client` 一族)

```powershell
remoted client add    --name client-b --ip <clientB_IP> --mac <MAC> --pubkey <公钥>   # 登记一台
remoted client rotate --name client-b --pubkey <新公钥>   # 换这台的公钥(旧的立即失效,别人不受影响)
remoted client disable --name client-b                    # 暂停这台(条目保留;立即断连。防火墙要跑一次 sync-firewall.ps1 才撤掉该 IP)
remoted client enable  --name client-b                    # 恢复这台
remoted client rm      --name client-b                    # 吊销这台
remoted client ls                                      # 列已登记机器:名字/来源/状态/凭据类型/公钥指纹
```
以上改动**热生效**,运行中的 daemon 几秒内自动重载,不重启、不断连、不杀在跑的作业。**某台失窃的处置**:`client disable` 先断掉,或让它重新 `keygen` 后 `client rotate --pubkey <新公钥>`。

> `client add` 不带 `--pubkey` 会走**共享密钥**路径(随机生成并打印一次)。它长期可用;只有在服务端开了 `remoted auth require on`(强制公钥)之后,这种条目才会被拒。

**关于 `--ip`**:精确 IP / CIDR = 限定来源;`any` 或 `0.0.0.0` = **不限来源 IP**(下次跑 `sync-firewall.ps1` 时防火墙也会把该端口放开给任意源,风险自负)——注意公钥认证下"不限 IP"仍要求那把私钥,不是谁都能连。**有具体条目的优先**:某来源 IP 若已有专属条目(精确或 CIDR),通配条目对它不生效;通配只兜底没有专属条目的来源。

## IP 黑名单(优先级最高)
放开了 `0.0.0.0` 后,要把个别来源一律拒之门外,用黑名单。**deny 压过一切 allow**(含 `0.0.0.0` 通配):被拉黑的源过不了应用层校验;再跑一次 `sync-firewall.ps1`,防火墙也会加 block 规则(Windows 防火墙 block 优先于 allow)让它直接连不上端口。
```powershell
remoted deny add 203.0.113.9        # 拉黑一个 IP
remoted deny add 203.0.113.0/24     # 或一个网段
remoted deny ls                     # 看当前黑名单
remoted deny rm 203.0.113.0/24      # 解除
```
热生效(daemon 几秒内自动重载)。黑名单只认**精确 IP / CIDR**,空条目会跳过(手误一个空串不会把所有人拉黑);要拉黑一大片用 CIDR。

## 日常运维(remoted 子命令)
| 命令 | 作用 |
|---|---|
| `remoted start` / `stop` / `restart` | 后台起(无窗口) / 停 / 重启 |
| `remoted status` | 是否在跑 + pid/listen/version |
| `remoted config` | 打印配置(key 以指纹显示) |
| `remoted reload` | 校验并热重载配置 |
| `remoted version` | 版本号 |
| `pwsh -File scripts\windows\uninstall.ps1 [-Purge]` | 删计划任务 + 防火墙规则(`-Purge` 连配置和密钥一起删)。**不是 `remoted` 的子命令** |

## 升级 / 优雅停机
改了代码要更新线上 remoted:在源码仓库 `remote/`(与 go.mod 同级)跑 `pwsh -File deploy.ps1` —— **测试闸 + 现编 + 停 + 覆盖 `%ProgramData%\remote\remoted.exe` + 重启**,一步到位(只想编不部署用 `build.ps1`)。

`remoted stop`(deploy 也走它)是**优雅停机**,升级不粗暴断流:
- 先让**在途请求跑完**再退(上限约 20s;真超时才回退 `taskkill /F` 强杀),不会把正在跑的命令拦腰砍断。
- 退出前**强制存一次状态**,会话/软锁不丢「最后几秒」。
- 重启后会话、软锁**自动从磁盘恢复**,硬锁**重新 open 句柄**——客户端无感、`checkin` 照常,也不用因为重启就重登(见 SKILL.md「会话与凭据」)。
- 机制:`stop` 往 `%ProgramData%\remote\` 丢一个 `shutdown` 哨兵文件,守护进程盯到就排空退出。它是无窗口 detached 进程、收不到控制台信号,故用文件触发,不新增任何网络接口 / 关机端点。

**升级仍会打断的**:超过 ~20s 上限还没跑完的**同步**命令,和**运行中的 async 作业**(作业本就不跨重启)。挑没有长任务在跑时升级;要跑长活儿就避开升级窗口。

## 落地位置(排错用)
- 配置:`C:\ProgramData\remote\config.json`(ACL 收紧到 当前用户 + SYSTEM)。
- 性能:config.json 里 `poolSize`(**默认 4**)= 常驻的热 pwsh 空闲数。实测(空 `run` 取 15 次中位数,并发取 4 条并行的总墙钟):

  | poolSize | 串行 | 4 并发 | 常驻内存 |
  |---:|---:|---:|---:|
  | 0 | ~395 ms | — | 0 |
  | 2 | 247 ms | ~440 ms | 161 MB |
  | **4** | **255 ms** | **~277 ms** | **306 MB** |
  | 8 | 247 ms | ~285 ms | 647 MB |

  4 在两种访问模式下都追平 8,却省下约 340 MB;**关掉池子不是免费的**——没有池,每条 `run` 从 ~250ms 涨到 ~395ms。内存紧张的机器可以设 `0`,代价就是这 ~150ms。并发超过池位时按需临时多起(冷起、用完即弃,不排队);进程单次使用,不残留环境变量。
- pidfile:`C:\ProgramData\remote\remoted.pid`;后台日志:`C:\ProgramData\remote\logs\remoted.out.log`;审计:同目录 `audit-YYYY-MM.log`。
- 计划任务:`remote`(登录触发,执行 `remoted start`)+ `remote-watchdog`(SYSTEM,每 5 分钟执行 `%ProgramData%\remote\watchdog.ps1` 探活自愈)。两个都由 `install.ps1` 建。
