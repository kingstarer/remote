# 排错与已知限制

## 连不上

- **`remote ping` 失败**：被控机的 `remoted` 没跑。让用户在被控机上 `remoted start`（看门狗 5 分钟内也会自愈）；**若该机根本没装 remoted，读 `references/install-server.md` 现场部署**。
- **`remote version` 没有 / 客户端不在 PATH**：见 `references/client-setup.md`（取 exe、加 PATH、建档案）。
- **`no server named ...`**：命令没点名被控机。工具**没有默认服务器**——用 `remote<名> ...` 包装、`--server <名>` 或 `REMOTE_SERVER=<名>`；`remote server ls` 看有哪些档案。
- **`short path ... needs a base dir`**：写了相对路径但这个档案没配基准目录。改用绝对路径，或 `remote server add <名> --cwd <目录>` / `remote server shortcut <名> --cwd <目录>` 配一次。

## 被杀毒软件误杀（remoted 突然全连不上）

**症状**：本来在用，remote 命令忽然全部超时/连不上；被控机上 `remoted` 进程没了，`C:\ProgramData\remote\remoted.exe` 不见了。如果确实是被杀毒隔离，Defender 的威胁历史里会有记录（`Get-MpThreatDetection`），而不是崩溃。

**这不是必现的，也不该预防性地去改杀毒配置。** 实际发生过一次：2026-09-15，Defender 把当时新编的 `remoted.exe` 判成 `Trojan:Win32/Bearfoos.A!ml`，连同两个计划任务一起隔离。但 `!ml` 后缀表示这是**机器学习判定**，会随模型更新自行改变——2026-09-20 用签名库 1.459.293.0 复测，**当初被隔离的那一版和现在这一版都扫不出任何威胁**。所以：

- 装机时**不要**先去加排除。没遇到就不用管。
- 真遇到了，先看威胁历史确认是不是杀毒干的，再按下面恢复。
- 要降低复发概率，根治手段是**代码签名**（见本节末尾），不是长期挂着排除项。

（题外话：「自我复制进 ProgramData + 建登录计划任务 + 改防火墙」这组特征已经从二进制里挪进 `scripts/windows/` 的脚本，理由之一就是它们是静态 ML 模型看重的信号。但**这一点没有被实验证实**——复测时旧版同样没被判，所以区分不出是改动起了作用还是模型自己改了口。）

**关键：这时 `remote` 自己也用不上了**——恢复只能走**带外通道**，即任何不依赖 remoted 的方式在被控机上执行命令：坐到那台机器前、远程桌面、PsExec，或你手上别的远程通道。下面三步都在**被控机上**以管理员身份跑 PowerShell：

1. **如果还原后立刻又被隔离**，才需要加排除把它挡住（`ExclusionPath` 指到那个 `remoted.exe`，不必关实时保护）。只发生过一次、还原后就正常了的话，这步可以跳过：
   ```powershell
   Add-MpPreference -ExclusionPath "$env:ProgramData\remote\remoted.exe"
   # 别处还存着同一个 exe 的副本（源码树里、技能包里），一并加上，否则下次部署又被吃掉
   ```
2. 从隔离区一次性还原文件 + 计划任务 + 注册表：
   ```powershell
   & "$env:ProgramFiles\Windows Defender\MpCmdRun.exe" -Restore -Name "Trojan:Win32/Bearfoos.A!ml" -All
   ```
3. 重启服务（被控机上），再回控制机确认：
   ```powershell
   & "$env:ProgramData\remote\remoted.exe" start
   ```
   ```bash
   remote<名> ping        # 在控制机上跑；两端 build 一致即恢复
   ```

排除一旦加上就是常驻的，之后重编部署（覆盖同一路径）不会再被杀——但也意味着这个路径从此不再被扫，**是实打实放宽了本机的安全配置**，所以别当成安装步骤顺手做掉。`remote.exe`（客户端）没被判过。**别关实时保护**、也**别把加排除做进安装程序**（程序给自己加杀毒排除是恶意软件特征，反而触发行为检测）。想长期不被判，正路是给二进制做**代码签名**（见下）。

