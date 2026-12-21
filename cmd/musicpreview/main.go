// 本机预览：把音乐页在几个滚动相位上各渲染一帧，用来肉眼检查
// 「简介 / 歌词超宽时的跑马灯」是否真的显示全、有没有溢出或糊行。
// 临时工具，不参与设备部署。
//
//	go run ./cmd/musicpreview deploy/bundle/fonts/HarmonyOS_Sans_SC_Regular.ttf out/mus
package main

import (
	"fmt"
	"os"
	"path/filepath"
	"time"

	"akucenter/internal/fb"
	"akucenter/internal/render"
	"akucenter/internal/weather"
)

func main() {
	font := "deploy/bundle/fonts/HarmonyOS_Sans_SC_Regular.ttf"
	out := "out/muspreview"
	if len(os.Args) > 1 {
		font = os.Args[1]
	}
	if len(os.Args) > 2 {
		out = os.Args[2]
	}
	_ = os.MkdirAll(out, 0o755)

	cn, err := render.NewText(font)
	if err != nil {
		panic(err)
	}
	cn.SetFallbackPath(font)

	en := render.MusicInfo{
		Playing: true, Status: "playing", Quality: "320K",
		Source:   "网易云",
		Name:     "Take Me To Your Heart",
		Singer:   "Michael Learns To Rock",
		Album:    "Take Me to Your Heart",
		Duration: 235,
		Lines: []render.MusicLyricLine{
			{Time: 0, Text: "Hiding from the rain and snow"},
			{Time: 5, Text: "Trying to forget but I won't let go"},
			{Time: 10, Text: "Looking at a crowded street"},
			{Time: 15, Text: "Listening to my own heart beat"},
		},
		LineIdx: 1,
	}
	cnSong := render.MusicInfo{
		Playing: true, Status: "playing", Quality: "flac",
		Source: "示例音源", Name: "示例曲目", Singer: "示例歌手", Album: "示例专辑",
		Duration: 269,
		Lines: []render.MusicLyricLine{
			{Time: 0, Text: "第一行歌词"},
			{Time: 5, Text: "第二行歌词"},
		},
		LineIdx: 0,
	}

	cases := []struct {
		name    string
		info    render.MusicInfo
		elapsed []float64
	}{
		// 英文长句：本句从 5s 开始，看 0 / 0.8 / 1.6 / 2.4 / 3.2 秒后的滚动位置。
		{"en", en, []float64{5.0, 5.8, 6.6, 7.4, 8.2}},
		// 中文短句：确认没被跑马灯改坏，仍然居中静态。
		{"cn", cnSong, []float64{0.5, 1.5}},
		// 暂停：长句不应该继续滚，且要从第一个字开始显示。
		{"pause", func() render.MusicInfo {
			v := en
			v.Paused = true
			return v
		}(), []float64{8.2, 9.2}},
	}

	for _, cs := range cases {
		r := render.NewRenderer(cn, nil, weather.NewClient("", ""))
		r.SetTheme("vivid")
		r.SetBrightness(60)
		r.SetPage("music")
		c := fb.NewCanvas()
		base := time.Date(2026, 11, 25, 1, 20, 0, 0, time.Local)
		for _, el := range cs.elapsed {
			info := cs.info
			info.Elapsed = el
			r.SetMusic(info)
			r.Draw(c, base.Add(time.Duration(el*float64(time.Second))))
			p := filepath.Join(out, fmt.Sprintf("%s-e%.1f.png", cs.name, el))
			if err := os.WriteFile(p, mustPNG(c), 0o644); err != nil {
				panic(err)
			}
			fmt.Println("写出", p)
		}
	}
}

func mustPNG(c *fb.Canvas) []byte {
	b, err := c.PNG()
	if err != nil {
		panic(err)
	}
	return b
}
