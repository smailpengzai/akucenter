package render

import (
	"fmt"
	"image"
	"image/color"
	"image/png"
	"os"
	"sync"
	"time"

	"akucenter/internal/fb"
	"akucenter/internal/lunar"
	"akucenter/internal/pet"
	"akucenter/internal/sysinfo"
	"akucenter/internal/weather"
)

// palette 是整屏配色。standard 是 M1 首版（细笔画 + 灰蓝），
// vivid 为默认：黑体 + 分类高饱和亮色 + 头部/底栏色块；
// mono 全白实心，neon 最高饱和。亮度增益在 brighten() 里叠加。
type palette struct {
	name                                            string
	bg, panel, line, accent                         color.RGBA
	white, dim                                      color.RGBA
	city, weather, publish, date, lunar, ip, status color.RGBA
	sec                                             color.RGBA
	bold, panels                                    bool
}

func rgb(r, g, b uint8) color.RGBA { return color.RGBA{r, g, b, 255} }

var palettes = map[string]palette{
	"standard": {
		name: "standard",
		bg:   rgb(0x0A, 0x0E, 0x14), panel: rgb(0x12, 0x1B, 0x26),
		line: rgb(0x22, 0x33, 0x45), accent: rgb(0x38, 0xBD, 0xF8),
		white: rgb(0xF2, 0xF6, 0xFA), dim: rgb(0x8A, 0x9B, 0xAD),
		city: rgb(0xF2, 0xF6, 0xFA), weather: rgb(0x8A, 0x9B, 0xAD),
		publish: rgb(0x8A, 0x9B, 0xAD), date: rgb(0x8A, 0x9B, 0xAD),
		lunar: rgb(0xFB, 0xBF, 0x24), ip: rgb(0x8A, 0x9B, 0xAD),
		status: rgb(0x8A, 0x9B, 0xAD), sec: rgb(0x4A, 0xDE, 0x80),
	},
	"vivid": {
		name: "vivid",
		// 极简双色：近黑底 + 纯白主信息 + 单一青绿强调色。
		// 每类小字不再各分一个色相，只靠明度区分层级；深色镜片下
		// 亮度仍由 brighten() 统一抬升，可读性不降。
		bg: rgb(0x05, 0x08, 0x0D), panel: rgb(0x0B, 0x12, 0x1B),
		line: rgb(0x1C, 0x33, 0x46), accent: rgb(0x3D, 0xE0, 0xB0),
		white: rgb(0xFF, 0xFF, 0xFF), dim: rgb(0x9E, 0xB4, 0xC8),
		city: rgb(0xFF, 0xFF, 0xFF), weather: rgb(0xC7, 0xDE, 0xF0),
		publish: rgb(0x9E, 0xB4, 0xC8), date: rgb(0xEA, 0xF2, 0xF8),
		lunar: rgb(0x9E, 0xB4, 0xC8), ip: rgb(0x9E, 0xB4, 0xC8),
		status: rgb(0x9E, 0xB4, 0xC8), sec: rgb(0x3D, 0xE0, 0xB0),
		bold: true, panels: true,
	},
	// mono：所有小字都用纯白实心笔画，与大号时间数字同一观感，
	// 专为「贴了深色镜片、彩色字看不见」的屏幕准备。
	"mono": {
		name: "mono",
		bg:   rgb(0x00, 0x00, 0x00), panel: rgb(0x10, 0x18, 0x20),
		line: rgb(0xFF, 0xFF, 0xFF), accent: rgb(0xFF, 0xFF, 0xFF),
		white: rgb(0xFF, 0xFF, 0xFF), dim: rgb(0xFF, 0xFF, 0xFF),
		city: rgb(0xFF, 0xFF, 0xFF), weather: rgb(0xFF, 0xFF, 0xFF),
		publish: rgb(0xFF, 0xFF, 0xFF), date: rgb(0xFF, 0xFF, 0xFF),
		lunar: rgb(0xFF, 0xFF, 0xFF), ip: rgb(0xFF, 0xFF, 0xFF),
		status: rgb(0xFF, 0xFF, 0xFF), sec: rgb(0xFF, 0xFF, 0xFF),
		bold: true, panels: true,
	},
	// neon 不再是「每类信息一种颜色」的彩虹方案，而是 vivid 的高饱和版：
	// 同样的三色层级，只把强调色推到最亮，适配深色镜片。
	"neon": {
		name: "neon",
		bg:   rgb(0x00, 0x00, 0x00), panel: rgb(0x08, 0x12, 0x18),
		line: rgb(0x14, 0x3C, 0x36), accent: rgb(0x00, 0xFF, 0xB2),
		white: rgb(0xFF, 0xFF, 0xFF), dim: rgb(0xA8, 0xBE, 0xD2),
		city: rgb(0xFF, 0xFF, 0xFF), weather: rgb(0xD6, 0xF5, 0xEA),
		publish: rgb(0xA8, 0xBE, 0xD2), date: rgb(0xF2, 0xF8, 0xFC),
		lunar: rgb(0xA8, 0xBE, 0xD2), ip: rgb(0xA8, 0xBE, 0xD2),
		status: rgb(0xA8, 0xBE, 0xD2), sec: rgb(0x00, 0xFF, 0xB2),
		bold: true, panels: true,
	},
}

