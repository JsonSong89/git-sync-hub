#!/usr/bin/env bash
set -euo pipefail

# Git-Sync-Relay Linux 服务端一键安装脚本
# 用法:
#   sudo bash deploy/linux/install-server.sh /path/to/git-relay-server-linux-amd64

if [ "$(id -u)" -ne 0 ]; then
  echo "请使用 root 或 sudo 运行本脚本" >&2
  exit 1
fi

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
BIN_SRC="${1:-}"

if [ -z "$BIN_SRC" ] || [ ! -f "$BIN_SRC" ]; then
  echo "用法: sudo bash $0 <git-relay-server 二进制路径>" >&2
  exit 1
fi

INSTALL_BIN="/opt/git-sync-hub/bin/git-relay-server"
CONFIG_DIR="/etc/git-sync-hub"
CONFIG_FILE="${CONFIG_DIR}/server.yaml"
SERVICE_FILE="/etc/systemd/system/git-relay-server.service"

echo "[1/5] 创建系统用户 gitsync..."
if ! id -u gitsync >/dev/null 2>&1; then
  useradd --system --no-create-home --shell /usr/sbin/nologin gitsync
fi

echo "[2/5] 安装二进制到 ${INSTALL_BIN}..."
install -d -m 755 /opt/git-sync-hub/bin "${CONFIG_DIR}"
install -m 755 "$BIN_SRC" "$INSTALL_BIN"
chown -R gitsync:gitsync /opt/git-sync-hub

echo "[3/5] 准备配置文件 ${CONFIG_FILE}..."
if [ ! -f "$CONFIG_FILE" ]; then
  cp "${SCRIPT_DIR}/server.yaml.example" "$CONFIG_FILE"
  if command -v openssl >/dev/null 2>&1; then
    WS_TOKEN="$(openssl rand -hex 32)"
    GH_SECRET="$(openssl rand -hex 32)"
    sed -i "s/CHANGE_ME_WS_TOKEN/${WS_TOKEN}/g" "$CONFIG_FILE"
    sed -i "s/CHANGE_ME_GITHUB_SECRET/${GH_SECRET}/g" "$CONFIG_FILE"
    echo "    已自动生成随机 ws_token 与 github_secret，请查看 ${CONFIG_FILE}"
  else
    echo "    未检测到 openssl，请手动编辑 ${CONFIG_FILE} 替换占位密钥"
  fi
else
  echo "    已存在 ${CONFIG_FILE}，保留现有配置不覆盖"
fi
chown -R gitsync:gitsync "${CONFIG_DIR}"
chmod 600 "$CONFIG_FILE"

echo "[4/5] 安装并启动 systemd 服务..."
install -m 644 "${SCRIPT_DIR}/systemd/git-relay-server.service" "$SERVICE_FILE"
systemctl daemon-reload
systemctl enable --now git-relay-server

echo "[5/5] 验证健康检查..."
sleep 1
if curl -fsS http://127.0.0.1:8080/healthz; then
  echo ""
  echo "安装成功！接下来请配置 Nginx:"
  echo "  1. 复制 ${SCRIPT_DIR}/nginx/git-sync-hub.conf 到 /etc/nginx/conf.d/git-sync-hub.conf"
  echo "  2. 修改域名与 TLS 证书路径，然后执行: sudo nginx -t && sudo systemctl reload nginx"
  echo "  3. 查看生成的密钥: sudo cat ${CONFIG_FILE}"
else
  echo "健康检查未通过，请排查日志: sudo journalctl -u git-relay-server -n 50 --no-pager" >&2
  exit 1
fi
