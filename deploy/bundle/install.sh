#!/bin/bash
# ============================================================
# AKU Center M22-r1 · 一键部署（刷机后全新安装 / 覆盖升级）
#
#   ./install.sh                     全新刷机或升级，装完立即启动并开机自启
#   ./install.sh --check            只做前置检查，不改动系统
#   ./install.sh --no-enable-boot   装完启动，但不设开机自启
#   ./install.sh --reset-data       升级时也不保留旧养成数据，用包内初始状态
#   ./install.sh --prefix DIR       改安装目录（默认 /opt/aku/akucenter）
#   ./install.sh --port 80          改控制台端口（默认 80，同时是配网门户）
#   ./install.sh --volume 43        装完把功放设成 43/63（默认不改音量）
#   ./install.sh --force            跳过架构检查（仅用于 x86 上排错）
#
# 设计要点：
#   1. 自包含：字体/图标/音效/配置/时钟动画帧包都在包里，systemd 显式指过去，
#      不依赖原厂 /opt/aku/showtime 下的字体与 animation.gif。
#   2. 升级不丢数据：目录已存在时保留现有 *.json / *.conf / sounds，
#      只更新程序、字体、图标与脚本；--reset-data 才覆盖。
#   3. 可回滚：安装前把旧目录打包成 /opt/aku/akucenter.pre-install-*.tar.gz，
#      启动或健康检查失败会自动回滚；也可随时 ./rollback.sh。
# ============================================================
set -u

SRC="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
PREFIX=/opt/aku/akucenter
# M22-r27：控制台从 8090 挪到 80 —— 既是控制台，也是离线配网时的
# captive portal（手机连上 aku-XXXX 后 80 必须由我们应答）。
# 老设备上占 80 的原厂 akuweb / akuapp 在下面「旧服务下架」一步处理。
PORT=80
# 原厂占 80 的素材服务与主应用：安装时停用 + mask，避免和 80 抢端口、抢 fb0
LEGACY_UNITS="akuweb akuapp"
ENABLE_BOOT=1
RESET_DATA=0
CHECK_ONLY=0
NO_START=0
FORCE=0
SET_VOLUME=""
SVC=/etc/systemd/system/akucenter.service
UNIT_NAME=akucenter.service
# M20-r3：开机动画 / 开机硬件保障 / USB 声卡直放三个独立单元
BOOT_ANIM_SVC=/etc/systemd/system/aku-boot-anim.service
BOOT_HW_SVC=/etc/systemd/system/aku-boot-hw.service
UAC_SVC=/etc/systemd/system/aku-uac.service
# M22-r23：蓝牙整链下架，包里不再装 bluealsad / 不再写蓝牙单元。
# 升级时下面「蓝牙下架」那一步负责停用 / mask 老设备上残留的单元。
BT_UNITS="bluealsad-aplay bluealsad aku-bluetooth-agent aku-bt-class bluetooth btstart"
BACKUP_PARENT=/opt/aku
BACKUP_TAR=""
FRESH=0
NEED_ROLLBACK=0

step() { printf '\n== %s ==\n' "$*"; }
ok()   { printf '  [OK] %s\n' "$*"; }
warn() { printf '  [!]  %s\n' "$*"; }
die()  {
    printf '  [X]  %s\n' "$*" >&2
    if [ "$NEED_ROLLBACK" = "1" ]; then
        printf '\n== 自动回滚 ==\n' >&2
        rollback_internal || printf '  [X] 回滚也失败了，请查看 %s/akucenter.log\n' "$PREFIX" >&2
        printf '  提示：若确认文件已装好、只是某项自检超时（例如单核机上 systemd\n' >&2
        printf '        正忙），可重跑并跳过接口自检：AKU_SKIP_API_CHECK=1 ./install.sh\n' >&2
    fi
    exit 1
}

# 接口自检失败：默认回滚；AKU_SKIP_API_CHECK=1 时降级为告警继续。
# 单核 ARM 上 systemctl 会被安装过程拖慢，接口超时不等于安装失败，
# 服务本身可能已经完全就绪，一刀切回滚反而把好版本退掉。
api_check_fail() {
    if [ "${AKU_SKIP_API_CHECK:-0}" = "1" ]; then
        warn "$*（AKU_SKIP_API_CHECK=1，跳过自检）"
        return 0
    fi
    die "$*"
}

usage() {
    sed -n '2,26p' "$0" | sed 's/^# \{0,1\}//'
    exit 0
}

# amixer 的 'Power Amplifier' 是原始口径 0~63，Mono 行第 2 列就是当前值
amp_volume() {
    amixer get 'Power Amplifier' 2>/dev/null | awk '/Mono:/ {print $2; exit}'
}

while [ $# -gt 0 ]; do
    case "$1" in
        --prefix)          PREFIX="$2"; shift 2 ;;
        --port)            PORT="$2"; shift 2 ;;
        --enable-boot)     ENABLE_BOOT=1; shift ;;
        --no-enable-boot)  ENABLE_BOOT=0; shift ;;
        --reset-data)      RESET_DATA=1; shift ;;
        --check)           CHECK_ONLY=1; shift ;;
        --no-start)        NO_START=1; shift ;;
        --volume)          SET_VOLUME="$2"; shift 2 ;;
        --force)           FORCE=1; shift ;;
        -h|--help)         usage ;;
        *)                 die "未知参数：$1（用 --help 看用法）" ;;
    esac
done

# 安装前状态记录：既给回滚用，也给 uninstall.sh 恢复原厂服务用
STATE="$PREFIX/.pre-state"

save_state() {
    {
        echo "TS=$(date '+%F %T')"
        echo "VERSION=$(cat "$SRC/VERSION" 2>/dev/null || echo unknown)"
        echo "PREFIX=$PREFIX"
        echo "PORT=$PORT"
        echo "BOOT_BEFORE=$1"
        echo "BACKUP_TAR=$BACKUP_TAR"
        echo "FRESH=$FRESH"
        for u in sysboot sys_boot showtime fm akumanager; do
            v=$(systemctl is-enabled "$u" 2>/dev/null || true)
            echo "CONFLICT_${u}=${v:-not-found}"
        done
    } > "$STATE"
}

# 失败时把旧目录原样解回去；全新安装无备份就只停服务，不动数据
rollback_internal() {
    # 先读状态再解包：备份里可能含上一轮的 .pre-state，解包会覆盖它
    boot=$(grep '^BOOT_BEFORE=' "$STATE" 2>/dev/null | cut -d= -f2 || true)
    systemctl stop "$UNIT_NAME" 2>/dev/null || true
    # M20-r3 新增的三个单元也一并退出，避免回滚后开机动画还在抢 fb0
    for u in aku-boot-anim.service aku-boot-hw.service aku-uac.service; do
        systemctl stop "$u" 2>/dev/null || true
        systemctl disable "$u" 2>/dev/null || true
    done
    if [ -n "$BACKUP_TAR" ] && [ -f "$BACKUP_TAR" ]; then
        echo "  解回备份：$BACKUP_TAR"
        tar -xzf "$BACKUP_TAR" -C "$PREFIX" || return 1
        if [ -f "$PREFIX/.unit.pre" ]; then
            install -m 644 "$PREFIX/.unit.pre" "$SVC"
        fi
        systemctl daemon-reload
        case "$boot" in
            enabled) systemctl enable "$UNIT_NAME" 2>/dev/null || true ;;
            *)       systemctl disable "$UNIT_NAME" 2>/dev/null || true ;;
        esac
        systemctl start "$UNIT_NAME" 2>/dev/null || true
        echo "  已回滚到安装前状态"
    else
        systemctl disable "$UNIT_NAME" 2>/dev/null || true
        echo "  全新安装无旧版本，已停止并取消自启；$PREFIX 保留供排查"
    fi
    return 0
}

# ------------------------------------------------------------
step "部署信息"
echo "  版本      : $(cat "$SRC/VERSION" 2>/dev/null || echo unknown)"
echo "  包目录    : $SRC"
echo "  安装目录  : $PREFIX"
echo "  控制台端口: $PORT"
echo "  开机自启  : $([ "$ENABLE_BOOT" = 1 ] && echo 是 || echo 否)"
echo "  模式      : $([ "$CHECK_ONLY" = 1 ] && echo 仅检查 || echo 安装)"

# ------------------------------------------------------------
step "前置检查"
[ "$(id -u)" = "0" ] || die "需要 root 权限（当前 uid=$(id -u)）"
ok "root 权限"

ARCH=$(uname -m)
if [ "$ARCH" != "armv7l" ]; then
    [ "$FORCE" = "1" ] || die "架构是 $ARCH，不是 armv7l；这份二进制只能跑在 sun5i-R8 / ARM32 上（确需强装加 --force）"
    warn "架构 $ARCH，--force 已跳过检查"
else
    ok "架构 armv7l"
fi

[ -e /dev/fb0 ] || die "找不到 /dev/fb0（帧缓冲），刷机后请确认屏幕驱动已就绪"
ok "帧缓冲 /dev/fb0 存在"

for cmd in systemctl curl tar sha256sum awk sed install; do
    command -v "$cmd" >/dev/null 2>&1 || die "缺少系统命令 $cmd"
done
ok "systemctl / curl / tar / sha256sum 等工具齐全"

AVAIL=$(df -k "$BACKUP_PARENT" 2>/dev/null | awk 'NR==2{print $4}')
[ "${AVAIL:-0}" -ge 40000 ] || die "$BACKUP_PARENT 可用空间不足 40MB（实际 ${AVAIL:-0}KB）"
ok "$BACKUP_PARENT 可用 $((AVAIL/1024)) MB"

# 包完整性：SHA256SUMS 覆盖二进制、字体、图标、音效、配置
[ -f "$SRC/SHA256SUMS" ] || die "包里缺 SHA256SUMS"
( cd "$SRC" && sha256sum -c SHA256SUMS >/tmp/akucenter-sha.log 2>&1 ) \
    || { cat /tmp/akucenter-sha.log; die "包内文件校验失败，可能传输损坏，请重新解压"; }
ok "包内 $(wc -l < "$SRC/SHA256SUMS") 个文件 SHA256 校验通过"

for f in bin/akucenter bin/akuplayer bin/akuzhi bin/akuzhi-audio fonts/HarmonyOS_Sans_SC_Regular.ttf fonts/wwDigital.ttf \
         icons/7.png sounds/.pack assets/animation.anim config/pet.json \
         config/arbiter.json config/tqstation1.yaml akucenter.service VERSION \
         uninstall.sh rollback.sh; do
    [ -f "$SRC/$f" ] || die "包里缺 $f"
done
ok "关键文件齐全"

# 外部依赖：这些属于原厂固件，缺失不阻断安装，但要明确告知
[ -d /opt/aku/web/emotions ] \
    && ok "原厂表情兜底目录存在" \
    || warn "缺 /opt/aku/web/emotions：经典 BMP 表情不可用，60 套自绘表情不受影响"
[ -f /opt/aku/xiaozhi/xiaozhi.sh ] \
    && ok "小智启动脚本存在" \
    || warn "缺 /opt/aku/xiaozhi/xiaozhi.sh：电源键第三站「小智」将起不来"
[ -r /proc/bus/input/devices ] \
    && ok "输入设备表可读" \
    || warn "读不到 /proc/bus/input/devices：沿用包内默认 /dev/input/event0,event1"
