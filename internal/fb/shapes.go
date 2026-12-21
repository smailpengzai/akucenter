package fb

// 小屏矢量图元：用有向距离场（SDF）填充，边缘按覆盖率羽化 1px。
// 162x132 的屏上直接画圆/圆角矩形，比逐帧位图更省内存，也能按状态
// 实时组合出不同表情（不需要为每种组合预生成图片）。
//
// 性能注意：单核 ARM 上 math.Hypot / math.Max / math.Min 会走
// math.IsInf 等通用分支，占整帧 CPU 一半以上。这里的坐标都是
// 有限小数值，因此一律用 sqrt(dx*dx+dy*dy) 与内联比较代替。

import (
	"image/color"
	"math"
)

// fillSDF 在 bbox 内逐像素求值；sd<0 表示在形状内部。
func (c *Canvas) fillSDF(x0, y0, x1, y1 int, col color.RGBA, sd func(x, y float64) float64) {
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
	alpha := float64(col.A)
	opaque := col.A == 255
	p, stride := c.Img.Pix, c.Img.Stride
	for y := y0; y <= y1; y++ {
		row := y * stride
		for x := x0; x <= x1; x++ {
			d := sd(float64(x)+0.5, float64(y)+0.5)
			cov := 0.5 - d // -0.5 → 完全覆盖，+0.5 → 完全不覆盖
			if cov <= 0 {
				continue
			}
			if cov >= 1 {
				// 内部像素占绝大多数：不透明色直接写 Pix，省掉 Blend 的乘除。
				if opaque {
					i := row + x*4
					p[i], p[i+1], p[i+2], p[i+3] = col.R, col.G, col.B, 255
					continue
				}
				c.Blend(x, y, col, col.A)
				continue
			}
			c.Blend(x, y, col, uint8(alpha*cov))
		}
	}
}

func (c *Canvas) Disc(cx, cy, r float64, col color.RGBA) {
	// 圆是最常用的图元（头发、眼睛、腮红），整块内部用平方比较直接填充，
	// 只有边缘 1px 环带才需要 sqrt 求覆盖率。
	inner, outer := r-0.5, r+0.5
	in2, out2 := inner*inner, outer*outer
	x0, y0 := int(cx-r-1), int(cy-r-1)
	x1, y1 := int(cx+r+1), int(cy+r+1)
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
	alpha := float64(col.A)
	opaque := col.A == 255
	p, stride := c.Img.Pix, c.Img.Stride
	for y := y0; y <= y1; y++ {
		dy := float64(y) + 0.5 - cy
		row := y * stride
		for x := x0; x <= x1; x++ {
			dx := float64(x) + 0.5 - cx
			d2 := dx*dx + dy*dy
			if d2 > out2 {
				continue
			}
			i := row + x*4
			if d2 <= in2 {
				if opaque {
					p[i], p[i+1], p[i+2], p[i+3] = col.R, col.G, col.B, 255
				} else {
					c.Blend(x, y, col, col.A)
				}
				continue
			}
			cov := 0.5 - (math.Sqrt(d2) - r)
			if cov <= 0 {
				continue
			}
			c.Blend(x, y, col, uint8(alpha*cov))
		}
	}
}

func (c *Canvas) Ellipse(cx, cy, rx, ry float64, col color.RGBA) {
	m := rx
	if ry < m {
		m = ry
	}
	c.fillSDF(int(cx-rx-1), int(cy-ry-1), int(cx+rx+1), int(cy+ry+1), col, func(x, y float64) float64 {
		dx, dy := (x-cx)/rx, (y-cy)/ry
		return (math.Sqrt(dx*dx+dy*dy) - 1) * m
	})
}

// EllipseClip 填充两个椭圆的**交集**。
// 眼睛的上眼睑必须这样画：它是「压在眼睛上缘的一条粗带」，
// 用普通椭圆会溢出到皮肤上，两只眼睑就在额头连成一道黑带
// （M13 第一版就是这样，看起来像戴了面罩）。
func (c *Canvas) EllipseClip(cx, cy, rx, ry, qx, qy, qrx, qry float64, col color.RGBA) {
	m := rx
	if ry < m {
		m = ry
	}
	qm := qrx
	if qry < qm {
		qm = qry
	}
	c.fillSDF(int(qx-qrx-1), int(qy-qry-1), int(qx+qrx+1), int(qy+qry+1), col,
		func(x, y float64) float64 {
			dx, dy := (x-cx)/rx, (y-cy)/ry
			a := (math.Sqrt(dx*dx+dy*dy) - 1) * m
			ex, ey := (x-qx)/qrx, (y-qy)/qry
			b := (math.Sqrt(ex*ex+ey*ey) - 1) * qm
			if a > b {
				return a
			}
			return b
		})
}

