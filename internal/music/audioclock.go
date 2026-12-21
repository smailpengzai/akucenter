package music

import (
	"os"
	"strconv"
	"strings"
	"sync"
	"time"
)

// 用声卡真实播放位置做时间轴（M23-r44）。
//
// 现象：歌词总比喇叭里听到的早半拍，越快的歌越明显；进度条也一样。
//
// 原因有两层，而且正好互相抵消一部分，所以看起来「有时准有时不准」：
//  1. Go 的 elapsed 是「从声卡进入 RUNNING 起算的墙钟」，可那一刻 alsasink
//     的缓冲已经是满的（AUKU_BUFFER_MS 400ms），解码位置领先出声一个缓冲深度；
//  2. 但起表时机是 syncPlayback 每 200ms 轮询一次 audible() 才定的，实测比
//     真正的第一帧晚 0.4~0.5 秒 —— 恰好把 1) 的领先又抹回去。
//
// 真机采样（晴天，48000Hz）：
//
//	elapsed=15.25s  hw_ptr=16.06s  delay=0.37s  → 耳朵在 15.69s，进度落后 0.44s
//
// 两个误差都是「猜」出来的，改一个另一个就露头。所以不再猜：ALSA 的 hw_ptr
// 就是 DMA 已经播出去的帧数，除以采样率就是「耳朵正在听的位置」，与起表时机、
// 缓冲深度都无关。播放起点（seek 目标）加上它即为本曲真实进度：
//
//	elapsed = basePos + hw_ptr / rate
//
// 只在 state=RUNNING、owner_pid 与当前播放进程一致时才采用；xrun 或重开声卡
// 会让 hw_ptr 归零，那种「位置大幅倒退」的异常值由 acceptHeardLocked 丢掉，
// 退回墙钟推算。
// 非 ALSA 环境（PC 开发 / USB 声卡 / fakesink）读不到，行为与旧版一致。
// alsaPosTTL 是读取结果的复用时长：250ms 足够跟上位置变化，
// 又比每帧（16ms）读两次 procfs 省得多。
const alsaPosTTL = 250 * time.Millisecond

// 抽成变量便于单测注入假的 procfs 内容。
var (
	alsaLeadStatusPath = "/proc/asound/card0/pcm0p/sub0/status"
	alsaLeadHwPath     = "/proc/asound/card0/pcm0p/sub0/hw_params"
)

type alsaPosState struct {
	mu     sync.Mutex
	at     time.Time
	pid    int
	frames int64
	rate   int
	ok     bool
}

var alsaPos alsaPosState

// alsaPlayed 返回当前播放进程「已经播出去的帧数」与采样率。
func alsaPlayed(pid int) (frames int64, rate int, ok bool) {
	now := time.Now()
	alsaPos.mu.Lock()
	if alsaPos.pid == pid && now.Sub(alsaPos.at) < alsaPosTTL {
		f, r, o := alsaPos.frames, alsaPos.rate, alsaPos.ok
		alsaPos.mu.Unlock()
		return f, r, o
	}
	alsaPos.mu.Unlock()

	f, r, o := readAlsaPlayed(pid)

	alsaPos.mu.Lock()
	alsaPos.pid, alsaPos.at, alsaPos.frames, alsaPos.rate, alsaPos.ok = pid, now, f, r, o
	alsaPos.mu.Unlock()
	return f, r, o
}

// resetAlsaPos 在切歌/停止时清缓存，避免把上一首的帧数算到新歌头上。
func resetAlsaPos() {
	alsaPos.mu.Lock()
	alsaPos.pid, alsaPos.at, alsaPos.frames, alsaPos.rate, alsaPos.ok = 0, time.Time{}, 0, 0, false
	alsaPos.mu.Unlock()
}

func readAlsaPlayed(pid int) (int64, int, bool) {
	b, err := os.ReadFile(alsaLeadStatusPath)
	if err != nil {
		return 0, 0, false
	}
	status := string(b)
	if !strings.Contains(status, "state: RUNNING") || !alsaRunningForPID(status, pid) {
		return 0, 0, false
	}
	frames, ok := alsaStatusInt(status, "hw_ptr")
	if !ok || frames <= 0 {
		return 0, 0, false
	}
	rate := alsaRate()
	if rate <= 0 {
		return 0, 0, false
	}
	return int64(frames), rate, true
}

// alsaStatusInt 解析 ALSA status 里的 "hw_ptr      : 562960" 这类整数行。
func alsaStatusInt(status, key string) (int, bool) {
	for _, line := range strings.Split(status, "\n") {
		f := strings.Fields(line)
		// 形如：hw_ptr      : 562960 → Fields = [hw_ptr, :, 562960]
		if len(f) >= 3 && f[0] == key {
			n, err := strconv.Atoi(f[len(f)-1])
			return n, err == nil
		}
	}
	return 0, false
}

var alsaRateCache struct {
	mu   sync.Mutex
	at   time.Time
	rate int
}

// alsaRate 读硬件采样率。真机上 44.1k 的源会被 plug 层重采样到 48k，
// 所以必须用 hw_params 里的 rate，不能用音源声明的采样率。
// 一首歌播完之前不会变，缓存 3 秒足够。
func alsaRate() int {
	now := time.Now()
	alsaRateCache.mu.Lock()
	if alsaRateCache.rate > 0 && now.Sub(alsaRateCache.at) < 3*time.Second {
		r := alsaRateCache.rate
		alsaRateCache.mu.Unlock()
		return r
	}
	alsaRateCache.mu.Unlock()

	rate := 0
	if b, err := os.ReadFile(alsaLeadHwPath); err == nil {
		// 形如：rate: 48000 (48000/1)
		for _, line := range strings.Split(string(b), "\n") {
			if !strings.HasPrefix(line, "rate:") {
				continue
			}
			v := strings.TrimSpace(strings.TrimPrefix(line, "rate:"))
			if i := strings.IndexAny(v, " ("); i > 0 {
				v = v[:i]
			}
			if n, err := strconv.Atoi(v); err == nil {
				rate = n
			}
			break
		}
	}
	alsaRateCache.mu.Lock()
	alsaRateCache.at, alsaRateCache.rate = now, rate
	alsaRateCache.mu.Unlock()
	return rate
}
