package render

import (
	"fmt"
	"image/color"
	"strings"
	"time"

	"akucenter/internal/fb"
)

// MusicLyricLine 是屏幕用的一行歌词。与 music.LyricLine 字段一致，
// 由 main 做一次转换，避免 render 反向依赖 music 包。
type MusicLyricLine struct {
	Time float64
	Text string
}

// MusicInfo 是「正在播放」音乐页的渲染输入。Elapsed / LineIdx 由
// main 在每帧调用 SetMusic 时刷新，歌词因此跟着设备播放进度走，
// 而不是跟着控制端浏览器的 audio 时钟。
type MusicInfo struct {
	Playing   bool
	Paused    bool
	Buffering bool // M21-r19：整首缓存下载中；屏幕状态显示「缓存中」而不是「正在播放」
	CachePct  int  // M21-r26：整首缓存下载百分比 0~100；Buffering 时显示「缓存中 62%」
	Status    string
	Error     string
	Name      string
	Singer    string
	Album     string
	Source    string
	Quality   string
	Elapsed   float64
	Duration  float64
	// LyricAt 是歌词时间轴上的当前时刻（= Elapsed + 歌词整体偏移，r44）。
	// 与 Elapsed 分开是为了让「时长胶囊」显示真实进度，而滚动相位可以按偏移走。
	LyricAt  float64
	Lines    []MusicLyricLine
	LineIdx  int
	Spectrum []int // M21-r7：16 段实时频谱（0..255），驱动播放页律动柱
}

func (r *Renderer) SetMusic(v MusicInfo) {
	r.mu.Lock()
	r.music = v
	r.mu.Unlock()
}

func (r *Renderer) Music() MusicInfo {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.music
}

// 音乐页版面：头部两行 → y=42 分区线 → 状态/时长胶囊 → 歌名彩色跑马灯
// → 当前歌词 + 下一句 → y=108..117 横向音谱律动 → y=118 绿线 → 共用底栏。
// 歌名、歌词与律动都走动态层，静态底图必须留空，否则 CopyFrom 会带残影。
const (
	musicNameX0       = 8
	musicNameX1       = 154
	musicNameBaseline = 88
	musicNameSize     = 16
	musicLyricY0      = 92
	musicLyricCurBase = 102
	musicLyricNxtBase = 114
	musicLyricY1      = 117 // 脏行下沿需覆盖律动底行(baseY)，否则细线刷不进 fb0
)

func (r *Renderer) musicKey() string {
	v := r.Music()
	// 当前歌词行号 / 已播秒数不进 key：它们由动态层每帧重画。
	// r25：Buffering 必须进 key —— 状态胶囊（正在播放 / 缓存中）画在静态底图上，
	// 漏掉它就会出现「已经出声了，屏幕还一直显示缓存中」：底图 key 没变，不重建。
	// r26：缓存百分比同样画在底图上，但按 10% 一档进 key —— 每 1% 重建一次静态底图
	// 在单核 ARM 上是白烧 CPU，10% 一档既看得出在动，也只重建最多 10 次。
	return fmt.Sprintf("%s|%s|%s|%s|%s|%s|%v|%v|%v|%d|%d|%s",
		v.Name, v.Singer, v.Album, v.Source, v.Quality,
		v.Status, v.Playing, v.Paused, v.Buffering, v.CachePct/10, len(v.Lines), v.Error)
}

