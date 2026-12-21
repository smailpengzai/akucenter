"""生成「传到另一台机器就能测功能」的 M21-r10 测试包。

用法：python deploy/build_testkit.py

产物（dist/）：
  akucenter-m21-r10-testkit.tar.gz   传统压缩包，解压后跑 deploy.sh
  akucenter-m21-r10-testkit.run      自解压单文件，bash xxx.run 即可部署
  两者各自的 .sha256

包内容 = 已验收的 M21-r10 完整 bundle（含 install.sh / 字体 / 图标 / 音效 /
动画帧包 / 配置 / 文档）+ 三个架构二进制 + 智能 deploy.sh + 测试说明。
真机模式复用 install.sh，测试模式用虚拟画布，互不干扰。
"""
import base64
import hashlib
import io
import os
import shutil
import subprocess
import sys
import tarfile
import tempfile
from pathlib import Path

ROOT = Path(__file__).resolve().parent.parent
BUNDLE = ROOT / "deploy" / "bundle"
TESTKIT = ROOT / "deploy" / "testkit"
DIST = ROOT / "dist"
TOP = "akucenter-m21-r10-testkit"
OUT_TAR = DIST / (TOP + ".tar.gz")
OUT_RUN = DIST / (TOP + ".run")
BIN_CACHE = DIST / "testbin"
TEXT_EXT = {".sh", ".service", ".json", ".conf", ".md", ".yaml", ".txt"}
TEXT_NAME = {"VERSION", "SHA256SUMS", ".pack"}
FIXED_MTIME = 1762732800

DIST.mkdir(exist_ok=True)


def log(msg):
    print(msg, flush=True)


def cross_build(goarch, goarm, dest):
    env = os.environ.copy()
    env.update({"GOOS": "linux", "GOARCH": goarch, "CGO_ENABLED": "0"})
    if goarm:
        env["GOARM"] = goarm
    cmd = ["go", "build", "-trimpath", "-ldflags=-s -w", "-o", str(dest), "./cmd/akucenter"]
    log("  交叉编译 linux/%s%s ..." % (goarch, (" GOARM=" + goarm) if goarm else ""))
    subprocess.run(cmd, cwd=str(ROOT), env=env, check=True)


def ensure_bin(name, goarch):
    """编译结果缓存到 dist/testbin/，重跑打包不用再编译；加 --rebuild 强制重编。"""
    BIN_CACHE.mkdir(exist_ok=True)
    dest = BIN_CACHE / ("akucenter." + name)
    if dest.is_file() and dest.stat().st_size > 0 and "--rebuild" not in sys.argv:
        log("  复用缓存 bin/akucenter.%s" % name)
        return dest
    cross_build(goarch, "", dest)
    return dest


