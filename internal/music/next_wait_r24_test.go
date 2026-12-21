// M21-r24 回归测试：播完等下一首时必须能自己收尾，缓存也不能把下一首挤掉。
package music

import "testing"

// r24 现场故障：控制端 ClaimAutoNext 领走 auto_next（AutoNext=false）却因为页面
// 在后台 / 音源全挂没送链接，设备停在 connecting + buffering，一点声音都没有，
// 界面还显示「缓存中」。这条判定必须认 buffering，而不是只看 AutoNext。
func TestShouldExpireNextWait(t *testing.T) {
	cases := []struct {
		name                    string
		autoNext, playing, buff bool
		elapsed                 float64
		want                    bool
	}{
		{"等链接超时", true, true, true, 0, true},
		{"已被控制端领走但仍没链接", false, true, true, 0, true},
		{"下一首真在放", true, true, false, 12.5, false},
		{"已停止", true, false, true, 0, false},
		{"有进度不打断", false, true, true, 3.2, false},
	}
	for _, c := range cases {
		if got := shouldExpireNextWait(c.autoNext, c.playing, c.buff, c.elapsed); got != c.want {
			t.Errorf("%s: 期望 %v，得到 %v", c.name, c.want, got)
		}
	}
}

// r24：下一首必须和当前曲一起受保护，否则 176MB 预算淘汰会把它删掉，
// 播完那一刻重新下载 → 中间几秒没声音。
func TestNextSongProtected(t *testing.T) {
	cm := &cacheManager{items: map[string]*cacheEntry{}}
	cm.setProtected("cur")
	cm.setNextProtected("next")

	if !cm.isProtected("cur") || !cm.isProtected("next") {
		t.Fatalf("当前曲 / 下一首都应受保护: cur=%v next=%v",
			cm.isProtected("cur"), cm.isProtected("next"))
	}
	if cm.isProtected("other") {
		t.Fatalf("其它曲不该受保护")
	}
	if cm.isProtected("") {
		t.Fatalf("空 key 不该算受保护")
	}

	// 受保护的条目不会被过期清理删掉，其余会被删。
	cm.mu.Lock()
	cm.items["cur"] = &cacheEntry{path: t.TempDir() + "/cur.bin", donePath: "x"}
	cm.items["next"] = &cacheEntry{path: t.TempDir() + "/next.bin", donePath: "x"}
	cm.items["other"] = &cacheEntry{path: t.TempDir() + "/other.bin", donePath: "x"}
	cm.mu.Unlock()

	cm.cleanup()

	cm.mu.Lock()
	_, hasCur := cm.items["cur"]
	_, hasNext := cm.items["next"]
	_, hasOther := cm.items["other"]
	cm.mu.Unlock()
	if !hasCur || !hasNext {
		t.Fatalf("受保护条目被淘汰了: cur=%v next=%v", hasCur, hasNext)
	}
	if hasOther {
		t.Fatalf("未受保护的条目应在过期清理里被淘汰")
	}
}