// drawMusic 只画静态骨架；歌名、歌词、时长都在 drawMusicDynamic。
func (r *Renderer) drawMusic(c *fb.Canvas, p palette) {
	v := r.Music()
	st := r.Sys()

	r.drawHeaderBand(c, p)

	title := "音乐"
	if v.Source != "" {
		title += " · " + v.Source
	}
	if v.Quality != "" {
		title += " · " + strings.ToUpper(v.Quality)
	}
	r.cn(c.Img, 8, 18, r.fit(11, 146, title), title, p.city, p, 1)

	// r27：简介（歌手 · 专辑）留在静态底图上——用户明确只要「当前歌词」滚动，
	// 简介跟着滚会变成三行一起动、太闹。为了不让它「缺字」且不丢关键信息，
	// 按三级压缩：整行「歌手 · 专辑」放得下就用整行；放不下就只留完整歌手名
	// （专辑是次要信息）；连歌手名都放不下才截断补省略号。
	if v.Error == "" {
		sub, sz := r.musicInfoText(v.Singer, v.Album, 146)
		r.cn(c.Img, 8, 34, sz, sub, p.weather, p, 1)
	}

	c.HLine(42, 8, 154, p.line)

	statusTxt, statusCol := musicStatus(v)
	c.Rect(8, 55, 11, 58, statusCol)
	r.cn(c.Img, 18, 62, r.fit(10, 84, statusTxt), statusTxt, p.white, p, 1)
	c.Rect(106, 48, 156, 66, p.panel)
	c.HLine(48, 106, 156, p.line)
	c.HLine(66, 106, 156, p.line)

	// y=72..88 留给歌名跑马灯；y=92..116 留给两行歌词。这里全部留空。

	if v.Error != "" {
		// 错误提示画在最上方信息行，避免压住动态歌词。
		r.cn(c.Img, 8, 34, r.fit(10, 146, v.Error), r.truncate(10, 146, v.Error), p.weather, p, 1)
	}

	r.drawStatusBar(c, st, p)
}

// elide 按像素把 s 裁进 avail，并在末尾补省略号。
// truncate 只做像素裁剪、不提示「后面还有」，用户会以为字就这么短；
// 而且它按 rune 切，这里退回字符给省略号腾位也要按 rune 退，否则中文会被切成半个字节。
func (r *Renderer) elide(sz, avail int, s string) string {
	if sz <= 0 || s == "" || r.CN.Width(sz, s) <= avail {
		return s
	}
	rs := []rune(r.truncate(sz, avail, s))
	for len(rs) > 0 && r.CN.Width(sz, string(rs)+"…") > avail {
		rs = rs[:len(rs)-1]
	}
	return string(rs) + "…"
}

// musicInfoText 把「歌手 · 专辑」压进一行，三级降级：整行 → 只留完整歌手名 →
// 8pt 截断。专辑是次要信息，先丢它；截断是最后手段，因为「Michael Learns To
// Rock · T…」这种既读不出歌手也读不出专辑，不如直接给完整的歌手名。
// 这一行固定不滚动（用户要求只滚当前歌词），所以必须靠字号与降级解决宽度。
func (r *Renderer) musicInfoText(singer, album string, avail int) (string, int) {
	if singer == "" {
		singer = "自定义音源"
	}
	full := singer
	if album != "" {
		full += " · " + album
	}
	for _, cand := range []string{full, singer} {
		sz := r.fit(10, avail, cand)
		if r.CN.Width(sz, cand) <= avail {
			return cand, sz
		}
	}
	return r.elide(8, avail, singer), 8
}

func musicStatus(v MusicInfo) (string, color.RGBA) {
	switch {
	case v.Paused:
		return "已暂停", rgb(0xFF, 0xD1, 0x66)
	case v.Status == "error":
		return "播放失败", rgb(0xFF, 0x7A, 0x7A)
	case v.Buffering:
		// r19：缓存期间没有声音，不能显示「正在播放」，明确提示还在下载。
		// r26：带上百分比，用户能看出是在动还是卡死了（0 表示进度未知）。
		// r29：100% 也要带数字 —— 下载完到首帧出声还有 1~3 秒，
		// 这几秒只显示「缓存中」会让人以为卡住了（而且正好是最容易被看到的一段）。
		if v.CachePct >= 1 {
			return fmt.Sprintf("缓存中 %d%%", v.CachePct), rgb(0xFF, 0xD1, 0x66)
		}
		return "缓存中", rgb(0xFF, 0xD1, 0x66)
	case v.Playing:
		return "正在播放", rgb(0x3D, 0xE0, 0xB0)
	case v.Status == "connecting":
		return "连接中", rgb(0xFF, 0xD1, 0x66)
	default:
		return "待机", rgb(0x9E, 0xB4, 0xC8)
	}
}

