package music

import (
	"bytes"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

// zeroReader 产生全 0 字节流，用于测试大曲下载（不占内存）。
type zeroReader struct{}

func (zeroReader) Read(p []byte) (int, error) {
	for i := range p {
		p[i] = 0
	}
	return len(p), nil
}

// r61：超过 cacheHugeBytes 的大曲不再放弃缓存，而是写到磁盘大曲池（bigDir），
// 完整下载后写 .done；二次 prepare 命中复用。
func TestBigCacheDiskPoolR61(t *testing.T) {
	dir := t.TempDir()
	bigDir := filepath.Join(t.TempDir(), "cache-big")
	if err := os.MkdirAll(bigDir, 0755); err != nil {
		t.Fatal(err)
	}
	// r63：大曲默认优先写内存盘；这里把内存盘上限压到 cacheHugeBytes 以专门测磁盘池分支
	cm := &cacheManager{dir: dir, bigDir: bigDir, shmBigMax: cacheHugeBytes, items: make(map[string]*cacheEntry), client: &http.Client{}}
	s := Song{ID: "big-1", Name: "青衣", Singer: "可楼", Source: "wy", Quality: "master"}
	total := int64(cacheHugeBytes) + 1
	e := cm.prepare(s, func(string) (*http.Response, error) {
		return &http.Response{
			StatusCode:    200,
			ContentLength: total,
			Body:          io.NopCloser(io.LimitReader(zeroReader{}, total)),
		}, nil
	})
	cm.waitTotal(e, 3*time.Second)
	if e.failed() {
		t.Fatalf("大曲不应失败: %v", e.err)
	}
	if e.total.Load() != total {
		t.Fatalf("total=%d want %d", e.total.Load(), total)
	}
	if !e.big {
		t.Fatal("大曲应标记 big")
	}
	if !strings.HasPrefix(e.path, bigDir) {
		t.Fatalf("大曲应写到磁盘大曲池: %s", e.path)
	}
	if err := e.waitDone(20 * time.Second); err != nil {
		t.Fatalf("waitDone: %v", err)
	}
	st, err := os.Stat(e.path)
	if err != nil || st.Size() != total {
		t.Fatalf("大曲文件大小不对: %v %v", st, err)
	}
	if _, err := os.Stat(e.path + doneSuffix); err != nil {
		t.Fatal("下载完成应写 .done 标记")
	}
	e2 := cm.prepare(s, func(string) (*http.Response, error) {
		t.Fatal("完整缓存不该再触发下载")
		return nil, nil
	})
	if !e2.complete() || !e2.big || e2.path != e.path {
		t.Fatalf("二次命中不对: complete=%v big=%v path=%s", e2.complete(), e2.big, e2.path)
	}
}

// r61：没有磁盘池（bigDir 为空）时维持 r31 的旧行为：大曲放弃缓存并标 huge。
func TestBigCacheNoDiskPoolKeepsHugeR61(t *testing.T) {
	cm := &cacheManager{dir: t.TempDir(), shmBigMax: cacheHugeBytes, items: make(map[string]*cacheEntry), client: &http.Client{}}
	s := Song{ID: "big-nodisk", Name: "Drown", Source: "wy", Quality: "master"}
	e := cm.prepare(s, func(string) (*http.Response, error) {
		return &http.Response{
			StatusCode:    200,
			ContentLength: cacheHugeBytes + 1,
			Body:          io.NopCloser(bytes.NewReader(nil)),
		}, nil
	})
	if err := e.waitDone(3 * time.Second); err == nil {
		t.Fatal("无磁盘池时大曲应放弃缓存")
	}
	if !e.huge {
		t.Fatal("无磁盘池时大曲应标记 huge")
	}
}

func readAllBody(t *testing.T, res *http.Response) []byte {
	t.Helper()
	defer res.Body.Close()
	b, err := io.ReadAll(res.Body)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// r61：serveEntry 支持 200 整段、206 单段 Range、越界 416、HEAD。
func TestServeEntryRangeR61(t *testing.T) {
	dir := t.TempDir()
	data := make([]byte, 300<<10)
	for i := range data {
		data[i] = byte(i * 7)
	}
	p := filepath.Join(dir, "x.bin")
	if err := os.WriteFile(p, data, 0644); err != nil {
		t.Fatal(err)
	}
	e := &cacheEntry{
		path: p, donePath: p + doneSuffix, size: int64(len(data)), written: int64(len(data)),
		readyCh: make(chan struct{}), doneCh: make(chan struct{}), failCh: make(chan struct{}),
	}
	e.prog.Store(int64(len(data)))
	e.total.Store(int64(len(data)))
	e.ready()
	e.done()
	cm := &cacheManager{items: make(map[string]*cacheEntry)}

	// 整段 200
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/api/music/stream", nil)
	if !cm.serveEntry(rec, req, e) {
		t.Fatal("serveEntry 应能服务完整条目")
	}
	res := rec.Result()
	if res.StatusCode != http.StatusOK {
		t.Fatalf("整段状态码=%d", res.StatusCode)
	}
	if res.Header.Get("Content-Length") != strconv.Itoa(len(data)) {
		t.Fatalf("Content-Length=%q", res.Header.Get("Content-Length"))
	}
	if !bytes.Equal(readAllBody(t, res), data) {
		t.Fatal("整段内容不一致")
	}

	// 单段 Range 206
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodGet, "/api/music/stream", nil)
	req.Header.Set("Range", "bytes=100-199")
	if !cm.serveEntry(rec, req, e) {
		t.Fatal("serveEntry Range 返回 false")
	}
	res = rec.Result()
	if res.StatusCode != http.StatusPartialContent {
		t.Fatalf("Range 状态码=%d", res.StatusCode)
	}
	if got, want := res.Header.Get("Content-Range"), fmt.Sprintf("bytes 100-199/%d", len(data)); got != want {
		t.Fatalf("Content-Range=%q want %q", got, want)
	}
	if !bytes.Equal(readAllBody(t, res), data[100:200]) {
		t.Fatal("Range 内容不一致")
	}

	// 开区间 bytes=1024-
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodGet, "/api/music/stream", nil)
	req.Header.Set("Range", "bytes=1024-")
	cm.serveEntry(rec, req, e)
	res = rec.Result()
	if res.StatusCode != http.StatusPartialContent || len(readAllBody(t, res)) != len(data)-1024 {
		t.Fatal("开区间 Range 返回不对")
	}

	// 越界 416
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodGet, "/api/music/stream", nil)
	req.Header.Set("Range", "bytes=999999-")
	cm.serveEntry(rec, req, e)
	res = rec.Result()
	if res.StatusCode != http.StatusRequestedRangeNotSatisfiable {
		t.Fatalf("越界 Range 应回 416，得到 %d", res.StatusCode)
	}

	// HEAD 无 body
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodHead, "/api/music/stream", nil)
	cm.serveEntry(rec, req, e)
	res = rec.Result()
	if res.StatusCode != http.StatusOK || rec.Body.Len() != 0 {
		t.Fatalf("HEAD 返回不对: code=%d body=%d", res.StatusCode, rec.Body.Len())
	}
	if res.Header.Get("Content-Length") != strconv.Itoa(len(data)) {
		t.Fatalf("HEAD Content-Length=%q", res.Header.Get("Content-Length"))
	}
}

