// Package render 提供纯 Go 的 TrueType 字形栅格化（无 cgo、无 FreeType）。
package render

import (
	"fmt"
	"image"
	"image/color"
	"image/draw"
	"math"
	"sync"
	"sync/atomic"

	"golang.org/x/image/font"
	"golang.org/x/image/font/opentype"
	"golang.org/x/image/font/sfnt"
	"golang.org/x/image/math/fixed"
)

type glyphKey struct {
	size int
	r    rune
}

type glyph struct {
	mask, bold *image.Alpha // bold = 水平膨胀 1px 后的字形，用于单遍伪粗体
	offX, offY int
	adv        int
}

// dilate 把字形水平膨胀 1px：out[x] 同时接收 src[x] 与 src[x-1]，
// 覆盖率按「两次独立 alpha 混合」合成，等价于把整串文字画两遍（x 与 x+1）。
// 这样伪粗体只需单遍绘制，Cortex-A8 上渲染耗时可回到接近原始水平。
func dilate(src *image.Alpha) *image.Alpha {
	sb := src.Bounds()
	w, h := sb.Dx(), sb.Dy()
	sp, ss, sbase := src.Pix, src.Stride, src.PixOffset(sb.Min.X, sb.Min.Y)
	out := image.NewAlpha(image.Rect(0, 0, w+1, h))
	op, os := out.Pix, out.Stride
	for y := 0; y < h; y++ {
		srow := sbase + y*ss
		orow := y * os
		for x := 0; x < w; x++ {
			a := int(sp[srow+x])
			if a == 0 {
				continue
			}
			for _, dx := range [...]int{0, 1} {
				cur := int(op[orow+x+dx])
				// 1-(1-c)(1-a)，用整数近似避免浮点
				merged := cur + a - cur*a/255
				op[orow+x+dx] = uint8(merged)
			}
		}
	}
	return out
}

// Text 是带字形缓存的字体渲染器。size 单位为磅，DPI 固定 96（与原厂 FreeType 一致）。
type Text struct {
	sf       *sfnt.Font
	faces    map[int]font.Face
	cache    map[glyphKey]*glyph
	mu       sync.RWMutex
	name     string
	Fallback *Text // 只通过 SetFallback / ensureFallback 修改，读取走 fbMu
	fbMu     sync.RWMutex
	fbOnce   sync.Once
	fbPath   string

	// 亮度增益：屏幕贴了深色镜片，字形反锯齿边缘（低 alpha）几乎看不见。
	// lut 把每个覆盖率按 gamma 抬升，让笔画变实；用原子指针做无锁快照，
	// 避免渲染循环与 Web 调参之间加锁。
	bright atomic.Int32
	lut    atomic.Pointer[[256]uint8]
}

// SetBrightness 设置 0~100 的字形覆盖率增益。
// 0 = 原始栅格化结果；100 = a^(1/3)，弱边缘被大幅抬升。
func (t *Text) SetBrightness(v int) {
	if v < 0 {
		v = 0
	}
	if v > 100 {
		v = 100
	}
	t.bright.Store(int32(v))
	k := 1.0 + float64(v)/50.0 // 1.0 ~ 3.0
	var lut [256]uint8
	for a := 0; a < 256; a++ {
		x := math.Pow(float64(a)/255.0, 1.0/k) * 255.0
		iv := int(x + 0.5)
		if iv > 255 {
			iv = 255
		}
		lut[a] = uint8(iv)
	}
	t.lut.Store(&lut)
	if f := t.fallbackText(); f != nil && f != t {
		f.SetBrightness(v)
	}
}

func (t *Text) Brightness() int { return int(t.bright.Load()) }

// SetFallbackPath 惰性登记缺字回退字体：只有真的遇到主字体没有的字形时才解析。
// 仿宋 10.6MB，绝大多数情况下用不到，没必要一启动就塞进内存。
func (t *Text) SetFallbackPath(path string) {
	t.fbMu.Lock()
	t.fbPath = path
	t.fbMu.Unlock()
}

