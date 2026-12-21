package render

// M16 把原厂 animation.gif（360x370 / 103 帧 / 50ms 的黑白太空人）
// 放进时钟页右下的空白区。单核 A13 上不运行时解 GIF —— 离线脚本
// deploy/tools/make_anim.py 把它压成 8bit 亮度蒙版序列
// （52 帧 x 100ms = 5.2s 循环），这里只做按时间取帧 + alpha 混合。
//
// M17 针对「太小太暗」：帧包改成 48x48 且先裁掉原图四周留白（主体
// 放大约 1.2 倍），缩小时补 gamma 提亮 + 3x3 局部最大值膨胀；
// 绘制 alpha 从 72% 拉到 100%，屏幕位置从 (118,77) 上移左移到
// (112,68)，靠 drawClock 把日期行压到 x<=104 腾出这条右侧分栏。

import (
	"encoding/binary"
	"fmt"
	"image/color"
	"os"
	"time"

	"akucenter/internal/fb"
)

const animMagic = "AKANIM1\x00"

// 位置来自真机截图的逐像素测量：
//   大时间 x=10..116 / y=47..77，秒数 x=128..156 / y=47..60
//   日期   x=8..104  / y=87..98（M17 压到 9pt + 单空格）
//   农历   x=8..95   / y=101..112，底栏 y=118 起
// M17 把动画放大到 48x48、起点 (112,68)，占 x=112..159 / y=68..115，
// 正好夹在「秒数下面、星期农历后面」这条右侧分栏里。唯一需要避让的
// 是大时间数字的下缘：削掉左上角 14x11（全是装饰星星），主体在帧内
// 偏右、头盔更靠下，一个像素都不会缺。日期/农历已让到 x<=104，
// 不再需要 M16 那条贯穿整个左边缘的保护带，动画终于能完整显示。
const (
	animX = 112
	animY = 68

	// 大时间 32pt 最宽组合（如 00:00）能排到 x=125，不能只按当前这组
	// 数字量到的 x=116 来设保护。削到 126 后，动画帧内左上角
	// x=0..13 / y=0..10 的装饰星星被去掉，而头盔在 y>=88 完全不受影响。
	animGuardX  = 126
	animGuardY0 = 68
	animGuardY1 = 78

	// M17：帧包已做 gamma + 膨胀提亮，alpha 拉满才是接近实白的硬边线条。
	// M16 的 72% 叠在被 LANCZOS 抹淡的细线上，实测就是「发灰」。
	animAlphaPct = 100
	animMinAlpha = 8 // 低于它的暗噪点直接跳过，省掉大量 Blend
)

// Anim 是一份只读的帧包；加载后不再修改，绘制时无需加锁。
type Anim struct {
	W, H    int
	Frames  int
	FrameMs int64
	alpha   []byte // Frames * W * H，逐帧逐像素亮度
}

// LoadAnim 解析 AKANIM1 帧包。文件缺失 / 格式不对只降级为「无动画」，
// 绝不影响时钟页本身启动。
func LoadAnim(path string) (*Anim, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	if len(b) < 16 || string(b[:8]) != animMagic {
		return nil, fmt.Errorf("不是 AKANIM1 帧包: %s", path)
	}
	w := int(binary.LittleEndian.Uint16(b[8:10]))
	h := int(binary.LittleEndian.Uint16(b[10:12]))
	n := int(binary.LittleEndian.Uint16(b[12:14]))
	ms := int64(binary.LittleEndian.Uint16(b[14:16]))
	if w < 1 || h < 1 || w > 64 || h > 64 || n < 1 || n > 512 || ms < 20 || ms > 1000 {
		return nil, fmt.Errorf("帧包头不合法: %dx%d %d 帧 %dms", w, h, n, ms)
	}
	if animX+w > fb.Width || animY+h > fb.Height {
		return nil, fmt.Errorf("帧包 %dx%d 超出时钟页空白区", w, h)
	}
	if want := 16 + n*w*h; len(b) < want {
		return nil, fmt.Errorf("帧包数据截断: 有 %d B，需要 %d B", len(b), want)
	}
	return &Anim{W: w, H: h, Frames: n, FrameMs: ms, alpha: b[16 : 16+n*w*h]}, nil
}

// Interval 是渲染循环在时钟页应该采用的帧间隔。
func (a *Anim) Interval() time.Duration {
	if a == nil {
		return time.Second
	}
	return time.Duration(a.FrameMs) * time.Millisecond
}

// Rows 返回动画占用的屏幕行区间，用来扩展局部刷新的脏行。
func (a *Anim) Rows() (int, int) {
	if a == nil {
		return 0, -1
	}
	return animY, animY + a.H - 1
}

// Frame 按墙上时钟取帧：不依赖本地帧计数器，暂停/恢复/切页回来
// 都不会跳帧，重启后相位也与设备时间一致。
func (a *Anim) Frame(now time.Time) []byte {
	idx := int((now.UnixNano() / int64(time.Millisecond) / a.FrameMs) % int64(a.Frames))
	off := idx * a.W * a.H
	return a.alpha[off : off+a.W*a.H : off+a.W*a.H]
}

// Draw 把当前帧按主题前景色叠到画布上。只画亮像素，不画黑底，
// 所以任何主题 / 亮度下动画都能和背景自然融合。
func (a *Anim) Draw(c *fb.Canvas, now time.Time, col color.RGBA) {
	if a == nil || c == nil {
		return
	}
	fr := a.Frame(now)
	for j := 0; j < a.H; j++ {
		y := animY + j
		row := j * a.W
		for i := 0; i < a.W; i++ {
			x := animX + i
			if x < animGuardX && y >= animGuardY0 && y <= animGuardY1 {
				continue // 日期 / 农历文字保护区
			}
			v := int(fr[row+i])
			if v < animMinAlpha {
				continue
			}
			c.Blend(x, y, col, uint8(v*animAlphaPct/100))
		}
	}
}
