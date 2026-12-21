package render

// 屏幕上的「机器人伙伴」页：全程序化绘制，不依赖任何位图资源。
// 圆润机身 + 大眼睛 + 腮红 + 表情粒子，按养成状态实时组合；
// 经典模式则改为播放 /opt/aku/web/emotions 的 BMP 帧序列。
//
// M5：表情库扩到 32 种，五官拆成「眼型 + 嘴型 + 眉毛 + 粒子」四层参数，
// 再叠加持续的眼珠游移、耳朵抖动、平滑眨眼、说话口型和换表情时的弹跳，
// 让待机画面自己也一直在动。

import (
	"image"
	"image/color"
	"math"
	"strings"
	"sync"
	"time"

	"akucenter/internal/fb"
	"akucenter/internal/pet"
)

// PetFrameInterval 同时用于动画帧号与渲染循环休眠，两者必须一致。
// M6 提到 12fps：蹦跳 / 摇头 / 眼珠扫视这类快动作才不会有跳帧感；
// 绘制仍走缓存底图 + SDF 批量填充，CPU 实测仍在可接受范围。
const PetFrameInterval = 83 * time.Millisecond

// 配色改成初音未来 Q 版：青绿双马尾 + 白无袖上衣 + 深色百褶裙。
// shell / shell2 沿用旧名，分别代表皮肤与皮肤阴影，其它绘制代码不用改。
var petCol = struct {
	bgTop, bgBot, panel, shell, shell2, outline, eye, white, blush,
	mint, mint2, pink, gold, cyan, text, dim, hair, hair2, hairHi, iris, irisDeep, outfit, outfit2, sleeve, brow,
	hairDeep, shirt2, sock, boot color.RGBA
}{
	bgTop: rgb(0x10, 0x1B, 0x3A), bgBot: rgb(0x05, 0x08, 0x12),
	panel: rgb(0x0A, 0x10, 0x24), shell: rgb(0xFF, 0xE7, 0xDB),
	shell2: rgb(0xF2, 0xC6, 0xB5), outline: rgb(0x1E, 0x2A, 0x46),
	eye: rgb(0x16, 0x22, 0x3C), white: rgb(0xFF, 0xFF, 0xFF),
	blush: rgb(0xFF, 0x86, 0xA5), mint: rgb(0x3E, 0xD6, 0xCB),
	mint2: rgb(0x27, 0xA3, 0x9A), pink: rgb(0xFF, 0x74, 0xA2),
	gold: rgb(0xFF, 0xCE, 0x54), cyan: rgb(0x74, 0xEC, 0xE6),
	text: rgb(0xF0, 0xF6, 0xFF), dim: rgb(0xA6, 0xB8, 0xD8),
	hair: rgb(0x45, 0xD9, 0xCE), hair2: rgb(0x22, 0x96, 0x90),
	hairHi: rgb(0x9C, 0xF6, 0xEE), iris: rgb(0x2E, 0xD8, 0xC9),
	// 小眼睛专用的深青：Q 版的大眼有瞳孔和眼睑压着，#2ED8C9 够用；
	// 4~8px 的小眼只有三层色，太亮的虹膜会糊成一团白
	irisDeep: rgb(0x1B, 0x7E, 0x84),
	outfit:   rgb(0xF7, 0xFA, 0xFF), outfit2: rgb(0x2A, 0x31, 0x45),
	// 袖套比背景（#101B3A）亮一档，不然深色袖子在深色背景上直接消失
	sleeve: rgb(0x39, 0x44, 0x63),
	brow:   rgb(0x7C, 0x4C, 0x44),
	// 半身版（bust）专用：发色三阶再压出一档最深的，头大了以后
	// 只有「主色 + 暗部」两级会把头发画成一块平板。
	hairDeep: rgb(0x0F, 0x5C, 0x69), shirt2: rgb(0xC3, 0xD3, 0xE8),
	sock: rgb(0x1E, 0x24, 0x36), boot: rgb(0x14, 0x19, 0x28),
}

func alpha(c color.RGBA, a uint8) color.RGBA { c.A = a; return c }

// drawPet 是 page=pet 的整屏绘制入口。
func (r *Renderer) drawPet(c *fb.Canvas, now time.Time, p palette) {
	if r.Pet == nil {
		c.Fill(p.bg)
		r.CN.DrawBold(c.Img, 8, 70, 12, "机器人伙伴未初始化", p.white, 1)
		return
	}
	v := r.Pet.Frame(now)
	if v.Mode == "classic" {
		r.drawLegacy(c, v, p)
		return
	}
	r.drawPetBG(c, now, v)
	switch v.Style {
	case "miku":
		r.drawMikuChibi(c, now, v)
	case "semi":
		r.drawFigureBust(c, now, v, rigBustSemi)
	case "real":
		r.drawFigureBust(c, now, v, rigBustReal)
	default:
		r.drawRobotChibi(c, now, v) // Q 版：M9/M10 定稿，代码原样保留
	}
	r.drawPetHUD(c, v, p, now)
}

// ---------------- 背景与 HUD ----------------

var (
	petBGOnce sync.Once
	petBG     *image.RGBA
)

func petBackground() *image.RGBA {
	petBGOnce.Do(func() {
		tmp := &fb.Canvas{Img: image.NewRGBA(image.Rect(0, 0, fb.Width, fb.Height))}
		tmp.VGrad(petCol.bgTop, petCol.bgBot)
		petBG = tmp.Img
	})
	return petBG
}

func (r *Renderer) drawPetBG(c *fb.Canvas, now time.Time, v pet.View) {
	c.CopyFrom(petBackground()) // 渐变底图只生成一次，每帧整块复制
	t := float64(now.UnixMilli()) / 1000.0
	stars := [][3]float64{
		{18, 28, 0.3}, {44, 22, 1.7}, {132, 30, 2.9}, {148, 62, 0.9},
		{24, 78, 3.4}, {138, 96, 2.1}, {70, 26, 4.2}, {108, 34, 5.1},
		{12, 104, 1.2}, {152, 108, 3.8},
	}
	for i, s := range stars {
		x := s[0] + math.Sin(t*0.7+s[2])*1.8
		y := s[1] + math.Cos(t*0.5+s[2])*1.6
		a := uint8(60 + 105*(0.5+0.5*math.Sin(t*1.5+s[2])))
		c.Disc(x, y, 1.0, alpha(petCol.white, a))
		if i%3 == 0 {
			c.Disc(x, y, 2.6, alpha(petCol.cyan, uint8(float64(a)*0.32)))
		}
		if i%4 == 0 {
			c.Star(x, y, 2.2, alpha(petCol.gold, uint8(float64(a)*0.75)))
		}
	}
	_ = v
}

func (r *Renderer) drawPetHUD(c *fb.Canvas, v pet.View, p palette, now time.Time) {
	// 顶栏：呼吸指示灯 + 名字等级 + 亲密度
	c.Rect(0, 0, fb.Width-1, 18, alpha(petCol.panel, 210))
	c.HLine(18, 8, 154, alpha(petCol.outline, 220))
	t := float64(now.UnixMilli()) / 1000.0
	beat := uint8(120 + 135*(0.5+0.5*math.Sin(t*2.4)))
	c.Disc(5, 9, 1.8, alpha(petCol.mint, beat))
	name := v.Name + "  Lv." + itoa(v.Level)
	r.CN.DrawBold(c.Img, 12, 13, 10, r.truncate(10, 94, name), petCol.text, 1)
	r.CN.DrawBoldRight(c.Img, 154, 13, 9, "亲密 "+itoa(v.Bond), petCol.mint, 1)

	// 底栏：当前台词 + 经验进度
	c.Rect(0, 118, fb.Width-1, fb.Height-1, alpha(petCol.panel, 238))
	c.HLine(117, 8, 154, alpha(petCol.outline, 220))
	line := v.EmoteText
	if line == "" {
		line = v.MoodText
	}
	r.CN.DrawBold(c.Img, 8, 128, 9, r.truncate(9, 104, line), petCol.text, 1)
	bx, by, bw := 112, 125, 42
	c.RoundRect(float64(bx), float64(by), float64(bx+bw), float64(by+4), 2, alpha(petCol.outline, 255))
	ratio := float64(v.Exp) / float64(v.ExpNeed)
	if ratio > 1 {
		ratio = 1
	}
	if ratio > 0.02 {
		c.RoundRect(float64(bx), float64(by), float64(bx)+float64(bw)*ratio, float64(by+4), 2, petCol.mint)
	}
	r.CN.DrawBoldRight(c.Img, 154, 121, 7, "EXP "+itoa(v.Exp)+"/"+itoa(v.ExpNeed), petCol.dim, 1)
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	neg := n < 0
	if neg {
		n = -n
	}
	var b [12]byte
	i := len(b)
	for n > 0 {
		i--
		b[i] = byte('0' + n%10)
		n /= 10
	}
	if neg {
		i--
		b[i] = '-'
	}
	return string(b[i:])
}

// ---------------- 表情参数表 ----------------

type faceSpec struct {
	eyes, mouth, brows, extra, prop string
	tilt, blush, sway               float64
}

