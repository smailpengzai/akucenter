#!/bin/bash
# ============================================================
# AKU Center M1 骨架 · 真机试装
#   1. 只新增 /opt/aku/akucenter/，不覆盖任何原厂文件
#   2. 临时停用 sysboot / showtime（两者都会抢 /dev/fb0）
#   3. 启动 akucenter，监听 :8090，屏幕由 Go 独占绘制
#   4. 不设开机自启；随时用 restore-sysboot.sh 一键回原状
# ============================================================
set -u

SRC="$(cd "$(dirname "$0")" && pwd)"
DST=/opt/aku/akucenter
SVC=/etc/systemd/system/akucenter.service
LOG="$DST/akucenter.log"

step() { echo; echo "== $* =="; }
ok()   { echo "  [OK] $*"; }
warn() { echo "  [!]  $*"; }
die()  { echo "  [X]  $*" >&2; exit 1; }

step "前置检查"
[ "$(uname -m)" = "armv7l" ] || die "架构不是 armv7l（实际 $(uname -m)）"
ok "架构 armv7l"
[ -e /dev/fb0 ] || die "找不到 /dev/fb0"
ok "帧缓冲存在"
for f in /opt/aku/showtime/simfang.ttf /opt/aku/showtime/wwDigital.ttf; do
    [ -f "$f" ] || die "缺字体 $f"
done
ok "字体齐全"
[ -f "$SRC/akucenter" ] || die "同目录下找不到 akucenter 二进制"
[ -f "$SRC/akucenter.service" ] || die "同目录下找不到 akucenter.service"
AVAIL=$(df -k /opt | awk 'NR==2{print $4}')
[ "${AVAIL:-0}" -ge 20000 ] || die "/opt 可用空间不足 20MB（${AVAIL}KB）"
ok "/opt 可用 $((AVAIL/1024)) MB"
if ss -ltn 2>/dev/null | grep -q ':8090 '; then
    die ":8090 已被占用"
fi
ok ":8090 空闲"

step "记录安装前状态（供恢复用）"
mkdir -p "$DST" || die "无法创建 $DST"
{
    echo "TS=$(date '+%F %T')"
    echo "SYSBOOT_ACTIVE=$(systemctl is-active sysboot 2>/dev/null || true)"
    echo "SYSBOOT_ENABLED=$(systemctl is-enabled sysboot 2>/dev/null || true)"
    echo "SHOWTIME_ACTIVE=$(systemctl is-active showtime 2>/dev/null || true)"
    echo "SHOWTIME_ENABLED=$(systemctl is-enabled showtime 2>/dev/null || true)"
} > "$DST/.pre-state"
cat "$DST/.pre-state" | sed 's/^/  /'

step "安装文件"
install -m 755 "$SRC/akucenter" "$DST/akucenter" || die "复制二进制失败"
install -m 755 "$SRC/restore-sysboot.sh" "$DST/restore-sysboot.sh" || die "复制恢复脚本失败"
[ -f "$SRC/README.md" ] && install -m 644 "$SRC/README.md" "$DST/README.md"
install -m 644 "$SRC/akucenter.service" "$SVC" || die "安装 service 失败"
ok "$(md5sum "$DST/akucenter" | awk '{print $1}')  $DST/akucenter"
ok "$(stat -c %s "$DST/akucenter") 字节"

step "让出 /dev/fb0"
# showtime / sysboot 都可能正在写屏，必须先停；否则画面会被互相覆盖
systemctl stop showtime 2>/dev/null && ok "showtime 已停" || ok "showtime 本来就没在跑"
systemctl stop sysboot 2>/dev/null && ok "sysboot 已停" || warn "sysboot 停止失败，继续检查"
systemctl stop aku-weather-icon-fix.timer 2>/dev/null || true
# sys_boot 拉起的动画进程可能残留；按 PID 精确清理，不用 pkill -f（会误杀自己）
for p in $(ps -eo pid=,args= | awk '/play_bmp_sequen|show_text|show_image/ && !/awk/ {print $1}'); do
    kill "$p" 2>/dev/null && echo "  已结束残留绘制进程 pid=$p"
done
sleep 1
for u in showtime sysboot; do
    echo "  $u: $(systemctl is-active "$u" 2>/dev/null || true)"
done

step "启动 akucenter"
systemctl daemon-reload
: > "$LOG"
systemctl start akucenter || die "akucenter 启动失败，日志：$LOG"
sleep 3
ACT=$(systemctl is-active akucenter 2>/dev/null || true)
[ "$ACT" = "active" ] || { tail -30 "$LOG"; die "akucenter 未进入 active（$ACT）"; }
ok "systemd: $ACT（未设开机自启）"

HEALTH=$(curl -s --max-time 5 http://127.0.0.1:8090/api/health || true)
[ -n "$HEALTH" ] || die "健康检查无响应"
ok "健康检查: $HEALTH"
PNG=$(curl -s --max-time 5 -o /tmp/akucenter-screen.png -w '%{size_download}' http://127.0.0.1:8090/api/screen.png || true)
[ "${PNG:-0}" -gt 500 ] || die "屏幕镜像异常（${PNG} 字节）"
ok "屏幕镜像可读: ${PNG} 字节（从 /dev/fb0 读回）"

step "首帧日志"
tail -12 "$LOG" | sed 's/^/  /'

IP=$(hostname -I 2>/dev/null | awk '{print $1}')
echo
echo "============================================================"
echo " 试装完成。浏览器打开：http://${IP:-设备IP}:8090"
echo " 页面可切换「时钟页 / 渲染测试页 / 黑屏」，屏幕镜像每 2 秒刷新（BMP，免压缩）。"
echo " 「显存原始」按钮可按物理行序核对方向；若屏幕仍颠倒，见 README 的 -flip-y。"
echo
echo " 恢复原厂（重启 sys_boot、按键与动画回来）："
echo "   bash $DST/restore-sysboot.sh"
echo "============================================================"