# 蓝牙：M22-r23 起整链下架，声音只走本机 card0，不再检查 bluealsad / BlueZ。

# 刷机后功放常常是 0（静音），会导致音效/小智/收音机全哑。
# 默认只提示不擅自改音量；想一步到位用 --volume N。
VOL_DEFAULT=43
if [ -f "$SRC/config/volume.conf" ]; then
    v=$(tr -d ' \r\n' < "$SRC/config/volume.conf" 2>/dev/null || true)
    [ -n "$v" ] && VOL_DEFAULT="$v"
fi
if command -v amixer >/dev/null 2>&1; then
    CUR_VOL=$(amp_volume)
    if [ -z "$CUR_VOL" ]; then
        warn "读不到 'Power Amplifier' 混音控制，跳过音量检查"
    elif [ "$CUR_VOL" = "0" ]; then
        warn "功放当前 0/63（无声）。刷机后若没声音，重跑：./install.sh --volume $VOL_DEFAULT"
    else
        ok "功放 $CUR_VOL/63"
    fi
else
    warn "系统没有 amixer，跳过音量检查"
fi

if [ "$CHECK_ONLY" = "1" ]; then
    step "检查完成（--check，未改动系统）"
    exit 0
fi

# ------------------------------------------------------------
step "记录安装前状态与备份"
mkdir -p "$PREFIX" || die "无法创建 $PREFIX"
FRESH=1
[ -f "$PREFIX/akucenter" ] && FRESH=0
BOOT_BEFORE=$(systemctl is-enabled "$UNIT_NAME" 2>/dev/null || echo "not-found")
echo "  安装前 akucenter: $BOOT_BEFORE"
echo "  模式: $([ "$FRESH" = 1 ] && echo 全新安装 || echo 覆盖升级)"

if [ -f "$SVC" ]; then
    cp -f "$SVC" "$PREFIX/.unit.pre" || warn "旧 unit 备份失败"
    ok "旧 systemd unit 已存为 $PREFIX/.unit.pre"
fi

if [ "$FRESH" = "0" ]; then
    TS=$(date '+%Y%m%d-%H%M%S')
    BACKUP_TAR="$BACKUP_PARENT/akucenter.pre-install-$TS.tar.gz"
    # --warning=no-file-changed：服务运行时频谱文件/JSON 可能正被写入，tar 会因
    # 「file changed as we read it」返回 1，但备份其实完整。这类瞬时竞态不应中断安装。
    if ! tar -czf "$BACKUP_TAR" -C "$PREFIX" \
        --exclude='akucenter.*.bak' --exclude='*.bak' --exclude='akucenter.log' \
        --exclude='./fonts' --exclude='./icons' --exclude='./sounds' \
        --exclude='./assets' --exclude='./extras' \
        --warning=no-file-changed . 2>/dev/null; then
        # tar 对"读的时候文件还在变"会返回 1（--warning=no-file-changed 只压警告不改退出码），
        # 只要归档真的生成了就不是真失败：服务运行时 cache/ 频谱/JSON 一直在写，属正常竞态。
        if [ -s "$BACKUP_TAR" ]; then
            warn "备份返回非 0（服务运行中文件在变），归档已生成，继续"
        else
            die "备份现有安装失败"
        fi
    fi
    ok "旧安装已备份：$BACKUP_TAR ($(du -h "$BACKUP_TAR" | cut -f1))"
    # 只保留最近 3 份，避免刷机前反复升级撑爆分区
    ls -1t "$BACKUP_PARENT"/akucenter.pre-install-*.tar.gz 2>/dev/null | tail -n +4 \
        | while read -r old; do rm -f "$old"; done
else
    ok "全新安装，无需备份"
fi
save_state "$BOOT_BEFORE"

# ------------------------------------------------------------
step "让出帧缓冲与端口"
systemctl stop "$UNIT_NAME" 2>/dev/null && ok "旧 akucenter 已停" || ok "akucenter 本来没在跑"
for u in sysboot sys_boot showtime fm akumanager; do
    en=$(systemctl is-enabled "$u" 2>/dev/null || true)
    [ "$en" = "not-found" ] && continue
    [ -z "$en" ] && continue
    systemctl stop "$u" 2>/dev/null || true
    systemctl disable "$u" 2>/dev/null || true
    printf '  %-12s %s -> 已停 / 已取消自启\n' "$u" "$en"
done
# 原厂开机动画可能残留绘制进程，按 PID 精确清理（不用 pkill -f，会误伤自己）
for p in $(ps -eo pid=,args= | awk '/play_bmp_sequen|show_text|show_image/ && !/awk/ {print $1}'); do
    kill "$p" 2>/dev/null && echo "  已结束残留绘制进程 pid=$p" || true
done
sleep 1

# ------------------------------------------------------------
# ------------------------------------------------------------
step "旧服务下架（M22-r27）"

# akuweb：原厂 9.5 MB 静态素材导航服务，占 0.0.0.0:80。
# akuapp：原厂 AKUBox 主程序，和我们抢 fb0，且会自己拉蓝牙/音频链路。
# 两者都不是本项目的依赖 -> 停进程、摘单元、mask 三件套。
for u in $LEGACY_UNITS; do
    systemctl stop "$u.service" 2>/dev/null || true
done
if command -v pkill >/dev/null 2>&1; then
    pkill -TERM -x aku-web 2>/dev/null || true
    pkill -TERM -x AKUBox 2>/dev/null || true
    sleep 1
fi
LEGACY_DONE=""
for u in $LEGACY_UNITS; do
    systemctl disable "$u.service" 2>/dev/null || true
    # 厂家单元在 /lib/systemd/system 下（/usr/lib 是同一个），挪成 .bak-off 再 mask，
    # 否则 /lib 那份还会被 systemd 当模板解析。
    for d in /etc/systemd/system /lib/systemd/system /usr/lib/systemd/system; do
        f="$d/$u.service"
        if [ -f "$f" ] && [ ! -L "$f" ]; then
            mv -f "$f" "$f.bak-off" 2>/dev/null || true
        fi
    done
    systemctl daemon-reload 2>/dev/null || true
    systemctl mask "$u.service" >/dev/null 2>&1 || true
    [ -L "/etc/systemd/system/$u.service" ] && LEGACY_DONE="$LEGACY_DONE $u"
done
if [ -n "$LEGACY_DONE" ]; then
    ok "已停用并 mask：$LEGACY_DONE（80 端口让给 akucenter）"
else
    ok "本机没有 akuweb / akuapp（已经是干净状态）"
fi
# 让出的 80 立刻确认没被别人占着；占着就在启动阶段报出来，别等到自检超时
if command -v ss >/dev/null 2>&1 && ss -ltn 2>/dev/null | grep -q ':80 '; then
    warn "80 端口仍被占用：$(ss -ltnp 2>/dev/null | grep ':80 ' | head -1)"
fi

# ------------------------------------------------------------
step "配网热点依赖（M22-r27）"

# 离线时设备要能自己开一个 aku-XXXX 热点让手机来配网：
#   hostapd  -> 发 beacon（虚拟接口 akuap0，不动 wlan0）
#   dnsmasq  -> 给手机发 DHCP，并把所有域名解析到 10.42.0.1
# 只装 dnsmasq-base：完整 dnsmasq 包会自己起一个占 67/53 的服务，和本机
# systemd-resolved、以及我们按接口绑定的实例都会打架。
HS_OK=0
if command -v hostapd >/dev/null 2>&1 && command -v dnsmasq >/dev/null 2>&1; then
    ok "hostapd / dnsmasq 已就位"
    HS_OK=1
elif command -v apt-get >/dev/null 2>&1; then
    # policy-rc.d 挡住安装脚本里的 start：hostapd 装完会自动去绑 wlan0，
    # 那一刻设备正靠 wlan0 连着网，会被它搅断。
    printf '#!/bin/sh\nexit 101\n' > /usr/sbin/policy-rc.d
    chmod +x /usr/sbin/policy-rc.d
    DEBIAN_FRONTEND=noninteractive apt-get install -y -qq --no-install-recommends \
        hostapd dnsmasq-base >/tmp/aku-apt-hotspot.log 2>&1
    rc=$?
    rm -f /usr/sbin/policy-rc.d
    if [ "$rc" = "0" ] && command -v hostapd >/dev/null 2>&1 && command -v dnsmasq >/dev/null 2>&1; then
        ok "已安装 hostapd + dnsmasq-base"
        HS_OK=1
    else
        warn "装 hostapd/dnsmasq 失败（见 /tmp/aku-apt-hotspot.log）：主机仍可正常使用，只是没网时不会开热点"
    fi
else
    warn "本机没有 apt-get，也没有 hostapd/dnsmasq：离线配网热点不可用"
fi

# 包里的 hostapd.service 默认绑 wlan0，一律 mask 掉；我们只用自己那份配置
systemctl disable hostapd.service 2>/dev/null || true
systemctl mask hostapd.service >/dev/null 2>&1 || true

# NM 不要接管我们临时建的 AP 接口：否则它会给 akuap0 跑一遍 DHCP，
# 把我们静态配的 10.42.0.1 冲掉。
mkdir -p /etc/NetworkManager/conf.d
cat > /etc/NetworkManager/conf.d/99-aku-hotspot.conf <<'EOF'
# AKU Center M22-r27：配网热点的虚拟接口由 akucenter 自己管
[keyfile]
unmanaged-devices=interface-name:akuap0
EOF
if command -v nmcli >/dev/null 2>&1; then
    nmcli general reload >/dev/null 2>&1 || systemctl reload NetworkManager 2>/dev/null || true
    ok "NetworkManager 已豁免 akuap0"
fi

step "安装文件"
install -m 755 "$SRC/bin/akucenter" "$PREFIX/akucenter" || die "复制二进制失败"
ok "akucenter $(md5sum "$PREFIX/akucenter" | awk '{print $1}') ($(stat -c %s "$PREFIX/akucenter") 字节)"
# M20-r3：开机动画播放器（独立 ELF，刷机后不依赖原厂 play_bmp_sequence）
mkdir -p "$PREFIX/bin"
if [ -f "$SRC/bin/akuboot" ]; then
    install -m 755 "$SRC/bin/akuboot" "$PREFIX/bin/akuboot" || die "复制 akuboot 失败"
    ok "akuboot $(md5sum "$PREFIX/bin/akuboot" | awk '{print $1}') ($(stat -c %s "$PREFIX/bin/akuboot") 字节)"
else
    warn "包里没有 bin/akuboot，开机动画单元会自动跳过"
fi
# M21-r9：音乐播放辅助程序（EQ + 实时频谱律动）。此前漏了复制，导致刷包后
# 播放降级到 gst-play、律动消失；这里是关键文件，缺失直接报错不允许静默降级。
if [ -f "$SRC/bin/akuplayer" ]; then
    install -m 755 "$SRC/bin/akuplayer" "$PREFIX/bin/akuplayer" || die "复制 akuplayer 失败"
    ok "akuplayer $(md5sum "$PREFIX/bin/akuplayer" | awk '{print $1}') ($(stat -c %s "$PREFIX/bin/akuplayer") 字节)"
else
    die "包里缺 bin/akuplayer：EQ 与律动不可用，请重新打包"
fi