// faces 是「表情 → 五官组合」的参数表。60 套日常全靠五个自由度组合：
// eyes（眼型）/ mouth（嘴型）/ brows（眉）/ extra（飘的粒子）/ prop（手里的东西）。
// prop 由 drawPetProp 现画，不用位图，所以同一套道具在压缩/拉伸形变下也不变形。
var faces = map[string]faceSpec{
	// Lv.1
	"greet":   {"round", "smile", "", "notes", "wave", 0, 1, 0},
	"blink":   {"round", "smile", "", "", "", 0, 1, 0},
	"happy":   {"arc", "big", "", "notes", "", 0, 1, 0},
	"shy":     {"round", "wave", "", "hearts", "", 0, 1.7, 0},
	"curious": {"wide", "o", "up", "", "", 1.9, 1, 0},
	"wink":    {"wink", "cat", "", "sparkle", "", 0.7, 1.2, 0},
	"look":    {"round", "flat", "", "", "", 1.1, 1, 0.7},
	"hum":     {"arc", "hum", "", "notes", "", 0, 1, 0.5},
	// Lv.2
	"sleepy": {"half", "yawn", "", "zzz", "", 0.5, 1, 0},
	"love":   {"heart", "big", "", "hearts", "", 0, 1.5, 0.4},
	"eat":    {"arc", "chew", "", "crumbs", "bowl", 0, 1, 0},
	"giggle": {"arc", "grin", "", "sparkle", "", 0.5, 1.2, 0.8},
	"tongue": {"round", "tongue", "", "", "", 0, 1, 0.5},
	"pout":   {"squint", "kiss", "", "", "", 0, 1, 0},
	"wake":   {"half", "yawn", "", "", "sun", 0.7, 1.3, 0},
	"brush":  {"arc", "talk", "", "foam", "brush", 0.5, 1, 0},
	// Lv.3
	"surprise": {"wide", "o", "up", "sparkle", "", 0, 1, 0},
	"excited":  {"star", "big", "", "stars", "", 0, 1.2, 1.0},
	"sad":      {"droop", "frown", "worry", "tear", "", 0, 1, 0},
	"think":    {"up", "flat", "worry", "bubbles", "", 1.2, 1, 0},
	"dazzle":   {"sparkleEye", "smile", "", "sparkle", "", 0, 1.3, 0.4},
	"dizzy":    {"spiral", "wave", "", "stars", "", 2.4, 1, 1.6},
	"milk":     {"round", "flat", "", "milkstach", "milk", 0.3, 1.1, 0},
	"tea":      {"arc", "sip", "", "", "tea", 0.4, 1.1, 0},
	// Lv.4
	"angry":   {"squint", "frown", "angry", "", "", 0, 1, 0},
	"sleep":   {"closed", "yawn", "", "zzz", "", 0.4, 1, 0},
	"proud":   {"squint", "grin", "up", "sparkle", "", 0.8, 1.2, 0},
	"cry":     {"cry", "frown", "worry", "tears", "", 0, 1, 0},
	"stretch": {"closed", "yawn", "", "", "", 0.3, 1.1, 0},
	"sunny":   {"arc", "smile", "", "sparkle", "sun", 0.6, 1.2, 0},
	"rain":    {"droop", "wave", "worry", "rain", "raincloud", 0.5, 1, 0},
	"book":    {"half", "flat", "", "", "book", 0.4, 1, 0},
	// Lv.5
	"sing":    {"arc", "talk", "", "notes", "mic", 0.6, 1, 1.2},
	"spin":    {"arc", "big", "", "stars", "", 2.2, 1, 2.4},
	"levelup": {"star", "big", "", "stars", "", 0, 1, 1.2},
	"dance":   {"arc", "talk", "", "notes", "", 2.0, 1, 2.2},
	"sparkle": {"sparkleEye", "smile", "", "stars", "", 0.5, 1.2, 0.6},
	"cool":    {"cool", "grin", "", "", "", 0, 1, 0},
	"swoon":   {"heart", "wave", "", "hearts", "", 1.5, 1.5, 0.6},
	"bubble":  {"half", "o", "", "bubbles", "", 0.5, 1, 0},
	// Lv.6
	"noodle":   {"half", "slurp", "", "steam", "noodle", 0.4, 1.1, 0},
	"icecream": {"sparkleEye", "tongue", "", "", "icecream", 0.5, 1.2, 0},
	"cake":     {"arc", "chew", "", "crumbs", "cake", 0.4, 1.2, 0},
	"photo":    {"wink", "cat", "", "sparkle", "camera", 0.8, 1.1, 0},
	"game":     {"sparkleEye", "grin", "", "", "pad", 0.6, 1, 0},
	"phone":    {"half", "flat", "", "bubbles", "phone", 1.0, 1, 0},
	"flower":   {"arc", "smile", "", "water", "can", 0.5, 1.1, 0},
	"cat":      {"round", "cat", "", "notes", "catbowl", 0.4, 1.2, 0},
	// Lv.7
	"homework": {"up", "flat", "worry", "", "notebook", 1.1, 1, 0},
	"dream":    {"closed", "smile", "", "zzz", "cloud", 0.6, 1.2, 0},
	"moon":     {"round", "smile", "", "stars", "moon", 0.8, 1, 0},
	"star":     {"up", "o", "", "stars", "point", 1.4, 1, 0},
	"gift":     {"star", "big", "", "sparkle", "gift", 0.5, 1.2, 0},
	"late":     {"wide", "o", "worry", "sweat", "clock", 1.2, 1, 0},
	"lost":     {"round", "wave", "worry", "question", "glass", 1.6, 1, 0},
	"cold":     {"closed", "wave", "", "snow", "scarf", 0.5, 1, 0},
	// Lv.8
	"hug":    {"arc", "big", "", "hearts", "openarms", 0, 1.4, 0},
	"hot":    {"half", "yawn", "", "sweat", "fan", 0.6, 1.4, 0},
	"cook":   {"arc", "hum", "", "steam", "pot", 0.5, 1.1, 0},
	"charge": {"closed", "smile", "", "bolt", "battery", 0.3, 1, 0},
}

func specOf(id string) faceSpec {
	if s, ok := faces[id]; ok {
		return s
	}
	return faces["blink"]
}

// ---------------- 待机动作与形变 ----------------

// petXform 把「设计坐标」映射到屏幕坐标，统一施加平移与挤压拉伸。
// 中心取 (81,66)，这样拉伸时头、身体、五官、耳朵、天线始终对得上。
type petXform struct{ dx, dy, sx, sy float64 }

func (x petXform) X(v float64) float64 { return 81 + (v-81)*x.sx + x.dx }
func (x petXform) Y(v float64) float64 { return 66 + (v-66)*x.sy + x.dy }

func ease(u float64) float64 {
	if u < 0 {
		u = 0
	} else if u > 1 {
		u = 1
	}
	return u * u * (3 - 2*u)
}

func hash01(n float64) float64 {
	x := math.Sin(n*12.9898+78.233) * 43758.5453
	return x - math.Floor(x)
}

// saccade 模拟「盯一会儿 → 快速扫一眼」的眼珠运动，比连续正弦更像活的。
func saccade(t, seed, period, amp float64) float64 {
	u := t / period
	i, f := math.Floor(u), u-math.Floor(u)
	a := (hash01(i+seed)*2 - 1) * amp
	b := (hash01(i+1+seed)*2 - 1) * amp
	return a + (b-a)*ease(math.Min(1, f/0.18))
}

type motionState struct {
	dx, dy, sx, sy  float64
	tilt, gaze, arm float64
	mouth, extra    string
	blink           float64
}

// motionOf 把「当前待机动作 + 时间」变成一组形变参数。
// 底层永远有呼吸 / 摆动 / 表情弹跳，特殊动作只是叠在上面。
func motionOf(v pet.View, now time.Time, t float64) motionState {
	m := motionState{sx: 1, sy: 1, blink: 1}
	b := math.Sin(t * 2 * math.Pi / 2.9)
	m.sx += 0.020 * b
	m.sy -= 0.020 * b
	m.dx = 1.5*math.Sin(t*0.62) + 0.7*math.Sin(t*1.37+1.2)
	m.dy = 1.8*math.Sin(t*2*math.Pi/3.2) + 0.5*math.Sin(t*2*math.Pi/1.7+0.8)
	m.tilt = 0.8*math.Sin(t*0.9) + 0.5*math.Sin(t*2.3+0.4)

	age := now.Sub(time.UnixMilli(v.EmoteSince)).Seconds()
	if age >= 0 && age < 0.75 { // 换表情时整个人弹一下
		q := math.Sin(math.Pi * age / 0.75)
		m.dy -= 5.0 * q
		m.sx += 0.035 * q
		m.sy -= 0.035 * q
	}
	if v.MotionDur <= 0 {
		return m
	}
	ma := now.Sub(time.UnixMilli(v.MotionSince)).Seconds()
	if ma < 0 || ma > v.MotionDur {
		return m
	}
	u := ma / v.MotionDur
	win := math.Min(1, math.Min(ma/0.18, (v.MotionDur-ma)/0.28))
	switch v.Motion {
	case "stretch": // 伸懒腰：竖向拉长、手臂上举、打哈欠
		k := math.Sin(math.Pi*u) * win
		m.sy += 0.11 * k
		m.sx -= 0.07 * k
		m.dy -= 3 * k
		m.arm = 12 * k
		m.mouth = "yawn"
		m.blink = 1 - 0.65*k
	case "peek": // 左右张望：头大幅平移，眼珠追着走
		k := math.Sin(2*math.Pi*u) * win
		m.dx += 7 * k
		m.tilt += 3 * k
		m.gaze = 4.5 * k
		m.mouth = "flat"
	case "hop": // 连跳两下，落地时压扁
		h := math.Max(0, math.Sin(2*math.Pi*2*u)) * win
		land := math.Max(0, -math.Sin(2*math.Pi*2*u)) * win
		m.dy -= 11 * h
		m.sy -= 0.09 * land
		m.sx += 0.07 * land
		m.arm = 7 * h
	case "shake": // 快速摇头
		k := math.Sin(2*math.Pi*3*u) * win
		m.tilt += 5.5 * k
		m.dx += 1.2 * k
		m.gaze = -2 * k
	case "nod": // 打瞌睡点头
		k := math.Abs(math.Sin(2*math.Pi*2*u)) * win
		m.dy += 3.2 * k
		m.blink = 1 - 0.45*k
		m.mouth = "smile"
	case "swirl": // 转身：横向压缩模拟侧身，撒一圈星星
		s := 0.58 + 0.42*math.Abs(math.Cos(math.Pi*u))
		m.sx = s
		m.dx += 2.5 * math.Sin(2*math.Pi*u) * win
		m.arm = 5 * math.Sin(math.Pi*u)
		m.extra = "stars"
	case "breeze": // 随风轻摆
		m.dx += 2.8 * math.Sin(2*math.Pi*u) * win
		m.tilt += 1.8 * math.Sin(2*math.Pi*u+0.5) * win
	}
	return m
}

