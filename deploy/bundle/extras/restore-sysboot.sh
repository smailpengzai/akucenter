#!/bin/bash
# 一键回到原厂状态：停掉 akucenter，按安装前记录恢复 sysboot / showtime。
set -u
DST=/opt/aku/akucenter
STATE="$DST/.pre-state"

echo "== 停止 AKU Center =="
systemctl stop akucenter 2>/dev/null && echo "  akucenter 已停" || echo "  akucenter 本来就没在跑"
systemctl disable akucenter 2>/dev/null || true
# M20-r3 的开机动画 / 硬件保障 / USB 直放单元也要撤掉，
# 否则回原厂后开机动画会和 sys_boot 抢 /dev/fb0。
for u in /etc/systemd/system/aku-boot-anim.service \
         /etc/systemd/system/aku-boot-hw.service \
         /etc/systemd/system/aku-uac.service; do
    n=$(basename "$u")
    systemctl stop "$n" 2>/dev/null || true
    systemctl disable "$n" 2>/dev/null || true
    rm -f "$u"
done
systemctl daemon-reload 2>/dev/null || true

SYSBOOT_ENABLED=$(grep '^SYSBOOT_ENABLED=' "$STATE" 2>/dev/null | cut -d= -f2)
SHOWTIME_ENABLED=$(grep '^SHOWTIME_ENABLED=' "$STATE" 2>/dev/null | cut -d= -f2)
if [ -z "$SYSBOOT_ENABLED" ]; then SYSBOOT_ENABLED=enabled; fi

echo "== 恢复 sysboot（安装前 enabled=$SYSBOOT_ENABLED）=="
if [ "$SYSBOOT_ENABLED" = "enabled" ]; then
    systemctl enable sysboot 2>/dev/null || true
else
    systemctl disable sysboot 2>/dev/null || true
fi
systemctl start sysboot || { echo "  [X] sysboot 启动失败" >&2; exit 1; }
sleep 2
echo "  sysboot: $(systemctl is-active sysboot 2>/dev/null || true) / $(systemctl is-enabled sysboot 2>/dev/null || true)"

echo "== showtime 保持按需 =="
if [ "$SHOWTIME_ENABLED" = "enabled" ]; then
    systemctl enable showtime 2>/dev/null || true
else
    systemctl disable showtime 2>/dev/null || true
fi
echo "  showtime: $(systemctl is-active showtime 2>/dev/null || true) / $(systemctl is-enabled showtime 2>/dev/null || true)"

echo
echo "已恢复原厂。/opt/aku/akucenter/ 目录保留（可随时再 bash install-m1.sh 装回来）。"
echo "如需彻底移除：systemctl stop akucenter; rm -rf $DST /etc/systemd/system/akucenter.service; systemctl daemon-reload"