### 由管理员手动加排除（需确认，绝不进安装流程）

加杀毒排除是**放宽本机安全配置**的动作，必须由**被控机的管理员**主动做、明确确认——所以它不在安装脚本里自动执行（程序或安装器给自己加排除是恶意软件特征，反而触发行为检测）。**这不是安装的必经步骤，只在反复被隔离时才用**。下面这段留着备用：默认**只列出**要排除的路径、不改动，看清楚了再带 `-Apply` 真正加。需管理员权限。

```powershell
# 由被控机管理员手动运行；不带 -Apply 只预览，带上才生效。
param([switch]$Apply, [string[]]$Extra)
$paths = @("$env:ProgramData\remote\remoted.exe") + $Extra   # 开发/编译机再把仓库里的副本用 -Extra 传进来
if (-not $Apply) {
  "将排除以下路径（确认无误后加 -Apply 再执行）："; $paths | ForEach-Object { "  $_" }
  return
}
if (-not ([Security.Principal.WindowsPrincipal][Security.Principal.WindowsIdentity]::GetCurrent()).IsInRole('Administrators')) {
  throw "需要管理员权限"
}
foreach ($p in $paths) { Add-MpPreference -ExclusionPath $p; "excluded: $p" }
```

多台机器要统一加，用 GPO 下发同一条排除，而不是每台手点。

根治(可选):给 `remoted.exe`/`remote.exe` 做 **Authenticode 代码签名**。ML 误报多是"未签名 + Go + 低流行度"三合一,签名 + 证书在被控机的受信任发布者存储里,基本不会再被判。都是你自己掌控的局域网机器,可用**内部 CA 签名证书**(自建、经 GPO/手动分发到各机的受信任根+受信任发布者),零成本;对外分发才需要买 OV/EV 证书(EV 立刻有信誉)。另可把某个已发布版本的文件哈希提交到 Microsoft 误报申诉端口,但每次重编哈希都变,只适合发布版、不适合开发期反复编。

## 参数被改写

- **`Git Bash rewrote the argument ...`**（退出码 2）：直接调了 `remote.exe`，Git Bash 把以 `/` 开头的参数当路径改掉了，命令没有发出。改用 `remote<名>` 包装，或在那一条命令前加 `MSYS_NO_PATHCONV=1`。

## 端点不存在（404）

- **`head`/`tail`/`lines` 报 404**：被控机的 `remoted` 还是旧版——`/fs/lines` 是后加的端点，只更新了控制机的客户端、没更新被控机的服务端就会这样。把新版 `remoted.exe` 送过去覆盖并重启：

  ```powershell
  remote<名> push <本机新 remoted.exe> <被控机临时路径>   # 再在被控机上 remoted stop → 覆盖 → remoted start
  # 被控机上本来就有这份源码时，一条 pwsh -File deploy.ps1 即可（编译 + 覆盖 + 重启）
  ```

## 搜索与传输

- **`invalid glob "..."`**：`--glob` 表达式非法（如 `[` 少了收方括号）。修正表达式；这类请求**不会**被当成零命中。
- **`[INCOMPLETE: N path(s) could not be read]`**：搜索没覆盖全部路径（权限、遍历中文件消失、I/O 故障），**结果可能缺命中**。看 `[skipped ...]` 里标 `unreadable` 的条目定位；换个起点或提权后重搜。
- **`download refused: server sent no X-Rmt-Sha256 digest`**：摘要走 HTTP trailer，缺它通常意味着连接中途断了。重试 `pull`；**本地目标文件不会被动过**。
- **`push` 报 `body does not match its signed sha256`**：上传先把本机文件整读一遍算摘要、再读一遍发送，两遍之间文件被改了（或传输损坏）就会这样。**远端目标不会被动过**；等本机文件不再变化后重试。
- **`push` 报 `body too large`**：超过被控机 `config.json` 的 `maxBodyBytes`（默认 512 MiB）。下载不受这个上限约束。

