# 远程服务器部署说明

本文档介绍如何在公网 Linux 服务器部署无状态中继服务端 `git-relay-server`，以及如何在内网 Linux 服务器部署无头客户端 `git-sync-agent` 并对接 GitHub / GitLab / Gitea Webhook。

> Nginx HTTPS/WSS 反向代理详细配置请参阅 [`doc/nginx-config.md`](nginx-config.md)。
>
> **快捷部署**：仓库已在 [`deploy/linux/`](../deploy/linux/) 预置了开箱即用的 Linux 配置文件模板与安装脚本（`server.yaml.example`、`systemd/git-relay-server.service`、`systemd/git-sync-agent.service`、`nginx/git-sync-hub.conf`、`install-server.sh`），可直接上传到 Linux 服务器执行 `sudo bash deploy/linux/install-server.sh <二进制路径>` 完成自动安装与密钥初始化。

---

## 1. 部署架构与前置条件

```text
GitHub / GitLab / Gitea
        │ HTTPS POST (/webhook/github|gitlab|gitea)
        ▼
公网服务器: Nginx (443 TLS/WSS) ──▶ 127.0.0.1:8080 (git-relay-server)
        ▲
        │ WSS 长连接 (主动外连，穿透 NAT)
内网服务器 (git-sync-agent) / Windows 桌面端 (git-sync-hub)
```

准备事项：
- 一台具备公网 IP 的 Linux 服务器（推荐 Ubuntu 22.04+ / Debian 12+ / Rocky Linux 9+）
- 一个指向该服务器公网 IP 的域名（例如 `sync.yourdomain.com`）与有效 HTTPS 证书
- 公网防火墙仅需开放 `80/tcp`（证书续期与跳转）与 `443/tcp`，**不要**将 `8080` 直接暴露到公网

---

## 2. 编译静态二进制

本项目零 cgo，可在任意平台直接交叉编译出 Linux 单文件静态二进制。

### 在 Windows (PowerShell) 交叉编译

```powershell
New-Item -ItemType Directory -Force -Path dist | Out-Null
$buildTime = (Get-Date).ToUniversalTime().ToString("yyyy-MM-dd'T'HH:mm:ss'Z'")
$ldflags = "-s -w -X main.version=0.1.0 -X main.buildTime=$buildTime"

$env:CGO_ENABLED = "0"
$env:GOOS = "linux"
$env:GOARCH = "amd64"   # ARM 服务器请改为 arm64

go build -ldflags $ldflags -o dist/git-relay-server ./cmd/server
go build -ldflags $ldflags -o dist/git-sync-agent   ./cmd/agent
```

### 在 Linux / macOS 交叉编译

```bash
make build-all
# 产物位于 dist/ 目录
```

---

## 3. 公网服务器部署 `git-relay-server`

### 3.1 创建目录与低权限运行用户

```bash
sudo useradd --system --no-create-home --shell /usr/sbin/nologin gitsync
sudo mkdir -p /opt/git-sync-hub/bin /etc/git-sync-hub
```

将编译好的 `git-relay-server` 上传至 `/opt/git-sync-hub/bin/git-relay-server` 并赋予执行权限：

```bash
sudo chmod 755 /opt/git-sync-hub/bin/git-relay-server
```

### 3.2 生成随机密钥并编写 `/etc/git-sync-hub/server.yaml`

使用 `openssl` 生成高强度随机 Token / Secret（建议每个字段使用不同随机值）：

```bash
openssl rand -hex 32   # ws_token
openssl rand -hex 32   # github_secret / gitlab_token / gitea_secret
```

写入 `/etc/git-sync-hub/server.yaml`：

```yaml
listen_addr: "127.0.0.1:8080"
log_level: "info"

auth:
  ws_token: "<替换为生成的 ws_token>"

webhooks:
  # 仅填写需要启用的平台密钥，留空的平台接口会自动返回 403
  github_secret: "<替换为 GitHub Webhook Secret>"
  gitlab_token: "<替换为 GitLab Secret Token>"
  gitea_secret: "<替换为 Gitea Webhook Secret>"

heartbeat:
  ping_interval_sec: 30
  pong_timeout_sec: 90
```

收紧配置文件权限，避免密钥泄露：