func (c *Canvas) Ring(cx, cy, r, w float64, col color.RGBA) {
	b := r + w/2 + 1
	c.fillSDF(int(cx-b), int(cy-b), int(cx+b), int(cy+b), col, func(x, y float64) float64 {
		dx, dy := x-cx, y-cy
		d := math.Sqrt(dx*dx + dy*dy)
		if d < r-w/2-1 || d > r+w/2+1 {
			return 1e6
		}
		return math.Abs(d-r) - w/2
	})
}

// RoundRect 用 (x0,y0)-(x1,y1) 表示外接矩形，r 是圆角半径。
// 内部十字区域用批量 Rect 写，只有四个角需要逐像素 SDF —— 大圆角
// 机身能省掉一半以上的浮点运算。
func (c *Canvas) RoundRect(x0, y0, x1, y1, r float64, col color.RGBA) {
	if r < 1 {
		c.Rect(int(x0), int(y0), int(x1), int(y1), col)
		return
	}
	ix0, iy0, ix1, iy1, ir := int(x0), int(y0), int(x1), int(y1), int(r)
	c.Rect(ix0+ir, iy0, ix1-ir, iy1, col)
	c.Rect(ix0, iy0+ir, ix0+ir, iy1-ir, col)
	c.Rect(ix1-ir, iy0+ir, ix1, iy1-ir, col)
	sd := roundRectSDF(x0, y0, x1, y1, r)
	c.fillSDF(ix0-1, iy0-1, ix0+ir+1, iy0+ir+1, col, sd)
	c.fillSDF(ix1-ir-1, iy0-1, ix1+1, iy0+ir+1, col, sd)
	c.fillSDF(ix0-1, iy1-ir-1, ix0+ir+1, iy1+1, col, sd)
	c.fillSDF(ix1-ir-1, iy1-ir-1, ix1+1, iy1+1, col, sd)
}

// RoundRectStroke 只扫描四条边框带，跳过中心大矩形 —— 中心像素
// 的 |sd| 必然远大于线宽，逐像素算 SDF 纯属浪费。
func (c *Canvas) RoundRectStroke(x0, y0, x1, y1, r, w float64, col color.RGBA) {
	sd := roundRectSDF(x0, y0, x1, y1, r)
	stroke := func(x, y float64) float64 {
		return math.Abs(sd(x, y)) - w/2
	}
	pad := w/2 + 1
	lo, hi := int(x0-pad), int(x1+pad)
	yl, yh := int(y0-pad), int(y1+pad)
	yt, yb := int(y0+pad), int(y1-pad)
	xl, xr := int(x0+pad), int(x1-pad)
	c.fillSDF(lo, yl, hi, int(y0+pad), col, stroke) // 上边（含圆角外沿）
	c.fillSDF(lo, yb, hi, yh, col, stroke)          // 下边
	c.fillSDF(lo, yt, xl, yb, col, stroke)          // 左边
	c.fillSDF(xr, yt, hi, yb, col, stroke)          // 右边
}

func roundRectSDF(x0, y0, x1, y1, r float64) func(float64, float64) float64 {
	cx, cy := (x0+x1)/2, (y0+y1)/2
	hx, hy := (x1-x0)/2-r, (y1-y0)/2-r
	return func(x, y float64) float64 {
		qx, qy := math.Abs(x-cx)-hx, math.Abs(y-cy)-hy
		ox, oy := qx, qy
		if ox < 0 {
			ox = 0
		}
		if oy < 0 {
			oy = 0
		}
		inner := qx
		if qy > inner {
			inner = qy
		}
		if inner > 0 {
			inner = 0
		}
		return math.Sqrt(ox*ox+oy*oy) + inner - r
	}
}

func (c *Canvas) Line(x0, y0, x1, y1, w float64, col color.RGBA) {
	vx, vy := x1-x0, y1-y0
	len2 := vx*vx + vy*vy
	pad := w/2 + 1
	bx0, bx1 := math.Min(x0, x1)-pad, math.Max(x0, x1)+pad
	by0, by1 := math.Min(y0, y1)-pad, math.Max(y0, y1)+pad
	c.fillSDF(int(bx0), int(by0), int(bx1), int(by1), col, func(x, y float64) float64 {
		t := 0.0
		if len2 > 0 {
			t = ((x-x0)*vx + (y-y0)*vy) / len2
			if t < 0 {
				t = 0
			} else if t > 1 {
				t = 1
			}
		}
		dx, dy := x-(x0+t*vx), y-(y0+t*vy)
		return math.Sqrt(dx*dx+dy*dy) - w/2
	})
}