// r61：渐进缓存——下载线程还在写文件时，serveEntry 要边等边读，直到读满总长。
func TestServeEntryWaitsForWriterR61(t *testing.T) {
	dir := t.TempDir()
	data := make([]byte, 300<<10)
	for i := range data {
		data[i] = byte(i*13 + 5)
	}
	p := filepath.Join(dir, "grow.bin")
	f, err := os.Create(p)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.Truncate(int64(len(data))); err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteAt(data[:100<<10], 0); err != nil {
		t.Fatal(err)
	}
	f.Close()

	e := &cacheEntry{
		path: p, donePath: p + doneSuffix, size: int64(len(data)),
		readyCh: make(chan struct{}), doneCh: make(chan struct{}), failCh: make(chan struct{}),
	}
	e.prog.Store(100 << 10) // 只写了 100KB，模拟下载中
	e.total.Store(int64(len(data)))

	go func() {
		time.Sleep(120 * time.Millisecond)
		for _, off := range []int64{100 << 10, 200 << 10} {
			ef, _ := os.OpenFile(p, os.O_RDWR, 0644)
			n := int64(100 << 10)
			if off+n > int64(len(data)) {
				n = int64(len(data)) - off
			}
			_, _ = ef.WriteAt(data[off:off+n], off)
			ef.Close()
			e.prog.Store(off + n)
			time.Sleep(80 * time.Millisecond)
		}
		e.done()
	}()

	cm := &cacheManager{}
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/api/music/stream", nil)
	if !cm.serveEntry(rec, req, e) {
		t.Fatal("serveEntry 应能渐进服务")
	}
	if !bytes.Equal(rec.Body.Bytes(), data) {
		t.Fatalf("渐进读取内容不一致: got %d bytes want %d", rec.Body.Len(), len(data))
	}
}

