#!/usr/bin/env python3
"""生成页脚署名用的手写草书字体子集（含造出来的「啰」）。

为什么需要这个脚本：
    Google Fonts 那几款开源中文草书（刘建毛草 / 志莽行书 / 龙藏）只收 GB2312 的 7000 字，
    「啰」(U+5570) 在 GBK 里，字体里没有 —— 直接用会让前三个字草书、后两个字掉回
    印刷体。这里拿字体自带的「口」+「罗」拼一个字形补上 U+5570，再连同
    「决风小」一起子集化，产物只有 2KB 出头。

用法：
    pip install fonttools brotli
    # 源字体：https://github.com/google/fonts/blob/main/ofl/liujianmaocao/LiuJianMaoCao-Regular.ttf
    python deploy/tools/build_sign_font.py LiuJianMaoCao-Regular.ttf \
        internal/webserver/assets/fonts/aku-sign.woff2
"""
import sys

from fontTools.pens.transformPen import TransformPen
from fontTools.pens.ttGlyphPen import TTGlyphPen
from fontTools.misc.transform import Transform
from fontTools.ttLib import TTFont
from fontTools.subset import Subsetter, Options

TEXT = "决风小啰啰"
LUO = 0x5570
NAME = "uni5570"

# 造字比例：口旁小、靠上；「罗」占主体。合计 0.88em，两个字之间留 0.03em 的缝。
KOU_H, KOU_TOP = 0.30, 0.66
LUO_H, LUO_TOP = 0.72, 0.74
GAP = 0.03


def bbox(glyf, name):
    g = glyf[name]
    if g.numberOfContours == 0:
        raise SystemExit("源字体里没有可用轮廓：%s" % name)
    g.recalcBounds(glyf)
    return g.xMin, g.yMin, g.xMax, g.yMax


def build(src, out_woff2):
    font = TTFont(src)
    em = font["head"].unitsPerEm
    cmap = font.getBestCmap()
    for ch in TEXT:
        if ch != "啰" and ord(ch) not in cmap:
            raise SystemExit("源字体缺字：%s" % ch)
    glyf, hmtx = font["glyf"], font["hmtx"]
    gs = font.getGlyphSet()
    kou, luo = cmap[0x53E3], cmap[0x7F57]

    kb, lb = bbox(glyf, kou), bbox(glyf, luo)
    ks = KOU_H * em / (kb[3] - kb[1])
    kw = (kb[2] - kb[0]) * ks
    ls = LUO_H * em / (lb[3] - lb[1])
    lw = (lb[2] - lb[0]) * ls
    gap = GAP * em
    total = kw + gap + lw
    x = (em - total) / 2

    pen = TTGlyphPen(gs)
    gs[kou].draw(TransformPen(pen, Transform().scale(ks, ks)
                              .translate(x - kb[0] * ks, KOU_TOP * em - kb[3] * ks)))
    gs[luo].draw(TransformPen(pen, Transform().scale(ls, ls)
                              .translate(x + kw + gap - lb[0] * ls,
                                         LUO_TOP * em - lb[3] * ls)))
    glyph = pen.glyph()
    glyph.recalcBounds(glyf)

    order = font.getGlyphOrder()
    if NAME in order:
        glyf[NAME] = glyph
    else:
        font.setGlyphOrder(order + [NAME])
        glyf.glyphs[NAME] = glyph
        glyf.glyphOrder = font.getGlyphOrder()
    hmtx[NAME] = (int(total + 0.02 * em), glyph.xMin)
    for table in font["cmap"].tables:
        if table.isUnicode():
            table.cmap[LUO] = NAME

    # 子集化：只要这 5 个字，顺手丢掉 hinting 和 DSIG
    opts = Options()
    opts.hinting = False
    opts.desubroutinize = True
    opts.drop_tables += ["DSIG"]
    opts.flavor = "woff2"
    sub = Subsetter(options=opts)
    sub.populate(text=TEXT)
    sub.subset(font)
    font.flavor = "woff2"
    font.save(out_woff2)


if __name__ == "__main__":
    if len(sys.argv) != 3:
        raise SystemExit(__doc__)
    build(sys.argv[1], sys.argv[2])
    print("OK ->", sys.argv[2])
