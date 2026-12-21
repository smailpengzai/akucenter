#!/bin/bash
# ============================================================
# AKU Center M21-r7 · 设备本地一键部署（把包拷到目标机器后，在目标机器上跑）
#
#   bash deploy.sh                    自动判断：AKU 真机 → 完整安装；其它机器 → 测试模式
#   bash deploy.sh --mode test       强制测试模式：免 root、不写 /dev/fb0、只开 Web 控制台
#   bash deploy.sh --mode real       强制真机完整安装（等价包内 install.sh）
#   bash deploy.sh --port 8091       测试模式改控制台端口
#   bash deploy.sh --prefix DIR      测试模式改安装目录（默认 ~/akucenter-m21-r7-test）
#   bash deploy.sh --safe            测试模式关掉资源仲裁与物理按键，可与正式实例并存
#   bash deploy.sh --offline         用固定天气数据，不联网
#   bash deploy.sh --check           只体检环境，不改系统
#
#   bash deploy.sh status|stop|restart|start|uninstall   管理已装好的测试实例
#
# 两种模式：
#   真机模式（root + armv7l + /dev/fb0 + systemd）→ 调用包内 install.sh，
#     自包含安装到 /opt/aku/akucenter、systemd 托管、开机自启、画面直接上屏。
#   测试模式（任意 Linux：x86_64 / aarch64 / 没有帧缓冲 / 没有 root）→
#     不碰系统目录、不抢物理屏幕，用 -fb "" 虚拟画布跑完整功能，
#     浏览器打开 :8090 看控制台，/api/screen.png 看 162×132 屏幕画面。
# ============================================================
set -u

SRC="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
ACTION="deploy"
MODE="auto"
PORT=8090
PORT_GIVEN=0
PREFIX=""
PREFIX_GIVEN=0
SAFE=0
OFFLINE=0
RESET_DATA=0
PASSTHROUGH=()
MARK=".akucenter-testkit"
CONF=".testkit.conf"
PIDF="akucenter.pid"

ok()   { printf '  [OK] %s\n' "$*"; }
warn() { printf '  [!]  %s\n' "$*"; }
die()  { printf '  [X]  %s\n' "$*" >&2; exit 1; }
step() { printf '\n== %s ==\n' "$*"; }

usage() {
    cat <<'EOF'
AKU Center M21-r7 · 设备本地一键部署

  bash deploy.sh [选项] [子命令]

部署（默认动作）
  --mode auto|real|test   auto=按环境自动判断（默认）；real=真机完整安装；test=临时测试
  --port N                控制台端口（测试模式默认 8090，真机模式传给 install.sh）
  --prefix DIR            安装目录（测试模式默认 ~/akucenter-m21-r7-test）
  --safe                  测试模式关掉资源仲裁 + 物理按键，适合与正式实例并存
  --offline               固定天气数据，不联网
  --reset-data            覆盖已有的养成数据 / 配置
  --check                 只体检环境，不改系统
  --no-enable-boot        真机模式：装完不设开机自启
  --volume N              真机模式：装完把功放设成 0~63 档
  --force                 真机模式：跳过架构检查

管理测试实例（从 .run 跑完后，用安装目录里那份脚本，临时包已被清理）
  bash <安装目录>/deploy.sh status | start | stop | restart | uninstall

例：
  bash deploy.sh                        # 另一台是 AKU 真机 → 完整上屏安装
  bash deploy.sh --mode test            # 另一台是普通 Linux → 免 root 起 Web 控制台
  bash deploy.sh --mode test --port 8091 --safe
  bash ~/akucenter-m21-r7-test/deploy.sh status
  bash ~/akucenter-m21-r7-test/deploy.sh uninstall
EOF
    exit 0
}

