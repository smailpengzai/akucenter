"""把 deploy/ 目录推到设备 /tmp/akucenter-deploy 并执行安装。

SFTP 在这台设备上协商失败，因此走 exec 通道 + stdin 流式传输（比 base64 分块快得多）。
用法：python push.py [--no-install]
"""
import hashlib
import os
import sys

import paramiko

HOST, PORT, USER, PWD = '192.168.0.108', 22, 'root', '123456'
HERE = os.path.dirname(os.path.abspath(__file__))
REMOTE_DIR = '/tmp/akucenter-deploy'
FILES = ['akucenter', 'akucenter.service', 'install-m1.sh', 'install-m2.sh',
         'restore-sysboot.sh', 'services.json', 'README.md']
# 除二进制外全部按 LF 上传，避免 Windows CRLF 破坏脚本与 JSON。
TEXT = set(FILES) - {'akucenter'}


def run(c, cmd, timeout=120, quiet=False):
    _, o, e = c.exec_command(cmd, timeout=timeout)
    out = o.read().decode('utf-8', 'replace')
    err = e.read().decode('utf-8', 'replace')
    if not quiet:
        if out.strip():
            print(out.rstrip())
        if err.strip():
            print('--- STDERR ---\n' + err[:1500])
    return out, err


def push(c, name):
    data = open(os.path.join(HERE, name), 'rb').read()
    if name in TEXT:
        data = data.replace(b'\r\n', b'\n')
    dst = REMOTE_DIR + '/' + name
    mode = '755' if name.endswith('.sh') or name == 'akucenter' else '644'
    stdin, stdout, stderr = c.exec_command(
        'cat > %s && chmod %s %s' % (dst, mode, dst), timeout=180)
    stdin.write(data)
    stdin.flush()
    stdin.channel.shutdown_write()
    rc = stdout.channel.recv_exit_status()
    err = stderr.read().decode('utf-8', 'replace')
    if rc != 0:
        raise SystemExit('写入 %s 失败(rc=%d): %s' % (dst, rc, err))
    out, _ = run(c, 'md5sum ' + dst, quiet=True)
    remote_md5 = out.split()[0] if out.strip() else '?'
    local_md5 = hashlib.md5(data).hexdigest()
    flag = 'OK ' if remote_md5 == local_md5 else 'MISMATCH'
    print('  [%s] %-22s %8d B  %s' % (flag, name, len(data), local_md5))
    if remote_md5 != local_md5:
        raise SystemExit('上传校验失败: ' + name)


def main():
    c = paramiko.SSHClient()
    c.set_missing_host_key_policy(paramiko.AutoAddPolicy())
    c.connect(HOST, PORT, USER, PWD, timeout=10, banner_timeout=20)
    run(c, 'mkdir -p ' + REMOTE_DIR, quiet=True)
    print('== 上传 ==')
    for f in FILES:
        push(c, f)
    print('== 语法检查 ==')
    run(c, 'bash -n %s/install-m1.sh && bash -n %s/install-m2.sh && bash -n %s/restore-sysboot.sh && echo "shell syntax OK"' % (REMOTE_DIR, REMOTE_DIR, REMOTE_DIR))
    run(c, 'file %s/akucenter' % REMOTE_DIR)
    if '--install-m2' in sys.argv:
        print('== 执行 M2 部署 ==')
        run(c, 'bash %s/install-m2.sh' % REMOTE_DIR, timeout=240)
    elif '--no-install' not in sys.argv:
        print('== 执行 M1 安装 ==')
        run(c, 'bash %s/install-m1.sh' % REMOTE_DIR, timeout=180)
    c.close()


if __name__ == '__main__':
    main()