// ---------------- 机器人本体（初音未来 Q 版） ----------------

// tailCurve 返回一条马尾的中心线：三次贝塞尔 + 随呼吸的摆动。
// 参数 side 为 -1（左）/ +1（右），sway 是当前帧的横向摆幅。
func tailCurve(side, sway float64) func(u float64) (float64, float64) {
	x0, y0 := 81+side*27, 40.0
	x1, y1 := 81+side*50, 33.0
	x2, y2 := 81+side*57, 84.0
	x3, y3 := 81+side*38, 105.0
	return func(u float64) (float64, float64) {
		w := 1 - u
		mx := w*w*w*x0 + 3*w*w*u*x1 + 3*w*u*u*x2 + u*u*u*x3
		my := w*w*w*y0 + 3*w*w*u*y1 + 3*w*u*u*y2 + u*u*u*y3
		return mx + side*sway*u*u*0.9, my
	}
}

// tailWidth 是马尾沿长度方向的半径：根部 3.2px 起，30% 处最粗 11.6px，
// 之后单调收到 1.2px —— 「中间粗两头尖」才是发束，等宽就是水管。
func tailWidth(u float64) float64 {
	if u < 0.30 {
		return 3.2 + 7.4*(u/0.30)
	}
	v := (u - 0.30) / 0.70
	return 1.2 + 10.4*(1-math.Pow(v, 1.6))
}