// r61：cleanup 分池 —— 大曲池最多 2 首；小曲池仍 176MB；总文件数 ≤5。
func TestCleanupSplitPoolsR61(t *testing.T) {
	mk := func(key string, size int64, big bool, age time.Duration) *cacheEntry {
		p := filepath.Join(t.TempDir(), key+".bin")
		e := &cacheEntry{
			path: p, donePath: p + doneSuffix, written: size, big: big, diskBig: big,
			lastUse: time.Now().Add(-age),
			readyCh: make(chan struct{}), doneCh: make(chan struct{}), failCh: make(chan struct{}),
		}
		e.ready()
		e.done()
		return e
	}

	// 3 个大曲各 150MB：应淘汰最旧的一个（大曲池上限 2 首）
	cm := &cacheManager{items: make(map[string]*cacheEntry)}
	cm.items["b1"] = mk("b1", 150<<20, true, 30*time.Minute)
	cm.items["b2"] = mk("b2", 150<<20, true, 20*time.Minute)
	cm.items["b3"] = mk("b3", 150<<20, true, 10*time.Minute)
	cm.cleanup()
	if _, ok := cm.items["b1"]; ok {
		t.Fatal("最旧的大曲应被大曲池上限淘汰")
	}
	if len(cm.items) != 2 {
		t.Fatalf("大曲池应只剩 2 首，实际 %d", len(cm.items))
	}

	// 2 个大曲 + 4 个小曲（各 20MB）：总文件数 6 > 5，淘汰最旧的小曲
	cm = &cacheManager{items: make(map[string]*cacheEntry)}
	cm.items["B1"] = mk("B1", 150<<20, true, 4*time.Minute)
	cm.items["B2"] = mk("B2", 150<<20, true, 4*time.Minute)
	for i := 0; i < 4; i++ {
		k := fmt.Sprintf("s%d", i)
		cm.items[k] = mk(k, 20<<20, false, time.Duration(9-i)*time.Minute)
	}
	cm.cleanup()
	if len(cm.items) != cacheMaxFiles {
		t.Fatalf("总文件数应压到 %d，实际 %d", cacheMaxFiles, len(cm.items))
	}
	if _, ok := cm.items["s0"]; ok {
		t.Fatal("最旧的小曲应被淘汰")
	}
	if _, ok := cm.items["B1"]; !ok {
		t.Fatal("大曲不该被小曲挤掉")
	}
	// 小曲池预算：4 个 60MB 小曲 → 淘汰到 ≤176MB
	cm = &cacheManager{items: make(map[string]*cacheEntry)}
	for i := 0; i < 4; i++ {
		k := fmt.Sprintf("m%d", i)
		cm.items[k] = mk(k, 60<<20, false, time.Duration(4-i)*time.Minute)
	}
	cm.cleanup()
	var shm int64
	for _, e := range cm.items {
		shm += e.written
	}
	if shm > cacheMaxBytes {
		t.Fatalf("小曲池超预算: %d > %d", shm, cacheMaxBytes)
	}
}

func TestParseByteRangeR61(t *testing.T) {
	cases := []struct {
		in    string
		total int64
		start int64
		end   int64
		ok    bool
		bad   bool
	}{
		{"bytes=0-", 100, 0, 99, true, false},
		{"bytes=0-0", 100, 0, 0, true, false},
		{"bytes=10-19", 100, 10, 19, true, false},
		{"bytes=90-999", 100, 90, 99, true, false},
		{"bytes=-10", 100, 90, 99, true, false},
		{"bytes=-999", 100, 0, 99, true, false},
		{"bytes=100-", 100, 0, 0, false, true},
		{"bytes=0-1,5-6", 100, 0, 0, false, false},
		{"items=0-9", 100, 0, 0, false, false},
	}
	for _, c := range cases {
		s, e, ok, bad := parseByteRange(c.in, c.total)
		if ok != c.ok || bad != c.bad || (ok && (s != c.start || e != c.end)) {
			t.Errorf("parseByteRange(%q,%d) = (%d,%d,%v,%v), want (%d,%d,%v,%v)",
				c.in, c.total, s, e, ok, bad, c.start, c.end, c.ok, c.bad)
		}
	}
}