func (t *Text) SetFallback(f *Text) {
	t.fbMu.Lock()
	t.Fallback = f
	t.fbMu.Unlock()
}

func (t *Text) fallbackText() *Text {
	t.fbMu.RLock()
	f := t.Fallback
	t.fbMu.RUnlock()
	return f
}

func (t *Text) ensureFallback() *Text {
	if f := t.fallbackText(); f != nil {
		return f
	}
	t.fbMu.RLock()
	path := t.fbPath
	t.fbMu.RUnlock()
	if path == "" {
		return nil
	}
	t.fbOnce.Do(func() {
		nf, err := NewText(path)
		if err != nil {
			return
		}
		nf.SetBrightness(t.Brightness())
		t.SetFallback(nf)
	})
	return t.fallbackText()
}

func NewText(path string) (*Text, error) {
	b, err := readFontFile(path)
	if err != nil {
		return nil, fmt.Errorf("读取字体 %s: %w", path, err)
	}
	f, err := opentype.Parse(b)
	if err != nil {
		return nil, fmt.Errorf("解析字体 %s: %w", path, err)
	}
	t := &Text{
		sf: f, faces: map[int]font.Face{}, cache: map[glyphKey]*glyph{}, name: path,
	}
	t.SetBrightness(60)
	return t, nil
}

func (t *Text) face(size int) (font.Face, error) {
	if f, ok := t.faces[size]; ok {
		return f, nil
	}
	f, err := opentype.NewFace(t.sf, &opentype.FaceOptions{
		Size:    float64(size),
		DPI:     96,
		Hinting: font.HintingFull,
	})
	if err != nil {
		return nil, err
	}
	t.faces[size] = f
	return f, nil
}

func (t *Text) get(size int, r rune) *glyph {
	k := glyphKey{size, r}
	// 快路径：绝大多数调用命中缓存，只读锁即可
	t.mu.RLock()
	g, ok := t.cache[k]
	t.mu.RUnlock()
	if ok {
		return g
	}

	t.mu.Lock()
	defer t.mu.Unlock()
	if g, ok := t.cache[k]; ok {
		return g
	}
	f, err := t.face(size)
	if err != nil {
		return &glyph{adv: size}
	}
	// 空白字符只有步进、没有墨迹。simfang 对空格恰好返回空矩形，
	// 若落到「缺字形」分支，每个空格都会被画成一个空心方块。
	if r == ' ' || r == '\t' || r == '\u00A0' || r == '\u3000' {
		adv, _ := f.GlyphAdvance(r)
		g := &glyph{adv: (int(adv) + 32) >> 6}
		t.cache[k] = g
		return g
	}
	dr, mask, maskp, adv, ok := f.Glyph(fixed.Point26_6{}, r)
	if !ok || mask == nil || dr.Empty() {
		if fb := t.ensureFallback(); fb != nil && fb != t {
			g := fb.get(size, r)
			t.cache[k] = g
			return g
		}
		// 真缺字形时留白并保持步进（°、℃ 等符号 simfang 里没有），不画方框
		g := &glyph{adv: (int(adv) + 32) >> 6}
		if g.adv <= 0 {
			g.adv = size / 2
		}
		t.cache[k] = g
		return g
	}
	a := image.NewAlpha(image.Rect(0, 0, dr.Dx(), dr.Dy()))
	draw.Draw(a, a.Bounds(), mask, maskp, draw.Src)
	g = &glyph{
		mask: a, bold: dilate(a),
		offX: int(dr.Min.X), offY: int(dr.Min.Y),
		adv: (int(adv) + 32) >> 6,
	}
	t.cache[k] = g
	return g
}

// Width 返回字符串在指定字号下的像素宽度。
func (t *Text) Width(size int, s string) int {
	w := 0
	for _, r := range s {
		w += t.get(size, r).adv
	}
	return w
}