## 命令超时

- **`[timed out after 30m0s — process tree killed]`**：服务端到了超时，脚本和挂在它下面的子进程已杀，不用再等。时长和你以为给的 `--timeout` 对不上，就检查写法：`600`、`600s`、`10m` 都行，写错会直接报错。
- **本机这边先断了**（调用它的工具自己超时、网络断开）：被控机上的命令**还在跑**，直到它自己的超时。先 `remote jobs` 找到它（已经跑完的标 `unread`），`remote wait <id>` 取回输出，不要了就 `remote jobkill <id>`；**别直接重跑**，否则可能和仍在跑的那次冲突。
- **脚本起了后台进程**（`Start-Process` 起的 dev server、`start /b`）：脚本结束后 run 最多再等 2 秒就返回，后台进程接着跑，不在 `remote jobs` 里。超时只杀得到还挂在脚本进程下面的子进程，父进程已先退出的会留下来，要停用 `Stop-Process`。
- 预计比调用工具自己的超时（常见 2～10 分钟）跑得久、或输出超过 1 MiB 的命令用 `--async`：输出落盘不截断；同步 run 断开后留下的结果每个流只有前 1 MiB、只留 24 小时，两者都在 remoted 重启后查不到。

## 认证类

- **退出码 42**：令牌过期，而且客户端没能自动重新登录，原因写在报错括号里（如会话来自 `REMOTE_SESSION`、档案没有私钥）→ 按 `references/auth.md` 处理后重跑那一条。
- **`unauthorized`**：公钥未登记、来源 IP/MAC 与条目不符（换网卡、换 IP）、时间偏差过大（±120 s）、或条目被 `client rm/disable`。客户端已经自动重新登录过一次、登录也被拒才会报到这里；先 `remote --server <名> ping` 确认能通，再请 operator 看 `remoted client ls` 里那条的公钥与 IP/MAC 绑定。
- **`pubkey_required` / `mac_required`**：这两种**会如实回报**（可自愈），处置见 `references/auth.md` 的「服务端策略开关」。

## 服务不可用

- **`paused`（HTTP 503）**：被控机 operator 用 `remoted pause` 暂停了服务——**不是权限问题也不是你的错**；已在跑的作业不受影响，`ping`/`whoami`/`logout` 仍可用。**等一会儿重试即可，别反复 `login`（重登没用）**；恢复由 operator 执行 `remoted resume`。

## 被控机关机 / 离线 / 长时间不可达

整机不在（关机、拔网线、下班关机器）与"服务没跑"不同：**所有 `remote` 命令都不会成功**，而且关机时会发生这些事——

- **在跑的 async 作业随机器一起消失**（作业不跨关机；只有 `remoted` 重启才能恢复会话与软锁）——要结果就在关机前 `wait` 完，或把输出落盘。
- **关机期间谁也 `checkin` 不了**；重启后 `remoted` 从磁盘快照恢复会话与**软锁**，硬锁重新 open 句柄，客户端无感。
- **还没 pull 下来的文件在关机期间取不到**——所以听到「要关机」的第一反应是**把要用的东西 `pull` / `checkout` 到本地**，本地有副本才谈得上接着干。
- **会话令牌不受影响**：它在客户端 `~/.remote/session`，机器再开机、`remoted` 重启后继续用，不用重登，需要时客户端会自动登录。

开机之后：先 `remote ping` 确认在线与主机名一致，再继续原来的活。

## 截图 / 剪贴板

- **需要交互会话**：被控机要有已登录用户（remoted 在 session 1），否则 `shot`/`grab` 拿不到桌面/剪贴板。截图多屏全屏，`--primary` 只主屏；剪贴板支持文本/文件/图片。

## 锁相关

- **`file changed under you`**：checkout 之后远端文件被别人改过——重新 checkout 合并，别强行覆盖。详见 `references/locking.md`。
- **`--hard` 被拒**：该文件已被别的进程打开写；别硬抢正在编辑的文件。
