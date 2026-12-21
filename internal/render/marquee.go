package render

import (
	"image"
	"image/color"
	"math"

	"akucenter/internal/fb"
)

// marquee.go —— M21-r27：超宽文字的滚动显示。
//
// 背景：音乐页的「歌手 · 专辑」简介行和歌词行原来是「缩字号 + 硬截断」。
// 中文短句还行，英文长句（Take Me To The Heart 的歌词、
// Michael Learns To Rock · Take Me to Your Heart 这类简介）缩到 8pt 仍然放不下，
// 尾部直接被裁掉 —— 用户看到的就是「信息显示不全」。
//
// 现在整行放得下就居中静态，放不下就滚动，两种节奏：
//   - 循环滚动（loop）：简介这类一直在显示的信息，滚到末尾接第二份，首尾相接；
//   - 滚到位就停（step）：歌词一句一句来，滚到「整句都露出来」就停住，
//     让用户有完整读一遍的时间，而不是刚看全就从左边溜走。
//
// 裁剪的实现要点：先把窗口区域从画布截下来（此时画布刚 CopyFrom 过静态底图，
// 是干净背景），在截图上按偏移绘制，再贴回画布。
//   - 不能直接往画布上画再擦边：字形有抗锯齿，硬擦会留下半截像素；
//   - 不能画到透明小图上再合成：字体绘制会丢掉 alpha（写成 col×覆盖率 的不透明色），
//     贴回去就是一圈暗边；
//   - 先截背景再画，混合的就是真实底色，边缘干净。

const (
	marqueeGapPx  = 24 // 循环时两段文字之间的空隙
	marqueeFadePx = 6  // 窗口两端淡出宽度
	// 速度按「整行默认 marqueeTraverseSec 秒走完一遍」自适应，再夹到上下限：
	// 太慢长句读不完，太快眼睛跟不上。上层可传不同 traverseSec 区分重要程度。
	marqueeMinSpeedPx = 26.0
	marqueeMaxSpeedPx = 64.0
)

// marqueeOpt 描述一次滚动绘制：开关、节奏、起点相位。
type marqueeOpt struct {
	animate     bool    // false（暂停/待机）→ 静态，不滚动
	traverseSec float64 // 参考时长：整行文字走完一遍大概多久
	holdSec     float64 // >0 → 滚到整句露完就停住（歌词）；=0 → 首尾相接循环（简介）
	phaseSec    float64 // 这段文字已经展示了多少秒；负数按 0
}

// marqueeGeom 是「循环滚动」的纯几何计算（可单测）。
// phaseSec 是这段文字开始展示后过了多少秒，不是墙钟时间 ——
// 否则新的一句一上来就停在半中间，开头永远看不到。
func marqueeGeom(phaseSec float64, textW, avail int, traverseSec float64) (off, span int) {
	if traverseSec <= 0 {
		traverseSec = 6
	}
	speed := marqueeSpeed(textW, traverseSec)
	span = textW + marqueeGapPx
	if min := avail + marqueeGapPx; span < min {
		span = min
	}
	if phaseSec < 0 {
		phaseSec = 0
	}
	cycle := float64(span) / speed
	if cycle < 0.001 {
		cycle = 0.001
	}
	off = int(math.Mod(phaseSec, cycle) * speed)
	if off < 0 || off > span {
		off = 0
	}
	return off, span
}

// marqueeStep 是「滚到位就停」的偏移：把溢出的那一段滚完（整句都露出来）
// 就停在末尾，不再继续往前滚 —— 歌词需要这个静止窗口才能读完。
func marqueeStep(phaseSec float64, textW, avail int, traverseSec float64) int {
	over := textW - avail
	if over <= 0 {
		return 0
	}
	if phaseSec < 0 {
		phaseSec = 0
	}
	speed := marqueeSpeed(over, traverseSec)
	off := int(phaseSec * speed)
	if off > over {
		off = over
	}
	return off
}

// marqueeSpeed 把「走完 dist 需要 traverseSec 秒」换算成像素/秒，并夹在上下限内。
func marqueeSpeed(dist int, traverseSec float64) float64 {
	if traverseSec <= 0 {
		traverseSec = 6
	}
	speed := float64(dist) / traverseSec
	if speed < marqueeMinSpeedPx {
		speed = marqueeMinSpeedPx
	}
	if speed > marqueeMaxSpeedPx {
		speed = marqueeMaxSpeedPx
	}
	return speed
}

