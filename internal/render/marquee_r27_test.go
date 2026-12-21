package render

import "testing"

// r27：跑马灯几何。歌词/简介超宽时靠它算偏移，几个关键性质必须成立：
//   - 相位 0 时从第一个字开始（off=0），不能一上来就停在半中间；
//   - 相位推进，off 单调增大，到 span 处回绕；
//   - 速度夹在上下限内（太慢长句读不完，太快看不清）。
func TestMarqueeGeomR27(t *testing.T) {
	textW, avail := 480, 146 // 典型「歌手 · 专辑」英文长名
	off0, span := marqueeGeom(0, textW, avail, 8)
	if off0 != 0 {
		t.Fatalf("相位 0 应从开头开始，off=%d", off0)
	}
	if span < textW+marqueeGapPx {
		t.Fatalf("循环跨度应包含文字宽度与间隙，span=%d textW=%d", span, textW)
	}
	if span < avail+marqueeGapPx {
		t.Fatalf("循环跨度不能小于窗口宽度，否则会看到空白，span=%d", span)
	}
	prev := -1
	for ms := 0; ms <= 9000; ms += 250 {
		off, _ := marqueeGeom(float64(ms)/1000.0, textW, avail, 8)
		if off < 0 || off > span {
			t.Fatalf("off 越界: %d (span %d)", off, span)
		}
		if off != 0 && prev > off && prev-off < span/2 {
			t.Fatalf("off 应单调递增，%.2fs 处 %d → %d", float64(ms)/1000.0, prev, off)
		}
		prev = off
	}

	// 速度下限：极长的一行也不会慢到读不完（64px/s 上限对应 480px 约 7.5s）
	if off, _ := marqueeGeom(1, textW, avail, 8); off < 26 {
		t.Fatalf("1 秒后应至少滚过 26px（速度下限），实际 %d", off)
	}
	// 速度上限：短一点的超宽行不会快得离谱
	if off, _ := marqueeGeom(1, 200, avail, 5.5); off > marqueeMaxSpeedPx {
		t.Fatalf("1 秒滚过 %dpx 超过速度上限 %.0f", off, marqueeMaxSpeedPx)
	}
	// 负相位（下一句还没开始）按 0 处理，停在开头
	if off, _ := marqueeGeom(-3, textW, avail, 8); off != 0 {
		t.Fatalf("负相位应停在开头，off=%d", off)
	}
}