// drawRobotChibi 画的是「青绿双马尾 + 耳机 + 白上衣 + 百褶裙」的 Q 版造型：
// 大头小身、发梢跟着呼吸摆，五官仍然是参数化的 32 种表情。
// M11 起它只负责 chibi 这一个「造型版本」，另外两版走 drawFigure。
func (r *Renderer) drawRobotChibi(c *fb.Canvas, now time.Time, v pet.View) {
	t := float64(now.UnixMilli()) / 1000.0
	sp := specOf(v.Emote)
	m := motionOf(v, now, t)
	tr := petXform{dx: m.dx + m.tilt*0.55, dy: m.dy, sx: m.sx, sy: m.sy}
	X, Y := tr.X, tr.Y
	s := math.Sqrt(m.sx * m.sy)
	hx := tr.dx // 粒子层用同一个水平偏移

	// 局部绘图助手：所有坐标都过一遍 X/Y，半径按形变缩放。
	rr := func(x0, y0, x1, y1, rad float64, col color.RGBA) {
		c.RoundRect(X(x0), Y(y0), X(x1), Y(y1), rad*s, col)
	}
	rrs := func(x0, y0, x1, y1, rad, w float64, col color.RGBA) {
		c.RoundRectStroke(X(x0), Y(y0), X(x1), Y(y1), rad*s, w*s, col)
	}
	disc := func(x, y, rad float64, col color.RGBA) { c.Disc(X(x), Y(y), rad*s, col) }
	ring := func(x, y, rad, w float64, col color.RGBA) { c.Ring(X(x), Y(y), rad*s, w*s, col) }
	line := func(x0, y0, x1, y1, w float64, col color.RGBA) {
		c.Line(X(x0), Y(y0), X(x1), Y(y1), w*s, col)
	}

	// 影子留在地面，跳得越高越小越淡
	shrink := math.Max(0.55, math.Min(1.1, 1+m.dy*0.028))
	c.Ellipse(81, 117.6, 29*shrink, 3.4*shrink, alpha(rgb(0, 0, 0), uint8(112*shrink)))

	// ---- 双马尾：从头顶两侧扎起，先向外甩再垂下 ----
	// 参考图里发量很大、扎点很高。中心线用三次贝塞尔：P0 藏在发顶侧后方，
	// P1 大幅外扩并略高于发顶，P2 落在最外侧，P3 往回收一点落到裙摆两侧。
	// 宽度按「根部细 → 30% 处最粗 11.6px → 发梢收成 1.2px」变化，
	// 只做等宽就会变成两根柱子（M9 就是这样）。
	sway := 3.2*math.Sin(t*1.5) + 1.3*math.Sin(t*0.81+0.9)
	for _, side := range []float64{-1, 1} {
		bez := tailCurve(side, sway)
		// 只铺一层同色：两层圆盘（深底 + 偏内侧的亮层）会在交界处
		// 留下每 4px 一个的月牙，看起来像竹节 / 鱼鳞。
		for k := 0; k <= 30; k++ {
			u := float64(k) / 30
			mx, my := bez(u)
			c.Disc(X(mx), Y(my), tailWidth(u)*s, petCol.hair)
		}
		// 外缘描边：沿外轮廓的折线，用发影色压一道，形状立刻有厚度
		for k := 0; k < 14; k++ {
			u0 := 0.04 + 0.92*float64(k)/14
			ax, ay := bez(u0)
			bx2, by2 := bez(u0 + 0.075)
			w0, w1 := tailWidth(u0)*0.86, tailWidth(u0+0.075)*0.86
			c.Line(X(ax+side*w0), Y(ay), X(bx2+side*w1), Y(by2), 1.3*s,
				alpha(petCol.hair2, 195))
		}
		// 分股：中间一道发影线 + 内侧一道高光，马尾才有「几束头发」的层次，
		// 单色填充看起来是一块布。
		for k := 0; k < 6; k++ {
			u0 := 0.12 + 0.50*float64(k)/6
			ax, ay := bez(u0)
			bx2, by2 := bez(u0 + 0.05)
			off := tailWidth(u0)
			c.Line(X(ax+side*off*0.12), Y(ay), X(bx2+side*off*0.12), Y(by2), 1.1*s,
				alpha(petCol.hair2, 85))
			c.Line(X(ax-side*off*0.44), Y(ay-1.4), X(bx2-side*off*0.44), Y(by2-1.4), 1.1*s,
				alpha(petCol.hairHi, 105))
		}
		// 发梢：三根长短不一的发丝，越往外越短，末端自然散开
		ex, ey := bez(1)
		for j := 0; j < 3; j++ {
			ox := (float64(j) - 1) * 2.2 * side
			l := 4.5 + float64(2-j)*2.6
			c.Line(X(ex+ox*0.4), Y(ey-9), X(ex+ox), Y(ey+l), (2.0-float64(j)*0.35)*s, petCol.hair)
		}
	}

	// ---- 手臂：分离式深色袖套（腕口青绿收边）+ 小手 ----
	raise := v.Emote == "greet" || v.Emote == "excited" || v.Emote == "levelup" ||
		v.Emote == "spin" || v.Emote == "dance" || v.Emote == "sing" ||
		v.Emote == "sparkle" || v.Emote == "happy" || v.Emote == "wink"
	wave := math.Sin(t*2*math.Pi/0.85) * 3.2
	handY, rightY := 102.0, 102.0+wave*0.3
	if raise {
		// 抬手不要抬到脸旁边：162px 上会读成「鬓发里插了一条黑带」。
		// 改成「向两侧张开」，既像欢呼，也不会挡住下巴和鬓发。
		handY -= 3 + wave*0.45
		rightY -= 2 + wave*0.3
	}
	handY -= m.arm
	rightY -= m.arm * 0.7
	// 袖套先画：肩点固定在上衣两侧，腕点决定手臂方向。抬手时整条手臂
	// 转成横向（腕点外移、手再往外一格），比「垂直上抬到脸旁」干净得多。
	lw, lwY := 58.0, handY-5.5   // 左腕
	rw, rwY := 104.0, rightY-5.5 // 右腕
	lh, lhY := lw, handY         // 左手
	rh, rhY := rw, rightY        // 右手
	if raise {
		lw, lwY, lh, lhY = 51.5, 95.0, 47.0, 95.5
		rw, rwY, rh, rhY = 110.5, 95.0, 115.0, 95.5
	}
	c.Line(X(60), Y(91), X(lw), Y(lwY), 8.4*s, petCol.sleeve)
	c.Line(X(102), Y(91), X(rw), Y(rwY), 8.4*s, petCol.sleeve)

	// ---- 身体：白无袖上衣 + 青绿领带 + 深色百褶裙 ----
	rr(76, 82, 86, 95, 3, petCol.shell) // 脖子
	rr(64, 91, 98, 109, 6, petCol.outfit)
	rrs(64, 91, 98, 109, 6, 1.0, alpha(petCol.outline, 120))
	// 百褶裙用三层递宽的矩形叠出 A 字，等宽的方块看着像桶
	rr(63.5, 103.5, 98.5, 109, 3, petCol.sleeve)
	rr(62.0, 108, 100.0, 113, 2, petCol.sleeve)
	rr(60.0, 112, 102.0, 117, 2, petCol.sleeve)
	line(63.5, 104.2, 98.5, 104.2, 1.4, petCol.mint)
	for x := 67.0; x <= 96; x += 5.5 {
		line(x, 106, x-1.4, 116, 0.7, alpha(petCol.hairHi, 72))
	}
	line(61.5, 116.2, 100.5, 116.2, 1.0, alpha(petCol.mint, 175))
	// V 形青绿领口 + 领带
	line(73.5, 91.5, 81, 99, 2.4, petCol.mint)
	line(88.5, 91.5, 81, 99, 2.4, petCol.mint)
	line(74.5, 91.8, 81, 96.4, 0.8, alpha(petCol.white, 210))
	line(87.5, 91.8, 81, 96.4, 0.8, alpha(petCol.white, 210))
	disc(81, 99.4, 1.9, petCol.mint)
	line(81, 100.4, 78.8, 107.4, 2.3, petCol.mint)
	line(81, 100.4, 83.2, 107.4, 2.3, petCol.mint)

	// 手画在身体之后：腕口一枚青绿圆环当袖口收边，手再往外一格
	ring(lw, lwY, 4.2, 1.4, petCol.mint)
	ring(rw, rwY, 4.2, 1.4, petCol.mint)
	disc(lh, lhY, 4.4, petCol.shell)
	ring(lh, lhY, 4.4, 0.9, petCol.shell2)
	disc(rh, rhY, 4.4, petCol.shell)
	ring(rh, rhY, 4.4, 0.9, petCol.shell2)

	// ---- 头发：后发 → 脸 → 刘海 → 鬓发 → 呆毛 ----
	c.Ellipse(X(81), Y(58), 38*m.sx, 33*m.sy, petCol.hair)
	// 发顶高光：沿头顶的一段弧，比散点更像有光泽的头发
	c.Arc(X(81), Y(58), 31*s, 2.2*s, 212, 328, alpha(petCol.hairHi, 72))
	c.Ellipse(X(81), Y(67), 31*m.sx, 24*m.sy, petCol.shell)
	// ---- 耳机：细横梁 + 有棱角的方形耳罩（黑底、内缘品红）+ 麦克风 ----
	c.Arc(X(81), Y(62), 34*s, 2.6*s, 202, 338, petCol.outline)
	c.Arc(X(81), Y(62), 35.4*s, 0.9*s, 208, 332, alpha(petCol.pink, 205))
	// 参考图的耳罩是方角，不是胶囊：圆角只给 2.4，转角才醒目。
	// 位置要压在鬓发外缘（x=37..49），再往里就会盖住脸颊和腮红。
	rr(37, 47, 49, 68, 2.4, petCol.outline)
	rr(113, 47, 125, 68, 2.4, petCol.outline)
	rrs(38.2, 48.2, 47.8, 66.8, 1.6, 0.95, alpha(petCol.pink, 215))
	rrs(114.2, 48.2, 123.8, 66.8, 1.6, 0.95, alpha(petCol.pink, 215))
	rr(42.6, 52.4, 45.4, 62.8, 1.2, alpha(petCol.mint, 235))
	rr(116.6, 52.4, 119.4, 62.8, 1.2, alpha(petCol.mint, 235))
	// 刘海：八束长短不一的尖发。用「三级递细的粗线」画出来才是尖的，
	// 用一串圆盘会得到八个圆角水滴（M9 的刘海就是这样，看着像一排馒头）。
	for i, bx := range []float64{53, 62, 71, 79, 88, 97, 106, 114} {
		tip := 55.0 + []float64{1.6, -3.0, 0.2, -3.6, -1.8, -3.2, 0.4, 1.8}[i] +
			0.7*math.Sin(t*1.1+float64(i)*1.7)
		w := 7.0 - math.Abs(bx-81)*0.055
		c.Line(X(bx), Y(36.5), X(bx+0.4), Y(46), w*s, petCol.hair)
		c.Line(X(bx+0.4), Y(46), X(bx+0.9), Y(tip-4.5), w*0.62*s, petCol.hair)
		c.Line(X(bx+0.9), Y(tip-4.5), X(bx+1.2), Y(tip), w*0.30*s, petCol.hair)
	}
	// 鬓发：从太阳穴垂到下巴，末端收尖并略向外撇
	for _, side := range []float64{-1, 1} {
		x := 81 + side*31
		c.Line(X(x), Y(47), X(x+side*1.8), Y(74), 7.4*s, petCol.hair)
		c.Line(X(x+side*1.8), Y(74), X(x+side*1.4), Y(85), 4.2*s, petCol.hair)
		c.Line(X(x+side*1.4), Y(85), X(x+side*0.6), Y(90), 1.9*s, petCol.hair)
		c.Line(X(x-side*2.4), Y(51), X(x-side*1.6), Y(79), 1.0*s, alpha(petCol.hair2, 165))
	}
	// 呆毛：从发顶钻出来的一小撮，先向上再弯回来
	line(80, 33, 77.5, 26, 2.2, petCol.hair)
	line(77.5, 26, 84, 22.5, 1.7, petCol.hair)
	line(84, 22.5, 88, 23.5, 1.2, petCol.hair)

	// 麦克风：从耳罩下沿弯到下巴前面，末端一个小胶囊。
	// 这根细线是「初音」最强的识别点之一，但必须避开手和腮红。
	line(48.5, 68.5, 52.5, 78, 0.9, petCol.outline)
	line(52.5, 78, 64, 83.6, 0.9, petCol.outline)
	c.RoundRect(X(63.4), Y(82.4), X(67.2), Y(84.8), 1.2*s, petCol.outline)
	disc(64.4, 83.6, 0.6, alpha(petCol.mint, 225))

	// ---- 等级小装饰 ----
	if v.Level >= 3 {
		disc(45, 61, 1.5, alpha(petCol.mint, 200)) // 耳罩呼吸灯
		disc(117, 61, 1.5, alpha(petCol.mint, 200))
	}
	if v.Level >= 5 {
		c.Star(X(101), Y(41), 3.2*s, petCol.gold)
	}
	if v.Level >= 8 {
		// 两枚金色星形发夹别在右侧刘海根部：轮廓清楚，缩到 1 倍也不脏。
		// （早先放在发顶 y=27，会跟 HUD 的姓名分隔线撞在一起）
		c.Star(X(94), Y(45), 3.6*s, petCol.gold)
		c.Star(X(103), Y(50), 2.1*s, alpha(petCol.gold, 220))
	}

	// 平滑眨眼：3.7 秒一次，9.3 秒再补一组「双眨」，换表情时也眨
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

	// 眼珠：平时扫视，特定表情有自己的注视方向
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

	r.drawPetEyes(c, sp.eyes, open, X(65), X(97), Y(68), gx, gy, t, 1, 1, petEyeLook{})
	r.drawPetBrows(c, sp.brows, X(65), X(97), Y(68), 1)
	r.drawPetMouth(c, mouth, X(81), Y(82), t, 1)
	r.drawPetBlush(c, sp.blush, X(56), X(106), Y(78), 1)
	r.drawPetProp(c, sp.prop, tr, s, t)
	r.drawPetExtras(c, sp.extra, m.dy, hx, t)
	if m.extra != "" {
		r.drawPetExtras(c, m.extra, m.dy, hx, t+0.37)
	}
}

