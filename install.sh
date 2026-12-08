#!/usr/bin/env bash
set -euo pipefail

REPO="guihuatu2022/2027-openlist-helper"
BIN_NAME="openlist-helper"
INSTALL_DIR="/opt/openlist-helper"
SERVICE_NAME="openlist-helper"
LISTEN_ADDR="${LISTEN_ADDR:-127.0.0.1:18080}"
GOMEMLIMIT_VAL="${GOMEMLIMIT_VAL:-256MiB}"

RED='\033[0;31m'
GREEN='\033[0;32m'
YELLOW='\033[1;33m'
NC='\033[0m'

info()  { echo -e "${GREEN}[INFO]${NC} $*"; }
warn()  { echo -e "${YELLOW}[WARN]${NC} $*"; }
error() { echo -e "${RED}[ERR ]${NC} $*"; exit 1; }

require_root() {
  if [[ "$(id -u)" -ne 0 ]]; then
    error "请使用 root 权限运行，例如：sudo bash install.sh"
  fi
}

detect_arch() {
  local m
  m="$(uname -m)"
  case "$m" in
    x86_64|amd64)   echo "amd64" ;;
    aarch64|arm64)  echo "arm64" ;;
    *) error "暂不支持的 CPU 架构: $m" ;;
  esac
}

uninstall_app() {
  require_root
  info "正在停止并卸载 ${SERVICE_NAME}..."
  systemctl stop "${SERVICE_NAME}" 2>/dev/null || true
  systemctl disable "${SERVICE_NAME}" 2>/dev/null || true
  rm -f "/etc/systemd/system/${SERVICE_NAME}.service"
  systemctl daemon-reload
  rm -f "${INSTALL_DIR}/${BIN_NAME}"
  info "程序与服务已移除（保留了 ${INSTALL_DIR}/data 数据目录，如需彻底清空请手动删除）。"
  exit 0
}

if [[ "${1:-}" == "uninstall" ]]; then
  uninstall_app
fi

require_root
ARCH="$(detect_arch)"
info "检测到系统架构: linux/${ARCH}"

command -v curl >/dev/null 2>&1 || error "缺少 curl，请先安装 curl"
if ! command -v systemctl >/dev/null 2>&1; then
  error "当前系统没有 systemd（systemctl），无法自动注册开机自启，请手动运行二进制或用容器部署。"
fi
if ! command -v ffmpeg >/dev/null 2>&1; then
  warn "未检测到 ffmpeg，短剧转封装与视频体检将不可用（建议执行 apt install -y ffmpeg 安装）。"
fi

mkdir -p "${INSTALL_DIR}/data" "${INSTALL_DIR}/cache"

TMP_DIR="$(mktemp -d)"
trap 'rm -rf "${TMP_DIR}"' EXIT

# 国内访问 GitHub 困难时，可用镜像加速，例如：
#   curl -fsSL ... | sudo GH_PROXY=https://gh-proxy.com/ bash
GH_PROXY="${GH_PROXY:-}"
if [[ -n "${GH_PROXY}" && "${GH_PROXY}" != */ ]]; then
  GH_PROXY="${GH_PROXY}/"
fi

DOWNLOAD_URL="${GH_PROXY}https://github.com/${REPO}/releases/latest/download/${BIN_NAME}-linux-${ARCH}"
CHECKSUM_URL="${GH_PROXY}https://github.com/${REPO}/releases/latest/download/checksums.txt"
TMP_BIN="${INSTALL_DIR}/${BIN_NAME}.new"

info "正在下载最新版本: ${DOWNLOAD_URL}"
curl -fL --retry 3 --retry-delay 2 --connect-timeout 15 -o "${TMP_BIN}" "${DOWNLOAD_URL}" || error "下载失败，请确认仓库已通过 GitHub Actions 生成过 Release，或改用 GH_PROXY 镜像重试。"
chmod +x "${TMP_BIN}"

