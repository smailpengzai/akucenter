// Package fb 实现 162x132 / RGB565 帧缓冲的离屏画布与设备输出。
// 画布统一使用「左上角为原点、y 向下」的坐标，与显存物理行序一致；
// 只有屏幕物理倒置安装时才通过 Device.FlipY 做 Y 翻转。
package fb

import (
	"bytes"
	"image"
	"image/color"
	"image/png"
)

const (
	Width  = 162
	Height = 132
	Stride = Width * 2 // RGB565
)

// Canvas 是一张 RGBA 离屏画布。渲染循环复用同一张画布，避免每秒分配 85KB。
type Canvas struct {
	Img *image.RGBA
}

func NewCanvas() *Canvas {
	return &Canvas{Img: image.NewRGBA(image.Rect(0, 0, Width, Height))}
}

// Fill 用纯色填满画布，直接写 Pix，不走 SetRGBA 接口调用。
func (c *Canvas) Fill(col color.RGBA) {
	p, s := c.Img.Pix, c.Img.Stride
	for y := 0; y < Height; y++ {
		row := y * s
		for x := 0; x < Width; x++ {
			i := row + x*4
			p[i], p[i+1], p[i+2], p[i+3] = col.R, col.G, col.B, 255
		}
	}
}

func (c *Canvas) Blend(x, y int, col color.RGBA, a uint8) {
	if a == 0 || x < 0 || y < 0 || x >= Width || y >= Height {
		return
	}
	p := c.Img.Pix
	i := y*c.Img.Stride + x*4
	if a == 255 {
		p[i], p[i+1], p[i+2], p[i+3] = col.R, col.G, col.B, 255
		return
	}
	ia, inv := int(a), 255-int(a)
	p[i] = uint8((int(col.R)*ia + int(p[i])*inv) / 255)
	p[i+1] = uint8((int(col.G)*ia + int(p[i+1])*inv) / 255)
	p[i+2] = uint8((int(col.B)*ia + int(p[i+2])*inv) / 255)
	p[i+3] = 255
}

func (c *Canvas) Rect(x0, y0, x1, y1 int, col color.RGBA) {
	if x1 < x0 {
		x0, x1 = x1, x0
	}
	if y1 < y0 {
		y0, y1 = y1, y0
	}
	if x0 < 0 {
		x0 = 0
	}
	if y0 < 0 {
		y0 = 0
	}
	if x1 >= Width {
		x1 = Width - 1
	}
	if y1 >= Height {
		y1 = Height - 1
	}
	p, s := c.Img.Pix, c.Img.Stride
	if col.A == 255 {
		line := make([]byte, (x1-x0+1)*4)
		for i := 0; i < len(line); i += 4 {
			line[i], line[i+1], line[i+2], line[i+3] = col.R, col.G, col.B, 255
		}
		for y := y0; y <= y1; y++ {
			copy(p[y*s+x0*4:y*s+x0*4+len(line)], line)
		}
		return
	}
	for y := y0; y <= y1; y++ {
		for x := x0; x <= x1; x++ {
			c.Blend(x, y, col, col.A)
		}
	}
}

func (c *Canvas) HLine(y, x0, x1 int, col color.RGBA) {
	c.Rect(x0, y, x1, y, col)
}

// Blit 把任意 image.Image 贴到 (x,y)，按源 alpha 混合。
func (c *Canvas) Blit(src image.Image, x, y int) {
	if src == nil {
		return
	}
	b := src.Bounds()
	for sy := b.Min.Y; sy < b.Max.Y; sy++ {
		for sx := b.Min.X; sx < b.Max.X; sx++ {
			r, g, bl, a := src.At(sx, sy).RGBA()
			if a == 0 {
				continue
			}
			c.Blend(x+sx-b.Min.X, y+sy-b.Min.Y,
				color.RGBA{R: uint8(r >> 8), G: uint8(g >> 8), B: uint8(bl >> 8), A: 255},
				uint8(a>>8))
		}
	}
}

// CopyFrom 把静态底图整块复制到当前画布；每秒帧用这个代替整屏重绘。
func (c *Canvas) CopyFrom(src *image.RGBA) {
	copy(c.Img.Pix, src.Pix)
}

// pngEncoder 关掉 flate 压缩：162x132 的图不需要压缩，压缩反而占了 80% CPU。
var pngEncoder = png.Encoder{CompressionLevel: png.NoCompression}

func (c *Canvas) PNG() ([]byte, error) {
	var buf bytes.Buffer
	if err := pngEncoder.Encode(&buf, c.Img); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func EncodePNG(img image.Image) ([]byte, error) {
	var buf bytes.Buffer
	if err := pngEncoder.Encode(&buf, img); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// RGB565Bytes 直接把三个通道打包成小端 uint16，避免构造 color.RGBA。
func RGB565Bytes(r, g, b uint8) uint16 {
	return (uint16(r)&0xF8)<<8 | (uint16(g)&0xFC)<<3 | uint16(b)>>3
}

// RGB565 把 8bit RGB 打包成小端 uint16。
func RGB565(col color.RGBA) uint16 { return RGB565Bytes(col.R, col.G, col.B) }

func FromRGB565(v uint16) color.RGBA {
	r := uint8((v>>11)&0x1F) << 3
	g := uint8((v>>5)&0x3F) << 2
	b := uint8(v&0x1F) << 3
	return color.RGBA{R: r, G: g, B: b, A: 255}
}
