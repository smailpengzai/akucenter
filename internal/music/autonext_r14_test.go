package music

import "testing"

// M21-r14：播放失败不应让播放停住——只要有下一首就请求控制端切歌。
// 正常播完清零失败额度；连续失败达上限才停下，避免坏队列无限空转。
func TestAutoNextDecision(t *testing.T) {
	cases := []struct {
		name                     string
		finishedNormally, hasErr bool
		hasNext                  bool
		streak                   int
		wantNext                 bool
		wantStreak               int
	}{
		{"播完且有下一首", true, false, true, 0, true, 0},
		{"播完且是最后一首", true, false, false, 0, false, 0},
		{"播完清零失败额度", true, false, true, 4, true, 0},
		{"首次失败切下一首", false, true, true, 0, true, 1},
		{"连续失败未达上限继续切", false, true, true, 3, true, 4},
		{"连续失败达上限停止", false, true, true, 4, false, 5},
		{"失败且无下一首停止", false, true, false, 1, false, 2},
		{"用户停止不切歌", false, false, true, 2, false, 2},
	}
	for _, c := range cases {
		gotNext, gotStreak := autoNextDecision(c.finishedNormally, c.hasErr, c.hasNext, c.streak)
		if gotNext != c.wantNext || gotStreak != c.wantStreak {
			t.Errorf("%s: autoNextDecision(%v,%v,%v,%d) = (%v,%d), want (%v,%d)",
				c.name, c.finishedNormally, c.hasErr, c.hasNext, c.streak,
				gotNext, gotStreak, c.wantNext, c.wantStreak)
		}
	}
}