// draw 是底层绘制；bold=true 时使用预膨胀字形，单遍即可达到伪粗体效果。
// 直接操作 Pix 字节，避免 RGBAAt / SetRGBA 的逐像素接口调用与边界检查。
func (t *Text) draw(dst *image.RGBA, x, baseline, size int, s string, col color.RGBA, bold bool, crisp uint8) {
	pen := x
	b := dst.Bounds()
	dp, ds := dst.Pix, dst.Stride
	lut := t.lut.Load()
	for _, r := range s {
		g := t.get(size, r)
		m := g.mask
		if bold && g.bold != nil {
			m = g.bold
		}
		if m != nil {
			gb := m.Bounds()
			mp, ms, mbase := m.Pix, m.Stride, m.PixOffset(gb.Min.X, gb.Min.Y)
			for ay := 0; ay < gb.Dy(); ay++ {
				py := baseline + g.offY + ay
				if py < b.Min.Y || py >= b.Max.Y {
					continue
				}
				mrow := mbase + ay*ms
				drow := py * ds
				for ax := 0; ax < gb.Dx(); ax++ {
					a := int(mp[mrow+ax])
					if a == 0 {
						continue
					}
					if lut != nil {
						a = int(lut[a])
					}
					// crisp > 0：把覆盖率二值化。低于阈值直接丢弃，其余
					// 拉满到不透明，写进 RGB565 后每个像素非底即纯色，
					// 不再有半透明的灰绿毛边（小字号每秒变化的数字尤其明显）。
					if crisp > 0 {
						if a < int(crisp) {
							continue
						}
						a = 255
					}
					px := pen + g.offX + ax
					if px < b.Min.X || px >= b.Max.X {
						continue
					}
					di := drow + px*4
					ia, inv := a, 255-a
					dp[di] = uint8((int(col.R)*ia + int(dp[di])*inv) / 255)
					dp[di+1] = uint8((int(col.G)*ia + int(dp[di+1])*inv) / 255)
					dp[di+2] = uint8((int(col.B)*ia + int(dp[di+2])*inv) / 255)
					dp[di+3] = 255
				}
			}
		}
		pen += g.adv
	}
}

// Draw 以 (x, baseline) 为基线绘制文字。
func (t *Text) Draw(dst *image.RGBA, x, baseline, size int, s string, col color.RGBA) {
	t.draw(dst, x, baseline, size, s, col, false, 0)
}

// DrawCrisp 用二值化覆盖率绘制硬边文字，专给每秒变化的小号秒数用。
// threshold 是 0~255 的门限：0 等价于 Draw；128 表示覆盖率过半才算笔画。
func (t *Text) DrawCrisp(dst *image.RGBA, x, baseline, size int, s string, col color.RGBA, threshold uint8) {
	if threshold == 0 {
		t.Draw(dst, x, baseline, size, s, col)
		return
	}
	t.draw(dst, x, baseline, size, s, col, false, threshold)
}

// DrawBold 用水平膨胀 1px 的字形模拟粗体。
// 仿宋笔画极细，8~12pt 栅格化后经 RGB565 量化几乎只剩半透明边缘；
// 膨胀后的字形把反锯齿边缘压实，且只需单遍绘制。
//
//	weight 0 = 原样；1 = 水平加粗（推荐，笔画清楚不粘连）；
//	2 = 再叠一遍垂直偏移（仅适合 >=12pt，小字会糊且易越出画布底边）
func (t *Text) DrawBold(dst *image.RGBA, x, baseline, size int, s string, col color.RGBA, weight int) {
	bold := weight >= 1
	t.draw(dst, x, baseline, size, s, col, bold, 0)
	if weight >= 2 {
		t.draw(dst, x, baseline+1, size, s, col, true, 0)
	}
}

// DrawBoldRight 右对齐的伪粗体绘制，weight 带来的 +1px 溢出从左侧扣除。
func (t *Text) DrawBoldRight(dst *image.RGBA, right, baseline, size int, s string, col color.RGBA, weight int) {
	spare := 0
	if weight > 0 {
		spare = 1
	}
	t.DrawBold(dst, right-t.Width(size, s)-spare, baseline, size, s, col, weight)
}

// DrawRight 右对齐绘制。
func (t *Text) DrawRight(dst *image.RGBA, right, baseline, size int, s string, col color.RGBA) {
	t.Draw(dst, right-t.Width(size, s), baseline, size, s, col)
}

