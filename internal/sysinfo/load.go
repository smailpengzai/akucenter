package sysinfo

import (
	"bufio"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Load 是时钟页「广州」后面那两行 CPU / 内存读数。
// 只读 /proc，不 fork 外部命令，不引入常驻采集线程。
type Load struct {
	Available  bool    `json:"available"` // 非 Linux（本机预览）为 false，屏幕显示「--」
	CPUReady   bool    `json:"cpu_ready"` // 采样不足时为 false
	CPUPercent float64 `json:"cpu_percent"`
	CPULoad1   float64 `json:"load1"`
	MemUsedMB  float64 `json:"mem_used_mb"`
	MemTotalMB float64 `json:"mem_total_mb"`
	MemPercent float64 `json:"mem_percent"`
}

type cpuTicks struct{ total, idle uint64 }

var (
	loadMu    sync.Mutex
	lastTicks cpuTicks
	lastAt    time.Time
	hasTicks  bool
	// r31：最近一次「有效区间」（≥2 秒）算出的占用。
	// 多端轮询时窗口经常不足 2 秒，这时复用它，而不是原地 sleep 400ms。
	lastCPU   float64
	lastReady bool
)

// 进程启动时采一次基线，这样第一次 30 秒区间就有参照。
func init() {
	if t, err := readCPUTicks(); err == nil {
		lastTicks, lastAt, hasTicks = t, time.Now(), true
	}
}

func readCPUTicks() (cpuTicks, error) {
	f, err := os.Open("/proc/stat")
	if err != nil {
		return cpuTicks{}, err
	}
	defer f.Close()
	line, err := bufio.NewReader(f).ReadString('\n')
	if err != nil {
		return cpuTicks{}, err
	}
	fs := strings.Fields(line)
	if len(fs) < 5 || fs[0] != "cpu" {
		return cpuTicks{}, os.ErrInvalid
	}
	var t cpuTicks
	for i, v := range fs[1:] {
		n, e := strconv.ParseUint(v, 10, 64)
		if e != nil {
			continue
		}
		t.total += n
		// user nice system idle iowait ... → 下标 3/4 为 idle 与 iowait
		if i == 3 || i == 4 {
			t.idle += n
		}
	}
	if t.total == 0 {
		return cpuTicks{}, os.ErrInvalid
	}
	return t, nil
}

func cpuUsage(a, b cpuTicks) (float64, bool) {
	if b.total <= a.total {
		return 0, false
	}
	v := (1 - float64(b.idle-a.idle)/float64(b.total-a.total)) * 100
	if v < 0 {
		v = 0
	}
	if v > 100 {
		v = 100
	}
	return v, true
}

// ReadLoad 由 sysinfo.Read() 每 30 秒调用一次；/api/state 的 sys.load
// 会带出同一份数据，方便在 Web 上核对，不需要额外接口。
//
// CPU 优先用「与上次调用之间的 tick 差值」，也就是 30 秒区间平均，
// 数字稳定、不会被一次瞬时峰值带偏。只有启动时（距基线不足 2 秒）
// 才做一次 400ms 短采样兜底：否则那几毫秒的窗口会把启动忙碌算成
// 100% 并一直显示到下一次刷新。等待只发生在后台状态 goroutine，
// 不阻塞渲染循环。
func ReadLoad() Load {
	out := Load{}
	t, err := readCPUTicks()
	loadMu.Lock()
	prev, prevAt, had := lastTicks, lastAt, hasTicks
	if err == nil {
		lastTicks, lastAt, hasTicks = t, time.Now(), true
	}
	loadMu.Unlock()

	if err == nil && had && time.Since(prevAt) >= 2*time.Second {
		if v, ok := cpuUsage(prev, t); ok {
			out.CPUPercent, out.CPUReady = v, true
			loadMu.Lock()
			lastCPU, lastReady = v, true
			loadMu.Unlock()
		}
	}
	// r31：窗口不足（控制台 + 手机同时 3 秒轮询，两次调用会交替落在 1~2 秒内）
	// 就直接复用上一次有效区间的读数。以前这里一律 sleep 400ms 重采：
	// 每个请求都要多等 400ms，而且算出来只剩 400ms 的瞬时窗口，读数反而更抖。
	if !out.CPUReady {
		loadMu.Lock()
		cached, ok := lastCPU, lastReady
		loadMu.Unlock()
		if ok {
			out.CPUPercent, out.CPUReady = cached, true
		}
	}
	if !out.CPUReady && err == nil {
		// 只到这一步才短采样：进程刚启动、还没有任何一次有效区间（首次 30 秒内）。
		time.Sleep(400 * time.Millisecond)
		if t2, e := readCPUTicks(); e == nil {
			if v, ok := cpuUsage(t, t2); ok {
				out.CPUPercent, out.CPUReady = v, true
				loadMu.Lock()
				lastCPU, lastReady = v, true
				loadMu.Unlock()
			}
			loadMu.Lock()
			lastTicks, lastAt, hasTicks = t2, time.Now(), true
			loadMu.Unlock()
		}
	}

	if f, err := os.Open("/proc/meminfo"); err == nil {
		var total, avail uint64
		sc := bufio.NewScanner(f)
		for sc.Scan() {
			fs := strings.Fields(sc.Text())
			if len(fs) < 2 {
				continue
			}
			switch fs[0] {
			case "MemTotal:":
				total, _ = strconv.ParseUint(fs[1], 10, 64)
			case "MemAvailable:":
				avail, _ = strconv.ParseUint(fs[1], 10, 64)
			}
		}
		_ = f.Close()
		if total > 0 {
			used := total
			if avail < total {
				used = total - avail
			}
			out.MemTotalMB = float64(total) / 1024
			out.MemUsedMB = float64(used) / 1024
			out.MemPercent = float64(used) / float64(total) * 100
			out.Available = true
		}
	}
	if b, err := os.ReadFile("/proc/loadavg"); err == nil {
		fs := strings.Fields(string(b))
		if len(fs) > 0 {
			out.CPULoad1, _ = strconv.ParseFloat(fs[0], 64)
		}
	}
	return out
}