// drawMusicName 复用 M20 电台台名的流光跑马灯做法：逐像素高饱和彩虹 +
// 无缝滚动；停播 / 暂停时退化为居中静态白字，避免暂停后还在飘。
func (r *Renderer) drawMusicName(c *fb.Canvas, now time.Time, p palette) {
	v := r.Music()
	name := v.Name
	if name == "" {
		name = "未选择歌曲"
	}
	avail := musicNameX1 - musicNameX0
	weight := 1
	if !p.bold {
		weight = 0
	}
	if !v.Playing || v.Paused {
		sz := r.fit(musicNameSize, avail, name)
		w := r.CN.Width(sz, name)
		x := musicNameX0 + (avail-w)/2
		if x < musicNameX0 {
			x = musicNameX0
		}
		r.cn(c.Img, x, musicNameBaseline, sz, name, p.white, p, weight)
		return
	}
	const huePerPx = 2.6
	ms := now.UnixNano() / int64(time.Millisecond)
	phase := float64(ms%4000) * 0.09
	w := r.CN.Width(musicNameSize, name)
	// r27：歌名放得下就居中静态（颜色照样流光），不再整行飘来飘去。
	// 16pt 下「晴天」这种两字歌名只有 32px，原来也会横穿屏幕滚一圈，
	// 滚动过程中有一半时间只露出半个名字，看着就像「显示不全」。
	if w <= avail {
		x := musicNameX0 + (avail-w)/2
		r.CN.DrawBoldSpectrum(c.Img, x, musicNameBaseline, musicNameSize, name,
			weight, musicNameX0, musicNameX1, 0, huePerPx, phase)
		return
	}
	gap := 28
	span := w + gap
	if min := avail + gap; span < min {
		span = min
	}
	const speedPxPerSec = 22.0
	cycleMs := int64(float64(span) / speedPxPerSec * 1000)
	if cycleMs < 1 {
		cycleMs = 1
	}
	off := int(float64(ms%cycleMs) * speedPxPerSec / 1000)
	const fade = 10
	for i := 0; i < 2; i++ {
		x := musicNameX0 - off + i*span
		if x > musicNameX1 {
			break
		}
		r.CN.DrawBoldSpectrum(c.Img, x, musicNameBaseline, musicNameSize, name,
			weight, musicNameX0, musicNameX1, fade, huePerPx, phase)
	}
}

// 律动配色：青绿 → 蓝 → 紫 → 粉 → 橙，沿横向渐变，
// 半透明细线不压歌词；只用在频谱上，不动其它页面配色。
var spectrumColors = []color.RGBA{
	rgb(0x3D, 0xE0, 0xB0), rgb(0x4D, 0xC8, 0xFF), rgb(0x7B, 0x8C, 0xFF),
	rgb(0xB0, 0x7B, 0xFF), rgb(0xFF, 0x7B, 0xB8), rgb(0xFF, 0xB0, 0x66),
}

// drawSpectrum 把 16 段频谱横向铺到歌词下方绿线（y=118）上：
// 每 2px 一根 1px 细线，从绿线向上起跳（最高 20px），柱体半透明、
// 顶端 1px 稍亮，横向连成一条彩色跳动光带。
// 停止 / 缓冲时频谱全 0，细线自然消失。
func (r *Renderer) drawSpectrum(c *fb.Canvas, spec []int) {
	if len(spec) < 2 {
		return
	}
	const (
		x0    = musicNameX0
		x1    = musicNameX1
		baseY = 117 // 绿线 y=118 上方紧邻一行
		maxH  = 20  // 跳动高度翻倍
		step  = 2   // 1px 线 + 1px 空隙
	)
	last := len(spec) - 1
	span := float64(x1 - x0)
	for x := x0; x <= x1; x += step {
		pos := float64(x-x0) / span * float64(last)
		j := int(pos)
		if j >= last {
			j = last - 1
		}
		f := pos - float64(j)
		amp := float64(spec[j])*(1-f) + float64(spec[j+1])*f
		// 静音段也保留 1px 底线，整条横向始终有一条贴着绿线的细带；
		// 有能量时对应位置才向上跳起，避免前奏时律动只挤在左端一小截。
		h := int(amp / 255.0 * maxH)
		if h < 1 {
			h = 1
		}
		tint := spectrumColors[(x-x0)*len(spectrumColors)/(x1-x0+1)]
		body := color.RGBA{R: tint.R, G: tint.G, B: tint.B, A: 90}
		peak := color.RGBA{R: tint.R, G: tint.G, B: tint.B, A: 210}
		if h > 1 {
			c.Rect(x, baseY-h+1, x, baseY, body)
		}
		c.Blend(x, baseY-h, peak, peak.A)
	}
}

