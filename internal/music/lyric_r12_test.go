package music

import "testing"

// r12：歌词合法性校验。聚合接口会把 503 HTML / "source not supported" JSON
// 当 200 正文返回，旧版 handleLyric 直接 ok:true 回包，屏幕显示不出歌词。
func TestLyricLooksValid(t *testing.T) {
	cases := []struct {
		name string
		text string
		want bool
	}{
		{"标准LRC", "[00:00.000] 作词: 张三\n[00:18.210]我独饮晚风作酒\n[00:19.050]敬一杯爱恨入喉", true},
		{"两位毫秒", "[00:00.00] 词\n[01:23.45]歌词行", true},
		{"无毫秒", "[00:12]歌词行\n[01:30]另一行", true},
		{"带元数据头", "[ar:歌手]\n[ti:歌名]\n[00:10.00]正文歌词", true},
		{"503 HTML", "<html>\n<head><title>503 Service Temporarily Unavailable</title></head>\n<body><center><h1>503</h1></center></body>\n</html>", false},
		{"source JSON", `{"detail":"Value of ` + "`source`" + ` is not supported."}`, false},
		{"空串", "", false},
		{"纯文本无时间戳", "这是一段没有时间戳的普通文字\n第二行", false},
		{"时间戳不在行首", "前缀 [00:12.00] 歌词行", false},
		{"只有元数据无歌词", "[ar:歌手]\n[ti:歌名]\n[al:专辑]", false},
	}
	for _, c := range cases {
		got := lyricLooksValid(c.text)
		if got != c.want {
			t.Errorf("%s: lyricLooksValid()=%v, want %v (text=%q)", c.name, got, c.want, c.text[:min(len(c.text), 40)])
		}
	}
}

func min(a, b int) int {
	if a < b {
		return a
	}
	return b
}
