#!/usr/bin/env pwsh
# build.ps1 —— 编译 remote(客户端)/remoted(服务端),产物落 skills/remote/bin/。
# 放在 remote 模块根(与 go.mod 同级);exe 不入库(见 .gitignore),用时现编。
# 前提:本机装了 Go(https://go.dev/dl/)。
#
# Windows 版本信息(公司/产品/描述,给"这是正经软件"加分、减少 Defender 误报观感)
# 由 cmd/remoted、cmd/remote 下的 winres/winres.json 定义,已生成 rsrc_windows_amd64.syso
# 并入库,`go build` 会自动嵌入——本脚本无需改动。改了 winres.json 后重新生成:
#   go install github.com/tc-hib/go-winres@latest
#   (cd cmd/remoted; go-winres make --arch amd64)   # 对 cmd/remote 同样跑一遍
$ErrorActionPreference = 'Stop'
$root = $PSScriptRoot
if (-not (Test-Path (Join-Path $root 'go.mod'))) {
  throw "build.ps1 应放在 remote 模块根(与 go.mod 同级),当前:$root"
}
$bin = Join-Path $root 'skills\remote\bin'

# 找 go
$go = (Get-Command go -ErrorAction SilentlyContinue).Source
if (-not $go) {
  foreach ($c in @('C:\Program Files\Go\bin\go.exe', "$env:LOCALAPPDATA\Programs\Go\bin\go.exe")) {
    if (Test-Path $c) { $go = $c; break }
  }
}
if (-not $go) { throw "找不到 go:请安装 Go 或把 go 加进 PATH(https://go.dev/dl/)" }

# 由 go.exe 反推 GOROOT(仅当目录确像 GOROOT 时才设)
$maybe = Split-Path -Parent (Split-Path -Parent $go)
if (Test-Path (Join-Path $maybe 'src\runtime')) { $env:GOROOT = $maybe }

New-Item -ItemType Directory -Force $bin | Out-Null
$env:CGO_ENABLED = '0'; $env:GOOS = 'windows'; $env:GOARCH = 'amd64'
Push-Location $root
try {
  Write-Host "go:  $go"
  & $go build -o (Join-Path $bin 'remoted.exe') ./cmd/remoted
  if ($LASTEXITCODE) { throw 'go build remoted 失败' }
  & $go build -o (Join-Path $bin 'remote.exe')  ./cmd/remote
  if ($LASTEXITCODE) { throw 'go build remote 失败' }
}
finally { Pop-Location }

Write-Host "OK -> $bin"
Get-ChildItem $bin -Filter *.exe | ForEach-Object { "{0,-12} {1:N0} B" -f $_.Name, $_.Length }
