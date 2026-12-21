#!/bin/bash
# ============================================================
# AKU Center M2 · 把 akumanager 集成进 Go 单进程
#   1. 停 akucenter → 备份 M1 二进制 → 装 M2 二进制（避免 Text file busy）
#   2. 停用老 akumanager，:8080 由 akucenter 以相同 API 路径接管
#   3. sysboot / showtime / fm 三个服务保持停用且不出现在管理列表
#   4. aku-web(:80) / AKUBox(:2268) 一律不动
#   5. 随时 bash install-m2.sh --rollback 回到 M1 + 老 akumanager
# ============================================================
set -u

SRC="$(cd "$(dirname "$0")" && pwd)"
DST=/opt/aku/akucenter
SVC=/etc/systemd/system/akucenter.service
LOG="$DST/akucenter.log"
BAK="$DST/akucenter.m1.bak"

step() { echo; echo "== $* =="; }
ok()   { echo "  [OK] $*"; }
warn() { echo "  [!]  $*"; }
die()  { echo "  [X]  $*" >&2; exit 1; }

# ---------------- 回退 ----------------
if [ "${1:-}" = "--rollback" ]; then
    step "回退到 M1 + 老 akumanager"
    systemctl stop akucenter 2>/dev/null || true
    [ -f "$BAK" ] || die "找不到 M1 备份 $BAK"
    install -m 755 "$BAK" "$DST/akucenter" || die "恢复二进制失败"
    systemctl enable akumanager 2>/dev/null || true
    systemctl start akumanager 2>/dev/null && ok "akumanager 已恢复 (:8080)" || warn "akumanager 启动失败"
    install -m 644 "$SRC/akucenter.service" "$SVC"
    systemctl daemon-reload
    systemctl start akucenter || die "akucenter 启动失败"
    sleep 2
    ok "akucenter: $(systemctl is-active akucenter)"
    echo "  已回退。M2 二进制仍在 $SRC/akucenter，随时可重新执行本脚本。"
    exit 0
fi

# ---------------- 前置检查 ----------------
step "前置检查"
[ "$(uname -m)" = "armv7l" ] || die "架构不是 armv7l（实际 $(uname -m)）"
[ -f "$SRC/akucenter" ] || die "同目录下找不到 M2 二进制"
[ -f "$DST/akucenter" ] || die "设备上没有 M1 安装，请先跑 install-m1.sh"
[ -e /dev/fb0 ] || die "找不到 /dev/fb0"
AVAIL=$(df -k /opt | awk 'NR==2{print $4}')
[ "${AVAIL:-0}" -ge 20000 ] || die "/opt 可用空间不足 20MB（${AVAIL}KB）"
ok "架构 armv7l · /opt 可用 $((AVAIL/1024)) MB · fb0 存在"

step "停服务并备份 M1 二进制"
systemctl stop akucenter 2>/dev/null && ok "akucenter 已停" || warn "akucenter 本来没在跑"
if [ ! -f "$BAK" ]; then
    cp -f "$DST/akucenter" "$BAK" || die "备份失败"
    ok "M1 二进制已备份到 $BAK"
else
    ok "已有 M1 备份，保留不覆盖"
fi

step "安装 M2 文件"
install -m 755 "$SRC/akucenter" "$DST/akucenter" || die "复制二进制失败"
ok "$(md5sum "$DST/akucenter" | awk '{print $1}')  $DST/akucenter ($(stat -c %s "$DST/akucenter") 字节)"
if [ -f "$SRC/services.json" ] && [ ! -f "$DST/services.json" ]; then
    install -m 644 "$SRC/services.json" "$DST/services.json"
    ok "服务列表已写入 $DST/services.json（不含 sysboot / showtime / fm）"
else
    ok "沿用已有 $DST/services.json"
fi
[ -f "$SRC/README.md" ] && install -m 644 "$SRC/README.md" "$DST/README.md"
install -m 755 "$SRC/install-m2.sh" "$DST/install-m2.sh"
install -m 644 "$SRC/akucenter.service" "$SVC"

step "停用老 akumanager，让出 :8080"
# 两个进程同时管音量/服务会互相打架；旧 API 路径由 akucenter 原样接管。
systemctl stop akumanager 2>/dev/null && ok "akumanager 已停" || ok "akumanager 本来没在跑"
systemctl disable akumanager 2>/dev/null || true
ok "akumanager: $(systemctl is-enabled akumanager 2>/dev/null || echo disabled)"

step "确保 sysboot / showtime / fm 保持停用"
for u in sysboot sys_boot showtime fm; do
    systemctl stop "$u" 2>/dev/null || true
    systemctl disable "$u" 2>/dev/null || true
done
for u in sysboot showtime fm; do
    printf '  %-10s %s / %s\n' "$u" \
        "$(systemctl is-active "$u" 2>/dev/null || echo inactive)" \
        "$(systemctl is-enabled "$u" 2>/dev/null || echo disabled)"
done

step "启动 akucenter(M2)"
systemctl daemon-reload
: > "$LOG"
systemctl start akucenter || die "启动失败，日志：$LOG"
sleep 4
[ "$(systemctl is-active akucenter 2>/dev/null)" = "active" ] || { tail -30 "$LOG"; die "未进入 active"; }
ok "systemd: active（未设开机自启，与 M1 一致）"

step "接口自检"
H=$(curl -s --max-time 5 http://127.0.0.1:8090/api/health || true)
[ -n "$H" ] || die ":8090 健康检查无响应"
ok ":8090 health $H"
S=$(curl -s --max-time 6 http://127.0.0.1:8090/api/services || true)
echo "$S" | grep -q 'sysboot\|showtime\|"name":"fm"' && die "服务列表仍含被移除的服务" || ok "服务列表不含 sysboot / showtime / fm"
printf '  services: %s\n' "$(echo "$S" | head -c 220)"
F=$(curl -s --max-time 8 http://127.0.0.1:8090/api/fm/list || true)
CNT=$(echo "$F" | grep -o '"name"' | wc -l)
ok "电台表: ${CNT} 个频道（来源 $(echo "$F" | grep -o '"list_from":"[^"]*"' | head -1)）"
[ "${CNT:-0}" -gt 10 ] || die "电台表异常"
L=$(curl -s --max-time 6 http://127.0.0.1:8080/api/fm/status || true)
[ -n "$L" ] && ok ":8080 兼容接口 $L" || warn ":8080 未就绪（检查 akumanager 是否仍占用端口）"
PNG=$(curl -s --max-time 5 -o /tmp/akucenter-m2.png -w '%{size_download}' http://127.0.0.1:8090/api/screen.png || true)
[ "${PNG:-0}" -gt 500 ] || die "屏幕镜像异常（${PNG} 字节）"
ok "屏幕镜像 ${PNG} 字节"

step "启动日志"
tail -14 "$LOG" | sed 's/^/  /'

IP=$(hostname -I 2>/dev/null | awk '{print $1}')
echo
echo "============================================================"
echo " M2 完成：http://${IP:-设备IP}:8090 （旧 :8080 API 同样可用）"
echo " 收音机：控制台点电台 → 屏幕自动切到「正在播放」页显示台名/频道/格式/时长"
echo " 回退：bash $DST/install-m2.sh --rollback"
echo "============================================================"
