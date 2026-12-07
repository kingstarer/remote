# 不在同一局域网:走 SSH 反向隧道

remote 默认是**同网段 HTTP 直连**。被控机不在你这个网段(另一个办公室、家里、NAT 后面)时,
让**被控机主动**向一台你能登录的机器建 SSH 反向隧道,客户端再从那台机的回环端口连进去。

**不需要改 remoted,也不需要新版本**——连接到达服务端时源地址是 `127.0.0.1`,在它眼里和
本机自连完全一样。凭证仍是原来那两种(公钥 / 共享密钥),隧道只换传输通道。

## 拓扑

```
      被控机(NAT 后面也行)                     控制机(跑着 sshd)
   remoted 监听 0.0.0.0:9135
        │
        └── ssh -N -R 19135:127.0.0.1:9135 ──▶ 127.0.0.1:19135
                                                     ▲
                                        remote --addr 127.0.0.1:19135
```

**被控机主动拨出**,所以它在 NAT / 防火墙后面也连得通;控制机只需要开着 sshd。

## 前提

- 控制机跑着 sshd,被控机能到它的 22 端口。
- 被控机能**免密**登录控制机——隧道要常驻,卡在输密码就没法自动化。
- 控制机 sshd 的 `AllowTcpForwarding` 保持默认 `yes`;**`GatewayPorts` 保持默认 `no`**,
  这样转发端口只绑控制机的回环,不会暴露给控制机所在的网络。这是最容易出事的一项。

## ① 被控机免密登录控制机

在**被控机**上:

```powershell
ssh-keygen -t ed25519            # 已有 ~/.ssh/id_ed25519 就跳过
Get-Content ~\.ssh\id_ed25519.pub
```

把这行公钥加到**控制机**的授权文件。⚠ **Windows 的坑**:如果控制机上你登录的那个账号是
**管理员**,公钥必须放 `C:\ProgramData\ssh\administrators_authorized_keys`,放
`~\.ssh\authorized_keys` **不生效**(sshd 对管理员走另一个文件)。该文件的 ACL 还必须只给
Administrators + SYSTEM,否则 sshd 会拒绝读取并静默回落到密码认证:

```powershell
$f = 'C:\ProgramData\ssh\administrators_authorized_keys'
Add-Content -Path $f -Value '<被控机的公钥整行>'
icacls $f /inheritance:r /grant 'Administrators:F' /grant 'SYSTEM:F'
```

验证(在被控机上):`ssh -o BatchMode=yes <用户>@<控制机IP> hostname` —— 不提示密码就对了。

## ② 建隧道(在被控机上)

```powershell
ssh -N -T -R 19135:127.0.0.1:9135 <用户>@<控制机IP> `
    -o ServerAliveInterval=30 -o ServerAliveCountMax=3 -o ExitOnForwardFailure=yes
```

- `19135` 是控制机上的本地端口,随便挑个没占用的;`9135` 是被控机上 remoted 的端口。
- `ExitOnForwardFailure=yes` 很重要:端口被占时让 ssh 直接退出,而不是**连上了但没转发**——
  后者会让你以为隧道在、实际连不到。
- `ServerAliveInterval` 让断线能被及时发现。**`ssh -R` 不会自己重连**,所以别指望这条
  命令能长期挂着。

**要常驻用 `scripts/windows/tunnel.ps1`**,它把上面这串参数、断线重连、以及计划任务都
包好了(在被控机上跑):

```powershell
# 先前台跑通，确认连得上（Ctrl-C 结束）
pwsh -File scripts\windows\tunnel.ps1 -SshHost <控制机IP> -SshUser <用户>

