package render

import "testing"

// r26：缓存期间状态胶囊要带百分比，让用户看出是在下载还是卡死了。
func TestMusicStatusCachePctR26(t *testing.T) {
	cases := []struct {
		name string
		v    MusicInfo
		want string
	}{
		{"有进度显示百分比", MusicInfo{Playing: true, Buffering: true, CachePct: 62}, "缓存中 62%"},
		{"进度未知只显示缓存中", MusicInfo{Playing: true, Buffering: true}, "缓存中"},
		{"刚起步 0% 不显示 0%%", MusicInfo{Playing: true, Buffering: true, CachePct: 0}, "缓存中"},
		{"99%% 仍是缓存中", MusicInfo{Playing: true, Buffering: true, CachePct: 99}, "缓存中 99%"},
		// r29：100% 也要带数字。下载完到首帧出声还有 1~3 秒，这几秒只显示「缓存中」
		// 会让人以为卡死了，而且正好是最容易被盯住看的一段。
		{"100%% 已下载完但仍未出声，显示 100%%", MusicInfo{Playing: true, Buffering: true, CachePct: 100}, "缓存中 100%"},
	}
	for _, c := range cases {
		if got, _ := musicStatus(c.v); got != c.want {
			t.Fatalf("%s: musicStatus=%q 期望 %q", c.name, got, c.want)
		}
	}
}

// r26：百分比按 10% 一档进 musicKey —— 每 1% 重建静态底图在单核 ARM 上是白烧
// CPU，但整整 10% 都不重建又会让屏幕看起来卡住了。
func TestMusicKeyCachePctBucketR26(t *testing.T) {
	r := &Renderer{}
	mk := func(pct int) string {
		r.SetMusic(MusicInfo{Name: "晴天", Playing: true, Status: "playing", Buffering: true, CachePct: pct})
		return r.musicKey()
	}
	if mk(62) != mk(69) {
		t.Fatal("同档（60~69）内不应重建底图")
	}
	if mk(62) == mk(72) {
		t.Fatal("跨档（62 → 72）必须重建底图，否则屏幕上的百分比不动")
	}
}
