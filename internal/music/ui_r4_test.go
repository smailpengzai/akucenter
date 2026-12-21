package music

import (
	"testing"
)

func TestCleanUI(t *testing.T) {
	in := UIState{Mode: "bogus", BrowseKind: "bogus", Keyword: "x"}
	for i := 0; i < 320; i++ {
		in.Results = append(in.Results, map[string]any{
			"name": "song", "url": "http://x/y", "lyric": "[00:00]x", "added_at": 123,
		})
	}
	got := cleanUI(in)
	if got.Mode != "search" || got.BrowseKind != "none" {
		t.Fatalf("白名单未生效: mode=%s kind=%s", got.Mode, got.BrowseKind)
	}
	if len(got.Results) != 300 {
		t.Fatalf("results 未截断到 300: %d", len(got.Results))
	}
	r := got.Results[0]
	if _, ok := r["url"]; ok {
		t.Fatal("过期播放链接没被剥离")
	}
	if _, ok := r["lyric"]; ok {
		t.Fatal("大段歌词没被剥离")
	}
	if r["added_at"] != 123 {
		t.Fatal("列表自定义字段被丢了")
	}
}

func TestUIStorePersist(t *testing.T) {
	dir := t.TempDir()
	u := newUIStore(dir)
	if rev := u.Set("client-a", UIState{Mode: "playlist", Results: []map[string]any{{"name": "n"}}}); rev != 1 {
		t.Fatalf("首个 rev 应为 1，实际 %d", rev)
	}
	if rev := u.Set("client-b", UIState{Mode: "queue"}); rev != 2 {
		t.Fatalf("第二个 rev 应为 2，实际 %d", rev)
	}
	s := u.Snapshot()
	if s.By != "client-b" || s.UI.Mode != "queue" {
		t.Fatalf("快照内容不对: %+v", s)
	}
	u2 := newUIStore(dir) // 模拟设备重启
	s2 := u2.Snapshot()
	if s2.Rev != 2 || s2.UI.Mode != "queue" || s2.By != "client-b" {
		t.Fatalf("重启后 UI 快照丢失: %+v", s2)
	}
	if rev := u2.Set("client-c", UIState{Mode: "search"}); rev != 3 {
		t.Fatalf("重启后 rev 应从 2 继续，实际 %d", rev)
	}
}

func TestEditQueueAndAdvance(t *testing.T) {
	songs := []Song{{Name: "A"}, {Name: "B"}, {Name: "C"}}
	p := &Player{state: State{Queue: songs, Index: 1, Playing: true, Song: &songs[1], AutoNext: true}}
	st, err := p.EditQueue("remove", 0)
	if err != nil {
		t.Fatalf("移除队列首项失败: %v", err)
	}
	if len(st.Queue) != 2 || st.Queue[0].Name != "B" || st.Index != 0 {
		t.Fatalf("移除后队列/索引不对: %+v", st)
	}
	if _, err := p.EditQueue("remove", 0); err == nil {
		t.Fatal("正在播放的那首应该不允许移除")
	}
	if idx, _, ok := p.ClaimAutoNext(); !ok || idx != 1 {
		t.Fatalf("原子领取下一首失败: idx=%d ok=%v", idx, ok)
	}
	if _, _, ok := p.ClaimAutoNext(); ok {
		t.Fatal("auto_next 不应被领取两次")
	}
	st, err = p.EditQueue("clear", 0)
	if err != nil {
		t.Fatalf("清空失败: %v", err)
	}
	if len(st.Queue) != 0 || st.Index != -1 || st.Song != nil || st.Playing {
		t.Fatalf("清空后状态不对: %+v", st)
	}
}