// drawScrollText 在水平窗口 [x0, x1] 内绘制一行文字：
//   - 整行放得下 → 居中静态；放不下且 animate=false（暂停）→ 从第一个字左对齐；
//   - 放不下且 animate=true → 按 opt 的节奏滚动。
func (r *Renderer) drawScrollText(c *fb.Canvas, x0, x1, baseline, size int, s string,
	col color.RGBA, p palette, weight int, opt marqueeOpt) {
	if s == "" || x1 <= x0 || size <= 0 {
		return
	}
	b := c.Img.Bounds()
	if x0 < b.Min.X {
		x0 = b.Min.X
	}
	if x1 > b.Max.X-1 {
		x1 = b.Max.X - 1
	}
	if x1 <= x0 {
		return
	}
	avail := x1 - x0
	w := r.CN.Width(size, s)

	// 静态路径：短句居中，跟原来的观感一致。
	if w <= avail || !opt.animate {
		x := x0 + (avail-w)/2
		if w > avail {
			x = x0 // 暂停时长句从左对齐显示开头，居中会把首尾一起切掉
		}
		if x < x0 {
			x = x0
		}
		r.cn(c.Img, x, baseline, size, s, col, p, weight)
		return
	}

	span := 0
	off := 0
	if opt.holdSec > 0 {
		off = marqueeStep(opt.phaseSec, w, avail, opt.traverseSec)
		span = w + marqueeGapPx
		if span < avail+marqueeGapPx {
			span = avail + marqueeGapPx
		}
	} else {
		off, span = marqueeGeom(opt.phaseSec, w, avail, opt.traverseSec)
	}

	// 窗口的纵向范围：覆盖上伸部与下伸部，避免把 g/y 的尾部切掉。
	top := baseline - size - 1
	height := size*2 + 2
	if top < b.Min.Y {
		top = b.Min.Y
	}
	if top+height > b.Max.Y {
		height = b.Max.Y - top
	}
	if height <= 0 {
		return
	}
	bw := avail + 1

	bg, work := r.marqueeBuffers(bw, height)
	// 1) 截背景（画布此刻是干净底图）
	for y := 0; y < height; y++ {
		drow := (top+y)*c.Img.Stride + x0*4
		copy(bg.Pix[y*bg.Stride:y*bg.Stride+bw*4], c.Img.Pix[drow:drow+bw*4])
	}
	// 2) 在 work 上按偏移绘制（work 的左右边界天然完成裁剪）
	copy(work.Pix, bg.Pix)
	if !p.bold {
		weight = 0
	}
	shift := baseline - top
	copies := 1
	if opt.holdSec <= 0 {
		copies = 2 // 循环模式：第二份接着第一份，形成无缝跑马灯
	}
	for i := 0; i < copies; i++ {
		x := -off + i*span
		if x > avail {
			break
		}
		r.CN.DrawBold(work, x, shift, size, s, col, weight)
	}
	// 3) 贴回：中间整段替换，两端按比例与背景混合出淡出效果。
	// 淡出只在「这一侧确实还有被截断的文字」时生效：文字从窗口左端开始时
	// 左侧不该虚化（否则第一个字总是发灰），滚到整句露完时右侧也不该虚化。
	leftFade := marqueeFadePx
	if off <= 0 {
		leftFade = 0
	}
	rightFade := marqueeFadePx
	if off+w <= avail {
		rightFade = 0
	}
	dp, dstride := c.Img.Pix, c.Img.Stride
	for y := 0; y < height; y++ {
		drow := (top+y)*dstride + x0*4
		wrow := y * work.Stride
		brow := y * bg.Stride
		for x := 0; x < bw; x++ {
			f := 256
			if leftFade > 0 && x < leftFade {
				f = x * 256 / leftFade
			}
			if rem := bw - 1 - x; rightFade > 0 && rem < rightFade {
				if f2 := rem * 256 / rightFade; f2 < f {
					f = f2
				}
			}
			di := drow + x*4
			wi := wrow + x*4
			if f >= 256 {
				dp[di] = work.Pix[wi]
				dp[di+1] = work.Pix[wi+1]
				dp[di+2] = work.Pix[wi+2]
				dp[di+3] = 255
				continue
			}
			inv := 256 - f
			dp[di] = uint8((int(work.Pix[wi])*f + int(bg.Pix[brow+x*4])*inv) >> 8)
			dp[di+1] = uint8((int(work.Pix[wi+1])*f + int(bg.Pix[brow+x*4+1])*inv) >> 8)
			dp[di+2] = uint8((int(work.Pix[wi+2])*f + int(bg.Pix[brow+x*4+2])*inv) >> 8)
			dp[di+3] = 255
		}
	}
}

// marqueeBuffers 复用离屏位图。单核 ARM 上每帧给三条跑马灯各分配一次 13KB，
// GC 压力会明显增加，这里按尺寸缓存（窗口宽度固定、字号只有几种，实际 2~3 份）。
func (r *Renderer) marqueeBuffers(w, h int) (bg, work *image.RGBA) {
	key := [2]int{w, h}
	r.mqMu.Lock()
	defer r.mqMu.Unlock()
	if r.mqBufs == nil {
		r.mqBufs = make(map[[2]int]*marqueeBuf, 4)
	}
	if bufs, ok := r.mqBufs[key]; ok {
		return bufs.bg, bufs.work
	}
	bufs := &marqueeBuf{
		bg:   image.NewRGBA(image.Rect(0, 0, w, h)),
		work: image.NewRGBA(image.Rect(0, 0, w, h)),
	}
	r.mqBufs[key] = bufs
	return bufs.bg, bufs.work
}
