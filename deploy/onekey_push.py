"""PC 侧一键部署：上传 tar.gz → 远程解包 → 执行包内 install.sh → 复查健康接口。

SFTP 在这台设备上协商失败，所以走 SSH exec 通道 + stdin 流式传输（与 push.py 相同）。
用法：python deploy/onekey_push.py --host 192.168.0.108 --pkg dist/xxx.tar.gz [--check]
"""
import argparse
import hashlib
import os
import sys
import time

import paramiko


def main():
    ap = argparse.ArgumentParser()
    ap.add_argument("--host", default=os.environ.get("AKU_HOST", "192.168.0.108"))
    ap.add_argument("--pkg", required=True)
    ap.add_argument("--user", default=os.environ.get("AKU_USER", "root"))
    ap.add_argument("--password", default=os.environ.get("AKU_PASS", "123456"))
    ap.add_argument("--port", type=int, default=int(os.environ.get("AKU_SSH_PORT", "22")))
    ap.add_argument("--check", action="store_true", help="只跑 install.sh --check")
    ap.add_argument("--no-install", action="store_true", help="只上传不安装")
    args = ap.parse_args()

    data = open(args.pkg, "rb").read()
    local_sha = hashlib.sha256(data).hexdigest()
    remote_pkg = "/tmp/" + os.path.basename(args.pkg)
    # tar 包内自带顶层目录，从包名推导：akucenter-mXX-armv7l.tar.gz -> akucenter-mXX
    stem = os.path.basename(args.pkg).replace("-armv7l.tar.gz", "").replace(".tar.gz", "")
    remote_dir = "/tmp/" + stem

    print("== 连接 %s@%s:%d ==" % (args.user, args.host, args.port))
    c = paramiko.SSHClient()
    c.set_missing_host_key_policy(paramiko.AutoAddPolicy())
    c.connect(args.host, args.port, args.user, args.password,
              timeout=15, banner_timeout=30)
    try:
        def run(cmd, timeout=420, quiet=False):
            _, o, e = c.exec_command(cmd, timeout=timeout)
            out = o.read().decode("utf-8", "replace")
            err = e.read().decode("utf-8", "replace")
            rc = o.channel.recv_exit_status()
            if not quiet:
                if out.strip():
                    print(out.rstrip())
                if err.strip():
                    print("[stderr]", err.rstrip()[:1200])
            return rc, out, err

        print("== 上传 %s (%d B, sha256 %s...) ==" % (remote_pkg, len(data), local_sha[:12]))
        cmd = "cat > %s && chmod 644 %s" % (remote_pkg, remote_pkg)
        stdin, stdout, stderr = c.exec_command(cmd, timeout=420)
        # 分块写，避免一次性塞满 paramiko 的通道窗口
        view = memoryview(data)
        for i in range(0, len(view), 65536):
            stdin.write(bytes(view[i:i + 65536]))
        stdin.flush()
        stdin.channel.shutdown_write()
        rc = stdout.channel.recv_exit_status()
        err = stderr.read().decode("utf-8", "replace")
        if rc != 0:
            raise SystemExit("上传失败 rc=%d: %s" % (rc, err))
        rc, out, _ = run("sha256sum %s" % remote_pkg, quiet=True)
        remote_sha = out.split()[0] if out.strip() else "?"
        if remote_sha != local_sha:
            raise SystemExit("上传后校验不一致：本地 %s / 设备 %s" % (local_sha, remote_sha))
        print("  [OK] 远端 SHA256 一致")

        print("== 解包 + 语法检查 ==")
        rc, _, _ = run("rm -rf %s && tar -xzf %s -C /tmp && "
                       "bash -n %s/install.sh && bash -n %s/uninstall.sh && "
                       "bash -n %s/rollback.sh && echo 'shell syntax OK'" %
                       (remote_dir, remote_pkg,
                        remote_dir, remote_dir, remote_dir))
        if rc != 0:
            raise SystemExit("解包或脚本语法检查失败")

        if args.no_install:
            print("== --no-install：包已在 %s，未执行安装 ==" % remote_dir)
            return

        install_cmd = "cd %s && ./install.sh%s" % (remote_dir, " --check" if args.check else "")
        print("== 执行 %s ==" % install_cmd)
        t0 = time.time()
        rc, _, _ = run(install_cmd, timeout=600)
        print("  耗时 %.1fs，退出码 %d" % (time.time() - t0, rc))
        if rc != 0:
            raise SystemExit("install.sh 失败（rc=%d），设备日志：/opt/aku/akucenter/akucenter.log" % rc)

        if args.check:
            print("== 体检完成，系统未改动 ==")
            return

        print("== 复查 ==")
        rc, out, _ = run("systemctl is-enabled akucenter; systemctl is-active akucenter; "
                         "curl -s --max-time 6 http://127.0.0.1:80/api/health; echo; "
                         "md5sum /opt/aku/akucenter/akucenter", quiet=True)
        print(out.rstrip())
        print("\n== 完成 ==")
        print("  控制台: http://%s/" % args.host)
        print("  日志  : ssh %s@%s 'tail -50 /opt/aku/akucenter/akucenter.log'" % (args.user, args.host))
    finally:
        c.close()


if __name__ == "__main__":
    try:
        main()
    except KeyboardInterrupt:
        sys.exit(130)
