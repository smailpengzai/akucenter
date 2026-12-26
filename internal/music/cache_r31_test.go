package music

import (
	"bytes"
	"io"
	"net/http"
	"os"
	"testing"
	"time"
)

// M22-r31：母带级单曲（>80MB）不做整首缓存。
// 现场这首 192kHz Drown 是 149MB：整首下完要 40s+，/dev/shm 塞不下几首，
// 超时回落 HTTP 后后台下载还在全速跑，和播放流抢同一条出口 —— 断音的来源。
func TestCacheHugeSkipR31(t *testing.T) {
	dir := t.TempDir()
	// r63：大曲默认走内存盘缓存；这里压小内存盘上限并去掉磁盘池，验证「两边都放不下才 huge」
	cm := &cacheManager{dir: dir, shmBigMax: cacheHugeBytes, items: make(map[string]*cacheEntry), client: &http.Client{}}
	s := Song{ID: "huge-1", Name: "Drown", Source: "wy", Quality: "master"}
	e := cm.prepare(s, func(string) (*http.Response, error) {
		return &http.Response{
			StatusCode:    200,
			ContentLength: cacheHugeBytes + 1,
			Body:          io.NopCloser(bytes.NewReader(nil)),
		}, nil
	})
	if err := e.waitDone(3 * time.Second); err == nil {
		t.Fatal("超过 cacheHugeBytes 的单曲应放弃整首缓存")
	}
	if !e.huge {
		t.Fatal("大文件条目没有标记 huge，预取会反复重试")
	}
	if _, err := os.Stat(e.path); !os.IsNotExist(err) {
		t.Fatalf("失败后不应留下预分配的空文件: %v", err)
	}
}

// M22-r31：abort 必须能掐断在途下载，否则回退流播后两边继续抢带宽。
func TestCacheAbortR31(t *testing.T) {
	dir := t.TempDir()
	cm := &cacheManager{dir: dir, items: make(map[string]*cacheEntry), client: &http.Client{}}
	pr, pw := io.Pipe()
	defer pw.Close()
	// Content-Length 合法（小于阈值）、内容永远读不完：模拟慢速大文件下载
	cm.prepare(Song{ID: "slow-1", Name: "slow", Source: "wy", Quality: "320k"},
		func(string) (*http.Response, error) {
			return &http.Response{
				StatusCode:    200,
				ContentLength: 20 << 20,
				Body:          pr,
			}, nil
		})
	// 等 download 把 pipe 挂上
	time.Sleep(80 * time.Millisecond)
	cm.mu.Lock()
	var target *cacheEntry
	for _, e := range cm.items {
		target = e
	}
	cm.mu.Unlock()
	if target == nil {
		t.Fatal("没有创建缓存条目")
	}
	pw.Write(bytes.Repeat([]byte{0x11}, 200<<10)) // 让下载真正开始
	go target.abort()
	select {
	case <-target.doneCh:
	case <-time.After(3 * time.Second):
		t.Fatal("abort 之后下载没有结束")
	}
	if target.err == nil {
		t.Fatal("abort 之后应带错误结束")
	}
	// 断言「不会被当成完整缓存复用」而不是「文件立刻消失」：
	// Windows 上 DeleteFile 在最后一个句柄（含杀毒扫描）释放前处于
	// delete-pending，目录项仍可见；真机 Linux 则是立即失效。
	if _, err := os.Stat(target.path + doneSuffix); !os.IsNotExist(err) {
		t.Fatalf("abort 后不应留下 .done 标记（会被误判成完整缓存）: %v", err)
	}
}
