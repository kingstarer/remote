# bin —— 可执行文件目录(exe 不入库)

`remote.exe`(客户端)与 `remoted.exe`(服务端)**不提交到 git**——体积大、每次重建都变(见仓库根 `.gitignore` 的 `skills/remote/bin/*.exe`)。本文件只是占位,让空目录能进版本库。

获取 exe 二选一:
- **现编**:在**源码仓库** `remote/`(与 `go.mod` 同级)运行 `build.ps1`,产物直接落到本目录(需本机装 Go):
  ```powershell
  pwsh -File <仓库路径>\remote\build.ps1
  ```
  (`build.ps1` 在源码模块根,不在技能里——技能里没源码。)
- **拷贝**:从已编好的机器拷一份 `remote.exe` 到本目录(控制机只需客户端这一个)。

编好后把本目录加进 PATH(见 `../SKILL.md` 的「客户端安装」一节),即可直接 `remote ...`。
