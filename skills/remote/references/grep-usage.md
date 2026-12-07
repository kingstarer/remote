# grep 用法与选型（`remote grep` vs `rg`）

## `remote grep` 能力

```bash
remote grep <模式> <路径> [--recurse] [-i] [--glob *.go] [--no-gbk] [--max-size 5m] [--max-hits N]
```

- Go regexp 语法，回 `文件:行:内容`。
- **纯字面与多关键字（竖线分隔）模式自动降级为字节快搜**：如 `deviceId`、`ERROR|WARN`、`失败|超时`。`-i` 下只含 ASCII 的字面与多关键字同样走快路（按 ASCII 折叠扫字节，结果与正则逐字一致；实测 2 MB 日志无命中 13.5 ms→0.18 ms），含中文或真正正则的 `-i` 仍走 Go 正则。
- **GBK/ANSI 文件默认解码后搜索**（中文关键词也能命中，末尾以 stderr 汇总提示）；`--no-gbk` 关闭解码，此时不可解码的文件整体跳过。
- `--max-size 5m` 跳过超大文件（代码库搜索建议加）。
- **流式读取**：内存固定、命中满 1000 条（`--max-hits 1~1000` 可调，标志放在模式或路径前后都行）即停、无总大小上限。
- **一次只接一个模式、一个路径**：多给的位置参数会直接报错（以前会被静默丢掉，只搜了第一个路径）；含空格的模式要加引号，多个目录用 `--recurse` 从共同父目录搜。
- **二进制（含 NUL）/UTF-16/转码失败的行都会明确报出**（stderr 的 `[skipped N file(s)...]`、行内 `[decode-failed]`），不会静默吞掉。
- **没搜完会说出来**：读不了的路径（权限、遍历中消失、I/O 故障）标成 `unreadable` 并另打一行 `[INCOMPLETE: N path(s) could not be read]`。这与 `binary`/`too-large` 是两回事——后者是看过了故意跳过，前者意味着**结果可能缺命中**。根路径本身读不了则整条命令失败，不给部分答案。
- **非法 `--glob` 直接报错退出**（如 `--glob '['` 回 `invalid glob "[": syntax error in pattern`），不会当成零命中。
- **多文件目录搜索会并行**（8 worker 上限，实测约 **2.9×** 加速），结果**顺序恒等于遍历顺序**（稳定、可复现）；全局命中上限在合并阶段统一施加。

## 选型：什么时候用 `remote grep`，什么时候用 `rg`

被控机通常装了 ripgrep（`rg`，在 PATH）。两者都能搜，按场景选（实测：52MB 单文件、500/3000 文件目录，两边都是独立进程公平计时）：

**优先 `remote grep`**：
1. **只要前 N 条命中** —— 它按**全局**上限计数，凑够就停（连后续文件都不遍历）：3000 文件场景 **15 ms vs `rg` 1.9 s**（差两个数量级；注意 `rg --max-count` 是**每文件**上限，语义不同）；
2. **多关键字** `A|B|C`（实测比 `rg` 快约 20%）；
3. **GBK/ANSI 文件** —— `rg` 默认搜不到（要加 `-E gbk`），我们默认解码并标注；
4. 需要**结构化结果**或跳过提示（二进制/不可解码文件）时。

**改用 `rg`**（`remote run 'rg ...'`）：
1. **单个大文件的字面搜索**（`rg` 用 mmap + SIMD，快约 40%）；
2. **复杂正则，尤其是没有字面前缀的**（如 `\d{6}-\w+`：我们慢约 6 倍）；
3. **数千文件的超大目录**（`rg` 多线程，快约 10%）。

**固定开销别忽略**：`remote run` 每条命令要起一次 PowerShell（本机实测 5.1 约 134 ms、pwsh7 约 401 ms），小搜索端到端比 `remote grep`（一次 HTTP）慢一个数量级——**能用 `remote grep` 就别绕 `remote run rg`**。

## 相关命令

```bash
remote head <路径> -n 50          # 前 50 行
remote tail <路径> -n 50          # 后 50 行
remote lines <路径> --from 100 --to 200   # 第 100~200 行，带行号（等价 sed -n '100,200p'）
remote bytes <路径> --from 0 --hex        # 字节区间 / hexdump
```

`head`/`tail`/`lines` 默认有 **16 MB 上限**（服务端要整文件解码才能兼容 GBK/UTF-16）——UTF-8 大日志加 `--no-total`（只读目标行附近、不报总行数），非 UTF-8 的大文件改用 `remote run 'Get-Content -LiteralPath <路径> -Tail N'` 或先 `pull` 下来看。