def main():
    if not BUNDLE.is_dir() or not (BUNDLE / "bin" / "akucenter").is_file():
        raise SystemExit("找不到 M21-r10 bundle：%s" % BUNDLE)
    for f in ("deploy.sh", "README-TEST.md"):
        if not (TESTKIT / f).is_file():
            raise SystemExit("找不到 %s" % (TESTKIT / f))

    with tempfile.TemporaryDirectory(prefix="aku-testkit-") as tmp:
        stage = Path(tmp) / TOP
        shutil.copytree(BUNDLE, stage)

        # 三个架构：armv7l 复用已验收的 M21-r10 ELF，另两个交叉编译（带缓存）
        log("== 准备多架构二进制 ==")
        shutil.copy2(ensure_bin("amd64", "amd64"), stage / "bin" / "akucenter.amd64")
        shutil.copy2(ensure_bin("arm64", "arm64"), stage / "bin" / "akucenter.arm64")
        for name in ("akucenter", "akucenter.amd64", "akucenter.arm64"):
            p = stage / "bin" / name
            d = p.read_bytes()[:20]
            machine = int.from_bytes(d[18:20], "little")
            log("  bin/%-20s %9d B  ELF machine=%d" % (name, p.stat().st_size, machine))
            if d[:4] != b"\x7fELF":
                raise SystemExit("二进制不是 ELF：%s" % p)

        shutil.copy2(TESTKIT / "deploy.sh", stage / "deploy.sh")
        shutil.copy2(TESTKIT / "README-TEST.md", stage / "README-TEST.md")

        # 文本统一 LF（目标机器是 Linux），再生成覆盖全包的 SHA256SUMS
        files = sorted(p for p in stage.rglob("*") if p.is_file())
        for p in files:
            if p.suffix in TEXT_EXT or p.name in TEXT_NAME:
                data = p.read_bytes().replace(b"\r\n", b"\n")
                if p.suffix in {".sh", ".service"} and not data.endswith(b"\n"):
                    data += b"\n"
                p.write_bytes(data)

        lines = []
        for p in files:
            rel = p.relative_to(stage).as_posix()
            if rel == "SHA256SUMS":
                continue
            lines.append("%s  %s\n" % (hashlib.sha256(p.read_bytes()).hexdigest(), rel))
        # 必须二进制写：Windows 文本模式会把 \n 变成 \r\n，Linux 上
        # sha256sum -c 会把 \r 当成文件名的一部分，整份清单全部校验失败。
        (stage / "SHA256SUMS").write_bytes("".join(lines).encode("utf-8"))
        log("== 生成 SHA256SUMS：%d 个文件 ==" % len(lines))

        files = sorted(p for p in stage.rglob("*") if p.is_file())

        def mode_of(rel):
            return 0o755 if (rel.endswith(".sh") or rel.startswith("bin/")) else 0o644

        if OUT_TAR.exists():
            OUT_TAR.unlink()
        with tarfile.open(OUT_TAR, "w:gz", compresslevel=6) as tf:
            for p in files:
                rel = p.relative_to(stage).as_posix()
                data = p.read_bytes()
                info = tarfile.TarInfo(TOP + "/" + rel)
                info.size = len(data)
                info.mode = mode_of(rel)
                info.mtime = FIXED_MTIME
                tf.addfile(info, io.BytesIO(data))

        tar_bytes = OUT_TAR.read_bytes()
        (DIST / (OUT_TAR.name + ".sha256")).write_bytes(
            ("%s  %s\n" % (hashlib.sha256(tar_bytes).hexdigest(), OUT_TAR.name)).encode("utf-8"))

        # 自解压单文件：header 行数固定后把 payload 起始行号回填
        header = """#!/bin/bash
# AKU Center M21-r10 · 自解压测试包（把这一个文件拷到另一台机器即可）
# 用法：bash %s [deploy.sh 的参数，例如 --mode test --port 8091]
set -e
PAYLOAD_LINE=__PAYLOAD_LINE__
SELF="$0"
TMP="$(mktemp -d "${TMPDIR:-/tmp}/akucenter-testkit.XXXXXX")"
trap 'rm -rf -- "$TMP"' EXIT
tail -n +"$PAYLOAD_LINE" "$SELF" | base64 -d | tar -xz -C "$TMP"
bash "$TMP/%s/deploy.sh" "$@"
# 必须显式退出：否则 bash 会继续把后面的 base64 payload 当命令读（退出码 127）
exit $?
""" % (OUT_RUN.name, TOP)
        payload_line = len(header.splitlines()) + 1
        header = header.replace("__PAYLOAD_LINE__", str(payload_line))
        # 定长切片，别用 textwrap.wrap：对 20MB+ 的无空白字符串会退化到极慢
        b64 = base64.b64encode(tar_bytes).decode("ascii")
        payload = "\n".join(b64[i:i + 76] for i in range(0, len(b64), 76)) + "\n"
        run_bytes = header.encode("utf-8") + payload.encode("ascii")
        OUT_RUN.write_bytes(run_bytes)
        (DIST / (OUT_RUN.name + ".sha256")).write_bytes(
            ("%s  %s\n" % (hashlib.sha256(run_bytes).hexdigest(), OUT_RUN.name)).encode("utf-8"))

        # 自检：清单必须纯 LF 且逐条哈希一致（Linux 上 sha256sum -c 才会通过）
        with tarfile.open(OUT_TAR) as tf:
            su = tf.extractfile(TOP + "/SHA256SUMS").read().decode("utf-8")
            if "\r" in su:
                raise SystemExit("SHA256SUMS 含 CR，Linux 上校验会失败")
            entries = su.strip().split("\n")
            for ln in entries:
                h, rel = ln.split("  ", 1)
                if hashlib.sha256(tf.extractfile(TOP + "/" + rel).read()).hexdigest() != h:
                    raise SystemExit("包内文件哈希不匹配：%s" % rel)
        log("")
        log("自检   : 包内 SHA256SUMS %d 条全部匹配，行尾 LF" % len(entries))
        log("包路径 : %s" % OUT_TAR)
        log("大小   : %d B (%.2f MB)" % (len(tar_bytes), len(tar_bytes) / 1048576))
        log("SHA256 : %s" % hashlib.sha256(tar_bytes).hexdigest())
        log("自解压 : %s (%d B, %.2f MB, payload 从第 %d 行开始)" %
            (OUT_RUN, len(run_bytes), len(run_bytes) / 1048576, payload_line))
        log("文件数 : %d（含 SHA256SUMS）" % len(files))


if __name__ == "__main__":
    try:
        main()
    except subprocess.CalledProcessError as e:
        sys.exit("交叉编译失败：%s" % e)
