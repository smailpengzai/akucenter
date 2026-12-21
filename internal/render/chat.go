package render

import (
	"image/color"
	"math"
	"strings"
	"time"

	"akucenter/internal/fb"
)

// ChatInfo 是「和小智聊天」页的渲染输入。字段和 akuzhi 的 /session 一一对应，
// main 每 800ms 拉一次，变化才重建底图。
type ChatInfo struct {
	Active bool
	Phase  string // listening / thinking / speaking / music / connecting / closed
	You    string
	Bot    string
	Idle   int
	Rounds int
	Reason string
	// M23-r50：未绑定 xiaozhi.me 时的 6 位验证码。聊天页空闲时把
	// 「智」那一行让给它，用户不用开电脑也知道去哪绑定。
	ActivationCode string
}

func (r *Renderer) SetChat(v ChatInfo) {
	r.mu.Lock()
	r.chat = v
	r.mu.Unlock()
}

func (r *Renderer) Chat() ChatInfo {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.chat
}

// 聊天页版面（162×132，与其它页共用底栏）：
//
//	y=6..36   左：小智头像（会随阶段换表情）  右：阶段 + 轮次/静默
//	y=40      分隔线
//	y=44..66  「你」这一句（一行，超长降字号再省略）
//	y=72..110 「小智」这一句（最多两行，长回答不丢内容）
//	y=119..   底栏
const (
	chatFaceCX     = 23
	chatFaceCY     = 22
	chatFaceR      = 13
	chatTextX      = 8
	chatTextRight  = 154
	chatYouBase    = 58
	chatYouBase2   = 72
	chatBotBase    = 88
	chatBotBase2   = 102
	chatHintBase   = 114
	chatYouMaxSize = 12
	chatBotMaxSize = 13
)

// chatPhaseText 把内部阶段翻成屏幕上的四个字以内。
func chatPhaseText(v ChatInfo) (string, string) {
	if !v.Active {
		r := strings.TrimSpace(v.Reason)
		if r == "" {
			r = "已结束"
		}
		return r, "dim"
	}
	switch v.Phase {
	case "listening":
		return "在听，请说", "accent"
	case "thinking":
		return "正在想…", "weather"
	case "speaking":
		return "在回答…", "white"
	case "music":
		return "音乐播放中", "accent"
	case "connecting":
		return "接通中…", "warn"
	default:
		return "…", "dim"
	}
}

