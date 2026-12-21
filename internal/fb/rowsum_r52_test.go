//go:build linux

package fb

import (
	"encoding/binary"
	"testing"
)

// rowSumOld 是 r51 及以前的实现：单条依赖链 + 每 4 字节采样一个点。
// 只保留在测试里做基准对照，生产代码已经换成多路累加版本。
func rowSumOld(b []byte) uint32 {
	var s uint32
	for i := 0; i+3 < len(b); i += 4 {
		s = s*31 + uint32(binary.LittleEndian.Uint16(b[i:]))
	}
	return s
}

func fillRow(seed int) []byte {
	row := make([]byte, Stride)
	for i := range row {
		row[i] = byte((i*37 + seed*11) & 0xFF)
	}
	return row
}

func TestRowSumDeterministic(t *testing.T) {
	row := fillRow(1)
	if a, b := rowSum(row), rowSum(row); a != b {
		t.Fatalf("同一行两次校验和不一致: %#x != %#x", a, b)
	}
	if rowSum(nil) != 0 {
		t.Fatal("空行应返回 0")
	}
}

func TestRowSumDetectsChange(t *testing.T) {
	row := fillRow(2)
	base := rowSum(row)
	// 采样点落在 16 字节对齐处：改一个采样点的低字节必须被发现。
	row[16] ^= 0xFF
	if rowSum(row) == base {
		t.Fatal("改了采样点，校验和没变")
	}
}

func TestRowSumDiffersBetweenRows(t *testing.T) {
	if rowSum(fillRow(1)) == rowSum(fillRow(2)) {
		t.Fatal("两行内容不同，校验和相同")
	}
}

func BenchmarkRowSumOld(b *testing.B) {
	row := fillRow(1)
	b.SetBytes(Stride)
	b.ResetTimer()
	var sink uint32
	for i := 0; i < b.N; i++ {
		sink = rowSumOld(row)
	}
	_ = sink
}

func BenchmarkRowSumNew(b *testing.B) {
	row := fillRow(1)
	b.SetBytes(Stride)
	b.ResetTimer()
	var sink uint32
	for i := 0; i < b.N; i++ {
		sink = rowSum(row)
	}
	_ = sink
}

// memDevice 造一个不碰真实 /dev/fb0 的 Device：mem 和 frame 都是普通切片，
// 用来验证抢屏抽样能在有限次调用内覆盖全屏。
func memDevice() *Device {
	d := &Device{
		stride: Stride,
		frame:  make([]byte, Stride*Height),
		mem:    make([]byte, Stride*Height),
	}
	for y := 0; y < Height; y++ {
		copy(d.frame[y*Stride:(y+1)*Stride], fillRow(y))
	}
	copy(d.mem, d.frame)
	for y := 0; y < Height; y++ {
		d.sums[y] = rowSum(d.frame[y*Stride : (y+1)*Stride])
		d.valid[y] = true
	}
	return d
}

func TestForeignWroteCleanScreen(t *testing.T) {
	d := memDevice()
	// 画面没被动过：连查 8 次都必须是 false（轮转不能误报）。
	for i := 0; i < 8; i++ {
		if d.ForeignWrote() {
			t.Fatalf("第 %d 次误报抢屏", i+1)
		}
	}
}

func TestForeignWroteDetectsWithinFourProbes(t *testing.T) {
	// 每一行单独被改，都必须在 4 次抽样内被发现（抽样步长是 4 行 + 起点轮转）。
	for hit := 0; hit < Height; hit++ {
		d := memDevice()
		d.mem[d.rowFor(hit)] ^= 0xFF // 破坏这一行的第一个字节
		found := false
		for i := 0; i < 4; i++ {
			if d.ForeignWrote() {
				found = true
				break
			}
		}
		if !found {
			t.Fatalf("第 %d 行被改写，4 次抽样内没发现", hit)
		}
	}
}

// BenchmarkForeignWroteFullScreen 对应旧行为：每帧扫全部 132 行。
func BenchmarkForeignWroteFullScreen(b *testing.B) {
	d := memDevice()
	b.ResetTimer()
	var sink bool
	for i := 0; i < b.N; i++ {
		sink = false
		for y := 0; y < Height; y++ {
			if rowSum(d.mem[d.rowFor(y):d.rowFor(y)+Stride]) != d.sums[y] {
				sink = true
				break
			}
		}
	}
	_ = sink
}

// BenchmarkForeignWroteSampled 是 r52 的抽样版本（每 4 行 1 行 + 起点轮转）。
func BenchmarkForeignWroteSampled(b *testing.B) {
	d := memDevice()
	b.ResetTimer()
	var sink bool
	for i := 0; i < b.N; i++ {
		sink = d.ForeignWrote()
	}
	_ = sink
}
