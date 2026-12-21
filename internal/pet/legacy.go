package pet

// 兜底模式：直接播放原厂 /opt/aku/web/emotions 里的 BMP 帧序列。
// 老表情是 132x132 / 24bit / BGR / bottom-up，随机挑一组循环播放。
// 自绘机器人不可用时（或用户想看原始表情）可从 Web 一键切过来。

import (
	"encoding/binary"
	"fmt"
	"image"
	"image/color"
	"log"
	"math/rand"
	"os"
	"path/filepath"
	"strings"
	"time"
)

const maxLegacyFrames = 48

func (p *Pet) loadLegacy() {
	p.mu.Lock()
	p.loadLegacyLocked()
	p.mu.Unlock()
}

func (p *Pet) loadLegacyLocked() {
	p.lgFrames, p.lgIdx, p.lgLabel = nil, 0, ""
	ents, err := os.ReadDir(p.emotionsDir)
	if err != nil {
		p.lgLabel = "经典表情目录不可用"
		log.Printf("经典表情: %v", err)
		return
	}
	var dirs []string
	for _, e := range ents {
		if e.IsDir() && strings.HasPrefix(e.Name(), "emotion") {
			dirs = append(dirs, e.Name())
		}
	}
	if len(dirs) == 0 {
		p.lgLabel = "没有找到 emotion* 目录"
		return
	}
	dir := dirs[rand.Intn(len(dirs))]
	names := sortedFrameNames(filepath.Join(p.emotionsDir, dir))
	if len(names) > maxLegacyFrames {
		names = names[:maxLegacyFrames]
	}
	frames := make([]*image.RGBA, 0, len(names))
	for _, n := range names {
		b, err := os.ReadFile(filepath.Join(p.emotionsDir, dir, n))
		if err != nil {
			continue
		}
		img, err := decodeBMP24(b)
		if err != nil {
			log.Printf("经典表情解码失败 %s/%s: %v", dir, n, err)
			continue
		}
		frames = append(frames, img)
	}
	if len(frames) == 0 {
		p.lgLabel = "经典表情无可用帧"
		return
	}
	p.lgFrames, p.lgAt, p.lgLabel = frames, time.Now(), dir+" · "+fmt.Sprint(len(frames))+"帧"
	log.Printf("经典表情: 随机选中 %s（%d 帧）", p.lgLabel, len(frames))
}

func decodeBMP24(b []byte) (*image.RGBA, error) {
	if len(b) < 54 || b[0] != 'B' || b[1] != 'M' {
		return nil, fmt.Errorf("不是 BMP")
	}
	off := int(binary.LittleEndian.Uint32(b[10:14]))
	if binary.LittleEndian.Uint32(b[14:18]) < 40 {
		return nil, fmt.Errorf("不支持的 BMP 头")
	}
	w := int(int32(binary.LittleEndian.Uint32(b[18:22])))
	hRaw := int32(binary.LittleEndian.Uint32(b[22:26]))
	bpp := binary.LittleEndian.Uint16(b[28:30])
	compression := binary.LittleEndian.Uint32(b[30:34])
	if w <= 0 || w > 512 || hRaw == 0 || hRaw > 512 || hRaw < -512 || bpp != 24 || compression != 0 {
		return nil, fmt.Errorf("只支持 24bit 无压缩 BMP")
	}
	h, topDown := int(hRaw), false
	if h < 0 {
		h, topDown = -h, true
	}
	rowBytes := ((w*3 + 3) / 4) * 4
	if off+rowBytes*h > len(b) {
		return nil, fmt.Errorf("BMP 数据不完整")
	}
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for row := 0; row < h; row++ {
		dy := h - 1 - row
		if topDown {
			dy = row
		}
		src := off + row*rowBytes
		for x := 0; x < w; x++ {
			i := src + x*3
			img.SetRGBA(x, dy, color.RGBA{B: b[i], G: b[i+1], R: b[i+2], A: 255})
		}
	}
	return img, nil
}