while [ $# -gt 0 ]; do
    case "$1" in
        start|stop|restart|status|uninstall) ACTION="$1"; shift ;;
        --mode)            MODE="$2"; shift 2 ;;
        --port)            PORT="$2"; PORT_GIVEN=1; shift 2 ;;
        --prefix)          PREFIX="$2"; PREFIX_GIVEN=1; shift 2 ;;
        --safe)            SAFE=1; shift ;;
        --offline)         OFFLINE=1; shift ;;
        --reset-data)      RESET_DATA=1; PASSTHROUGH+=("$1"); shift ;;
        --check)           ACTION="check"; PASSTHROUGH+=("$1"); shift ;;
        --no-enable-boot)  PASSTHROUGH+=("$1"); shift ;;
        --volume)          PASSTHROUGH+=("$1" "$2"); shift 2 ;;
        --force)           PASSTHROUGH+=("$1"); shift ;;
        --no-start)        PASSTHROUGH+=("$1"); shift ;;
        -h|--help|help)    usage ;;
        *)                 die "未知参数：$1（用 --help 看用法）" ;;
    esac
done

case "$MODE" in auto|real|test) ;; *) die "--mode 只能是 auto / real / test" ;; esac
case "$PORT" in ''|*[!0-9]*) die "--port 需要数字端口（收到 '$PORT'）" ;; esac
[ -n "$PREFIX" ] || PREFIX="$HOME/akucenter-m21-r7-test"

# 子命令要读回上次部署时记下的端口 / 架构
load_conf() {
    # .run 跑完后 deploy.sh 会被复制进安装目录，脚本所在目录就是 PREFIX
    if [ "$PREFIX_GIVEN" = "0" ] && [ -f "$SRC/$MARK" ]; then
        PREFIX="$SRC"
    fi
    # 从解压目录运行、又用过自定义 --prefix 时，读上次部署留下的指针
    if [ "$PREFIX_GIVEN" = "0" ] && [ ! -f "$PREFIX/$CONF" ] && \
       [ -f "$HOME/.akucenter-testkit.conf" ]; then
        LAST_PREFIX=""
        # shellcheck disable=SC1090
        . "$HOME/.akucenter-testkit.conf"
        [ -n "$LAST_PREFIX" ] && PREFIX="$LAST_PREFIX"
    fi
    if [ -f "$PREFIX/$CONF" ]; then
        SAVED_PORT=""; SAVED_ARCH=""; SAVED_SAFE=""
        # shellcheck disable=SC1090
        . "$PREFIX/$CONF"
        [ "$PORT_GIVEN" = "1" ] || PORT="${SAVED_PORT:-$PORT}"
        [ "$SAFE" = "1" ] || SAFE="${SAVED_SAFE:-0}"
    fi
}
if [ "$ACTION" != "deploy" ] && [ "$ACTION" != "check" ]; then load_conf; fi

ARCH_RAW="$(uname -m)"
pick_arch() {
    case "$ARCH_RAW" in
        armv7l|armv6l) echo "armv7l" ;;
        aarch64|arm64) echo "arm64" ;;
        x86_64|amd64)  echo "amd64" ;;
        *)             echo "" ;;
    esac
}
pick_bin() {
    case "$ARCH_RAW" in
        armv7l|armv6l) echo "$SRC/bin/akucenter" ;;
        aarch64|arm64) echo "$SRC/bin/akucenter.arm64" ;;
        x86_64|amd64)  echo "$SRC/bin/akucenter.amd64" ;;
        *)             echo "" ;;
    esac
}

has_systemd() {
    command -v systemctl >/dev/null 2>&1 && [ -d /run/systemd/system ]
}

can_real() {
    [ "$(id -u)" = "0" ] || return 1
    [ "$ARCH_RAW" = "armv7l" ] || return 1
    [ -e /dev/fb0 ] || return 1
    has_systemd || return 1
    [ -f "$SRC/install.sh" ] || return 1
    return 0
}

http_ok() {
    curl -fsS --max-time 2 "http://127.0.0.1:$PORT$1" >/dev/null 2>&1
}

# ------------------------------------------------------------
# 真机模式：直接复用已验收的 install.sh（含回滚、自检、开机自启）
# ------------------------------------------------------------
real_install() {
    step "真机完整安装（$ARCH_RAW / /dev/fb0 / systemd）"
    if [ "$MODE" = "real" ]; then
        can_real || die "当前环境不满足真机条件（需 root + armv7l + /dev/fb0 + systemd + 包内 install.sh）；改用 --mode test"
    else
        warn "自动识别为 AKU 真机：将写入 /opt/aku/akucenter、接管 systemd、开机自启"
        warn "只想临时试、不想动系统：加 --mode test"
    fi
    [ -f "$SRC/install.sh" ] || die "包里缺 install.sh"
    local args=()
    [ "${#PASSTHROUGH[@]}" -gt 0 ] && args+=("${PASSTHROUGH[@]}")
    [ "$PORT_GIVEN" = "1" ] && args+=(--port "$PORT")
    [ "$PREFIX_GIVEN" = "1" ] && args+=(--prefix "$PREFIX")
    exec bash "$SRC/install.sh" "${args[@]}"
}