# M23：小智语音助手（Go 重写的 akuzhi + C 音频桥）
if [ -f "$SRC/bin/akuzhi" ]; then
    install -m 755 "$SRC/bin/akuzhi" "$PREFIX/bin/akuzhi" || die "复制 akuzhi 失败"
    ok "akuzhi $(md5sum "$PREFIX/bin/akuzhi" | awk '{print $1}') ($(stat -c %s "$PREFIX/bin/akuzhi") 字节)"
fi
if [ -f "$SRC/bin/akuzhi-audio" ]; then
    install -m 755 "$SRC/bin/akuzhi-audio" "$PREFIX/bin/akuzhi-audio" || die "复制 akuzhi-audio 失败"
    ok "akuzhi-audio $(md5sum "$PREFIX/bin/akuzhi-audio" | awk '{print $1}') ($(stat -c %s "$PREFIX/bin/akuzhi-audio") 字节)"
fi

mkdir -p "$PREFIX/fonts" "$PREFIX/icons" "$PREFIX/sounds" "$PREFIX/assets" "$PREFIX/extras"
if [ "$SRC" != "$PREFIX" ]; then
    for f in "$SRC"/fonts/*; do install -m 644 "$f" "$PREFIX/fonts/"; done
    for f in "$SRC"/icons/*.png; do install -m 644 "$f" "$PREFIX/icons/"; done
    for f in "$SRC"/sounds/* "$SRC"/sounds/.pack; do
        [ -f "$f" ] && install -m 644 "$f" "$PREFIX/sounds/"
    done
    # M17：48x48 / 52 帧的太空人动画帧包（原厂 GIF 已离线压缩，设备端不解 GIF）
    for f in "$SRC"/assets/*; do
        [ -f "$f" ] && install -m 644 "$f" "$PREFIX/assets/"
    done
else
    ok "就地安装：字体/图标/音效/动画已在目标目录，无需复制"
fi
ok "字体 $(ls -1 "$PREFIX/fonts" | wc -l) / 图标 $(ls -1 "$PREFIX/icons" | wc -l) / 音效 $(ls -1 "$PREFIX/sounds" | wc -l) / 动画 $(ls -1 "$PREFIX/assets" | wc -l) 个文件"

# M22-r21：前端热替换目录。整包升级以二进制内嵌版本为准，把上次手工放进去的
# 磁盘副本挪走（保留一份 .bak），否则旧页面会一直盖住新版本，升级看着像没生效。
if [ -d "$PREFIX/www" ]; then
    wwwbak="$PREFIX/www.bak-$(date +%Y%m%d-%H%M%S)"
    mv "$PREFIX/www" "$wwwbak" 2>/dev/null && ok "磁盘前端已挪到 $(basename "$wwwbak")，本次使用新装的内嵌版本"
    ls -1dt "$PREFIX"/www.bak-* 2>/dev/null | tail -n +2 | xargs -r rm -rf 2>/dev/null || true
fi

# 配置：全新安装 = 用包内初始状态；升级 = 只补缺失，绝不覆盖养成数据
for f in "$SRC"/config/*; do
    b=$(basename "$f")
    # 服务清单与开机行为是程序配置、不是养成数据，升级时必须跟着包更新。
    # M22-r23：包里的 services.json 已去掉 bt-chain，这一步会把老设备上的
    # 蓝牙那一行一起冲掉，控制台不会留一个永远 unknown 的开关。
    case "$b" in
        services.json|boot.conf)
            install -m 644 "$f" "$PREFIX/$b"
            echo "  已更新 $b（程序配置，非用户数据）"
            continue
            ;;
    esac
    if [ "$FRESH" = "1" ] || [ "$RESET_DATA" = "1" ] || [ ! -f "$PREFIX/$b" ]; then
        install -m 644 "$f" "$PREFIX/$b"
    else
        echo "  保留现有 $b"
    fi
done
if [ "$FRESH" = "1" ]; then
    ok "配置已写入包内初始状态（小酷 Lv4 / miku 造型 / neon 主题）"
elif [ "$RESET_DATA" = "1" ]; then
    ok "配置已按 --reset-data 重置"
else
    ok "现有养成数据与配置保持不变"
fi

# 物理按键设备号：刷机后 event 编号可能变，按设备名重新探测
detect_inputs() {
    awk '
        /^N: Name=/ {
            if ($0 ~ /axp20x-pek/) want="power"
            else if ($0 ~ /lradc/) want="volume"
            else want=""
        }
        /^H: Handlers=/ && want != "" {
            for (i=1; i<=NF; i++)
                if ($i ~ /^event[0-9]+$/) { print want, $i; want=""; break }
        }
    ' /proc/bus/input/devices 2>/dev/null
}
POWER_DEV=""; VOL_DEV=""
while read -r kind dev; do
    case "$kind" in
        power)  POWER_DEV="/dev/input/$dev" ;;
        volume) VOL_DEV="/dev/input/$dev" ;;
    esac
done < <(detect_inputs)
if [ -n "$POWER_DEV" ] && [ -n "$VOL_DEV" ]; then
    if [ "$FRESH" = "1" ] || [ "$RESET_DATA" = "1" ] || \
       ! grep -q "$POWER_DEV" "$PREFIX/keys.json" 2>/dev/null; then
        cat > "$PREFIX/keys.json" <<EOF
{
  "enabled": true,
  "grab_on_pet": true,
  "power_device": "$POWER_DEV",
  "volume_device": "$VOL_DEV"
}
EOF
        ok "按键映射自动探测：电源=$POWER_DEV 音量=$VOL_DEV"
    else
        ok "按键映射沿用现有配置"
    fi
else
    warn "未探测到 axp20x-pek / lradc，沿用包内默认 event0 / event1"
fi

# 脚本与文档一并放进安装目录，日后可直接在这里回滚/卸载。
# 若用户把包直接解压进 $PREFIX 就地运行，源和目标同名，install 会失败，跳过即可。
if [ "$SRC" = "$PREFIX" ]; then
    chmod 755 "$PREFIX"/install.sh "$PREFIX"/uninstall.sh "$PREFIX"/rollback.sh 2>/dev/null || true
    ok "就地安装：脚本已在目标目录"
else
    for f in install.sh uninstall.sh rollback.sh akucenter.service \
             aku-boot-anim.service aku-boot-hw.service aku-uac.service \
             VERSION SHA256SUMS README-DEPLOY.md README.md; do
        [ -f "$SRC/$f" ] || continue
        mode=644; case "$f" in *.sh) mode=755 ;; esac
        install -m "$mode" "$SRC/$f" "$PREFIX/$f"
    done
    ok "回滚 / 卸载脚本与文档已就位"
fi
if [ "$SRC" != "$PREFIX" ] && [ -d "$SRC/extras" ]; then
    cp -rf "$SRC/extras/." "$PREFIX/extras/" 2>/dev/null || true
fi
chmod +x "$PREFIX"/extras/*.sh "$PREFIX"/extras/uac/*.sh 2>/dev/null || true

# systemd unit：把模板里的占位符替换成实际路径
sed -e "s|__PREFIX__|$PREFIX|g" -e "s|__PORT__|$PORT|g" \
    "$SRC/akucenter.service" > "$SVC" || die "生成 systemd unit 失败"
chmod 644 "$SVC"
ok "systemd unit 已写入 $SVC"

# M20-r3：三个开机 / 硬件单元。动画单元必须排在 akucenter 之前，
# 硬件保障单元独立跑，USB 直放单元只装不 enable（按需启动）。
for pair in "aku-boot-anim.service:$BOOT_ANIM_SVC" \
            "aku-boot-hw.service:$BOOT_HW_SVC" \
            "aku-uac.service:$UAC_SVC"; do
    tpl="${pair%%:*}"; dst="${pair##*:}"
    if [ -f "$SRC/$tpl" ]; then
        sed -e "s|__PREFIX__|$PREFIX|g" "$SRC/$tpl" > "$dst" || die "生成 $tpl 失败"
        chmod 644 "$dst"
        ok "开机单元已写入 $dst"
    else
        warn "包里缺 $tpl，跳过"
    fi
done

# ------------------------------------------------------------
# M22-r23：蓝牙整链下架
#
# 这颗 BCM43438 是 WiFi / 蓝牙共用 2.4GHz 射频的方案。蓝牙链路一旦常驻
# （bluetoothd + bluealsad + btstart 固件加载 + 配对 agent），射频时隙被分走，
# 实测 wlan0 上行只剩 5.5 Mbit/s、镜像和网页都跟着卡。
# 现在设备只做一件事：本机喇叭播放。这里把老设备上残留的整条链停掉、mask 掉，
# 顺手把内核模块拉黑 —— 要恢复就把 /etc/modprobe.d/aku-no-bluetooth.conf 删掉
# 并 systemctl unmask 那几个单元。
step "蓝牙下架（M22-r23）"

# 1) 先停进程再删单元：直接删单元文件的话，正在跑的 bluetoothd / bluealsad
#    会一直占用射频和内核模块，直到重启为止。
for u in $BT_UNITS; do
    systemctl stop "$u.service" 2>/dev/null || true
done
# 兜底：单元被删过、服务却还活着的残留进程
if command -v pkill >/dev/null 2>&1; then
    pkill -TERM -x bluealsad 2>/dev/null || true
    pkill -TERM -x bluetoothd 2>/dev/null || true
    sleep 1
fi

# 2) 删掉我们自己写过 / 随包安装的单元与 drop-in。bluetooth.service 是厂家
#    unit（在 /usr/lib 下），不能删，靠第 3 步的 mask 拦。
rm -f /etc/systemd/system/aku-bluetooth-agent.service \
      /etc/systemd/system/aku-bt-class.service \
      /etc/systemd/system/bluealsad.service 2>/dev/null || true
# bluealsad 的 drop-in 目录整个删掉（里面全是给 A2DP 写的参数），
# 老版本留下的 .bak-sink 也一起清掉，免得以后有人手滑 mv 回来。
rm -rf /etc/systemd/system/bluealsad.service.d 2>/dev/null || true
rm -f /etc/systemd/system/bluealsad.service.bak-sink 2>/dev/null || true
# bluealsad-aplay / btstart 的单元文件是放在 /etc/systemd/system 下的普通文件，
# 文件在的时候 systemctl mask 会因为「File exists」直接失败 —— 先挪成 .bak-off。
for u in $BT_UNITS; do
    f="/etc/systemd/system/$u.service"
    if [ -f "$f" ] && [ ! -L "$f" ]; then
        mv -f "$f" "$f.bak-off" 2>/dev/null || rm -f "$f"
    fi
done
systemctl daemon-reload 2>/dev/null || true

# 3) disable + mask：mask 之后即使被别的东西 Wants 也起不来。
#    对已经删掉单元文件的项 mask 会建一个指向 /dev/null 的悬空链接，同样有效。
BT_DONE=""
for u in $BT_UNITS; do
    systemctl disable "$u.service" 2>/dev/null || true
    systemctl mask "$u.service" >/dev/null 2>&1 || true
    [ -L "/etc/systemd/system/$u.service" ] && BT_DONE="$BT_DONE $u"
done
if [ -n "$BT_DONE" ]; then
    ok "已停用并 mask：$BT_DONE"
else
    ok "本机没有可停的蓝牙单元（已经是干净状态）"
fi

# 4) 内核模块拉黑 + 当场卸载。卸载失败不阻断安装（重启后黑名单生效）。
cat > /etc/modprobe.d/aku-no-bluetooth.conf <<'EOF'
# M22-r23：蓝牙整链下架（WiFi / 蓝牙共用 2.4GHz 射频，去掉才跑得动）。
# 需要恢复蓝牙：删掉本文件，systemctl unmask bluetooth bluealsad btstart，
# 重启后 bluez 即可正常工作。
blacklist bluetooth
blacklist btbcm
blacklist hci_uart
blacklist bnep
EOF
if command -v modprobe >/dev/null 2>&1; then
    if lsmod 2>/dev/null | grep -q '^bluetooth'; then
        modprobe -r bnep hci_uart btbcm bluetooth 2>/dev/null \
            && ok "蓝牙内核模块已卸载（hci0 消失，射频让给 WiFi）" \
            || warn "蓝牙模块仍被占用，重启后按黑名单生效（hci0 会消失）"
    else
        ok "蓝牙内核模块本来就没加载（hci0 不存在）"
    fi
fi
if [ -d /sys/class/bluetooth ]; then
    rfkill block bluetooth 2>/dev/null || true
fi

# 5) 声卡配置与输出记忆：上一版切到蓝牙时写过 /etc/asound.conf 把 default
#    指到 bluealsa，留着会「没声音」——必须删掉才回到本机 card0。
if [ -f /etc/asound.conf ] && grep -qs '由 akucenter 生成' /etc/asound.conf; then
    mv -f /etc/asound.conf /etc/asound.conf.bak-bt \
        && ok "已移除蓝牙声卡重定向 /etc/asound.conf（声音回到本机 card0）"
fi
rm -f "$PREFIX/bt_output.json" 2>/dev/null && ok "已删除蓝牙输出记忆 bt_output.json"
rm -rf "$PREFIX/extras/bt-tune" 2>/dev/null || true

step "启动服务"
systemctl daemon-reload || die "daemon-reload 失败"
if [ "$ENABLE_BOOT" = "1" ]; then
    systemctl enable "$UNIT_NAME" 2>/dev/null || die "设置开机自启失败"
    ok "开机自启已开启"
    # 开机动画 / 硬件保障只在「开机」这件事上生效，安装当场不启动，
    # 否则动画会把刚起来的时钟页盖掉；下一次 reboot 才会按 Before/After 顺序播。
    for u in aku-boot-anim.service aku-boot-hw.service; do
        if [ -f "/etc/systemd/system/$u" ]; then
            systemctl enable "$u" 2>/dev/null && ok "$u 已设为开机启动" || warn "$u 设置自启失败"
        fi
    done
    systemctl disable aku-uac.service 2>/dev/null || true
    ok "aku-uac 按需启动（默认不自启，避免开机就跟蓝牙抢喇叭）"
else
    systemctl disable "$UNIT_NAME" 2>/dev/null || true
    for u in aku-boot-anim.service aku-boot-hw.service; do
        systemctl disable "$u" 2>/dev/null || true
    done
    ok "按 --no-enable-boot 取消开机自启"
fi
: > "$PREFIX/akucenter.log"
NEED_ROLLBACK=1
if [ "$NO_START" = "1" ]; then
    ok "按 --no-start 跳过启动"
else
    systemctl start "$UNIT_NAME" || { tail -30 "$PREFIX/akucenter.log"; die "systemctl start 失败"; }
    ACT=$(systemctl is-active "$UNIT_NAME" 2>/dev/null || true)
    [ "$ACT" = "active" ] || { tail -30 "$PREFIX/akucenter.log"; die "服务未进入 active（$ACT）"; }
    ok "systemd: $ACT"
fi

# ------------------------------------------------------------
step "接口自检"
H=""
for i in $(seq 1 15); do
    H=$(curl -s --max-time 3 "http://127.0.0.1:$PORT/api/health" 2>/dev/null || true)
    [ -n "$H" ] && break
    sleep 1
done
[ -n "$H" ] || { tail -30 "$PREFIX/akucenter.log"; die "/api/health 15 秒内无响应"; }
ok "/api/health: $(echo "$H" | head -c 90)"

# M22-r27：80 必须是我们在听（配网门户依赖它），原厂两个服务必须已摘掉
if command -v ss >/dev/null 2>&1; then
    if ss -ltn 2>/dev/null | grep -q ":$PORT "; then
        ok ":$PORT 已监听（控制台 + 配网门户）"
    else
        warn ":$PORT 没有监听（若改了 --port 可忽略）"
    fi
fi
if command -v hostapd >/dev/null 2>&1 && command -v dnsmasq >/dev/null 2>&1; then
    ok "配网热点依赖齐全（hostapd / dnsmasq）"
else
    warn "缺 hostapd 或 dnsmasq：离线时不会自动开 aku-XXXX 热点"
fi
if grep -qs 'akuap0' /etc/NetworkManager/conf.d/99-aku-hotspot.conf; then
    ok "NM 已豁免 akuap0"
else
    warn "NM 未豁免 akuap0（热点可能被 NM 抢管）"
fi
for u in $LEGACY_UNITS; do
    st=$(systemctl is-enabled "$u.service" 2>/dev/null || true)
    case "$st" in
        masked|not-found|"") ok "$u: ${st:-已移除}" ;;
        *) warn "$u 仍是 $st（下架步骤可能失败）" ;;
    esac
done

PNG=$(curl -s --max-time 6 -o /tmp/akucenter-install-screen.png \
      -w '%{size_download}' "http://127.0.0.1:$PORT/api/screen.png" 2>/dev/null || echo 0)
[ "${PNG:-0}" -gt 500 ] || die "屏幕镜像异常（${PNG} 字节）"
ok "屏幕镜像可读：${PNG} 字节"

RAW=$(curl -s --max-time 6 -o /tmp/akucenter-install-raw.png \
      -w '%{size_download}' "http://127.0.0.1:$PORT/api/screen-raw.png" 2>/dev/null || echo 0)
[ "${RAW:-0}" -gt 500 ] || die "真实显存读取异常（${RAW} 字节）"
ok "真实显存可读：${RAW} 字节"

for ep in /api/state /api/pet/state /api/keys/state /api/xiaozhi/state /api/anim /api/services; do
    body=""
    # r23：单核机上 systemd 刚被批量停服务打满时，/api/services 起进程会慢，
    # 之前 5 秒一刀切导致「接口无响应 → 自动回滚」的误判。这里重试 3 次。
    for try in 1 2 3; do
        body=$(curl -s --max-time 10 "http://127.0.0.1:$PORT$ep" 2>/dev/null || true)
        [ -n "$body" ] && break
        [ "$try" -lt 3 ] && sleep 1
    done
    if [ -z "$body" ]; then
        api_check_fail "$ep 无响应（已重试 3 次 × 10 秒）"
        continue
    fi
    printf '  [OK] %-22s %s\n' "$ep" "$(head -c 70 <<< "$body")"
done

ST=$(curl -s --max-time 5 "http://127.0.0.1:$PORT/api/state" 2>/dev/null || true)
grep -q '"page"' <<< "$ST" || die "/api/state 内容异常"
ok "状态字段正常：$(grep -o '"page"[^,]*' <<< "$ST" | head -1)"

# M18：CPU / 内存在 /api/state 的 sys.load 里，确认时钟页拿得到数据。
if grep -q '"cpu_percent"' <<< "$ST"; then
    ok "CPU / 内存采样已接入时钟页"
else
    warn "CPU / 内存采样未就绪：/proc 不可读（本机预览属正常）"
fi

# M19 / M21：控制台声明表已精简。注意 M21 起 "music" 是新版自研在线音乐
# 的合法仲裁声明（占用喇叭），不再是原厂那个已移除的网易云服务。
ARB=$(curl -s --max-time 5 "http://127.0.0.1:$PORT/api/arbiter/state" 2>/dev/null || true)
if [ -n "$ARB" ] && grep -q '"claims"' <<< "$ARB"; then
    if grep -qE '"name":"(fm|showtime|sysboot)"' <<< "$ARB"; then
        warn "资源占用页仍含已移除的老服务声明（确认装的是 M21-r7 ELF）"
    else
        ok "资源占用页声明表已精简（不含 sys_boot / Showtime / 老 FM）"
    fi
    if grep -q '"name":"music"' <<< "$ARB"; then
        ok "在线音乐（music）已接入资源仲裁，喇叭与电台互斥"
    else
        warn "未检测到在线音乐仲裁声明（确认装的是 M21-r7 ELF）"
    fi
    if grep -q '"unit"' <<< "$ARB"; then
        ok "服务启停互斥接口已就绪"
    else
        warn "服务启停互斥字段未就绪（确认装的是 M21-r7 ELF）"
    fi
else
    warn "仲裁器未启用（-no-arbiter），跳过声明表自检"
fi

# M21：自研在线音乐（搜索 / 自定义音源 / 兜底取链 / 设备播放 / 屏幕歌词）。
MST=$(curl -s --max-time 5 "http://127.0.0.1:$PORT/api/music/status" 2>/dev/null || true)
if grep -q '"playing"' <<< "$MST"; then
    ok "在线音乐播放器已就绪（搜索 / 音源 / 取链 / 设备播放）"
else
    warn "在线音乐播放器未响应（确认装的是 M21-r7 ELF）"
fi
MPL=$(curl -s --max-time 5 "http://127.0.0.1:$PORT/api/music/platforms" 2>/dev/null || true)
if grep -q '"wy"' <<< "$MPL"; then
    ok "音乐搜索平台清单已就绪"
else
    warn "音乐搜索平台清单未就绪"
fi
if curl -s --max-time 5 "http://127.0.0.1:$PORT/assets/music.js" 2>/dev/null | grep -q 'globalThis.lx'; then
    ok "浏览器内音源宿主脚本已随包发布（支持自定义导入）"
else
    warn "音源宿主脚本缺失：/assets/music.js"
fi
if command -v gst-play-1.0 >/dev/null 2>&1; then
    ok "音乐播放器 gst-play-1.0 已安装（支持按秒跳转 / 机身喇叭出声）"
else
    warn "未找到 gst-play-1.0：在线音乐将无声音，请安装 gstreamer1.0-plugins-base/good"
fi
if command -v gst-launch-1.0 >/dev/null 2>&1; then
    ok "GStreamer 电台链路已就绪（playbin → alsasink）"
else
    warn "未找到 gst-launch-1.0：网络收音机将无声音"
fi

# M21-r2 起：排行榜 / 歌单（照 lxserver 的 leaderboard / songList 两大板块）。
CHP=$(curl -s --max-time 5 "http://127.0.0.1:$PORT/api/music/chart/platforms" 2>/dev/null || true)
if grep -q '"board"' <<< "$CHP" && grep -q '"playlist"' <<< "$CHP"; then
    ok "排行榜 / 歌单平台清单已就绪（榜单 5 平台 / 歌单 4 平台）"
else
    warn "榜单 / 歌单平台清单未响应（确认装的是 M21-r7 ELF）"
fi
MBD=$(curl -s --max-time 5 "http://127.0.0.1:$PORT/api/music/leaderboard/boards?source=wy" 2>/dev/null || true)
if grep -q '"bangid"' <<< "$MBD"; then
    ok "排行榜清单接口已就绪（网易云 / QQ / 酷狗 / 酷我 / 咪咕）"
else
    warn "排行榜清单接口未响应"
fi
MSL=$(curl -s --max-time 5 "http://127.0.0.1:$PORT/api/music/songList/tags?source=wy" 2>/dev/null || true)
if grep -q '"华语"' <<< "$MSL"; then
    ok "歌单分类接口已就绪（内置常用标签 / 最热 / 最新）"
else
    warn "歌单分类接口未响应"
fi
if curl -s --max-time 5 "http://127.0.0.1:$PORT/assets/music.js" 2>/dev/null | grep -q 'leaderboard/boards'; then
    ok "音乐页已集成排行榜 / 歌单浏览（与搜索共用结果区）"
else
    warn "音乐页缺少排行榜 / 歌单逻辑（确认装的是 M21-r7 ELF）"
fi

# M21-r3 起：进度条拖动、最近播放（1000 首）、收藏。
MLB=$(curl -s --max-time 5 "http://127.0.0.1:$PORT/api/music/library?type=recent&limit=1" 2>/dev/null || true)
if grep -q '"max_recent":1000' <<< "$MLB"; then
    ok "最近播放列表已就绪（上限 1000 首，数据保存在设备端）"
else
    warn "最近播放列表接口未响应（确认装的是 M21-r7 ELF）"
fi
MFK=$(curl -s --max-time 5 "http://127.0.0.1:$PORT/api/music/library/keys?type=favorite" 2>/dev/null || true)
if grep -q '"keys"' <<< "$MFK"; then
    ok "收藏列表接口已就绪（增删查 / 一键清空）"
else
    warn "收藏列表接口未响应"
fi
if curl -s --max-time 5 "http://127.0.0.1:$PORT/assets/music.js" 2>/dev/null | grep -q '/api/music/seek'; then
    ok "音乐页已支持进度条拖动跳转（六种浏览方式）"
else
    warn "音乐页缺少进度拖动逻辑（确认装的是 M21-r7 ELF）"
fi
if curl -s --max-time 5 "http://127.0.0.1:$PORT/" 2>/dev/null | grep -q 'id="musSeek"'; then
    ok "可拖动进度条控件已随页面发布"
else
    warn "页面缺少 #musSeek 控件"
fi

# M21-r4 起：跨控制端界面状态同步 + 播放列表（设备端队列）。
MUI=$(curl -s --max-time 5 "http://127.0.0.1:$PORT/api/music/ui?rev=0&client=install-check" 2>/dev/null || true)
if grep -q '"rev"' <<< "$MUI" && grep -q '"lib_rev"' <<< "$MUI"; then
    ok "跨端界面状态快照已就绪（music_ui.json + rev 轮询 + 列表版本号）"
else
    warn "跨端状态同步接口未响应（确认装的是 M21-r7 ELF）"
fi
MJS=$(curl -s --max-time 5 "http://127.0.0.1:$PORT/assets/music.js" 2>/dev/null || true)
if grep -q '/api/music/ui' <<< "$MJS"; then
    ok "音乐页已接入跨端同步（模式 / 歌单 / 结果列表 / 滚动位置）"
else
    warn "音乐页缺少跨端同步逻辑（确认装的是 M21-r7 ELF）"
fi
if grep -q "\['queue', '播放列表'\]" <<< "$MJS"; then
    ok "播放列表模式已就绪（设备端队列 / 点歌切播 / 移除 / 清空）"
else
    warn "音乐页缺少播放列表模式（确认装的是 M21-r7 ELF）"
fi
if grep -q '/api/music/queue' <<< "$MJS" && grep -q '/api/music/advance' <<< "$MJS"; then
    ok "队列编辑与多端原子领取下一首已发布"
else
    warn "播放队列编辑 / 原子领取逻辑缺失（确认装的是 M21-r7 ELF）"
fi
MQ=$(curl -s --max-time 5 -X POST -H 'Content-Type: application/json' \
    -d '{"action":"__selftest__"}' "http://127.0.0.1:$PORT/api/music/queue" 2>/dev/null || true)
if grep -q '"ok":false' <<< "$MQ"; then
    ok "播放队列编辑接口可用（无效操作被正确拒绝，未改动队列）"
else
    warn "播放队列编辑接口未响应（确认装的是 M21-r7 ELF）"
fi

# M21-r5（历史自检）：电台 / 音乐统一播放器 + 歌词按播放状态显隐（− 收起 / + 展开）。
MP5=$(curl -s --max-time 5 "http://127.0.0.1:$PORT/" 2>/dev/null || true)
# M21-r18：页面角标 / 页脚写死的版本必须跟包 VERSION 一致。r14~r17 只改了 VERSION，
# 漏改 index.html，控制台一直显示 M21-r13，这里加自检防止再漏。
BUNDLE_VER=$(cat "$SRC/VERSION" 2>/dev/null || echo unknown)
# r23：原来少拼了一个 "r"，算出 M21-23，跟页面里的 M21-r23 永远对不上。
PAGE_TAG="${BUNDLE_VER%%-*}-r${BUNDLE_VER##*-r}"
if [ "$BUNDLE_VER" != unknown ] && grep -q "$PAGE_TAG" <<< "$MP5"; then
    ok "页面版本号已同步：$PAGE_TAG"
else
    warn "页面版本号未同步：期望 $PAGE_TAG（index.html 写死版本漏改）"
fi
# M21-r39：统一实时通道（一条 WebSocket 取代高频 HTTP 轮询）
WSC=$(curl -s -o /dev/null -w '%{http_code}' --max-time 5 "http://127.0.0.1:$PORT/api/ws" 2>/dev/null || true)
if [ "$WSC" = "400" ] || [ "$WSC" = "426" ]; then
    ok "/api/ws 升级入口已就绪（普通 GET 返回 $WSC）"
else
    warn "/api/ws 无响应（返回 ${WSC:-超时}）：确认装的是 M21-r39 ELF"
fi
if grep -q 'new WebSocket' <<< "$MP5" && grep -q '/api/ws' <<< "$MP5"; then
    ok "页面已接入实时通道（音量 / 频谱 / 界面版本 / 系统状态 / 电台 / 音乐 / 镜像）"
else
    warn "页面缺 /api/ws 逻辑（确认装的是 M21-r39 包）"
fi

# M22-r1：网易歌单改用 v6 全量 trackIds + /api/song/detail 补齐每一页。
# 以前 playlist/detail 只回前 10 首，前端看不到第二页。
if grep -a -q 'v6/playlist/detail' "$SRC/bin/akucenter" 2>/dev/null; then
    ok "歌单全量分页已就绪（v6 trackIds + song/detail）"
else
    warn "歌单仍走旧接口（只回前 10 首）：确认装的是 M22-r1 ELF"
fi
# M22-r1：多音源取链限并发（SRC_CONC）+ 内置兜底与自定义音源并行。
MJS1=$(curl -s --max-time 5 "http://127.0.0.1:$PORT/assets/music.js" 2>/dev/null || true)
if grep -q 'SRC_CONC' <<< "$MJS1" && grep -q 'builtinP' <<< "$MJS1"; then
    ok "取链并发已限流，兜底与自定义音源并行（切歌不再长时间无响应）"
else
    warn "取链仍是全量并发（切歌易超时）：确认装的是 M22-r1 包"
fi

# M21-r19：缓存期间状态应显示「缓存中」，不能再显示「正在播放 / 缓冲中」。
MJS=$(curl -s --max-time 5 "http://127.0.0.1:$PORT/assets/music.js" 2>/dev/null || true)
if grep -q '缓存中' <<< "$MJS" && grep -q '缓存中' <<< "$MP5" && grep -a -q '缓存中' "$SRC/bin/akucenter" 2>/dev/null; then
    ok "缓存期间状态显示为「缓存中」（屏幕 / 播放器 / 队列）"
else
    warn "缓存状态文案未同步（确认装的是 M21-r19 ELF）"
fi
# M21-r20：播完卡死看门狗，避免 GStreamer 停在 EOS 时无声 + 空转拉高负载。
if grep -a -q '播放卡死' "$SRC/bin/akucenter" 2>/dev/null; then
    ok "播放卡死看门狗已就绪（超时自动切下一曲）"
else
    warn "缺少播放卡死看门狗（确认装的是 M21-r20 ELF）"
fi
# M21-r22：切歌提示必须能兜底退出，否则设备已在播放却一直显示「缓存中」。
if grep -q 'age > 45000' <<< "$MJS" && grep -q '!s.buffering' <<< "$MJS"; then
    ok "切歌缓存提示具备超时/设备状态兜底退出"
else
    warn "切歌缓存提示缺兜底退出（确认页面已更新到 r22）"
fi
if grep -q 'id="playerCard"' <<< "$MP5" && grep -q 'id="playerMusCtl"' <<< "$MP5"; then
    ok "电台 / 音乐已合并为统一播放器（按播放源切换控件）"
else
    warn "页面缺少统一播放器 #playerCard（确认装的是 M21-r7 ELF）"
fi
# M22-r12 起电台 / 音乐共用一张大卡，歌词列由 renderHero() 控制显隐（不再靠 hidden 属性）
if grep -q 'id="musLyricsBox"' <<< "$MP5" && grep -q 'renderHero' <<< "$MP5" \
   && grep -q 'id="fmSide"' <<< "$MP5"; then
    ok "歌词列仅放音乐时显示（电台右列改为直播信息）"
else
    warn "歌词显隐 / 电台直播信息列缺失（确认装的是 M22-r12 之后的包）"
fi
# M22-r13：歌词抢先 —— 点歌即与取链并行取词、浏览器本地缓存、服务端缓存 + 并发合并。
if grep -q 'aku.lyric.v1' <<< "$MJS" && grep -q 'earlyLyricFor' <<< "$MJS" \
   && grep -q 'pendingIdent' <<< "$MJS"; then
    ok "歌词抢先已就绪（点歌即取词 · 本地缓存 · 同名不同版本按 id 区分）"
else
    warn "歌词仍是起播后才取（确认装的是 M22-r13 包）"
fi
if grep -a -q '\[lyric\]' "$SRC/bin/akucenter" 2>/dev/null; then
    ok "服务端歌词缓存与耗时日志已就绪（同曲 6 小时免重复取词）"
else
    warn "服务端歌词缓存缺失（确认装的是 M22-r13 ELF）"
fi
if grep -q 'id="musGotoPlayer"' <<< "$MP5"; then
    ok "音乐页已提供「↑ 播放器」快捷跳转（窄屏 / 手机可用）"
else
    warn "音乐页缺少播放器跳转按钮"
fi
NSEEK=$(grep -c 'id="musSeek"' <<< "$MP5" 2>/dev/null || true)
if [ "$NSEEK" = "1" ]; then
    ok "播放控件全局唯一（无重复的第二套播放器）"
else
    warn "检测到 ${NSEEK:-0} 个 #musSeek，播放器可能未合并干净"
fi

# M22-r16：切歌不再乱跳 + 兜底换血 + 音源自检。
#   ① 点歌瞬间 clockReset / renderClock 遇 pendingSwitch 直接返回（时间不再按上一首继续走）
#   ② 搜索成功后强制切到 search 模式（否则搜索结果被当队列，点了播成另一首）
#   ③ Go 兜底改酷我直连（聚合站 503 + 网易 -110 之后，这是唯一稳定通道）
#   ④ 音源每 4 小时自检、连败自动停用
if grep -q 'function clockReset' <<< "$MJS" && grep -q 'seekDragging || pendingSwitch) return' <<< "$MJS"; then
    ok "切歌瞬间时钟归零（缓存期间不会拿上一首的时间继续走字）"
else
    warn "切歌时钟未归零，进度可能还会乱跳（确认装的是 M22-r16 包）"
fi
if grep -q "mode !== 'search') { mode = 'search'" <<< "$MJS" && grep -q 'auditSources' <<< "$MJS" \
   && grep -q 'autoDisableSource' <<< "$MJS"; then
    ok "搜索结果不再当成播放队列 · 音源自动体检/自动停用已就绪"
else
    warn "搜索模式纠偏或音源体检缺失（确认装的是 M22-r16 包）"
fi
# 酷我直链对 VIP/版权曲只回 180KB 试听（播出来是「请前往 App 收听」），已下线。
if grep -aq '内置兜底取不到链接' /opt/aku/akucenter/akucenter 2>/dev/null; then
    ok "内置兜底只走网易（酷我试听通道已下线，不会再放出 App 提示音）"
else
    warn "内置兜底仍是旧版（可能还会取到酷我试听片段）"
fi

# M22-r17：五家平台搜索 + 音质逐级降档。
#   ① 搜索/榜单/歌单的元数据统一走 网易 / QQ / 酷狗 / 酷我 / 咪咕 五家公开接口
#      （酷我 search.kuwo.cn 要带 kwplayer ver 头、咪咕走 MIGUM3.0 search_all.do）
#   ② 取链时请求档位没命中就逐级下降：无损 → 320k → 192k → 128k
if grep -a -q '酷我搜索结果解析失败' "$SRC/bin/akucenter" 2>/dev/null \
   && grep -a -q '咪咕搜索失败' "$SRC/bin/akucenter" 2>/dev/null; then
    ok "搜索已覆盖五家平台（网易 / QQ / 酷狗 / 酷我 / 咪咕）"
else
    warn "搜索平台不完整（确认装的是 M22-r17 ELF）"
fi
PLATJSON=$(curl -s --max-time 5 "http://127.0.0.1:$PORT/api/music/platforms" 2>/dev/null || true)
if grep -q '"code":"kw"' <<< "$PLATJSON" && grep -q '"code":"mg"' <<< "$PLATJSON" \
   && ! grep -q '"ok":false' <<< "$PLATJSON"; then
    ok "平台筛选五家全部可点（酷我 / 咪咕不再置灰）"
else
    warn "平台清单仍是旧版（酷我 / 咪咕可能仍置灰）"
fi
if grep -q 'qualityLadder' <<< "$MJS" && grep -q '已降档到' <<< "$MJS"; then
    ok "取链按音质逐级降档（无损 → 320k → 192k → 128k）"
else
    warn "取链没有降档逻辑（确认装的是 M22-r17 包）"
fi
if grep -a -q '各档位都未返回播放链接' "$SRC/bin/akucenter" 2>/dev/null; then
    ok "内置兜底同样逐级降档（不再因单一高档位未命中而整首失败）"
else
    warn "内置兜底仍是单档位取链（确认装的是 M22-r17 ELF）"
fi

# M22-r18：别让兜底偷走高音质、也别让它换歌。
#   ① 内置兜底命中档位低于所选时不抢跑（700ms → 3.2s，给自定义音源拿无损）；
#   ② 跨平台兜底只认「同名 + 同歌手 + 同版本标记」，DJ/Live/钢琴版不被原版顶替。
if grep -q 'builtinGraceMs' <<< "$MJS"; then
    ok "内置兜底档位偏低时不再抢跑（给自定义音源 3.2s 拿无损）"
else
    warn "兜底仍会在 700ms 抢跑，选了高音质也可能只出 320k（确认装的是 M22-r18 包）"
fi
if grep -a -q '不拿别的版本顶替' "$SRC/bin/akucenter" 2>/dev/null; then
    ok "跨平台兜底严格匹配同名同歌手同版本（不再换歌）"
else
    warn "兜底仍可能拿同名不同版本顶替（确认装的是 M22-r18 ELF）"
fi

# M22-r19：切下一曲拿不到播放链接时继续往后找，不停在原来那首上。
#   前端「下一曲 / 上一曲」带 skipDir；设备机身按键 Skip 循环跳过坏链。
if grep -q 'skipDir' <<< "$MJS" && grep -q '拿不到播放链接' <<< "$MJS"; then
    ok "控制端切歌失败会继续下一曲（不停在原曲）"
else
    warn "控制端切歌失败仍会停在原曲（确认装的是 M22-r19 包）"
fi
if grep -a -q '机身按键切歌跳过' "$SRC/bin/akucenter" 2>/dev/null; then
    ok "机身按键切歌同样跳过取链失败的曲目"
else
    warn "机身按键切歌取链失败仍会停住（确认装的是 M22-r19 ELF）"
fi

# M22-r20：音质模型对齐 LX Music 的七档排序，默认最高档（母带），
# 取链从所选档位往下找；界面档位名中文化。
if grep -q 'master: 8' <<< "$MJS" && grep -q 'qualityLabel' <<< "$MJS"; then
    ok "控制端已启用七档音质排序（母带 > 全景声+ > 全景声 > Hi-Res > 无损 > 320k > 128k）"
else
    warn "控制端仍是旧的四档音质（确认装的是 M22-r20 包）"
fi
if curl -s --max-time 5 "http://127.0.0.1:$PORT/" 2>/dev/null | grep -q 'value="master" selected'; then
    ok "音质默认最高档（母带 Master）"
else
    warn "音质默认档不是最高（确认装的是 M22-r20 页面）"
fi
if grep -a -q '音质模型升级' "$SRC/bin/akucenter" 2>/dev/null; then
    ok "服务端七档音质模型 + 旧快照迁移就绪"
else
    warn "服务端仍是旧音质模型（确认装的是 M22-r20 ELF）"
fi

# M22-r21：深浅色 + 前端热替换目录（借鉴小智音箱：只推 www 文件、按变量切主题）。
if grep -q 'data-theme="dark"' <<< "$MP5" && grep -q 'themeBtn' <<< "$MP5" \
   && grep -q -- '--page-grad' <<< "$MP5"; then
    ok "页面已支持深浅色（令牌化双主题 · 按时间自动 · 手动切换后记住）"
else
    warn "页面仍是单主题（确认装的是 M22-r21 包）"
fi
if grep -a -q '磁盘前端目录' "$SRC/bin/akucenter" 2>/dev/null; then
    ok "服务端支持磁盘前端目录（-www 优先于内嵌，改文件即生效）"
else
    warn "服务端没有 -www 覆盖能力（确认装的是 M22-r21 ELF）"
fi
if [ -d "$PREFIX/www" ] && [ -f "$PREFIX/www/index.html" ]; then
    ok "当前前端走磁盘目录 $PREFIX/www（注意：它会盖住内嵌版本）"
else
    ok "当前前端走内嵌版本（没有 $PREFIX/www，行为与旧版一致）"
fi

# M22-r22：页脚版本介绍折叠 + 设备 / 状态页改手动刷新。
# 前者只是界面细节，后三条是行为：确认那三条定时轮询真的消失了，
# 否则「进页面读一次 + 点刷新读一次」只是加了按钮、后台照旧在轮询。
if grep -q 'aboutToggle' <<< "$MP5" && grep -q 'id="aboutBody"' <<< "$MP5" \
   && grep -q 'aku.about' <<< "$MP5"; then
    ok "页脚版本介绍默认折叠（点「版本介绍」展开，展开态记住）"
else
    warn "页脚仍整段展开（确认装的是 M22-r22 包）"
fi
if grep -q 'id="svcRefresh"' <<< "$MP5" && grep -q 'id="loadRefresh"' <<< "$MP5" \
   && grep -q 'refreshLoad' <<< "$MP5" && grep -q 'id="svcAt"' <<< "$MP5"; then
    ok "设备 / 状态页已加刷新按钮（按钮上标着上次读取的时刻）"
else
    warn "缺手动刷新按钮（确认装的是 M22-r22 包）"
fi
if grep -q "fetchServices(); fetchLed(); } }, 12000" <<< "$MP5" \
   || grep -q "fetchLoad(); }, 3000" <<< "$MP5" \
   || grep -q "fetchDisk(); }, 30000" <<< "$MP5"; then
    warn "页面里仍有 12s / 3s / 30s 定时轮询（确认装的是 M22-r22 包）"
else
    ok "已取消服务 12s · 负载 3s · 磁盘 30s 三条定时轮询"
fi

# M22-r15：进度同源 —— 大卡进度本地时钟插值（不靠推送节奏）、任意页面都订阅音乐、
# 拖动进度条先在本地落位并挡住迟到快照。三条缺一条就会出现「几秒动一次 / 拖了回跳」。
if grep -q 'renderClock' <<< "$MJS" && grep -q 'seekHoldAt' <<< "$MJS" \
   && grep -q "musHero').hidden) t.push('music')" <<< "$MP5"; then
    ok "播放进度已改为本地时钟插值（任意页面 5Hz 连续走字，与屏幕同步）"
else
    warn "进度仍在等状态推送（确认装的是 M22-r15 包：music.js 的 renderClock / 页面订阅 music）"
fi
if grep -q 'seekDragging' <<< "$MJS" && grep -q '跳转中' <<< "$MJS"; then
    ok "拖动进度条本地先落位 + 「跳转中」状态（不再被旧快照拽回）"
else
    warn "拖动进度条的落位 / 文案未更新（确认装的是 M22-r15 包）"
fi
if curl -s --max-time 5 "http://127.0.0.1:$PORT/api/music/status" 2>/dev/null | grep -q '"seeking"'; then
    ok "状态接口已区分跳转与整首缓存（seeking 字段就绪）"
else
    warn "状态接口缺 seeking 字段（确认装的是 M22-r15 ELF）"
fi

# M22-r14：电台停止即退场（被音乐抢占后不会再复活）+ 独立停止键 + 页面分层阴影。
if grep -q 'id="fmStop"' <<< "$MP5" && grep -q 'M22-r14' <<< "$MP5"; then
    ok "电台已提供独立停止键，停播 / 被音乐抢占后大卡即时收起"
else
    warn "电台停止键或大卡收场逻辑缺失（确认装的是 M22-r14 包）"
fi
if grep -q -- '--shadow-lg' <<< "$MP5" && grep -q 'card:has(.device)' <<< "$MP5"; then
    ok "页面分层阴影已就绪（卡片 / 镜像 / 大卡三级浮起）"
else
    warn "页面阴影层次未更新（确认装的是 M22-r14 包）"
fi

# M21-r6（历史自检）：机身按键控制音乐（音量单击 ±1 / 双击切歌 / 电源键暂停继续）。
KSTATE=$(curl -s --max-time 5 "http://127.0.0.1:$PORT/api/keys/state" 2>/dev/null || true)
if grep -q '"music_mode"' <<< "$KSTATE" && grep -q '"music_mapping"' <<< "$KSTATE" \
   && grep -q '下一曲（放音乐时）' <<< "$KSTATE" && grep -q '暂停 / 继续播放' <<< "$KSTATE"; then
    ok "机身按键音乐模式映射已就绪（切歌 / 暂停 / 音量 ±1）"
else
    warn "按键音乐模式映射未发布（确认装的是 M21-r7 ELF）"
fi
if grep -q 'id="musicKeysMap"' <<< "$MP5" && grep -q 'data-keysim="voldown:double"' <<< "$MP5"; then
    ok "控制台已展示放音乐时的按键映射与模拟按钮"
else
    warn "页面缺少音乐模式按键映射面板"
fi

# M21-r7：十段 EQ（预设 / 自定义热重载）+ 实时频谱律动。
if [ -x "$PREFIX/bin/akuplayer" ]; then
    ok "音频辅助程序已安装（10 段 EQ + 频谱律动）"
else
    warn "缺少 bin/akuplayer：EQ 与律动不可用，播放会降级到 gst-play"
fi
# M21-r25：EQ 与频谱改由播放器内部的 NEON 实现，不再走 GStreamer 的
# equalizer-10bands / spectrum 元素（两者在 Cortex-A8 上合计吃 40% CPU）。
if grep -a -q 'AUKU_STAT' "$PREFIX/bin/akuplayer" 2>/dev/null; then
    ok "播放器为 r25 低占用版（NEON 十段 EQ + 内置频谱，实测 CPU 约 15%）"
else
    warn "播放器还是旧版（会走 gst 的 EQ/spectrum，CPU 约 47%），请确认包版本"
fi
EQSTATE=$(curl -s --max-time 5 "http://127.0.0.1:$PORT/api/music/eq" 2>/dev/null || true)
if grep -q '"presets"' <<< "$EQSTATE" && grep -q '"bands"' <<< "$EQSTATE" \
   && grep -q '重低音' <<< "$EQSTATE"; then
    ok "十段 EQ 接口已就绪（内置预设 + 自定义）"
else
    warn "EQ 接口未响应（确认装的是 M21-r7 ELF）"
fi
SPECSTATE=$(curl -s --max-time 5 "http://127.0.0.1:$PORT/api/music/spectrum" 2>/dev/null || true)
if grep -q '"bands"' <<< "$SPECSTATE"; then
    ok "实时频谱接口已就绪（16 段，驱动播放页律动）"
else
    warn "频谱接口未响应（确认装的是 M21-r7 ELF）"
fi
# M22-r12 起左栏 EQ 面板并入大卡（#musSpectrum），不再有独立的 #eqBox。
if grep -q 'id="musSpectrum"' <<< "$MP5"; then
    ok "大卡已内置实时频谱条（左栏 EQ 面板已按 r12 合并）"
else
    warn "页面缺少频谱条（确认装的是 M22-r12 之后的包）"
fi

# M21-r8：星海 v2.3.19 默认源 + ikun 内置仓库（21 个）+ 批量导入 + 宿主加密工具。
REPO=$(curl -s --max-time 6 "http://127.0.0.1:$PORT/api/music/sources/repo" 2>/dev/null || true)
NREPO=$(grep -o '"group"' <<< "$REPO" 2>/dev/null | wc -l | tr -d ' ')
if [ "$NREPO" -ge 20 ]; then
    ok "内置 ikun 音源仓库已就绪（$NREPO 个，含批量导入）"
else
    warn "音源仓库接口未响应（确认装的是 M21-r8 ELF）"
fi
# M22-r24：不再预置音源脚本（原来的星海 v2.3.19 已过期）。这里只断言
# 「库里没有被自动塞进去的老版本」，用户自己导入的 v3.x 不受影响。
SRCSTATE=$(curl -s --max-time 5 "http://127.0.0.1:$PORT/api/music/sources" 2>/dev/null || true)
if grep -q 'xinghai-music-sourcev2' <<< "$SRCSTATE"; then
    warn "音源库里还有被预置的星海老版本（建议在控制台删掉，用自己导入的版本）"
else
    ok "音源库没有预置脚本（只剩用户自己导入的）"
fi
if grep -q 'id="musRepoBox"' <<< "$MP5" && grep -q 'musRepoImportAllBtn' <<< "$MP5"; then
    ok "控制台已展示音源仓库面板（单个 / 批量导入）"
else
    warn "页面缺少音源仓库面板"
fi
if curl -s --max-time 5 "http://127.0.0.1:$PORT/assets/music.js" 2>/dev/null | grep -q 'crypto: cryptoUtils'; then
    ok "浏览器音源宿主已补齐 MD5 / AES 加密工具"
else
    warn "音源宿主缺少 crypto 工具（聚合类音源不可用）"
fi

# M21-r9/r25：音质优化——EQ 浮点链路 + 动态 headroom 防削波 + 大 buffer。
# r25 起 EQ 搬进播放器内部（NEON biquad），gst 的 headroom 元素不再存在，
# 所以按新特征串判断，避免误报「缺 headroom」。
if [ -x "$PREFIX/bin/akuplayer" ]; then
    if strings "$PREFIX/bin/akuplayer" 2>/dev/null | grep -q 'AUKU_BUFFER_MS'; then
        ok "播放程序为 r31 版（400ms 缓冲 + 超大单曲走流播，抗断音）"
    elif strings "$PREFIX/bin/akuplayer" 2>/dev/null | grep -q 'AUKU_DUMP'; then
        ok "播放程序为 r30 版（EQ 后软膝限幅，开 EQ 不再整体掉音量）"
    elif strings "$PREFIX/bin/akuplayer" 2>/dev/null | grep -q 'AUKU_ALSA_DEV'; then
        ok "播放程序已启用浮点 EQ（r25 内置实现，仍带静态 headroom 衰减）"
    elif strings "$PREFIX/bin/akuplayer" 2>/dev/null | grep -q 'headroom'; then
        ok "播放程序已启用浮点 EQ + 动态 headroom 防削波"
    else
        warn "播放程序非 r9 版本（缺 headroom，高增益预设可能削波）"
    fi
else
    warn "未找到 akuplayer 播放程序"
fi

# M21-r10：并发抢跑择优 + 真实码率探测 + 下一曲预解析
if curl -s --max-time 5 -X POST "http://127.0.0.1:$PORT/api/music/probe" \
       -H 'Content-Type: application/json' -d '{"urls":[]}' 2>/dev/null | grep -q '"ok"'; then
    ok "码率探测接口 /api/music/probe 已就绪"
else
    warn "码率探测接口缺失（档位并列时无法择优）"
fi
if curl -s --max-time 5 "http://127.0.0.1:$PORT/assets/music.js" 2>/dev/null | grep -q 'prefetchAhead'; then
    ok "控制端已启用并发抢跑 + 下一曲预解析"
else
    warn "控制端缺并发择优 / 预解析逻辑"
fi
# M21-r26：并发多音源可靠性择优 + 缓存进度百分比 + 预取水位（缓存 5 首 / 解析 10 首）
MJS=$(curl -s --max-time 6 "http://127.0.0.1:$PORT/assets/music.js" 2>/dev/null || true)
if grep -q 'srcTrust' <<< "$MJS" && grep -q 'PREFETCH_RESOLVE_MAX' <<< "$MJS"; then
    ok "控制端已启用音源信誉择优（全部音源并发取链 → 全部验活 → 打分排序）"
else
    warn "控制端缺音源信誉择优（确认装的是 M21-r26 包）"
fi
if grep -q 'cachePctText' <<< "$MJS" && grep -q '缓存中 ' <<< "$MJS"; then
    ok "控制端已显示缓存下载百分比（不再是干等的「缓存中」）"
else
    warn "控制端缺缓存百分比显示"
fi
if curl -s --max-time 5 "http://127.0.0.1:$PORT/api/music/status" 2>/dev/null | grep -q '"cache_pct"'; then
    ok "状态接口已上报缓存百分比 cache_pct（屏幕同步显示）"
else
    warn "状态接口缺 cache_pct（屏幕无法显示缓存进度）"
fi
# M21-r11：取链验活（probe 过滤 403/失效音频链接，全坏自动走内置兜底）
if curl -s --max-time 5 "http://127.0.0.1:$PORT/assets/music.js" 2>/dev/null | grep -q 'probeCandidates'; then
    ok "控制端已启用取链验活（坏链自动切换兜底）"
else
    warn "控制端缺取链验活逻辑（音源返回 403 链接会导致播放失败）"
fi
# M21-r12：歌词跨源兜底（非网易平台按歌名+歌手搜网易同名；LRC 校验过滤错误页）
if curl -s --max-time 5 "http://127.0.0.1:$PORT/assets/music.js" 2>/dev/null | grep -q 'looksLikeLRC'; then
    ok "控制端已启用歌词合法性校验 + 跨源兜底"
else
    warn "控制端缺歌词校验逻辑（上游错误页可能被当成歌词）"
fi
# M21-r13：性能修复（内存盘缓存 file:// 播放，绕开 HTTP 流 busy-loop）
if [ -x "$PREFIX/bin/akuplayer" ]; then
    ok "akuplayer 播放辅助程序就绪"
else
    warn "akuplayer 缺失，播放会降级到 gst-play"
fi
if [ -d /dev/shm ]; then
    mkdir -p /dev/shm/aku-cache 2>/dev/null
    ok "内存盘音频缓存目录就绪（file:// 播放 + 下一首预取）"
else
    warn "无 /dev/shm，缓存将退到临时目录"
fi
curl -s --max-time 5 "http://127.0.0.1:$PORT/api/music/status" 2>/dev/null | grep -q '"status"' && \
    ok "播放状态接口就绪（缓存播放 + 链接过期自动重解析）" || \
    warn "播放状态接口异常"
# r23：样例歌曲会随音源上架 / 下架变化（原来的 34986705 已经取不到词），
# 取不到词不等于接口坏了，这里分开报，避免每次安装都出现吓人的「异常」。
LYRIC=$(curl -s --max-time 12 "http://127.0.0.1:$PORT/api/music/lyric?source=wy&id=2668397359&name=%E6%99%B4%E5%A4%A9" 2>/dev/null || true)
if grep -q '"lines"' <<< "$LYRIC"; then
    ok "歌词兜底接口 /api/music/lyric 已就绪（样例取词成功）"
elif grep -q '"error"' <<< "$LYRIC"; then
    warn "歌词兜底接口有响应，但样例歌曲当前取不到词（外部音源波动，不影响安装）"
else
    warn "歌词兜底接口无响应"
fi
# M21-r14：无法播放时自动跳过（前端解析失败切下一曲 + 设备端播放失败 auto_next）
if curl -s --max-time 5 "http://127.0.0.1:$PORT/assets/music.js" 2>/dev/null | grep -q 'failAdvanceStreak'; then
    ok "控制端已启用「播放失败自动跳下一曲」"
else
    warn "控制端缺失败自动跳过逻辑（坏链会导致播放停住）"
fi
# M21-r15：起播提速——URL 立即开播 + 歌词/封面后台补齐 + 短窗口 + 小缓存阈值
if curl -s --max-time 5 "http://127.0.0.1:$PORT/assets/music.js" 2>/dev/null | grep -q 'finishMetaAsync'; then
    ok "控制端已启用「歌词后台补齐」(起播不等词/封面)"
else
    warn "控制端缺 r15 起播提速逻辑"
fi
if curl -s --max-time 5 -X POST -H 'Content-Type: application/json' \
    -d '{"id":"__selftest__","source":"wy","lyric":"[00:01.00]自检"}' \
    "http://127.0.0.1:$PORT/api/music/meta" 2>/dev/null | grep -q '"ok"'; then
    ok "后台歌词补齐接口 /api/music/meta 已就绪"
else
    warn "歌词补齐接口异常"
fi
# M21-r17：点下一曲立即切目标曲 + 缓存中提示 + 时间冻结；等真实出声才起表
if curl -s --max-time 5 "http://127.0.0.1:$PORT/assets/music.js" 2>/dev/null | grep -q '音乐缓存中'; then
    ok "控制端已启用「音乐缓存中 / 时间冻结」提示"
else
    warn "控制端缺 r17 切歌缓存提示"
fi
if [ -d /dev/shm/aku-cache ]; then
    ok "内存盘缓存目录就绪（预取最多 3 首，176MB 预算防 OOM）"
fi

# M21-r22：衔接 / 状态 / 分页 / 加入播放列表
if grep -a -q '直接衔接播放' "$SRC/bin/akucenter" 2>/dev/null \
   && grep -a -q '下一首超时' "$SRC/bin/akucenter" 2>/dev/null; then
    ok "设备端已支持「下一首有链接时直接衔接」（零浏览器往返）"
else
    warn "缺少零往返衔接（确认装的是 M21-r22 及以上 ELF）"
fi

# M21-r24：控制端缺席时设备自己取链接上 + 等下一首超时必定收尾（修「放着放着没声音」）
if grep -a -q '内置兜底接上下一首' "$SRC/bin/akucenter" 2>/dev/null \
   && grep -a -q '等待下一首超时' "$SRC/bin/akucenter" 2>/dev/null; then
    ok "设备端已支持「控制端缺席兜底取链」+ 等下一首超时收尾"
else
    warn "缺少播放链收尾兜底（确认装的是 M21-r24 ELF）"
fi
if grep -a -q 'json:"active"' "$SRC/bin/akucenter" 2>/dev/null; then
    ok "播放会话状态 active 已就绪（播完缓存下一首不跳电台）"
else
    warn "缺少 active 会话字段（确认装的是 M21-r22 ELF）"
fi
if grep -a -q 'playQueuedNext' "$SRC/bin/akucenter" 2>/dev/null \
   || grep -a -q '已切换目标曲，缓存中' "$SRC/bin/akucenter" 2>/dev/null; then
    ok "起播链路完整（切歌 → 缓存 → 出声才起表）"
fi
if grep -q 'musPageNext' <<< "$MP5" && grep -q 'PAGE_SIZE' <<< "$MJS"; then
    ok "歌单 / 榜单 / 搜索已支持翻页（单页 50 条）"
else
    warn "结果区分页未就绪（页面缺 musPageNext 或脚本缺 PAGE_SIZE）"
fi
if grep -q '加入播放列表' <<< "$MP5" && grep -q 'musQueueAllBtn' <<< "$MJS"; then
    ok "播放列表「＋ / 加入播放列表」按钮已发布"
else
    warn "缺少「加入播放列表」按钮"
fi

# M17：帧包在包里、unit 里 -anim 指得到，启动时才会真的加载。
# 缺失只告警不 fail —— 动画是装饰，时钟页不该因为它装不上。
if grep -q '"anim_loaded":true' <<< "$ST"; then
    ok "时钟动画帧包已加载（48x48 / 52 帧 / 10fps）"
else
    warn "时钟动画未加载：检查 $PREFIX/assets/animation.anim 与 unit 的 -anim 参数"
fi

# M20：音量口径与彩色跑马灯。
# sys.Volume 必须是 amixer 原始档位 0~63（M19 之前是百分比），
# VolumeMax 是档位上限；radio_marquee 是台名彩带开关。
VOL=$(grep -o '"Volume":[^,}]*' <<< "$ST" | head -1 | grep -o -- '[-0-9]\+' | head -1)
VMAX=$(grep -o '"VolumeMax":[^,}]*' <<< "$ST" | head -1 | grep -o -- '[-0-9]\+' | head -1)
if [ -n "$VMAX" ] && [ "$VMAX" -gt 0 ] 2>/dev/null && [ -n "$VOL" ] && [ "$VOL" -ge 0 ] 2>/dev/null && [ "$VOL" -le "$VMAX" ] 2>/dev/null; then
    ok "屏幕音量已对齐机器档位 ${VOL}/${VMAX}（实时刷新）"
else
    warn "音量档位字段未就绪：确认装的是 M21-r7 ELF，且 amixer 可读"
fi
if grep -q '"radio_marquee"' <<< "$ST"; then
    ok "电台台名彩色跑马灯开关已就绪"
else
    warn "彩带开关未就绪（确认装的是 M21-r7 ELF）"
fi

# ---- M20-r3 开机链路自检 ----
if grep -q '"boot_ready"' <<< "$ST" && grep -q '"attempts"' <<< "$ST"; then
    ok "开机天气持续重试已接入（首次成功前不会空等 10 分钟）"
else
    warn "天气重试字段未就绪：确认装的是 M21-r7 ELF"
fi
if [ -x "$PREFIX/bin/akuboot" ] && [ "$(systemctl is-enabled aku-boot-anim.service 2>/dev/null || true)" = "enabled" ]; then
    ok "开机动画单元已启用（akuboot + 排在 akucenter 之前）"
else
    warn "开机动画单元未就绪：检查 bin/akuboot 与 systemctl is-enabled aku-boot-anim"
fi
if [ "$(systemctl is-enabled aku-boot-hw.service 2>/dev/null || true)" = "enabled" ]; then
    ok "开机功放保障单元已启用（蓝牙已下架，不再拉 BlueZ）"
else
    warn "开机硬件保障单元未启用"
fi
if [ -f "$UAC_SVC" ]; then
    ok "USB 声卡直放单元已就位（控制台 / 电源键四连击按需启动）"
else
    warn "aku-uac.service 缺失，USB 声卡直放会退回脚本模式"
fi
UACST=$(curl -s --max-time 5 "http://127.0.0.1:$PORT/api/uac/state" 2>/dev/null || true)
if grep -q '"running"' <<< "$UACST"; then
    ok "USB 声卡直放 API 可用：$(echo "$UACST" | head -c 110)"
else
    warn "/api/uac/state 无响应（确认装的是 M21-r7 ELF）"
fi
SVCLIST=$(curl -s --max-time 10 "http://127.0.0.1:$PORT/api/services" 2>/dev/null || true)
if grep -q '"bt-chain"' <<< "$SVCLIST"; then
    warn "服务状态里还有蓝牙开关（检查 $PREFIX/services.json）"
else
    ok "服务状态里已无蓝牙项（只剩本机播放相关服务）"
fi
BTAPI=$(curl -s -o /dev/null -w '%{http_code}' --max-time 4 "http://127.0.0.1:$PORT/api/audio/output" 2>/dev/null || true)
if [ "$BTAPI" = "404" ]; then
    ok "/api/audio/output 已下线（404，蓝牙输出接口不存在了）"
else
    warn "蓝牙输出接口仍在响应（返回 ${BTAPI:-超时}，确认装的是 M22-r23 ELF）"
fi
BLST=$(systemctl is-enabled bluetooth.service 2>/dev/null || true)
if [ "$BLST" = "masked" ]; then
    ok "bluetooth.service 已 mask（开机不会再拉 BlueZ / BLUETOOTH 射频）"
else
    warn "bluetooth.service 状态为 ${BLST:-unknown}，M22-r23 应为 masked"
fi
if lsmod 2>/dev/null | grep -q '^bluetooth'; then
    warn "蓝牙内核模块仍在内存里（黑名单已写入，重启后生效）"
else
    ok "蓝牙内核模块未加载（hci0 不占 2.4GHz 时隙）"
fi
if pidof bluetoothd bluealsad >/dev/null 2>&1; then
    warn "仍有蓝牙进程在跑（bluetoothd / bluealsad）"
else
    ok "没有 bluetoothd / bluealsad 进程"
fi
if [ -f /etc/asound.conf ]; then
    warn "/etc/asound.conf 仍存在：若它指向 bluealsa 会没声音，检查 default 是不是 card0"
else
    ok "无 /etc/asound.conf，ALSA default 走厂家默认（本机 card0）"
fi

if grep -qiE 'fatal|panic:' "$PREFIX/akucenter.log"; then
    die "启动日志出现 fatal/panic，请查看 $PREFIX/akucenter.log"
fi
ok "启动日志无 fatal / panic"

NEED_ROLLBACK=0

# --volume N：可选，只有显式指定才动音频设置；失败不影响安装结果
if [ -n "$SET_VOLUME" ]; then
    case "$SET_VOLUME" in
        ''|*[!0-9]*) warn "--volume 需要 0~63 的整数（收到 '$SET_VOLUME'），跳过" ;;
        *)
            if [ "$SET_VOLUME" -gt 63 ]; then
                warn "--volume 超出 0~63，跳过"
            elif command -v amixer >/dev/null 2>&1 && \
                 amixer set 'Power Amplifier' "$SET_VOLUME" >/dev/null 2>&1; then
                ok "功放已设为 $SET_VOLUME/63（/api/volume = $(curl -s --max-time 3 "http://127.0.0.1:$PORT/api/volume" 2>/dev/null || echo '?')）"
            else
                warn "设置功放失败，音量保持原样"
            fi
            ;;
    esac
fi

# ------------------------------------------------------------
# M23：小智语音服务。失败只告警，不影响主程序（语音是增量能力）。
if [ -x "$SRC/voice/install-voice.sh" ]; then
    if bash "$SRC/voice/install-voice.sh" >/tmp/voice-install.log 2>&1; then
        ok "akuzhi 语音助手已启动（curl -X POST 127.0.0.1:8099/ask）"
    else
        warn "语音助手安装失败，详见 /tmp/voice-install.log"
    fi
fi

IP=$(hostname -I 2>/dev/null | awk '{print $1}')
printf '\n============================================================\n'
printf ' AKU Center %s 部署完成\n' "$(cat "$SRC/VERSION" 2>/dev/null || echo M21-r7)"
printf ' 控制台   : http://%s:%s\n' "${IP:-设备IP}" "$PORT"
printf ' 开机自启 : %s    systemd: %s\n' \
    "$(systemctl is-enabled "$UNIT_NAME" 2>/dev/null || true)" \
    "$(systemctl is-active "$UNIT_NAME" 2>/dev/null || true)"
printf ' 安装目录 : %s\n' "$PREFIX"
printf ' 功放     : %s/63（0=静音；改音量：./install.sh --volume %s）\n' "${CUR_VOL:-未知}" "$VOL_DEFAULT"
printf ' 时钟动画 : %s（Web 设置里可一键开关）\n' "$PREFIX/assets/animation.anim"
printf ' 开机动画 : %s/bin/akuboot · 配置 %s/boot.conf（tech / vendor / random / off）\n' "$PREFIX" "$PREFIX"
printf ' 开机硬件 : aku-boot-hw.service（只唤醒功放，不依赖 sysboot）\n'
printf ' USB 音箱 : 控制台「资源功能」启动 / 电源键四连击 / POST /api/uac/start\n'
printf ' 日志     : %s/akucenter.log\n' "$PREFIX"
printf '\n'
printf ' 回滚     : %s/rollback.sh\n' "$PREFIX"
printf ' 卸载     : %s/uninstall.sh\n' "$PREFIX"
printf ' 回原厂   : %s/extras/restore-sysboot.sh\n' "$PREFIX"
if [ -n "$BACKUP_TAR" ]; then
    printf ' 安装前备份: %s\n' "$BACKUP_TAR"
fi
printf '============================================================\n'
printf '\n最近日志：\n'
tail -12 "$PREFIX/akucenter.log" | sed 's/^/  /'
