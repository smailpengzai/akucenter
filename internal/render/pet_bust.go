package render

// 半身（bust）构图：把镜头推近，头顶到大腿占满 162×132。
//
// 为什么必须换构图，而不是继续调参数：
// 上一版为了塞下「全身」，人物被压到 4 头身 —— 132px 高的屏上，
// 脸只剩 21px、眼睛 6px，这个尺寸画不出任何五官结构，怎么调都是一团糊。
// 参考图（PJSK 立绘）好看的根本原因是头占了画面高度的一大块。
// 所以这一版保持真实的人体比例（约 6 头身），只把镜头推到半身：
// 脸高 35px、眼睛 11px，单是眼睛就从 6px 变成 11px，细节量翻倍。
//
// 画法上刻意走「像素画」而不是「缩小的插画」：
// 大片区域逐行/逐列填充（轮廓干净、没有椭圆叠出来的台阶），
// 颜色只用有限几阶，靠形状和明暗层次而不是靠渐变和半透明堆细节。

import (
	"image/color"
	"math"
	"time"

	"akucenter/internal/fb"
	"akucenter/internal/pet"
)

type bustRig struct {
	// 头
	headCY, faceRX, faceRY float64
	hairRX, hairRY         float64
	eyeDY, eyeDX, eyeK     float64
	mouthDY, browDY        float64
	// 颈
	neckY0, neckY1, neckHW float64
	// 躯干
	shoulderY, shoulderHW float64
	chestY, chestHW       float64
	waistY, waistHW       float64
	hipY, hipHW           float64
	// 裙 / 腿
	skirtTopY, skirtBotY, skirtBotHW float64
	legTop, legBot, legHW, legGap    float64
	sockTop                          float64
	// 手臂
	armW, shoulderX, handY float64
	// 双马尾
	tailRootDX, tailRootY, tailBulge, tailBotY, tailW float64
	// 道具
	propScale, propDY float64
}

// rigBustReal：半身立绘（头顶 → 大腿中段）。这是"真实"那一版。
var rigBustReal = bustRig{
	headCY: 34.5, faceRX: 11.4, faceRY: 15.4,
	hairRX: 14.8, hairRY: 17.6,
	eyeDY: 3.3, eyeDX: 5.9, eyeK: 0.355, mouthDY: 10.4, browDY: -5.0,

	neckY0: 49.6, neckY1: 58.0, neckHW: 2.9,

	shoulderY: 58.6, shoulderHW: 15.8,
	chestY: 68.5, chestHW: 14.0,
	waistY: 80.0, waistHW: 10.6,
	hipY: 85.0, hipHW: 12.4,

	skirtTopY: 77.4, skirtBotY: 93.6, skirtBotHW: 19.8,
	legTop: 93.6, legBot: 114.0, legHW: 3.7, legGap: 5.0, sockTop: 105.4,

	armW: 2.6, shoulderX: 14.6, handY: 90.0,

	tailRootDX: 11.0, tailRootY: 30.0, tailBulge: 22.0, tailBotY: 112.0, tailW: 6.2,

	propScale: 1.06, propDY: -15.0,
}

// rigBustSemi：比"真实"再退半步，露出膝盖以下，头略小。
var rigBustSemi = bustRig{
	headCY: 30.0, faceRX: 10.4, faceRY: 13.8,
	hairRX: 13.4, hairRY: 16.0,
	eyeDY: 3.0, eyeDX: 5.3, eyeK: 0.325, mouthDY: 9.4, browDY: -4.6,

	neckY0: 43.4, neckY1: 51.4, neckHW: 2.6,

	shoulderY: 52.0, shoulderHW: 14.2,
	chestY: 61.0, chestHW: 12.6,
	waistY: 71.6, waistHW: 9.4,
	hipY: 76.4, hipHW: 11.2,

	skirtTopY: 69.2, skirtBotY: 87.6, skirtBotHW: 17.8,
	legTop: 87.6, legBot: 114.0, legHW: 3.3, legGap: 4.6, sockTop: 102.0,

	armW: 2.4, shoulderX: 13.2, handY: 82.0,

	tailRootDX: 9.8, tailRootY: 26.0, tailBulge: 16.0, tailBotY: 102.0, tailW: 4.8,

	propScale: 0.98, propDY: -15.0,
}

