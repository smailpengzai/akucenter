package music

import "testing"

// r19：机身按键切歌时若下一首取不到播放链接，要按同方向继续跳，
// 最多绕队列一圈（不含当前曲）后放弃。
func TestSkipAttemptsR19(t *testing.T) {
	cases := []struct {
		name  string
		cur   int
		delta int
		n     int
		want  []int
	}{
		{"中间下一曲依次往后", 1, 1, 4, []int{2, 3, 0}},
		{"最后一首下一曲绕回开头", 3, 1, 4, []int{0, 1, 2}},
		{"中间上一曲依次往前", 2, -1, 4, []int{1, 0, 3}},
		{"第一首上一曲绕到末尾", 0, -1, 4, []int{3, 2, 1}},
		{"未开播下一曲从第一首开始", -1, 1, 3, []int{0, 1}},
		{"未开播上一曲从最后一首开始", -1, -1, 3, []int{2, 1}},
		{"只有一首允许重试自己", 0, 1, 1, []int{0}},
		{"两首只试另一首", 0, 1, 2, []int{1}},
		{"空队列", 0, 1, 0, nil},
		{"delta 为 0", 0, 0, 3, nil},
	}
	for _, c := range cases {
		got := skipAttempts(c.cur, c.delta, c.n)
		if len(got) != len(c.want) {
			t.Errorf("%s: skipAttempts(%d,%d,%d) = %v, want %v", c.name, c.cur, c.delta, c.n, got, c.want)
			continue
		}
		for i := range got {
			if got[i] != c.want[i] {
				t.Errorf("%s: skipAttempts(%d,%d,%d) = %v, want %v", c.name, c.cur, c.delta, c.n, got, c.want)
				break
			}
		}
	}
}

// 候选序列里不能出现当前曲（队列 >1 时），否则会在原曲上反复重试、表现成「没反应」。
func TestSkipAttemptsExcludesCurrentR19(t *testing.T) {
	for n := 2; n <= 8; n++ {
		for cur := 0; cur < n; cur++ {
			for _, delta := range []int{1, -1} {
				for _, idx := range skipAttempts(cur, delta, n) {
					if idx == cur {
						t.Fatalf("n=%d cur=%d delta=%d 候选里出现当前曲 %d", n, cur, delta, cur)
					}
				}
			}
		}
	}
}