```bash
sudo chown -R gitsync:gitsync /etc/git-sync-hub /opt/git-sync-hub
sudo chmod 600 /etc/git-sync-hub/server.yaml
```

### 3.3 配置 `systemd` 服务

创建 `/etc/systemd/system/git-relay-server.service`：

```ini
[Unit]
Description=Git-Sync-Relay Stateless Server
After=network-online.target
Wants=network-online.target

[Service]
Type=simple
User=gitsync
Group=gitsync
ExecStart=/opt/git-sync-hub/bin/git-relay-server -config /etc/git-sync-hub/server.yaml
Restart=always
RestartSec=5
LimitNOFILE=65535

# 基础安全加固
NoNewPrivileges=true
PrivateTmp=true
ProtectSystem=strict
ProtectHome=true

[Install]
WantedBy=multi-user.target
```

启动并设置开机自启：

```bash
sudo systemctl daemon-reload
sudo systemctl enable --now git-relay-server
sudo systemctl status git-relay-server
```

### 3.4 验证服务端健康状态

```bash
curl -s http://127.0.0.1:8080/healthz
# 预期返回类似: {"cached":0,"clients":0,"rooms":0,"status":"ok"}
```

### 3.5 监控已连接 Agent（`/status`）

`/status` 返回每个已连接 agent 的仓库与最近一次同步状态（需与 `/ws` 相同的 `Authorization: Bearer <ws_token>`）：

```bash
curl -s -H "Authorization: Bearer <ws_token>" http://127.0.0.1:8080/status
# {"status":"ok","now":"...","clients":9,"repos":1,"detail":{"clients":[{"client_id":"hmu",
#  "repo_key":"...","hash":"...","status":"up_to_date","message":"已是最新提交","updated_at":"..."}],"cache":[...]}}
```

`status` 取值同 `status_report`（`synced` / `up_to_date` / `skipped` / `conflict_aborted` / `error`）；
agent 在**连接时**、收到通知时、以及每次兜底轮询时各上报一次，所以 `updated_at` 一直在推进说明链路活着。

查看实时日志：

```bash
sudo journalctl -u git-relay-server -f
```

---

## 4. 内网 Linux 服务器部署 `git-sync-agent`

> **安全提示**：内网 Agent **严禁使用 `root` 运行**！请务必使用拥有对应本地 Git 仓库读写权限和 SSH Key（或 Git Credential）权限的普通业务用户运行，否则拉取后的文件属主可能变成 `root`，导致部署或开发权限异常。

### 4.1 预验证非交互式 `git fetch`

Agent 执行所有 Git 子进程时都会强制注入 `GIT_TERMINAL_PROMPT=0`，因此在启用服务前，请切换到运行用户验证免密拉取是否畅通：

```bash
# 以运行用户（例如 deploy）测试
cd /var/www/project-a
GIT_TERMINAL_PROMPT=0 git fetch origin main
```

若使用 SSH 拉取，确保首次连接已将远端主机公钥写入 `~/.ssh/known_hosts`（例如 `ssh -T git@github.com`），且私钥无交互式 passphrase（或已托管至该用户的 `ssh-agent`）。

### 4.2 编写 `agent.yaml`

以用户 `deploy` 为例，放置于 `/home/deploy/.config/git-sync-hub/agent.yaml`：

```yaml
client_id: "prod-app-node-01"
server_url: "wss://sync.yourdomain.com/ws"
ws_token: "<与服务端 auth.ws_token 完全一致>"
log_level: "info"

fallback_poll_sec: 600
sync_on_reconnect: true

repos:
  - name: "project-a"
    path: "/var/www/project-a"
    branch: "main"
    remote: "origin"
    merge_mode: "ff-only"        # 推荐默认 ff-only；需自动三方合并时可改为 auto-merge
    git_timeout_sec: 60
    post_sync_cmd: ""            # 可选，例如 "sudo /usr/bin/systemctl reload nginx"
```

```bash
chmod 600 /home/deploy/.config/git-sync-hub/agent.yaml
```

### 4.3 配置 `systemd` 服务

创建 `/etc/systemd/system/git-sync-agent.service`：

