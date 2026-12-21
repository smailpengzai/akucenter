#!/bin/bash

# 配置参数
UDC_PATH="/sys/kernel/config/usb_gadget/g1/UDC"
MODULE_PARAMS=(
    "idVendor=0x1d6b"
    "idProduct=0x0104" 
    "iManufacturer=MyCompany"
    "iProduct=UAC2Gadget"
    "p_srate=48000"
    "c_srate=48000"
    "p_chmask=0x3"
    "c_chmask=0x3"
)
DEVICE_ID="UAC1Gadget"

# 权限检查
if [[ $EUID -ne 0 ]]; then
    exec sudo "$0" "$@"
fi

# 解除UDC绑定
udc_unbind() {
    if [[ -f "$UDC_PATH" ]]; then
        local current_udc=$(tr -d '\0' < "$UDC_PATH")
        [[ -n "$current_udc" ]] && {
            echo "[INFO] Unbinding UDC: $current_udc"
            echo "" > "$UDC_PATH"
            sleep 1
        }
    else
        echo "[WARN] UDC file missing: $UDC_PATH"
    fi
}

# 模块管理
module_load() {
	eval "./uacFunc.sh start" &
}

# 设备检测
device_check() {
    local timeout=10 interval=0.5
    for ((i=0; i<=$timeout; i++)); do
        arecord -l | grep -q "$DEVICE_ID" && \
        aplay -l | grep -q "$DEVICE_ID" && return 0
        sleep $interval
    done
    echo "[ERROR] Device $DEVICE_ID not found"
    exit 4
}

# 主流程
udc_unbind
module_load
device_check

set -o pipefail
# 定义需要监控的命令
CMD="arecord -D hw:1,0 -f S16_LE -r 48000 -c 2 | aplay -D hw:0,0 -f S16_LE -r 48000 -c 2"
# 启动守护进程
while true; do
    echo "启动音频流进程..."
    eval "$CMD" &
    pid=$!  # 获取进程组PID
    # 监控进程状态
    wait $pid
    exit_code=$?
    if [[ $exit_code -ne 0 ]]; then
        echo "检测到异常退出 (代码: $exit_code)，清理残留进程..."
        pkill -P $pid 2>/dev/null  # 杀死所有子进程
    fi
    echo "1秒后重启..." >&2
    sleep 1
done

exit 0

