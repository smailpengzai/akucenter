package arbiter

// 被动探测：只读 /proc，不 fork 外部命令，1 秒一次对单核设备也没有压力。
//
// 为什么不用 systemctl is-active：小智是 aku-web(:80) 用 exec.Command 直接
// fork 三个 XIAOZHI_AI_* 进程、用 killall 停的，根本不走 systemd，
// 所以 `systemctl is-active xiaozhi` 会显示 inactive 而它其实正在说话。
// 同理 shairport-sync / dlna / FMRadio 也可能被别的入口拉起。
// 用「进程名 + 声卡 owner_pid」判定占用，才能覆盖所有启动路径。

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
)

// procTable 返回 /proc 下所有进程的「可执行文件名 -> pid 列表」。
// 只读内核维护的 comm（不带参数），避免把
// `bash -c "... pgrep XIAOZHI ..."` 这类诊断命令误判成小智，
// 同时把每次扫描的文件读取次数减半（单核设备每秒都要扫一遍）。
//
// M8：加了 comm 缓存。原来每次 tick 都要 open/read/close 一百多个
// comm 文件，在单核 A13 上要 40~50ms —— 小智抢屏时这几十毫秒就是
// 花屏时间。现在只对「新出现、或还不到 3 秒」的 pid 重新读 comm，
// 稳态一次 tick 只剩一次 readdir（约 1~2ms）。
func procTable() map[string][]int {
	out := map[string][]int{}
	ents, err := os.ReadDir("/proc")
	if err != nil {
		return out
	}
	now := time.Now()
	live := make(map[int]bool, len(ents))
	procCache.mu.Lock()
	defer procCache.mu.Unlock()
	for _, e := range ents {
		if !e.IsDir() {
			continue
		}
		pid, err := strconv.Atoi(e.Name())
		if err != nil {
			continue
		}
		live[pid] = true
		c, ok := procCache.m[pid]
		var base string
		// 老 pid 直接信任缓存；新 pid 或刚出现的 pid 必须重读，因为
		// fork→exec 之间 comm 还是父进程的名字，缓存早了会漏掉小智。
		if ok && now.Sub(c.at) > 3*time.Second {
			base = c.base
		} else {
			base = pidBase(pid)
			if !ok || base != c.base {
				c = cachedProc{base: base, at: now}
				procCache.m[pid] = c
			}
		}
		if base != "" {
			out[base] = append(out[base], pid)
		}
	}
	for pid := range procCache.m { // 清掉已经退出的 pid，缓存不会无限长
		if !live[pid] {
			delete(procCache.m, pid)
		}
	}
	return out
}

type cachedProc struct {
	base string
	at   time.Time
}

var procCache = struct {
	mu sync.Mutex
	m  map[int]cachedProc
}{m: map[int]cachedProc{}}

func pidBase(pid int) string {
	dir := "/proc/" + strconv.Itoa(pid) + "/"
	// comm 上限 TASK_COMM_LEN-1 = 15 字符，长名字会被截断：
	// XIAOZHI_AI_SOUND -> XIAOZHI_AI_SOUN，探测表里两个都列上。
	if b, err := os.ReadFile(dir + "comm"); err == nil {
		if s := strings.TrimSpace(string(b)); s != "" {
			return s
		}
	}
	if b, err := os.ReadFile(dir + "cmdline"); err == nil {
		s := string(b)
		if i := strings.IndexByte(s, 0); i >= 0 {
			s = s[:i]
		}
		if s != "" {
			return filepath.Base(s)
		}
	}
	return ""
}

// anyProcess 判断给定可执行文件名中是否有任意一个正在运行。
func anyProcess(t map[string][]int, names ...string) bool {
	for _, n := range names {
		if len(t[n]) > 0 {
			return true
		}
	}
	return false
}

// pcmOwner 返回当前占用播放 PCM 的进程名。
// /proc/asound/card0/pcm0p/sub0/status 里 state=RUNNING 时 owner_pid 有效；
// 本机播放走 card0；USB 声卡直放（aku-uac）不经过这里，按进程探测。
func pcmOwner() string {
	b, err := os.ReadFile("/proc/asound/card0/pcm0p/sub0/status")
	if err != nil {
		return ""
	}
	var pid int
	running := false
	for _, line := range strings.Split(string(b), "\n") {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "state:") {
			running = strings.Contains(line, "RUNNING")
		}
		if strings.HasPrefix(line, "owner_pid") {
			if i := strings.LastIndexByte(line, ':'); i >= 0 {
				pid, _ = strconv.Atoi(strings.TrimSpace(line[i+1:]))
			}
		}
	}
	if !running || pid <= 0 {
		return ""
	}
	return pidBase(pid)
}
