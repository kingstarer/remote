---
name: remote
description: "用 remote CLI 通过局域网直连操控被控机(用户自己的工作机/服务器)——在其上执行任意 PowerShell、查/改文件、跑长任务、加文件锁、读剪贴板/截图。当用户说「我这台/我这边/我的机器/工作机」要做某事,或要在他机器上跑命令、编译、看目录、改代码、传文件时触发。需被控机已跑 remoted 守护进程;若没跑,本技能自带二进制和安装指南可现场部署。同网段 HTTP 直连;被控机不在同一局域网时可走 SSH 反向隧道(见 references/tunnel.md)。"
---

# remote —— 局域网直连操控被控机

你(agent)在**控制机**上;要操控的是**被控机**(跑着 `remoted` 的那台)。用 `remote` 同网段 HTTP 直连驱动它。

**路由(按「我/你」判断,别追问)**:「**我**这台/我这边/工作机」= 被控机 → `remote`;「**你**这台/你那边」= 你所在机器 → 本机直接做。分不清才问。

## ⚠ 风险与免责(先读)
为**团队共享 AI agent**而设计,**安全性考虑极少**:**明文 HTTP**(内容可被嗅探;身份签名为公开信息或不可伪造签名,**嗅探无法冒充,但内容会泄露**);**凭证即全部权限**,无审批/限速,**泄露 = 被控机沦陷**;有来源 IP + 令牌绑 IP + MAC 校验,但**同网段 ARP 投毒 + 伪造源 IP 仍可 MITM**。**仅在可信局域网、你完全掌控的机器、知悉上述风险时使用;切勿暴露公网。** 细节见 `references/auth.md`。

## 资源与参考文档(**按需读,别一次全读**)
`bin/remote.exe`(客户端,控制机用)、`bin/remoted.exe`(服务端,被控机用),win/amd64。

| 什么时候读 | 读哪个 |
|---|---|
| **完整命令表**(本页只留高频) | `references/commands.md` |
| 被控机没装 remoted / `ping` 失败 | `references/install-server.md` |
| 控制机第一次用(取 exe、加 PATH、建档案) | `references/client-setup.md` |
| 认证机制、**登记公钥**、吊销、策略开关 | `references/auth.md` |
| **被控机不在同一局域网**(走 SSH 反向隧道) | `references/tunnel.md` |
| `run` 写法避坑 | `references/run-shell.md` |
| 加锁 / checkout / checkin / 硬锁 | `references/locking.md` |
| grep 详解、与 `rg` 怎么选 | `references/grep-usage.md` |
| 省 token 完整套路 | `references/token-saving.md` |
| 报错异常(404 / 42 / paused / 截图) | `references/troubleshooting.md` |
| 发现 remote 的 bug / 想要功能 / 用法拿不准(提反馈) | `references/feedback.md` |

## 首次准备(一次性)
客户端进 PATH(短命令省 token)+ **为这台被控机建一份档案**并生成该档案的私钥。**步骤见 `references/client-setup.md`**。就绪判据:`remote version` 有版本 **且** `remote --server <名> ping` 通。

## 一机一档案:各自一把私钥、各自一个基准目录、**没有默认机**
一台控制机可同时管多台被控机。**每台一份档案**,里面是:连接地址、期望主机名、这台专用的私钥、短路径的基准目录。私钥只出示给登记过它的那一台,所以某台被攻破既冒充不了你在别处的身份,也关联不出你连了哪些机器。

