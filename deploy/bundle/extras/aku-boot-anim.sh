#!/bin/bash
# ============================================================
# M20-r3 开机动画入口（由 aku-boot-anim.service 在 akucenter 之前调用）
# 读 boot.conf 决定播哪套动画；任何失败都不能挡住开机。
# ============================================================
set -u
HERE="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
CONF="$HERE/boot.conf"
BIN="$HERE/bin/akuboot"

BOOT_ANIM=tech
BOOT_ANIM_MS=80
BOOT_ANIM_MAX=6
BOOT_ANIM_VENDOR_DIR=/opt/aku/web
if [ -f "$CONF" ]; then
    # shellcheck disable=SC1090
    . "$CONF" 2>/dev/null || true
fi

if [ "$BOOT_ANIM" = "off" ]; then
    echo "[aku-boot-anim] 已通过 boot.conf 关闭"
    exit 0
fi
if [ ! -x "$BIN" ]; then
    echo "[aku-boot-anim] 找不到 $BIN，跳过（不影响开机）"
    exit 0
fi
if [ ! -e /dev/fb0 ]; then
    echo "[aku-boot-anim] 没有 /dev/fb0，跳过"
    exit 0
fi

echo "[aku-boot-anim] mode=$BOOT_ANIM ms=$BOOT_ANIM_MS max=${BOOT_ANIM_MAX}s vendor=$BOOT_ANIM_VENDOR_DIR"
"$BIN" -fb /dev/fb0 \
       -font-cn "$HERE/fonts/HarmonyOS_Sans_SC_Regular.ttf" \
       -mode "$BOOT_ANIM" \
       -vendor-dir "$BOOT_ANIM_VENDOR_DIR" \
       -ms "$BOOT_ANIM_MS" \
       -max "$BOOT_ANIM_MAX" || echo "[aku-boot-anim] 播放失败，忽略并继续开机"
exit 0
