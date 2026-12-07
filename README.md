# remote — 局域网远程控制工具

简体中文 · [English](README.en.md)

> 让控制机上的命令行或 AI agent，像操作本机一样操作同一局域网内的另一台 Windows 机器：执行命令、读写文件、跑长任务、截图。

## 这是什么，什么时候用

`remote` 由两个 Go 单文件程序组成：

| 角色 | 程序 | 跑在哪 |
|---|---|---|
| 被控机 | `remoted` | 你想让它干活的那台 Windows |
| 控制机 | `remote` | 你（或 AI agent）实际坐在前面的那台，装进 PATH |

同网段 HTTP 直连，**不需要 SSH、不需要反向隧道、不需要中转服务**。纯 Go 标准库，无第三方依赖、无 cgo。

**典型场景：**

1. **AI agent 跨机协作**——多个人 / 多个 agent 从各自控制机驱动同一台被控机；每台控制机独立凭证、独立吊销，互不牵连。
2. **跨机运维**——从自己的机器查日志、看进程、改配置，不必反复切远程桌面。
3. **长任务**——`run --async` 把作业跑在服务端，断线或令牌过期都不杀进程，回来 `wait <id>` 取增量输出。
4. **没有 SSH 的环境**——被控机是 Windows 且未开 SSH 服务；跨网段时可用内置脚本建 SSH 反向隧道。

## ⚠️ 风险提示（务必先看）

这是**带鉴权的远程命令执行入口**，为协作便利在安全性上做了明确取舍：明文 HTTP 传输（认证材料不可被嗅探复用，但命令和输出可被看到）；**凭证即全部权限**，没有细粒度授权、操作审批或速率限制。凭证泄露约等于被控机沦陷。

**仅在可信局域网、你完全掌控的机器上使用；切勿暴露到公网或不可信网络。使用者自负后果。**

## 安全模型

假定的威胁模型是「攻击者与你同处一个局域网」，且不排除控制机本身是多人共用的机器。三层纵深：

1. **防火墙入站规则**：`scripts/windows/sync-firewall.ps1` 读 `config.json` 生成规则，把该端口的入站限定到**已登记的客户机源 IP + 单一程序**。别的机器连不上。这层**不由程序自动维护**——改完客户端列表要重跑一次脚本。
2. **应用层 IP 白名单**：服务端配置 `clients:[{ip,key}]`，源 IP 不在表里直接拒（防火墙被人改了还有这层）。
3. **每请求签名 + 防重放**（两种凭证并存）：
   - **证书模式（推荐）**：客户端本机 `remote keygen` 生成 Ed25519 私钥（**永不出机**），把**公钥**交给被控机、由 `remoted cert issue` 签成证书（绑定**来源 IP + MAC + 有效期**；服务端只存公钥，**配置泄露无法冒充任何客户端**）。登录时 body 带证书、用**自己的私钥**签名；服务端验证书签名 → 验来源 IP → **读本机 ARP 表验 MAC**（严格模式查不到即拒，绝不 SendARP）→ 用证书里的公钥验请求签名。之后每请求仍由私钥签。
   - **共享密钥模式**：`client add` 生成每机一把密钥；`POST /login` 用它签一次换**会话令牌**；令牌 = `HMAC(密钥, tokenId, salt)`，两端各自派生、**不过线**。
   - 两种模式下每请求都签 `METHOD\nPATH\nTS\nNONCE\nSHA256(body)`，服务端校验 ±120s 时间窗 + nonce 去重 + 令牌绑源 IP。
   - 明文 HTTP 不怕被复用、篡改或重放；嗅探能看到命令与输出，但拿不到任何可冒充的凭据，因此不需要 TLS。

**凭证不落控制机的盘**：证书模式下机器上只有自己的私钥（`~/.remote/id.key`，0600）与公开证书；共享密钥模式由使用者在会话里提供（env `REMOTE_KEY`）。会话令牌可选缓存到 `~/.remote/session`（`login --save`；证书模式下该令牌不含任何密钥，只是 12h、绑 IP、可吊销的句柄）。

### 多机 / 凭证管理（每台一套，单独轮换）

不存在一把"大家共用"的钥匙——每台控制机是一条独立 client（自己的名字、来源规则、凭证）。加机器、换某台凭证、吊销某台，都只影响那一台。