// bustTail 是马尾中心线：扎点在头顶侧后方，先向外上扬起，
// 再贴着肩外侧垂到胯下。参考图的双马尾是「先翘后垂」，
// 直接画一条下垂的弧会读成两根挂在耳边的绳子。
func bustTail(g bustRig, side, sway float64) func(u float64) (float64, float64) {
	const cx = 81.0
	x0, y0 := cx+side*g.tailRootDX, g.tailRootY
	x1, y1 := cx+side*(g.tailRootDX+g.tailBulge*0.52), g.tailRootY-7.5
	x2, y2 := cx+side*(g.tailRootDX+g.tailBulge), g.tailRootY+(g.tailBotY-g.tailRootY)*0.42
	x3, y3 := cx+side*(g.tailRootDX+g.tailBulge*0.80), g.tailBotY
	return func(u float64) (float64, float64) {
		w := 1 - u
		mx := w*w*w*x0 + 3*w*w*u*x1 + 3*w*u*u*x2 + u*u*u*x3
		my := w*w*w*y0 + 3*w*w*u*y1 + 3*w*u*u*y2 + u*u*u*y3
		return mx + side*sway*u*u, my
	}
}

// bustTailW：根部 34% 粗 → 30% 处最粗 → 发梢收到 10%。
func bustTailW(g bustRig, u float64) float64 {
	if u < 0.30 {
		return g.tailW * (0.34 + 0.66*u/0.30)
	}
	v := (u - 0.30) / 0.70
	return g.tailW * (0.10 + 0.90*(1-math.Pow(v, 1.7)))
}

