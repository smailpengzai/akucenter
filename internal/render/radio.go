package render

import (
	"fmt"
	"image/color"
	"strings"
	"time"

	"akucenter/internal/fb"
)

// RadioInfo 是「正在播放」页面需要的电台信息，由 radio.Player 的状态转换而来。
// 不含每秒变化的 Elapsed：那一块走局部脏行刷新，避免整屏每秒重建。
type RadioInfo struct {
	Playing    bool
	Name       string
	Format     string
	Source     string
	Status     string // idle / connecting / playing / stopped / error
	Error      string
	Backend    string
	Index      int
	Total      int
	Started    time.Time
	UpdateTime string
}

func (r *Renderer) SetRadio(v RadioInfo) {
	r.mu.Lock()
	r.radio = v
	r.mu.Unlock()
}

func (r *Renderer) Radio() RadioInfo {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.radio
}

// M20 台名窗口：x=8..154、baseline=92、16pt。脏行下沿从 70 扩到 100
// 才能把滚动文字一起刷出去；meta 行(baseline 110)与分区线(118)不受影响。
const (
	radioNameX0       = 8
	radioNameX1       = 154
	radioNameBaseline = 92
	radioNameSize     = 16
	radioNameY1       = 100
)

// drawRadioName 是 M20 的动态层：播放时长台名做无缝跑马灯，逐像素高饱和
// 彩虹随时间横向流动；停播或关掉彩带时退化为居中静态白字。
// 静态底图里这一块是空的，每帧 CopyFrom(base) 天然擦掉上一帧，不会重影。
func (r *Renderer) drawRadioName(c *fb.Canvas, now time.Time, p palette) {
	v := r.Radio()
	name := v.Name
	if name == "" {
		name = "未选择电台"
	}
	avail := radioNameX1 - radioNameX0

	if !r.RadioMarquee() || !v.Playing {
		// 不滚动：居中，白色实心，保持 M15 之前的观感。
		sz := r.fit(radioNameSize, avail, name)
		w := r.CN.Width(sz, name)
		x := radioNameX0 + (avail-w)/2
		if x < radioNameX0 {
			x = radioNameX0
		}
		weight := 1
		if !p.bold {
			weight = 0
		}
		r.cn(c.Img, x, radioNameBaseline, sz, name, p.white, p, weight)
		return
	}

	weight := 1
	if !p.bold {
		weight = 0
	}
	// 色带：每像素推进 2.6°，整屏约走完一圈色环；相位 4 秒循环一次，
	// 看起来像一道持续从左往右扫过的流光，而不是固定的静态渐变。
	const huePerPx = 2.6
	ms := now.UnixNano() / int64(time.Millisecond)
	phase := float64(ms%4000) * 0.09

	w := r.CN.Width(radioNameSize, name)
	gap := 28
	span := w + gap
	// 短台名若 span 小于窗口宽度，同屏会出现两份重复文字；把间隔撑到
	// 「整屏宽 + gap」，让任何时刻都只看到一份台名在慢慢飘过。
	if min := avail + gap; span < min {
		span = min
	}
	// 用毫秒取模而不是 UnixNano*速度，避免 ARM32 上 int 溢出。
	const speedPxPerSec = 22.0
	cycleMs := int64(float64(span) / speedPxPerSec * 1000)
	if cycleMs < 1 {
		cycleMs = 1
	}
	off := int(float64(ms%cycleMs) * speedPxPerSec / 1000)
	const fade = 10
	for i := 0; i < 2; i++ {
		x := radioNameX0 - off + i*span
		if x > radioNameX1 {
			break
		}
		r.CN.DrawBoldSpectrum(c.Img, x, radioNameBaseline, radioNameSize, name,
			weight, radioNameX0, radioNameX1, fade, huePerPx, phase)
	}
}

func (r *Renderer) radioKey() string {
	v := r.Radio()
	// 刻意不含 Started 的秒数：只有整分钟的切台/状态变化才重建底图。
	return fmt.Sprintf("%s|%s|%s|%s|%s|%s|%d|%d|%v",
		v.Name, v.Format, v.Source, v.Status, v.Error, v.Backend, v.Index, v.Total, v.Playing)
}

// truncate 按像素宽度裁掉尾部，长台名不会被右侧的时长压住。
func (r *Renderer) truncate(size, maxW int, s string) string {
	rs := []rune(s)
	for len(rs) > 1 && r.CN.Width(size, string(rs)) > maxW {
		rs = rs[:len(rs)-1]
	}
	return string(rs)
}