// ---------------- 小道具：让每套日常有自己的「场景」 ----------------
//
// 162x132 的屏上，道具必须小而准：一件东西超过 14px 就会盖住脸。
// 全部用图元现画（不用位图），所以挤压拉伸、不同等级装饰叠加都不会糊。
// 位置规律：吃的东西在身前 / 右手，头顶的东西在 y<40，环境物放两侧。
func (r *Renderer) drawPetProp(c *fb.Canvas, kind string, tr petXform, s, t float64) {
	if kind == "" {
		return
	}
	X, Y := tr.X, tr.Y
	rr := func(x0, y0, x1, y1, rad float64, col color.RGBA) {
		c.RoundRect(X(x0), Y(y0), X(x1), Y(y1), rad*s, col)
	}
	rrs := func(x0, y0, x1, y1, rad, w float64, col color.RGBA) {
		c.RoundRectStroke(X(x0), Y(y0), X(x1), Y(y1), rad*s, w*s, col)
	}
	disc := func(x, y, rad float64, col color.RGBA) { c.Disc(X(x), Y(y), rad*s, col) }
	ring := func(x, y, rad, w float64, col color.RGBA) { c.Ring(X(x), Y(y), rad*s, w*s, col) }
	line := func(x0, y0, x1, y1, w float64, col color.RGBA) {
		c.Line(X(x0), Y(y0), X(x1), Y(y1), w*s, col)
	}
	arc := func(x, y, rad, w, a0, a1 float64, col color.RGBA) {
		c.Arc(X(x), Y(y), rad*s, w*s, a0, a1, col)
	}
	rad := math.Pi / 180

	switch kind {
	case "wave": // 打招呼：手边三道弧线
		for i := 0; i < 3; i++ {
			a := uint8(210 - i*55)
			arc(112+float64(i)*4, 84, 7+float64(i)*3, 1.2, -70, 50, alpha(petCol.mint, a))
		}
	case "sun": // 晒太阳 / 起床：左上角的小太阳
		for i := 0; i < 8; i++ {
			a := float64(i) * 45
			line(25+math.Cos(a*rad)*6.0, 27+math.Sin(a*rad)*6.0,
				25+math.Cos(a*rad)*8.8, 27+math.Sin(a*rad)*8.8, 1.1, alpha(petCol.gold, 190))
		}
		disc(25, 27, 5.0, petCol.gold)
		disc(23, 25, 1.5, alpha(petCol.white, 170))
	case "bowl": // 捧碗吃饭：白碗加深色描边，否则和白上衣糊成一片
		rr(68, 94, 94, 104, 4, petCol.outfit)
		rrs(68, 94, 94, 104, 4, 1.0, alpha(petCol.outline, 220))
		c.Ellipse(X(81), Y(94.5), 13*s, 2.8*s, petCol.mint)
		c.Ellipse(X(81), Y(94), 10.5*s, 2.0*s, petCol.white)
		line(73, 94, 87, 87, 1.1, petCol.gold)
		line(76, 95, 90, 88, 1.1, petCol.gold)
		r.CN.DrawBold(c.Img, int(X(72)), int(Y(101)), 7, "饭", alpha(petCol.dim, 210), 1)
	case "brush": // 刷牙：小牙刷 + 泡沫
		line(102, 93, 91, 83, 1.7, petCol.mint)
		rr(87, 77, 92, 81, 1.2, petCol.white)
		disc(85, 76, 1.5, alpha(petCol.white, 225))
		disc(89, 74, 1.1, alpha(petCol.white, 200))
		disc(82, 74, 0.9, alpha(petCol.cyan, 200))
	case "milk": // 喝牛奶：小杯 + 嘴上的白胡子
		rr(101, 88, 110, 98, 2, petCol.white)
		rrs(101, 88, 110, 98, 2, 0.8, alpha(petCol.outline, 180))
		line(101, 92, 110, 92, 0.9, alpha(petCol.mint, 190))
		line(105, 83, 105, 88, 1.3, petCol.pink)
		disc(76.5, 85.5, 1.5, alpha(petCol.white, 235))
		disc(85.5, 85.5, 1.5, alpha(petCol.white, 235))
	case "tea": // 奶茶：杯 + 吸管 + 珍珠
		rr(100, 88, 111, 101, 2, rgb(0xE9, 0xD9, 0xC1))
		rr(100, 88, 111, 92, 2, alpha(petCol.white, 110))
		for i := 0; i < 3; i++ {
			disc(103+float64(i)*2.7, 98, 1.05, rgb(0x35, 0x26, 0x1E))
		}
		line(105, 84, 109, 74, 1.3, petCol.pink)
	case "noodle": // 吃面：深色碗 + 青绿碗口 + 金色汤面 + 筷子
		rr(68, 94, 94, 104, 4, petCol.outfit)
		rrs(68, 94, 94, 104, 4, 1.0, alpha(petCol.outline, 220))
		c.Ellipse(X(81), Y(94.5), 13*s, 2.9*s, petCol.mint)
		c.Ellipse(X(81), Y(94), 10.5*s, 2.1*s, rgb(0xFF, 0xD9, 0x9A))
		line(72, 95, 88, 85, 1.1, petCol.gold)
		line(75, 96, 91, 86, 1.1, petCol.gold)
		for i := 0; i < 3; i++ {
			ph := math.Mod(t*0.55+float64(i)*0.34, 1.0)
			disc(74+float64(i)*7, 89-ph*16, 1.2, alpha(petCol.white, uint8(130*(1-ph))))
		}
	case "icecream": // 冰淇淋：甜筒 + 球 + 融化滴
		line(102, 87, 104, 95, 1.1, petCol.gold)
		line(110, 87, 109, 95, 1.1, petCol.gold)
		line(104, 95, 109, 95, 1.0, petCol.gold)
		disc(106, 84, 4.8, petCol.pink)
		disc(104.2, 82.2, 1.5, alpha(petCol.white, 200))
		disc(108.5, 89, 0.9, alpha(petCol.pink, 200))
	case "cake": // 吃蛋糕：两层蛋糕 + 蜡烛
		rr(100, 94, 113, 102, 2, rgb(0xFF, 0xE0, 0xB2))
		rr(100, 94, 113, 96.5, 1.4, petCol.pink)
		line(106, 88, 106, 94, 1.1, petCol.white)
		disc(106, 86.2, 1.4, petCol.gold)
	case "camera": // 拍照：双手举相机
		rr(68, 88, 94, 100, 3, petCol.outline)
		disc(81, 94, 4.2, alpha(petCol.cyan, 210))
		disc(81, 94, 2.1, petCol.outline)
		rr(86.5, 90, 92, 93, 1, petCol.white)
		c.Star(X(96.5), Y(86), 2.2*s, petCol.gold)
		c.Star(X(101), Y(83), 1.4*s, alpha(petCol.gold, 190))
	case "pad": // 打游戏：手柄（加大到 36x12，否则在裙子上糊成一团）
		rr(63, 90, 99, 102, 4.5, petCol.outline)
		rr(66.5, 93.5, 73.5, 96.5, 1, petCol.mint)
		rr(68.5, 91.5, 71.5, 98.5, 1, petCol.mint)
		disc(87, 96, 2.0, petCol.pink)
		disc(92, 96, 2.0, petCol.cyan)
		disc(89.5, 92.5, 1.2, alpha(petCol.white, 200))
	case "phone": // 玩手机
		rr(101, 84, 110, 100, 2, petCol.outline)
		rr(102.5, 86, 108.5, 96, 1, alpha(petCol.cyan, 210))
		disc(105.5, 98, 0.7, petCol.dim)
		rr(112, 79, 120, 84, 2, alpha(petCol.white, 225))
		disc(112, 86, 0.9, alpha(petCol.white, 200))
	case "can": // 浇花：水壶 + 角落的小花
		line(30, 116, 30, 104, 1.1, petCol.mint)
		disc(30, 102, 3.2, petCol.pink)
		disc(30, 102, 1.3, petCol.gold)
		rr(102, 90, 112, 100, 2, petCol.mint)
		line(102, 93, 96, 88, 1.5, petCol.mint)
		for i := 0; i < 3; i++ {
			disc(95-float64(i)*2.2, 90+float64(i)*3, 0.9, alpha(petCol.cyan, 190))
		}
	case "catbowl": // 喂猫：角落一只小猫 + 饭碗
		disc(130, 104, 5.6, rgb(0xF6, 0xE8, 0xDA))
		line(124.5, 100, 126.5, 96.5, 1.5, rgb(0xF6, 0xE8, 0xDA))
		line(135.5, 100, 133.5, 96.5, 1.5, rgb(0xF6, 0xE8, 0xDA))
		disc(128, 104, 0.8, petCol.eye)
		disc(132, 104, 0.8, petCol.eye)
		disc(130, 106.5, 0.6, petCol.pink)
		rr(120, 110, 138, 115, 2, petCol.outfit)
		line(120, 110.5, 138, 110.5, 0.9, petCol.mint)
	case "notebook": // 写作业：本子 + 铅笔
		rr(68, 92, 90, 104, 1.5, petCol.white)
		rrs(68, 92, 90, 104, 1.5, 0.8, alpha(petCol.outline, 170))
		line(79, 92, 79, 104, 0.8, alpha(petCol.dim, 210))
		for i := 0; i < 3; i++ {
			line(70, 95+float64(i)*3, 76, 95+float64(i)*3, 0.7, alpha(petCol.dim, 150))
			line(82, 95+float64(i)*3, 88, 95+float64(i)*3, 0.7, alpha(petCol.dim, 150))
		}
		line(92, 86, 98, 99, 1.4, petCol.gold)
	case "cloud": // 做梦：头顶一朵云 + 泡泡链
		disc(71, 27, 5.6, alpha(petCol.white, 225))
		disc(78, 24.5, 6.6, alpha(petCol.white, 225))
		disc(86, 27, 5.0, alpha(petCol.white, 225))
		disc(92, 33, 1.9, alpha(petCol.white, 150))
		disc(96, 38, 1.3, alpha(petCol.white, 120))
	case "moon": // 看月亮：右上角月牙
		disc(137, 28, 6.8, petCol.gold)
		disc(133.5, 25, 6.0, petCol.bgTop)
		c.Star(X(146), Y(38), 1.4*s, alpha(petCol.white, 200))
	case "point": // 数星星：指着天空
		line(104, 96, 112, 88, 1.9, petCol.shell)
		c.Star(X(122), Y(78), 2.8*s, alpha(petCol.gold, 230))
		c.Star(X(131), Y(68), 2.0*s, alpha(petCol.gold, 190))
		c.Star(X(126.5), Y(88), 1.6*s, alpha(petCol.gold, 160))
	case "gift": // 拆礼物
		rr(70, 94, 92, 108, 2, petCol.pink)
		rr(79, 94, 83, 108, 0.5, petCol.gold)
		rr(70, 99, 92, 102, 0.5, petCol.gold)
		disc(77, 92, 1.9, petCol.gold)
		disc(85, 92, 1.9, petCol.gold)
	case "clock": // 要迟到：右上小闹钟
		disc(138, 30, 7.0, petCol.outfit)
		ring(138, 30, 7.0, 1.2, petCol.outline)
		line(138, 30, 138, 25.5, 1.1, petCol.outline)
		line(138, 30, 141.5, 32, 1.1, petCol.pink)
		disc(138, 30, 0.9, petCol.outline)
		disc(132.5, 24.5, 1.4, petCol.gold)
		disc(143.5, 24.5, 1.4, petCol.gold)
	case "glass": // 找东西：放大镜
		ring(118, 88, 5.8, 1.6, petCol.mint)
		disc(118, 88, 4.2, alpha(petCol.cyan, 45))
		line(122, 92, 128, 100, 2.1, petCol.outline)
	case "scarf": // 好冷：围巾
		rr(67, 87, 95, 93, 3, petCol.pink)
		rr(88, 92, 94, 103, 1.5, petCol.pink)
		line(67, 90, 95, 90, 0.8, alpha(petCol.white, 90))
	case "openarms": // 抱抱：默认手臂是垂着的，这里用斜向粗线重画成「张开」
		line(70, 95, 54, 85, 6.0, petCol.outfit2)
		line(92, 95, 108, 85, 6.0, petCol.outfit2)
		disc(51.5, 83.5, 4.8, petCol.shell)
		disc(110.5, 83.5, 4.8, petCol.shell)
		c.Heart(X(81), Y(96), 5.0*s, alpha(petCol.pink, 215))
	case "fan": // 好热：小扇子
		rr(105, 86, 119, 94, 3, alpha(petCol.cyan, 200))
		line(105, 94, 102, 100, 1.5, petCol.gold)
		for i := 0; i < 3; i++ {
			line(107, 94, 110+float64(i)*3, 87, 0.7, alpha(petCol.white, 150))
		}
	case "pot": // 做菜：锅 + 蒸汽
		disc(81, 99, 11.0, petCol.outfit)
		ring(81, 99, 11.0, 1.0, alpha(petCol.outline, 200))
		line(70, 96, 92, 96, 1.6, petCol.mint)
		rr(91, 95, 101, 98, 1, petCol.outline)
		for i := 0; i < 3; i++ {
			ph := math.Mod(t*0.5+float64(i)*0.34, 1.0)
			disc(74+float64(i)*7, 91-ph*14, 1.5, alpha(petCol.white, uint8(130*(1-ph))))
		}
	case "battery": // 充电中：电池（描边 + 70% 电量）+ 闪电
		rr(118, 84, 136, 101, 2.5, alpha(petCol.white, 225))
		rrs(118, 84, 136, 101, 2.5, 1.1, alpha(petCol.outline, 210))
		rr(136, 88.5, 138.5, 96.5, 1, alpha(petCol.white, 225))
		rr(120, 86, 131, 99, 1.5, petCol.mint)
		disc(111, 78, 1.8, petCol.gold)
		line(108, 80, 112, 87, 1.6, petCol.gold)
		line(112, 87, 108.5, 91, 1.6, petCol.gold)
		line(108.5, 91, 112, 98, 1.6, petCol.gold)
	case "mic": // 唱歌：手持麦（靠右，避开嘴角的耳机麦克风）
		line(108, 98, 104, 89, 1.4, petCol.outline)
		disc(103.4, 86.5, 2.6, petCol.outline)
		disc(103.4, 86.5, 1.6, alpha(petCol.mint, 200))
	case "raincloud": // 下雨：头顶一朵乌云往下滴水。伞在 162px 上怎么画都像发饰
		disc(105, 27, 7.4, rgb(0x54, 0x64, 0x88))
		disc(114, 24.5, 8.4, rgb(0x54, 0x64, 0x88))
		disc(122, 27.5, 6.4, rgb(0x54, 0x64, 0x88))
		disc(114, 29, 8.0, rgb(0x54, 0x64, 0x88))
		disc(111, 21.5, 2.6, alpha(petCol.white, 95))
		for k := 0; k < 3; k++ {
			ph := math.Mod(t*1.4+float64(k)*0.33, 1.0)
			line(106+float64(k)*7.5, 36+ph*12, 105+float64(k)*7.5, 39.5+ph*12, 1.1,
				alpha(petCol.cyan, uint8(235*(1-ph))))
		}
	case "book": // 看书：摊开的书
		rr(66, 92, 96, 106, 1.5, petCol.white)
		rrs(66, 92, 96, 106, 1.5, 0.8, alpha(petCol.outline, 170))
		line(81, 92, 81, 106, 0.9, alpha(petCol.dim, 210))
		for i := 0; i < 4; i++ {
			y := 95 + float64(i)*3
			line(69, y, 78, y, 0.6, alpha(petCol.dim, 150))
			line(84, y, 93, y, 0.6, alpha(petCol.dim, 150))
		}
	}
}