func (r *Renderer) drawFigureBust(c *fb.Canvas, now time.Time, v pet.View, g bustRig) {
	const cx = 81.0
	t := float64(now.UnixMilli()) / 1000.0
	sp := specOf(v.Emote)
	m := motionOf(v, now, t)

	// 人物占满整屏，动作幅度按 0.55 收：全身版 5px 的弹跳放到半身版上，
	// 头顶会直接撞出画面。
	tr := petXform{
		dx: (m.dx + m.tilt*0.55) * 0.55, dy: m.dy * 0.55,
		sx: 1 + (m.sx-1)*0.55, sy: 1 + (m.sy-1)*0.55,
	}
	X, Y := tr.X, tr.Y
	s := math.Sqrt(tr.sx * tr.sy)

	// 线宽下限 1px：0.9px 的线在 162px 的屏上会被冲成一道灰雾。
	pen := func(w float64) float64 {
		if q := w * s; q >= 1 {
			return q
		}
		return 1
	}
	disc := func(x, y, rad float64, col color.RGBA) { c.Disc(X(x), Y(y), rad*s, col) }
	ell := func(x, y, rx, ry float64, col color.RGBA) { c.Ellipse(X(x), Y(y), rx*s, ry*s, col) }
	line := func(x0, y0, x1, y1, w float64, col color.RGBA) {
		c.Line(X(x0), Y(y0), X(x1), Y(y1), pen(w), col)
	}
	ring := func(x, y, rad, w float64, col color.RGBA) { c.Ring(X(x), Y(y), rad*s, pen(w), col) }
	rr := func(x0, y0, x1, y1, rad float64, col color.RGBA) {
		c.RoundRect(X(x0), Y(y0), X(x1), Y(y1), rad*s, col)
	}

	// ---------- 后发 ----------
	// 逐行横向填充，而不是叠一串椭圆：椭圆叠出来的轮廓会在每层交界
	// 露出台阶，看起来像鱼鳞（M10 的马尾就吃过这个亏）。
	bt := g.headCY - g.hairRY*0.94
	bb := g.hipY + 7
	for yy := bt; yy <= bb; yy += 1.0 {
		u := (yy - bt) / (bb - bt)
		var hw float64
		switch {
		case u < 0.16:
			hw = g.hairRX * (0.44 + 0.56*math.Sqrt(u/0.16))
		case u < 0.88:
			hw = g.hairRX * (1.0 - 0.13*(u-0.16)/0.72)
		default:
			hw = g.hairRX * 0.87
		}
		line(cx-hw, yy, cx+hw, yy, 1.05, petCol.hair)
	}
	// 背光面：从头侧以下把后发两侧压暗，中间留亮，头发才有圆柱体积。
	shTop := g.headCY + g.faceRY*0.45
	for yy := shTop; yy <= bb; yy += 1.0 {
		u := (yy - shTop) / (bb - shTop)
		hw := g.hairRX * (0.93 - 0.11*u)
		line(cx-hw, yy, cx-hw*0.66, yy, 1.05, petCol.hair2)
		line(cx+hw*0.66, yy, cx+hw, yy, 1.05, petCol.hair2)
	}
	// 后发上的发丝：两条细竖线，位于马尾内侧那段露出来的后发上。
	for _, side := range []float64{-1, 1} {
		for _, off := range []float64{0.74, 0.86} {
			line(cx+side*g.hairRX*off, shTop+2, cx+side*g.hairRX*(off-0.05), bb-4,
				0.9, alpha(petCol.hairHi, 95))
		}
	}

	// ---------- 双马尾 ----------
	sway := 2.2*math.Sin(t*1.35) + 0.9*math.Sin(t*0.77+1.1)
	for _, side := range []float64{-1, 1} {
		bez := bustTail(g, side, sway)
		// 46 个圆盘、平均间距 2.6px，最大半径 7.6 —— 足够重叠，
		// 发梢不会像 M10 那样断成一串虚点。
		const n = 46
		for i := 0; i <= n; i++ {
			u := float64(i) / n
			bx, by := bez(u)
			disc(bx, by, bustTailW(g, u), petCol.hair)
		}
		// 发丝：三条贯穿整条马尾的纵向纹理。只有「整体明暗」的话，
		// 马尾读起来是一根光滑的管子；补上发丝才有「一把头发」的层次。
		for _, fb := range []struct {
			off float64
			a   uint8
			col color.RGBA
		}{
			{-0.70, 150, petCol.hair2},
			{-0.14, 105, petCol.hair2},
			{0.60, 150, petCol.hairHi},
		} {
			for i := 0; i < 22; i++ {
				u0 := 0.05 + 0.88*float64(i)/22
				ax, ay := bez(u0)
				bx, by := bez(u0 + 0.045)
				wa := side * bustTailW(g, u0) * fb.off
				wb := side * bustTailW(g, u0+0.045) * fb.off
				line(ax+wa, ay, bx+wb, by, 1.0, alpha(fb.col, fb.a))
			}
		}
		// 高光斑：在 u≈0.2 的弯折处点两片亮斑。立绘里头发最亮的地方
		// 永远是受光的凸起处，没有这块亮斑，整条马尾的明度是平的。
		for _, hp := range []struct{ u, off, r, a float64 }{
			{0.19, 0.30, 0.44, 165}, {0.34, 0.52, 0.30, 130},
		} {
			hx, hy := bez(hp.u)
			disc(hx+side*bustTailW(g, hp.u)*hp.off, hy-1.0,
				bustTailW(g, hp.u)*hp.r, alpha(petCol.hairHi, uint8(hp.a)))
		}
		// 扎点：一个发圈，不然马尾像直接从头顶长出来。
		disc(cx+side*(g.tailRootDX-0.4), g.tailRootY+0.8, g.tailW*0.42, petCol.outline)
		ring(cx+side*(g.tailRootDX-0.4), g.tailRootY+0.8, g.tailW*0.42, 0.9,
			alpha(petCol.pink, 230))
		// 发梢：三缕错开的发丝，末端才不是齐刷刷的一刀切。
		ex, ey := bez(1)
		for j := 0; j < 3; j++ {
			off := (float64(j) - 1) * g.tailW * 0.40 * side
			ln := g.tailW*0.9 + float64(2-j)*g.tailW*0.42
			line(ex+off*0.30, ey-g.tailW*1.3, ex+off, ey+ln, 1.7-float64(j)*0.35, petCol.hair)
		}
	}

	// ---------- 腿 ----------
	// 腿上的横带一律用矩形画。用 Line 画「很粗很短的线」时，两端各带
	// 一个半径 = 线宽/2 的半圆帽，一条 8px 宽的袜口会被撑成一个直径 8px
	// 的圆盘，把整条腿盖成青绿色（M12 第一版就是这样）。
	for _, side := range []float64{-1, 1} {
		lx := cx + side*g.legGap
		line(lx, g.legTop-3, lx, g.sockTop, g.legHW*2, petCol.shell)
		line(lx, g.sockTop, lx, g.legBot-3.4, g.legHW*2, petCol.sock)
		// 袜口那道青绿：过膝袜的识别点
		rr(lx-g.legHW*1.06, g.sockTop-0.7, lx+g.legHW*1.06, g.sockTop+0.3, 0.3, petCol.mint)
		// 短靴：靴筒 + 靴口一道青绿
		rr(lx-g.legHW*1.30, g.legBot-4.2, lx+g.legHW*1.30, g.legBot+0.8, 1.4, petCol.boot)
		rr(lx-g.legHW*1.30, g.legBot-4.2, lx+g.legHW*1.30, g.legBot-3.5, 0.3,
			alpha(petCol.mint, 220))
	}

	// ---------- 手臂 ----------
	// 初音的上衣是无袖的，所以整条手臂都是皮肤色。原先上半段画成白袖，
	// 和衬衫同色，看上去就成了两根「断在肩膀上的白棍」。
	raise := v.Emote == "greet" || v.Emote == "excited" || v.Emote == "levelup" ||
		v.Emote == "spin" || v.Emote == "dance" || v.Emote == "sing" ||
		v.Emote == "sparkle" || v.Emote == "happy" || v.Emote == "wink"
	wave := math.Sin(t*2*math.Pi/0.85) * 1.8
	handY := g.handY - m.arm*0.8
	handX := g.shoulderHW + 3.6
	if raise {
		handY = g.shoulderY + (g.handY-g.shoulderY)*0.42
		handX = g.shoulderHW + 6.6
	}
	for _, side := range []float64{-1, 1} {
		sx := cx + side*g.shoulderX
		wx := cx + side*handX
		wy := handY
		if raise && side > 0 {
			wy += wave * 0.4
		}
		ex, ey := (sx+wx)*0.5, (g.shoulderY+wy)*0.5
		// 上臂略粗、前臂略细，中间转折一下才有肘部
		line(sx, g.shoulderY+1.0, ex, ey, g.armW*2.05, petCol.shell)
		line(ex, ey, wx, wy-2.0, g.armW*1.72, petCol.shell)
		// 靠内侧压一道暗边，手臂才是圆柱
		line(sx-side*g.armW*0.62, g.shoulderY+2.2, wx-side*g.armW*0.55, wy-2.6,
			g.armW*0.5, alpha(petCol.shell2, 165))
		// 手：比手臂粗一点点的椭圆
		disc(wx, wy, g.armW*1.06, petCol.shell)
		ring(wx, wy, g.armW*1.06, 0.6, alpha(petCol.shell2, 210))
	}
	if raise && math.Mod(t, 4) < 2 {
		c.Star(X(cx+handX+4), Y(handY-6), 2.0*s, alpha(petCol.gold, 190))
	}

	// ---------- 躯干 ----------
	torsoHW := func(u float64) float64 {
		if u < 0.40 {
			return g.shoulderHW + (g.chestHW-g.shoulderHW)*u/0.40
		}
		return g.chestHW + (g.waistHW-g.chestHW)*(u-0.40)/0.60
	}
	torso := func(inflate float64, col color.RGBA) {
		const n = 12
		for i := 0; i < n; i++ {
			u0 := float64(i) / n
			u1 := float64(i+1) / n
			y0 := g.shoulderY + (g.waistY-g.shoulderY)*u0
			y1 := g.shoulderY + (g.waistY-g.shoulderY)*u1 + 0.8
			rr(cx-torsoHW(u0)-inflate, y0, cx+torsoHW(u0)+inflate, y1, 2.6, col)
		}
	}
	torso(1.0, alpha(petCol.outline, 210))
	torso(0, petCol.outfit)
	// 右侧压一道衬衫阴影：光从左上来，另一边不能和正面一样白。
	for i := 0; i < 12; i++ {
		u0 := float64(i) / 12
		u1 := float64(i+1) / 12
		y0 := g.shoulderY + (g.waistY-g.shoulderY)*u0
		y1 := g.shoulderY + (g.waistY-g.shoulderY)*u1 + 0.6
		hw := torsoHW(u0)
		rr(cx+hw*0.46, y0, cx+hw, y1, 1.2, alpha(petCol.shirt2, 190))
	}

	// 腰线：衬衫下摆压在裙腰上，一道横向阴影把上身「收」进去
	line(cx-g.waistHW*0.90, g.waistY-1.0, cx+g.waistHW*0.90, g.waistY-1.0, 1.1,
		alpha(petCol.shirt2, 210))

	// 领口 + 领带（初音的白衬衫 + 青绿细领带）
	vw := g.chestHW * 0.50
	line(cx-vw, g.shoulderY+0.6, cx, g.shoulderY+vw*1.15, 2.4, petCol.outfit)
	line(cx+vw, g.shoulderY+0.6, cx, g.shoulderY+vw*1.15, 2.4, petCol.outfit)
	line(cx-vw*0.92, g.shoulderY+1.6, cx, g.shoulderY+vw*0.94, 0.9, alpha(petCol.shirt2, 220))
	line(cx+vw*0.92, g.shoulderY+1.6, cx, g.shoulderY+vw*0.94, 0.9, alpha(petCol.shirt2, 220))
	disc(cx, g.shoulderY+vw*1.05, 1.8, petCol.mint2)
	line(cx, g.shoulderY+vw*1.10, cx-1.7, g.chestY+3.6, 2.6, petCol.mint)
	line(cx, g.shoulderY+vw*1.10, cx+1.7, g.chestY+3.6, 2.6, petCol.mint)
	line(cx-1.2, g.shoulderY+vw*1.30, cx-0.6, g.chestY+2.4, 0.8, petCol.mint2)

	// ---------- 裙子 ----------
	skTop, skBot := g.skirtTopY, g.skirtBotY
	const nn = 10
	skHW := func(u float64) float64 {
		// 上段收得慢、下段张得快：A 字裙的侧边是一条外凸曲线，直线会成梯形黑板
		return g.waistHW + (g.skirtBotHW-g.waistHW)*math.Pow(u, 0.78)
	}
	for i := 0; i < nn; i++ {
		u0, u1 := float64(i)/nn, float64(i+1)/nn
		y0 := skTop + (skBot-skTop)*u0
		y1 := skTop + (skBot-skTop)*u1 + 0.8
		rr(cx-skHW(u0)-1.2, y0, cx+skHW(u0)+1.2, y1, 1.6, petCol.outline)
	}
	for i := 0; i < nn; i++ {
		u0, u1 := float64(i)/nn, float64(i+1)/nn
		y0 := skTop + (skBot-skTop)*u0
		y1 := skTop + (skBot-skTop)*u1 + 0.8
		hw := skHW(u0)
		rr(cx-hw, y0, cx+hw, y1, 1.4, petCol.outfit2)
		// 右侧压暗：裙子也是一圈圆柱，平涂会像一块黑板
		rr(cx+hw*0.50, y0, cx+hw, y1, 1.2, alpha(petCol.outline, 105))
		// 左侧提亮：受光面
		line(cx-hw*0.92, y0+0.4, cx-hw*0.72, y1, 1.1, alpha(petCol.sleeve, 190))
	}
	// 褶线：从腰放射到裙摆，等宽竖线会读成一条直筒。
	for x := -g.waistHW + 1.1; x < g.waistHW-0.4; x += 2.1 {
		line(cx+x, skTop+1.4, cx+x*g.skirtBotHW/g.waistHW, skBot-1.6, 0.95,
			alpha(petCol.sleeve, 185))
	}
	// 腰头 + 裙摆收边
	line(cx-g.waistHW, skTop+0.6, cx+g.waistHW, skTop+0.6, 1.4, petCol.mint)
	line(cx-g.skirtBotHW+0.5, skBot-0.9, cx+g.skirtBotHW-0.5, skBot-0.9, 1.1,
		alpha(petCol.sleeve, 230))

	// ---------- 脖子 ----------
	rr(cx-g.neckHW, g.neckY0, cx+g.neckHW, g.neckY1, 1.4, petCol.shell)
	// 下巴投影 + 脖子下半段压暗：脖子和脸同色，不压一道就会读成一整块。
	rr(cx-g.neckHW, g.neckY0, cx+g.neckHW, g.neckY0+2.6, 1.2,
		alpha(petCol.shell2, 240))
	rr(cx-g.neckHW, g.neckY0+3.4, cx+g.neckHW, g.neckY1, 1.2,
		alpha(petCol.shell2, 120))

	// ---------- 脸 ----------
	// 两个同色椭圆叠出鹅蛋形：上一个是额头到颧骨，下一个窄一点收下巴。
	ell(cx, g.headCY, g.faceRX, g.faceRY, petCol.shell)
	ell(cx, g.headCY+g.faceRY*0.46, g.faceRX*0.76, g.faceRY*0.56, petCol.shell)

	// 脸颊两侧压一点暗：脸是一颗椭圆球，纯平涂会像纸片。
	for _, side := range []float64{-1, 1} {
		c.Ellipse(X(cx+side*g.faceRX*0.80), Y(g.headCY+g.faceRY*0.16),
			g.faceRX*0.22*s, g.faceRY*0.52*s, alpha(petCol.shell2, 90))
	}

	// ---------- 刘海 ----------
	// 逐列竖线填出一个「帽状」前发片，下沿是中间高、两侧低的弧。
	// 之前用大线宽的 Arc 画发际线，内半径只剩 4px，等于一圈实心环带
	// 盖住半张脸 —— 这是「馒头刘海」的根因。
	for x := -g.faceRX * 1.08; x <= g.faceRX*1.08; x += 1.0 {
		u := x / (g.faceRX * 1.08)
		top := g.headCY - g.hairRY*math.Sqrt(math.Max(0, 1-u*u*0.90))
		if top < bt-0.5 {
			top = bt - 0.5
		}
		bot := g.headCY - g.faceRY*0.17 + math.Abs(u)*g.faceRY*0.10
		bot += 0.55 * math.Sin(u*9.0+t*0.9)
		line(cx+x, top, cx+x, bot, 1.05, petCol.hair)
	}
	// 刘海下沿压一道暗边：头发在额头上有投影，少了这道边，刘海像贴纸。
	for x := -g.faceRX * 1.02; x <= g.faceRX*1.02; x += 1.0 {
		u := x / (g.faceRX * 1.02)
		bot := g.headCY - g.faceRY*0.17 + math.Abs(u)*g.faceRY*0.10
		bot += 0.55 * math.Sin(u*9.0+t*0.9)
		line(cx+x, bot-1.8, cx+x, bot, 1.05, alpha(petCol.hair2, 210))
	}
	// 分束：几道压暗的竖线，刘海才不是一块毡子
	for i := -3; i <= 3; i++ {
		if i == 0 {
			continue
		}
		u := float64(i) / 3.4
		x := cx + u*g.faceRX*0.94
		top := g.headCY - g.hairRY*0.90
		bot := g.headCY - g.faceRY*0.17 + math.Abs(u)*g.faceRY*0.10
		line(x, top, x+u*1.3, bot-1.2, 0.95, alpha(petCol.hair2, 155))
	}
	// 高光：头顶靠左的一条短弧，头发立刻有光泽
	for i := 0; i < 9; i++ {
		u0 := -0.62 + 0.10*float64(i)
		x0 := cx + u0*g.faceRX
		y0 := g.headCY - g.hairRY*math.Sqrt(math.Max(0, 1-u0*u0)) + 3.0
		x1 := cx + (u0+0.09)*g.faceRX
		y1 := g.headCY - g.hairRY*math.Sqrt(math.Max(0, 1-(u0+0.09)*(u0+0.09))) + 3.0
		line(x0, y0, x1, y1, 1.6, alpha(petCol.hairHi, 175))
	}

	// ---------- 鬓发 ----------
	for _, side := range []float64{-1, 1} {
		x := cx + side*g.faceRX*0.95
		line(x, g.headCY-g.faceRY*0.58, x+side*1.1, g.headCY+g.faceRY*0.62,
			g.faceRX*0.36, petCol.hair)
		line(x+side*1.1, g.headCY+g.faceRY*0.62, x+side*1.5, g.headCY+g.faceRY*1.16,
			g.faceRX*0.24, petCol.hair)
		line(x+side*1.5, g.headCY+g.faceRY*1.16, x+side*0.9, g.headCY+g.faceRY*1.44,
			g.faceRX*0.11, petCol.hair)
	}

	// ---------- 耳机 ----------
	c.Arc(X(cx), Y(g.headCY-g.faceRY*0.08), g.hairRY*1.02*s, pen(2.2), 196, 344,
		petCol.outline)
	c.Arc(X(cx), Y(g.headCY-g.faceRY*0.08), g.hairRY*1.02*s, pen(0.8), 200, 340,
		alpha(petCol.pink, 190))
	// 耳罩不能贴到眼睛旁边：M12 第一版把内缘放到眼外缘 0.4px 处，
	// 两个耳罩直接读成一副护目镜。外移到头发外沿、宽度收到脸宽的 52%。
	cupW, cupH := g.faceRX*0.52, g.faceRY*0.96
	for _, side := range []float64{-1, 1} {
		x := cx + side*g.hairRX*1.08
		y := g.headCY + g.faceRY*0.16
		rr(x-cupW*0.5, y-cupH*0.5, x+cupW*0.5, y+cupH*0.5, 2.0, petCol.outline)
		c.RoundRectStroke(X(x-cupW*0.5+1.0), Y(y-cupH*0.5+1.0),
			X(x+cupW*0.5-1.0), Y(y+cupH*0.5-1.0), 1.4*s, pen(0.9),
			alpha(petCol.sleeve, 245))
		disc(x, y+cupH*0.16, cupW*0.20, alpha(petCol.mint, 235))
	}
	// 麦克风：耳罩下沿弯到下巴前，初音最强的识别点之一
	line(cx-g.hairRX*0.93, g.headCY+g.faceRY*0.58, cx-g.faceRX*0.56,
		g.headCY+g.faceRY*1.12, 1.1, petCol.outline)
	line(cx-g.faceRX*0.56, g.headCY+g.faceRY*1.12, cx-g.faceRX*0.06,
		g.headCY+g.faceRY*1.18, 1.1, petCol.outline)
	disc(cx-g.faceRX*0.06, g.headCY+g.faceRY*1.18, 1.0, petCol.outline)

	// 呆毛
	line(cx-1.2, g.headCY-g.hairRY*0.88, cx-3.2, g.headCY-g.hairRY*1.20, 1.6, petCol.hair)
	line(cx-3.2, g.headCY-g.hairRY*1.20, cx+3.4, g.headCY-g.hairRY*1.46, 1.2, petCol.hair)
	line(cx+3.4, g.headCY-g.hairRY*1.46, cx+6.8, g.headCY-g.hairRY*1.30, 0.9, petCol.hair)

	// ---------- 等级装饰 ----------
	if v.Level >= 5 {
		c.Star(X(cx+g.faceRX*0.96), Y(g.headCY-g.hairRY*0.94), 2.3*s, petCol.gold)
	}
	if v.Level >= 8 {
		c.Star(X(cx+g.faceRX*0.66), Y(g.headCY-g.faceRY*0.74), 2.5*s, petCol.gold)
		c.Star(X(cx+g.faceRX*1.06), Y(g.headCY-g.faceRY*0.36), 1.6*s, alpha(petCol.gold, 220))
	}

	// ---------- 五官 ----------
	open := 1.0
	ph := math.Mod(t, 3.7)
	if ph < 0.20 {
		open = 1 - math.Sin(ph/0.20*math.Pi)
	}
	db := math.Mod(t, 9.3)
	if db > 0.32 && db < 0.50 {
		open = math.Min(open, 1-math.Sin((db-0.32)/0.18*math.Pi))
	}
	age := now.Sub(time.UnixMilli(v.EmoteSince)).Seconds()
	if age >= 0 && age < 0.22 {
		open = math.Min(open, math.Abs(math.Cos(age/0.22*math.Pi)))
	}
	open = math.Max(0, math.Min(open, m.blink))

	gx := saccade(t, 1.7, 1.35, 3.0) + m.gaze
	gy := saccade(t, 5.3, 2.1, 1.8)
	if v.Emote == "look" {
		gx, gy = math.Sin(t*1.9)*4.5+m.gaze, math.Cos(t*1.3)*1.6
	}
	if v.Emote == "think" {
		gx, gy = 2.0, -2.4
	}
	mouth := sp.mouth
	if m.mouth != "" {
		mouth = m.mouth
	}

	ey := g.headCY + g.eyeDY
	r.drawPetEyes(c, sp.eyes, open, X(cx-g.eyeDX), X(cx+g.eyeDX), Y(ey),
		gx*g.eyeK, gy*g.eyeK, t, g.eyeK, 1.26, petEyeLook{})
	r.drawPetBrows(c, sp.brows, X(cx-g.eyeDX), X(cx+g.eyeDX), Y(ey), g.eyeK*1.08)
	r.drawPetMouth(c, mouth, X(cx), Y(g.headCY+g.mouthDY), t, g.eyeK*1.42)
	// 鼻子：一个 1px 的点。没有它，眼睛到嘴之间是一大片空白，脸会像没画完。
	c.Disc(X(cx+g.faceRX*0.08), Y(g.headCY+g.mouthDY*0.52), 0.65*s,
		alpha(petCol.shell2, 135))
	// 腮红：写实版的嘴离下巴很近，腮红要往上贴颧骨，不能跟着嘴走。
	r.drawPetBlush(c, sp.blush, X(cx-g.faceRX*0.60), X(cx+g.faceRX*0.60),
		Y(g.headCY+g.faceRY*0.30), g.eyeK*0.80)

	// ---------- 道具 / 粒子 ----------
	ptr := petXform{dx: tr.dx, dy: tr.dy + g.propDY, sx: g.propScale, sy: g.propScale}
	r.drawPetProp(c, sp.prop, ptr, s*g.propScale, t)
	r.drawPetExtras(c, sp.extra, m.dy*0.55, tr.dx, t)
	if m.extra != "" {
		r.drawPetExtras(c, m.extra, m.dy*0.55, tr.dx, t+0.37)
	}
}
