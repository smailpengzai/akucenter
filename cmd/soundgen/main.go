// 本机音效合成工具：把内置的 15 个音色合成到指定目录，并打印客观指标。
// 临时工具，不参与设备部署。
package main

import (
	"encoding/binary"
	"fmt"
	"math"
	"os"
	"path/filepath"

	"akucenter/internal/pet"
)

const sr = 22050.0

func main() {
	out := "petpreview/sounds-m8"
	if len(os.Args) > 1 {
		out = os.Args[1]
	}
	if err := pet.RenderSoundsTo(out); err != nil {
		panic(err)
	}
	ents, _ := filepath.Glob(filepath.Join(out, "*.wav"))
	if len(os.Args) > 2 {
		if err := writeSpectrogram(ents, os.Args[2]); err != nil {
			fmt.Println("spec:", err)
		}
	}
	fmt.Printf("%-13s %5s %5s %5s | %5s %5s %5s | %6s %6s\n",
		"id", "dur", "peak", "rms", "c300", "c1k", "c3k", "flat", "f0max")
	for _, p := range ents {
		b, err := os.ReadFile(p)
		if err != nil {
			continue
		}
		n := (len(b) - 44) / 2
		x := make([]float64, n)
		peak, sum := 0.0, 0.0
		for i := 0; i < n; i++ {
			v := float64(int16(binary.LittleEndian.Uint16(b[44+i*2:]))) / 32768
			x[i] = v
			if a := math.Abs(v); a > peak {
				peak = a
			}
			sum += v * v
		}
		rms := math.Sqrt(sum / float64(n))
		band, _, flat := spectrum(x)
		fmt.Printf("%-13s %5.2f %5.3f %5.3f | %5.2f %5.2f %5.2f | %6.3f %6.0f\n",
			filepath.Base(p), float64(n)/sr, peak, rms,
			band[0], band[1], band[2], flat, pitchTrack(x))
	}
}

// pitchTrack 返回 voiced 段的最高基频（判断有没有超过女童音区）。
func pitchTrack(x []float64) float64 {
	best := 0.0
	const win = 1024
	for off := 0; off+win+700 < len(x); off += win / 2 {
		e0 := 0.0
		for i := 0; i < win; i++ {
			e0 += x[off+i] * x[off+i]
		}
		if e0/win < 1e-4 {
			continue
		}
		bl, bv := 0, 0.0
		loLag, hiLag := int(sr)/900, int(sr)/300
		for lag := loLag; lag <= hiLag; lag++ {
			s, e1 := 0.0, 0.0
			for i := 0; i < win; i++ {
				s += x[off+i] * x[off+i+lag]
				e1 += x[off+i+lag] * x[off+i+lag]
			}
			if e1 <= 0 {
				continue
			}
			s /= math.Sqrt(e0 * e1)
			if s > bv {
				bv, bl = s, lag
			}
		}
		if bv > 0.45 && bl > 0 {
			if f := sr / float64(bl); f > best {
				best = f
			}
		}
	}
	return best
}

// spectrum 用 Hann 窗 + Welch 平均算功率谱，返回
// 300Hz 以下 / 300~1k / 1k 以上的能量占比、谱质心、谱平坦度。
func spectrum(x []float64) (band [3]float64, cent, flat float64) {
	const n = 1024
	const hop = 512
	hann := make([]float64, n)
	for i := range hann {
		hann[i] = 0.5 - 0.5*math.Cos(2*math.Pi*float64(i)/float64(n))
	}
	acc := make([]float64, n/2)
	frames := 0
	re := make([]float64, n)
	im := make([]float64, n)
	for off := 0; off+n <= len(x); off += hop {
		for i := 0; i < n; i++ {
			re[i] = x[off+i] * hann[i]
			im[i] = 0
		}
		fft(re, im)
		for k := 0; k < n/2; k++ {
			acc[k] += re[k]*re[k] + im[k]*im[k]
		}
		frames++
	}
	if frames == 0 {
		return
	}
	total, wsum, lsum := 0.0, 0.0, 0.0
	var bs [3]float64
	for k := 1; k < n/2; k++ {
		f := sr * float64(k) / n
		m := acc[k] / float64(frames)
		total += m
		wsum += f * m
		lsum += math.Log(m + 1e-20)
		switch {
		case f < 300:
			bs[0] += m
		case f < 1000:
			bs[1] += m
		default:
			bs[2] += m
		}
	}
	if total <= 0 {
		return
	}
	band[0], band[1], band[2] = bs[0]/total, bs[1]/total, bs[2]/total
	cent = wsum / total
	flat = math.Exp(lsum/float64(n/2-1)) / (total / float64(n/2-1))
	return
}

// fft 是就地 radix-2 FFT（长度必须是 2 的幂）。
func fft(re, im []float64) {
	n := len(re)
	for i, j := 1, 0; i < n; i++ {
		bit := n >> 1
		for ; j&bit != 0; bit >>= 1 {
			j ^= bit
		}
		j ^= bit
		if i < j {
			re[i], re[j] = re[j], re[i]
			im[i], im[j] = im[j], im[i]
		}
	}
	for l := 2; l <= n; l <<= 1 {
		ang := -2 * math.Pi / float64(l)
		wr, wi := math.Cos(ang), math.Sin(ang)
		for i := 0; i < n; i += l {
			cr, ci := 1.0, 0.0
			for k := 0; k < l/2; k++ {
				ur, ui := re[i+k], im[i+k]
				vr := re[i+k+l/2]*cr - im[i+k+l/2]*ci
				vi := re[i+k+l/2]*ci + im[i+k+l/2]*cr
				re[i+k], im[i+k] = ur+vr, ui+vi
				re[i+k+l/2], im[i+k+l/2] = ur-vr, ui-vi
				cr, ci = cr*wr-ci*wi, cr*wi+ci*wr
			}
		}
	}
}