// hsvColor 把色相角(0~360)转成高饱和、满亮度的 RGB，专给彩色跑马灯用。
// S=0.82 / V=1.0：深色镜片下够亮，又不会因纯饱和而糊成一团荧光。
func hsvColor(h float64) color.RGBA {
	h = math.Mod(h, 360)
	if h < 0 {
		h += 360
	}
	const s, v = 0.82, 1.0
	c := v * s
	x := c * (1 - math.Abs(math.Mod(h/60, 2)-1))
	m := v - c
	var r, g, b float64
	switch int(h / 60) {
	case 0:
		r, g, b = c, x, 0
	case 1:
		r, g, b = x, c, 0
	case 2:
		r, g, b = 0, c, x
	case 3:
		r, g, b = 0, x, c
	case 4:
		r, g, b = x, 0, c
	default:
		r, g, b = c, 0, x
	}
	return color.RGBA{
		R: uint8((r + m) * 255 + 0.5),
		G: uint8((g + m) * 255 + 0.5),
		B: uint8((b + m) * 255 + 0.5),
		A: 255,
	}
}

// DrawBoldSpectrum 逐像素取色绘制伪粗体文字：每个落笔像素按自己的屏幕 x
// 与相位算色相，形成一条横向流动的高饱和彩虹。x0/x1 把墨迹裁在跑马灯
// 窗口内，文字滚出窗口时不会压到状态栏或元信息行。
//
//	huePerPx  每个像素推进的色相角（度）
//	phase     相位偏移（度），由时间驱动，让彩虹持续流动
//	fade      左右边缘淡出宽度（像素），文字滚进/滚出窗口时不会硬切
func (t *Text) DrawBoldSpectrum(dst *image.RGBA, x, baseline, size int, s string,
	weight, x0, x1, fade int, huePerPx, phase float64) {
	bold := weight >= 1
	t.drawSpectrum(dst, x, baseline, size, s, bold, x0, x1, fade, huePerPx, phase)
	if weight >= 2 {
		t.drawSpectrum(dst, x, baseline+1, size, s, true, x0, x1, fade, huePerPx, phase)
	}
}

func (t *Text) drawSpectrum(dst *image.RGBA, x, baseline, size int, s string,
	bold bool, x0, x1, fade int, huePerPx, phase float64) {
	pen := x
	b := dst.Bounds()
	dp, ds := dst.Pix, dst.Stride
	lut := t.lut.Load()
	for _, r := range s {
		g := t.get(size, r)
		m := g.mask
		if bold && g.bold != nil {
			m = g.bold
		}
		if m != nil {
			gb := m.Bounds()
			mp, ms, mbase := m.Pix, m.Stride, m.PixOffset(gb.Min.X, gb.Min.Y)
			for ay := 0; ay < gb.Dy(); ay++ {
				py := baseline + g.offY + ay
				if py < b.Min.Y || py >= b.Max.Y {
					continue
				}
				mrow := mbase + ay*ms
				drow := py * ds
				for ax := 0; ax < gb.Dx(); ax++ {
					a := int(mp[mrow+ax])
					if a == 0 {
						continue
					}
					px := pen + g.offX + ax
					if px < x0 || px >= x1 || px < b.Min.X || px >= b.Max.X {
						continue
					}
					if lut != nil {
						a = int(lut[a])
					}
					if fade > 0 {
						edge := px - x0
						if right := x1 - px; right < edge {
							edge = right
						}
						if edge < fade {
							a = a * edge / fade
						}
					}
					if a <= 0 {
						continue
					}
					col := hsvColor(float64(px)*huePerPx + phase)
					di := drow + px*4
					ia, inv := a, 255-a
					dp[di] = uint8((int(col.R)*ia + int(dp[di])*inv) / 255)
					dp[di+1] = uint8((int(col.G)*ia + int(dp[di+1])*inv) / 255)
					dp[di+2] = uint8((int(col.B)*ia + int(dp[di+2])*inv) / 255)
					dp[di+3] = 255
				}
			}
		}
		pen += g.adv
	}
}
