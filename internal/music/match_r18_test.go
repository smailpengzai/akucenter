package music

import "testing"

// r18：跨平台兜底只认「同名 + 同歌手 + 同版本标记」。
// 现场 bug：点酷狗《青花 (DJ版)》，兜底拿网易《青花 - 周传雄》开播，
// 既是另一首歌，又只能给 320k。
func TestPickNeteaseMatch(t *testing.T) {
	dj := Song{Name: "青花 (DJ版)", Singer: "DJ小朋", Source: "kg"}
	orig := Song{Name: "青花", Singer: "周传雄", Source: "kw"}
	live := Song{Name: "青花 (Live)", Singer: "周传雄", Source: "wy"}

	cases := []struct {
		name string
		src  Song
		list []Song
		want string // 期望命中歌名，"" 表示应当拒绝
	}{
		{
			name: "DJ 版不能被原版顶替",
			src:  dj,
			list: []Song{{Name: "青花", Singer: "周传雄", ID: "1"}, {Name: "青花 (DJ版)", Singer: "DJ小朋", ID: "2"}},
			want: "青花 (DJ版)",
		},
		{
			name: "只有原版时宁可失败",
			src:  dj,
			list: []Song{{Name: "青花", Singer: "周传雄", ID: "1"}},
			want: "",
		},
		{
			name: "同名同歌手正常命中",
			src:  orig,
			list: []Song{{Name: "青花", Singer: "周传雄", ID: "1"}},
			want: "青花",
		},
		{
			name: "Live 版不能顶替录音室版",
			src:  orig,
			list: []Song{live},
			want: "",
		},
		{
			name: "翻唱（歌手不符）不能顶替",
			src:  orig,
			list: []Song{{Name: "青花", Singer: "某翻唱", ID: "9"}},
			want: "",
		},
		{
			name: "多歌手取首位比对",
			src:  Song{Name: "青花", Singer: "周传雄 / 某合唱", Source: "tx"},
			list: []Song{{Name: "青花", Singer: "周传雄", ID: "1"}},
			want: "青花",
		},
	}
	for _, c := range cases {
		got := pickNeteaseMatch(c.src, c.list)
		if c.want == "" {
			if got != nil {
				t.Errorf("%s: 应拒绝，实际命中 %s - %s", c.name, got.Name, got.Singer)
			}
			continue
		}
		if got == nil {
			t.Errorf("%s: 应命中 %q，实际 nil", c.name, c.want)
			continue
		}
		if got.Name != c.want {
			t.Errorf("%s: 命中 %q，期望 %q", c.name, got.Name, c.want)
		}
	}
}

func TestSameVersion(t *testing.T) {
	yes := [][2]string{
		{"青花", "青花"},
		{"青花 (DJ版)", "青花（DJ版）"},
		{"起风了 (Live)", "起风了 [Live]"},
		{"青花 (原唱：周杰伦)", "青花"},
	}
	for _, p := range yes {
		if !sameVersion(p[0], p[1]) {
			t.Errorf("应视为同版本: %q vs %q", p[0], p[1])
		}
	}
	no := [][2]string{
		{"青花", "青花 (DJ版)"},
		{"青花", "青花 (钢琴版)"},
		{"青花 (Live)", "青花 (DJ版)"},
		{"青花 (伴奏)", "青花"},
	}
	for _, p := range no {
		if sameVersion(p[0], p[1]) {
			t.Errorf("不应视为同版本: %q vs %q", p[0], p[1])
		}
	}
}
