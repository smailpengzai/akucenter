"""M22-r21：前端热替换。只推 index.html / music.js 到设备，不重编、不重装。

    python deploy/webpush.py                 # 推全部前端文件
    python deploy/webpush.py index.html      # 只推一个
    python deploy/webpush.py --clear         # 删掉磁盘副本，回到内嵌版本

原理：akucenter 启动时把 -www（默认 /opt/aku/akucenter/www）当覆盖层，
目录里有同名文件就优先用它，读不到再回落到二进制内嵌的那份。
所以改一行 CSS 也只是 scp 一个文件，不需要再走 25MB 的整包部署。
"""

import os
import sys

try:
    import paramiko
except ImportError:
    sys.exit("需要 paramiko：pip install paramiko")

HOST = os.environ.get("AKU_HOST", "192.168.0.108")
PORT = int(os.environ.get("AKU_PORT", "22"))
USER = os.environ.get("AKU_USER", "root")
PWD = os.environ.get("AKU_PASS", "123456")
WWW = "/opt/aku/akucenter/www"
ASSETS = os.path.join(os.path.dirname(os.path.dirname(os.path.abspath(__file__))),
                      "internal", "webserver", "assets")
ALL = ["index.html", "music.js"]


def connect():
    c = paramiko.SSHClient()
    c.set_missing_host_key_policy(paramiko.AutoAddPolicy())
    c.connect(HOST, PORT, USER, PWD, timeout=15, banner_timeout=15)
    return c


def run(c, cmd):
    _, out, err = c.exec_command(cmd, timeout=60)
    body = out.read().decode("utf-8", "replace").strip()
    rc = out.channel.recv_exit_status()
    if err.read():
        pass
    return rc, body


def main():
    args = [a for a in sys.argv[1:] if not a.startswith("--")]
    clear = "--clear" in sys.argv
    host = args[0] if args and "." in args[0] and args[0].count(".") == 3 else None
    names = args[1:] if host else args
    names = names or ([] if clear else ALL)

    c = connect()
    if clear:
        rc, _ = run(c, "rm -rf %s && echo done" % WWW)
        print("已删除 %s（回落到内嵌版本），rc=%d" % (WWW, rc))
        return

    rc, out = run(c, "mkdir -p %s && echo ok" % WWW)
    if rc != 0:
        sys.exit("建目录失败：%s" % out)
    sftp = c.open_sftp()
    for n in names:
        local = os.path.join(ASSETS, n)
        if not os.path.isfile(local):
            sys.exit("本地没有这个文件：%s" % local)
        remote = "%s/%s" % (WWW, n)
        sftp.put(local, remote)
        c.exec_command("chmod 644 %s" % remote)[1].read()
        print("推送 %-12s %7d 字节" % (n, os.path.getsize(local)))
    sftp.close()

    rc, ver = run(c, "cat /opt/aku/akucenter/VERSION 2>/dev/null")
    rc, page = run(c, "curl -s --max-time 5 http://127.0.0.1:8090/ | grep -o '<span class=\"tag\">M22-r[0-9]*' | head -1 | sed 's/.*>//'")
    rc, mjs = run(c, "curl -s --max-time 5 http://127.0.0.1:8090/assets/music.js | wc -c")
    print("设备版本 %s · 页面角标 %s · music.js %s 字节" % (ver, page, mjs))
    print("刷新浏览器即可看到变化（Go 每个请求都重新读文件，不用重启服务）")


if __name__ == "__main__":
    main()