// Arc 画圆环的一段，角度按屏幕坐标系（0°=右，90°=下，y 向下增大）。
func (c *Canvas) Arc(cx, cy, r, w, a0, a1 float64, col color.RGBA) {
	// 自己扫 bbox 而不是走 fillSDF：绝大多数像素连圆环带都不在，用平方距离
	// 直接否掉，连 sqrt 和闭包调用都省了（pprof 里 Arc 曾占伙伴页 19%）。
	const rad = math.Pi / 180
	u0x, u0y := math.Cos(a0*rad), math.Sin(a0*rad)
	u1x, u1y := math.Cos(a1*rad), math.Sin(a1*rad)
	// 跨度 ≤180° 时「角度落在 [a0,a1]」等价于「同时在两条边界射线同一侧」，
	// 两个叉积即可；跨度更大的弧（虹膜高光 300°）仍用 atan2 兜底。
	simple := a1-a0 > 0 && a1-a0 <= 180
	inner, outer := r-w/2, r+w/2
	in2, out2 := inner*inner, outer*outer
	b := outer + 1
	x0, y0 := int(cx-b), int(cy-b)
	x1, y1 := int(cx+b), int(cy+b)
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
	alpha := float64(col.A)
	opaque := col.A == 255
	p, stride := c.Img.Pix, c.Img.Stride
	for y := y0; y <= y1; y++ {
		dy := float64(y) + 0.5 - cy
		row := y * stride
		for x := x0; x <= x1; x++ {
			dx := float64(x) + 0.5 - cx
			d2 := dx*dx + dy*dy
			if d2 < in2 || d2 > out2 {
				continue
			}
			if simple {
				if u0x*dy-u0y*dx < 0 || dx*u1y-dy*u1x < 0 {
					continue
				}
			} else {
				ang := math.Atan2(dy, dx) * 180 / math.Pi
				if ang < 0 {
					ang += 360
				}
				if ang < a0 || ang > a1 {
					continue
				}
			}
			cov := 0.5 - (math.Sqrt(d2) - r)
			if cov <= 0 {
				continue
			}
			if cov >= 1 {
				if opaque {
					i := row + x*4
					p[i], p[i+1], p[i+2], p[i+3] = col.R, col.G, col.B, 255
					continue
				}
				c.Blend(x, y, col, col.A)
				continue
			}
			c.Blend(x, y, col, uint8(alpha*cov))
		}
	}
}

// Heart 用两个上圆 + 一段粗 V 线拼出近似心形，小屏上足够辨识。
func (c *Canvas) Heart(cx, cy, s float64, col color.RGBA) {
	c.Disc(cx-s*0.42, cy-s*0.24, s*0.44, col)
	c.Disc(cx+s*0.42, cy-s*0.24, s*0.44, col)
	c.Line(cx-s*0.78, cy+s*0.02, cx, cy+s*0.98, s*0.62, col)
	c.Line(cx+s*0.78, cy+s*0.02, cx, cy+s*0.98, s*0.62, col)
}

// Star 是四尖凹边星（sqrt 版超椭圆），比「十字加号」更像星星眼。
func (c *Canvas) Star(cx, cy, s float64, col color.RGBA) {
	c.fillSDF(int(cx-s-1), int(cy-s-1), int(cx+s+1), int(cy+s+1), col, func(x, y float64) float64 {
		nx, ny := math.Abs(x-cx)/s, math.Abs(y-cy)/s
		return (math.Sqrt(nx) + math.Sqrt(ny) - 1) * s * 0.5
	})
}

// VGrad 垂直渐变背景，逐行只做整数插值，132 行成本可忽略。
func (c *Canvas) VGrad(top, bottom color.RGBA) {
	for y := 0; y < Height; y++ {
		t := float64(y) / float64(Height-1)
		col := color.RGBA{
			R: uint8(float64(top.R)*(1-t) + float64(bottom.R)*t),
			G: uint8(float64(top.G)*(1-t) + float64(bottom.G)*t),
			B: uint8(float64(top.B)*(1-t) + float64(bottom.B)*t),
			A: 255,
		}
		c.Rect(0, y, Width-1, y, col)
	}
}
