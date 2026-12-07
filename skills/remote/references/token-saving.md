# 省 token（输出是大头，按需收窄）

花费主要在**命令输出**，不在命令本身。省法是「只取需要的」：

- **别整文件读**：头/尾/中间某段用原生的 `remote head <路径> -n 50`、`remote tail <路径> -n 50`、`remote lines <路径> --from 100 --to 200`（优先，少敲且省 token），或 `remote run 'Get-Content -LiteralPath <路径> -TotalCount 50'`；别无脑 `cat` 整个大文件。
- **`head`/`tail`/`lines` 默认有 16 MB 上限**：服务端要整文件解码才能兼容 GBK/UTF-16——UTF-8 大日志加 `--no-total`（只读目标行附近、不报总行数），非 UTF-8 的大文件改用 `remote run 'Get-Content -LiteralPath <路径> -Tail N'` 或先 `pull` 下来看。
- **搜索先收窄**：`remote grep <模式> <目录> --glob *.go`——缩目录 + 限后缀，别动辄全仓 `--recurse`。
- **只要名字/数量/字段**：用 `remote run` 配 `Select-Object`/`Where-Object`/`Measure-Object` 只回需要的列，比 `ls`/`cat` 的原始输出小得多。
- **相关只读检查合并成一次 `run`**，输出只留判断所需字段；别把无关操作塞进一条，也别无筛选地递归列整个项目。
- **结构化取值加 `--json`**；预计输出很大直接 `--async` + `wait`，别让 1 MB 截断后反复重试。
- **不用 `login`**：需要时客户端自动登录，过期或被拒也自动重登（见 `references/auth.md`）。
- **改文件别默认 `checkout`**:一处到几处替换用 `remote edit`(字节锚点,**根本不读文件**,约 100 token);`checkout` 会把整文件拉进上下文(1700 行约 1.5 万 token),只在同一文件十几处改动时才值。三档取舍见 `SKILL.md`「改文件」。
- **短命令 + 短路径**：客户端走 PATH（或 `remote<名>` 包装），远端路径只写相对基准目录的那一截，别把项目根前缀敲上几十遍（见 `SKILL.md`「短路径」）。

## 检查清单（动手前扫一眼）

| 情形 | 更省的做法 |
|---|---|
| 想看文件某段 | `head`/`tail`/`lines`，不是 `cat` |
| 想确认有没有某个东西 | `grep` + `--glob` 收窄，或 `Measure-Object` 数个数 |
| 想看目录里有什么 | `ls` 或 `Get-ChildItem | Select-Object Name,Length,LastWriteTime` |
| 想跑长命令 | `--async` + `wait`，别同步等到超时被截断 |
| 想拿结构化数据 | `--json`，别解析人类可读文本 |
