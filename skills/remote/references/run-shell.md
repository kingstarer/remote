# `remote run` 写法规范（避坑）

`remote run '<命令>'` 在被控机执行任意 PowerShell（优先 pwsh 7，机器没有则回退 Windows PowerShell 5.1；两者输出都归一到 UTF-8）。

## 基本规矩

- **直接写 pwsh 语法**：内联 `$var`、`$(...)` 正常。
- **分清两层 shell**：`remote ...` 是在**本地 shell（bash 或 pwsh）**里敲的；pwsh 语法只写进 `remote run '...'` 的**引号内**（那才是远端）。别把 pwsh cmdlet 套到本地那层——bash 里给 `remote` 行首加 `[Console]::OutputEncoding=...`、或结尾 `| Select-Object`，bash 不认，会 `command not found`（exit 127）。
  - **截断输出用当前 shell 的**：bash `| head -60`，pwsh 才 `| Select-Object -First 60`。
  - 远端输出服务端已转 UTF-8，本地不用设编码。
- **别在里面再套 `powershell -Command "..."`**（那是 5.1、按 GBK 读中文会崩，外层还会先展开 `$var`）。跑 .ps1 用 `& 'C:\路径\x.ps1'`。
- **本地那层 shell 会改写参数**：Git Bash（MSYS）对**以 `/` 开头的参数**做路径转换，单行多行都一样——`/word` 变成 `C:/Program Files/Git/word`；`//` 开头的去掉一个斜杠（`// 注释` 到达程序时是 `/ 注释`），后面还有 `/` 的则当 UNC 路径原样放过。它**不报错**，改完的串还可能照常匹配（见 `SKILL.md`「改文件」里那次 `///` 事故）。**`remote<名>` 包装已处理**：参数原样到达，本机路径由客户端换算；直接调 `remote.exe` 时参数若已被改写，会拒绝执行并说明怎么办。
- **复杂命令（嵌套引号、正则带 `|`、多语句）免转义**：
  - `remote run --file x.ps1` —— 用 Write 工具把命令写成本地 .ps1，**零转义**，最推荐；
  - `--stdin` —— 从标准输入喂命令。
- **工作目录**：不带 `--cwd` 时就在**基准目录**执行（档案的 `--cwd`，或包装里烘焙的 `REMOTE_CWD`）；`--cwd <目录>` 临时覆盖，同样可短写。两者都没配时才落到 daemon 自己的进程目录（常是 System32）。
- **要机器可读的结构化输出**：命令加 `--json`，服务端 `ConvertTo-Json` 后返回。
- **stdout 与 stderr 分开返回**；单流超 1MB 会截断（带 `truncated` 标记），大输出用 `--async` + `wait` 取全量。

## 路径：写短路径，别在 shell 里拼

远端路径**直接写相对部分**就行，按档案 / 包装里配好的**基准目录**展开（见 `SKILL.md`「短路径」）：

```powershell
remote<名> cat src\main.go
remote<名> grep TODO src --recurse
remote<名> run 'Get-ChildItem' --cwd build
```

比在本地 shell 里用变量拼绝对路径更省事、也更省 token——变量不跨调用保留，基准目录配一次就长期生效。只有要够到基准目录之外的东西，才写绝对路径。

## 长任务

同步 `run` 有超时（默认 30 分钟，`--timeout 600` 或 `--timeout 1h`），到点**杀进程树**但**带回已产出的部分输出**。本机这边先断时（工具自己超时、连接断开），被控机上的命令会继续跑到它自己的超时，先 `remote jobs` 看它还在不在，别直接重跑，用 `remote wait <id>` 接着收输出；跑完了才来也能取，结果留 24 小时。脚本里放到后台的进程（`Start-Process` 起的 dev server、`start /b`）不会拖住 run：脚本一结束，最多再等 2 秒就返回，后台进程接着跑，`remote jobs` 里看不到它。

```bash
JOB=$(remote run --async '<长命令>'); remote wait "$JOB"
remote jobs    # 在跑的异步作业与同步 run，及调用方断开后跑完、没取的结果；忘了 id 从这里找
```

作业跑在**被控机服务端**，**令牌过期也不杀它**，随时 `remote wait <id>` 接着看。