func (r *Renderer) drawPetBlush(c *fb.Canvas, mul, lx, rx, ey, k float64) {
	br := 5.4 * mul * k
	a := uint8(105)
	if mul > 1.2 {
		a = 175
	}
	c.Ellipse(lx, ey, br, 3.0*mul*k, alpha(petCol.blush, a))
	c.Ellipse(rx, ey, br, 3.0*mul*k, alpha(petCol.blush, a))
}

// drawPetEyes 把眼型参数化成 14 种画法；open 控制平滑闭眼。
// k 是「五官缩放系数」：Q 版传 1，半写实 0.62，写实 0.48。
// 三个造型共用这一份眼型表，写实版才不会退化成两颗黑豆。
// petEyeLook 是虹膜的上色方式。零值 = M9/M10 定稿的 Q 版观感（深底 + 下缘提亮），
// 所以老代码不用改；参考图那一版传 bright，换成「亮青虹膜 + 上缘压深 + 大高光」，
// 眼睛才不是两粒深洞。
type petEyeLook struct {
	bright bool    // 亮虹膜：参考图（PJSK Q 版）的点法
	pupil  float64 // 瞳孔竖向系数，0 取 0.44
}

func (r *Renderer) drawPetEyes(c *fb.Canvas, style string, open, lx, rx, ey, gx, gy, t, k, ys float64, look petEyeLook) {
	eye := petCol.eye
	if k <= 0 {
		k = 1
	}
	if ys <= 0 {
		ys = 1
	}
	// 线宽下限 1px：0.9px 的线在 162px 的屏上会被冲成一道灰雾
	lw := func(w float64) float64 {
		v := w * k
		if v < 1.0 {
			return 1.0
		}
		return v
	}
	line := func(x float64) { c.Line(x-7*k, ey, x+7*k, ey, lw(2.4), eye) }

	// animeEye 是统一的「初音式大眼」。ys 是竖向拉伸：动漫眼睛是竖椭圆，
	// 画成正圆会变成两颗玻璃珠 —— 半身版头大了以后这个问题特别明显。
	// 结构：深色眼眶 → 青绿虹膜 → 下缘提亮 → 瞳孔 → 两点高光 → 上睑粗线。
	animeEye := func(x, radius, o, px, py, outer float64) {
		Rx := radius * k
		Ry := Rx * ys
		if o < 0.18 {
			line(x)
			return
		}
		cx0, cy0 := x+gx*0.4, ey+gy*0.4
		if Rx < 3.6 {
			// 3~7px 的极小眼：眼眶 → 深青虹膜 → 下半亮青 → 瞳孔 → 1px 高光。
			// 再往上加睫毛和星芒就会糊成一片。
			c.Ellipse(cx0, cy0, Rx, Ry*o, eye)
			if Ry*o > 1.2 {
				c.Ellipse(cx0, cy0+Ry*0.04*o, Rx*0.80, Ry*0.80*o, petCol.irisDeep)
				c.Ellipse(cx0, cy0+Ry*0.26*o, Rx*0.62, Ry*0.38*o, alpha(petCol.iris, 240))
				c.Ellipse(cx0, cy0+Ry*0.04*o, math.Max(0.6, Rx*0.28),
					math.Max(0.6, Ry*0.34*o), eye)
			}
			c.Disc(cx0-Rx*0.34, cy0-Ry*0.36*o, 0.5, petCol.white)
			return
		}
		if look.bright {
			// 参考图的眼睛：眼眶深 → 整颗虹膜是亮的青绿 → 上缘被眼睑压深 →
			// 深色瞳孔 → 下半缘一道更亮的弧 → 左上大高光 + 右下小高光。
			// 和 Q 版那套「深底 + 下缘提亮」正好反过来：参考图的虹膜
			// 整颗都亮，暗的只有最上面那一条和瞳仁。
			pr := look.pupil
			if pr <= 0 {
				pr = 0.36
			}
			c.Ellipse(cx0, cy0, Rx, Ry*o, eye)
			c.Ellipse(cx0, cy0+Ry*0.04*o, Rx*0.85, Ry*0.88*o, petCol.iris)
			// 瞳孔小、居中偏上：13px 的眼睛里，瞳仁一大会把亮虹膜吃光，
			// 整只眼就变成一个黑洞。
			c.Ellipse(cx0+px*0.26, cy0+py*0.26-Ry*0.04*o, Rx*0.29, Ry*pr*o, petCol.eye)
			c.Ellipse(cx0, cy0+Ry*0.56*o, Rx*0.44, Ry*0.16*o, alpha(petCol.cyan, 190))
			// 上眼睑：眼睛 ∩ 顶部扁带。用普通椭圆会溢出到皮肤，
			// 两只眼睑就在额头上连成一道黑带（像戴了面罩）。
			c.EllipseClip(cx0, cy0, Rx*1.02, Ry*o*1.02,
				cx0, cy0-Ry*0.84*o, Rx*1.45, Ry*0.32, eye)
			if o > 0.5 {
				c.Disc(cx0-Rx*0.30, cy0-Ry*0.32*o, math.Max(0.55, Rx*0.16), petCol.white)
				c.Disc(cx0+Rx*0.26, cy0+Ry*0.44*o, math.Max(0.45, Rx*0.10),
					alpha(petCol.white, 225))
				// 外眼角睫毛：只探出去 0.15R。探太多会变成一根「胡须」，
				// 在 13px 的眼睛上尤其明显。
				c.Line(cx0+outer*Rx*0.90, cy0-Ry*0.54*o, cx0+outer*Rx*1.12, cy0-Ry*0.70*o,
					lw(1.05), eye)
			}
			return
		}
		c.Ellipse(cx0, cy0, Rx, Ry*o, eye)
		// 虹膜用「深青打底 + 下半段亮青」两层：整圈都是 #2ED8C9 的话，
		// 眼睛会变成两粒发光的玻璃珠（M12 第一版就是这样）。
		c.Ellipse(cx0, cy0+Ry*0.04*o, Rx*0.74, Ry*0.80*o, petCol.irisDeep)
		c.Ellipse(cx0, cy0+Ry*0.30*o, Rx*0.62, Ry*0.36*o, alpha(petCol.iris, 240))
		c.Ellipse(cx0+px*0.30, cy0+py*0.30, Rx*0.32, Ry*0.46*o, eye)
		// 上眼睑：用一个扁椭圆压住虹膜上缘。原来用 Arc 画，
		// 但 Arc 是正圆、眼睛是竖椭圆，弧线会掉进眼眶内部，
		// 把眼睛切成「上深下浅」的两截，看起来像逗号。
		c.Ellipse(cx0, cy0-Ry*0.94*o, Rx*1.06, Ry*0.40, eye)
		if o > 0.5 {
			c.Disc(cx0-Rx*0.36, cy0-Ry*0.40*o, math.Max(0.5, Rx*0.19), petCol.white)
			c.Disc(cx0+Rx*0.34, cy0+Ry*0.36*o, math.Max(0.4, Rx*0.11), alpha(petCol.white, 215))
			// 外眼角睫毛
			c.Line(cx0+outer*Rx*0.84, cy0-Ry*0.52*o, cx0+outer*Rx*1.18, cy0-Ry*0.80*o,
				lw(1.3), eye)
		}
	}

	switch style {
	case "arc": // 弯月眼：开心到眯起来
		c.Arc(lx, ey+2*k*ys, 7.5*k, lw(2.4), 200, 340, eye)
		c.Arc(rx, ey+2*k*ys, 7.5*k, lw(2.4), 200, 340, eye)
	case "closed":
		line(lx)
		line(rx)
	case "wink":
		animeEye(lx, 8.6, open, gx*0.5, gy*0.5, -1)
		c.Arc(rx, ey+2*k*ys, 7.5*k, lw(2.4), 200, 340, eye)
	case "half", "squint": // 犯困 / 不耐烦：上眼睑压下来
		o := 0.52 * open
		if style == "squint" {
			o = 0.44
		}
		animeEye(lx, 8.6, o, gx*0.4, gy*0.2, -1)
		animeEye(rx, 8.6, o, gx*0.4, gy*0.2, 1)
	case "wide": // 惊讶：眼睛撑大、瞳孔缩小
		animeEye(lx, 9.2, math.Min(1.16, open*1.12), gx*0.4, gy*0.4, -1)
		animeEye(rx, 9.2, math.Min(1.16, open*1.12), gx*0.4, gy*0.4, 1)
	case "heart":
		c.Heart(lx, ey, 9.0*k, petCol.pink)
		c.Heart(rx, ey, 9.0*k, petCol.pink)
	case "star":
		c.Star(lx, ey, 9.0*k, petCol.gold)
		c.Star(rx, ey, 9.0*k, petCol.gold)
	case "sparkleEye":
		animeEye(lx, 8.8, open, gx*0.4, gy*0.4, -1)
		animeEye(rx, 8.8, open, gx*0.4, gy*0.4, 1)
		c.Star(lx-1.5*k, ey-1.5*k*ys, 5.0*k, alpha(petCol.white, 225))
		c.Star(rx-1.5*k, ey-1.5*k*ys, 5.0*k, alpha(petCol.white, 225))
	case "droop": // 委屈：眼睛偏下、上睑压低
		animeEye(lx, 8.0, 0.86*open, gx*0.4, gy*0.4+1.6*k, -1)
		animeEye(rx, 8.0, 0.86*open, gx*0.4, gy*0.4+1.6*k, 1)
	case "up": // 看上看下：瞳孔上移，眼睛不放大
		animeEye(lx, 8.4, open, gx*0.5, gy*0.5-2.6*k, -1)
		animeEye(rx, 8.4, open, gx*0.5, gy*0.5-2.6*k, 1)
	case "cry":
		animeEye(lx, 8.0, 0.9*open, gx*0.4, gy*0.4+1.2*k, -1)
		animeEye(rx, 8.0, 0.9*open, gx*0.4, gy*0.4+1.2*k, 1)
		// 下眼睑的泪光
		c.Ellipse(lx, ey+6.5*k*ys, 5.0*k, 1.3*k, alpha(petCol.cyan, 190))
		c.Ellipse(rx, ey+6.5*k*ys, 5.0*k, 1.3*k, alpha(petCol.cyan, 190))
	case "spiral":
		for _, x := range []float64{lx, rx} {
			c.Arc(x, ey, 7.5*k, lw(1.6), 20, 300, eye)
			c.Arc(x, ey, 4.6*k, lw(1.5), 200, 500, eye)
			c.Disc(x, ey, 1.6*k, eye)
		}
	case "cool":
		c.RoundRect(lx-11*k, ey-5*k*ys, rx+11*k, ey+5*k*ys, 3*k, petCol.eye)
		c.Line(lx+2*k, ey, rx-2*k, ey, lw(2.0), petCol.outline)
		c.RoundRect(lx-9*k, ey-3*k*ys, lx-2*k, ey+1*k*ys, 1.5*k, alpha(petCol.cyan, 190))
		c.Line(lx+4*k, ey-4*k*ys, lx+9*k, ey-6*k*ys, lw(1.4), petCol.gold)
	default:
		animeEye(lx, 8.6, open, gx*0.5, gy*0.5, -1)
		animeEye(rx, 8.6, open, gx*0.5, gy*0.5, 1)
	}
	_ = t
}

