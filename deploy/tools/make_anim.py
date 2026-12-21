"""把任意 GIF 转成 akucenter 时钟页用的紧凑帧包（AKANIM1）。

原厂 animation.gif 是 360x370 / 103 帧 / 50ms 的黑白太空人动画（1.2 MB）。
目标设备是单核 ARM A13 + 162x132 RGB565，运行时解 GIF 既吃内存又吃 CPU，
所以离线把它压成 48x48 的 8bit 亮度蒙版序列：52 帧 x 2304 B ≈ 120 KB。

M17 相对 M16 的三处改进（对应「太小太暗」）：
  1. --crop auto：先按高阈值亮像素并集裁掉原图四周的空白与边框，
     太空人主体在帧里从约 70% 涨到 80%+，等于整体放大约 1.2 倍；
  2. --size 48：帧包从 40x40 提到 48x48，屏幕占比再涨 20%；
  3. --gamma / --boost：细白线缩到小尺寸时会被 LANCZOS 平均成灰点，
     先用 gamma 曲线抬中间调、砍掉 55 以下的暗噪点，再只对「纯白核心」
     （>235）做一次低比例 3x3 膨胀叠回原图。整图膨胀会把噪点放大成
     灰方块、头盔糊成白团，这里必须挑核心。配合 anim.go 的 100% alpha，
     屏幕上看到的是接近实白的清晰线条，而不是 M16 的灰白虚线。
  4. --shift-x -20：把裁剪框左移，主体在帧内右移约 3px，离日期行的
     「周二」远一点，右下分栏看起来不挤。

帧包格式（全部小端）：
    magic[8]   "AKANIM1\0"
    uint16     width
    uint16     height
    uint16     frames
    uint16     frame_ms   （每帧停留毫秒，默认 100）
    uint8[]    frames * width * height，逐像素亮度 / alpha

时间轴按 GIF 各帧 duration 展开成 50ms tick，再按 frame_ms 采样，
所以 50ms 与 150ms 混排的原动画不会变速；循环周期取整到 frame_ms 的整数倍。

用法（M17 出厂参数就是默认值，换 GIF 直接跑即可）：
    python deploy/tools/make_anim.py <input.gif> <output.anim> \
        --crop auto --shift-x -20

复现 M16 基线（40x40 / 旧亮度）：
    python deploy/tools/make_anim.py in.gif out.anim --size 40 --crop none \
        --black 28 --gamma 1.0 --gain 1.65 --boost 0

换动画只要换输入 GIF 重新跑一次，并把产物放进 deploy/bundle/assets/。
"""
import argparse
import struct
from pathlib import Path

from PIL import Image, ImageChops, ImageFilter

MAGIC = b"AKANIM1\0"
TICK_MS = 50


