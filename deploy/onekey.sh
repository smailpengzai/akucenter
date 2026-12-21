#!/bin/bash
# ============================================================
# PC 侧一键部署入口（Git Bash / Linux / macOS 都能跑）
#
#   bash deploy/onekey.sh 192.168.0.108          # 上传 + 安装 + 自检
#   bash deploy/onekey.sh 192.168.0.108 --check  # 只做刷机后体检，不改系统
#   AKU_PASS=xxxx bash deploy/onekey.sh <IP>     # SSH 密码不是 123456 时
#   bash deploy/onekey.sh <IP> <包路径>          # 指定别的 tar.gz
#
# 内部走 onekey_push.py（paramiko）。这台设备的 SFTP 协商会失败，
# 所以用 SSH exec 通道 + stdin 流式传输，和 push.py 是同一条已验证的链路。
# ============================================================
set -euo pipefail

HERE="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
ROOT="$(dirname "$HERE")"
HOST="${1:-192.168.0.108}"
PKG="$(ls -t "$ROOT"/dist/akucenter-*-armv7l.tar.gz 2>/dev/null | head -1 || true)"
MODE=""
PY="${PYTHON:-python}"

# 第二个参数可能是包路径，也可能是 --check
if [ $# -ge 2 ]; then
    case "$2" in
        --check) MODE="--check" ;;
        *)       PKG="$2" ;;
    esac
fi
[ $# -ge 3 ] && [ "$3" = "--check" ] && MODE="--check"

if [ ! -f "$PKG" ]; then
    echo "找不到部署包：$PKG"
    echo "先生成：python $HERE/build_bundle.py"
    exit 1
fi

echo "设备  : $HOST"
echo "部署包: $PKG ($(du -h "$PKG" | cut -f1))"
echo "模式  : $([ -n "$MODE" ] && echo 仅体检 || echo 上传并安装)"
echo

"$PY" "$HERE/onekey_push.py" --host "$HOST" --pkg "$PKG" $MODE
