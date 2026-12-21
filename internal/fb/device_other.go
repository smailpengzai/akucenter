//go:build !linux

package fb

import "image"

// Device 在 Windows/macOS 上只做内存画布，方便本机预览渲染效果。
type Device struct {
	last  *image.RGBA
	FlipY bool
}

func Open(path string) (*Device, error) { return &Device{}, nil }

func (d *Device) IsVirtual() bool { return true }

func (d *Device) FlushRows(c *Canvas, y0, y1 int) error {
	cp := *c.Img
	cp.Pix = append([]byte(nil), c.Img.Pix...)
	d.last = &cp
	return nil
}

func (d *Device) Flush(c *Canvas) error { return d.FlushRows(c, 0, Height-1) }

// ForeignWrote 在本机预览环境里没有别的进程抢屏，恒为 false。
func (d *Device) ForeignWrote() bool { return false }

func (d *Device) Snapshot() *image.RGBA {
	if d.last == nil {
		return image.NewRGBA(image.Rect(0, 0, Width, Height))
	}
	return d.last
}

func (d *Device) SnapshotPNG() []byte {
	b, _ := EncodePNG(d.Snapshot())
	return b
}

func (d *Device) SnapshotRaw() *image.RGBA { return d.Snapshot() }

func (d *Device) Close() {}