```ini
[Unit]
Description=Git-Sync-Relay Client Agent
After=network-online.target
Wants=network-online.target

[Service]
Type=simple
User=deploy
Group=deploy
Environment="HOME=/home/deploy"
ExecStart=/usr/local/bin/git-sync-agent -config /home/deploy/.config/git-sync-hub/agent.yaml
Restart=always
RestartSec=5

[Install]
WantedBy=multi-user.target
```

启动与查看日志：

```bash
sudo systemctl daemon-reload
sudo systemctl enable --now git-sync-agent
sudo journalctl -u git-sync-agent -f
```

---

## 5. Git 平台 Webhook 配置

完成 Nginx HTTPS 反代（见 [`doc/nginx-config.md`](nginx-config.md)）后，在对应代码托管平台仓库的 **Settings → Webhooks** 添加推送钩子：

| 平台 | Payload URL | Content type | 鉴权字段 | 触发事件 |
| :--- | :--- | :--- | :--- | :--- |
| **GitHub** | `https://sync.yourdomain.com/webhook/github` | `application/json` | `Secret` 填 `github_secret` | Just the `push` event |
| **GitLab** | `https://sync.yourdomain.com/webhook/gitlab` | `application/json` | `Secret token` 填 `gitlab_token` | `Push events` |
| **Gitea** | `https://sync.yourdomain.com/webhook/gitea` | `application/json` | `Secret` 填 `gitea_secret` | `Push events` |
| **阿里云 Codeup** | `https://sync.yourdomain.com/webhook/codeup` | `application/json` | `Secret Token` 填 `codeup_token` | 仅勾「推送事件」 |

> **Codeup 说明**：Codeup（云效代码管理）的推送 payload 是「GitLab 风味」但不兼容 GitLab 入口——密钥走 `X-Codeup-Token` 头（明文比对，非 HMAC），仓库地址在 `repository.git_http_url` 而非 `project.*`，因此单独提供 `/webhook/codeup`。
> 面板上的「Test Hook」只发 `{"before":...,"after":...}`、不含 `ref`，会被判为 `non-branch ref` 返回 `ignored`，属正常现象，需真实 push 才能验证链路。

> **RepoKey 对齐说明**：客户端与 Webhook 即使一方使用 SSH（`git@github.com:Org/Repo.git`）、另一方使用 HTTPS（`https://github.com/org/repo.git`），两端均会按 SPEC §2 自动归一化为 `github.com/org/repo` 并与目标分支拼装计算相同的 MD5 `repo_key`。

---

## 6. 升级与常见排查

### 平滑升级二进制
服务端为纯内存无状态设计，重启后各内网 Agent 会自动以指数退避（1s → 30s ±20% 抖动）重连，并在重连后通过 `register` 自动重建房间订阅与状态对齐：

```bash
sudo cp git-relay-server /opt/git-sync-hub/bin/git-relay-server
sudo systemctl restart git-relay-server
```

### 常见问题排查

| 现象 | 可能原因 | 排查方式 |
| :--- | :--- | :--- |
| Agent 日志报 `HTTP 401` | `ws_token` 不一致或 Nginx 未透传 `Authorization` 头 | 检查 `server.yaml` 与 `agent.yaml` 的 `ws_token`，确认反代未剥离请求头 |
| Agent 每 60s 自动断开重连 | Nginx `proxy_read_timeout` 使用了默认 60s | 按 [`doc/nginx-config.md`](nginx-config.md) 将 `proxy_read_timeout` 调大至 `300s` |
| Webhook 返回 `401` | 平台 Secret/Token 与 `server.yaml` 不一致，或 Content-Type 选成了 `x-www-form-urlencoded` | 确认平台选择 `application/json` 并重新核对密钥 |
| Webhook 返回 `200`，但 `notified: 0` | Agent 未在线，或当前配置分支与推送分支不一致，或客户端已有最新提交 | 对比 `journalctl -u git-relay-server` 中的 `repo_key` 与客户端检测到的 `repo_key` |
| 客户端状态显示 `skipped` | 本地不在目标分支、工作区有未提交修改冲突、或本地与远端已分叉（`ff-only` 模式） | 手动在本地执行 `git status` 与 `git branch` 处理，Agent 绝不会覆盖本地改动 |
