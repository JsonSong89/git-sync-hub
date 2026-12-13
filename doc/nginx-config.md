# Nginx 反向代理配置说明

公网 `git-relay-server` 默认仅监听本机回环地址 `127.0.0.1:8080`，生产环境强烈建议通过 Nginx 终结 TLS/HTTPS 并反向代理 `/ws`（WSS）与 `/webhook/`（HTTPS）。

基础示例模板另存有 [`configs/nginx.example.conf`](../configs/nginx.example.conf)。

---

## 1. 完整生产配置（独立子域名，推荐）

在 `/etc/nginx/conf.d/git-sync-hub.conf`（或 `/etc/nginx/sites-available/git-sync-hub`）创建如下配置：

```nginx
# 兼容 WebSocket 与普通 HTTP 的 Connection 头映射
map $http_upgrade $connection_upgrade {
    default upgrade;
    ''      close;
}

upstream git_relay_backend {
    server 127.0.0.1:8080;
    keepalive 16;
}

# HTTP 80 自动跳转 HTTPS（保留 ACME 证书续期路径）
server {
    listen 80;
    listen [::]:80;
    server_name sync.yourdomain.com;

    location /.well-known/acme-challenge/ {
        root /var/www/certbot;
    }

    location / {
        return 301 https://$host$request_uri;
    }
}

# HTTPS 443 主站点
server {
    listen 443 ssl http2;
    listen [::]:443 ssl http2;
    server_name sync.yourdomain.com;

    # TLS 证书（若使用 Certbot，路径一般为 /etc/letsencrypt/live/sync.yourdomain.com/...）
    ssl_certificate     /etc/nginx/ssl/sync.crt;
    ssl_certificate_key /etc/nginx/ssl/sync.key;

    ssl_protocols TLSv1.2 TLSv1.3;
    ssl_prefer_server_ciphers off;
    ssl_session_timeout 1d;
    ssl_session_cache shared:GitSyncSSL:10m;

    access_log /var/log/nginx/git-sync-hub.access.log;
    error_log  /var/log/nginx/git-sync-hub.error.log warn;

    # 1. WebSocket 长连接入口 (WSS)
    location = /ws {
        proxy_pass http://git_relay_backend;
        proxy_http_version 1.1;

        # WebSocket 协议升级必需头
        proxy_set_header Upgrade $http_upgrade;
        proxy_set_header Connection $connection_upgrade;

        # 透传真实来源与鉴权头
        proxy_set_header Host $host;
        proxy_set_header X-Real-IP $remote_addr;
        proxy_set_header X-Forwarded-For $proxy_add_x_forwarded_for;
        proxy_set_header X-Forwarded-Proto $scheme;

        # 必须大于服务端 heartbeat.ping_interval_sec (默认 30s)
        proxy_connect_timeout 15s;
        proxy_read_timeout 300s;
        proxy_send_timeout 300s;

        # 关闭代理缓冲，确保 sync_notify 零延迟送达
        proxy_buffering off;
    }

    # 2. Git 平台 Webhook 入口 (/webhook/github, /webhook/gitlab, /webhook/gitea)
    location /webhook/ {
        proxy_pass http://git_relay_backend;
        proxy_http_version 1.1;
        proxy_set_header Connection "";

        proxy_set_header Host $host;
        proxy_set_header X-Real-IP $remote_addr;
        proxy_set_header X-Forwarded-For $proxy_add_x_forwarded_for;
        proxy_set_header X-Forwarded-Proto $scheme;

        # 与服务端 5 MiB Body 上限对齐，避免批量提交 Push Payload 被 413 拒绝
        client_max_body_size 5m;
        proxy_read_timeout 30s;
    }

    # 3. 健康检查接口（建议仅允许本机或监控网段访问）
    location = /healthz {
        allow 127.0.0.1;
        allow ::1;
        # allow 10.0.0.0/8;   # 如需内网监控探活可按需放行
        deny all;

        proxy_pass http://git_relay_backend;
        proxy_set_header Host $host;
    }

    # 其余路径直接返回 404，减少扫描暴露面
    location / {
        return 404;
    }
}
```

---

## 2. 关键配置项详解