func (r *Renderer) drawChat(c *fb.Canvas, p palette) {
	v := r.Chat()
	st := r.Sys()

	r.drawHeaderBand(c, p)

	// ---- 头像：一块圆脸 + 两只眼 + 嘴，表情跟着阶段走；仅在会话中做 4fps 小动画 ----
	tick := 0
	if v.Active {
		tick = int(time.Now().UnixMilli() / 250)
	}
	r.drawChatFace(c, v, p, tick)

	txt, colKey := chatPhaseText(v)
	col := p.weather
	switch colKey {
	case "accent":
		col = p.accent
	case "white":
		col = p.white
	case "warn":
		col = rgb(0xFF, 0xD1, 0x66)
	case "dim":
		col = p.dim
	}
	size := r.fit(11, chatTextRight-46, txt)
	r.cn(c.Img, 46, 12, size, txt, col, p, 1)

	// 副行：轮次 + 静默秒数。只在「该你说话」时才有意义 ——
	// 小智正在说的时候顶一行「第 16 轮」，纯属干扰（r47：现场截图里
	// 小智还在讲，屏幕上却是「在听，请说 / 第 16 轮」）。
	sub := ""
	if v.Active && v.Phase != "speaking" {
		if v.Rounds > 0 {
			sub = "第 " + itoa(v.Rounds) + " 轮"
		}
		if v.Phase == "listening" && v.Idle >= 5 {
			if sub != "" {
				sub += " · "
			}
			sub += "静默 " + itoa(v.Idle) + "s"
		}
	}
	if sub != "" {
		r.cn(c.Img, 46, 27, r.fit(8, chatTextRight-46, sub), sub, p.dim, p, 1)
	}

	c.HLine(40, 8, 154, p.line)

	// ---- 两句话：优先一行（用户要的观感），长了折两行（ASR 长句不丢信息）----
	drawSpeech := func(label string, b1, b2, maxSize int, text string, colLabel, colText color.RGBA) {
		if text == "" {
			text = "…"
		}
		lbl := label + " "
		lw := r.CN.Width(9, lbl)
		r.cn(c.Img, chatTextX, b1, 9, lbl, colLabel, p, 1)
		avail := chatTextRight - chatTextX - lw
		x := chatTextX + lw

		size := r.fit(maxSize, avail, text)
		if r.CN.Width(size, text) <= avail {
			r.cn(c.Img, x, b1, size, text, colText, p, 1)
			return
		}
		for _, sz := range []int{maxSize - 1, maxSize - 2, 9} {
			lines := r.wrapText(sz, avail, text, 2)
			if len(lines) > 1 {
				r.cn(c.Img, x, b1, sz, lines[0], colText, p, 1)
				r.cn(c.Img, x, b2, sz, lines[1], colText, p, 1)
				return
			}
		}
		r.cn(c.Img, x, b1, size, r.elide(size, avail, text), colText, p, 1)
	}
	// 聊天中不占一行写「电源键退出」—— 空间留给第二行字幕；
	// 会话结束时才提示，那时不差这一行。
	botB2 := chatBotBase2
	if v.Active {
		botB2 = 106
	}
	// 还没听清你说话时不占位：阶段行已经写着「在听，请说」，
	// 再来一行「你 …」是重复信息。两个都空时给一句引导，免得整屏空着。
	if v.You != "" {
		drawSpeech("你", chatYouBase, chatYouBase2, chatYouMaxSize, v.You, p.accent, p.white)
	} else if v.Bot == "" || !v.Active {
		if v.Active {
			hint := "说点什么，比如「放首稻香」"
			r.cn(c.Img, chatTextX, chatYouBase, r.fit(10, chatTextRight-chatTextX, hint), hint, p.dim, p, 1)
		}
	}
	// 未绑定时云端自己会用英文播报 "Please log in ... verification code"，
	// 那句话又长又挤；屏幕优先给中文绑定提示更好读。绑定完成后
	// ActivationCode 为空，这一行照常还给「智」的字幕。
	showBind := v.ActivationCode != "" &&
		(v.Bot == "" || strings.Contains(strings.ToLower(v.Bot), "verification code"))
	if showBind {
		drawSpeech("绑定", chatBotBase, botB2, 11,
			"到 xiaozhi.me 输入 "+v.ActivationCode,
			p.accent, rgb(0xFF, 0xD1, 0x66))
	} else if v.Bot != "" {
		drawSpeech("智", chatBotBase, botB2, chatBotMaxSize, v.Bot, p.accent, p.white)
	}

	if !v.Active {
		r.cn(c.Img, chatTextX, chatHintBase, 9, "电源键回时钟", p.dim, p, 1)
	}

	r.drawStatusBar(c, st, p)
}