func (r *Renderer) drawPetBrows(c *fb.Canvas, style string, lx, rx, ey, k float64) {
	lw := func(w float64) float64 {
		if v := w * k; v < 1.0 {
			return 1.0
		}
		return w * k
	}
	switch style {
	case "angry":
		c.Line(lx-8*k, ey-11*k, lx+7*k, ey-6*k, lw(2.2), petCol.eye)
		c.Line(rx+8*k, ey-11*k, rx-7*k, ey-6*k, lw(2.2), petCol.eye)
	case "worry": // 八字眉：外侧低、内侧高，才是委屈而不是凶
		c.Line(lx-7*k, ey-9*k, lx+6*k, ey-12*k, lw(1.6), petCol.brow)
		c.Line(rx-6*k, ey-12*k, rx+7*k, ey-9*k, lw(1.6), petCol.brow)
	case "up":
		c.Arc(lx, ey-11*k, 7*k, lw(1.4), 210, 330, alpha(petCol.brow, 230))
		c.Arc(rx, ey-11*k, 7*k, lw(1.4), 210, 330, alpha(petCol.brow, 230))
	default:
		// 细眉只给小脸的造型（半身版的 k 在 0.32~0.36）。Q 版 k=1 时
		// 这道眉会在巨大的眼睛上方拉出两条粗黑线，显得很凶 —— Q 版
		// 的「没有眉毛」本来就是它可爱的一部分。
		if k < 0.6 {
			c.Line(lx-3.2*k, ey-8.2*k, lx+3.0*k, ey-9.0*k, lw(1.0), alpha(petCol.brow, 195))
			c.Line(rx+3.2*k, ey-8.2*k, rx-3.0*k, ey-9.0*k, lw(1.0), alpha(petCol.brow, 195))
		}
	}
}

