// 本机预览：把机器人伙伴的每一种表情各渲染一帧，用来肉眼检查造型。
// 临时工具，不参与设备部署。
package main

import (
	"fmt"
	"os"
	"path/filepath"
	"time"

	"akucenter/internal/fb"
	"akucenter/internal/pet"
	"akucenter/internal/render"
	"akucenter/internal/weather"
)

func main() {
	font := os.Args[1]
	out := os.Args[2]
	_ = os.MkdirAll(out, 0o755)
	conf := filepath.Join(out, "pet.json")
	_ = os.WriteFile(conf, []byte(`{"name":"小酷","level":10,"exp":10,"bond":82,"satiety":76,"mood":92,"sound_on":false,"mode":"buddy"}`), 0o644)

	cn, err := render.NewText(font)
	if err != nil {
		panic(err)
	}
	cn.SetFallbackPath(font)
	r := render.NewRenderer(cn, nil, weather.NewClient("", ""))
	r.SetTheme("vivid")
	r.SetBrightness(60)
	p := pet.New(conf, filepath.Join(out, "emotions"), filepath.Join(out, "sounds"))
	r.Pet = p
	r.SetPage("pet")
	c := fb.NewCanvas()
	now := time.Date(2026, 11, 7, 15, 0, 0, 0, time.Local)
	for i, e := range pet.Library {
		_, err := p.Interact("emote:" + e.ID)
		if err != nil {
			fmt.Println("skip", e.ID, err)
			continue
		}
		now = now.Add(200 * time.Millisecond)
		r.Draw(c, now)
		b, _ := fb.EncodePNG(c.Img)
		name := filepath.Join(out, fmt.Sprintf("%02d_%s.png", i, e.ID))
		_ = os.WriteFile(name, b, 0o644)
		fmt.Println("wrote", name)
	}
}
