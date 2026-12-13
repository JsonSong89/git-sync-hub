# AGENTS.md

面向 AI coding agent 的项目约定。功能说明和使用文档见 `README.md`。

## 项目概况

- 模块名：`git-sync-hub`（Git-Sync-Relay SPEC v1.0 完整实现）
- 三端形态（零 cgo）：
  - `cmd/server/`：无状态公网中继服务端（纯内存 Room 与缓存，支持 GitHub / GitLab / Gitea Webhook）
  - `cmd/agent/`：无头 CLI Agent（面向 Linux / 服务器 `systemd` 托管）
  - 根包 `main.go` + `internal/view/`：MyGo 原生桌面 GUI 客户端（参考 `../afile-tidying`，含系统托盘、单实例锁、开机自启）

## 常用命令（pwsh）

```powershell
go build ./... ; go vet ./...
CGO_ENABLED=0 go test ./...
go tool mygo vet .
go run .                              # 运行桌面客户端
go run ./cmd/server -config server.yaml
go run ./cmd/agent  -config agent.yaml
```

## 目录与分层约束

- `pkg/giturl/`：URL 归一化与 MD5 RepoKey 计算（服务端与客户端必须保持完全一致）。
- `pkg/protocol/`：WebSocket JSON 消息信封与状态常量。
- `internal/server/`：Hub 状态机（规则 A/B/C）、单连接 `readPump/writePump`、Webhook 验签。
- `internal/agent/`：核心 Agent 服务（Git DAG 安全仲裁、互斥 + 合并去重、`post_sync_cmd`、WS 指数退避重连）。
- `internal/applog/`：按天滚动日志文件（保留 30 天）+ 内存环形缓冲 + `slog.Handler` 桥接。
- `internal/view/`：**唯一允许 import `github.com/egoist/mygo/ui` 的包**。后台 goroutine 只能通过 `a.post(...)`（`Window.Update`）更新 UI 状态。

## 行为红线

- **绝对安全**：客户端严禁执行 `git reset --hard`、`git clean -fd`、`git checkout -f` 等破坏性命令；所有 Git 子进程必须注入 `GIT_TERMINAL_PROMPT=0`。
- **双层仲裁**：服务端使用 Git `%ct` 时间戳与来源优先级（Webhook > Client）做快速启发式对齐；客户端收到通知后必须先 `git fetch`，再以 `git merge-base --is-ancestor` 做最终 DAG 仲裁。
- **单连接写安全**：WebSocket 写入必须经由唯一写协程串行发送。
