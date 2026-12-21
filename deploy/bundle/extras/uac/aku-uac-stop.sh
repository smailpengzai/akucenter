#!/bin/bash
# 停止 USB 声卡直放后把 USB gadget 交回 ADB(g1)。
# 厂商 audio_stop.sh 只拆 uac_speaker，不会重新绑定 g1/UDC，
# 结果是拔插 USB 后电脑认不到设备；这里补上这一步。
set -u
HERE="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
cd "$HERE" || exit 0
bash ./audio_stop.sh >/dev/null 2>&1 || true

G1=/sys/kernel/config/usb_gadget/g1/UDC
if [ -f "$G1" ]; then
    cur=$(tr -d '\0' < "$G1" 2>/dev/null || true)
    if [ -z "$cur" ]; then
        udc=$(ls /sys/class/udc/ 2>/dev/null | head -1)
        if [ -n "$udc" ]; then
            echo "$udc" > "$G1" 2>/dev/null || true
            echo "[aku-uac] USB gadget 已交回 ADB(g1)"
        fi
    fi
fi
exit 0
