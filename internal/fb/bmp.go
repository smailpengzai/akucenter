package fb

import (
	"encoding/binary"
	"image"
)

// EncodeBMP 生成 24 位 BMP（BITMAPINFOHEADER，行 4 字节对齐）。
//
// 屏幕镜像原本用 PNG：在 Cortex-A8 单核上，每帧的 flate 压缩要 60ms 左右，
// pprof 显示占整个进程 CPU 的 80%。162x132 的图只有 64KB，局域网内直接传
// 未压缩像素更划算；浏览器原生支持 BMP，无需任何 JS 解码。
func EncodeBMP(img *image.RGBA) []byte {
	w, h := img.Bounds().Dx(), img.Bounds().Dy()
	rowSize := (w*3 + 3) &^ 3
	out := make([]byte, 54+rowSize*h)
	out[0], out[1] = 'B', 'M'
	binary.LittleEndian.PutUint32(out[2:], uint32(len(out)))
	binary.LittleEndian.PutUint32(out[10:], 54)
	binary.LittleEndian.PutUint32(out[14:], 40) // BITMAPINFOHEADER
	binary.LittleEndian.PutUint32(out[18:], uint32(w))
	binary.LittleEndian.PutUint32(out[22:], uint32(h)) // 正数 = 自下而上
	binary.LittleEndian.PutUint16(out[26:], 1)
	binary.LittleEndian.PutUint16(out[28:], 24)
	p, s := img.Pix, img.Stride
	for y := 0; y < h; y++ {
		src := (h - 1 - y) * s // BMP 首行是图像底部
		dst := 54 + y*rowSize
		for x := 0; x < w; x++ {
			i := src + x*4
			j := dst + x*3
			out[j] = p[i+2]   // B
			out[j+1] = p[i+1] // G
			out[j+2] = p[i]   // R
		}
	}
	return out
}