env_check() {
    step "环境体检（不改系统）"
    local a
    a="$(pick_arch)"
    echo "  架构      : $ARCH_RAW / 可用二进制: ${a:-无}"
    echo "  用户      : uid=$(id -u)（真机安装需 0）"
    echo "  帧缓冲    : $([ -e /dev/fb0 ] && echo /dev/fb0 存在 || echo 无，将用虚拟画布)"
    echo "  systemd   : $(has_systemd && echo 可用 || echo 不可用)"
    echo "  控制台端口: $PORT"
    echo "  curl      : $(command -v curl >/dev/null 2>&1 && echo 可用 || echo 缺失，健康检查会跳过)"
    echo "  amixer    : $(command -v amixer >/dev/null 2>&1 && echo 可用 || echo 无，音量显示 V--)"
    if can_real; then
        ok "满足真机完整安装条件 → 直接 bash deploy.sh"
    else
        ok "不满足真机条件 → 将自动使用测试模式（免 root / 虚拟画布 / Web 控制台）"
    fi
}

# ------------------------------------------------------------
# 测试模式：不碰系统，资源全部落在 PREFIX，虚拟画布
# ------------------------------------------------------------
copy_tree() {
    local sub="$1" from="$SRC/$1" to="$PREFIX/$1"
    mkdir -p "$to" || die "无法创建 $to"
    [ -d "$from" ] || return 0
    local f b
    for f in "$from"/* "$from"/.[!.]*; do
        [ -f "$f" ] || continue
        b=$(basename "$f")
        if [ "$RESET_DATA" = "1" ] || [ ! -f "$to/$b" ]; then
            cp -f "$f" "$to/$b" || die "复制 $sub/$b 失败"
        fi
    done
}

install_test_files() {
    step "安装测试实例到 $PREFIX"
    local bin
    bin="$(pick_bin)"
    [ -n "$bin" ] && [ -f "$bin" ] || die "没有适合 $ARCH_RAW 的二进制（包内 bin/ 只有 armv7l / arm64 / amd64）"
    mkdir -p "$PREFIX" || die "无法创建 $PREFIX"
    printf 'AKU Center M21-r7 testkit\n' > "$PREFIX/$MARK"

    cp -f "$bin" "$PREFIX/akucenter" || die "复制二进制失败"
    chmod 755 "$PREFIX/akucenter"
    ok "二进制 linux/$(pick_arch) $(du -h "$PREFIX/akucenter" | cut -f1)"

    # 自解压 .run 跑完会删掉临时目录，把脚本留一份在安装目录里，
    # 之后才能 bash <安装目录>/deploy.sh status|stop|restart|uninstall
    cp -f "$SRC/deploy.sh" "$PREFIX/deploy.sh" && chmod 755 "$PREFIX/deploy.sh"
    cp -f "$SRC/README-TEST.md" "$PREFIX/README-TEST.md"

    copy_tree fonts
    copy_tree icons
    copy_tree sounds
    copy_tree assets
    mkdir -p "$PREFIX/extras/uac" "$PREFIX/emotions"
    # M21：开机硬件保障 / USB 声卡直放脚本也带上，
    # 这样测试实例里 /api/boot/hw 与 /api/uac/state 都能正常响应。
    for f in "$SRC"/extras/*.sh "$SRC"/extras/uac/*.sh; do
        [ -f "$f" ] || continue
        b=$(basename "$f")
        case "$f" in
            */extras/uac/*) d="$PREFIX/extras/uac" ;;
            *)              d="$PREFIX/extras" ;;
        esac
        cp -f "$f" "$d/$b" && chmod 755 "$d/$b"
    done

    # 配置一律铺到 PREFIX 根目录，和真机 install.sh 的布局一致；
    # 已存在的不覆盖，保住上一次测试攒下的养成数据。
    local f b
    for f in "$SRC"/config/*; do
        [ -f "$f" ] || continue
        b=$(basename "$f")
        if [ "$RESET_DATA" = "1" ] || [ ! -f "$PREFIX/$b" ]; then
            if [ "$b" = "keys.json" ]; then
                # 测试机一般没有 /dev/input/event*，禁用物理按键避免无谓探测
                sed 's/"enabled"[[:space:]]*:[[:space:]]*true/"enabled": false/' "$f" > "$PREFIX/$b"
            else
                cp -f "$f" "$PREFIX/$b"
            fi
        fi
    done
    ok "资源与配置就位（重复部署保留已有养成数据）"

    {
        echo "SAVED_PORT=$PORT"
        echo "SAVED_ARCH=$(pick_arch)"
        echo "SAVED_SAFE=$SAFE"
        echo "TESTKIT_VERSION=$(cat "$SRC/VERSION" 2>/dev/null || echo M21-r7)"
    } > "$PREFIX/$CONF"
    # 全局指针：即使从 .run 的临时解压目录调用管理命令，也能找到自定义 PREFIX
    printf 'LAST_PREFIX="%s"\n' "$PREFIX" > "$HOME/.akucenter-testkit.conf"
}

build_args() {
    ARGS=(
        -addr ":$PORT"
        -fb ""
        -font-cn "$PREFIX/fonts/HarmonyOS_Sans_SC_Regular.ttf"
        -font-digital "$PREFIX/fonts/wwDigital.ttf"
        -icons "$PREFIX/icons"
        -station-yaml "$PREFIX/tqstation1.yaml"
        -city-conf "$PREFIX/akutq_city.conf"
        -ui-conf "$PREFIX/ui.conf"
        -arbiter-conf "$PREFIX/arbiter.json"
        -services-conf "$PREFIX/services.json"
        -keys-conf "$PREFIX/keys.json"
        -pet-conf "$PREFIX/pet.json"
        -pet-sounds "$PREFIX/sounds"
        -pet-emotions "$PREFIX/emotions"
        -fm-cache "$PREFIX/fm.json"
        -anim "$PREFIX/assets/animation.anim"
        -uac-dir "$PREFIX/extras/uac"
        -legacy-port ""
    )
    [ "$SAFE" = "1" ] && ARGS+=( -no-arbiter )
    [ "$OFFLINE" = "1" ] && ARGS+=( -mock )
}

test_stop() {
    [ -f "$PREFIX/$PIDF" ] || { warn "没有运行中的测试实例（无 $PREFIX/$PIDF）"; return 0; }
    local pid i
    pid=$(cat "$PREFIX/$PIDF" 2>/dev/null || true)
    case "$pid" in ''|*[!0-9]*) rm -f "$PREFIX/$PIDF"; return 0 ;; esac
    kill "$pid" 2>/dev/null || true
    for i in 1 2 3 4 5 6 7 8 9 10; do
        kill -0 "$pid" 2>/dev/null || break
        sleep 0.3
    done
    if kill -0 "$pid" 2>/dev/null; then
        kill -9 "$pid" 2>/dev/null || true
        warn "进程 $pid 未优雅退出，已强制结束"
    else
        ok "已停止测试实例 pid=$pid"
    fi
    rm -f "$PREFIX/$PIDF"
}

test_start() {
    [ -x "$PREFIX/akucenter" ] || die "没找到 $PREFIX/akucenter，请先跑一次 bash deploy.sh --mode test"
    if [ -f "$PREFIX/$PIDF" ]; then
        local old
        old=$(cat "$PREFIX/$PIDF" 2>/dev/null || true)
        if [ -n "$old" ] && kill -0 "$old" 2>/dev/null; then
            warn "测试实例已在运行（pid=$old）；重启请跑 restart，状态请跑 status"
            return 0
        fi
    fi
    build_args
    local pid
    nohup "$PREFIX/akucenter" "${ARGS[@]}" >> "$PREFIX/akucenter.log" 2>&1 &
    pid=$!
    echo "$pid" > "$PREFIX/$PIDF"
    ok "已拉起 pid=$pid（虚拟画布，不写物理屏幕）"

    if command -v curl >/dev/null 2>&1; then
        local i ready=0
        for i in 1 2 3 4 5 6 7 8 9 10 11 12 13 14 15 16 17 18 19 20; do
            if http_ok "/api/health"; then ready=1; break; fi
            kill -0 "$pid" 2>/dev/null || break
            sleep 0.5
        done
        if [ "$ready" = "1" ]; then
            ok "健康检查 /api/health 通过"
        else
            printf '\n  [X] 启动后健康检查未通过，最近日志：\n' >&2
            tail -n 20 "$PREFIX/akucenter.log" >&2 || true
            exit 1
        fi
    else
        warn "没有 curl，跳过健康检查；直接访问 http://127.0.0.1:$PORT/"
    fi

    local ip
    ip=$(hostname -I 2>/dev/null | awk '{print $1}')
    printf '\n============================================================\n'
    printf ' AKU Center M21-r7 · 测试实例已就绪（%s / %s）\n' "$ARCH_RAW" "$(pick_arch)"
    printf ' 控制台   : http://%s:%s/\n' "${ip:-127.0.0.1}" "$PORT"
    printf ' 屏幕预览 : http://%s:%s/api/screen.png  （162×132 实时画面）\n' "${ip:-127.0.0.1}" "$PORT"
    printf ' 状态接口 : http://%s:%s/api/state\n' "${ip:-127.0.0.1}" "$PORT"
    printf ' 安装目录 : %s\n' "$PREFIX"
    printf ' 日志     : %s/akucenter.log\n' "$PREFIX"
    printf ' 管理     : bash %s/deploy.sh status | stop | restart | uninstall\n' "$PREFIX"
    printf '============================================================\n'
}

test_status() {
    step "测试实例状态"
    [ -d "$PREFIX" ] || die "没有找到测试目录 $PREFIX"
    echo "  目录    : $PREFIX"
    echo "  端口    : $PORT"
    echo "  架构    : $(pick_arch) / $ARCH_RAW"
    if [ -f "$PREFIX/$PIDF" ]; then
        local pid
        pid=$(cat "$PREFIX/$PIDF" 2>/dev/null || true)
        if [ -n "$pid" ] && kill -0 "$pid" 2>/dev/null; then
            ok "进程运行中 pid=$pid"
        else
            warn "pid 文件在但进程已退出"
        fi
    else
        warn "未运行（无 pid 文件）"
    fi
    if command -v curl >/dev/null 2>&1 && http_ok "/api/health"; then
        ok "/api/health 正常"
        curl -s --max-time 3 "http://127.0.0.1:$PORT/api/state" | head -c 600
        printf '\n'
    else
        warn "控制台没起来，看日志：tail -30 $PREFIX/akucenter.log"
    fi
}

test_uninstall() {
    [ -f "$PREFIX/$MARK" ] || die "$PREFIX 没有测试包标记，拒绝删除（避免误删别的目录）"
    case "$PREFIX" in
        ""|"/"|"/home"|"/root"|"$HOME"|"/opt"|"/opt/aku"|"/opt/aku/akucenter")
            die "拒绝删除危险目录：$PREFIX" ;;
    esac
    step "卸载测试实例"
    warn "将删除整个目录：$PREFIX"
    test_stop
    rm -rf -- "$PREFIX"
    rm -f -- "$HOME/.akucenter-testkit.conf"
    ok "已卸载，系统目录与正式安装均未改动"
}

# ------------------------------------------------------------
case "$ACTION" in
    check)
        if can_real && [ "$MODE" != "test" ]; then
            exec bash "$SRC/install.sh" --check
        else
            env_check
        fi
        ;;
    deploy)
        if [ "$MODE" = "test" ]; then
            install_test_files
            test_start
        elif [ "$MODE" = "real" ] || can_real; then
            real_install
        else
            step "自动模式：当前不是 AKU 真机，使用测试模式"
            env_check
            install_test_files
            test_start
        fi
        ;;
    start)      load_conf; test_start ;;
    stop)       test_stop ;;
    restart)    test_stop; test_start ;;
    status)     test_status ;;
    uninstall)  test_uninstall ;;
esac