func (r *Renderer) drawChatFace(c *fb.Canvas, v ChatInfo, p palette, tick int) {
	cx, cy, rad := chatFaceCX, chatFaceCY, chatFaceR
	chatDisc(c, cx, cy, rad, p.panel)
	chatRing(c, cx, cy, rad, p.accent)

	eye, lip := p.white, p.accent
	eyeY, eyeH, eyeW := cy-4, 4, 4
	lx, rx := cx-7, cx+4 // 左眼/右眼的左边界

	eyeOpen := func() {
		c.Rect(lx, eyeY, lx+eyeW-1, eyeY+eyeH-1, eye)
		c.Rect(rx, eyeY, rx+eyeW-1, eyeY+eyeH-1, eye)
	}
	eyeShut := func(col color.RGBA) {
		c.Rect(lx, eyeY+1, lx+eyeW-1, eyeY+2, col)
		c.Rect(rx, eyeY+1, rx+eyeW-1, eyeY+2, col)
	}
	smile := func() {
		c.Rect(cx-4, cy+7, cx+4, cy+7, lip)
		c.Rect(cx-5, cy+6, cx-5, cy+6, lip)
		c.Rect(cx+5, cy+6, cx+5, cy+6, lip)
	}

	switch {
	case !v.Active:
		// 会话结束：闭眼打盹
		eyeShut(p.dim)
		c.Rect(cx-3, cy+7, cx+3, cy+7, p.dim)

	case v.Phase == "listening", v.Phase == "connecting":
		// 在听 / 刚接通：都睁眼，每 2.5 秒眨一下
		if tick%10 == 0 {
			eyeShut(eye)
		} else {
			eyeOpen()
		}
		smile()

	case v.Phase == "thinking":
		// 在想：眯眼 + 头顶三个点轮流亮
		c.Rect(lx, eyeY+1, lx+eyeW-1, eyeY+2, eye)
		c.Rect(rx, eyeY+1, rx+eyeW-1, eyeY+2, eye)
		for i := 0; i < 3; i++ {
			col := p.dim
			if i == tick%3 {
				col = lip
			}
			x := cx - 7 + i*7
			c.Rect(x, cy-12, x+1, cy-11, col)
		}
		c.Rect(cx-1, cy+6, cx+1, cy+7, lip)

	case v.Phase == "speaking":
		// 在说：嘴型三档循环，看着像真的在讲话
		eyeOpen()
		switch tick % 3 {
		case 0: // 小
			c.Rect(cx-3, cy+6, cx+3, cy+7, lip)
		case 1: // 中
			c.Rect(cx-3, cy+5, cx+3, cy+8, lip)
			c.Rect(cx-2, cy+6, cx+2, cy+7, p.bg)
		default: // 大
			c.Rect(cx-2, cy+4, cx+2, cy+8, lip)
			c.Rect(cx-1, cy+5, cx+1, cy+7, p.bg)
		}

	case v.Phase == "music":
		// 听歌：闭眼笑 + 右边飘音符
		eyeShut(eye)
		smile()
		ny := cy - 8 + (tick%2)*3
		c.Rect(cx+9, ny, cx+10, ny+1, lip)
		c.Rect(cx+10, ny-4, cx+10, ny, lip)

	default:
		// 重连中：没精神的样子
		eyeShut(p.dim)
		c.Rect(cx-3, cy+7, cx+3, cy+7, p.dim)
	}
}

func chatDisc(c *fb.Canvas, cx, cy, rad int, col color.RGBA) {
	for y := -rad; y <= rad; y++ {
		dx := int(math.Sqrt(float64(rad*rad - y*y)))
		c.Rect(cx-dx, cy+y, cx+dx, cy+y, col)
	}
}

func chatRing(c *fb.Canvas, cx, cy, rad int, col color.RGBA) {
	for a := 0.0; a < 2*math.Pi; a += 0.03 {
		x := cx + int(math.Round(math.Cos(a)*float64(rad)))
		y := cy + int(math.Round(math.Sin(a)*float64(rad)))
		c.Rect(x, y, x, y, col)
	}
}

// wrapText 按像素宽度折行，最多 maxLines 行；最后一行的剩余内容用省略号收尾。
func (r *Renderer) wrapText(size, avail int, s string, maxLines int) []string {
	rs := []rune(strings.TrimSpace(s))
	var out []string
	for len(rs) > 0 && len(out) < maxLines {
		n := len(rs)
		for n > 0 && r.CN.Width(size, string(rs[:n])) > avail {
			n--
		}
		if n <= 0 {
			n = 1
		}
		if len(out) == maxLines-1 && n < len(rs) {
			// 最后一行放不下剩下的，退一个字给省略号
			for n > 1 && r.CN.Width(size, string(rs[:n])+"…") > avail {
				n--
			}
			out = append(out, string(rs[:n])+"…")
			return out
		}
		out = append(out, string(rs[:n]))
		rs = rs[n:]
	}
	return out
}
