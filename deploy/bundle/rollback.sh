#!/bin/bash
# ============================================================
# 回滚到 install.sh 安装前的状态
#   ./rollback.sh                     用最近一份自动备份
#   ./rollback.sh --backup FILE      指定备份 tar.gz
#   ./rollback.sh --list             只列出可回滚的备份
#   ./rollback.sh --prefix DIR       安装目录不是默认值时指定
# ============================================================
set -u
PREFIX=/opt/aku/akucenter
BACKUP=""
LIST_ONLY=0
SVC=/etc/systemd/system/akucenter.service
UNIT_NAME=akucenter.service

step() { printf '\n== %s ==\n' "$*"; }
ok()   { printf '  [OK] %s\n' "$*"; }
die()  { printf '  [X]  %s\n' "$*" >&2; exit 1; }

while [ $# -gt 0 ]; do
    case "$1" in
        --backup)  BACKUP="$2"; shift 2 ;;
        --prefix)  PREFIX="$2"; shift 2 ;;
        --list)    LIST_ONLY=1; shift ;;
        -h|--help) sed -n '2,12p' "$0" | sed 's/^# \{0,1\}//'; exit 0 ;;
        *)         die "未知参数：$1" ;;
    esac
done

[ "$(id -u)" = "0" ] || die "需要 root 权限"
BACKUP_PARENT=$(dirname "$PREFIX")

step "可回滚备份"
ls -1t "$BACKUP_PARENT"/akucenter.pre-install-*.tar.gz 2>/dev/null | while read -r f; do
    printf '  %s  %s\n' "$(du -h "$f" | cut -f1)" "$f"
done
if [ "$LIST_ONLY" = "1" ]; then exit 0; fi

if [ -z "$BACKUP" ]; then
    BACKUP=$(ls -1t "$BACKUP_PARENT"/akucenter.pre-install-*.tar.gz 2>/dev/null | head -1 || true)
fi
[ -n "$BACKUP" ] && [ -f "$BACKUP" ] || die "找不到备份，无法回滚（全新安装无旧版本）"
ok "使用备份：$BACKUP"

STATE="$PREFIX/.pre-state"
BOOT_BEFORE=$(grep '^BOOT_BEFORE=' "$STATE" 2>/dev/null | cut -d= -f2 || echo "disabled")
PORT=$(grep '^PORT=' "$STATE" 2>/dev/null | cut -d= -f2 || echo 80)

step "回滚"
systemctl stop "$UNIT_NAME" 2>/dev/null || true
# M20-r3 新增的三个单元属于新版本，回滚时一并撤掉
for u in /etc/systemd/system/aku-boot-anim.service \
         /etc/systemd/system/aku-boot-hw.service \
         /etc/systemd/system/aku-uac.service; do
    n=$(basename "$u")
    systemctl stop "$n" 2>/dev/null || true
    systemctl disable "$n" 2>/dev/null || true
    rm -f "$u"
done
tar -xzf "$BACKUP" -C "$PREFIX" || die "解包失败"
if [ -f "$PREFIX/.unit.pre" ]; then
    install -m 644 "$PREFIX/.unit.pre" "$SVC" || die "恢复旧 unit 失败"
    ok "旧 systemd unit 已恢复"
else
    rm -f "$SVC"
    ok "安装前无 unit，已移除"
fi
systemctl daemon-reload
case "$BOOT_BEFORE" in
    enabled) systemctl enable "$UNIT_NAME" 2>/dev/null || true ;;
    *)       systemctl disable "$UNIT_NAME" 2>/dev/null || true ;;
esac
systemctl start "$UNIT_NAME" 2>/dev/null || true
sleep 2
ACT=$(systemctl is-active "$UNIT_NAME" 2>/dev/null || true)
if [ "$ACT" = "active" ]; then
    H=$(curl -s --max-time 5 "http://127.0.0.1:$PORT/api/health" 2>/dev/null || true)
    [ -n "$H" ] && ok "回滚后服务正常：$ACT" || die "回滚后 /api/health 无响应"
else
    die "回滚后服务未启动（$ACT），日志：$PREFIX/akucenter.log"
fi
printf '\n  已回到安装前版本。开机自启=%s\n' "$(systemctl is-enabled "$UNIT_NAME" 2>/dev/null || true)"
printf '  日志：%s/akucenter.log\n' "$PREFIX"