# 校验 SHA256：防止下载被篡改、截断或 CDN 缓存了旧文件
if command -v sha256sum >/dev/null 2>&1 && curl -fsSL --retry 3 --connect-timeout 15 -o "${TMP_DIR}/checksums.txt" "${CHECKSUM_URL}"; then
  EXPECTED="$(awk -v f="${BIN_NAME}-linux-${ARCH}" '$2 == f {print $1; exit}' "${TMP_DIR}/checksums.txt")"
  if [[ -n "${EXPECTED}" ]]; then
    ACTUAL="$(sha256sum "${TMP_BIN}" | awk '{print $1}')"
    if [[ "${ACTUAL}" != "${EXPECTED}" ]]; then
      rm -f "${TMP_BIN}"
      error "SHA256 校验失败（期望 ${EXPECTED}，实际 ${ACTUAL}），已中止安装。"
    fi
    info "SHA256 校验通过"
  else
    warn "checksums.txt 中没有 linux/${ARCH} 的校验值，跳过完整性校验。"
  fi
else
  warn "无法获取 checksums.txt 或缺少 sha256sum，跳过完整性校验。"
fi

if systemctl is-active --quiet "${SERVICE_NAME}" 2>/dev/null; then
  info "停止旧版服务..."
  systemctl stop "${SERVICE_NAME}"
fi

mv -f "${TMP_BIN}" "${INSTALL_DIR}/${BIN_NAME}"

cat > "/etc/systemd/system/${SERVICE_NAME}.service" <<EOF
[Unit]
Description=OpenList Auto-Mover & Drama Tracker Helper
After=network-online.target
Wants=network-online.target

[Service]
Type=simple
WorkingDirectory=${INSTALL_DIR}
Environment=GOMEMLIMIT=${GOMEMLIMIT_VAL}
Environment=GOGC=50
ExecStart=${INSTALL_DIR}/${BIN_NAME} --listen ${LISTEN_ADDR} --data ${INSTALL_DIR}/data --cache ${INSTALL_DIR}/cache
Restart=on-failure
RestartSec=5
LimitNOFILE=65535

# 基础沙箱加固：禁止提权、隔离 /tmp 与家目录、只允许写安装目录
NoNewPrivileges=yes
PrivateTmp=yes
ProtectSystem=full
ProtectHome=yes
ProtectKernelTunables=yes
ProtectControlGroups=yes
RestrictSUIDSGID=yes
ReadWritePaths=${INSTALL_DIR}

[Install]
WantedBy=multi-user.target
EOF

systemctl daemon-reload
systemctl enable "${SERVICE_NAME}"
systemctl restart "${SERVICE_NAME}"

sleep 2
if systemctl is-active --quiet "${SERVICE_NAME}"; then
  # 本机健康检查，确认端口真的起来了
  if command -v curl >/dev/null 2>&1; then
    if curl -fsS --max-time 5 "http://${LISTEN_ADDR}/api/health" >/dev/null 2>&1; then
      info "健康检查通过：/api/health 正常响应"
    else
      warn "服务已启动但 /api/health 暂未响应，请稍后执行：curl http://${LISTEN_ADDR}/api/health"
    fi
  fi
  info "部署成功！"
  echo "--------------------------------------------------------"
  echo "  安装目录 : ${INSTALL_DIR}"
  echo "  本机地址 : http://${LISTEN_ADDR}"
  echo "  健康检查 : curl http://${LISTEN_ADDR}/api/health"
  echo "  默认账号 : admin / admin123 (登录后请到「运行与排障 → 后台安全」立即改密)"
  echo "  反向代理 : 建议用 Caddy/Nginx 把 443 反代到 ${LISTEN_ADDR} 并上 HTTPS"
  echo "  常用命令 : systemctl status ${SERVICE_NAME}"
  echo "             journalctl -u ${SERVICE_NAME} -f"
  echo "  升级命令 : 重新执行本安装脚本即可（数据保留在 ${INSTALL_DIR}/data）"
  echo "  卸载命令 : sudo bash install.sh uninstall"
  echo "--------------------------------------------------------"
else
  error "服务启动失败，请执行 journalctl -u ${SERVICE_NAME} -n 50 查看日志。"
fi
