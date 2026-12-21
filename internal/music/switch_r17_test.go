package music

import (
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

// r17：ALSA 的 RUNNING 必须属于当前播放进程，旧进程残留的 RUNNING 不能当出声。
func TestAlsaRunningForPID(t *testing.T) {
	const running = "state: RUNNING\nowner_pid   : 32673\ntrigger_time: 1.0\n"
	const prepared = "state: PREPARED\nowner_pid   : 32673\n"
	if !alsaRunningForPID(running, 32673) {
		t.Fatal("本进程 RUNNING 应判为出声")
	}
	if alsaRunningForPID(running, 9999) {
		t.Fatal("旧进程的 RUNNING 不能算新进程出声")
	}
	if alsaRunningForPID(prepared, 32673) {
		t.Fatal("PREPARED 不能算出声")
	}
	if !alsaRunningForPID("state: RUNNING\n", 32673) {
		t.Fatal("老内核无 owner_pid 时应退化为只看 state")
	}
	if alsaOwnerPID(running) != 32673 {
		t.Fatalf("owner_pid 解析错误: %d", alsaOwnerPID(running))
	}
}

// r17：Kill 旧进程后要等声卡真的释放，否则新进程抢设备会启动失败（切歌无声）。
func TestWaitAudioReleased(t *testing.T) {
	old := alsaStatusPath
	defer func() { alsaStatusPath = old }()
	path := filepath.Join(t.TempDir(), "status")
	alsaStatusPath = path

	// 旧进程仍占着 RUNNING → 阻塞，直到状态文件变成 closed。
	if err := os.WriteFile(path, []byte("state: RUNNING\nowner_pid   : 111\n"), 0644); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		time.Sleep(80 * time.Millisecond)
		_ = os.WriteFile(path, []byte("closed\n"), 0644)
	}()
	start := time.Now()
	waitAudioReleased(111, 2*time.Second)
	wg.Wait()
	if d := time.Since(start); d < 60*time.Millisecond || d > 1500*time.Millisecond {
		t.Fatalf("应等到声卡释放再返回，实际耗时 %v", d)
	}

	// owner 已经换成别的进程 → 立即返回，不必等状态关闭。
	_ = os.WriteFile(path, []byte("state: RUNNING\nowner_pid   : 222\n"), 0644)
	start = time.Now()
	waitAudioReleased(111, 2*time.Second)
	if time.Since(start) > 300*time.Millisecond {
		t.Fatal("owner 已变更时应立即返回")
	}
}

// 人为卡住缓存下载，验证 Play 在下载完成之前就把状态切到目标曲并冻结时间。
type blockingTransport struct {
	release chan struct{}
	once    sync.Once
}

func (bt *blockingTransport) RoundTrip(*http.Request) (*http.Response, error) {
	<-bt.release
	return nil, errors.New("测试释放")
}

func TestPlaySwitchesStateBeforeCacheDone(t *testing.T) {
	tr := &blockingTransport{release: make(chan struct{})}
	p := New(t.TempDir(), "")
	p.cache.dir = t.TempDir()
	p.cache.client = &http.Client{Transport: tr}

	song := Song{ID: "next-song", Name: "下一首", Source: "wy", Quality: "320k", URL: "http://example.com/a.mp3"}
	ret := make(chan error, 1)
	go func() { ret <- p.Play(song, []Song{song}, 0) }()
	defer tr.once.Do(func() { close(tr.release) })

	deadline := time.Now().Add(3 * time.Second)
	for {
		st := p.State()
		if st.Song != nil && st.Song.ID == song.ID && st.Buffering {
			if st.Status != "connecting" || !st.Playing {
				t.Fatalf("缓存期间状态错误: %+v", st)
			}
			if st.Elapsed != 0 {
				t.Fatalf("缓存期间时间必须冻结在 0，实际 %v", st.Elapsed)
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("下载未完成时状态没有提前切到目标曲")
		}
		time.Sleep(20 * time.Millisecond)
	}

	tr.once.Do(func() { close(tr.release) })
	<-ret // 测试环境没有 gst-play，起播失败属预期，只要状态切换正确即可
}