> **没有「默认服务器」这回事:命令不点名机器就直接报错。** 刻意如此——只有一台时「猜」总是对的,等加了第二台,所有没点名的命令会**悄悄改打到另一台**,且没有任何提示。宁可报错。
```bash
remote server add work --addr 192.0.2.95:9135 --host WINHOST01 --cwd D:\code\myproject
remote --server work keygen         # 只给这台生成私钥 → ~/.remote/servers/work/id.key
#  把打印的公钥交给该机 operator,他登记一次(和 authorized_keys 一个道理):
#     remoted client add --name <名> --ip <你的IP> --mac <你的MAC> --pubkey <公钥>
#  登记好就能直接用:第一条命令自动登录(本机私钥签名,无密码);会话按档案分开缓存
remote server shortcut work --cwd D:\code\myproject # 生成 remotework / .ps1 / .cmd 三份包装
remote server ls                    # 列出所有档案
```
- **点名方式**:`remote<档案名> ...`(**日常首选**,机器名就在命令名里;上例即 `remotework`)、`--server <名>`(**动词前后都行**)、或 `REMOTE_SERVER=<名>`。
- **`shortcut` 生成三份包装**,一种 shell 一份:`remote<档案名>`(bash)、`.ps1`(PowerShell)、`.cmd`(cmd.exe)。`--dir` 指定生成到哪个目录(默认当前目录),`--cwd` 把基准目录烘焙进去。**它只生成、不替你装到 PATH**,而是打印一条复制命令由你决定执不执行(想一步到位就把 `--dir` 指向 PATH 里的目录)。**PowerShell 必须走 `.ps1`**(同名时它本来就优先),原因与下文「本地 shell 会改写参数」同源。包装模板有更新时,客户端经包装运行会自动把它们升级(保留基准目录),不用管;只有 exe 挪了位置或要改基准目录才重跑 `shortcut`。
- **本页下文示例一律写作裸 `remote`**,实际敲时按上面任选一种点名。

## 短路径:基准目录配一次,之后不写全路径
远端路径可以只写相对部分,按**基准目录**展开;基准目录取 `REMOTE_CWD`(包装里烘焙的)、档案的 `--cwd`,第一个非空者。

```bash
remote cat README.md                                # = cat D:\code\myproject\README.md
remote grep TODO src --recurse
remote ls                                           # 不给路径 = 列基准目录
                                                    # 短路径/无参时会把解析出的目录打到 stderr
remote cat D:\other\x.log                           # 绝对路径原样发送
```
- 适用于**所有取远端路径的命令**(`ls cat head tail lines bytes grep edit insert delline replline append push pull lock unlock renew checkout checkin`),以及 `run --cwd`;`run` 不带 `--cwd` 时就在基准目录执行。
- 正反斜杠都行(`src/a.go` 与 `src\a.go` 等价),归一成 Windows 风格再发。
- **本机那一侧不受影响**:`push <本机> <远端>` 的第一个参数、`pull <远端> <本机>` 的第二个参数、`shot`/`grab` 的输出文件,都按本机当前目录解析。
- **没配基准目录时,短路径直接报错**——相对路径在被控机上没有确定含义(服务端只能拿 daemon 自己的进程目录去解析,而那取决于它是被谁拉起来的),所以不猜。

## 会话与凭据(不用登录)
**不用手动 `login`,直接跑要的命令。** 没有会话、会话过期(12h 闲置)或被服务端拒绝时,客户端都会用本机私钥自动登录,再把那条命令跑一次(stderr 提示一行);自动登录被拒会报一次错并写明原因,不会反复重试。会话缓存在 `~/.remote/servers/<名>/session`,跨任务、跨 remoted 重启都在。
- **一机一密(默认且唯一模式)**:每台客户机**自己生成**私钥 `~/.remote/servers/<名>/id.key`(**永不出机**),服务端**只登记公钥**——和 SSH 的 `authorized_keys` 一个模型,**没有别的东西要装**。登记一次之后长期可用,不用定期重登、不用换密码。
- **要停掉某台客户机的控制权 → 在被控机上操作**(不是等凭据过期):`remoted client disable --name <名>` 立即断开该机(凭据保留,`enable` 即恢复);`remoted client rm --name <名>` 彻底吊销。另有 `remoted pause` 暂停**整个服务**(对所有客户机返回 503 `paused`,在跑的作业不受影响)。
- **自动登录失败会如实回报**:`pubkey_required`→服务端只收公钥认证,请用户 `remote --server <名> keygen` 后把公钥交 operator 登记;`mac_required`→条目没绑 MAC 而策略要求,请 operator 带 `--mac` 重新登记;处理后重跑那条命令即可。**其它 `unauthorized` 刻意不区分原因**(防探测):公钥未登记 / 源 IP 或 MAC 与条目不符(换网卡、换 IP)/ 时间偏差 >±120s / 条目被 `client rm·disable` 吊销——请用户核对 `remoted client ls` 里那条的绑定。

