package music

import (
	"os"
	"path/filepath"
	"testing"
)

// M22-r1：播放队列必须能跨重启恢复。
// 现场问题：升级安装后队列在内存里丢失，控制台的「上一首 / 下一首」点了没反应。
func TestQueuePersistRoundTrip(t *testing.T) {
	dir := t.TempDir()
	p := New(dir, "http://127.0.0.1:8090")
	p.mu.Lock()
	p.state.Queue = []Song{
		{ID: "1", Name: "第一首", Singer: "A", Source: "wy", URL: "https://x/1.flac", Lyric: "[00:00]歌词"},
		{ID: "2", Name: "第二首", Singer: "B", Source: "tx", Songmid: "abc"},
		{ID: "", Name: "", Singer: "空名应被丢弃"},
	}
	p.state.Index = 1
	q := append([]Song(nil), p.state.Queue...)
	p.mu.Unlock()
	p.writeQueueFile(q, 1)

	// 只存元数据：URL / 歌词不进文件（重启后本来也会失效）。
	b, err := os.ReadFile(filepath.Join(dir, "music_queue.json"))
	if err != nil {
		t.Fatalf("队列文件未生成: %v", err)
	}
	if len(b) == 0 {
		t.Fatal("队列文件是空的")
	}
	if s := string(b); contains(s, "x/1.flac") || contains(s, "[00:00]歌词") {
		t.Fatalf("队列文件不应包含 URL / 歌词: %s", s)
	}

	// 新进程（新 Player）启动后应恢复列表与下标。
	p2 := New(dir, "http://127.0.0.1:8090")
	p2.mu.Lock()
	q2, idx := p2.state.Queue, p2.state.Index
	p2.mu.Unlock()
	if len(q2) != 2 {
		t.Fatalf("应恢复 2 首（空名被丢弃），得到 %d 首: %+v", len(q2), q2)
	}
	if idx != 1 {
		t.Fatalf("应恢复下标 1，得到 %d", idx)
	}
	if q2[0].Name != "第一首" || q2[1].Songmid != "abc" {
		t.Fatalf("恢复内容不对: %+v", q2)
	}
	if q2[0].URL != "" || q2[0].Lyric != "" {
		t.Fatalf("恢复后不应带旧链接 / 歌词: %+v", q2[0])
	}
}

// 清空队列后重启，不能把老列表又翻出来。
func TestQueuePersistClear(t *testing.T) {
	dir := t.TempDir()
	p := New(dir, "http://127.0.0.1:8090")
	p.writeQueueFile([]Song{{ID: "1", Name: "旧歌", Source: "wy"}}, 0)
	p.writeQueueFile(nil, -1)

	p2 := New(dir, "http://127.0.0.1:8090")
	p2.mu.Lock()
	n := len(p2.state.Queue)
	p2.mu.Unlock()
	if n != 0 {
		t.Fatalf("清空后重启应为空队列，得到 %d 首", n)
	}
}

func contains(s, sub string) bool {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return true
		}
	}
	return false
}