// lift 把颜色向白色混合；t=0 原色，t=0.65 接近白但保留色相。
func lift(c color.RGBA, t float64) color.RGBA {
	f := func(x uint8) uint8 {
		return uint8(int(x) + int(float64(255-int(x))*t))
	}
	return color.RGBA{f(c.R), f(c.G), f(c.B), 255}
}

// brighten 按亮度增益提亮所有前景色。背景 bg / panel 必须保持暗，
// 否则提亮后反而丢失对比度——墨镜屏尤其依赖「暗底 + 满亮笔画」。
func (p palette) brighten(v int) palette {
	t := float64(v) / 100.0 * 0.65 // 0 ~ 0.65；墨镜屏衰减大，上限留足
	if t <= 0 {
		return p
	}
	// 主信息（时间 / 城市 / 天气 / 日期）拉到最亮，
	// 注释性信息只提一部分：亮度拉满时也不会粘成一整块白。
	faintT, subT := t*0.35, t*0.6
	if p.name == "mono" {
		faintT, subT = t, t // mono 的承诺就是「全部纯白实心」
	}
	p.white = lift(p.white, t)
	p.dim = lift(p.dim, t)
	p.city = lift(p.city, t)
	p.weather = lift(p.weather, t)
	p.publish = lift(p.publish, t)
	p.date = lift(p.date, t)
	p.lunar = lift(p.lunar, faintT)
	p.ip = lift(p.ip, subT)
	p.status = lift(p.status, subT)
	p.sec = lift(p.sec, t)
	// 强调色与分区线刻意不提亮：前者保持纯青绿的辨识度，
	// 后者保持暗细线，避免整屏出现一堆同样亮的元素。
	return p
}

const defaultTheme = "vivid"
const defaultBrightness = 60

// 秒数所在的脏行区间。15pt 数字字体的 bbox 实测 y=47~60（baseline 61），
// 收音机胶囊 y=48~66，取 44~70 两边都留足余量；比整屏 132 行少 80%。
const (
	secondsY0 = 44
	secondsY1 = 70
)

// Stats 供 Web 控制台展示真实开销。
type Stats struct {
	Page     string
	Frames   uint64 // Draw 调用次数（每秒 1 次）
	Versions uint64 // 画面真正发生变化的次数（PNG 缓存以此为准）
	Full     uint64 // 整屏重建次数
	Partial  uint64 // 只重画秒数的增量次数
	DrawMs   float64
	FlushMs  float64
	LastDraw time.Time
}

type Renderer struct {
	CN      *Text
	Digital *Text
	Weather *weather.Client
	Pet     *pet.Pet // M4：养成系机器人伙伴（nil 时 pet 页显示占位提示）

	mu        sync.Mutex
	icons     map[string]image.Image
	page      string
	theme     string
	bright    int
	seconds   bool
	frames    uint64
	versions  uint64
	full      uint64
	partial   uint64
	drawMs    float64
	flushMs   float64
	lastDraw  time.Time
	sys       sysinfo.State
	radio     RadioInfo
	music     MusicInfo // M21：自研音乐播放器的歌名 / 歌词 / 进度
	chat      ChatInfo  // r37：与小智连续对话的字幕 / 阶段
	duck      DuckInfo  // r65：复读鸭（宝宝陪伴）状态
	suspended bool
	// onPage 在页面切换后回调给主程序（启动 / 停止复读鸭音频等副作用）。
	onPage func(old, page string)

	// M16：时钟页右下角的 GIF 动画（预处理帧包）。帧号刻意不进 staticKey，
	// 它作为「动态层」画在静态底图之上，只刷新动画 + 秒数那几十行。
	anim   *Anim
	animOn bool
	// M20：电台页台名彩色跑马灯开关。关掉就退回居中静态白字。
	radioMarquee bool

	// 静态底图缓存：除秒数外，整屏内容只在「分钟/天气/系统信息/主题」变化时重建。
	baseMu  sync.Mutex
	base    *image.RGBA
	baseKey string

	// M21-r27：跑马灯离屏缓冲（按窗口尺寸复用，避免每帧分配）。
	mqMu   sync.Mutex
	mqBufs map[[2]int]*marqueeBuf
}