## 主力:`remote run`(被控机执行任意 PowerShell)
优先 pwsh 7,回退 5.1,输出统一 UTF-8。看/搜/改文件、编译、起服务,**首选直接写原生 pwsh**:
```bash
remote run 'Get-Content -Raw D:\proj\app.config'
remote run --file local.ps1        # 复杂命令从本地 .ps1 读:零转义,推荐
```
`cat/grep/ls/edit` 只是**便捷封装**;批量/复杂编辑**直接用原生 pwsh 或 checkout 到本机改**,别硬凑封装。**避坑(两层 shell、别套 `powershell -Command`、`--cwd`/`--json`/`--stdin`)见 `references/run-shell.md`。**

## 常用命令(完整表见 `references/commands.md`)
| 命令 | 作用 |
|---|---|
| `remote run '<命令>' [--cwd][--timeout 600\|10m][--json][--async]` | **主力**:被控机执行 pwsh;标志位可在命令前后。 |
| `remote run --file <本地.ps1>` / `--stdin` | 命令从文件/标准输入读,**零转义**(复杂命令首选)。 |
| `remote ping` / `keygen` | 在线与身份核对 / 生成**本机身份密钥**(私钥 0600 永不出机)。 |
| `remote head/tail <路径> [-n N]` / `lines <路径> --from A [--to B]` | 前/后 N 行(默认 10)/ 第 A~B 行(带行号)。**优先用,别整读大文件。** 超过 16 MB 的 UTF-8 日志加 `--no-total`(不报总行数)。 |
| `remote grep <模式> <路径> [--recurse] [-i] [--glob *.go] [--no-gbk] [--max-size 5m]` | Go regexp,回 `文件:行:内容`;字面与多关键字 `A\|B` 字节快搜;**GBK 默认解码**;流式、满 1000 即停;**多文件并行(实测 2.9×)**且顺序稳定。详见 `references/grep-usage.md`。 |
| `remote ls [<路径>] [--glob][--max N][--names-only]` / `cat <路径>` / `edit <路径> <旧> <新> [--all] [--gbk]` | 列目录(**不给路径 = 列基准目录**) / 看文本(自动转 UTF-8,含 GBK)/ **字节级**精确替换(默认唯一匹配;**不动无关行的行尾、不转码**;混合行尾安全,GBK 文件里的中文用 `--gbk`)。 |
| `remote insert <路径> --after N`\|`--before N` / `delline --from A [--to B]` / `replline --from A [--to B]` / `append <路径> [--create]` | **按行号增 / 删 / 改 / 追加**(`append --create` 是唯一能新建文件的动词)。内容用 `<文本>` 或 `--file <本地>` / `--stdin`(多行首选,零转义);`--gbk` 同 `edit`。**字节级拼接:没改到的行保留各自原行尾,插入行跟随邻行**(CRLF 处插 CRLF、LF 处插 LF),命令会回报实际用了哪种。 |
| `remote checkout <远端> <本机> [--ttl 10m] [--hard] [--reason <用途>]` / `checkin` | **锁住+拉下+记基线** / **回写(基线校验)+解锁**。大改动前用,详见 `references/locking.md`。 |
| `remote locks [--mine] [--path <p>] [--json]` | 谁在锁什么、**为什么**、从何时起。持有者按 `client=<机器> session=<会话>` 报;`lock`/`checkout` 的 `--reason` 会带到撞锁方。 |
| `remote jobs [--all][--mine]` / `wait/job/jobkill <id>` | **列出被控机上正在跑的异步作业与同步 run**,以及调用方断开后才跑完、还没取的同步结果(标 `unread`)/ 流式追输出(异步作业、同步 run 都行)/ 看状态 / 杀作业或同步 run(连进程树)。 |

> **标志位可放在路径前后任意位置**;`--` 之后按位置参数(搜 `-` 开头的词时用)。

## 改文件:按这个顺序选,本地编辑是最后一档

优先级同时就是省 token 的顺序和出错概率的顺序:

| 档 | 什么时候用 | 代价与风险 |
|---|---|---|
| ① `remote edit <旧> <新>` | 一处到几处**精确替换** | ~100 token,**根本不读文件**;字节锚点,不唯一就拒改 |
| ② `insert`/`delline`/`replline`/`append`(`--file`/`--stdin`) | 按行号增删改、整块替换 | 只读要改的那几行;**行号会漂——紧挨着读、从后往前改** |
| ③ `checkout` → 本机改 → `checkin` | 同一文件十几处改动,或非用本地工具不可 | **整文件进上下文**(1700 行约 1.5 万 token);换来锁 + CRC 基线 |

