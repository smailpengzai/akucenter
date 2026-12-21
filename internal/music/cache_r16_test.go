package music

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

// r16：完整性校验——预分配让半截文件大小也等于完整长度，不能只靠 Size 复用。
func TestCacheFileComplete(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "a.bin")
	done := path + doneSuffix

	// 造一个"完整大小"的文件（模拟 Truncate 预分配）
	data := make([]byte, 1024)
	if err := os.WriteFile(path, data, 0644); err != nil {
		t.Fatal(err)
	}

	// 无 .done → 不完整
	if cacheFileComplete(path, done, 1024) {
		t.Error("无 .done 标记却判定为完整")
	}

	// .done 记录的字节数与实际不符 → 不完整（半截文件场景）
	if err := os.WriteFile(done, []byte("512"), 0644); err != nil {
		t.Fatal(err)
	}
	if cacheFileComplete(path, done, 1024) {
		t.Error(".done 字节数不匹配却判定为完整")
	}

	// .done 记录匹配 → 完整
	if err := os.WriteFile(done, []byte("1024"), 0644); err != nil {
		t.Fatal(err)
	}
	if !cacheFileComplete(path, done, 1024) {
		t.Error(".done 匹配却判定为不完整")
	}
}

// r16：字节预算淘汰——保护当前播放曲，且不因文件数少就忽略字节超限。
func TestCleanupByteBudget(t *testing.T) {
	cm := &cacheManager{
		items: make(map[string]*cacheEntry),
	}
	dir := t.TempDir()
	// 造 4 个大条目，每个 60MB，总计 240MB > 176MB 预算
	now := time.Now()
	for i := 0; i < 4; i++ {
		key := string(rune('a' + i))
		p := filepath.Join(dir, key+".bin")
		e := &cacheEntry{
			path: p, donePath: p + doneSuffix, written: 60 << 20,
			readyCh: make(chan struct{}), doneCh: make(chan struct{}), failCh: make(chan struct{}),
			lastUse: now.Add(time.Duration(i) * time.Minute), // i 越大越新
		}
		e.ready()
		e.done()
		cm.items[key] = e
	}
	// 保护最新的那条 key=d（模拟当前播放曲）
	cm.protectKey = "d"
	cm.cleanup()

	if _, ok := cm.items["d"]; !ok {
		t.Error("当前播放曲被误淘汰")
	}
	var total int64
	for _, e := range cm.items {
		total += e.written
	}
	if total > cacheMaxBytes {
		t.Errorf("清理后仍超预算: total=%d > %d, items=%d", total, cacheMaxBytes, len(cm.items))
	}
	// 最旧的 a 应被淘汰
	if _, ok := cm.items["a"]; ok {
		t.Error("最旧的缓存应被淘汰")
	}
}