// marqueeBuf 是一对离屏位图：bg 存窗口背景，work 在背景上绘制滚动文字。
type marqueeBuf struct {
	bg   *image.RGBA
	work *image.RGBA
}

func NewRenderer(cn, digital *Text, w *weather.Client) *Renderer {
	if digital != nil {
		digital.SetFallback(cn)
	}
	r := &Renderer{
		CN: cn, Digital: digital, Weather: w,
		icons: map[string]image.Image{}, page: "clock",
		theme: defaultTheme, bright: defaultBrightness, seconds: true,
		radioMarquee: true,
	}
	r.SetBrightness(defaultBrightness)
	return r
}

// SetBrightness 同时更新字形覆盖率 LUT 与前景色明度，两处一起亮才有效。
func (r *Renderer) SetBrightness(v int) {
	if v < 0 {
		v = 0
	}
	if v > 100 {
		v = 100
	}
	r.mu.Lock()
	r.bright = v
	r.mu.Unlock()
	r.CN.SetBrightness(v)
	if r.Digital != nil {
		r.Digital.SetBrightness(v)
	}
}

func (r *Renderer) Brightness() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.bright
}

func (r *Renderer) SetPage(p string) {
	r.mu.Lock()
	old := r.page
	r.page = p
	cb := r.onPage
	r.mu.Unlock()
	if cb != nil && old != p {
		cb(old, p)
	}
}

// SetOnPage 注册页面切换回调（r65：进入 / 离开复读鸭页时启停音频）。
func (r *Renderer) SetOnPage(f func(old, page string)) {
	r.mu.Lock()
	r.onPage = f
	r.mu.Unlock()
}

func (r *Renderer) Page() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.page
}

// SetSuspended 由资源仲裁器调用：别人（小智 / showtime）正在写 /dev/fb0 时，
// 必须连「只刷秒数那 27 行」都停掉，否则两方交替刷同一块显存会花屏。
// 恢复时清空静态底图，强制整屏重建 —— 否则残留的脏行优化只会重画一小块，
// 别人留在屏幕上的画面擦不掉。
func (r *Renderer) SetSuspended(v bool) {
	r.mu.Lock()
	changed := r.suspended != v
	r.suspended = v
	r.mu.Unlock()
	if changed && !v {
		r.baseMu.Lock()
		r.base = nil
		r.baseMu.Unlock()
	}
}

func (r *Renderer) Suspended() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.suspended
}

// SetTheme 切换整屏配色；未知名称回落到默认主题。
func (r *Renderer) SetTheme(t string) {
	if _, ok := palettes[t]; !ok {
		t = defaultTheme
	}
	r.mu.Lock()
	r.theme = t
	r.mu.Unlock()
}

func (r *Renderer) Theme() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.theme
}

func (r *Renderer) SetSeconds(v bool) {
	r.mu.Lock()
	r.seconds = v
	r.mu.Unlock()
}

func (r *Renderer) Seconds() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.seconds
}

// ---- M16 时钟页动画 ----

// invalidateBase 让下一帧整屏重建。开关动画时必须调它：关掉动画后
// 若恰好也关了秒数，Draw 会一帧都不重绘，屏幕上会残留最后一帧画面。
func (r *Renderer) invalidateBase() {
	r.baseMu.Lock()
	r.base = nil
	r.baseMu.Unlock()
}

func (r *Renderer) animState() (*Anim, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.anim, r.animOn
}