func (r *Renderer) drawPetMouth(c *fb.Canvas, style string, mx, my, t, k float64) {
	eye := petCol.eye
	if k <= 0 {
		k = 1
	}
	lw := func(w float64) float64 {
		if v := w * k; v < 1.0 {
			return 1.0
		}
		return w * k
	}
	switch style {
	case "smile":
		c.Arc(mx, my-5*k, 7.0*k, lw(1.8), 25, 155, eye)
	case "big":
		c.Ellipse(mx, my+1*k, 6.2*k, 5.0*k, eye)
		c.Ellipse(mx, my+3.4*k, 3.8*k, 1.9*k, petCol.pink)
	case "o":
		c.Ellipse(mx, my+0.5*k, 4.6*k, 5.6*k, eye)
		c.Ellipse(mx, my+3.5*k, 2.8*k, 1.6*k, petCol.pink)
	case "flat":
		c.Line(mx-5*k, my+1*k, mx+5*k, my+1*k, lw(1.7), eye)
	case "frown":
		c.Arc(mx, my+7*k, 6.5*k, lw(1.8), 205, 335, eye)
	case "wave":
		c.Line(mx-4*k, my, mx, my+2*k, lw(1.6), eye)
		c.Line(mx, my+2*k, mx+4*k, my, lw(1.6), eye)
	case "cat":
		c.Arc(mx-3*k, my, 4.0*k, lw(1.6), 15, 165, eye)
		c.Arc(mx+3*k, my, 4.0*k, lw(1.6), 15, 165, eye)
	case "tongue":
		c.Arc(mx, my-4*k, 6.5*k, lw(1.7), 25, 155, eye)
		c.RoundRect(mx-3.5*k, my+0.5*k, mx+3.5*k, my+6.5*k+math.Sin(t*6)*0.6*k, 2*k, petCol.pink)
		c.Line(mx, my+1.5*k, mx, my+5*k, lw(1.0), alpha(petCol.white, 140))
	case "kiss":
		c.Ellipse(mx, my+1*k, 3.4*k, 2.6*k, petCol.pink)
	case "grin":
		c.Ellipse(mx, my+1*k, 6.4*k, 3.6*k, eye)
		c.RoundRect(mx-5*k, my-1*k, mx+5*k, my-0.2*k, 0.4, alpha(petCol.white, 230))
	case "yawn":
		c.Ellipse(mx, my+1*k, 4.4*k, 4.4*k+1.4*k*math.Sin(t*1.6), eye)
	case "talk", "sing":
		h := 2.2 + 3.2*math.Abs(math.Sin(t*9.5))
		c.Ellipse(mx, my+1*k, 5.4*k, h*k, eye)
		c.Ellipse(mx, my+h*k*0.5, 2.6*k, 1.4*k, petCol.pink)
	case "hum": // 哼歌：小圆嘴 + 一点气
		c.Arc(mx, my-2*k, 4.4*k, lw(1.4), 25, 155, eye)
		c.Disc(mx+2.6*k, my+2.6*k, 0.9*k, alpha(petCol.pink, 190))
	case "sip": // 含吸管
		c.Ellipse(mx, my+1*k, 3.0*k, 3.3*k, eye)
		c.Ellipse(mx, my+3*k, 1.5*k, 1.1*k, petCol.pink)
	case "slurp": // 吸面
		h := 3.0 + 1.4*math.Abs(math.Sin(t*7))
		c.Ellipse(mx, my+1.6*k, 4.4*k, h*k, eye)
		c.Ellipse(mx, my+3.4*k, 2.2*k, 1.1*k, petCol.pink)
		c.Line(mx-4.2*k, my-2*k, mx+4.2*k, my-2*k, lw(1.2), eye)
	case "chew":
		h := 2.8 + 1.6*math.Abs(math.Sin(t*11))
		c.Ellipse(mx-1.5*k, my+1*k, 4.8*k, h*k, eye)
		c.Ellipse(mx+1.5*k, my+1.6*k, 3.6*k, h*k*0.7, eye)
	}
}

// drawPetExtras 撒出爱心 / 星星 / 音符 / 眼泪 / 泡泡等动态粒子。
// 60 套表情里有 20 套靠粒子讲场景（下雨、下雪、冒热气、出汗），
// 所以这里按「运动方向」分支：飘上、落下、贴着额头、原地闪。
func (r *Renderer) drawPetExtras(c *fb.Canvas, kind string, y, hx, t float64) {
	if kind == "" {
		return
	}
	switch kind {
	case "rain": // 斜斜落下的雨丝
		for i := 0; i < 7; i++ {
			f := float64(i)
			ph := math.Mod(t*1.15+f*0.23, 1.0)
			px := 12 + f*23
			py := 20 + ph*94
			if py > 115 {
				continue
			}
			c.Line(px, py, px-1.9, py+5.0, 1.2, alpha(petCol.cyan, uint8(95+155*(1-ph))))
		}
		return
	case "snow": // 六角雪花
		for i := 0; i < 6; i++ {
			f := float64(i)
			ph := math.Mod(t*0.26+f*0.19, 1.0)
			px := 21 + f*22 + math.Sin(t*0.9+f)*2.5
			py := 20 + ph*92
			if py > 115 {
				continue
			}
			a := alpha(petCol.white, uint8(120+130*(1-ph)))
			sz := 2.4 + 1.2*(1-ph)
			c.Line(px-sz, py, px+sz, py, 1.0, a)
			c.Line(px, py-sz, px, py+sz, 1.0, a)
			c.Line(px-sz*0.7, py-sz*0.7, px+sz*0.7, py+sz*0.7, 0.9, a)
			c.Line(px-sz*0.7, py+sz*0.7, px+sz*0.7, py-sz*0.7, 0.9, a)
		}
		return
	case "sweat": // 额头侧面滑下来的汗
		for i := 0; i < 3; i++ {
			ph := math.Mod(t*0.8+float64(i)*0.31, 1.0)
			px := 99 + float64(i)*2.2
			py := 52 + ph*20
			c.Ellipse(px, py, 1.6, 2.5, alpha(petCol.cyan, uint8(210*(1-ph))))
		}
		return
	case "steam": // 冒热气
		for i := 0; i < 4; i++ {
			ph := math.Mod(t*0.45+float64(i)*0.26, 1.0)
			c.Disc(62+float64(i)*11+math.Sin(t*1.4+float64(i))*1.6, 87-ph*18, 1.4,
				alpha(petCol.white, uint8(115*(1-ph))))
		}
		return
	case "water": // 浇花洒下的水
		for i := 0; i < 4; i++ {
			ph := math.Mod(t*1.3+float64(i)*0.27, 1.0)
			c.Ellipse(92-float64(i)*3.4, 88+ph*18, 1.1, 1.9, alpha(petCol.cyan, uint8(200*(1-ph))))
		}
		return
	case "foam": // 刷牙的泡泡
		for i := 0; i < 4; i++ {
			ph := math.Mod(t*0.6+float64(i)*0.28, 1.0)
			c.Ring(86+math.Sin(t*2+float64(i))*2, 74-ph*16, 1.3+float64(i)*0.5, 0.7,
				alpha(petCol.white, uint8(190*(1-ph))))
		}
		return
	case "bolt": // 充电的闪电：一闪一闪
		if math.Mod(t, 1.6) < 0.34 {
			c.Line(117, 46, 121, 54, 1.6, petCol.gold)
			c.Line(121, 54, 118, 54, 1.3, petCol.gold)
			c.Line(118, 54, 122, 62, 1.6, petCol.gold)
		}
		return
	case "question": // 找东西的问号
		py := 42 - math.Mod(t*0.45, 1.0)*4
		r.CN.DrawBold(c.Img, int(112+math.Sin(t*1.6)*1.2), int(py), 13, "?",
			alpha(petCol.gold, 230), 1)
		return
	}

	for i := 0; i < 5; i++ {
		f := float64(i)
		phase := math.Mod(t*0.52+f*0.23, 1.0)
		px := 28 + f*27 + math.Sin(t*1.5+f*2.1)*6
		py := 102 - phase*74 + math.Sin(t+f)*1.5
		if py < 21 || py > 114 {
			continue
		}
		a := uint8(60 + 165*(1-phase))
		// 拖尾：粒子上浮时留一点淡淡的残影，运动更连贯
		if kind != "tear" && kind != "tears" && kind != "crumbs" {
			c.Disc(px-1, py+4.5, 1.0, alpha(petCol.white, uint8(float64(a)*0.30)))
		}
		switch kind {
		case "sweatp":
			c.Ellipse(px, py, 1.6, 2.4, alpha(petCol.cyan, a))
		case "hearts":
			c.Heart(px, py, 3.6+f*0.25, alpha(petCol.pink, a))
		case "stars":
			c.Star(px, py, 3.8, alpha(petCol.gold, a))
		case "sparkle":
			c.Star(px, py, 2.2+1.2*(0.5+0.5*math.Sin(t*4+f)), alpha(petCol.white, a))
		case "notes":
			c.Disc(px, py+2, 2.2, alpha(petCol.mint, a))
			c.Line(px+2, py+2, px+2, py-5, 1.2, alpha(petCol.mint, a))
			c.Line(px+2, py-5, px+6, py-6, 1.2, alpha(petCol.mint, a))
		case "zzz":
			r.CN.DrawBold(c.Img, int(px), int(py), int(8+f*1.3), "z", alpha(petCol.white, a), 1)
		case "bubbles":
			c.Ring(px, py, 2.4+f*0.5, 1.1, alpha(petCol.cyan, a))
			c.Disc(px-0.8, py-0.8, 0.8, alpha(petCol.white, a))
		case "crumbs":
			c.Disc(px, 82+y+math.Sin(t*8+f)*2, 1.3, alpha(petCol.gold, a))
		case "tear", "tears":
			drop := 1
			if kind == "tears" {
				drop = 2
			}
			for k := 0; k < drop; k++ {
				x := 58 + float64(k)*43 + hx
				dy := math.Mod(t*22+f*9, 22)
				c.Ellipse(x, 72+y+dy, 1.8, 2.8, alpha(petCol.cyan, uint8(190-dy*5)))
			}
			return
		}
	}
	_ = y
	_ = hx
}

// ---------------- 兜底：原厂经典表情 ----------------

func (r *Renderer) drawLegacy(c *fb.Canvas, v pet.View, p palette) {
	c.Fill(rgb(0, 0, 0))
	if v.Frame != nil {
		b := v.Frame.Bounds()
		c.Blit(v.Frame, (fb.Width-b.Dx())/2, (fb.Height-b.Dy())/2)
	} else {
		r.CN.DrawBold(c.Img, 8, 68, 11, v.LegacyLabel, p.white, 1)
	}
	c.Rect(0, 0, fb.Width-1, 15, alpha(petCol.panel, 225))
	label := v.LegacyLabel
	if i := strings.Index(label, " · "); i > 0 {
		label = label[:i]
	}
	r.CN.DrawBold(c.Img, 8, 11, 9, "经典表情", petCol.text, 1)
	r.CN.DrawBoldRight(c.Img, 154, 11, 9, r.truncate(9, 108, label+" · 随机"), petCol.mint, 1)
	c.Rect(0, 120, fb.Width-1, fb.Height-1, alpha(petCol.panel, 225))
	r.CN.DrawBold(c.Img, 8, 128, 9, "伙伴设置里可切回自绘", petCol.dim, 1)
}