| 指令 | 推荐值 | 作用与注意事项 |
| :--- | :--- | :--- |
| `proxy_http_version 1.1` | `1.1` | Nginx 默认以 HTTP/1.0 转发上游请求，**不设 1.1 将无法完成 WebSocket 握手**。 |
| `Upgrade` / `Connection` | `$http_upgrade` / `$connection_upgrade` | 标准的 WebSocket 协议升级头；若缺失，客户端连接 `/ws` 会收到 `400 Bad Request`。 |
| `proxy_read_timeout` | `300s` | 服务端默认每 `30s` 发送原生 WebSocket `Ping` 帧，客户端响应 `Pong`。`proxy_read_timeout` 必须显著大于 `ping_interval_sec`，防止空闲连接被 Nginx 默认 60s 超时掐断。 |
| `proxy_buffering off` | `off` | 禁用缓冲，避免推送通知滞留在缓冲区。 |
| `client_max_body_size` | `5m` | Nginx 默认仅 `1m`，一次性推送大量 Commit 时 GitHub/GitLab Payload 可能超限返回 `413`；服务端自身也限制最大读取 5 MiB。 |
| `Authorization` 透传 | 默认透传 | 客户端通过 `Authorization: Bearer <ws_token>` 鉴权，请确保站点内没有覆盖或清空 `Authorization` 头的额外规则。 |

---

## 3. 复用已有域名的子路径配置（可选）

如果你不想新增二级域名，希望挂载到已有 HTTPS 站点的 `/git-sync/` 子路径下（即客户端填 `wss://www.yourdomain.com/git-sync/ws`，Webhook 填 `https://www.yourdomain.com/git-sync/webhook/github`），在现有 `server { ... }` 块中加入：

```nginx
location = /git-sync/ws {
    proxy_pass http://127.0.0.1:8080/ws;
    proxy_http_version 1.1;
    proxy_set_header Upgrade $http_upgrade;
    proxy_set_header Connection "upgrade";
    proxy_set_header Host $host;
    proxy_set_header X-Real-IP $remote_addr;
    proxy_read_timeout 300s;
    proxy_send_timeout 300s;
    proxy_buffering off;
}

location /git-sync/webhook/ {
    # 注意尾部斜杠：将 /git-sync/webhook/github 自动重写为 /webhook/github
    proxy_pass http://127.0.0.1:8080/webhook/;
    proxy_http_version 1.1;
    proxy_set_header Host $host;
    proxy_set_header X-Real-IP $remote_addr;
    client_max_body_size 5m;
}
```

---

## 4. 使用 Certbot 自动签发与续期 HTTPS 证书

以 Ubuntu / Debian 为例：

```bash
sudo apt update
sudo apt install -y nginx certbot python3-certbot-nginx

# 签发证书并自动写入配置（或使用 certonly --nginx 仅签发证书）
sudo certbot certonly --nginx -d sync.yourdomain.com

# 验证自动续期定时器
sudo certbot renew --dry-run
```

签发完成后，将上述配置中的证书路径替换为：
- `ssl_certificate /etc/letsencrypt/live/sync.yourdomain.com/fullchain.pem;`
- `ssl_certificate_key /etc/letsencrypt/live/sync.yourdomain.com/privkey.pem;`

---

## 5. 生效配置与联调验证

### 5.1 检查语法并重载 Nginx

```bash
sudo nginx -t
sudo systemctl reload nginx
```

### 5.2 验证 WebSocket 鉴权与升级链路

1. **无 Token 访问 `/ws` 应返回 `401 Unauthorized`**（证明请求已穿透 Nginx 抵达 `git-relay-server`）：

```bash
curl -i https://sync.yourdomain.com/ws
# 预期: HTTP/2 401
```

2. **模拟 WebSocket 握手升级测试**（替换为真实 `ws_token`）：

```bash
curl -i -N \
  -H "Connection: Upgrade" \
  -H "Upgrade: websocket" \
  -H "Sec-WebSocket-Version: 13" \
  -H "Sec-WebSocket-Key: dGhlIHNhbXBsZSBub25jZQ==" \
  -H "Authorization: Bearer <你的 ws_token>" \
  https://sync.yourdomain.com/ws
# 预期: HTTP/1.1 101 Switching Protocols（按 Ctrl+C 结束）
```

3. **验证 Webhook 验签链路**：

```bash
curl -i -X POST https://sync.yourdomain.com/webhook/github \
  -H "Content-Type: application/json" \
  -H "X-GitHub-Event: ping" \
  -d '{}'
# 未带签名预期返回 401 invalid signature（说明路由和验签均正常工作）
```

> 若前端还套了 **Cloudflare** 等 CDN，请确认开启 **WebSockets** 开关；Cloudflare 免费版空闲 WebSocket 超时约为 100s，而本服务端默认每 `30s` 发送心跳 Ping，可在 Cloudflare 后稳定保活。
