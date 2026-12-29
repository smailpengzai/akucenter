package render

import (
	"fmt"
	"image/color"
	"math"
	"time"

	"akucenter/internal/fb"
)

// DuckInfo 是 r65「复读鸭」页的渲染输入，字段与 akuzhi /duck/status 对应。
type DuckInfo struct {
	Active bool
	State  string // listening / hearing / talking / offline
	Count  int    // 已复读次数
	Err    string
}

func (r *Renderer) SetDuck(v DuckInfo) {
	r.mu.Lock()
	r.duck = v
	r.mu.Unlock()
}

func (r *Renderer) Duck() DuckInfo {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.duck
}

// 小鸭配色：在深色主题里固定用亮黄 + 橙 + 深棕眼，保证黑暗里也一眼认出。
var (
	duckYellow     = color.RGBA{0xFF, 0xD2, 0x3F, 0xFF}
	duckYellowLite = color.RGBA{0xFF, 0xE7, 0x8A, 0xFF}
	duckYellowDeep = color.RGBA{0xEE, 0x9F, 0x1A, 0xFF}
	duckOrange     = color.RGBA{0xFF, 0x86, 0x1E, 0xFF}
	duckOrangeDeep = color.RGBA{0xDD, 0x5A, 0x0A, 0xFF}
	duckDark       = color.RGBA{0x1B, 0x16, 0x0C, 0xFF}
	duckPink       = color.RGBA{0xFF, 0x7E, 0x9C, 0xFF}
	duckWater      = color.RGBA{0x1F, 0x5F, 0x8C, 0xFF}
)

// duckStatusText 把状态翻成标题栏右侧的短句与颜色。
func duckStatusText(v DuckInfo) (string, color.RGBA) {
	if !v.Active {
		return "未连接", color.RGBA{0xA8, 0xBE, 0xD2, 0xFF}
	}
	switch v.State {
	case "talking":
		return "复读中!", duckYellow
	case "hearing":
		return "在听宝宝", color.RGBA{0x3D, 0xE0, 0xB0, 0xFF}
	default:
		return "等宝宝说话", color.RGBA{0xC7, 0xDE, 0xF0, 0xFF}
	}
}

// duckBubbleLines 返回气泡里的两行字。
func duckBubbleLines(v DuckInfo) (string, string) {
	if !v.Active {
		return "鸭鸭", "未连接"
	}
	switch v.State {
	case "talking":
		if v.Count > 0 {
			return "嘎嘎复读!", "第 " + itoa(v.Count) + " 次"
		}
		return "嘎嘎复读!", "嘎~"
	case "hearing":
		return "在听宝宝", "说话…"
	default:
		return "宝宝说句话", "我来复读"
	}
}