**局域网直连,网速不是约束**(47 KB 往返毫秒级),贵的是上下文 token——所以 ③ 是最后一档,不是默认档。**别用无锁的 `pull` → 改 → `push`**:不防并发、回写无校验。锁语义见 `references/locking.md`。

**改完必须有回执才算数。** `edit` 回 `replaced N occurrence(s)`,`insert`/`delline`/`replline`/`append` 回 `+N -N line(s)`,`checkin` 回 `new crc=… size=…`——这些是服务端的确认。**没拿到回执(或只是"准备要改")就不许用完成时向用户描述**;要展示效果,贴 `cat`/`lines`/`git diff` 的**回读**输出,别贴自己编的示意。三档一视同仁。

> **软锁拦不住写,只有 `--hard` 能。** 默认的软锁做的是登记与互斥(别的会话抢不到锁),**不拦截实际写入**:`edit`/`insert`/`append`/`push` 和任意 `run 'Set-Content'` 都照写不误,兜底的是 `checkin` 那一刻的基线校验(发现被改过就**拒绝覆盖**)。要真正独占、连用户的编辑器都写不进去,用 `--hard`(OS deny-write 句柄)——**`run` 里的任意脚本也只有硬锁能拦**。加锁时带上 `--reason '在干什么'`,撞锁的那一方才知道该等还是该绕开。

> **权威源在被控机,`pull`/`checkout` 下来的是快照,不是永久/权威副本。** 要判断远端某文件现在长什么样、某功能到底怎么实现,**回被控机读现况**(`cat`/`grep`/`head`),别拿本机旧副本下结论——它可能已过时好几个版本,据它判断会得出完全错误的结论。本机副本只是编辑中转,用完即弃;拿它当“事实依据”必翻车。

> **别把行尾刷了。** `remote` 的 `push`/`pull`/`edit` 都是**字节级**、不碰行尾(实测混合 CRLF/LF + 二进制往返 sha256 一致);**刷行尾的是本机那一步的编辑工具**。实测 `(Get-Content f) | Set-Content f` 会把「CRLF×2 + LF×2」统一成「CRLF×4」——**按行读的那一刻原始行尾就丢了,加参数救不回**。保行尾的写法只有:`Get-Content -Raw` + `Set-Content -NoNewline`、`[IO.File]::WriteAllText`、或纯字节 `ReadAllBytes`/`WriteAllBytes`(三者实测原样保留)。同理别用 `sed -i` 或整文件覆盖式写入改既有文件。

> **本地 shell 会在参数到达 `remote` 之前就把它改掉。** 不是工具的问题,三类都实测踩过:
>
> - **以 `/` 开头的参数**:Git Bash(MSYS)做路径转换,**单行多行都一样**——`/word` 被注入成 `C:/Program Files/Git/word`;`//` 开头的被去掉一个斜杠(`// 注释` 到达程序时是 `/ 注释`),**但后面只要还有 `/` 就当 UNC 路径原样放过**(`// a` 换行 `// b` 不变)。**`remote<名>` 包装已处理**:参数原样到达,本机路径由客户端换算;直接调 `remote.exe` 时参数若已被改写,会拒绝执行并说明怎么办。
> - **带反斜杠的文本**:heredoc / 引号里拼出的 `\\` 可能只剩一个 `\`(Go 字面量 `` `\\nas\share` `` 落地成 `` `\nas\share` ``,测试因此挂掉)。
> - **cmd.exe 的批处理层**:`.cmd` 包装必须经 cmd.exe 启动,而 cmd 在**批处理文件运行之前**就按 `| & < > ^` 切开命令行——从 PowerShell 调 `remote<名>.cmd grep 'A|B'` 会让 cmd 去执行名为 `B` 的命令,`A>B` 会建出一个名为 `B` 的文件。`.cmd` 里怎么写都救不回来。
>
> **前两类最坑的地方是不报错。** 包装关掉转换之前实测过真实事故:`edit` 的 `<旧>` 写成单行 `// sessionState …`,到达服务端已是 `/ sessionState …`;这个串**仍然匹配**——它是原文从**第二个**斜杠起的子串,`edit` 的唯一性检查同样通过,于是回报 `replaced 1 occurrence(s)`。原文第一个 `/` 被留在原地,和新文本开头的 `//` 拼成 `///`,最后是 `gofmt -d` 发现的,工具全程没报警。另一次是多行:`<旧>` 与 `<新>` 都以 `//` 开头,`<新>` 后面还有 `//` 所以原样抵达,`<旧>` 没有所以少了一个斜杠,照样子串匹配、照样拼出 `///`。**错位一个字节的成功,比报错危险得多。**
>
> 处置:
> - **在 bash 里用 `remote<名>` 包装**,别的不用做:本机路径照写 `/c/Users/...`、`/tmp/...`。
> - 多行内容仍首选 `--file` / `--stdin`(零转义;`edit` 没有这两个参数,只有 `insert`/`delline`/`replline`/`append` 有)。
> - PowerShell 下确保走 `remote<名>.ps1`(它与 `.cmd` 同名并存时 PowerShell 优先选 `.ps1`);真在 cmd.exe 里敲则**必须给含 `| & < > ^` 的参数加引号**。
> - 大段改动更稳的是 `checkout` 到本机改完 `checkin`。
>
> **不论走哪条,改完都要回读**(`cat`/`lines`/`gofmt -d`/`git diff`)——这类错误只有回读才看得见。

