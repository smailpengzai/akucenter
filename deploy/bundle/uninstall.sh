#!/bin/bash
# ============================================================
# 卸载 akucenter（停服务 + 取消自启 + 移除 systemd unit）
#   ./uninstall.sh              保留 /opt/aku/akucenter 下所有数据
#   ./uninstall.sh --purge      连同安装目录一起删除（会丢养成数据）
#   ./uninstall.sh --prefix DIR 安装目录不是默认值时指定
#
# 卸载后想让原厂开机动画回来，另跑：extras/restore-sysboot.sh
# ============================================================
set -u
PREFIX=/opt/aku/akucenter
PURGE=0
SVC=/etc/systemd/system/akucenter.service
UNIT_NAME=akucenter.service

step() { printf '\n== %s ==\n' "$*"; }
ok()   { printf '  [OK] %s\n' "$*"; }
die()  { printf '  [X]  %s\n' "$*" >&2; exit 1; }

while [ $# -gt 0 ]; do
    case "$1" in
        --purge)   PURGE=1; shift ;;
        --prefix)  PREFIX="$2"; shift 2 ;;
        -h|--help) sed -n '2,12p' "$0" | sed 's/^# \{0,1\}//'; exit 0 ;;
        *)         die "未知参数：$1" ;;
    esac
done

[ "$(id -u)" = "0" ] || die "需要 root 权限"

step "停止并取消自启"
systemctl stop "$UNIT_NAME" 2>/dev/null || true
systemctl disable "$UNIT_NAME" 2>/dev/null || true
rm -f "$SVC"
# M20-r3 的三个开机 / USB 单元一并清掉，避免卸载后开机还在抢 fb0
for u in /etc/systemd/system/aku-boot-anim.service \
         /etc/systemd/system/aku-boot-hw.service \
         /etc/systemd/system/aku-uac.service; do
    n=$(basename "$u")
    systemctl stop "$n" 2>/dev/null || true
    systemctl disable "$n" 2>/dev/null || true
    rm -f "$u"
done
systemctl daemon-reload
ok "akucenter 与三个开机单元已停、已取消自启、unit 已移除"

step "处置安装目录"
if [ "$PURGE" = "1" ]; then
    [ -d "$PREFIX" ] && rm -rf "$PREFIX" || true
    ok "$PREFIX 已删除（养成数据一并清除）"
else
    ok "保留 $PREFIX（pet.json / ui.conf / sounds / 备份都在）"
    printf '  重新安装：./install.sh（会自动识别为升级并保留这些数据）\n'
fi

printf '\n  恢复原厂开机动画：%s/extras/restore-sysboot.sh\n' "$PREFIX"
printf '  冲突服务原状态记录在：%s/.pre-state\n' "$PREFIX"
