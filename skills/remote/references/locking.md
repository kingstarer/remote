# 加锁与 checkout / checkin（避免两个 AI 互相覆盖）

对某文件做**大规模、较长时间**的编辑（尤其可能有另一 AI/会话也在动同批文件）时，走锁流程：

```bash
remote checkout D:\proj\big.cs C:\tmp\big.cs --ttl 15m   # 锁住 + 拉下 + 记基线（CRC32 + 字节数）
#   本机编辑 ...（超租约就 remote renew D:\proj\big.cs --ttl 15m）
remote checkin C:\tmp\big.cs D:\proj\big.cs              # 回写前服务端校验 + 解锁
```

## checkin 的三重校验（任一不过就**拒写**）

1. 你确实持锁且令牌匹配；
2. 远端文件仍等于当初基线（**没人从别处改过**，否则报 `file changed under you`，需重新 checkout 合并）；
3. 上传内容的 CRC/字节数一致。

## 不会死锁

- 加锁**永不阻塞**：拿不到即刻报「被 X 持有到 T」，你就去干别的/退避重试，**别热轮询**；
- 多文件一次锁全有或全无、内部排序；
- 租约到期自动放；过期后 checkin 会被拒；
- 同会话重复锁 = 续期。

一次只锁你真要改的，改完尽快 `checkin`/`unlock`。

## 软锁 vs 硬锁

**默认是「咨询式」软锁,它拦不住任何写**。软锁只做两件事:在 `locks` 里登记「谁、从什么时候起、为什么」,以及让**另一个会话的 `lock`/`checkout` 抢不到**。它**不**拦截实际写入——`remote edit`、`insert`/`delline`/`replline`/`append`、`push`,以及任意 `run 'Set-Content'`，包括用户在被控机上用编辑器保存，**全都照写不误**（实测确认）。

软锁真正的保护点在**回写那一刻**:`checkin` 的基线校验会发现文件已被别人改过并**拒绝覆盖**（报 `file changed under you`），要求你重新 checkout 合并。也就是说它防的是「闷头盖掉别人的改动」，不是「别人改不了」。

**要真的拦住写,用 `--hard`**:`remote checkout <远端> <本机> --hard`（或 `remote lock <路径> --hard`）让 remoted 在被控机上持一个 **OS deny-write 句柄**——持有期间**任何进程都写不了这个文件**（仍可读）。实测：硬锁下 `remote append`/`edit`/`push` 全部以 `Access is denied` 失败，文件一个字节没变。**`run` 里的任意脚本只有硬锁能拦**——服务端无法预知一段任意 PowerShell 会写哪些文件，所以对 `run` 而言软锁没有任何约束力。

选择很简单:**怕别人边改边覆盖 → 软锁够了**（基线校验兜底）;**必须独占、不许任何人写 → 上 `--hard`**。

- 若该文件**已被别的进程打开写**，`--hard` 会被拒（报 `file is open/write-locked by another process`）——别硬抢正在编辑的文件。
- checkin 会自动先放句柄再回写，你无感。
- **remoted 重启**：会话和锁从磁盘快照恢复，硬锁会重新 open 句柄——你无感，checkin 照常。仅重启的一瞬间文件短暂可写；若那一刻该文件正被别的进程占用，硬锁会降级为软锁（基线校验仍兜底）。

## 看锁:谁、为什么、到什么时候

```bash
remote lock AGENTS.md --ttl 15m --reason '精简 AGENTS'   # 说清用途,撞上的人才知道怎么办
remote checkout AGENTS.md a.md --reason '精简 AGENTS'     # checkout 同样支持
remote locks                       # 全部:路径/持有机器/会话/软硬/到期/持有起点/用途
remote locks --mine                # 只看自己持有的
remote locks --path AGENTS.md      # 只看某个文件(短路径可用)
remote locks --json                # 原始 JSON,给程序或另一个 agent 读
```

**持有者是按机器报的**:`client=<登记条目名> (<来源IP>)  session=<会话前8位>`。机器名来自服务端自己的 client 条目(登录时就知道),不需要再去查什么节点列表;会话号并列保留,因为**同一台机器上的两个 agent 共用一个条目但是不同的锁持有者**,只有会话号能区分。服务端认不出条目时退回只显示会话号。

`--reason` 会一路带到**撞锁的那一方**:抢不到时的报错形如 `path held by client-b (192.0.2.137) session a1b2c3d4 until … — 精简 AGENTS`,用途和持有起点都在,不必去问人。它也进审计日志,并且**跨 remoted 重启保留**(持有机器同样保留)。

`lock` 对同一持有者是幂等的、兼作续租:重新 `lock` 不带 `--reason` 时**沿用原来的用途**,持有起点也**不会被重置**,只有到期时间往后延。

## 改文件策略小结

- **看 / 搜 / 小改**：就地做——原生 pwsh 或 `remote cat/ls/grep/edit`，不必为一两处改动 pull 到本机。
- **大改 / 多处改 / 较长时间**：`checkout` → 本机改 → `checkin`。
- **别用无锁的 `pull`→改→`push`**：不防并发、回写无校验，容易和别人的改动对撞。