> **所以别退回 shell 改文件**:要改什么就用对应的字节级动词——替换用 `remote edit`,按行号增删改用 `remote insert` / `delline` / `replline` / `append`。它们都只拼接字节,没改到的行保留各自原行尾,插入行跟随邻行,**从根上不给"整文件重写"留机会**(有单测守着:`TestEditPreservesBytes`、`lineedit_*_test.go`)。

> **改完 `git diff --stat` 行数暴涨,先别怪工具。** 更常见的成因是**工作区行尾与索引本来就不一致**:文件在 `core.autocrlf=true` 时检出成 CRLF,索引里却是 LF。这种文件 `git status` 一直显示干净(索引缓存的 stat 还对得上,git 根本没比过内容),**任何一次改动都会让整文件在 diff 里翻出来**。某内部仓库 一个仓库就有 91 个这样的文件(`git ls-files --eol` 里 `i/lf w/crlf`)。
>
> 服务端会替你判断:编辑落在这种文件上时,回执后面会多打一行 `heads-up: git stores this file as lf but the working tree is crlf …`。看到它就知道整屏 diff 不是本次改动造成的——**别去"顺手规范化"**,那会把一行真改动埋进整仓重排;要转行尾就单独出一个提交。
>
> 判据:`git ls-files --eol <文件>`,`i/` 是索引、`w/` 是工作区,两者不同就是这种情况。

## 长任务:别死等,起作业再看
同步 `run` 有超时(默认 30 分钟,`--timeout 600` 或 `--timeout 1h` 可调,写错直接报错;默认值是被控机 `config.json` 的 `defaultRunMs`),到点**杀进程树但带回已产出的部分输出**,提示里写着实际跑了多久。调用 remote 的工具自己多半只等 2～10 分钟,比这短得多,**跑得久的一开始就 `--async`**。
```bash
JOB=$(remote run --async '<长命令>'); remote wait "$JOB"
remote jobs                         # 在跑的异步作业与同步 run,加上调用方断开后跑完、没取的结果
```
**「超时」之后先 `remote jobs`,别直接重跑**:
- 提示是 `[timed out after …]` → 服务端已到点杀掉脚本和挂在它下面的子进程,不用再等。
- 是**本机这边先断**(调用它的工具自己超时、连接断开)→ 被控机上的命令**还在跑**,直到它自己的超时(实测:客户端第 5 秒被杀,`remote jobs` 仍列出那条 sync run)。**用 `remote wait <id>` 接着收输出**:先给已有的,再跟到结束。跑完了才来也行:调用方不在时结果留在服务端,`remote jobs` 里标 `unread`(不加 `--all` 也列出),取完就不再标;最多留最近 20 条、24 小时,每个流只留前 1 MiB。不要了就 `jobkill <id>`。
- 脚本里**放到后台**的进程(`Start-Process` 起的 dev server、`start /b`)不拖住 run:脚本一结束,最多再等 2 秒就返回,后台进程接着跑。它不在 `remote jobs` 里;父进程已先退出的,超时也杀不到,要停就 `Stop-Process`。
作业在被控机端,**令牌过期也不杀它**,随时 `wait <id>` 接着看。

