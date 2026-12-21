package voice

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

// r48：现场「三国恋」的三条候选（原版 / DJ版 / 2022版）。
func pickList() []Song {
	return []Song{
		{Name: "三国恋", Singer: "Tank吕建忠", URL: "http://127.0.0.1/1.mp3"},
		{Name: "三国恋 (DJ版)", Singer: "Tank吕建忠", URL: "http://127.0.0.1/2.mp3"},
		{Name: "三国恋 (2022)", Singer: "Tank吕建忠", URL: "http://127.0.0.1/3.mp3"},
	}
}

func TestMatchRecentPick(t *testing.T) {
	list := pickList()
	cases := []struct {
		in  string
		idx int
		ok  bool
	}{
		{"我想听原版的", 0, true}, // 现场那句话
		{"原版", 0, true},
		{"我想听DJ版的", 1, true},
		{"DJ版的三国恋", 1, true},
		{"我想听Live版", -1, false}, // 这批里没有 Live
		{"第一首", 0, true},
		{"第二首吧", 1, true},
		{"第三首", 2, true},
		{"最后一个", 2, true},
		{"就这个", 0, true},
		{"我想听Tank的", 0, true},
		{"播放周杰伦的晴天", -1, false}, // 新歌名不能被旧候选顶掉
		{"跟我讲个故事吧", -1, false},  // 闲聊不能误触发
		{"最后", -1, false},       // 单独「最后」是闲聊，不是选歌
		{"", -1, false},
	}
	for _, c := range cases {
		idx, label, ok := matchRecentPick(list, c.in)
		if ok != c.ok || (c.ok && idx != c.idx) {
			t.Errorf("%q → idx=%d label=%q ok=%v，期望 idx=%d ok=%v",
				c.in, idx, label, ok, c.idx, c.ok)
		}
	}
}

// 端到端：确认语必须真的 POST 到 /api/music/play，而不是只留一行字幕。
func TestPickRecentPlays(t *testing.T) {
	var mu sync.Mutex
	var body map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/music/play" {
			w.Write([]byte(`{"ok":true}`))
			return
		}
		var got map[string]any
		_ = json.NewDecoder(r.Body).Decode(&got)
		mu.Lock()
		body = got
		mu.Unlock()
		w.Write([]byte(`{"ok":true}`))
	}))
	defer srv.Close()

	api := NewAPI(srv.URL)
	api.RememberSearch(pickList())
	tk := NewTools(api)
	tk.searchFn = fakeSearch("晴天") // 正常点歌路径，不应被调用

	out, ok := tk.Exec("我想听原版的")
	if !ok {
		t.Fatal("确认语没有被本地接管")
	}
	if !out.LocalOnly || out.After == nil {
		t.Fatalf("必须本地接管并真的执行播放：%+v", out)
	}
	if !strings.Contains(out.Say, "三国恋") {
		t.Fatalf("Say=%q", out.Say)
	}
	out.After()

	mu.Lock()
	defer mu.Unlock()
	if body == nil {
		t.Fatal("没有发出播放请求 —— 这正是现场「确认了却没播放」")
	}
	if body["single"] != true {
		t.Errorf("单曲模式 single=%v", body["single"])
	}
	song, _ := body["song"].(map[string]any)
	if song == nil || song["name"] != "三国恋" {
		t.Errorf("播放的歌不对：%v", song)
	}
}

// 候选还在时，用户报了一个新歌名，必须走正常点歌而不是播旧候选。
func TestPickRecentDoesNotHijackNewSong(t *testing.T) {
	api := NewAPI("http://127.0.0.1:1")
	api.RememberSearch(pickList())
	tk := NewTools(api)
	tk.searchFn = fakeSearch("晴天")

	out, ok := tk.Exec("播放晴天")
	if !ok {
		t.Fatal("新歌名应当照常点歌")
	}
	if !strings.Contains(out.Say, "晴天") || strings.Contains(out.Say, "三国恋") {
		t.Fatalf("播错了歌：Say=%q", out.Say)
	}
}

// 候选过期后不能再用「就这个」放出一首半小时前的歌。
func TestRecentPickExpires(t *testing.T) {
	api := NewAPI("http://127.0.0.1:1")
	api.RememberSearch(pickList())
	api.mu.Lock()
	api.lastSearAt = time.Now().Add(-time.Hour)
	api.mu.Unlock()
	tk := NewTools(api)
	tk.searchFn = fakeSearch("晴天")

	if o, ok := tk.pickRecent("我想听原版的"); ok {
		t.Fatalf("过期候选不该命中：%v", o.Say)
	}
	if _, at := api.RecentSearch(); time.Since(at) < recentPickTTL {
		t.Fatal("时间戳没生效")
	}
}

// r48：扩搜关键词要能剥掉版本标记、取到歌手的短别名。
// 「三国恋 tank」正是带出那条 4.47MB 完整音频的关键词。
func TestRetryKeywordAndBaseName(t *testing.T) {
	list := pickList()
	if got := baseSongName(list); got != "三国恋" {
		t.Fatalf("baseSongName=%q want 三国恋", got)
	}
	if got := retryKeyword("三国恋", "Tank吕建忠"); got != "三国恋 tank" {
		t.Fatalf("retryKeyword=%q want 三国恋 tank", got)
	}
	if got := retryKeyword("晴天", "周杰伦"); got != "晴天 周杰伦" {
		t.Fatalf("retryKeyword=%q", got)
	}
	if got := retryKeyword("", "周杰伦"); got != "" {
		t.Fatalf("空歌名不该扩搜: %q", got)
	}
}
