// 本机拼图：把某个造型下的所有表情各渲一帧，拼成一张总览图。
// 用法：petsheet <font> <out.png> <style> [cols] [scale]
// 临时工具，不参与设备部署。
package main

import (
	"fmt"
	"image"
	"image/draw"
	"os"
	"path/filepath"
	"strconv"
	"time"

	"akucenter/internal/fb"
	"akucenter/internal/pet"
	"akucenter/internal/render"
	"akucenter/internal/weather"
)

func main() {
	if len(os.Args) < 4 {
		fmt.Println("usage: petsheet <font> <out.png> <style> [cols] [scale]")
		os.Exit(2)
	}
	font, outPath, style := os.Args[1], os.Args[2], os.Args[3]
	cols, scale := 6, 2
	if len(os.Args) > 4 {
		cols, _ = strconv.Atoi(os.Args[4])
	}
	if len(os.Args) > 5 {
		scale, _ = strconv.Atoi(os.Args[5])
	}
	only := ""
	if len(os.Args) > 6 {
		only = os.Args[6]
	}
	list := pet.Library
	if only != "" {
		list = nil
		for _, e := range pet.Library {
			if e.ID == only {
				list = append(list, e)
			}
		}
		cols = 1
	}
	dir := filepath.Dir(outPath)
	_ = os.MkdirAll(dir, 0o755)
	conf := filepath.Join(os.TempDir(), "petsheet-"+style+".json")
	_ = os.WriteFile(conf, []byte(`{"name":"小酷","level":10,"exp":10,"bond":82,"satiety":76,"mood":92,"sound_on":false,"mode":"buddy","style":"`+style+`"}`), 0o644)

	cn, err := render.NewText(font)
	if err != nil {
		panic(err)
	}
	cn.SetFallbackPath(font)
	r := render.NewRenderer(cn, nil, weather.NewClient("", ""))
	r.SetTheme("vivid")
	r.SetBrightness(60)
	p := pet.New(conf, filepath.Join(dir, "emotions"), filepath.Join(dir, "sounds"))
	r.Pet = p
	r.SetPage("pet")

	pad := 3
	c := fb.NewCanvas()
	now := time.Date(2026, 11, 7, 15, 0, 0, 0, time.Local)
	rows := (len(list) + cols - 1) / cols
	cw, ch := fb.Width*scale+pad, fb.Height*scale+pad
	sheet := image.NewRGBA(image.Rect(0, 0, cols*cw+pad, rows*ch+pad))
	draw.Draw(sheet, sheet.Bounds(), image.Black, image.Point{}, draw.Src)

	for i, e := range list {
		if _, err := p.Interact("emote:" + e.ID); err != nil {
			fmt.Println("skip", e.ID, err)
			continue
		}
		now = now.Add(700 * time.Millisecond)
		r.Draw(c, now)
		tile := upscale(c.Img, scale)
		col, row := i%cols, i/cols
		dp := image.Pt(pad+col*cw, pad+row*ch)
		draw.Draw(sheet, image.Rectangle{Min: dp, Max: dp.Add(tile.Bounds().Size())},
			tile, image.Point{}, draw.Src)
	}
	b, err := fb.EncodePNG(sheet)
	if err != nil {
		panic(err)
	}
	if err := os.WriteFile(outPath, b, 0o644); err != nil {
		panic(err)
	}
	fmt.Printf("wrote %s (%dx%d, style=%s, %d emotes)\n", outPath, sheet.Bounds().Dx(), sheet.Bounds().Dy(), style, len(list))
}

func upscale(src *image.RGBA, n int) *image.RGBA {
	w, h := src.Bounds().Dx()*n, src.Bounds().Dy()*n
	dst := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		sy := y / n
		for x := 0; x < w; x++ {
			sx := x / n
			si := src.PixOffset(sx, sy)
			di := dst.PixOffset(x, y)
			copy(dst.Pix[di:di+4], src.Pix[si:si+4])
		}
	}
	return dst
}