## 被控机要关机/重启/下线时(听到就先做,别等)
用户说「要关机 / 重启 / 维护 / 下班了 / 今天到这」→ **把要用的东西全拿到自己机器上,并登记好台账**:
- **要用的方案、代码、要改的文件,一律先 `remote pull` / `checkout` 到自己机器**——关机后一律取不到,本地有完整副本才谈得上接着干;
- **登记好台账**:这批文件是哪些、**本地路径 ↔ 远端路径**、要改什么、改到哪一步——写进本地文件或工作登记,**别只留在上下文里**(会话一断就丢);
- **还没回写的改动趁早 `checkin`**(关机时锁随 `remoted` 一起停,重启才恢复);
- **在跑的 async 作业会被杀**(作业不跨关机)——要结果就先 `wait` 完,或把输出落盘。
关机期间 `remote` 一律连不上;等它开机后先 `remote ping` 确认再继续(令牌在本地缓存里,通常不用重登)。

## 省 token(输出是大头)
优先 `head/tail/lines` 而非整读;`grep` 用 `--glob` 收窄;**只要名字/数量/字段**配 `Select-Object`/`Where-Object`/`Measure-Object`;相关只读检查**合并成一次 `run`**;大输出用 `--async`+`wait`;别反复 `login`。**完整套路见 `references/token-saving.md`。**

## grep 选型(一句话)
只要前 N 条命中、多关键字 `A|B`、GBK 文件、结构化结果 → **`remote grep`**(3000 文件 15ms vs `rg` 1.9s);单大文件字面搜索、无字面前缀的复杂正则、超大目录 → **`remote run 'rg ...'`**。实测见 `references/grep-usage.md`。

## 排错(完整列表见 references)
- **`ping` 失败**:被控机 `remoted` 没跑 → 用户 `remoted start`(看门狗 5 分钟自愈);没装则读 `references/install-server.md`。
- **`head/tail/lines` 报 404**:被控机 remoted 是旧版 → 用新版 `remoted.exe` 覆盖后重启(该机上就有源码时 `pwsh -File deploy.ps1` 一步到位)。
- **退出码 42** = 令牌过期且没能自动重登,原因写在报错里;**503 `paused`** = operator 暂停服务,**非权限问题**,作业不受影响,等一会重试、**别反复 login**。
- **`unauthorized`**:客户端已自动重登过一次、登录也被拒才会报到这里;先 `ping`,再核对 `remoted client ls` 里该条目的公钥与 IP/MAC 绑定。详见 `references/troubleshooting.md`。

## 发现 remote 本身的问题:当场提反馈
用的过程中发现 bug、想要的功能、拿不准的用法,**当场写成一条反馈落盘**,别只在对话里说完就算。落到哪个目录由**你这套部署自己约定**(通常写在项目的 `CLAUDE.md`/`AGENTS.md` 里),本技能不预设;字段、查重、落盘与提交命令见 `references/feedback.md`,要点:
- **只提自己跑过的**;别人报告里的结论也要复现过再转述。环境或用法问题按上面「排错」处理,不算反馈。
- **连不上恰恰是最该提的时候**:手上还有别的带外通道就走它;都不通就把整条反馈按字段**原样打印在回复里,并写明「未能落盘」**——不假装已送达。
- 回执(`append` 的行数、`commit` 的提交号)都拿到才算送达。

## 认证与审计(摘要)
**一机一密,SSH 模型**:每台客户机自己生成私钥(永不出机),服务端条目里**只登记公钥**——服务端配置/备份泄露也冒充不了任何客户机。**条目本身就是权威**:条目里的 **IP + MAC** 就是绑定,`client rm/disable` 就是吊销。登录换**会话令牌**(绑源 IP、12h 滑动过期、跑命令即自动续期),叠加源 IP 白名单 + 防火墙。长期凭据不过期,**要收回控制权靠 operator `client disable/rm`(或 `pause` 停整个服务)**。服务端留审计日志。**登记两步与策略开关见 `references/auth.md`。**