// drawMusicDynamic 每帧重画：横向律动 + 歌名 + 当前歌词（超宽滚动） + 下一句 + 时长胶囊。
func (r *Renderer) drawMusicDynamic(c *fb.Canvas, now time.Time, p palette) {
	r.drawMusicName(c, now, p)
	v := r.Music()
	// r27：滚动只在「会话进行中」关掉（停止/待机才静）。
	// 暂停时继续滚动是故意的：暂停正是用户想看全歌词的时候，
	// 一停就定格在半句话上，等于又变回「显示不全」。
	animate := v.Playing
	if v.Playing && !v.Paused {
		r.drawSpectrum(c, v.Spectrum)
	}

	// 歌词：当前行白色高亮，下一句用暗色小字预告。
	// r27：只在「当前行」上滚动。原来长句靠「缩到 8pt + 硬截断」，英文歌词缩到底
	// 也放不下、尾部直接消失；现在 9pt 以上放得下就居中静态，连 9pt 都放不下
	// （典型是长英文句）就用 11pt 滚动，字号反而更大更好认。
	// 简介与下一句不参与滚动：三行同时动太闹，而且下一句只是预告。
	cur, next, prelude := "", "", false
	curPhase := 0.0
	// r44：歌词相位用 LyricAt（带整体偏移），时长胶囊仍用真实进度 Elapsed。
	lyricAt := v.LyricAt
	if lyricAt <= 0 {
		lyricAt = v.Elapsed
	}
	if v.LineIdx >= 0 && v.LineIdx < len(v.Lines) {
		cur = v.Lines[v.LineIdx].Text
		// 相位从「本句开始唱」那一刻算，保证每句都从第一个字滚出来。
		curPhase = lyricAt - v.Lines[v.LineIdx].Time
		if v.LineIdx+1 < len(v.Lines) {
			next = v.Lines[v.LineIdx+1].Text
		}
	} else if len(v.Lines) > 0 {
		// 前奏还没到第一句：把第一句用暗色放在主行位置，既不误导成「正在唱」，
		// 也不会让屏幕中段空一大块。
		cur, prelude = v.Lines[0].Text, true
		curPhase = lyricAt - v.Lines[0].Time
	}
	if cur != "" {
		sz := r.fit(11, 146, cur)
		if sz < 9 {
			sz = 11 // 缩到 8pt 仍放不下：不缩了，改成滚动
		}
		col, weight := p.white, 1
		if prelude {
			col, weight = p.dim, 0
		}
		// r27：滚动节奏跟着这一句的时长走 —— 用 45% 的时间滚完溢出部分，
		// 剩下的时间让整句停在屏幕上读完。固定速度在快歌里会「还没看全就切句」。
		trav := 2.2
		if v.LineIdx >= 0 && v.LineIdx+1 < len(v.Lines) {
			if d := v.Lines[v.LineIdx+1].Time - v.Lines[v.LineIdx].Time; d > 0.8 {
				trav = d * 0.45
			}
		}
		if trav < 0.9 {
			trav = 0.9
		}
		if trav > 4.5 {
			trav = 4.5
		}
		r.drawScrollText(c, musicNameX0, musicNameX1, musicLyricCurBase, sz, cur,
			col, p, weight, marqueeOpt{
				animate: animate, traverseSec: trav, holdSec: 1.5, phaseSec: curPhase,
			})
	}
	if next != "" {
		// 下一句是预告、不是「正在唱」，静态展示即可。
		// 9pt 下绝大多数中文短句放得下；真放不下就截断补省略号，
		// 不让它跟着当前行一起滚（两行同速滚动反而更难读）。
		nz := 9
		nt := r.elide(nz, 146, next)
		w := r.CN.Width(nz, nt)
		x := musicNameX0 + (146-w)/2
		if x < musicNameX0 {
			x = musicNameX0
		}
		r.cn(c.Img, x, musicLyricNxtBase, nz, nt, p.dim, p, 0)
	}

	// 时长胶囊：与电台页一致，走硬边数字避免糊。
	d := v.Elapsed
	if d < 0 {
		d = 0
	}
	txt := fmt.Sprintf("%02d:%02d", int(d/60), int(d)%60)
	font := r.CN
	sz := 11
	for sz > 9 && font.Width(sz, txt) > 44 {
		sz--
	}
	font.DrawCrisp(c.Img, 110, 61, sz, txt, p.sec, 128)
}
