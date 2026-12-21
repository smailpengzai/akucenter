// akuboot 是 M20-r2 的独立开机动画播放器。
//
// 背景：M19 停掉 sysboot 后，原厂 /opt/aku/web/sys_boot 不再运行，它负责的
// 开机动画（booting / miui / 404 / harm / charging1 / xp 六套 BMP 序列）也就
// 消失了。本程序由 aku-boot-anim.service 在 akucenter 之前运行，播完才把
// framebuffer 交给 akucenter，避免两个进程同时写 /dev/fb0。
//
// 三种模式：
//   tech    自带程序化「科技感」动画，零素材、刷机后也一定能播（默认）
//   vendor  随机挑一套原厂 BMP 帧目录播放，自己解 8/24bit BMP，不依赖厂商二进制
//   random  从 tech + 现存原厂目录里随机挑一套
//   off     跳过
package main

import (
	"flag"
	"fmt"
	"image"
	"image/color"
	"log"
	"math"
	"math/rand"
	"os"
	"path/filepath"
	"sort"
	"time"

	"akucenter/internal/fb"
	"akucenter/internal/render"
)

var vendorDirs = []string{"booting", "miui", "404", "harm", "charging1", "xp"}

func rgba(r, g, b uint8) color.RGBA { return color.RGBA{R: r, G: g, B: b, A: 255} }

// hsv：高饱和流光，色相随时间缓慢推进。
func hsv(h, s, v float64) color.RGBA {
	h = math.Mod(h, 360)
	if h < 0 {
		h += 360
	}
	c := v * s
	x := c * (1 - math.Abs(math.Mod(h/60, 2)-1))
	m := v - c
	var r, g, b float64
	switch {
	case h < 60:
		r, g, b = c, x, 0
	case h < 120:
		r, g, b = x, c, 0
	case h < 180:
		r, g, b = 0, c, x
	case h < 240:
		r, g, b = 0, x, c
	case h < 300:
		r, g, b = x, 0, c
	default:
		r, g, b = c, 0, x
	}
	return rgba(uint8((r+m)*255), uint8((g+m)*255), uint8((b+m)*255))
}

func drawTech(c *fb.Canvas, txt *render.Text, p float64, t time.Duration) {
	const W, H = fb.Width, fb.Height
	cx, cy := float64(W)/2, 57.0
	ang := t.Seconds() * 150 // 度/秒
	toRad := math.Pi / 180

	c.VGrad(rgba(3, 8, 20), rgba(8, 28, 52))
	grid := rgba(16, 40, 64)
	for x := 0; x < W; x += 18 {
		c.Rect(x, 0, x, H-1, grid)
	}
	for y := 0; y < H; y += 18 {
		c.Rect(0, y, W-1, y, grid)
	}

	// 四角定位框
	corner := rgba(46, 150, 190)
	c.Line(4, 5, 24, 5, 1, corner)
	c.Line(5, 4, 5, 22, 1, corner)
	c.Line(W-25, 5, W-5, 5, 1, corner)
	c.Line(W-6, 4, W-6, 22, 1, corner)
	c.Line(4, H-6, 24, H-6, 1, corner)
	c.Line(5, H-23, 5, H-5, 1, corner)
	c.Line(W-25, H-6, W-5, H-6, 1, corner)
	c.Line(W-6, H-23, W-6, H-5, 1, corner)

	// 扫描光带
	sy := int(p * H)
	for dy := -4; dy <= 4; dy++ {
		a := uint8(96 - uint8(absInt(dy))*20)
		if a == 0 {
			continue
		}
		for x := 0; x < W; x++ {
			c.Blend(x, sy+dy, rgba(90, 215, 255), a)
		}
	}

	// 中央能量环
	dim := rgba(28, 74, 104)
	c.Ring(cx, cy, 31, 1.0, dim)
	c.Ring(cx, cy, 23, 1.0, rgba(24, 58, 84))
	hue := 185 + 55*math.Sin(t.Seconds()*1.6)
	c.Arc(cx, cy, 31, 2.4, ang, ang+112, hsv(hue, 0.85, 1))
	c.Arc(cx, cy, 31, 2.4, ang+180, ang+248, hsv(hue+110, 0.8, 1))
	c.Arc(cx, cy, 23, 1.6, -ang*0.7, -ang*0.7+150, rgba(70, 235, 200))
	c.Disc(cx, cy, 3.2, rgba(235, 250, 255))
	c.Ring(cx, cy, 7.5, 0.8, rgba(50, 120, 160))
	for k := 0; k < 3; k++ {
		a := (ang + float64(k)*120) * toRad
		c.Disc(cx+31*math.Cos(a), cy+31*math.Sin(a), 2.0, hsv(hue+float64(k)*60, 0.8, 1))
	}

	if txt != nil {
		txt.DrawBold(c.Img, 8, 21, 13, "AKU CENTER", rgba(236, 246, 255), 1)
		txt.DrawRight(c.Img, W-9, 21, 9, "M20", rgba(90, 220, 255))
		sub := "SYSTEM INITIALIZING"
		txt.Draw(c.Img, 8, 94, 9, sub, rgba(126, 168, 196))
		txt.Draw(c.Img, 8, H-8, 8, "BOOT  NET  AUDIO  UI", rgba(78, 122, 152))
		pct := fmt.Sprintf("%3.0f%%", p*100)
		txt.DrawRight(c.Img, W-9, H-8, 9, pct, rgba(160, 235, 255))
	}

	// 进度条
	c.RoundRectStroke(9, 103, W-10, 110, 3, 1, rgba(34, 82, 110))
	x1 := float64(9) + float64(W-19)*p
	if x1 > 10 {
		c.RoundRect(9, 103, x1, 110, 3, hsv(hue, 0.7, 1))
	}
}

