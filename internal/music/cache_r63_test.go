package music

import (
	"bytes"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"
)

// r63：大曲（>80MB）优先写内存盘 /dev/shm；完整下载后可复用，不落 cache-big。
func TestBigCacheMemoryPoolR63(t *testing.T) {
	dir := t.TempDir()
	bigDir := dir + "-big"
	if err := os.MkdirAll(bigDir, 0755); err != nil {
		t.Fatal(err)
	}
	cm := &cacheManager{dir: dir, bigDir: bigDir, items: make(map[string]*cacheEntry), client: &http.Client{}}
	s := Song{ID: "big-mem", Name: "大曲内存", Singer: "测试", Source: "wy", Quality: "master"}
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
	if !e.big || e.diskBig {
		t.Fatalf("大曲应走内存盘: big=%v diskBig=%v", e.big, e.diskBig)
	}
	if !strings.HasPrefix(e.path, dir) || strings.HasPrefix(e.path, bigDir) {
		t.Fatalf("大曲文件应在内存盘目录: %s", e.path)
	}
	if err := e.waitDone(20 * time.Second); err != nil {
		t.Fatalf("waitDone: %v", err)
	}
	st, err := os.Stat(e.path)
	if err != nil || st.Size() != total {
		t.Fatalf("内存大曲大小不对: %v %v", st, err)
	}
	if _, err := os.Stat(e.path + doneSuffix); err != nil {
		t.Fatal("应写 .done 标记")
	}
	e2 := cm.prepare(s, func(string) (*http.Response, error) {
		t.Fatal("完整缓存不该再下载")
		return nil, nil
	})
	if !e2.complete() || e2.path != e.path {
		t.Fatalf("二次应命中内存缓存: complete=%v path=%s", e2.complete(), e2.path)
	}
}

// r63：下载中途连接被上游掐断时应从已写字节 Range 续传，而不是整首失败。
func TestDownloadResumeR63(t *testing.T) {
	data := make([]byte, 512<<10)
	for i := range data {
		data[i] = byte(i*31 + 7)
	}
	var calls int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		if rng := r.Header.Get("Range"); rng != "" {
			from, err := strconv.Atoi(strings.TrimSuffix(strings.TrimPrefix(rng, "bytes="), "-"))
			if err != nil || from < 0 || from >= len(data) {
				w.WriteHeader(http.StatusRequestedRangeNotSatisfiable)
				return
			}
			w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", from, len(data)-1, len(data)))
			w.Header().Set("Content-Length", strconv.Itoa(len(data)-from))
			w.WriteHeader(http.StatusPartialContent)
			_, _ = w.Write(data[from:])
			return
		}
		// 首次：声称完整长度，只发前 200KB 就中断连接
		w.Header().Set("Content-Length", strconv.Itoa(len(data)))
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(data[:200<<10])
		if f, ok := w.(http.Flusher); ok {
			f.Flush()
		}
		panic(http.ErrAbortHandler)
	}))
	defer srv.Close()

	cm := &cacheManager{dir: t.TempDir(), items: make(map[string]*cacheEntry), client: &http.Client{}}
	s := Song{ID: "resume-1", Name: "续传测试", Source: "wy", Quality: "flac", URL: srv.URL + "/a.flac"}
	e := cm.prepare(s, cm.fetchAudio)
	if err := e.waitDone(20 * time.Second); err != nil {
		t.Fatalf("断流后应自动续传完成: %v", err)
	}
	got, err := os.ReadFile(e.path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, data) {
		t.Fatalf("续传内容不一致: got %d bytes want %d", len(got), len(data))
	}
	if calls < 2 {
		t.Fatalf("应至少发起首次+续传两次请求，实际 %d", calls)
	}
}
