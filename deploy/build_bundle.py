"""把 deploy/bundle/ 打成可刷机重装的 tar.gz，并生成 SHA256SUMS。

用法：python deploy/build_bundle.py
产物：dist/akucenter-m23-r60-armv7l.tar.gz + 同名 .sha256
注意：这台设备是 Linux，包内所有脚本必须 LF；Windows 上编辑过的文本在这里统一归一化。
"""
import hashlib
import io
import os
import tarfile
from pathlib import Path

ROOT = Path(__file__).resolve().parent.parent
SRC = ROOT / "deploy" / "bundle"
DIST = ROOT / "dist"
OUT = DIST / "akucenter-m23-r60-armv7l.tar.gz"
TOP = "akucenter-m23-r60"
TEXT_EXT = {".sh", ".service", ".json", ".conf", ".md", ".yaml", ".txt"}
TEXT_NAME = {"VERSION", "SHA256SUMS", ".pack"}

DIST.mkdir(exist_ok=True)

files = sorted(p for p in SRC.rglob("*") if p.is_file())
if not files:
    raise SystemExit("deploy/bundle/ 是空的")

# 1) 归一化文本换行 + 生成 SHA256SUMS（相对包根、正斜杠）
blobs = {}
for p in files:
    rel = p.relative_to(SRC).as_posix()
    data = p.read_bytes()
    if p.suffix in TEXT_EXT or p.name in TEXT_NAME:
        data = data.replace(b"\r\n", b"\n")
        if p.suffix in {".sh", ".service"} and not data.endswith(b"\n"):
            data += b"\n"
    blobs[rel] = data

lines = []
for rel in sorted(blobs):
    if rel == "SHA256SUMS":
        continue
    lines.append("%s  %s\n" % (hashlib.sha256(blobs[rel]).hexdigest(), rel))
blobs["SHA256SUMS"] = "".join(lines).encode()

# 2) 写 tar.gz：脚本与二进制 755，其余 644；LF 已归一
if OUT.exists():
    OUT.unlink()
with tarfile.open(OUT, "w:gz", compresslevel=6) as tf:
    for rel in sorted(blobs):
        data = blobs[rel]
        info = tarfile.TarInfo(TOP + "/" + rel)
        info.size = len(data)
        info.mode = 0o755 if (rel.endswith(".sh") or rel.startswith("bin/")) else 0o644
        info.mtime = 1762732800  # 固定时间戳，保证重复打包结果一致
        tf.addfile(info, io.BytesIO(data))

raw = OUT.read_bytes()
sha = hashlib.sha256(raw).hexdigest()
(DIST / (OUT.name + ".sha256")).write_bytes(("%s  %s\n" % (sha, OUT.name)).encode("ascii"))  # LF：设备上 sha256sum -c 直接可用
print("包路径 :", OUT)
print("大小   :", len(raw), "B (%.2f MB)" % (len(raw) / 1048576))
print("SHA256 :", sha)
print("文件数 :", len(blobs), "（含 SHA256SUMS）")
for rel in sorted(blobs):
    print("  %-58s %9d B %s" % (rel, len(blobs[rel]), "755" if (rel.endswith('.sh') or rel.startswith('bin/')) else "644"))