// drawDuck 画复读鸭页（162×132）：
// 左侧是蹦跳的小黄鸭，右侧是说话气泡，顶栏标题 + 状态，底部沿用通用状态栏。
func (r *Renderer) drawDuck(c *fb.Canvas, now time.Time, p palette) {
	v := r.Duck()
	st := r.Sys()

	r.drawHeaderBand(c, p)

	// 标题：小鸭头标 + 「复读鸭」
	c.Disc(11, 11, 3.4, duckYellow)
	c.Disc(9.4, 10.2, 0.8, duckDark)
	c.Ellipse(7.6, 11.6, 1.8, 1.1, duckOrange)
	r.cn(c.Img, 18, 15, 11, "复读鸭", p.white, p, 1)
	status, scol := duckStatusText(v)
	ssz := r.fit(8, 86, status)
	r.cn(c.Img, 154-r.CN.Width(ssz, status), 15, ssz, status, scol, p, 1)

	// 地面 / 小水洼
	c.Ellipse(81, 111, 68, 7.5, duckWater)
	c.Ellipse(81, 110, 60, 5.5, p.panel)

	// 动画节拍：10fps；复读时 0.8 秒一个舞步循环
	ms := now.UnixMilli()
	tick := int(ms / 100)
	ang := float64(tick%8) / 8.0 * 2 * math.Pi

	cx := 56.0
	groundY := 101.0
	bounce, sway, headBob, wingLift := 0.0, 0.0, 0.0, 0.0
	footL, footR := 0.0, 0.0
	talking := v.Active && v.State == "talking"
	hearing := v.Active && v.State == "hearing"
	switch {
	case talking:
		bounce = -math.Abs(math.Sin(ang)) * 9.0
		sway = math.Sin(ang) * 4.5
		headBob = math.Sin(ang*2) * 1.5
		wingLift = math.Sin(ang*2) * 7.0
		footL = math.Max(0, math.Sin(ang)) * 5.0
		footR = math.Max(0, -math.Sin(ang)) * 5.0
	case hearing:
		sway = math.Sin(float64(ms)/260.0) * 1.4
		headBob = -1.0
		wingLift = 1.5
	default:
		// 待机：轻轻呼吸 / 小幅度摇摆
		bounce = math.Sin(float64(ms)/850.0) * 1.2
		sway = math.Sin(float64(ms)/1300.0) * 2.2
		wingLift = math.Sin(float64(ms)/850.0+0.6) * 1.2
	}
	if !v.Active {
		bounce, sway, headBob, wingLift, footL, footR = 0, 0, 1.2, 0, 0, 0
	}

	cx += sway
	by := 77.0 + bounce
	rx := 21.0
	hx := cx - 13.0
	hy := by - 21.0 + headBob
	hr := 13.5

	// 地面阴影：跳得越高越小
	shR := 20.0 - (-bounce)*0.7
	if shR < 10 {
		shR = 10
	}
	c.Ellipse(cx+2, groundY+1.5, shR, 3.2, color.RGBA{0, 0, 0, 110})

	// 尾巴（在身体后面）
	c.Ellipse(cx+20, by-6, 7.5, 5.5, duckYellowDeep)
	c.Ellipse(cx+23, by-9, 4.5, 3.5, duckYellowDeep)

	// 脚（跟着身体上下，跳舞时左右交替抬起）
	c.Ellipse(cx-8, by+rx-5+footL, 6.5, 2.6, duckOrangeDeep)
	c.Ellipse(cx+9, by+rx-5+footR, 6.5, 2.6, duckOrangeDeep)

	// 身体
	c.Ellipse(cx, by, rx, 16, duckYellow)
	c.Ellipse(cx-2, by+4.5, 14, 9.5, duckYellowLite)

	// 翅膀：跳舞时上下扇动
	wx := cx + 7
	wy := by + 1 - wingLift
	c.Ellipse(wx, wy, 10.5, 7.2, duckYellowDeep)
	c.Ellipse(wx-1.5, wy-0.8, 7, 4.6, duckYellow)

	// 头
	c.Disc(hx, hy, hr, duckYellow)
	// 头顶两撮小呆毛
	c.Line(hx-2, hy-hr+2, hx-4, hy-hr-2.5, 1.6, duckYellowDeep)
	c.Line(hx+2, hy-hr+2, hx+4, hy-hr-2.5, 1.6, duckYellowDeep)

	// 腮红
	c.Disc(hx-2, hy+5.5, 2.4, duckPink)

	// 嘴（朝左）：复读时开合，像在嘎嘎叫
	open := 0.0
	if talking {
		open = 1.2 + math.Sin(ang*4)*1.2
	}
	c.Ellipse(hx-15, hy+1.5, 8.5, 4.0, duckOrange)
	c.Ellipse(hx-14, hy+4.6+open, 6.8, 2.8, duckOrangeDeep)
	if talking && open > 2.0 {
		c.Ellipse(hx-13, hy+6.0+open, 4.2, 1.8, duckDark)
	}

	// 眼睛：复读时睁大，安静时随机眨眼，听到宝宝说话时瞪圆看
	blink := !talking && tick%28 < 2
	ex, ey := hx-4.0, hy-3.5
	if blink {
		c.Line(ex-2.4, ey, ex+2.4, ey, 1.4, duckDark)
	} else {
		er := 2.2
		if talking || hearing {
			er = 2.7
		}
		c.Disc(ex, ey, er, duckDark)
		c.Disc(ex-0.8, ey-0.9, 0.9, color.RGBA{255, 255, 255, 255})
	}

	// 听到宝宝说话：嘴边画三道「声波」
	if hearing {
		for i := 0; i < 3; i++ {
			if (tick+i)%4 == 3 {
				continue
			}
			x := hx - 24 - float64(i)*3.5
			l := 3.0 + float64(i)*2.0
			c.Line(x, hy+1.5-l, x, hy+1.5+l, 1.4, color.RGBA{0x3D, 0xE0, 0xB0, 0xFF})
		}
	}

	// 气泡（右侧）
	l1, l2 := duckBubbleLines(v)
	bx0, by0, bx1, by1 := 98.0, 34.0, 156.0, 77.0
	bc := color.RGBA{0x3D, 0xE0, 0xB0, 0xFF}
	if talking {
		bc = duckYellow
	}
	if !v.Active {
		bc = p.line
	}
	c.RoundRect(94, 46, 104, 56, 4, p.panel)
	c.RoundRect(bx0, by0, bx1, by1, 9, p.panel)
	c.RoundRectStroke(bx0, by0, bx1, by1, 9, 1.3, bc)
	cxText := (bx0 + bx1) / 2
	for i, line := range []string{l1, l2} {
		size := 10
		if i == 1 {
			size = 8
		}
		col := p.white
		if i == 1 {
			col = p.dim
			if talking {
				col = duckYellow
			}
		}
		w := r.CN.Width(size, line)
		for w > 50 && size > 7 {
			size--
			w = r.CN.Width(size, line)
		}
		base := 54 + i*16
		r.cn(c.Img, int(cxText)-w/2, base, size, line, col, p, 1)
	}

	// 复读时：右侧飘音符
	if talking {
		noteCols := []color.RGBA{duckYellow, color.RGBA{0x3D, 0xE0, 0xB0, 0xFF}, duckPink}
		phase := float64(ms%1200) / 1200.0
		for i := 0; i < 3; i++ {
			ph := math.Mod(phase+float64(i)/3.0, 1.0)
			nx := 104.0 + float64(i)*17 + math.Sin(ph*6.28)*2.5
			ny := 105.0 - ph*18
			col := noteCols[i%len(noteCols)]
			a := uint8(255 * (1.0 - ph*0.75))
			if a < 90 {
				a = 90
			}
			col.A = a
			c.Disc(nx, ny, 2.2, col)
			c.Rect(int(nx)+1, int(ny)-6, int(nx)+2, int(ny), col)
			c.Rect(int(nx)+2, int(ny)-6, int(nx)+5, int(ny)-5, col)
		}
	}

	// 离线时在气泡下方补一句原因（截短）
	if !v.Active && v.Err != "" {
		msg := r.elide(8, 88, v.Err)
		r.cn(c.Img, 8, 110, 8, msg, p.dim, p, 1)
	}

	r.drawStatusBar(c, st, p)
}

// duckKey 供 staticKey 使用：把影响画面的字段都拼进去，动画 tick 只在
// 连接正常时进 key（未连接就静止，不白烧 CPU）。
func (r *Renderer) duckKey(now time.Time, stVol, stVolMax, stBat int, ip string) string {
	v := r.Duck()
	tick := 0
	if v.Active {
		tick = int(now.UnixMilli() / 100)
	}
	return fmt.Sprintf("duck|%v|%s|%d|%s|%d|%s|%d|%d|%d",
		v.Active, v.State, v.Count, v.Err, tick, ip, stVol, stVolMax, stBat)
}
