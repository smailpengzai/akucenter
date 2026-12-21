package fb

import (
	"bytes"
	"image/color"
	"image/png"
	"testing"
)

// 验证手工拼出的 PNG 能被标准库正常解码，且像素与 RGB565 原值一致。
// 轻压缩版必须能被标准库解码，像素与 stored 版完全一致，且体积明显更小。
func TestEncodePNGLight(t *testing.T) {
	// 造一张「大面积纯色 + 少量文字块」的时钟式画面，更接近真实负载
	frame := make([]byte, Stride*Height)
	for y := 0; y < Height; y++ {
		for x := 0; x < Width; x++ {
			v := RGB565Bytes(0, 0, 0)
			if y < 48 || y >= 119 {
				v = RGB565Bytes(24, 56, 88)
			}
			if (x+y)%37 < 4 && y > 50 && y < 100 {
				v = RGB565Bytes(255, 255, 255)
			}
			frame[y*Stride+x*2] = byte(v)
			frame[y*Stride+x*2+1] = byte(v >> 8)
		}
	}
	fast := EncodePNGFast(frame)
	light := EncodePNGLight(frame)
	if len(light) >= len(fast)/2 {
		t.Fatalf("轻压缩没有明显缩小: light=%d fast=%d", len(light), len(fast))
	}
	img, err := png.Decode(bytes.NewReader(light))
	if err != nil {
		t.Fatalf("轻压缩 PNG 解码失败: %v", err)
	}
	ref, err := png.Decode(bytes.NewReader(fast))
	if err != nil {
		t.Fatalf("stored PNG 解码失败: %v", err)
	}
	for _, p := range []struct{ x, y int }{{0, 0}, {1, 1}, {80, 60}, {161, 131}} {
		a := color.RGBAModel.Convert(img.At(p.x, p.y)).(color.RGBA)
		b := color.RGBAModel.Convert(ref.At(p.x, p.y)).(color.RGBA)
		if a != b {
			t.Errorf("(%d,%d) light=%v stored=%v", p.x, p.y, a, b)
		}
	}
}

func TestEncodePNGFast(t *testing.T) {
	frame := make([]byte, Stride*Height)
	for y := 0; y < Height; y++ {
		for x := 0; x < Width; x++ {
			r, g, b := uint8(x*3%256), uint8(y*7%256), uint8((x+y)*5%256)
			v := RGB565Bytes(r, g, b)
			frame[y*Stride+x*2] = byte(v)
			frame[y*Stride+x*2+1] = byte(v >> 8)
		}
	}
	out := EncodePNGFast(frame)
	img, err := png.Decode(bytes.NewReader(out))
	if err != nil {
		t.Fatalf("解码失败: %v", err)
	}
	if img.Bounds().Dx() != Width || img.Bounds().Dy() != Height {
		t.Fatalf("尺寸错误: %v", img.Bounds())
	}
	for _, p := range []struct{ x, y int }{{0, 0}, {1, 1}, {80, 60}, {161, 131}} {
		got := color.RGBAModel.Convert(img.At(p.x, p.y)).(color.RGBA)
		want := FromRGB565(RGB565Bytes(
			uint8(p.x*3%256), uint8(p.y*7%256), uint8((p.x+p.y)*5%256)))
		if got.R != want.R || got.G != want.G || got.B != want.B || got.A != 255 {
			t.Errorf("(%d,%d) got %v want %v", p.x, p.y, got, want)
		}
	}
}
