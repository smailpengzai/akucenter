package main

// 只解「无压缩」BMP：原厂六套开机动画里有 8bit 调色板（162x132）和
// 24bit 真彩（404 是 162x91、charging1 是 132x132），全是 BI_RGB。
// 这样开机动画不必依赖 /opt/aku/web/play_bmp_sequence 那个厂商二进制，
// 刷机后即使原厂程序不存在，只要帧目录还在也能播放。

import (
	"encoding/binary"
	"fmt"
	"image"
	"image/color"
)

func decodeBMP(b []byte) (*image.RGBA, error) {
	if len(b) < 54 || b[0] != 'B' || b[1] != 'M' {
		return nil, fmt.Errorf("不是 BMP")
	}
	off := int(binary.LittleEndian.Uint32(b[10:14]))
	dib := int(binary.LittleEndian.Uint32(b[14:18]))
	if dib < 40 || len(b) < 14+dib {
		return nil, fmt.Errorf("DIB 头不合法")
	}
	w := int(int32(binary.LittleEndian.Uint32(b[18:22])))
	hRaw := int(int32(binary.LittleEndian.Uint32(b[22:26])))
	bpp := int(binary.LittleEndian.Uint16(b[28:30]))
	comp := binary.LittleEndian.Uint32(b[30:34])
	if comp != 0 {
		return nil, fmt.Errorf("压缩 BMP 不支持 (compression=%d)", comp)
	}
	topDown := hRaw < 0
	h := hRaw
	if topDown {
		h = -h
	}
	if w <= 0 || h <= 0 || w > 1024 || h > 1024 {
		return nil, fmt.Errorf("尺寸越界 %dx%d", w, h)
	}
	if bpp != 8 && bpp != 24 && bpp != 32 {
		return nil, fmt.Errorf("不支持 %d bpp", bpp)
	}

	var pal []color.RGBA
	if bpp == 8 {
		n := int(binary.LittleEndian.Uint32(b[46:50])) // biClrUsed，0 表示 256
		if n == 0 || n > 256 {
			n = 256
		}
		start := 14 + dib
		if start+n*4 > len(b) {
			return nil, fmt.Errorf("调色板截断")
		}
		pal = make([]color.RGBA, n)
		for i := 0; i < n; i++ {
			p := start + i*4
			pal[i] = color.RGBA{B: b[p], G: b[p+1], R: b[p+2], A: 255}
		}
	}

	rowBytes := ((w*bpp/8 + 3) / 4) * 4
	if off+rowBytes*h > len(b) {
		return nil, fmt.Errorf("像素数据截断")
	}
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for sy := 0; sy < h; sy++ {
		dy := sy
		if !topDown {
			dy = h - 1 - sy // BMP 数据首行是图像底部
		}
		row := off + sy*rowBytes
		for x := 0; x < w; x++ {
			var r, g, bl, a uint8 = 0, 0, 0, 255
			switch bpp {
			case 8:
				idx := int(b[row+x])
				if idx < len(pal) {
					r, g, bl = pal[idx].R, pal[idx].G, pal[idx].B
				}
			case 24:
				p := row + x*3
				bl, g, r = b[p], b[p+1], b[p+2]
			case 32:
				p := row + x*4
				bl, g, r, a = b[p], b[p+1], b[p+2], b[p+3]
			}
			i := dy*img.Stride + x*4
			img.Pix[i], img.Pix[i+1], img.Pix[i+2], img.Pix[i+3] = r, g, bl, a
		}
	}
	return img, nil
}
