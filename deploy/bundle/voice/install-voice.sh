#!/bin/bash
# 安装 / 卸载 akuzhi（M23 小智语音助手）
#
#   bash install-voice.sh            安装并启动，顺带自检
#   bash install-voice.sh --remove   停用并卸载（原厂小智原样保留）
#   bash install-voice.sh --status   只看状态
#
# 设计原则：只增不改。不碰 /usr/lib/aku/*，不改 install.sh，不动 /opt/aku/xiaozhi。
# 想回退到原厂小智：卸载本服务 + akucenter 启动参数加 -voice-url ""。
set -u

PREFIX=/opt/aku/akucenter
SRC=$(cd "$(dirname "$0")" && pwd)
UNIT=/etc/systemd/system/akuzhi.service
API=http://127.0.0.1:80

say()  { printf '\033[36m[voice]\033[0m %s\n' "$*"; }
ok()   { printf '\033[32m  ok\033[0m %s\n' "$*"; }
warn() { printf '\033[33m  !!\033[0m %s\n' "$*"; }
die()  { printf '\033[31m  xx\033[0m %s\n' "$*" >&2; exit 1; }

status() {
    say "服务状态"
    systemctl is-active akuzhi 2>/dev/null | sed 's/^/  active: /'
    systemctl is-enabled akuzhi 2>/dev/null | sed 's/^/  enabled: /'
    if curl -sf -m 3 "$API_ASK/state" >/tmp/akuzhi_state.json 2>/dev/null; then
        ok "触发接口在线：$(cat /tmp/akuzhi_state.json | head -c 300)"
    else
        warn "触发接口 127.0.0.1:8099 无响应"
    fi
    say "进程"
    ps -eo pid,pcpu,rss,comm | grep -E "akuzhi|COMMAND" | grep -v grep
}

API_ASK=http://127.0.0.1:8099

case "${1:-}" in
--remove)
    say "停用 akuzhi"
    systemctl disable --now akuzhi 2>/dev/null || true
    rm -f "$UNIT"
    systemctl daemon-reload
    ok "已卸载服务；二进制保留在 $PREFIX/bin（回退原厂只需重启 akucenter）"
    warn "记得把 akucenter 的 -voice-url 设为空，否则电源键第三站仍会去戳 8099"
    exit 0
    ;;
--status)
    status
    exit 0
    ;;
esac

[ -f "$PREFIX/bin/akuzhi" ] || die "缺 $PREFIX/bin/akuzhi（先跑 deploy/build_bundle.py 或手工 scp）"
[ -f "$PREFIX/bin/akuzhi-audio" ] || die "缺 $PREFIX/bin/akuzhi-audio（设备端 gcc 编译，见 deploy/native/akuzhi-audio.c 头注释）"
chmod 755 "$PREFIX/bin/akuzhi" "$PREFIX/bin/akuzhi-audio"

# 1) 依赖自检：akuzhi-audio 要 libasound + libopus
for lib in libasound.so.2 libopus.so.0; do
    if ! ldconfig -p 2>/dev/null | grep -q "$lib"; then
        warn "系统缺 $lib —— 音频桥会启动失败"
    fi
done
command -v arecord >/dev/null || warn "缺 arecord，录音无法自检"

# 2) 装 unit
say "安装 systemd 单元"
install -m 644 "$SRC/akuzhi.service" "$UNIT" || die "写 $UNIT 失败"
systemctl daemon-reload
systemctl enable akuzhi >/dev/null 2>&1
systemctl restart akuzhi || die "akuzhi 启动失败，看 journalctl -u akuzhi -n 40"
sleep 3

# 3) 自检
say "自检"
active=$(systemctl is-active akuzhi)
[ "$active" = "active" ] || die "服务没起来（$active）"
ok "服务已启动"

if curl -sf -m 3 "$API_ASK/state" >/tmp/akuzhi_state.json; then
    ok "连接状态 $(cat /tmp/akuzhi_state.json | head -c 240)"
else
    warn "还没连上小智服务，看日志：journalctl -u akuzhi -n 30"
fi

v=$(curl -sf -m 3 "$API/volume" 2>/dev/null)
[ -n "${v:-}" ] && ok "akucenter 控制面可达，当前音量 $v" || warn "akucenter :80 不可达，语音动作会失败"

# 4) 原厂小智提示
if [ -x /opt/aku/xiaozhi/XIAOZHI_AI_MAIN ]; then
    say "原厂二进制仍在 /opt/aku/xiaozhi（未删除）"
    warn "akucenter 需带 -voice-url 才会把电源键第三站交给 akuzhi；"
    warn "老控制台 Web 上的「小智」按钮仍会拉起原厂进程。"
fi

say "试一句：curl -X POST $API_ASK/ask    （或按电源键第三次）"
status
