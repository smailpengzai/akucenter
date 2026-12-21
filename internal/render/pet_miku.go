package render

// Q 版·参考图（miku）：按用户给的 PJSK 风格 Q 版立绘为蓝本重画的一版。
//
// 和 M9/M10 定稿的 chibi 的区别（那版一行没动，仍在 drawRobotChibi）：
//   - 头身比 2.1：脸宽 38px、高 40px，头几乎占满上半屏
//   - 双马尾从「扎点」长出来：根部白珠发饰，中段最粗（半径 9px），
//     末端收到 0.6px 并向外飘；参考图最抓眼的就是这两束垂到脚踝的头发
//   - 耳机是参考图的「黑梯形 + 内缘品红」：沿 dy 剪切做出倾斜，
//     没有旋转图元，叠线是唯一能画出硬边平行四边形的办法
//   - 服装拆成：藏青外套（下摆青绿）+ 白衬衫胸片 + 青绿领带 +
//     黑百褶裙（褶线青绿）+ 黑分离袖 + 黑过膝袜（青绿袜口）
//   - 眼睛走 petEyeLook{bright:true}：整颗亮青虹膜 + 深瞳 + 大高光，
//     和 Q 版那套「深底 + 下缘提亮」正好相反
//
// 60 套表情不必重画：五官仍走共用的 drawPetEyes/Mouth/Brows/Blush，
// 只传一组缩放系数。

import (
	"image/color"
	"math"
	"time"

	"akucenter/internal/fb"
	"akucenter/internal/pet"
)

// mikuRig 是这一版的骨架。单独一套而不是复用 bustRig：
// Q 版的头身比、发量、四肢长度都是「卡通比例」，和半身立绘用的
// 人体比例参数没有可共享的部分，硬塞进同一个结构只会两边都别扭。
type mikuRig struct {
	headCY, faceRX, faceRY    float64
	hairRX, hairRY            float64
	eyeDY, eyeDX, eyeK        float64
	mouthDY, blushDY, blushDX float64

	neckY0, neckY1, neckHW float64

	shoulderY, shoulderHW float64
	chestY, chestHW       float64
	waistY, waistHW       float64

	skirtTopY, skirtBotY, skirtBotHW float64
	legTop, legBot, legHW, legGap    float64
	sockTop                          float64

	shoulderX, armW, handY float64

	tailRootDX, tailRootY, tailBulge, tailBotY, tailW float64

	propScale, propDY float64
}

var rigMikuQ = mikuRig{
	headCY: 50.0, faceRX: 21.4, faceRY: 21.6,
	hairRX: 28.0, hairRY: 27.9,
	eyeDY: 1.8, eyeDX: 10.2, eyeK: 0.750,
	mouthDY: 12.0, blushDY: 8.7, blushDX: 14.4,

	neckY0: 69.2, neckY1: 75.2, neckHW: 4.0,

	shoulderY: 75.2, shoulderHW: 14.8,
	chestY: 82.6, chestHW: 13.4,
	waistY: 90.2, waistHW: 11.2,

	skirtTopY: 88.4, skirtBotY: 99.6, skirtBotHW: 17.8,
	legTop: 98.0, legBot: 116.0, legHW: 3.7, legGap: 5.2, sockTop: 105.4,

	shoulderX: 13.4, armW: 2.5, handY: 93.6,

	// 101.0 是算出来的，不是拍脑袋的：发梢还要再往下 6.6（=107.6），而伸懒腰时
	// sy 会被拉到 1.13，Y 以 66 为中心放大 → 66+(107.6-66)*1.13 ≈ 113；
	// 底栏 EXP 那行 7pt 字顶边在 115，留 2px 才不会被青色截断。
	// （写 108.5 时发梢到 117，直接把「EXP 47/120」砍成两截。）
	tailRootDX: 20.6, tailRootY: 26.6, tailBulge: 26.0, tailBotY: 101.0, tailW: 3.7,

	propScale: 0.90, propDY: -28.0,
}