**证书模式（推荐）**——一次发证，之后免密；来回传的公钥/证书都是公开信息：

```powershell
# ① 客户端机器：本机生成身份密钥（私钥永不出机），打印公钥 + 本机 IP/MAC
remote keygen
# ② 被控机：把该公钥签成证书并登记（无 TTY 时按默认写入并提示）
remoted cert issue --name ai1 --ip 192.0.2.135 --mac 00-00-5E-00-53-2A --pubkey <①的公钥> --days 90
# ③ 客户端机器：证书存成文件后
remote use --addr 192.0.2.95:9135 --host WINHOST01 --cert C:\Users\you\.remote\ai1.cert
remote login --save
```

- **MAC 严格绑定**：服务端读**自己机器上**的 ARP/邻居表核对来源 MAC；查不到（跨网段、条目老化）→ 拒绝。换网卡/换 IP 需重签。
- **续期**：同机重跑 ② 加 `--force`（私钥不动），用新证书替换旧文件。**吊销**：`client rm` / `disable --name <n>`。**私钥丢失**：重新 `keygen` 并重签（旧证书作废）。
- **证书过期**单独报 `cert_expired`（客户端可自愈：请人重签）；其余失败一律不透明，防探测。

**共享密钥模式**——每台一把 key，`client add` 发放。适合客户机上不方便先跑 `keygen`（临时容器、一次性机器），或希望整份配置能原样搬走：

```powershell
remoted client add    --name lab-pc --ip 192.0.2.200   # 加一台（新 key，只打印一次）
remoted client add    --name ci     --ip 192.0.2.0/24  # 来源可给 CIDR；--ip any 则只认 key
remoted client rotate  --name lab-pc                    # 只换这台的 key（别的机器不受影响）
remoted client disable --name lab-pc                    # 暂停这台（保留 key；立即断连 + 撤防火墙）
remoted client enable  --name lab-pc                    # 恢复这台
remoted client rm      --name lab-pc                    # 吊销这台
remoted client ls                                       # 列已发放机器：名字/来源/状态/key 指纹（不显示 key）
```

- **来源规则**每 client 可为精确 IP / CIDR / `any`。登录时服务端对所有匹配来源的 client 逐个验签，第一个对上的即该 client；防火墙规则要跑一次 `sync-firewall.ps1` 按所有 client 来源的并集重建（幂等，随时可重跑）。
- **轮换即吊销**：换 key 后旧 key 立刻失效，用旧 key 派生的在线会话也立即失效。某台泄露的处置就是 `client rotate --name 那台`，不动其他机器。
- **改动热生效**：`client add/rotate/rm` 只改 `config.json`；运行中的 `remoted` 按文件 mtime 热重载，无需重启、不断开在线会话、不杀在跑的作业。

**已知边界（诚实说明）**：若控制机被多人共用同一个 Windows 账号，同账号 + 同源 IP 的两个人**密码学上无法区分**——私钥就躺在那个账号的文件里，纯软件方案挡不住能读你文件/内存的同账号者。缓解：令牌 12h 滑动过期 + `remote logout` 吊销 + 该机凭证可在被控机随时轮换 + 服务端全量审计日志。要真隔离，只能给每人在控制机上开独立 Windows 账号（各自 `keygen`、各自登记一条 client），或不共用控制机。

### 令牌生命周期（长任务不受影响）

- **滑动过期**：默认 12h，每成功一个请求就重置。长任务持续轮询 → 永不过期。
- **绝对上限**：默认 7 天。
- **长任务与令牌解耦**：`run --async` 起的作业跑在服务端，令牌过期也不杀它；重登后 `remote wait <id>` 接着看。
- 令牌真过期时，客户端以**退出码 42** 报出，提示重登（`token_expired` 只发一次，随后清除该会话）。

## 安装（在被控机上）