// SetAnim 注入帧包；传 nil 等价于关闭动画。
func (r *Renderer) SetAnim(a *Anim) {
	r.mu.Lock()
	r.anim, r.animOn = a, a != nil
	r.mu.Unlock()
	r.invalidateBase()
}

// AnimLoaded 表示帧包已加载；Web 控制台据此决定开关按钮是否可用。
func (r *Renderer) AnimLoaded() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.anim != nil
}

// AnimOn 表示帧包已加载且开关打开（与当前页面无关）。
func (r *Renderer) AnimOn() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.anim != nil && r.animOn
}

func (r *Renderer) SetAnimOn(v bool) {
	r.mu.Lock()
	if r.anim != nil {
		r.animOn = v
	}
	r.mu.Unlock()
	r.invalidateBase()
}

// AnimInterval 供主循环把时钟页从 1fps 提到动画帧率；无动画时回 1 秒。
func (r *Renderer) AnimInterval() time.Duration {
	r.mu.Lock()
	a := r.anim
	r.mu.Unlock()
	return a.Interval()
}

func (r *Renderer) Stats() Stats {
	r.mu.Lock()
	defer r.mu.Unlock()
	return Stats{
		Page: r.page, Frames: r.frames, Versions: r.versions,
		Full: r.full, Partial: r.partial,
		DrawMs: r.drawMs, FlushMs: r.flushMs, LastDraw: r.lastDraw,
	}
}

// NoteFlush 由渲染循环报告本帧刷屏耗时。
func (r *Renderer) NoteFlush(ms float64) {
	r.mu.Lock()
	r.flushMs = ms
	r.mu.Unlock()
}

func (r *Renderer) SetSys(st sysinfo.State) {
	r.mu.Lock()
	r.sys = st
	r.mu.Unlock()
}

// SetVolume 只更新音量两个字段。M20 起音量由独立的高频轮询刷新，
// 不能整份覆盖 sys，否则会把 30 秒一次的 CPU / 内存采样重置成旧值。
// 返回是否真的发生变化，供调用方决定要不要主动唤醒渲染循环。
func (r *Renderer) SetVolume(v, max int) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.sys.Volume == v && r.sys.VolumeMax == max {
		return false
	}
	r.sys.Volume, r.sys.VolumeMax = v, max
	return true
}

// SetRadioMarquee 控制电台页台名的彩色跑马灯。
func (r *Renderer) SetRadioMarquee(on bool) {
	r.mu.Lock()
	r.radioMarquee = on
	r.mu.Unlock()
}

func (r *Renderer) RadioMarquee() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.radioMarquee
}

func (r *Renderer) Sys() sysinfo.State {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.sys
}

func (r *Renderer) icon(path string) image.Image {
	if path == "" {
		return nil
	}
	r.mu.Lock()
	if v, ok := r.icons[path]; ok {
		r.mu.Unlock()
		return v
	}
	r.mu.Unlock()
	f, err := os.Open(path)
	if err != nil {
		return nil
	}
	defer f.Close()
	img, err := png.Decode(f)
	if err != nil {
		return nil
	}
	r.mu.Lock()
	r.icons[path] = img
	r.mu.Unlock()
	return img
}

