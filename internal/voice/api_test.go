package voice

import "testing"

// 点「周杰伦的晴天」不该播翻唱：歌手命中查询词的候选要排前面。
func TestRankCandidates(t *testing.T) {
	list := []Song{
		{Name: "晴天 (原唱 周杰伦)", Singer: "RyaVocal", Source: "wy"},
		{Name: "晴天", Singer: "周杰伦", Source: "kw"},
		{Name: "晴天 (Live)", Singer: "周杰伦", Source: "kg"},
	}
	got := rankCandidates("周杰伦的晴天", list)
	if got[0].Singer != "周杰伦" {
		t.Fatalf("首选应是周杰伦，实际 %q / %q", got[0].Name, got[0].Singer)
	}
	if got[len(got)-1].Singer != "RyaVocal" {
		t.Fatalf("翻唱应排最后，实际 %q", got[len(got)-1].Singer)
	}
	// 没有歌手信息时不要乱动顺序
	if out := rankCandidates("晴天", list[:1]); out[0].Singer != "RyaVocal" {
		t.Fatalf("单候选不应被改动")
	}
}
