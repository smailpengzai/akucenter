//go:build linux

package fb

import (
	"encoding/binary"
	"fmt"
	"image"
	"os"
	"sync"
	"sync/atomic"
	"syscall"
)

// Device 封装 /dev/fb0 的 mmap。path 为空时进入虚拟模式（不写真实屏幕）。
//
// 坐标约定：画布 y 从屏幕顶部往下，与显存行号一致（行 0 = 屏幕第一行）。
// 原厂 C 用的是「y 从底部往上」的 Bottom-up 逻辑坐标，所以它在
// fb_write_pixel 里做了 mirrored_y = H-1-y；那是坐标转换，不是屏幕补偿。
// 纯 Go 版不需要这一步。FlipY 只留给物理倒置安装的屏幕兜底。
type Device struct {
	f       *os.File
	mem     []byte
	stride  int
	virtual bool
	FlipY   bool
	last    *image.RGBA

	// frame 是 RGB565 的显存影子（逻辑行序）。增量刷新时只转换脏行，
	// 再按行 copy 到 mmap；Web 镜像也直接读它，不再逐像素读设备内存。
	frame []byte
	// sums / valid 记录「我们最后写进显存的那一行的校验和」。
	// 由于 mem 是 MAP_SHARED，别的进程写 fb0 我们立刻就能看到 —— 把内容
	// 和校验和比一下就知道有没有人来抢屏，比 1 秒一次的进程扫描快一个
	// 数量级（M8：小智启动后最多一帧就被发现并让出屏幕）。
	sums  [Height]uint32
	valid [Height]bool
	// probe 是抢屏抽样的轮转起点（r52）。全屏比对太贵，改成每 4 行看 1 行，
	// 起点逐次偏移，4 帧内就把 132 行全部覆盖一遍。
	probe atomic.Uint32
	mu    sync.RWMutex
}

func Open(path string) (*Device, error) {
	d := &Device{stride: Stride, frame: make([]byte, Stride*Height)}
	if path == "" {
		d.virtual = true
		return d, nil
	}
	f, err := os.OpenFile(path, os.O_RDWR, 0)
	if err != nil {
		return nil, fmt.Errorf("打开 %s: %w", path, err)
	}
	mem, err := syscall.Mmap(int(f.Fd()), 0, Stride*Height,
		syscall.PROT_READ|syscall.PROT_WRITE, syscall.MAP_SHARED)
	if err != nil {
		f.Close()
		return nil, fmt.Errorf("mmap %s: %w", path, err)
	}
	d.f, d.mem = f, mem
	return d, nil
}

func (d *Device) IsVirtual() bool { return d.virtual }

// rowFor 返回画布第 y 行对应的显存字节偏移。
func (d *Device) rowFor(y int) int {
	if d.FlipY {
		return (Height - 1 - y) * d.stride
	}
	return y * d.stride
}