// staticKey 汇总所有会影响「静态底图」的输入。只要它不变，
// 本秒就只需要重画秒数并刷新几十行，不用整屏重建。
func (r *Renderer) staticKey(now time.Time, page string, p palette) string {
	w := r.Weather.Current()
	st := r.Sys()
	// 动画帧号不进 key（否则每 100ms 整屏重建），但开关要进：
	// 关掉动画得强制重建一次底图，把上一帧的残留擦干净。
	_, animOn := r.animState()
	tag := fmt.Sprintf("%s|%s|%d|%v|%v", page, r.Theme(), r.Brightness(), r.Seconds(), animOn)
	if page == "radio" {
		// 已播时长与台名滚动相位都由 drawDynamic 局部刷新，不进 key，
		// 避免每秒整屏重建。
		return fmt.Sprintf("radio|%s|%s|%s|%d|%d|%v", r.radioKey(), tag,
			st.IP, st.Volume, st.VolumeMax, st.Battery)
	}
	if page == "music" {
		// M21：歌名流光、当前歌词行、已播秒数都在动态层，不进 key。
		return fmt.Sprintf("music|%s|%s|%s|%d|%d", r.musicKey(), tag,
			st.IP, st.Volume, st.Battery)
	}
	if page == "chat" {
		// r37：字幕和阶段都是静态底图的一部分，变了才重建。
		// 静默秒数按 5 秒粒度进 key —— 它每秒都在变，进 key 就成了每秒整屏重建。
		// r38：会话中头像做 4fps 小动画（嘴型 / 眨眼 / 思考点点），tick 进 key；
		// 会话一结束 tick 回到 0，画面立刻静止，不白烧 CPU。
		v := r.Chat()
		tick := 0
		if v.Active {
			switch v.Phase {
			case "listening", "thinking", "speaking", "music":
				tick = int(now.UnixMilli() / 250)
			}
		}
		return fmt.Sprintf("chat|%v|%s|%s|%s|%d|%d|%s|%s|%s|%d|%d|%d",
			v.Active, v.Phase, v.You, v.Bot, v.Rounds, v.Idle/5, v.Reason, tag,
			st.IP, st.Volume, st.Battery, tick)
	}
	if page == "duck" {
		// r65：复读鸭页 10fps 动画（蹦跳 / 扇翅膀 / 音符）；状态或 tick 变了才重建。
		return r.duckKey(now, st.Volume, st.VolumeMax, st.Battery, st.IP) + "|" + tag
	}
	if page == "test" {
		// 测试页自己画了带秒的时间，必须每秒重建
		return "test|" + now.Format("15:04:05") + "|" + tag
	}
	if page == "pet" {
		// 12fps 动画：帧号进 key 才能每帧整屏重建；状态 rev 让互动立即生效。
		rev, mode := uint64(0), "buddy"
		if r.Pet != nil {
			rev, mode = r.Pet.Rev(), r.Pet.Mode()
		}
		return fmt.Sprintf("pet|%d|%d|%s|%s", now.UnixNano()/int64(PetFrameInterval), rev, mode, tag)
	}
	// 农历、星期都由日期推导，日期（精确到分钟）进 key 即可覆盖
	// M18：CPU / 内存是静态底图的一部分，必须进 key，否则 30 秒刷新后
	// 底图缓存不重建，读数会一直停在启动那一刻。用整数百分比避免浮点抖动。
	return fmt.Sprintf("clock|%s|%s|%s|%s|%.0f|%.0f|%s|%s|%s|%s|%d|%d|%d|%v|%d|%d|%v",
		tag, now.Format("2006-01-02 15:04"),
		w.City, w.Text, w.Temp, w.Humidity, w.Publish, w.IconPath,
		st.IP, st.Iface, st.Volume, st.VolumeMax, st.Battery, st.Charging,
		int(st.Load.CPUPercent), int(st.Load.MemPercent), st.Load.CPUReady)
}

