// 本机拼图：把时钟页在不同秒数下的「秒数区域」各渲一帧，拼成总览，
// 用来比对秒数字形的清晰度与位置稳定性。
// 用法：clockpreview <cnfont> <digfont> <out.png> [scale]
// 临时工具，不参与设备部署。
package main

import (
	"fmt"
	"image"
	"image/draw"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"akucenter/internal/fb"
	"akucenter/internal/render"
	"akucenter/internal/weather"
)

func main() {
	if len(os.Args) < 4 {
		fmt.Println("usage: clockpreview <cnfont> <digfont> <out.png> [scale]")
		os.Exit(2)
	}
	cnPath, digPath, outPath := os.Args[1], os.Args[2], os.Args[3]
	scale := 4
	if len(os.Args) > 4 {
		scale, _ = strconv.Atoi(os.Args[4])
	}
	if scale < 1 {
		scale = 1
	}
	bright := 100
	if len(os.Args) > 5 {
		bright, _ = strconv.Atoi(os.Args[5])
	}
	theme := "neon"
	if len(os.Args) > 6 {
		theme = os.Args[6]
	}
	cn, err := render.NewText(cnPath)
	if err != nil {
		panic(err)
	}
	cn.SetFallbackPath(cnPath)
	dig, err := render.NewText(digPath)
	if err != nil {
		panic(err)
	}
	r := render.NewRenderer(cn, dig, weather.NewClient("", ""))
	r.SetTheme(theme)
	r.SetBrightness(bright)
	r.SetSeconds(true)
	r.SetPage("clock")

	// 覆盖稀疏 / 密集 / 窄 / 宽各种数字组合，以及跨分钟的 59→00
	secs := []int{0, 8, 11, 17, 23, 30, 38, 42, 47, 55, 58, 59}
	box := image.Rect(98, 40, 162, 74)
	cw, ch := box.Dx()*scale, box.Dy()*scale
	cols := 4
	rows := (len(secs) + cols - 1) / cols
	sheet := image.NewRGBA(image.Rect(0, 0, cols*(cw+4)+4, rows*(ch+4)+4))
	draw.Draw(sheet, sheet.Bounds(), image.Black, image.Point{}, draw.Src)

	c := fb.NewCanvas()
	for i, s := range secs {
		now := time.Date(2026, 11, 10, 15, 4, s, 0, time.Local)
		r.Draw(c, now)
		crop := c.Img.SubImage(box)
		dx := 4 + (i%cols)*(cw+4)
		dy := 4 + (i/cols)*(ch+4)
		for y := 0; y < ch; y++ {
			for x := 0; x < cw; x++ {
				sheet.Set(dx+x, dy+y, crop.At(box.Min.X+x/scale, box.Min.Y+y/scale))
			}
		}
	}
	// 整屏也存一张，便于核对布局
	full := image.NewRGBA(c.Img.Bounds())
	draw.Draw(full, full.Bounds(), c.Img, image.Point{}, draw.Src)

	dir := filepath.Dir(outPath)
	_ = os.MkdirAll(dir, 0o755)
	writePNG := func(p string, im image.Image) {
		b, err := fb.EncodePNG(im)
		if err != nil {
			panic(err)
		}
		if err := os.WriteFile(p, b, 0o644); err != nil {
			panic(err)
		}
	}
	writePNG(outPath, sheet)
	fullPath := filepath.Join(dir, "clock-full.png")
	writePNG(fullPath, full)

	// 跨时分验证：比例字宽下最宽(00:00)与最窄(11:11)组合，
	// 秒数起点都应固定在 x=128，且不与大时间相撞。
	hours := []string{"00:00", "08:08", "11:11", "12:34", "15:04", "20:00", "22:22", "23:59"}
	hbox := image.Rect(0, 40, 162, 84)
	hw, hh := hbox.Dx()*3, hbox.Dy()*3
	hgrid := image.NewRGBA(image.Rect(0, 0, 2*(hw+4)+4, 4*(hh+4)+4))
	draw.Draw(hgrid, hgrid.Bounds(), image.Black, image.Point{}, draw.Src)
	for i, hm := range hours {
		parts := strings.Split(hm, ":")
		h, _ := strconv.Atoi(parts[0])
		m, _ := strconv.Atoi(parts[1])
		at := time.Date(2026, 11, 10, h, m, 38, 0, time.Local)
		r.SetPage("clock")
		r.Draw(c, at)
		crop := c.Img.SubImage(hbox)
		dx := 4 + (i%2)*(hw+4)
		dy := 4 + (i/2)*(hh+4)
		for y := 0; y < hh; y++ {
			for x := 0; x < hw; x++ {
				hgrid.Set(dx+x, dy+y, crop.At(hbox.Min.X+x/3, hbox.Min.Y+y/3))
			}
		}
	}
	writePNG(filepath.Join(dir, "hourgrid.png"), hgrid)

	// 顺带渲一帧收音机页，核对时长胶囊的局部刷新没有越界
	r.SetRadio(render.RadioInfo{
		Playing: true, Name: "测试电台", Status: "playing", Format: "mp3",
		Index: 1, Total: 8, Started: time.Now().Add(-3*time.Minute - 42*time.Second),
	})
	r.SetPage("radio")
	r.Draw(c, time.Now())
	radioPath := filepath.Join(dir, "radio-full.png")
	writePNG(radioPath, c.Img)
	fmt.Println("wrote", outPath, sheet.Bounds().Size(), ",", fullPath, "and", radioPath)
}