// FlushRows 只把 [y0,y1] 这几行写入帧缓冲。时钟页每秒只有秒数区域变化，
// 因此常规帧只刷 ~27 行而不是整屏 132 行。
func (d *Device) FlushRows(c *Canvas, y0, y1 int) error {
	if y0 > y1 {
		return nil
	}
	if y0 < 0 {
		y0 = 0
	}
	if y1 >= Height {
		y1 = Height - 1
	}
	if y0 >= Height || y1 < 0 || y0 > y1 {
		return nil
	}
	if d.virtual {
		cp := *c.Img
		cp.Pix = append([]byte(nil), c.Img.Pix...)
		d.last = &cp
		return nil
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	pix, s := c.Img.Pix, c.Img.Stride
	for y := y0; y <= y1; y++ {
		frow, src := y*Stride, y*s
		// r52 试过「一次 32 位读 + 三索引切片」代替这里的 3 次字节读：
		// 真机基准反而是 4948ns → 6223ns（慢 26%），因为多出来的 uint32
		// 掩码链和 slice header 比省下的两条 LDRB 更贵。已回退，保持原样。
		for x := 0; x < Width; x++ {
			i := src + x*4
			v := RGB565Bytes(pix[i], pix[i+1], pix[i+2])
			binary.LittleEndian.PutUint16(d.frame[frow+x*2:], v)
		}
		prow := d.rowFor(y)
		copy(d.mem[prow:prow+Stride], d.frame[frow:frow+Stride])
		d.sums[y] = rowSum(d.frame[frow : frow+Stride])
		d.valid[y] = true
	}
	return nil
}

// rowSum 是快速行校验和：乘 31 的滚动散列，每 8 个像素取一个采样点。
// 别人的整屏重绘一定会在采样点上留下差异，成本却只有全量的八分之一。
//
// r52 两处改动，都是被真机基准逼出来的：
//  1. 采样步长 4 字节 → 16 字节。原版每行取 81 个点，实测单行 734ns，
//     而抢屏只可能是「整屏重绘」，根本不需要这么密。
//  2. 拆成 4 路独立累加。原版是单条依赖链 s = s*31 + v，每次迭代都要
//     等上一次乘法结果，A8 没有乱序执行，流水线一直是半空的。
//
// 注意必须用 binary.LittleEndian.Uint16 而不是自己拼两个字节：前者在 arm
// 上是单条 LDRH，后者会生成两条 LDRB + 移位，实测反而更慢。
//
// 校验和只用来和「自己上次写的这一行」比较，不落盘、不对外传，
// 所以算法可以随便换，不需要和旧版本兼容。
func rowSum(b []byte) uint32 {
	var s0, s1, s2, s3 uint32
	n := len(b) - 1
	i := 0
	// 一次吃掉 64 字节 / 4 个采样点，四路互不依赖。
	for ; i+49 < n; i += 64 {
		s0 = s0*31 + uint32(binary.LittleEndian.Uint16(b[i:]))
		s1 = s1*31 + uint32(binary.LittleEndian.Uint16(b[i+16:]))
		s2 = s2*31 + uint32(binary.LittleEndian.Uint16(b[i+32:]))
		s3 = s3*31 + uint32(binary.LittleEndian.Uint16(b[i+48:]))
	}
	// 收尾不足 64 字节的部分，仍按 16 字节步长补齐。
	for ; i < n; i += 16 {
		s0 = s0*31 + uint32(binary.LittleEndian.Uint16(b[i:]))
	}
	// 四路混合：常数取自经典散列，避免顺序信息被简单相加抵消。
	return s0*0x9E3779B1 + s1*0x85EBCA77 + s2*0xC2B2AE3D + s3*0x27D4EB2F
}

// ForeignWrote 判断我们写过的行里，是否有别人（小智 / showtime）改过显存。
//
// 这是 M8 抢屏优化的关键：进程探测最快也要等下一次 tick（1 秒），
// 而小智启动后第一帧画上屏幕的瞬间这里就会返回 true，渲染循环立刻
// 触发一次仲裁，把「两边交替刷同一块显存」的窗口从 1 秒压到 1 帧。
func (d *Device) ForeignWrote() bool {
	if d.virtual || d.mem == nil {
		return false
	}
	d.mu.RLock()
	defer d.mu.RUnlock()
	// r52：抽样比对。原来每帧扫全部 132 行，每行 81 个采样点，在 10fps 的
	// 时钟页上相当于每秒 30 万次乘加，只为确认「屏幕还是我的」。改成每 4 行
	// 看 1 行（33 行）、起点逐帧轮转：全屏重绘一定会在当帧命中，局部改动最多
	// 4 帧内覆盖到，而开销只剩原来的 1/4。
	off := int(d.probe.Add(1)-1) & 3
	for y := off; y < Height; y += 4 {
		if !d.valid[y] {
			continue
		}
		row := d.rowFor(y)
		if rowSum(d.mem[row:row+Stride]) != d.sums[y] {
			return true
		}
	}
	return false
}

// Flush 全屏刷新，仅用于首帧或整屏内容变化的帧。
func (d *Device) Flush(c *Canvas) error { return d.FlushRows(c, 0, Height-1) }

// Snapshot 返回正常的「y 向下」图像，用于 Web 屏幕镜像。
func (d *Device) Snapshot() *image.RGBA {
	if d.virtual {
		if d.last == nil {
			return image.NewRGBA(image.Rect(0, 0, Width, Height))
		}
		return d.last
	}
	out := image.NewRGBA(image.Rect(0, 0, Width, Height))
	op, os := out.Pix, out.Stride
	d.mu.RLock()
	defer d.mu.RUnlock()
	for y := 0; y < Height; y++ {
		frow := y * Stride
		for x := 0; x < Width; x++ {
			v := binary.LittleEndian.Uint16(d.frame[frow+x*2:])
			i := y*os + x*4
			op[i] = uint8((v>>11)&0x1F) << 3
			op[i+1] = uint8((v>>5)&0x3F) << 2
			op[i+2] = uint8(v&0x1F) << 3
			op[i+3] = 255
		}
	}
	return out
}

// SnapshotPNG 直接从 RGB565 影子缓冲拼出轻压缩 PNG。
// 用 BestSpeed 而非 stored：单帧从 64KB 降到约 5~12KB，显著减少
// Web 镜像占用的 2.4GHz 带宽。
func (d *Device) SnapshotPNG() []byte {
	if d.virtual {
		b, _ := EncodePNG(d.Snapshot())
		return b
	}
	d.mu.RLock()
	defer d.mu.RUnlock()
	return EncodePNGLight(d.frame)
}

// SnapshotRaw 完全按显存物理行序读回，不做任何映射，用于核对屏幕方向。
func (d *Device) SnapshotRaw() *image.RGBA {
	if d.virtual {
		return d.Snapshot()
	}
	out := image.NewRGBA(image.Rect(0, 0, Width, Height))
	op, os := out.Pix, out.Stride
	d.mu.RLock()
	defer d.mu.RUnlock()
	for y := 0; y < Height; y++ {
		row := y * d.stride
		for x := 0; x < Width; x++ {
			v := binary.LittleEndian.Uint16(d.mem[row+x*2 : row+x*2+2])
			i := y*os + x*4
			op[i] = uint8((v>>11)&0x1F) << 3
			op[i+1] = uint8((v>>5)&0x3F) << 2
			op[i+2] = uint8(v&0x1F) << 3
			op[i+3] = 255
		}
	}
	return out
}

func (d *Device) Close() {
	if d.mem != nil {
		_ = syscall.Munmap(d.mem)
		d.mem = nil
	}
	if d.f != nil {
		_ = d.f.Close()
		d.f = nil
	}
}