# 确认没问题后，再建登录计划任务常驻
pwsh -File scripts\windows\tunnel.ps1 -SshHost <控制机IP> -SshUser <用户> -RegisterTask
```

`-RegisterTask` 是**显式开关**:`install.ps1` 不会替你建这个任务,因为要不要隧道取决于
网络拓扑,装机时并不知道。它建的任务和 remoted 那个有一处关键差别——**`ExecutionTimeLimit`
设成了 `PT0S`(不限时)**。remoted 的登录任务不需要这个,因为 `remoted start` 派生子进程后
立即退出、任务实例一秒就结束;而隧道进程要一直活着,schtasks 默认的 72 小时上限会真的把
它杀掉。

## ③ 在被控机上登记一条「隧道客户端」条目

**关键**:隧道过来的连接,源 IP 是 `127.0.0.1`,不是控制机的真实 IP。所以:

```powershell
remoted client add --name tunnel-<控制机名> --ip 127.0.0.1 --pubkey <④里 keygen 打印的公钥>
```

- **不要带 `--mac`**:回环地址在 ARP 表里没有条目,带了必然登录失败。
- 服务端若开着 `remoted auth require mac on`,这条隧道条目会被拒——**严格 MAC 与隧道互斥**,
  两者只能选一个。
- 共享密钥模式同样可用(省掉 `--pubkey` 即可):凭证和传输是两个正交的维度。

## ④ 在控制机上建档案

```bash
remote server add <名> --addr 127.0.0.1:19135 --host <被控机主机名> --cwd <基准目录>
remote --server <名> keygen      # 打印公钥 → 拿去③登记
remote --server <名> ping        # 通了就能用,后续所有命令与直连完全一样
```

`--host <被控机主机名>` 这个校验**在隧道下依然有效,而且更有用**:隧道接错机器、或端口被
别的东西占用时会当场报错,不会悄悄操作到别的机器上。

## 安全上有什么变化(必须知道)

直连模式下有四层来源校验,**走隧道后三层退化**,因为所有隧道客户端看起来都是 `127.0.0.1`:

| 层 | 直连 | 走隧道 |
|---|---|---|
| 防火墙 `remoteip=` | 限定已登记源 IP | **不起作用**(回环流量不经过该规则) |
| 应用层 IP 白名单 | 区分不同客户机 | **不再区分**(全是 127.0.0.1) |
| 令牌绑源 IP | 令牌离开该 IP 即失效 | **退化**(绑在 localhost 等于没绑) |
| MAC 绑定 | 核对本机 ARP 表 | **必然失效**(回环没有 ARP 条目) |

**仍然有效、且是真正扛事的那层**:每请求 Ed25519 签名 + ±120s 时间窗 + nonce 防重放。
私钥从不出客户端,服务端只存公钥,所以"看起来都是 127.0.0.1"并不意味着谁都能冒充——
**没有私钥就签不出请求**。审计日志里记的是登记条目名,不是 IP,所以仍分得清是谁。

两点要权衡:

- **传输机密性反而更强**:直连是明文 HTTP(嗅探能看到命令和输出),隧道内全程是 SSH 加密。
- **代价是"按 IP 吊销"这条路没了**,而且控制机上任何本地进程都能连到那个回环端口去尝试
  认证——仍然需要私钥,但控制机上有别的用户时要当心。给隧道条目单独起个名字
  (`tunnel-*`),需要时 `remoted client rm` 单独吊销它,不影响直连的条目。

## 直连与隧道可以共存

同一台被控机上,直连条目和隧道条目**互不影响**,可以同时存在(实测 `remoted client ls`
同时有 `hub135`(直连,绑 IP+MAC)和 `tunnel-135`(隧道,`127.0.0.1`、无 MAC))。控制机那边
也就是两份档案,例如 `95` 走直连、`95t` 走隧道,哪条通用哪条。

这样做还有个好处:**吊销粒度是分开的**。隧道那条出问题(比如控制机不再可信),
`remoted client rm tunnel-<名>` 单独删掉即可,直连照常。

审计日志能分清两者——它记的是**条目名**,不是 IP:

```
run src=192.0.2.135 exit=0 cmd="hostname"          ← 直连
login OK src=127.0.0.1 client=tunnel-135 token=…    ← 隧道，IP 看不出是谁，条目名看得出
run src=127.0.0.1 exit=0 cmd="hostname"
```

## 排错

- **`ping` 超时**:隧道断了。`ssh -R` 不会自动重连;先在被控机上确认那条 ssh 进程还在。
- **`unauthorized`**:十有八九是条目带了 `--mac`,或服务端开着 `requireMac`。
- **连上了但 `--host` 不符**:控制机那个端口被别的东西占着,或隧道指到了别的机器。
- **ssh 连上了但转发没生效**:端口被占用。加 `-o ExitOnForwardFailure=yes` 让它明着失败。