把 `remoted.exe` 和 `scripts\windows\` 一起放到被控机上（保持相对位置），**先读一遍 `install.ps1`**，再用管理员执行：

```powershell
pwsh -File scripts\windows\install.ps1 -ClientIP 192.0.2.135 -ClientName clienta
& $env:ProgramData\remote\remoted.exe start     # 后台起（无控制台窗口），前台随即退出
pwsh -File scripts\windows\sync-firewall.ps1    # 建议：把入站限定到已登记的客户机源 IP
```

- 配置落 `C:\ProgramData\remote\config.json`（目录 ACL 收紧到当前用户 + SYSTEM）。
- 计划任务 `remote`（登录触发、交互用户会话、最高权限，执行 `remoted start`）+ `remote-watchdog`（SYSTEM、每 5 分钟执行 `watchdog.ps1` 探活自愈）。

### 装机动作为什么在脚本里，不在 exe 里

「把自己复制进 `%ProgramData%`」+「注册登录持久化计划任务」+「改防火墙规则」凑在一个**未签名、低流行度**的二进制里，正是杀毒软件静态 ML 模型判木马的典型画像。本工具确实被 Windows Defender 判成过 `Trojan:Win32/Bearfoos.A!ml`，连同两个计划任务一起隔离。拆进 PowerShell 脚本后，这些命令和字符串都不在 exe 里；更重要的是，需要管理员权限的每一步你都能在执行前逐行读完——没人会用同样的方式去读一个 10 MB 的 Go 二进制。

所以程序只做常规的事：建目录、读写自己的配置、监听、跑命令、写日志。`remoted init` **只写 `config.json`**；没有 `install` / `uninstall` / `watchdog` 子命令。客户端的 `remote server shortcut` 只生成包装脚本并打印复制命令，不主动往 PATH 里装东西。

脚本目前只有 Windows 版（服务端本身也还是 Windows 专用）。将来支持 Linux 时：计划任务 → systemd **user** unit，`netsh` → nftables/ufw，`icacls` → chmod。

### 进程管理（nginx 风格，无黑窗口）

`remoted start` 用 `CREATE_NO_WINDOW` 派生 `serve` 子进程后前台立即退出，后台守护进程不占控制台窗口（`MainWindowHandle=0`），且跑在交互会话（截图/剪贴板需要）。

| 命令 | 作用 |
|---|---|
| `remoted start` | 后台启动（已在跑则提示，不重复起） |
| `remoted stop` | 按 pidfile 停掉守护进程 |
| `remoted restart` | 停再起 |
| `remoted status` | 是否在跑 + pid/listen/version/启动时刻 |
| `remoted config` | 打印当前配置（client key 以指纹显示，不泄露） |
| `remoted reload` | 校验并让运行中的 daemon 重载配置（几秒内生效，不断连） |
| `remoted version` | 版本号 |

pidfile 在 `C:\ProgramData\remote\remoted.pid`（serve 自写自删）；后台日志 `logs\remoted.out.log`。卸载：`pwsh -File scripts\windows\uninstall.ps1 [-Purge]`（`-Purge` 连配置和密钥一起删）。

> **不要装成 Windows 服务**：SYSTEM/session-0 会导致截图黑屏、剪贴板读不到、盘符/PATH 全不对。必须跑在交互会话里，所以 `install.ps1` 用的是登录计划任务。也因此：**开机到有人登录之间连不上，不是故障**。

## 客户端用法（在控制机上）

```bash
# 证书模式（推荐）：本机私钥签名，无密码
remote keygen                                                # 一次性：生成本机身份密钥
remote use --addr 192.0.2.95:9135 --host WINHOST01 --cert C:\Users\you\.remote\ai1.cert
remote login --save                                          # 之后调用无需任何凭据
remote run 'Get-Location' --cwd D:\code\myproject

