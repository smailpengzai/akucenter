package music

import "testing"

// 机身按键切歌的下标计算：到头循环、未开播时按方向取首尾。
func TestSkipIndex(t *testing.T) {
	cases := []struct{ cur, delta, n, want int }{
		{0, 1, 3, 1},
		{0, -1, 3, 2}, // 第一首上一曲 → 最后一首
		{2, 1, 3, 0},  // 最后一首下一曲 → 第一首
		{2, -1, 3, 1},
		{-1, 1, 3, 0},  // 未开播，下一曲取第 1 首
		{-1, -1, 3, 2}, // 未开播，上一曲取最后 1 首
		{0, 1, 1, 0},   // 单曲循环
		{0, -1, 1, 0},
		{4, 1, 5, 0},
		{1, 1, 0, -1}, // 空队列
	}
	for _, c := range cases {
		got := skipIndex(c.cur, c.delta, c.n)
		if got != c.want {
			t.Errorf("skipIndex(%d,%d,%d) = %d, want %d", c.cur, c.delta, c.n, got, c.want)
		}
	}
}
