# Git-Sync-Hub (Git-Sync-Relay SPEC v1.0)

面向 NAT 内网环境的轻量级 Git 自动同步系统。通过公网无状态中继服务端接收 GitHub / GitLab / Gitea Push Webhook，经由 WebSocket 长连接实时通知内网客户端，结合 **服务端时间戳 + 来源优先级** 与 **客户端 Commit 树（DAG）最终仲裁**，实现零数据库、零误操作的自动化安全拉取。

## 三端组成

1. **公网中继服务端 (`cmd/server`)**：无状态、纯内存 Room 订阅表与状态缓存，提供 `/ws`、`/webhook/github`、`/webhook/gitlab`、`/webhook/gitea`、`/healthz`。
2. **无头 CLI Agent (`cmd/agent`)**：单文件静态二进制，适合内网 Linux 服务器通过 `systemd` 托管运行。
3. **MyGo 原生桌面客户端 (根包 `main.go`)**：纯 Go 原生界面（无 WebView、无 cgo），内置：
   - 仓库管理（目录选择、Git Remote 自动检测与 RepoKey 计算、单仓/全仓手动同步、`post_sync_cmd` 回调命令配置）
   - 连接与设置（中继地址、Bearer 令牌掩码切换、兜底轮询、断线重连安全检查）
   - 系统托盘常驻（关闭窗口最小化到托盘、托盘实时连接状态、快捷同步与退出）
   - 单实例锁与开机自动启动开关
   - 实时运行日志（按天滚动保留 30 天，支持复制、清空与打开日志目录）

## 快速开始

### 1. 运行服务端

```powershell
Copy-Item configs/server.example.yaml server.yaml
# 编辑 server.yaml 设置 auth.ws_token 和各平台 webhook secret
go run ./cmd/server -config server.yaml
```

### 2. 运行桌面客户端

```powershell
go run .
# 或指定配置文件：
go run . -config agent.yaml
```

首次启动会在系统用户数据目录自动生成 `agent.yaml`，在「连接与设置」中填入服务端 `wss://.../ws` 与 `ws_token`，在「仓库管理」中添加本地仓库目录即可。

### 3. 运行无头 CLI Agent（服务器部署）

```powershell
Copy-Item configs/agent.example.yaml agent.yaml
go run ./cmd/agent -config agent.yaml
```

## 构建与打包

### 交叉编译服务端与 CLI Agent

```powershell
# Linux amd64 静态二进制示例
$env:CGO_ENABLED="0"; $env:GOOS="linux"; $env:GOARCH="amd64"
go build -ldflags "-s -w" -o dist/git-relay-server ./cmd/server
go build -ldflags "-s -w" -o dist/git-sync-agent   ./cmd/agent
```

### 打包 Windows 桌面客户端（MyGo）

```powershell
$env:MYGO_LDFLAGS = "-X main.buildTime=$((Get-Date).ToUniversalTime().ToString("yyyy-MM-dd'T'HH:mm:ss'Z'"))"
$env:GOFLAGS = "-tags=mygo_nowebview"
go tool mygo build -platform windows/amd64
```

产物位于 `build/windows-amd64/`。

## 测试与检查

```powershell
gofmt -l .
go build ./...
go vet ./...
go tool mygo vet .
CGO_ENABLED=0 go test -v ./...
```

## 部署与反向代理文档

- 远程服务器与内网 Agent 部署指南：[`doc/deploy-server.md`](doc/deploy-server.md)
- Nginx HTTPS / WSS 反向代理配置详解：[`doc/nginx-config.md`](doc/nginx-config.md)
- Nginx 配置示例模板：[`configs/nginx.example.conf`](configs/nginx.example.conf)