// Draw 渲染一帧，返回需要写入帧缓冲的行区间；y0 > y1 表示画面无变化，
// 调用方可以直接跳过 Flush 与 PNG 重编码。
func (r *Renderer) Draw(c *fb.Canvas, now time.Time) (int, int) {
	if r.Suspended() {
		return 0, -1 // 屏幕被更高优先级功能占用；本帧完全不写 fb0
	}
	t0 := time.Now()
	page := r.Page()
	p := palettes[r.Theme()].brighten(r.Brightness())
	key := r.staticKey(now, page, p)

	r.baseMu.Lock()
	needFull := r.base == nil || r.baseKey != key
	r.baseMu.Unlock()

	if needFull {
		b := image.NewRGBA(image.Rect(0, 0, fb.Width, fb.Height))
		bc := &fb.Canvas{Img: b}
		bc.Fill(p.bg)
		switch page {
		case "test":
			r.drawTest(bc, now, p)
		case "duck":
			r.drawDuck(bc, now, p)
		case "radio":
			r.drawRadio(bc, now, p)
		case "music":
			r.drawMusic(bc, p)
		case "pet":
			r.drawPet(bc, now, p)
		case "chat":
			r.drawChat(bc, p)
		default:
			r.drawClock(bc, now, p, false) // 底图不含秒数
		}
		r.baseMu.Lock()
		r.base, r.baseKey = b, key
		r.baseMu.Unlock()
	}

	// 时钟页按用户设置显示秒数；收音机页始终显示已播时长，
	// 两者都只重画 44~70 行，不触发整屏栅格化。
	// M17 动画是第三个动态层：帧号不进静态底图，只把脏行下沿从 70
	// 扩到动画底部 115，比整屏 132 行仍少 46%。
	showDynamic := (page == "clock" && r.Seconds()) || page == "radio" || page == "music"
	anim, animOn := r.animState()
	animLive := page == "clock" && anim != nil && animOn
	y0, y1 := -1, -1
	if needFull || showDynamic || animLive {
		r.baseMu.Lock()
		base := r.base
		r.baseMu.Unlock()
		c.CopyFrom(base)
		if needFull {
			y0, y1 = 0, fb.Height-1
		}
		if showDynamic {
			r.drawDynamic(c, now, p, page)
			y0, y1 = secondsY0, secondsY1
			// M20：电台页的彩色跑马灯画在 baseline 92，脏行下沿要扩到 100
			// 才能把滚动的台名一起刷进 fb0，否则只会留下时长胶囊那一截。
			if page == "radio" {
				y1 = radioNameY1
			}
			if page == "music" {
				// M21：歌名(baseline 88) + 两行歌词(106/116)，脏行需覆盖到 116。
				// r27：简介行回到静态底图（只有当前歌词滚动），脏行上沿不用再抬到 22。
				y1 = musicLyricY1
			}
			if needFull {
				y0, y1 = 0, fb.Height-1
			}
		}
		if animLive {
			anim.Draw(c, now, p.white)
			ay0, ay1 := anim.Rows()
			if y0 < 0 || y0 > ay0 {
				y0 = ay0
			}
			if y1 < ay1 {
				y1 = ay1
			}
			if needFull {
				y0, y1 = 0, fb.Height-1
			}
		}
	}

	r.mu.Lock()
	r.frames++
	if y0 <= y1 {
		r.versions++
		if needFull {
			r.full++
		} else {
			r.partial++
		}
	}
	r.drawMs = float64(time.Since(t0).Microseconds()) / 1000.0
	r.lastDraw = now
	r.mu.Unlock()
	return y0, y1
}

// fit 在文字超过可用宽度时逐磅缩小，避免右侧被天气图标或状态栏压住。
func (r *Renderer) fit(size, maxW int, s string) int {
	for size > 8 && r.CN.Width(size, s) > maxW {
		size--
	}
	return size
}

// cn 统一走伪粗体：standard 主题 weight 归零，保持首版观感。
func (r *Renderer) cn(dst *image.RGBA, x, baseline, size int, s string, col color.RGBA, p palette, weight int) {
	if !p.bold {
		weight = 0
	}
	r.CN.DrawBold(dst, x, baseline, size, s, col, weight)
}

func (r *Renderer) cnRight(dst *image.RGBA, right, baseline, size int, s string, col color.RGBA, p palette, weight int) {
	if !p.bold {
		weight = 0
	}
	r.CN.DrawBoldRight(dst, right, baseline, size, s, col, weight)
}

// drawHeaderBand 是唯一的装饰元素：左上角一条 32px 的强调色短条。
// 不画整块头部底板，深色镜片下大色块只会压缩文字的对比空间。
func (r *Renderer) drawHeaderBand(c *fb.Canvas, p palette) {
	c.Rect(8, 0, 40, 2, p.accent)
}

// clockFont 是时间行唯一的字体来源：大号时分与秒数共用它，
// 避免两套字体混排（仿宋斜体数字 + 几何数字）造成的观感割裂。
func (r *Renderer) clockFont() *Text {
	if r.Digital != nil {
		return r.Digital
	}
	return r.CN
}

// 秒数与大号时分共用一行，两者位置必须一起算。
//
// wwDigital 是「比例字宽」而不是等宽：32pt 下最窄的 11:11 是 109px，
// 最宽的 00:00 是 117px。早期版本把秒数起点写成 8+Width(hhmm)+6，
// 于是每分钟会左右跳最多 8px —— 眼睛看到的就是秒数在「晃 / 糊」。
// 现在秒数起点固定成常量，按最宽组合留 3px 间隙；大时间字号自适应，
// 保证任何字体下都不会宽过 117px 而压到秒数上。
const (
	secondX      = 128 // 8 + 117 + 3
	secondSize   = 15  // 轮廓笔画 2px 实线，低于 14pt 会退化成 1px
	secondRight  = 158 // 屏幕宽 162，右边距 4px
	timeMaxWidth = 117
)

