package main

import (
	"encoding/binary"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"math"
	"os"
)

// writeSpectrogram 把一批 WAV 画成一张纵向排列的频谱图（时间 × 0~4kHz），
// 白线是能量最大谐波（基频）的轨迹，用来肉眼确认「像不像人声」。
func writeSpectrogram(files []string, path string) error {
	const (
		w        = 720
		rowH     = 72
		frames   = 180
		nfft     = 512
		maxF     = 4400.0
		labelPad = 0
	)
	h := rowH*len(files) + labelPad
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for i := range img.Pix {
		if i%4 != 3 {
			img.Pix[i] = 12
		} else {
			img.Pix[i] = 255
		}
	}
	re := make([]float64, nfft)
	im := make([]float64, nfft)
	for row, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			continue
		}
		n := (len(b) - 44) / 2
		x := make([]float64, n)
		for i := 0; i < n; i++ {
			x[i] = float64(int16(binary.LittleEndian.Uint16(b[44+i*2:]))) / 32768
		}
		// 每帧做一次 FFT，帧步长按总长自适应，横轴始终铺满
		step := float64(n-nfft) / float64(frames-1)
		for c := 0; c < frames; c++ {
			off := int(float64(c) * step)
			if off < 0 {
				off = 0
			}
			if off+nfft > n {
				off = n - nfft
			}
			for i := 0; i < nfft; i++ {
				win := 0.5 - 0.5*math.Cos(2*math.Pi*float64(i)/float64(nfft))
				re[i] = x[off+i] * win
				im[i] = 0
			}
			fft(re, im)
			for y := 0; y < rowH; y++ {
				frac := float64(rowH-1-y) / float64(rowH-1)
				k := int(frac * maxF / (sr / 2) * float64(nfft/2-1))
				if k < 1 {
					k = 1
				}
				m := math.Hypot(re[k], im[k]) / float64(nfft) * 6
				db := 20 * math.Log10(m+1e-7)
				v := (db + 68) / 40
				if v < 0 {
					v = 0
				}
				if v > 1 {
					v = 1
				}
				g := uint8(math.Pow(v, 0.7) * 255)
				col := color.RGBA{g, uint8(float64(g) * 0.78), uint8(float64(g) * 0.55), 255}
				x0 := c * w / frames
				x1 := (c + 1) * w / frames
				for x := x0; x < x1; x++ {
					img.Set(x, row*rowH+y, col)
				}
			}
		}
		fmt.Printf("spec row %d %s\n", row, f)
	}
	out, err := os.Create(path)
	if err != nil {
		return err
	}
	defer out.Close()
	return png.Encode(out, img)
}
