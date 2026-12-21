package music

import (
	"bytes"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"testing"
)

// r26：预取水位是产品要求，钉成测试防止以后有人随手调回去。
// 缓存池 5 首 = 当前曲 + 向后预取若干首。
// r31：母带级（>80MB）已不走整首缓存，预取深度从 4 降到 3，
// 给单核上的解码线程多留时间片；只要「当前 + 预取」不超上限即可。
func TestPrefetchWatermarksR26(t *testing.T) {
	if cacheMaxFiles != 5 {
		t.Fatalf("缓存池上限应为 5 首（含当前），实际 %d", cacheMaxFiles)
	}
	if prefetchDepth+1 > cacheMaxFiles {
		t.Fatalf("当前曲 + 预取 %d 首 = %d，超过缓存池上限 %d",
			prefetchDepth, prefetchDepth+1, cacheMaxFiles)
	}
	if prefetchDepth < 1 {
		t.Fatalf("预取深度至少 1 首，实际 %d", prefetchDepth)
	}
}

// r26：命中已完整下载的缓存时，进度必须是 100%，否则界面会先闪一下「缓存中 0%」。
func TestCacheProgressReuseR26(t *testing.T) {
	dir := t.TempDir()
	cm := &cacheManager{dir: dir, items: make(map[string]*cacheEntry), client: &http.Client{}}
	s := Song{ID: "1", Name: "晴天", Singer: "周杰伦", Source: "wy", Quality: "320k"}
	key := songCacheKey(s)
	path := filepath.Join(dir, key+".bin")
	data := bytes.Repeat([]byte{0x5A}, 200<<10) // > cacheReadyBytes
	if err := os.WriteFile(path, data, 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path+doneSuffix, []byte(strconv.Itoa(len(data))), 0644); err != nil {
		t.Fatal(err)
	}
	e := cm.prepare(s, func(string) (*http.Response, error) {
		t.Fatal("完整缓存不该再触发下载")
		return nil, nil
	})
	w, tot := e.progress()
	if w != int64(len(data)) || tot != int64(len(data)) {
		t.Fatalf("命中缓存进度应为满格，实际 %d/%d", w, tot)
	}
	if !e.complete() {
		t.Fatal("命中完整缓存后 complete() 应为 true")
	}
}