# 共享密钥模式：每台一把 key
remote use --addr 192.0.2.95:9135 --host WINHOST01   # 一次性存非密默认值
REMOTE_KEY=<该机密钥> remote login --save                    # 登录并缓存会话
```

完整命令与 AI agent 操作规范见 [skills/remote/SKILL.md](skills/remote/SKILL.md)。

## 不在同一局域网：SSH 反向隧道

被控机不在你这个网段（另一个办公室、家里、NAT 后面）时，让**被控机主动**向一台你能登录的机器建 SSH 反向隧道，客户端从那台机的回环端口连进去：

```powershell
# 被控机上：把自己的 9135 反向转发到控制机的 127.0.0.1:19135
ssh -N -T -R 19135:127.0.0.1:9135 <用户>@<控制机IP> -o ExitOnForwardFailure=yes
```

```bash
# 控制机上：档案指向本地回环即可，之后所有命令与直连完全一样
remote server add <名> --addr 127.0.0.1:19135 --host <被控机主机名>
```

不需要改 `remoted`，也不需要新版本——连接到达服务端时源地址是 `127.0.0.1`，在它眼里和本机自连一样。凭证仍是上面那两种。代价是三层来源校验全部退化成"都是 127.0.0.1"，真正扛事的是**每请求 Ed25519 签名**；作为补偿，传输由明文 HTTP 变成 SSH 加密。完整步骤与安全权衡见 [skills/remote/references/tunnel.md](skills/remote/references/tunnel.md)。

## 构建

需要 Go（无第三方依赖、无 cgo）。**在哪台机器上编译都行**——产物是两个独立的 windows/amd64 单文件二进制，编完拷过去就能跑，被控机和控制机都不需要装 Go。

```powershell
go build -o remoted.exe ./cmd/remoted   # 服务端 → 拷到被控机
go build -o remote.exe  ./cmd/remote    # 客户端 → 拷到控制机的 PATH
```

Linux/macOS 上交叉编译同样可以：`GOOS=windows GOARCH=amd64 go build ./cmd/remote`。仓库脚本：`pwsh -File build.ps1`（只编译）、`pwsh -File deploy.ps1`（编译 + 覆盖本机已装的 remoted + 重启，只在被控机上用）。

版本资源（给 exe 嵌入版本信息、降低杀毒误报）已随仓库提交，`go build` 会自动带上；只有改了 `cmd/*/winres/winres.json` 才需要重新生成。

## 测试

纯逻辑单元测试（不需跑起 daemon / 桌面），加功能前后都跑一遍防回归：

```powershell
go test ./...
```

覆盖：签名/验签与令牌派生、Ed25519 身份与证书、证书登录全链路、端到端、签发密钥持久化、鉴权（时间窗/nonce 防重放/令牌 IP 绑定/滑动过期）、文件租约锁、IP 规则、run 辅助、编码探测、行切片取行、会话序列化与身份密钥。

## 端点一览

| 端点 | 用途 |
|---|---|
| `GET /ping` | 身份/版本（源 IP 白名单内免签，供看门狗和身份核对） |
| `POST /login` | 证书或共享密钥签名，换会话令牌 |
| `POST /logout` | 吊销令牌 |
| `POST /run` | 执行命令（同步 / `async` 起作业） |
| `GET/DELETE /jobs/{id}` | 轮询增量输出 / 杀作业 |
| `GET /fs/ls,stat,cat,download` `POST /fs/grep,lines,edit,upload` | 文件操作（`lines` 按行取片段：head/tail/range） |
| `POST /fs/upload-stream` | 流式上传：签名覆盖请求头摘要，边收边写临时文件，摘要一致才落盘 |
| `POST /lock,/lock/renew,/unlock` `GET /locks` | 文件租约锁 |
| `POST /fs/commit` | 锁校验 + 基线校验 + 完整性校验的回写 |
| `GET /shot` `GET /clip` `GET /clip/image` | 截图 / 剪贴板 |

## 文档导航

- [AI agent 操作规范](skills/remote/SKILL.md)
- 参考：`client-setup.md`、`commands.md`、`auth.md`、`locking.md`、`grep-usage.md`、`run-shell.md`、`tunnel.md`、`token-saving.md`、`troubleshooting.md`、`install-server.md`（均在 `skills/remote/references/`）

## 状态

- ✅ v1 鉴权 + `run`（同步、超时杀进程树、退出码透传、中文 UTF-8）
- ✅ v2 文件 `ls/cat/grep/edit/push/pull`（cat 自动探编码，edit 原子写 + 唯一匹配保护，传输带 SHA256 校验）
- ✅ v3 作业模型（`--async` / `wait` / `job` / `jobkill`，增量输出，进程树 kill）
- ✅ v5 文件租约锁（`checkout`/`checkin`/`lock`/`unlock`/`renew`/`locks`）：try-lock 不阻塞、租约 TTL + 续期、fencing 令牌、回写基线校验；结构上防死锁
- ✅ 证书认证（Ed25519）：本机私钥永不出机，服务端只存公钥，严格校验来源 MAC，证书过期单独报 `cert_expired`；共享密钥模式并存
- ✅ 截图 / 剪贴板：`shot`（多屏/`--primary`）、`grab`（文本/文件/图片）
- ⏭️ MCP 前端（复用 `internal/client`，规划中）

## 许可

MIT —— 与 DeepSeek 代码仓库相同的协议。见 [LICENSE](LICENSE)。© 2026 kingstarer