// drawRadio 与时钟页共用同一套骨架：左上短条、两行头部、
// y=42 分区线、中间主内容、y=118 分区线、底栏。
// 差异是中间区改成「状态 + 时长胶囊」在上、台名居中、格式在下。
func (r *Renderer) drawRadio(c *fb.Canvas, now time.Time, p palette) {
	v := r.Radio()
	st := r.Sys()

	r.drawHeaderBand(c, p)

	source := v.Source
	if source == "" {
		source = "网络收音机"
	}
	r.cn(c.Img, 8, 18, r.fit(11, 146, source), source, p.city, p, 1)

	sub := "电台列表"
	if v.Total > 0 {
		sub = fmt.Sprintf("频道 %d / %d", v.Index, v.Total)
	}
	if f := strings.ToUpper(v.Format); f != "" {
		sub += " · " + f
	}
	r.cn(c.Img, 8, 34, r.fit(10, 146, sub), sub, p.weather, p, 1)

	c.HLine(42, 8, 154, p.line)

	// 上排：左侧状态点 + 状态文字，右侧时长胶囊（框画在底图，
	// 数字由 drawDynamic 每秒叠进框内，不会出现孤立漂浮的数字）。
	statusTxt, statusCol := radioStatus(v)
	c.Rect(8, 55, 11, 58, statusCol)
	r.cn(c.Img, 18, 62, r.fit(10, 84, statusTxt), statusTxt, p.white, p, 1)
	// 胶囊加宽到 50px，让 11pt 数字字体的「00:00」左右各留几像素，
	// 不至于贴着框线；左侧状态文字最远到 x=102，不会相撞。
	c.Rect(106, 48, 156, 66, p.panel)
	c.HLine(48, 106, 156, p.line)
	c.HLine(66, 106, 156, p.line)

	// M20：台名改由 drawRadioName 作为动态层逐帧绘制（彩色跑马灯）。
	// 这里刻意留空：静态底图必须干净，否则每帧 CopyFrom(base) 会把上一帧
	// 的文字带回来叠成重影。窗口 x=8..154、baseline 92 保持不变。

	meta := ""
	if v.Error != "" {
		meta = v.Error
	} else {
		meta = strings.ToUpper(v.Format)
		if meta == "" {
			meta = "AAC"
		}
		if v.Backend != "" {
			meta += " · " + v.Backend
		}
	}
	r.cn(c.Img, 8, 110, 9, r.truncate(9, 146, meta), p.dim, p, 1)

	r.drawStatusBar(c, st, p)
}

func radioStatus(v RadioInfo) (string, color.RGBA) {
	switch v.Status {
	case "playing":
		return "正在播放", rgb(0x3D, 0xE0, 0xB0)
	case "connecting":
		return "连接中", rgb(0xFF, 0xD1, 0x66)
	case "error":
		return "播放失败", rgb(0xFF, 0x7A, 0x7A)
	case "stopped":
		return "已停止", rgb(0x9E, 0xB4, 0xC8)
	default:
		return "待机", rgb(0x9E, 0xB4, 0xC8)
	}
}

// drawDynamic 每秒只重画 y=44~70 这一小块：
// 时钟页把秒数作为上标放在大时间右侧，收音机页把时长写进胶囊框。
func (r *Renderer) drawDynamic(c *fb.Canvas, now time.Time, p palette, page string) {
	if page == "music" {
		// M21：歌名流光 + LRC 当前行 + 时长，全部走动态层局部刷新。
		r.drawMusicDynamic(c, now, p)
		return
	}
	if page == "radio" {
		r.drawRadioName(c, now, p) // M20：台名彩色跑马灯（每帧重画）
		v := r.Radio()
		if !v.Playing || v.Started.IsZero() {
			return
		}
		d := now.Sub(v.Started)
		if d < 0 {
			d = 0
		}
		txt := fmt.Sprintf("%02d:%02d", int(d.Minutes()), int(d.Seconds())%60)
		// M20：时长改用实心黑体数字 + 硬边二值化。原先用的 wwDigital 是
		// 空心轮廓字形，11pt 时轮廓只有 1px，二值化后 "00:00" 会变成四个
		// 空心方框（真机与本地同一份字体，都会中招）；胶囊只有 44px 宽，
		// 也塞不下 15pt 的轮廓数字。黑体数字是实心笔画，硬边后清晰可读。
		font := r.CN
		sz := 11
		for sz > 9 && font.Width(sz, txt) > 44 {
			sz--
		}
		// 固定左起点：右对齐会让比例字宽的「11:11」和「00:00」
		// 左边缘每分钟左右跳。框内 x=110 起、44px 可用。
		font.DrawCrisp(c.Img, 110, 61, sz, txt, p.sec, 128)
		return
	}

	// 秒数跟大时间必须用同一套数字字体。原先走 r.cn() → simfang 仿宋
	// 12pt + dilate 伪粗体：仿宋数字本身带斜势、笔画细，膨胀后每笔
	// 变成两个半透明像素并互相粘连，落到 RGB565 上就是一层灰绿毛边，
	// 密集数字（:38 / :58）尤其糊成一团。
	// wwDigital 是空心轮廓字形，12pt 时轮廓只有 1px 且全是半透明边缘，
	// 所以必须把字号提到 15pt 让轮廓有 2px 实线；大时间相应从 34 收到
	// 32pt 腾出空间，秒数才不会挤在大数字上。
	font := r.clockFont()
	txt := ":" + now.Format("05")
	// 起点固定，不随时分的比例字宽变化；保险钳位只防止换字体时越界。
	x := secondX
	if maxX := secondRight - font.Width(secondSize, txt); x > maxX {
		x = maxX
	}
	// 硬边：覆盖率过半才落笔，写出来是纯色像素，没有灰绿毛边。
	font.DrawCrisp(c.Img, x, 61, secondSize, txt, p.sec, 128)
}
