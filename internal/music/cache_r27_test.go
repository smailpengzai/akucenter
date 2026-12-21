package music

import (
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// r27：scanExisting 必须同时做两件事——完整的旧缓存登记进 items（可秒命中、
// 也计入 cacheMaxFiles 淘汰名额），过期/半截的删掉（半截文件复用会让 GStreamer
// 读零空洞卡死无声）。以前完全不扫描，/dev/shm 里只涨不消。
func TestScanExisting(t *testing.T) {
	dir := t.TempDir()
	cm := &cacheManager{dir: dir, items: make(map[string]*cacheEntry)}

	write := func(key string, size int, done string, age time.Duration) string {
		p := filepath.Join(dir, key+".bin")
		if err := os.WriteFile(p, make([]byte, size), 0644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p+doneSuffix, []byte(done), 0644); err != nil {
			t.Fatal(err)
		}
		if age > 0 {
			old := time.Now().Add(-age)
			_ = os.Chtimes(p, old, old)
		}
		return p
	}

	good := write("good", 1024, "1024", 0)                                               // 完整且新鲜
	short := write("short", 1024, "2048", 0)                                             // .done 与字节数不符（半截）
	stale := write("stale", 1024, "1024", time.Duration(cacheTTLSeconds+60)*time.Second) // 过期
	orphan := filepath.Join(dir, "orphan"+doneSuffix)
	_ = os.WriteFile(orphan, []byte("1024"), 0644) // 没有 .bin 的孤儿 .done

	cm.scanExisting()

	e, ok := cm.items["good"]
	if !ok {
		t.Fatalf("完整缓存没被登记：items=%v", cm.items)
	}
	if !e.complete() {
		t.Fatal("登记的条目应当 complete()=true，否则 prepare 会再下载一遍")
	}
	if got, total := e.progress(); got != 1024 || total != 1024 {
		t.Fatalf("进度应预置为满值，得到 %d/%d", got, total)
	}
	if _, ok := cm.items["short"]; ok {
		t.Fatal("半截缓存不能登记")
	}
	if _, ok := cm.items["stale"]; ok {
		t.Fatal("过期缓存不能登记")
	}
	for _, p := range []string{short, stale, orphan} {
		if _, err := os.Stat(p); err == nil {
			t.Fatalf("应当删除 %s", p)
		}
	}
	if _, err := os.Stat(good); err != nil {
		t.Fatalf("完整缓存被误删：%v", err)
	}
}

// r28：items 里的「完成」条目如果指向已被外部删掉的文件，必须丢弃重下。
// 复用幽灵条目会让 waitDone 立即成功、GStreamer 打不开路径：
// 界面显示正在播放，设备却完全没声——比直接报错更难查。
func TestPrepareRejectsGhostEntry(t *testing.T) {
	dir := t.TempDir()
	cm := &cacheManager{dir: dir, items: make(map[string]*cacheEntry)}
	s := Song{ID: "ghost", Name: "Ghost Song", Source: "wy", Quality: "320k"}

	ghost := &cacheEntry{
		path: filepath.Join(dir, "ghost.bin"), size: 4096, written: 4096,
		readyCh: make(chan struct{}), doneCh: make(chan struct{}), failCh: make(chan struct{}),
		lastUse: time.Now(),
	}
	ghost.prog.Store(4096)
	ghost.total.Store(4096)
	ghost.ready()
	ghost.done() // 完成态，但文件从未落盘
	cm.items[songCacheKey(s)] = ghost

	e := cm.prepare(s, func(string) (*http.Response, error) {
		return nil, errors.New("test: 无网络")
	})
	if e == ghost {
		t.Fatal("幽灵条目被复用：会显示正在播放但没声音")
	}
	if cm.items[songCacheKey(s)] != e {
		t.Fatal("items 应替换成新条目")
	}
}