// clockTimeSize 决定大号时分的字号。drawClock 与 drawDynamic 都必须调它，
// 否则秒数的 x 起点会跟大时间右边缘错位。
//
// 34pt 时 wwDigital 最宽 122px，从 x=8 排到 130，右侧只剩 28px；
// 12pt 秒数塞进去必然贴在大数字上。收到 32pt 后最宽 117px，
// 秒数可放到 15pt（30px）并留 3px 间隙，轮廓笔画才有 2px 实线。
func (r *Renderer) clockTimeSize(font *Text, hhmm string) int {
	size := 32
	for size > 26 && font.Width(size, hhmm) > timeMaxWidth {
		size -= 2
	}
	return size
}

// drawClock 只保留「两行头部 + 一个大主角 + 两行注释 + 底栏」，
// 每块之间留足呼吸区；发布时间这类次要信息不再上屏。
// drawLoad 把 CPU / 内存读数接在天气城市（如「广州」）后面。
// 屏宽只有 162，右侧 x=118..157 被天气图标占着，所以可用宽度是
// 「城市实际字宽 + 6」到 x=116。一行放不下两组带标签的百分比，
// 于是用上下两行 8pt；城市名特别长时退回单行短标签，永不压到图标。
// 数值来自 sysinfo.Load（/proc/stat + /proc/meminfo，30 秒刷新一次）。
func (r *Renderer) drawLoad(dst *image.RGBA, city string, st sysinfo.State, p palette) {
	ld := st.Load
	cpu, mem := "--", "--"
	if ld.Available {
		mem = fmt.Sprintf("%.0f%%", ld.MemPercent)
		if ld.CPUReady {
			cpu = fmt.Sprintf("%.0f%%", ld.CPUPercent)
		}
	}
	x := 8 + r.CN.Width(12, city) + 6
	avail := 116 - x
	if avail < 24 {
		return
	}
	// 一行塞不下「CPU xx% 内存 xx%」（9pt 实测 103px，可用只有约 70px），
	// 硬塞就得缩到 7pt 或丢标签。改成上下两行 8pt：各约 45px，
	// baseline 10 / 22；天气行下移到 37，给两行留出 5px 呼吸空间。
	lines := []struct {
		y   int
		txt string
	}{
		{10, "CPU " + cpu},
		{22, "内存 " + mem},
	}
	twoLines := true
	for _, l := range lines {
		if r.CN.Width(8, l.txt) > avail {
			twoLines = false
			break
		}
	}
	if twoLines {
		for _, l := range lines {
			r.cn(dst, x, l.y, 8, l.txt, p.weather, p, 1)
		}
		return
	}
	// 城市名特别长（例如四字站名）时退回单行短标签，仍不压到天气图标。
	for _, txt := range []string{
		fmt.Sprintf("CPU%s M%s", cpu, mem),
		fmt.Sprintf("C%s M%s", cpu, mem),
		fmt.Sprintf("%s %s", cpu, mem),
	} {
		size := r.fit(9, avail, txt)
		if r.CN.Width(size, txt) <= avail {
			r.cn(dst, x, 18, size, txt, p.weather, p, 1)
			return
		}
	}
}