func absInt(v int) int {
	if v < 0 {
		return -v
	}
	return v
}

func playTech(dev *fb.Device, c *fb.Canvas, txt *render.Text, frameMs int, total time.Duration) {
	start := time.Now()
	log.Printf("开机动画: 科技感程序化动画，时长 %s / %dms 每帧", total, frameMs)
	for {
		p := float64(time.Since(start)) / float64(total)
		if p > 1 {
			p = 1
		}
		drawTech(c, txt, p, time.Since(start))
		if err := dev.Flush(c); err != nil {
			log.Printf("开机动画: 刷屏失败 %v", err)
			return
		}
		if p >= 1 {
			break
		}
		time.Sleep(time.Duration(frameMs) * time.Millisecond)
	}
	time.Sleep(180 * time.Millisecond) // 末帧停一瞬，交棒给 akucenter
}

func drawImage(c *fb.Canvas, img *image.RGBA) {
	c.Fill(rgba(0, 0, 0))
	w, h := img.Bounds().Dx(), img.Bounds().Dy()
	ox, oy := (fb.Width-w)/2, (fb.Height-h)/2
	for y := 0; y < h; y++ {
		row := y * img.Stride
		for x := 0; x < w; x++ {
			i := row + x*4
			c.Blend(ox+x, oy+y,
				rgba(img.Pix[i], img.Pix[i+1], img.Pix[i+2]), img.Pix[i+3])
		}
	}
}

func vendorSets(root string) ([]string, map[string][]string) {
	var names []string
	sets := map[string][]string{}
	for _, d := range vendorDirs {
		dir := filepath.Join(root, d)
		files, _ := filepath.Glob(filepath.Join(dir, "*.bmp"))
		if len(files) == 0 {
			continue
		}
		sort.Strings(files)
		names = append(names, d)
		sets[d] = files
	}
	return names, sets
}

// playVendor 返回 false 表示没有可用的原厂帧，调用方应回退到科技感动画。
func playVendor(dev *fb.Device, c *fb.Canvas, root string, rnd *rand.Rand, frameMs int, total time.Duration) bool {
	names, sets := vendorSets(root)
	if len(names) == 0 {
		return false
	}
	name := names[rnd.Intn(len(names))]
	files := sets[name]
	start := time.Now()
	log.Printf("开机动画: 原厂 %s（%d 帧，%dms/帧）", name, len(files), frameMs)
	bad := 0
	for _, f := range files {
		if time.Since(start) > total {
			break
		}
		b, err := os.ReadFile(f)
		if err != nil {
			bad++
			continue
		}
		img, err := decodeBMP(b)
		if err != nil {
			if bad == 0 {
				log.Printf("开机动画: %s 解不出来(%v)", filepath.Base(f), err)
			}
			bad++
			if bad > 3 {
				return false
			}
			continue
		}
		drawImage(c, img)
		if err := dev.Flush(c); err != nil {
			log.Printf("开机动画: 刷屏失败 %v", err)
			return false
		}
		time.Sleep(time.Duration(frameMs) * time.Millisecond)
	}
	return bad < len(files)
}

func main() {
	fbPath := flag.String("fb", "/dev/fb0", "帧缓冲设备")
	fontCN := flag.String("font-cn", "", "中文 TTF（缺了只画图形，不写文字）")
	mode := flag.String("mode", "tech", "tech / vendor / random / off")
	vendorRoot := flag.String("vendor-dir", "/opt/aku/web", "原厂 BMP 动画帧根目录")
	frameMs := flag.Int("ms", 80, "每帧延时（毫秒）")
	maxSec := flag.Int("max", 6, "动画最长秒数（防止卡住开机）")
	flag.Parse()

	if *mode == "off" {
		log.Printf("开机动画: 已通过配置关闭")
		return
	}
	if *frameMs < 20 {
		*frameMs = 20
	}
	if *frameMs > 500 {
		*frameMs = 500
	}
	if *maxSec < 1 {
		*maxSec = 1
	}
	total := time.Duration(*maxSec) * time.Second

	dev, err := fb.Open(*fbPath)
	if err != nil {
		log.Printf("开机动画: 打不开 %s(%v)，跳过（不影响开机）", *fbPath, err)
		return
	}
	defer dev.Close()
	if dev.IsVirtual() {
		log.Printf("开机动画: 虚拟画布模式，跳过")
		return
	}

	var txt *render.Text
	if *fontCN != "" {
		if t, e := render.NewText(*fontCN); e == nil {
			t.SetBrightness(100)
			txt = t
		} else {
			log.Printf("开机动画: 字体不可用(%v)，只画图形", e)
		}
	}

	c := fb.NewCanvas()
	rnd := rand.New(rand.NewSource(time.Now().UnixNano()))
	chosen := *mode
	if chosen == "random" {
		names, _ := vendorSets(*vendorRoot)
		pool := append([]string{"tech"}, names...)
		chosen = pool[rnd.Intn(len(pool))]
	}

	played := false
	switch chosen {
	case "vendor":
		played = playVendor(dev, c, *vendorRoot, rnd, *frameMs, total)
	default:
		if chosen != "tech" {
			log.Printf("开机动画: 未知模式 %s，按 tech 处理", chosen)
		}
	}
	if !played {
		playTech(dev, c, txt, *frameMs, total)
	}
	log.Printf("开机动画: 播放结束，把屏幕交给 akucenter")
}