// mikuTailW 返回马尾沿长度的**半径**（不是直径）。
// 根部扎紧、34% 处最粗、末端收成尖。参考图的发梢是「一束束散开」的，
// 所以 0.72 之后收得特别快。
func mikuTailW(g mikuRig, u float64) float64 {
	if u < 0 {
		u = 0
	}
	if u > 1 {
		u = 1
	}
	// 参考图的马尾是「上粗下细」的梨形：扎点附近已经有一大团，
	// 最粗处在上三分之一（头顶到耳侧），往下才慢慢收尖。
	// 反过来做成「上细下粗」，就会变成两把挂在头边的镰刀。
	switch {
	case u < 0.08:
		return g.tailW * (1.05 + 8.7*u) // 1.05 → 1.75
	case u < 0.30:
		v := (u - 0.08) / 0.22
		return g.tailW * (1.75 + 1.15*v) // 1.75 → 2.90（最粗，半径 10.2）
	case u < 0.66:
		v := (u - 0.30) / 0.36
		return g.tailW * (2.90 - 1.45*v) // 2.90 → 1.45
	default:
		v := (u - 0.66) / 0.34
		return g.tailW * (1.45 - 1.30*v*v) // 1.45 → 0.15
	}
}

// mikuTailCurve 是马尾中心线。参考图的马尾不是「兜出去」，而是
// 「扎根在头顶两侧、贴着身体外侧垂到脚踝」：P1 只抬 9px，P2 落在最外侧
// 且已经在肩线以下（关键），P3 往回收 14%，末梢才不会外翻。
func mikuTailCurve(g mikuRig, side, sway, cx float64) func(float64) (float64, float64) {
	x0, y0 := cx+side*g.tailRootDX, g.tailRootY
	x1, y1 := cx+side*(g.tailRootDX+g.tailBulge*0.26), g.tailRootY-10.0
	x2, y2 := cx+side*(g.tailRootDX+g.tailBulge), g.tailBotY*0.54
	x3, y3 := cx+side*(g.tailRootDX+g.tailBulge*0.80), g.tailBotY
	return func(u float64) (float64, float64) {
		s := sway * u * u // 发根不动，发梢摆得最多
		a := (1 - u) * (1 - u) * (1 - u)
		b := 3 * (1 - u) * (1 - u) * u
		cc := 3 * (1 - u) * u * u
		d := u * u * u
		return a*x0 + b*x1 + cc*x2 + d*x3 + s, a*y0 + b*y1 + cc*y2 + d*y3
	}
}

