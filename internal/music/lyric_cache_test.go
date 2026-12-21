package music

import "testing"

// M22-r13：歌词缓存的键与命中/负缓存行为。
func TestLyricCache(t *testing.T) {
	// 有 ID 时以 ID 为键：同一首歌从队列、收藏、搜索点进来都命中同一条
	k1 := lyricCacheKey("netease", "186016", "晴天", "周杰伦")
	k2 := lyricCacheKey("netease", "186016", "", "")
	if k1 != k2 {
		t.Fatalf("同一 id 应得到同一个键: %q vs %q", k1, k2)
	}
	// 没有 ID 时退化为歌名+歌手，大小写不敏感
	if lyricCacheKey("qq", "", "Hello", "Adele") != lyricCacheKey("qq", "", "hello", "adele") {
		t.Fatal("无 id 时应按歌名+歌手归一化")
	}

	lyricCachePut(k1, "[00:01.00]故事的小黄花", "")
	if txt, _, ok := lyricCacheGet(k1); !ok || txt == "" {
		t.Fatalf("应命中缓存, ok=%v txt=%q", ok, txt)
	}

	// 负缓存（确实没歌词）也要记住，避免每次切到纯音乐都跑完整条取词链路
	miss := lyricCacheKey("netease", "999999999", "", "")
	lyricCachePut(miss, "", "")
	if txt, _, ok := lyricCacheGet(miss); !ok || txt != "" {
		t.Fatalf("负缓存应命中且内容为空, ok=%v txt=%q", ok, txt)
	}
}

// 缓存条数上限：超过上限时淘汰最旧的一条，不会无限增长。
func TestLyricCacheEviction(t *testing.T) {
	lyricMu.Lock()
	lyricStoreMap = map[string]lyricEntry{}
	lyricMu.Unlock()
	for i := 0; i < lyricCacheMax+10; i++ {
		lyricCachePut(lyricCacheKey("netease", string(rune('a'+i%26))+itoa(i), "", ""), "[00:01.00]x", "")
	}
	lyricMu.Lock()
	n := len(lyricStoreMap)
	lyricMu.Unlock()
	if n > lyricCacheMax {
		t.Fatalf("缓存条数应受限，实际 %d > %d", n, lyricCacheMax)
	}
}

func itoa(i int) string {
	if i == 0 {
		return "0"
	}
	var b []byte
	for i > 0 {
		b = append([]byte{byte('0' + i%10)}, b...)
		i /= 10
	}
	return string(b)
}
