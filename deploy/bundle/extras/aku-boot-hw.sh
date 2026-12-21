#!/bin/bash
# ============================================================
# M22-r23 开机硬件保障（由 aku-boot-hw.service 调用，也可手动重跑）
#
# sys_boot / sysboot.service 在 M19 被停用后，开机时没人再唤起功放：
# 冷启动停在 0/63 时，音乐 / 电台 / 伙伴音效全都像「坏了」。
# 这里显式补一次，幂等：功放已经不在 0 就不动，绝不覆盖用户音量。
#
# M22-r23：蓝牙整条链路已下架（WiFi / 蓝牙共用 2.4GHz 射频，去掉才跑得动），
# 这个脚本只剩「唤醒功放」一件事。原来它还要按序拉起 btstart → bluetooth →
# bluealsad → 配对 agent → 设备 class，现在这些单元全部被 install.sh mask 掉了。
# ============================================================
set -u
HERE="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
CONF="$HERE/boot.conf"

BOOT_AMP_RESTORE=1
BOOT_VOLUME=43
if [ -f "$CONF" ]; then
    # shellcheck disable=SC1090
    . "$CONF" 2>/dev/null || true
fi

log() { echo "[aku-boot-hw] $*"; }

# ------------------------------------------------------------
# 功放：只处理「停在 0」这一种情况，其余一律不动
# ------------------------------------------------------------
if [ "$BOOT_AMP_RESTORE" = "1" ] && command -v amixer >/dev/null 2>&1; then
    cur=$(amixer get 'Power Amplifier' 2>/dev/null | awk '/Mono:/ {print $2; exit}')
    if [ -z "$cur" ]; then
        log "读不到 'Power Amplifier' 控件，跳过功放恢复"
    elif [ "$cur" = "0" ]; then
        if amixer set 'Power Amplifier' "$BOOT_VOLUME" >/dev/null 2>&1; then
            log "功放原为 0/63（静音），已唤醒到 $BOOT_VOLUME/63"
        else
            log "功放设为 $BOOT_VOLUME/63 失败，保持原样"
        fi
    else
        log "功放已是 $cur/63，不覆盖用户音量"
    fi
else
    log "功放恢复已关闭或没有 amixer"
fi

# ------------------------------------------------------------
# 声卡：确认 ALSA 没被指向蓝牙的 /etc/asound.conf 劫走。
# 老版本切过蓝牙输出会留下这个文件，挪走才回到厂家默认（本机 card0）。
# ------------------------------------------------------------
if [ -f /etc/asound.conf ] && grep -qs 'bluealsa' /etc/asound.conf; then
    mv -f /etc/asound.conf /etc/asound.conf.bak-bt 2>/dev/null \
        && log "发现指向 bluealsa 的 /etc/asound.conf，已挪走（回到本机声卡）"
fi

log "开机硬件保障完成"
exit 0