// drawMikuChibi 用参考图的造型画一帧。
func (r *Renderer) drawMikuChibi(c *fb.Canvas, now time.Time, v pet.View) {
	g := rigMikuQ
	cx := 81.0
	t := float64(now.UnixMilli()) / 1000.0
	sp := specOf(v.Emote)
	m := motionOf(v, now, t)
	tr := petXform{dx: m.dx + m.tilt*0.5, dy: m.dy, sx: m.sx, sy: m.sy}
	X, Y := tr.X, tr.Y
	s := math.Sqrt(m.sx * m.sy)

	rr := func(x0, y0, x1, y1, rad float64, col color.RGBA) {
		c.RoundRect(X(x0), Y(y0), X(x1), Y(y1), rad*s, col)
	}
	disc := func(x, y, rad float64, col color.RGBA) { c.Disc(X(x), Y(y), rad*s, col) }
	ring := func(x, y, rad, w float64, col color.RGBA) { c.Ring(X(x), Y(y), rad*s, w*s, col) }
	line := func(x0, y0, x1, y1, w float64, col color.RGBA) {
		c.Line(X(x0), Y(y0), X(x1), Y(y1), w*s, col)
	}
	ell := func(x, y, rx, ry float64, col color.RGBA) {
		c.Ellipse(X(x), Y(y), rx*s, ry*s, col)
	}
	arc := func(x, y, rad, w, a0, a1 float64, col color.RGBA) {
		c.Arc(X(x), Y(y), rad*s, w*s, a0, a1, col)
	}

	// 地面影子
	shrink := math.Max(0.55, math.Min(1.1, 1+m.dy*0.028))
	c.Ellipse(cx, 118.6, 24*shrink, 3.0*shrink, alpha(petCol.eye, uint8(105*shrink)))

	// ---------------- 双马尾（在身体之后） ----------------
	sway := 2.6*math.Sin(t*1.45) + 1.0*math.Sin(t*0.77+0.8)
	for _, side := range []float64{-1, 1} {
		bez := mikuTailCurve(g, side, sway, cx)
		// 单层同色填充：两层圆盘的交界会留下月牙（M9 的竹节纹就是这么来的）
		const n = 44
		for k := 0; k <= n; k++ {
			u := float64(k) / n
			mx, my := bez(u)
			disc(mx, my, mikuTailW(g, u), petCol.hair)
		}
		// 外侧暗边：贴着外轮廓走一道，马尾才有厚度
		for k := 0; k < 22; k++ {
			u0 := 0.04 + 0.93*float64(k)/22
			ax, ay := bez(u0)
			bx, by := bez(u0 + 0.045)
			line(ax+side*mikuTailW(g, u0)*0.82, ay,
				bx+side*mikuTailW(g, u0+0.045)*0.82, by, 1.2, alpha(petCol.hair2, 205))
		}
		// 靠头那一侧压一道暗边：不压的话马尾和鬓发连成一片，
		// 整个头会读成一个大蘑菇。
		for k := 0; k < 18; k++ {
			u0 := 0.02 + 0.50*float64(k)/18
			ax, ay := bez(u0)
			bx, by := bez(u0 + 0.045)
			line(ax-side*mikuTailW(g, u0)*0.92, ay,
				bx-side*mikuTailW(g, u0+0.045)*0.92, by, 1.2, alpha(petCol.hair2, 165))
		}
		// 三束纵向发丝：只有明暗没有发丝，马尾会是一根光滑的管子
		for _, fs := range []struct {
			off float64
			a   uint8
			col color.RGBA
		}{
			{-0.54, 140, petCol.hair2},
			{0.04, 92, petCol.hair2},
			{0.44, 125, petCol.hairHi},
		} {
			for k := 0; k < 26; k++ {
				u0 := 0.06 + 0.88*float64(k)/26
				ax, ay := bez(u0)
				bx, by := bez(u0 + 0.035)
				line(ax+side*mikuTailW(g, u0)*fs.off, ay,
					bx+side*mikuTailW(g, u0+0.035)*fs.off, by, 1.0, alpha(fs.col, fs.a))
			}
		}
		// 弯折处的亮斑：立绘里头发最亮的地方永远是受光的凸起处
		for _, hp := range []struct{ u, off, r, a float64 }{
			{0.17, 0.30, 0.46, 130}, {0.33, 0.50, 0.30, 100},
		} {
			hx, hy := bez(hp.u)
			disc(hx+side*mikuTailW(g, hp.u)*hp.off, hy-0.8,
				mikuTailW(g, hp.u)*hp.r, alpha(petCol.hairHi, uint8(hp.a)))
		}
		// 发梢：三根错开的细发丝，长短不一，末端自然散
		ex, ey := bez(1)
		for j := 0; j < 3; j++ {
			ox := (float64(j) - 1) * 1.8 * side
			l := 2.8 + float64(2-j)*1.9 // 最长 6.6，别越过底栏
			line(ex+ox*0.5, ey-9, ex+ox, ey+l, (1.9 - float64(j)*0.35), petCol.hair)
		}
	}

	// ---------------- 后发 ----------------
	ell(cx, g.headCY-1.6, g.hairRX, g.hairRY, petCol.hair)
	bb := 96.0
	for yy := g.headCY; yy <= bb; yy += 1.0 {
		u := (yy - g.headCY) / (bb - g.headCY)
		hw := g.hairRX * (1.0 - 0.44*u*u)
		line(cx-hw, yy, cx+hw, yy, 1.05, petCol.hair)
	}
	// 后发两侧压暗 + 两条纵向发丝
	for yy := g.headCY + 7; yy <= bb-3; yy += 1.0 {
		u := (yy - g.headCY) / (bb - g.headCY)
		hw := g.hairRX * (1.0 - 0.44*u*u)
		line(cx-hw, yy, cx-hw*0.78, yy, 1.05, alpha(petCol.hair2, 195))
		line(cx+hw*0.78, yy, cx+hw, yy, 1.05, alpha(petCol.hair2, 195))
	}
	for _, side := range []float64{-1, 1} {
		for _, off := range []float64{0.62, 0.76} {
			line(cx+side*g.hairRX*off, g.headCY+8, cx+side*g.hairRX*(off-0.06), bb-6,
				0.9, alpha(petCol.hairHi, 90))
		}
	}
	// 发顶高光：沿头顶一段弧
	arc(cx, g.headCY-1.6, g.hairRX*0.78, 2.2, 216, 324, alpha(petCol.hairHi, 90))

	// ---------------- 腿 ----------------
	// 黑过膝袜 + 青绿袜口 + 大腿肤色。横带一律用矩形：
	// Line 两端带半径=线宽/2 的半圆帽，粗短线会被撑成圆盘（M12 踩过）。
	for _, side := range []float64{-1, 1} {
		lx := cx + side*g.legGap
		line(lx, g.legTop-1.0, lx, g.sockTop, g.legHW*1.90, petCol.shell)
		line(lx, g.sockTop, lx, g.legBot-2.6, g.legHW*1.90, petCol.sock)
		rr(lx-g.legHW*1.00, g.sockTop-0.6, lx+g.legHW*1.00, g.sockTop+0.4, 0.3, petCol.mint)
		// 鞋：比腿略粗，鞋口一道更深的边，鞋尖一道青绿
		rr(lx-g.legHW*1.22, g.legBot-3.4, lx+g.legHW*1.22, g.legBot+1.2, 1.4, petCol.boot)
		rr(lx-g.legHW*1.22, g.legBot-3.4, lx+g.legHW*1.22, g.legBot-2.7, 0.3,
			alpha(petCol.sleeve, 240))
		rr(lx-g.legHW*1.22, g.legBot+0.6, lx+g.legHW*1.22, g.legBot+1.3, 0.3,
			alpha(petCol.mint, 215))
	}

	// ---------------- 躯干 ----------------
	rr(cx-g.neckHW, g.neckY0, cx+g.neckHW, g.neckY1, 1.8, petCol.shell)
	rr(cx-g.neckHW, g.neckY0, cx+g.neckHW, g.neckY0+2.2, 1.2, alpha(petCol.shell2, 235))

	// 白衬衫（露在 V 领里的部分）
	rr(cx-g.chestHW+1.4, g.shoulderY, cx+g.chestHW-1.4, g.waistY+1.2, 3.0, petCol.outfit)
	// 藏青外套：肩到胸，比衬衫宽一圈，下摆一道青绿
	rr(cx-g.shoulderHW, g.shoulderY-0.6, cx+g.shoulderHW, g.chestY-2.2, 4.0, petCol.outfit2)
	rr(cx-g.shoulderHW, g.chestY-3.0, cx+g.shoulderHW, g.chestY-2.2, 0.6,
		alpha(petCol.mint, 225))
	// V 领：两道压上去的暗色，把「外套 + 衬衫」的关系读出来
	for _, side := range []float64{-1, 1} {
		line(cx+side*8.4, g.shoulderY-0.4, cx+side*1.4, g.chestY+1.8, 2.8, petCol.outfit2)
	}
	line(cx+7.0, g.shoulderY+0.2, cx+2.0, g.chestY+1.4, 0.8, alpha(petCol.shirt2, 210))
	line(cx-7.0, g.shoulderY+0.2, cx-2.0, g.chestY+1.4, 0.8, alpha(petCol.shirt2, 210))
	// 青绿领带
	disc(cx, g.chestY+1.2, 1.9, petCol.mint)
	line(cx, g.chestY+2.6, cx-1.8, g.chestY+8.4, 2.3, petCol.mint)
	line(cx, g.chestY+2.6, cx+1.8, g.chestY+8.4, 2.3, petCol.mint)
	disc(cx, g.chestY+7.4, 1.4, alpha(petCol.mint2, 225))

	// 黑百褶裙：A 字，褶线用青绿细线（参考图的裙子就是青绿条纹）
	skHW := func(u float64) float64 {
		return g.waistHW + (g.skirtBotHW-g.waistHW)*math.Pow(u, 0.74)
	}
	const nn = 9.0
	for i := 0; i < int(nn); i++ {
		u0, u1 := float64(i)/nn, float64(i+1)/nn
		y0 := g.skirtTopY + (g.skirtBotY-g.skirtTopY)*u0
		y1 := g.skirtTopY + (g.skirtBotY-g.skirtTopY)*u1 + 0.8
		hw := skHW(u0)
		rr(cx-hw, y0, cx+hw, y1, 1.4, petCol.outfit2)
		rr(cx+hw*0.44, y0, cx+hw, y1, 1.2, alpha(petCol.eye, 115))
	}
	// 裙腰一道更亮的青绿
	line(cx-g.waistHW*0.94, g.skirtTopY+0.5, cx+g.waistHW*0.94, g.skirtTopY+0.5, 1.3,
		alpha(petCol.mint, 225))
	for x := -g.waistHW + 1.4; x < g.waistHW-0.3; x += 3.2 {
		line(cx+x, g.skirtTopY+1.6, cx+x*g.skirtBotHW/g.waistHW, g.skirtBotY-1.2, 0.9,
			alpha(petCol.mint, 78))
	}
	line(cx-g.skirtBotHW+0.6, g.skirtBotY-0.7, cx+g.skirtBotHW-0.6, g.skirtBotY-0.7, 1.1,
		alpha(petCol.mint, 215))

	// ---------------- 手臂：黑分离袖 + 小手 ----------------
	raise := v.Emote == "greet" || v.Emote == "excited" || v.Emote == "levelup" ||
		v.Emote == "spin" || v.Emote == "dance" || v.Emote == "sing" ||
		v.Emote == "sparkle" || v.Emote == "happy" || v.Emote == "wink"
	wave := math.Sin(t*2*math.Pi/0.85) * 2.4
	handY := g.handY - m.arm*0.8
	handX := g.shoulderHW + 4.6
	if raise {
		handY = g.shoulderY + (g.handY-g.shoulderY)*0.44
		handX = g.shoulderHW + 8.0
	}
	for _, side := range []float64{-1, 1} {
		sx := cx + side*g.shoulderX
		wx := cx + side*handX
		wy := handY
		if raise {
			wy += wave * 0.35
		}
		ex := (sx + wx) * 0.5
		ey2 := (g.shoulderY + wy) * 0.5
		// 上臂（藏青）→ 前臂（藏青）→ 手
		line(sx, g.shoulderY+0.6, ex, ey2, g.armW*2.0, petCol.sleeve)
		line(ex, ey2, wx, wy-2.0, g.armW*1.68, petCol.sleeve)
		// 袖口一道青绿：参考图的分离袖就是这个识别点
		rr(wx-side*g.armW*0.86, wy-2.9, wx+side*g.armW*0.86, wy-2.0, 0.3, petCol.mint)
		// 内侧暗边，手臂才是圆柱
		line(sx-side*g.armW*0.56, g.shoulderY+1.6, wx-side*g.armW*0.50, wy-2.6,
			g.armW*0.44, alpha(petCol.eye, 130))
		disc(wx, wy, g.armW*1.02, petCol.shell)
		ring(wx, wy, g.armW*1.02, 0.8, alpha(petCol.outline, 190))
	}

	// ---------------- 头 ----------------
	// 脸：一个椭圆 + 下颌收窄，直接一个椭圆会变成圆饼
	ell(cx, g.headCY, g.faceRX, g.faceRY, petCol.shell)
	ell(cx, g.headCY+g.faceRY*0.46, g.faceRX*0.72, g.faceRY*0.52, petCol.shell)
	// 脸颊两侧的球面暗部
	for _, side := range []float64{-1, 1} {
		c.Ellipse(X(cx+side*g.faceRX*0.84), Y(g.headCY+g.faceRY*0.16),
			g.faceRX*0.18*s, g.faceRY*0.48*s, alpha(petCol.shell2, 75))
	}
	// 耳机横梁：先画，被刘海压住，只在两侧露出来
	arc(cx, g.headCY-1.6, g.hairRX*1.00, 2.4, 204, 336, petCol.eye)

	// ---- 刘海：逐列填出「帽状」，下沿中间低两侧高，再挂 5 束尖发 ----
	bangTop := g.headCY - g.hairRY + 1.0
	// 下沿是一串三角尖（周期 9px、幅度 3.6px）：正弦波在 1px 的栅格上
	// 会被采成一条几乎平直的边，看起来像碗盖头；三角波才能采出尖角。
	bangBot := func(x float64) float64 {
		u := (x - cx) / g.hairRX
		ph := (x - cx) / 9.0
		t := ph - math.Floor(ph)
		clump := 1 - math.Abs(2*t-1) // 0 在交界，1 在每束中心
		return g.headCY - 8.0 + 4.4*u*u + 3.6*clump
	}
	// 帽顶必须跟着颅顶的弧走。用一个固定高度的矩形起笔，会在头顶
	// 压出一条 52px 长的平边 —— 远看就是一顶平头假发。
	for x := cx - g.hairRX; x <= cx+g.hairRX; x += 0.7 {
		u := (x - cx) / g.hairRX
		var top float64
		if 1-u*u > 0 {
			top = g.headCY - 1.6 - g.hairRY*0.98*math.Sqrt(1-u*u)
		} else {
			top = bangTop
		}
		bot := bangBot(x)
		if bot < top {
			continue
		}
		if top < bangTop {
			top = bangTop
			_ = top
		}
		line(x, top, x, bot, 0.8, petCol.hair)
	}
	// 下沿投影：少了这道边，刘海像贴在额头上的贴纸
	for x := cx - g.hairRX*0.99; x <= cx+g.hairRX*0.99; x += 0.7 {
		bot := bangBot(x)
		if bot < bangTop {
			continue
		}
		line(x, bot-1.3, x, bot, 0.8, alpha(petCol.hair2, 220))
	}
	// 五束尖发：三级递细的粗线才是尖的，一串圆盘会得到一排圆角水滴
	for i, bx := range []float64{-15.0, -8.0, -1.0, 6.5, 13.5} {
		tip := bangBot(cx+bx) + 3.4 + []float64{0.4, 2.2, 3.4, 1.8, -0.2}[i] +
			0.4*math.Sin(t*1.1+float64(i)*1.6)
		w := 7.2 - math.Abs(bx)*0.09
		line(cx+bx, g.headCY-19.0, cx+bx+0.4, g.headCY-10.0, w, petCol.hair)
		line(cx+bx+0.4, g.headCY-10.0, cx+bx+0.8, tip-2.2, w*0.58, petCol.hair)
		line(cx+bx+0.8, tip-2.2, cx+bx+1.1, tip, w*0.24, petCol.hair)
	}
	// 刘海内侧的两道高光
	for _, bx := range []float64{-11.0, 7.0} {
		line(cx+bx, g.headCY-23.0, cx+bx+1.0, g.headCY-14.0, 1.4,
			alpha(petCol.hairHi, 150))
	}
	// 鬓发：从太阳穴垂到下巴以下，末端收尖并略向外撇
	for _, side := range []float64{-1, 1} {
		x := cx + side*(g.faceRX+1.2)
		line(x, g.headCY-9.0, x+side*1.5, g.headCY+11.0, 6.0, petCol.hair)
		line(x+side*1.5, g.headCY+11.0, x+side*1.1, g.headCY+19.0, 3.2, petCol.hair)
		line(x+side*1.1, g.headCY+19.0, x+side*0.3, g.headCY+23.0, 1.4, petCol.hair)
		line(x-side*2.0, g.headCY-5.0, x-side*1.3, g.headCY+16.0, 0.9,
			alpha(petCol.hair2, 175))
	}

	// ---- 耳机：斜置的黑梯形 + 内缘品红 ----
	// 没有旋转图元，用「按 dy 平移后逐行叠线」做出平行四边形，边缘是硬的。
	for _, side := range []float64{-1, 1} {
		hx := cx + side*(g.hairRX+1.4)
		hy := g.headCY - 5.4
		// 每一行按 dy 缩短一点（三次方衰减），叠出来就是「圆角矩形」，
		// 纯等长的行会得到一个硬边方块，在小屏上读成一块屏幕。
		hwd := func(dy float64) float64 {
			q := dy / 6.8
			if q < 0 {
				q = -q
			}
			return 5.7 * (1 - 0.42*q*q*q)
		}
		for dy := -6.6; dy <= 6.6; dy += 0.5 {
			off := -side * dy * 0.40
			hw := hwd(dy)
			line(hx-hw+off, hy+dy, hx+hw+off, hy+dy, 1.0, petCol.eye)
		}
		// 内缘品红：参考图的粉条是贴着「朝脸那一侧」的
		for dy := -5.6; dy <= 5.6; dy += 0.5 {
			off := -side * dy * 0.40
			hw := hwd(dy)
			line(hx-side*hw+off, hy+dy, hx-side*hw*0.46+off, hy+dy, 1.0,
				alpha(petCol.pink, 245))
		}
		// 罩心一枚青绿点：全黑的方块在小屏上读成一坨
		disc(hx+side*1.8, hy+2.4, 1.2, alpha(petCol.mint, 235))
	}

	// 麦克风：左耳罩下沿弯到下巴前
	line(cx-g.hairRX-2.2, g.headCY-2.0, cx-g.faceRX-1.6, g.headCY+9.0, 0.9, petCol.eye)
	line(cx-g.faceRX-1.6, g.headCY+9.0, cx-g.faceRX+2.6, g.headCY+16.4, 0.9, petCol.eye)
	rr(cx-g.faceRX+1.9, g.headCY+15.4, cx-g.faceRX+6.0, g.headCY+18.0, 1.2, petCol.eye)
	disc(cx-g.faceRX+3.3, g.headCY+16.7, 0.55, alpha(petCol.mint, 230))

	// 马尾根部的白色珠串发饰：参考图最鲜明的识别点之一
	for _, side := range []float64{-1, 1} {
		px0 := cx + side*(g.tailRootDX-1.2)
		py0 := g.tailRootY - 1.6
		// 一圈细弧把珠子串起来，否则四颗散点读成雪花而不是发饰
		arc(px0, py0, 4.4, 1.3, 196, 344, alpha(petCol.white, 215))
		for _, d := range []struct{ dx, dy, r float64 }{
			{-4.0, 1.0, 1.25}, {-1.9, -2.2, 1.35}, {1.6, -2.4, 1.30}, {4.2, 0.4, 1.15},
		} {
			disc(px0+side*d.dx, py0+d.dy, d.r, alpha(petCol.white, 248))
		}
	}

	// ---------------- 五官 ----------------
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
		gx, gy, t, g.eyeK, 1.06, petEyeLook{bright: true})
	r.drawPetBrows(c, sp.brows, X(cx-g.eyeDX), X(cx+g.eyeDX), Y(ey), g.eyeK)
	r.drawPetMouth(c, mouth, X(cx), Y(g.headCY+g.mouthDY), t, g.eyeK*0.86)
	r.drawPetBlush(c, sp.blush, X(cx-g.blushDX), X(cx+g.blushDX),
		Y(g.headCY+g.blushDY), g.eyeK*0.95)
	// 鼻影：一个 1px 小点。没有它，两眼到嘴之间是一大片空白
	disc(cx+1.2, g.headCY+7.6, 0.65, alpha(petCol.shell2, 120))

	// ---------------- 道具与粒子 ----------------
	// 道具的原始坐标是按 chibi 的身体排的（嘴在 y=82、胸在 91~109）。
	// 这一版的嘴在 64.6、胸在 75~90，所以整套道具要整体上移约 14px：
	// 刷牙的牙刷才会落在嘴边，捧碗的碗才会落在腰腹前。
	ptr := petXform{dx: tr.dx, dy: tr.dy + (1-g.propScale)*18 + g.propDY + 15.0,
		sx: m.sx * g.propScale, sy: m.sy * g.propScale}
	r.drawPetProp(c, sp.prop, ptr, s*g.propScale, t)
	r.drawPetExtras(c, sp.extra, m.dy, tr.dx, t)
	if m.extra != "" {
		r.drawPetExtras(c, m.extra, m.dy, tr.dx, t+0.37)
	}

	// 等级装饰
	if v.Level >= 3 {
		disc(cx-g.tailRootDX-5.0, g.tailRootY+7.0, 1.3, alpha(petCol.mint, 200))
		disc(cx+g.tailRootDX+5.0, g.tailRootY+7.0, 1.3, alpha(petCol.mint, 200))
	}
	if v.Level >= 5 {
		c.Star(X(cx+17), Y(g.headCY-19), 2.8*s, petCol.gold)
	}
	if v.Level >= 8 {
		c.Star(X(cx-16), Y(g.headCY-21), 3.0*s, petCol.gold)
		c.Star(X(cx-10), Y(g.headCY-24), 1.8*s, alpha(petCol.gold, 220))
	}
}