func (r *Renderer) drawClock(c *fb.Canvas, now time.Time, p palette, withSeconds bool) {
	w := r.Weather.Current()
	st := r.Sys()

	r.drawHeaderBand(c, p)

	// 天气图标独占右侧 40x40，左侧两行文字不会与它抢空间
	if img := r.icon(w.IconPath); img != nil {
		c.Blit(img, 118, 0)
	}

	city := w.City
	if city == "" {
		city = "—"
	}
	city = r.truncate(12, 106, city)
	r.cn(c.Img, 8, 18, 12, city, p.city, p, 1)
	// M18：CPU / 内存接在「广州」后面，一直到天气图标左缘（x=116）。
	r.drawLoad(c.Img, city, st, p)

	desc := w.Text
	if desc == "" {
		desc = "—"
	}
	if w.Temp != 0 || w.Humidity != 0 {
		// 用「度」而不是 ° / ℃：字体里没有这两个符号
		desc = fmt.Sprintf("%s %.0f度 %.0f%%", desc, w.Temp, w.Humidity)
	}
	r.cn(c.Img, 8, 37, r.fit(10, 106, desc), desc, p.weather, p, 1)

	c.HLine(42, 8, 154, p.line)

	// 时间：整屏唯一的大字号，右侧留给上标式秒数（由 drawDynamic 补画）
	hhmm := now.Format("15:04")
	font := r.clockFont()
	font.Draw(c.Img, 8, 78, r.clockTimeSize(font, hhmm), hhmm, p.white)

	week := []string{"日", "一", "二", "三", "四", "五", "六"}[int(now.Weekday())]
	// Go 的 layout 是 2006-01-02（05 是秒、1 是月，写错会把日期渲染成 2026-1111-10）
	// M17：右下 48x48 动画从 x=112 起笔，日期行让到 x<=104（9pt + 单空格，
	// 实测约 101px）。fit 再兜一层，换字体也不会越界盖住动画。
	dateTxt := now.Format("2006-01-02") + " 周" + week
	r.cn(c.Img, 8, 98, r.fit(9, 102, dateTxt), dateTxt, p.date, p, 1)

	ly, lmd := lunar.Format(now)
	if ly != "" {
		r.cn(c.Img, 8, 112, 9, ly+" "+lmd, p.lunar, p, 1)
	}

	r.drawStatusBar(c, st, p)

	if withSeconds {
		r.drawDynamic(c, now, p, "clock")
	}
}

// drawStatusBar 是时钟页与收音机页共用的底栏：分区线放到 y=118，
// 文字 baseline=129，9pt 字形约占 11 行，底部仍留 2 行空白。
func (r *Renderer) drawStatusBar(c *fb.Canvas, st sysinfo.State, p palette) {
	c.Rect(0, 119, fb.Width-1, fb.Height-1, p.panel)
	c.HLine(118, 8, 154, p.line)
	ip := st.IP
	if len(ip) > 15 {
		ip = ip[:15]
	}
	// M20：显示 amixer 原始档位（V15），与 Web 音量条、机身 aku_volum
	// 完全一致；M19 之前误显示 "[24%]" 的百分比，读数对不上。
	// 底栏可用宽只有 146px，"V15/63  B98" 要 69px 会和 79px 的 IP 撞上，
	// 所以屏幕保持紧凑的 V15；"/63" 量程放 Web 状态表里说明。
	vol := "--"
	if st.Volume >= 0 {
		vol = fmt.Sprintf("%d", st.Volume)
	}
	bat := "--"
	if st.HasBattery {
		bat = fmt.Sprintf("%d", st.Battery)
	}
	// 左右两端同色同字号，不再用绿/橙把底栏切碎
	r.cn(c.Img, 8, 129, 9, ip, p.ip, p, 1)
	r.cnRight(c.Img, 154, 129, 9, "V"+vol+"  B"+bat, p.status, p, 1)
}

// drawTest 验证渲染管线的每一条通道：色块、中文、数字、半透明叠加。
func (r *Renderer) drawTest(c *fb.Canvas, now time.Time, p palette) {
	bars := []color.RGBA{
		{0xFF, 0xFF, 0xFF, 255}, {0x38, 0xBD, 0xF8, 255}, {0x4A, 0xDE, 0x80, 255},
		{0xFB, 0xBF, 0x24, 255}, {0xF8, 0x71, 0x71, 255}, {0xA7, 0x8B, 0xFA, 255},
	}
	for i, col := range bars {
		c.Rect(0, i*10, fb.Width-1, i*10+9, col)
	}
	c.Rect(0, 62, fb.Width-1, 131, color.RGBA{0x0A, 0x0E, 0x14, 220})
	r.cn(c.Img, 4, 82, 13, "AKU CENTER", p.white, p, 1)
	r.cn(c.Img, 4, 98, 10, "Go 已接管 fb0", p.accent, p, 1)
	r.cn(c.Img, 4, 113, 9, "162x132 RGB565", p.dim, p, 1)
	if r.Digital != nil {
		r.Digital.DrawRight(c.Img, 158, 127, 14, now.Format("15:04:05"), p.sec)
	}
	c.Rect(0, 0, fb.Width-1, 0, p.white)
	c.Rect(0, fb.Height-1, fb.Width-1, fb.Height-1, p.white)
	c.Rect(0, 0, 0, fb.Height-1, p.white)
	c.Rect(fb.Width-1, 0, fb.Width-1, fb.Height-1, p.white)
}