def load_timeline(path, step_ms):
    """展开 GIF 时间轴，返回按 step_ms 采样后的帧图列表。"""
    gif = Image.open(path)
    n = getattr(gif, "n_frames", 1)
    ticks = []
    for i in range(n):
        gif.seek(i)
        dur = int(gif.info.get("duration") or TICK_MS)
        reps = max(1, round(dur / TICK_MS))
        # convert('RGB') 让 PIL 正确合成 disposal / 透明背景，再转灰度
        gray = gif.convert("RGB").convert("L")
        ticks.extend([gray] * reps)
    if not ticks:
        raise SystemExit("GIF 没有可解码的帧")

    per = max(1, round(step_ms / TICK_MS))
    # 周期截成 per 的整数倍，保证首尾衔接不会多出一帧或缩短一截
    total = (len(ticks) // per) * per
    frames = [ticks[k] for k in range(0, total, per)]
    return frames, total * TICK_MS


def auto_crop(frames, pad=1.06, threshold=200):
    """按高阈值亮像素并集求主体包围盒，再扩成正方形裁剪框。

    只取每 5 帧做统计就够了，103 帧全算也不过几百毫秒。
    高阈值是为了避开原图那圈暗边框与压缩噪点（低阈值 bbox 会等于整幅画布）。
    """
    u = [10 ** 9, 10 ** 9, 0, 0]
    for fr in frames[::5]:
        b = fr.point(lambda v: 255 if v > threshold else 0).getbbox()
        if not b:
            continue
        u = [min(u[0], b[0]), min(u[1], b[1]), max(u[2], b[2]), max(u[3], b[3])]
    if u[0] >= u[2]:
        return None
    W, H = frames[0].size
    cx, cy = (u[0] + u[2]) / 2, (u[1] + u[3]) / 2
    side = min(max(u[2] - u[0], u[3] - u[1]) * pad, W, H)
    half = side / 2
    l = max(0, min(W - side, cx - half))
    t = max(0, min(H - side, cy - half))
    return (int(l), int(t), int(l + side), int(t + side))


def parse_crop(text, frames):
    if text == "none":
        return None
    if text == "auto":
        return auto_crop(frames)
    parts = tuple(int(v) for v in text.split(","))
    if len(parts) != 4:
        raise SystemExit("--crop 需要 none / auto / l,t,r,b")
    return parts


def main():
    ap = argparse.ArgumentParser()
    ap.add_argument("src", help="输入 GIF")
    ap.add_argument("dst", help="输出 .anim 帧包")
    ap.add_argument("--size", type=int, default=48, help="边长（默认 48）")
    ap.add_argument("--step", type=int, default=100, help="采样间隔 ms（默认 100，即 10fps）")
    ap.add_argument("--crop", default="auto", help="裁剪：none / auto / l,t,r,b（默认 auto）")
    ap.add_argument("--shift-x", type=int, default=0, help="裁剪框水平平移（负值=主体在帧内右移）")
    ap.add_argument("--shift-y", type=int, default=0, help="裁剪框垂直平移（负值=主体在帧内下移）")
    ap.add_argument("--black", type=int, default=55, help="黑场阈值：低于它一律透明（默认 55）")
    ap.add_argument("--gamma", type=float, default=0.82, help="中间调 gamma，<1 提亮（默认 0.82）")
    ap.add_argument("--gain", type=float, default=1.22, help="整体增益（默认 1.22）")
    ap.add_argument("--boost", type=float, default=0.45, help="纯白核心 3x3 膨胀叠加比例，0=关闭")
    ap.add_argument("--core", type=int, default=235, help="参与膨胀的核心白线阈值（默认 235）")
    a = ap.parse_args()

    frames, period = load_timeline(a.src, a.step)
    crop = parse_crop(a.crop, frames)
    if crop and (a.shift_x or a.shift_y):
        W, H = frames[0].size
        w, h = crop[2] - crop[0], crop[3] - crop[1]
        l = max(0, min(W - w, crop[0] + a.shift_x))
        t = max(0, min(H - h, crop[1] + a.shift_y))
        crop = (l, t, l + w, t + h)
    lut = [min(255, int(255 * ((max(0, v - a.black) / (255 - a.black)) ** a.gamma) * a.gain))
           for v in range(256)]

    out = bytearray()
    for fr in frames:
        src = fr.crop(crop) if crop else fr
        small = src.resize((a.size, a.size), Image.Resampling.LANCZOS).point(lut)
        if a.boost > 0:
            # 只膨胀「纯白核心」，再低比例叠回去。M16 那种整图膨胀会把
            # 暗噪点也放大成灰方块、把头盔糊成一团白，这里必须挑核心。
            core = small.point(lambda v: 255 if v > a.core else 0)
            core = core.filter(ImageFilter.MaxFilter(3)).point(lambda v: int(v * a.boost))
            small = ImageChops.lighter(small, core)
        out.extend(small.tobytes())

    header = MAGIC + struct.pack("<HHHH", a.size, a.size, len(frames), a.step)
    Path(a.dst).parent.mkdir(parents=True, exist_ok=True)
    Path(a.dst).write_bytes(header + bytes(out))

    print("输入     :", a.src)
    print("输出     :", a.dst)
    print("裁剪     :", crop or "整幅（未裁剪）")
    print("尺寸     : %dx%d, %d 帧, %d ms/帧, 循环 %.2f s" % (
        a.size, a.size, len(frames), a.step, len(frames) * a.step / 1000))
    print("GIF 原周期: %.2f s（取整到采样间隔）" % (period / 1000))
    print("大小     : %d B (%.1f KB)" % (len(header) + len(out), (len(header) + len(out)) / 1024))


if __name__ == "__main__":
    main()
