package voice

import "testing"

// r65：复读鸭状态帧驱动的状态机 —— 宝宝开口 → 录音(hearing) → 开始复读(talking，
// 计数 +1) → 复读完回到 listening；未进入复读鸭模式时任何状态帧都必须忽略。
func TestDuckStateFrames(t *testing.T) {
	c := &Client{}
	c.duck = true

	c.onDuckFrame(0x41)
	if st := c.DuckState(); !st.Active || st.State != "hearing" {
		t.Fatalf("0x41 后状态 = %+v，期望 hearing", st)
	}
	c.onDuckFrame(0x42)
	if st := c.DuckState(); st.State != "talking" || st.Count != 1 {
		t.Fatalf("0x42 后状态 = %+v，期望 talking 且计数 1", st)
	}
	c.onDuckFrame(0x43)
	if st := c.DuckState(); st.State != "listening" || st.Count != 1 {
		t.Fatalf("0x43 后状态 = %+v，期望 listening 且计数保持 1", st)
	}
	c.onDuckFrame(0x40)
	if st := c.DuckState(); st.State != "listening" {
		t.Fatalf("0x40 后状态 = %+v，期望 listening", st)
	}

	// 已退出复读鸭：迟到的帧不能再改状态
	c.duck = false
	c.onDuckFrame(0x42)
	if st := c.DuckState(); st.Active || st.State == "talking" || st.Count != 1 {
		t.Fatalf("退出后收到 0x42 状态 = %+v，应保持不变", st)
	}
}

// r65：进入 / 离开复读鸭页的语音路由：说「打开复读鸭」切到 duck，黑屏已下架。
func TestPageOfDuck(t *testing.T) {
	for _, text := range []string{"打开复读鸭", "复读鸭", "鸭鸭", "切换到鸭子"} {
		if got, ok := pageOf(text); !ok || got != "duck" {
			t.Fatalf("pageOf(%q) = %q,%v，期望 duck,true", text, got, ok)
		}
	}
	if got, ok := pageOf("黑屏"); ok || got != "" {
		t.Fatalf("pageOf(黑屏) = %q,%v，黑屏已移除不应命中", got, ok)
	}
}
