# 这台控制机首次装 remote 客户端(一次性)

只在 `remote version` 没有输出、或连不上被控机时做一遍。装好后本机长期可用短命令。

## 1. 拿到客户端 exe
本技能 `bin/remote.exe`(win/amd64)。若 `bin/` 里没有(exe 不入库,git 检出后为空):
- **现编**:在源码仓库 `remote/`(与 `go.mod` 同级)`pwsh -File build.ps1`(需 Go)。
- **拷贝**:让 operator 从已编好的机器 `scp` 一份 `remote.exe` 到 `bin/`。
- 详见 `bin/README.md`。

## 2. 加进 PATH(省 token,之后用短命令)
把「本技能里与 SKILL.md 同级的 `bin` 目录」加进**用户 PATH**(新起的 shell/工具调用即生效;比 `setx` 安全,不截断长 PATH):
```powershell
$bin = "<SKILL.md 同级的 bin 目录>"   # 如 G:\...\remote\bin 或 <项目>\.claude\skills\remote\bin
$u = [Environment]::GetEnvironmentVariable('PATH','User')
if ($u -notlike "*$bin*") { [Environment]::SetEnvironmentVariable('PATH', "$u;$bin", 'User') }
$env:PATH += ";$bin"                  # 让当前会话也立刻能用
```
若个别 shell 还没刷新到 PATH,临时 `$env:PATH += ";<bin目录>"` 或用一次全路径顶上。

## 3. 给这台被控机建档案(一次性,非密)
档案落 `~/.remote/config.json`,**每台被控机一份**,之后命令只需点它的名字。**没有「默认服务器」**,所以档案名是必须的:

```powershell
remote server add <名> --addr <被控机IP:端口> --host <被控机主机名> [--cwd <常用目录>]
# 例:remote server add work --addr 192.0.2.95:9135 --host WORKPC --cwd D:\code\myproject
# --cwd 是这台的基准目录:run 默认在这里执行,远端短路径也从这里算起(见 SKILL.md「短路径」)
```

## 4. 生成私钥,请 operator 登记公钥
```powershell
remote --server <名> keygen      # 私钥落 ~/.remote/servers/<名>/id.key,永不出机;打印公钥 + 本机 IP/MAC
# 把公钥交给该被控机的 operator,他 remoted client add --pubkey 登记一次(见 references/auth.md)
# 登记好之后不用登录:第一条命令自动用私钥登录
```

## 5. 生成快捷命令(日常首选)
```powershell
remote server shortcut <名> --cwd <基准目录>        # 默认生成在当前目录
# 它只**生成**三份包装,不往 PATH 里装任何东西,并打印一条把它们(和 remote.exe)
# 复制进 PATH 目录的命令 —— 执不执行由你决定。想一步到位就 --dir <PATH 里的目录>。
# 生成 remote<名>(bash)、.ps1(PowerShell)、.cmd(cmd.exe) 三份包装:机器名写在命令名里,不用每次带 --server
# 模板有更新时客户端会自动升级包装;exe 挪了位置或要改基准目录才重跑(不带 --cwd 沿用原来的)
```

## 6. 确认就绪
```powershell
remote version           # 有版本号 = 客户端装好
remote<名> ping          # 通 = 能连到被控机;不通见 references/troubleshooting.md 或 references/install-server.md
```

装完之后**不用登录**:第一条命令自动登录,会话过期或被拒也会自动重登;自动登录被拒时报错里写明原因。详见 `SKILL.md` 的「会话与凭据」。
