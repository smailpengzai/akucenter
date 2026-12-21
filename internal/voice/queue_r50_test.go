package voice

import "testing"

func TestSongKey(t *testing.T) {
	cases := map[string]string{
		"晴天":            "晴天",
		"晴天 (原唱 周杰伦)":   "晴天",
		"晴天（DJ版）":       "晴天",
		"三国恋 [Live]":    "三国恋",
		"  Sunny Day  ": "sunny day",
	}
	for in, want := range cases {
		if got := songKey(in); got != want {
			t.Errorf("songKey(%q)=%q，期望 %q", in, got, want)
		}
	}
}

func TestCompactVoiceQueueDropsSameNameCopies(t *testing.T) {
	cur := Song{ID: "3", Name: "晴天 (原唱 周杰伦)", Singer: "RyaVocal"}
	in := []Song{
		{ID: "1", Name: "晴天", Singer: "周杰伦"},
		{ID: "2", Name: "晴天", Singer: "蓝心羽"},
		cur,
		{ID: "4", Name: "稻香", Singer: "周杰伦"},
	}
	out, idx := compactVoiceQueue(cur, in, 2)
	if len(out) != 2 || idx != 0 || out[idx].ID != "3" {
		t.Fatalf("同名副本应被压成一首，实得 %d 首 idx=%d: %+v", len(out), idx, out)
	}
	if out[1].Name != "稻香" {
		t.Fatalf("不同歌名的候选该保留: %+v", out)
	}
}

func TestCompactVoiceQueueKeepsCurrentWhenMissing(t *testing.T) {
	cur := Song{ID: "9", Name: "三国恋", Singer: "Tank"}
	in := []Song{{ID: "1", Name: "稻香"}, {ID: "2", Name: "晴天"}}
	out, idx := compactVoiceQueue(cur, in, 7) // 原 index 越界
	if len(out) != 3 || idx != 0 || out[0].ID != "9" {
		t.Fatalf("当前曲应补到队首并指回它: %+v idx=%d", out, idx)
	}
}
