// Package music 是 akucenter 自研的在线音乐播放器（M21）。
//
// 设计要点：
//   - 完全不依赖 Node / 任何第三方音乐服务进程，只有 akucenter 一个 Go 二进制。
//   - LX Music 自定义音源脚本（例如星海音源）在「控制端浏览器」里执行：
//     这类脚本大量使用 async/await + Promise，纯 Go 的 JS 引擎跑不了，
//     而浏览器原生支持。Go 只提供 /api/music/fetch 代理替它发跨域请求，
//     并在 Web 侧实现 globalThis.lx 宿主（inited / request / updateAlert）。
//   - 抓取流程照 lxserver 的两段式：搜索元数据走平台公开接口，
//     播放链接与歌词由自定义音源脚本解析（musicUrl → lyric → pic）。
//   - 播放：Web 把解析出的 URL 交给 Go，Go 用 /api/music/stream 做本地
//     流代理（可带 UA/Referer 规避防盗链），再让 GStreamer playbin 播这个
//     本地地址输出到 alsasink —— 声音从 aku 设备喇叭出来。
//   - 屏幕：歌名 / 歌词由 render 包绘制，播放进度在 Go 侧计时，
//     与 LRC 时间轴严格同步。
package music

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// M22-r24：不再预置任何音源脚本。
// 原来这里写死了一个「星海音乐源 v2.3.19」的地址，首次启动自动拉下来当保底。
// 那个脚本早已过期（上游已经到 v3.2.x，接口/加密都变了），而用户自己在网页里
// 导入的版本更新、更可控 —— 保底预置只会多一份过期的、还会被优先选中的音源。
// 现在音源库完全由用户导入管理；取链的兜底改为 Go 内置的网易直连（见 net.go）。

// Song 是统一后的歌曲结构。source 用 LX 平台代码：wy/tx/kg/kw/mg/qs。
// URL 由音源脚本解析后填入，Lyric 是 LRC 原文。
type Song struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	Singer   string `json:"singer"`
	Album    string `json:"album"`
	Source   string `json:"source"`
	Quality  string `json:"quality"`
	Pic      string `json:"pic"`
	Lyric    string `json:"lyric"`
	URL      string `json:"url"`
	Duration int    `json:"duration"`
	// r59：这条 URL 是什么时候拿到的（Unix 秒，设备端在收到预解析回填时盖章）。
	// 网易 CDN 链接约 16 分钟过期；队列里超过 queueURLMaxAge 的旧链接不再让 Go
	// 直连硬播（会 403 → 被迫走低档兜底），而是交回浏览器按当前全部音源重新取链。
	ResolvedAt int64 `json:"resolved_at,omitempty"`
	// r26：并发多音源解析时顺手留下的备选播放地址（已验活，按可靠性排序）。
	// 主链接过期 / 403 时先换备选，比走网易兜底「按歌名重搜同名曲」更快也更准。
	Alts []string `json:"alts,omitempty"`
	// 下面几个字段用于拼出 LX Music 的 musicInfo 对象交给音源脚本取链：
	// 音源脚本读的是 hash / songmid / id，而不是我们内部的 ID。
	Songmid string `json:"songmid"`
	Hash    string `json:"hash"`
	AlbumID string `json:"album_id"`
}

// LyricLine 是解析后的一行歌词，Time 单位为秒。
type LyricLine struct {
	Time float64 `json:"t"`
	Text string  `json:"text"`
}

// State 同时供 Web 控制台、资源仲裁器和屏幕渲染使用。
type State struct {
	// Active 表示「音乐会话还在」：从 Play 开始为 true，只有显式 Stop（或队列清空）
	// 才清掉。r22 起控制端用它决定播放器面板停在音乐还是切回电台——一首歌播完、
	// 下一首还在缓存时不能让面板闪回电台，只有用户点「停止」才切。
	Active    bool        `json:"active"`
	Playing   bool        `json:"playing"`
	Paused    bool        `json:"paused"`
	Buffering bool        `json:"buffering"` // 拉流缓冲中，进度与歌词冻结在目标位置
	Seeking   bool        `json:"seeking"`   // r15：这次 buffering 来自拖动进度条（界面显示「跳转中」）
	CachePct  int         `json:"cache_pct"` // r26：整首缓存下载百分比 0~100（仅 Buffering 时有意义）
	Status    string      `json:"status"`    // idle / connecting / playing / stopped / error
	Error     string      `json:"error,omitempty"`
	Song      *Song       `json:"song"`
	Queue     []Song      `json:"queue"`
	Index     int         `json:"index"`
	Elapsed   float64     `json:"elapsed"`
	Duration  float64     `json:"duration"`
	Lines     []LyricLine `json:"lines"`
	LineIdx   int         `json:"line_idx"`
	// LyricAt 是「歌词时间轴上的当前时刻」= Elapsed + 歌词整体偏移（r44）。
	// 屏幕滚动相位用它算，改偏移时不用重编也不用改渲染代码。
	LyricAt  float64 `json:"lyric_at"`
	Backend  string  `json:"backend"`
	AutoNext bool    `json:"auto_next"` // 播完且队列还有下一首，请控制端解析下一首
	// SingleShot 表示「这一首放完就停」，不自动连播队列里的下一首。
	// 语音点歌走这条路：用户说「放首晴天」是想听这一首，不是想听
	// 「晴天」的搜索结果连播（实测会接着播有声剧《第16章…》）。
	// 队列仍然保留，方便接着说「下一首」。
	SingleShot bool `json:"single_shot,omitempty"`
	// M22-r32：本曲真实音频规格（编码 / 采样率 / 位深 / 码率 / 声道 / 大小）。
	// 起播后异步探测一次，拿不到就是 nil，界面整行隐藏——不猜、不虚标。
	Audio *AudioInfo `json:"audio,omitempty"`
}

// AudioInfo 描述「这一首到底是什么规格」，供 Web「正在播放」卡片展示。
//
// 数值全部来自头部真实解析：FLAC 取 STREAMINFO，MP3 取帧头，文件大小取
// HTTP Content-Range 的 total（本地缓存则取 stat）。所以它显示的是「实际
// 拿到的音源」，而不是音源脚本声称的档位——两者经常不一致。
type AudioInfo struct {
	Codec      string `json:"codec,omitempty"`       // flac / mp3 / m4a / aac / ogg
	SampleRate int    `json:"sample_rate,omitempty"` // Hz
	Bits       int    `json:"bits,omitempty"`        // 位深；有损为 0
	Bitrate    int    `json:"bitrate,omitempty"`     // kbps；无损填「大小 ÷ 时长」的平均码率
	Channels   int    `json:"channels,omitempty"`
	Lossless   bool   `json:"lossless,omitempty"`
	Size       int64  `json:"size,omitempty"`   // 字节
	Origin     string `json:"origin,omitempty"` // cache：本地缓存文件；stream：远端直链
}

type streamEntry struct {
	token string
	url   string
	// M21-r13：保存当前歌曲元数据。上游 CDN 链接带时效（网易约 20 分钟失效），
	// 取链验活到真正开播/拖动之间可能有时间差，链接过期后 handleStream 可据此
	// 走内置兜底重新解析一次 URL，避免「Not Found / 无声」。
	song Song
	// M21-r13：本地内存盘缓存路径（非空时 akuplayer 用 file:// 播放，绕开 HTTP 流 busy-loop）。
	localPath string
}

// Player 持有播放进程、播放队列、歌词时间轴与音源库。
type Player struct {
	// Dir 是配置根目录（真机 /opt/aku/akucenter），音源脚本存在 Dir/sources/。
	Dir string
	// SelfBase 是本服务自身地址，用于拼出本地流代理 URL，例如 http://127.0.0.1:8090。
	SelfBase string
	// OnChange 在播放 / 暂停 / 停止 / 异常退出时触发，驱动屏幕自动切页。
	OnChange func(State)
	// Guard 由资源仲裁器注入，开播前检查喇叭是否被更高优先级功能占用。
	Guard func() error

	mu              sync.Mutex
	skipMu          sync.Mutex // M21-r6：机身按键切歌串行，避免连按并发解析同一队列
	reResolveMu     sync.Mutex // M21-r13：URL 过期重解析串行 + 节流
	reResolvedAt    time.Time  // 上次重解析时刻，避免每次 Range 请求都重复解析
	reResolveFail   int        // 连续重解析失败次数，超过上限就不再尝试
	autoFailStreak  int        // M21-r14：连续播放失败次数，达上限后停止 auto_next 避免坏队列死循环
	fallbackBusy    bool       // r62：内置兜底正在取链，期间延长「等下一首」超时
	fallbackBusyGen uint64     // r62：兜底所属代次，避免旧协程清掉新一次兜底的标记
	fallbackStep    int        // r64：兜底已尝试的候选曲目计数，变化即重置续期次数
	forceFinished   bool       // M21-r20：看门狗判定「播完卡死」，让 waitCmd 按正常播完处理
	state           State
	cmd             *exec.Cmd
	cmdLog          *bytes.Buffer // 当前播放进程的 stderr，用来识别 gst-play 的软失败
	launchAt        time.Time     // 进程真实启动时刻，判断「刚启动就退出」不能算播完
	seq             uint64
	stream          streamEntry
	started         time.Time
	pauseAt         time.Time
	pauseSum        time.Duration
	basePos         float64      // 本次播放的起点秒数（seek 的目标位置）
	buffering       bool         // 等待首次真正出声：期间 elapsed 冻结在 basePos，避免歌词领先声音
	seeking         bool         // r15：本次 buffering 是拖动进度条引起的，只在 Seek 起、出声止
	cachePct        atomic.Int64 // r26：当前曲缓存下载百分比 0~100（atomic 避免与渲染抢锁）
	sources         *SourceStore
	library         *Library
	ui              *UIStore // M21-r4：跨控制端共享的界面状态快照
	eq              *EQStore // M21-r7：10 段 EQ 预设 / 自定义
	specPath        string   // M21-r7：akuplayer 写入的实时频谱文件
	specMu          sync.Mutex
	specSeq         uint16
	specAt          time.Time
	fetchC          *http.Client
	streamC         *http.Client
	cache           *cacheManager // M21-r13：内存盘音频缓存（file:// 播放绕开 HTTP busy-loop）
	// lyricOffset 是歌词整体平移（秒，正数=歌词提前显示）。
	// 默认 0，只用 AKUZHI_LYRIC_OFFSET_MS / AKU_LYRIC_OFFSET_MS 现场微调：
	// 声卡队列延迟已经由 audioclock.go 自动补偿，这一档留给「不同版本伴奏
	// 前奏长度不一样」这种没法自动算的情况，改环境变量重启即可，不用重编。
	lyricOffset float64
	// lastHeard 是上一次采信过的 hw_ptr 播放位置，用来识别声卡重开导致的归零。
	lastHeard float64
	// M22-r1：播放队列落盘（重启 / 升级后恢复「播放列表」与当前下标）。
	queueSave chan struct{}
	queueDone chan struct{}
}

// New 创建播放器并初始化音源库。dir 为空时用 /opt/aku/akucenter。
func New(dir, selfBase string) *Player {
	if dir == "" {
		dir = "/opt/aku/akucenter"
	}
	if selfBase == "" {
		selfBase = "http://127.0.0.1:8090"
	}
	p := &Player{
		Dir:       dir,
		SelfBase:  strings.TrimRight(selfBase, "/"),
		state:     State{Status: "idle", Queue: []Song{}, Lines: []LyricLine{}},
		fetchC:    &http.Client{Timeout: 20 * time.Second},
		streamC:   &http.Client{},
		queueSave: make(chan struct{}, 1),
		queueDone: make(chan struct{}),
	}
	p.cache = newCacheManager(dir)
	p.sources = newSourceStore(dir, p.fetchC)
	p.library = newLibrary(dir)
	p.ui = newUIStore(dir)
	p.eq = newEQStore(dir)
	p.lyricOffset = lyricOffsetFromEnv()
	// M22-r1：恢复上次的播放列表（只恢复列表，不自动起播），并起落盘协程。
	p.loadQueue()
	go p.runQueueSaver()
	if _, err := os.Stat("/dev/shm"); err == nil {
		p.specPath = "/dev/shm/aku-spectrum"
	} else {
		p.specPath = filepath.Join(os.TempDir(), "aku-spectrum")
	}
	return p
}

// EQ 暴露均衡器配置库，供控制端初始化。
func (p *Player) EQ() *EQStore { return p.eq }

// Spectrum 返回最近一次频谱采样（16 段，0..255）。超过 1.5 秒没有新
// 数据就返回全 0——播放停止后律动条要立刻落下去，不能停在最后一帧。
func (p *Player) Spectrum() []int {
	out := make([]int, 16)
	b, err := os.ReadFile(p.specPath)
	if err != nil || len(b) < 18 {
		return out
	}
	p.specMu.Lock()
	seq := uint16(b[0])<<8 | uint16(b[1])
	if seq != p.specSeq {
		p.specSeq = seq
		p.specAt = time.Now()
	}
	fresh := time.Since(p.specAt) < 1500*time.Millisecond
	p.specMu.Unlock()
	if !fresh {
		return out
	}
	for i := 0; i < 16; i++ {
		out[i] = int(b[2+i])
	}
	return out
}

// Sources 暴露音源库，供 Web 端初始化与文档使用。
func (p *Player) Sources() *SourceStore { return p.sources }

// Library 暴露设备端的最近播放 / 收藏列表。
func (p *Player) Library() *Library { return p.library }

// ---------------- 播放控制 ----------------

func (p *Player) elapsedLocked(now time.Time) float64 {
	if !p.state.Playing {
		return 0
	}
	// CDN 重新拉流会有几秒缓冲，缓冲期间不要计时，否则屏幕歌词会领先声音。
	if p.buffering {
		return p.basePos
	}
	end := now
	if p.state.Paused {
		end = p.pauseAt
	}
	d := end.Sub(p.started) - p.pauseSum
	if d < 0 {
		return 0
	}
	return d.Seconds()
}

func lineAt(lines []LyricLine, t float64) int {
	idx := -1
	for i, l := range lines {
		if l.Time <= t {
			idx = i
		} else {
			break
		}
	}
	return idx
}

// acceptHeardLocked 判断 hw_ptr 折算出的播放位置可不可信（r44）。
// 只挡两种异常：xrun / 重新打开声卡会让 hw_ptr 归零（位置大幅倒退），
// 以及超过曲长太多（换算错了）。其余一律采信 —— 它就是 DMA 播到哪儿了。
func (p *Player) acceptHeardLocked(heard, dur float64) bool {
	if heard < 0 {
		return false
	}
	if dur > 0 && heard > dur+5 {
		return false
	}
	if p.lastHeard > 0 && heard+1.0 < p.lastHeard {
		return false
	}
	p.lastHeard = heard
	return true
}

// snapshotLocked 生成一份实时状态（必须在持有 mu 时调用）。
func (p *Player) snapshotLocked() State {
	st := p.state
	st.Buffering = p.buffering
	st.Seeking = p.buffering && p.seeking
	// r26：整首缓存下载的百分比（0~100）。buffering 期间界面/屏幕据此显示
	// 「缓存中 62%」而不是干等——用户能看出是在动还是卡住了。
	st.CachePct = int(p.cachePct.Load())
	st.Elapsed = p.elapsedLocked(time.Now())
	// M23-r44：墙钟算出来的进度有两个已知偏差（起表晚 0.4~0.5s、解码领先一个
	// 缓冲深度），谁大谁小随缓冲和调度变化，光靠补偿修不准。直接采用 ALSA 的
	// hw_ptr —— 那是 DMA 已经播出去的帧数，就是「耳朵正在听的位置」。
	// 只在 RUNNING、owner_pid 匹配、且与墙钟相差 1.5 秒以内时采用；xrun 会把
	// hw_ptr 归零，那种异常值直接丢弃，退回墙钟。
	if st.Playing && !p.state.Paused && !p.buffering {
		pid := 0
		if p.cmd != nil && p.cmd.Process != nil {
			pid = p.cmd.Process.Pid
		}
		if frames, rate, ok := alsaPlayed(pid); ok && rate > 0 {
			heard := p.basePos + float64(frames)/float64(rate)
			if p.acceptHeardLocked(heard, st.Duration) {
				st.Elapsed = heard
			}
		}
	}
	st.LineIdx = lineAt(st.Lines, st.Elapsed+p.lyricOffset)
	st.LyricAt = st.Elapsed + p.lyricOffset
	if st.Song != nil && st.Duration == 0 && st.Song.Duration > 0 {
		st.Duration = float64(st.Song.Duration)
	}
	return st
}

// State 返回当前播放状态快照。
func (p *Player) State() State {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.snapshotLocked()
}

func (p *Player) notify(st State) {
	if p.OnChange != nil {
		p.OnChange(st)
	}
}

const backendName = "gst-play-1.0 playbin"

// launchLocked 启动播放进程（调用方必须持有 mu）。
// M21-r3 改用 gst-play-1.0：它内部同样是 playbin + alsasink（出声链路与电台一致），
// 但多了 --start-position，进度条拖动时可以按秒从新位置起播。
// --no-interactive 关掉读键盘，否则 Go 给的 /dev/null 会让它立刻退出。
func (p *Player) launchLocked(token string, startPos float64) (uint64, *exec.Cmd, error) {
	// M21-r13：优先用内存盘缓存的 file:// URI（绕开 libsoup 在本地 HTTP 流上的
	// busy-loop）；没有缓存时回退到原本地 HTTP 代理。
	uri := p.SelfBase + "/api/music/stream?token=" + token
	if p.stream.localPath != "" {
		if _, err := os.Stat(p.stream.localPath); err == nil {
			uri = "file://" + filepath.ToSlash(p.stream.localPath)
			log.Printf("[music] 使用本地缓存播放: %s", filepath.Base(p.stream.localPath))
		}
	}
	pos := strconv.FormatFloat(startPos, 'f', 1, 64)
	helper := filepath.Join(p.Dir, "bin", "akuplayer")
	var cmd *exec.Cmd
	if st, err := os.Stat(helper); err == nil && !st.IsDir() {
		// M21-r7：辅助程序带 10 段 EQ 与实时频谱；EQ 配置运行时热重载。
		cmd = exec.Command(helper, uri, pos, p.specPath, filepath.Join(p.Dir, "eq.txt"))
	} else {
		// 降级路径：旧包 / 开发环境没有辅助程序时，维持原来的 gst-play。
		args := []string{"--no-interactive", "--audiosink=alsasink", "-q"}
		if startPos >= 0.5 {
			args = append(args, "-s", pos)
		}
		args = append(args, uri)
		cmd = exec.Command("gst-play-1.0", args...)
	}
	logBuf := &bytes.Buffer{}
	cmd.Stdout = io.Discard
	cmd.Stderr = logBuf
	if err := cmd.Start(); err != nil {
		return 0, nil, err
	}
	p.cmd = cmd
	p.cmdLog = logBuf
	p.launchAt = time.Now()
	p.seq++
	return p.seq, cmd, nil
}

// Play 播放一首已由音源脚本解析出 URL 的歌曲。
// queue/index 由控制端维护，播完后 Go 置 AutoNext 让控制端解析下一首。
//
// M21-r17：手动点下一曲时先把状态切到目标曲并冻结时间（buffering=true），
// 再去下载缓存；下载完成后等旧进程真的释放 ALSA，最后才起播。
// r16 在下载完成后才切状态，导致"点了下一曲却还停在当前曲"，且旧进程刚被 kill
// 时新进程抢声卡，出现无声/启动失败。两段式切换同时解决这两个问题。
func (p *Player) Play(s Song, queue []Song, index int) error {
	return p.play(s, queue, index, false)
}

// PlayOnce 与 Play 相同，但这一首放完就停：不自动连播队列里的下一首。
//
// 语音点歌用它。原因：PlayByName 把整个搜索结果当成队列塞进来（取链失败时
// 要换候选），结果「放首晴天」放完晴天就接着播搜索列表里的第 2、3 首，
// 现场表现就是「放完一首还在一直放」，而且常常是有声剧 / 翻唱。
func (p *Player) PlayOnce(s Song, queue []Song, index int) error {
	return p.play(s, queue, index, true)
}

func (p *Player) play(s Song, queue []Song, index int, once bool) error {
	// r62：若整首已经在本地缓存池（/dev/shm 或 cache-big），URL 为空/已过期也
	// 可以直接 file:// 起播 —— 不再要求有网或控制端先重新解析。
	cachedComplete := p.cache.completeEntryFor(s)
	if cachedComplete == nil {
		if s.URL == "" {
			return errors.New("缺少播放链接：请先让自定义音源解析 musicUrl")
		}
		if !strings.HasPrefix(s.URL, "http://") && !strings.HasPrefix(s.URL, "https://") {
			return errors.New("播放链接必须是 http/https")
		}
	}
	if p.Guard != nil {
		if err := p.Guard(); err != nil {
			return err
		}
	}

	// 第一段：立刻停旧歌、切到新歌并冻结时间。控制端/屏幕马上看到目标曲
	// 与"音乐缓存中"，elapsed 停在 0，直到声卡真正 RUNNING 才起表。
	p.mu.Lock()
	oldPID := 0
	if p.cmd != nil && p.cmd.Process != nil {
		oldPID = p.cmd.Process.Pid
	}
	// r61：切到别的曲时，中止上一首还在后台进行的渐进缓存下载（母带 100MB+，
	// 不掐会继续拉半小时、抢新曲的带宽）。同一首歌重播不掐，沿用同一个下载。
	if p.cache != nil && p.stream.song.ID != "" && songCacheKey(p.stream.song) != songCacheKey(s) {
		p.cache.abortSong(p.stream.song)
	}
	p.stopLocked()
	gen := p.seq // 本次请求代次；下载期间再点歌/停止就作废，不再启动旧进程
	if len(queue) == 0 {
		queue = []Song{s}
	}
	if index < 0 || index >= len(queue) {
		index = 0
	}
	token := strconv.FormatInt(time.Now().UnixNano(), 36)
	p.stream = streamEntry{token: token, url: s.URL, song: s}
	p.state = State{
		Active: true, Playing: true, Status: "connecting", Song: &s,
		Queue: queue, Index: index, Lines: ParseLRC(s.Lyric),
		Backend:    backendName,
		SingleShot: once,
	}
	if s.Duration > 0 {
		p.state.Duration = float64(s.Duration)
	}
	p.started = time.Now()
	p.pauseSum = 0
	p.basePos = 0
	p.buffering = true
	p.seeking = false   // r15：正常起播不是「跳转中」
	p.cachePct.Store(0) // r26：新一曲从 0 开始报进度
	st0 := p.snapshotLocked()
	p.mu.Unlock()
	p.notify(st0)
	p.queueChanged() // M22-r1：队列 / 下标变了就落盘，重启后「上一首 / 下一首」还能用
	log.Printf("[music] 已切换目标曲，缓存中: %s (代次 %d)", s.Name, gen)

	// 第二段：等【整首】音频下载完成再起播。r15 的"前 128KB 就起播"在真机上
	// 导致 GStreamer 读预分配的零空洞卡死（hires FLAC 要 20-40 秒甚至 EOS），
	// 表现为"播放时间在走却长时间没声音"。改为下载期间 buffering=true（时间冻结），
	// 下载完成后 GStreamer 读完整文件稳定起播。下载失败/超时回退 HTTP 代理。
	var localPath string
	var progressive *cacheEntry // r61：大曲渐进缓存（起播后下载继续写本地文件）
	songKey := ""
	if p.cache != nil && (cachedComplete != nil || isCacheable(s)) {
		songKey = songCacheKey(s)
		// r63：先挂保护再 prepare —— 大曲下载要腾内存盘时不能把「正要播的这首」漏掉；
		// 同时让并发的 prefetch 知道它已是当前曲，别中止/删除刚建的下载条目。
		p.cache.setProtected(songKey)
		entry := cachedComplete
		if entry == nil {
			entry = p.cache.prepare(s, p.cache.fetchAudio)
		}
		if entry.complete() {
			// 完整命中（/dev/shm 小曲或磁盘大曲池）：直接 file://，零等待。
			localPath = entry.path
			p.cachePct.Store(100)
		} else {
			// r26：边下边报进度。另起一个采样协程把 entry 的字节数换算成百分比
			// 写进 p.cachePct，界面与屏幕就能显示「缓存中 62%」。代次不匹配
			// （用户又点了别的歌）立即退出，避免旧任务把新歌的进度条盖掉。
			stopProg := make(chan struct{})
			go p.trackCacheProgress(entry, songKey, stopProg)
			// r61：先等响应头（Content-Length）判断大小。小曲（≤80MB）照旧等整首
			// 下完再 file:// 起播；大曲（母带 100~200MB）不等整首 —— 立即起播，
			// handleStream 从正在写的本地缓存文件读（serveEntry），下完后
			// watchLocalReady 自动切 file:// 续播，下次点歌直接命中磁盘缓存。
			p.cache.waitTotal(entry, 8*time.Second)
			total := entry.total.Load()
			switch {
			case entry.failed() || total <= 0:
				close(stopProg)
				entry.abort()
				p.cachePct.Store(0)
				var reason error
				if entry.failed() {
					reason = entry.err
				}
				log.Printf("[cache] 缓存未开始，回退 HTTP 代理: %s (%v)", s.Name, reason)
			case entry.big:
				progressive = entry
				pool := "内存盘"
				if entry.diskBig {
					pool = "本地磁盘"
				}
				log.Printf("[cache] 大曲渐进缓存（%.0fMB 落%s）: %s",
					float64(total)/1048576, pool, s.Name)
			default:
				// 大文件公网下载可能 30s+，给足 120s；超时/失败回退 HTTP 流代理。
				err := entry.waitDone(120 * time.Second)
				close(stopProg)
				if err == nil {
					localPath = entry.path
					p.cachePct.Store(100)
				} else {
					// r31：回退流播时把后台下载掐掉。不掐的话它还在全速拉同一首，
					// 跟 GStreamer 的播放流抢同一条 WiFi 出口 —— 用户听到的就是
					// 「缓冲好了又断、一下有声音一下没有」。
					entry.abort()
					p.cachePct.Store(0)
					log.Printf("[cache] 缓存未完成，回退 HTTP 代理: %s (%v)", s.Name, err)
				}
			}
		}
	}

	// r17：旧进程被 Kill 后 ALSA 子设备可能仍是旧 PID 的 RUNNING，新进程抢
	// 设备会启动失败。等它释放（或 owner 变成别的进程）再起播。
	waitAudioReleased(oldPID, 5*time.Second)

	p.mu.Lock()
	if gen != p.seq {
		// 下载期间用户又点了歌 / 停止，本次请求作废，不能覆盖新状态。
		p.mu.Unlock()
		log.Printf("[music] 播放请求已被新操作取代，放弃启动: %s", s.Name)
		return nil
	}
	p.stream.localPath = localPath
	p.primeSpectrum() // r22：新进程的频谱基线，出声判定不被上一曲残留干扰
	seq, cmd, err := p.launchLocked(token, 0)
	if err != nil {
		p.state = State{Status: "error", Error: err.Error(), Queue: queue, Index: index}
		st := p.snapshotLocked()
		p.mu.Unlock()
		p.notify(st)
		return fmt.Errorf("启动播放器失败: %w", err)
	}
	p.state.Status = "playing"
	p.forceFinished = false              // M21-r20：新一曲开始，清掉上一曲的卡死标记
	needLyric := len(p.state.Lines) == 0 // r44：音源没给词时由设备自己补
	st := p.snapshotLocked()
	p.mu.Unlock()
	p.notify(st)
	// 播放历史记在设备端：换控制端浏览器、刷新页面都不会丢。
	p.library.AddRecent(s)
	if progressive != nil {
		// r61：大曲下完后自动切到本地 file:// 续播（CPU 从流式 ~58% 降到本地解码）。
		go p.watchLocalReady(progressive, seq)
	}
	go p.waitCmd(seq, cmd)
	go p.syncPlayback(seq, 0)
	go p.watchdogStuck(seq, cmd, st.Duration) // M21-r20：播完卡死时强制切下一曲
	// M22-r32：起播后异步取一次真实规格，给界面「正在播放」卡片展示
	// （FLAC 192kHz/24bit/6.5Mbps/150MB）。放在起播之后、1.2 秒再探，
	// 是为了不让这 128KB 的探测请求跟第一包音频抢带宽。
	// 注意传的是 launchLocked 返回的 seq：它在启动时又自增了一次，
	// 用之前的 gen 会让代次校验永远不匹配（r32 真机首测就踩了这个）。
	go p.probeSpec(seq, s, localPath)
	// r44：音源没带歌词时设备自己取。语音点歌、网页没开时的自动续播都不会有
	// 浏览器来推歌词，旧版这两条路径上屏幕歌词永远是空的。
	if needLyric {
		go p.fillLyric(seq, s)
	}
	// M21-r16：当前曲开播后，后台预下载队列里接下来最多 5 首，切歌时命中缓存零等待。
	// 流式下载串行进行（一次一首），避免 5 个并发下载抢带宽拖慢当前曲和彼此；
	// 缓存容量由 cleanup 按字节预算（176MB）与保护当前曲来控制，不会 OOM。
	if p.cache != nil && index+1 < len(queue) {
		// r24：把「下一首」也钉住，cleanup 的 176MB 字节预算不能在第 3 首下载时
		// 把它挤掉——被挤掉就等于播完那一刻重新下载，中间 5~10 秒没声音。
		if isCacheable(queue[index+1]) {
			p.cache.setNextProtected(songCacheKey(queue[index+1]))
		}
		if progressive != nil {
			// r63：大曲渐进下载期间不并行预取 —— 中继带宽本来就不宽裕，预取小曲
			// 会分走带宽，大曲更追不上实时播放（曲尾断音 / 被看门狗判卡死）。
			// 等大曲下完或失败、且还没切歌，再开始预取后面的曲目。
			q := append([]Song(nil), queue...)
			pidx := index
			pe := progressive
			go func() {
				select {
				case <-pe.doneCh:
				case <-time.After(15 * time.Minute):
					return
				}
				p.mu.Lock()
				same := p.seq == seq && p.state.Song != nil
				p.mu.Unlock()
				if !same {
					return
				}
				p.cache.prefetchQueue(q, pidx+1)
			}()
		} else {
			p.cache.prefetchQueue(queue, index+1)
		}
	}
	return nil
}

// trackCacheProgress 采样整首缓存下载进度并写入 p.cachePct（M21-r26）。
// 只在当前播放的还是这首歌时写；切歌（songKey 变了）立即退出，避免上一首的
// 下载进度把新歌的进度条盖掉。
// r61 修正：原来按 seq 判定，但大曲渐进缓存分支里 trackCacheProgress 在
// launchLocked 之前启动、launchLocked 会把 seq 自增一次，导致起播后判定
// 永远不相等、进度条一直停在 0%。改按 songKey 判定（与播放器进程代次无关，
// 大曲起播后下载仍在后台继续，进度能正常从 0 走到 100%）。
func (p *Player) trackCacheProgress(e *cacheEntry, songKey string, stop <-chan struct{}) {
	t := time.NewTicker(200 * time.Millisecond)
	defer t.Stop()
	for {
		select {
		case <-stop:
			return
		case <-t.C:
			if e.complete() {
				// r61：下载完成（渐进缓存分支不 close stopProg，这里自行退出并报 100%）
				p.mu.Lock()
				same := p.state.Song != nil && songCacheKey(*p.state.Song) == songKey
				p.mu.Unlock()
				if same {
					p.cachePct.Store(100)
				}
				return
			}
			w, tot := e.progress()
			if tot <= 0 || w <= 0 {
				continue
			}
			pct := int(w * 100 / tot)
			if pct > 99 {
				pct = 99 // 100 只留给「真的下完了」，避免和完成态混淆
			}
			p.mu.Lock()
			same := p.state.Song != nil && songCacheKey(*p.state.Song) == songKey
			p.mu.Unlock()
			if !same {
				return
			}
			p.cachePct.Store(int64(pct))
		}
	}
}

// watchLocalReady（r61）：大曲渐进缓存的下载在后台继续写本地文件，整首落盘
// （.done 写好、entry.complete）后，如果这次播放还在走 HTTP 流（localPath 为空），
// 就切到本地 file:// 从当前位置续播：流式时 GStreamer souphttpsrc/queue2 在单核上
// 占 58% CPU，file:// 只剩解码重采样。只断 1~3 秒（Seek 重启 akuplayer），
// 之后 CPU 明显下降；下次点同一首直接命中磁盘缓存、零等待。
func (p *Player) watchLocalReady(entry *cacheEntry, seq uint64) {
	select {
	case <-entry.doneCh:
	case <-time.After(20 * time.Minute):
		log.Printf("[cache] 大曲渐进下载 20 分钟仍未完成，放弃等待")
		return
	}
	if !entry.complete() {
		// r63：以前这里静默返回 —— 下载中途失败（中继 502/断流）时播放器还挂在
		// 被截断的本地流上，表现就是「歌放着但没声音」。现在记日志并从当前位置
		// 重启一次播放器（此时 entry 已失败，handleStream 会退回上游代理）。
		log.Printf("[cache] 大曲渐进下载失败: %v", entry.err)
		p.mu.Lock()
		ok := p.seq == seq && p.state.Active && p.state.Playing && p.state.Song != nil && p.stream.localPath == ""
		var pos float64
		if ok {
			pos = p.elapsedLocked(time.Now())
			if pos < 0 {
				pos = 0
			}
		}
		p.mu.Unlock()
		if ok {
			log.Printf("[cache] 尝试重启播放恢复声音 @%.1fs", pos)
			if err := p.Seek(pos); err != nil {
				log.Printf("[cache] 重启恢复失败: %v", err)
			}
		}
		return
	}
	// 让 .done 与播放器缓冲稳一下再切，避免正在切歌/暂停时抢着重启
	time.Sleep(400 * time.Millisecond)
	p.mu.Lock()
	if p.seq != seq || !p.state.Active || p.state.Paused || p.state.Song == nil || p.stream.localPath != "" {
		p.mu.Unlock()
		return
	}
	pos := p.elapsedLocked(time.Now())
	dur := p.state.Duration
	song := *p.state.Song
	if pos < 0 {
		pos = 0
	}
	if dur > 1 && pos > dur-1.5 {
		// 快播完了，不值得再重启一次
		p.mu.Unlock()
		return
	}
	p.stream.localPath = entry.path
	p.mu.Unlock()
	log.Printf("[cache] 大曲已落盘，切换本地 file:// 续播: %s @%.1fs", song.Name, pos)
	if err := p.Seek(pos); err != nil {
		log.Printf("[cache] 切本地续播失败（保持当前流式）: %v", err)
	}
}

// Seek 把当前歌曲跳转到 pos 秒。
// 命令行播放器没法在运行中发 seek 事件，所以复用已解析好的 URL 和歌词，
// 用 --start-position 以新起点重新拉流；Go 侧把计时基准回拨 pos 秒，
// 进度条与 LRC 立即从新位置继续，不需要重新解析音源。
func (p *Player) Seek(pos float64) error {
	p.mu.Lock()
	if !p.state.Playing || p.state.Song == nil || (p.state.Song.URL == "" && p.stream.localPath == "") {
		p.mu.Unlock()
		return errors.New("当前未在播放，无法跳转进度")
	}
	dur := p.state.Duration
	if dur <= 0 && p.state.Song.Duration > 0 {
		dur = float64(p.state.Song.Duration)
	}
	if dur > 1 && pos > dur-1 {
		pos = dur - 1
	}
	if pos < 0 {
		pos = 0
	}
	song := *p.state.Song
	queue := p.state.Queue
	index := p.state.Index
	lines := p.state.Lines
	wasPaused := p.state.Paused
	// M22-r32：拖动进度条是同一首歌，规格已经探过，重建状态时要带过去，
	// 否则用户拖一下参数行就消失了（不会重新探测，纯属白丢）。
	prevAudio := p.state.Audio
	// M21-r13：保留本地缓存路径，拖动进度条后仍用 file:// 播放（file:// 原生支持 seek）。
	localPath := p.stream.localPath
	// r61：渐进缓存下载还没结束时（大曲还在后台写盘）拖动进度条，seek 不中断
	// 下载；持续报进度，并在下完后重新挂上「切本地续播」。本地缓存已完整时
	// stopLocked 会把 cachePct 归零，这里恢复 100（不然进度条会空掉）。
	var progEntry *cacheEntry
	if localPath == "" && p.cache != nil {
		if e := p.cache.entryFor(song); e != nil && !e.complete() {
			progEntry = e
		}
	}

	// r61：先记旧进程 PID，起新进程前等它彻底释放声卡（同 Play 的 r17 竞态修复；
	// 大曲渐进缓存下完后自动切本地续播也走这里）。
	oldPID := 0
	if p.cmd != nil && p.cmd.Process != nil {
		oldPID = p.cmd.Process.Pid
	}
	p.stopLocked()
	if localPath != "" {
		p.cachePct.Store(100) // r61：本地 file:// 播放说明整首已落盘，进度保持 100
	}
	token := strconv.FormatInt(time.Now().UnixNano(), 36)
	p.stream = streamEntry{token: token, url: song.URL, song: song, localPath: localPath}
	p.state = State{
		Active: true, Playing: true, Status: "connecting", Song: &song,
		Queue: queue, Index: index, Lines: lines,
		Duration: dur, Backend: backendName, Audio: prevAudio,
	}
	p.started = time.Now().Add(-time.Duration(pos * float64(time.Second)))
	p.pauseSum = 0
	p.basePos = pos
	p.buffering = true
	p.seeking = true  // r15：拖动进度条 → 界面显示「跳转中」而不是「缓存中」
	p.primeSpectrum() // r22：重新拉流的频谱基线
	waitAudioReleased(oldPID, 5*time.Second)
	seq, cmd, err := p.launchLocked(token, pos)
	if err != nil {
		p.state = State{Status: "error", Error: err.Error(), Queue: queue, Index: index}
		st := p.snapshotLocked()
		p.mu.Unlock()
		p.notify(st)
		return fmt.Errorf("跳转失败: %w", err)
	}
	p.state.Status = "playing"
	// 暂停时拖动进度条，跳完仍保持暂停，不要突然出声。
	if wasPaused && cmd.Process != nil {
		if err := pauseProcess(cmd.Process.Pid); err == nil {
			p.pauseAt = time.Now()
			p.state.Paused = true
		}
	}
	p.forceFinished = false // M21-r20
	st := p.snapshotLocked()
	p.mu.Unlock()
	p.notify(st)
	go p.waitCmd(seq, cmd)
	go p.syncPlayback(seq, pos)
	go p.watchdogStuck(seq, cmd, st.Duration) // M21-r20
	if progEntry != nil {
		// r61：渐进缓存未下完时 seek 换了播放器进程，重新挂上「下完切本地续播」
		go p.watchLocalReady(progEntry, seq)
	}
	return nil
}

// syncPlayback 等 ALSA 真正开始出声再把计时基准落到 pos。
// 缓冲期间 elapsed 冻结在 pos（见 elapsedLocked），屏幕歌词/进度不动，
// 出声瞬间重新起表，用户看到的就是"缓冲时时间不走，出声了才走"。
//
// r16 关键修复：旧版超时只有 12 秒，到点就强制起表——但真机上 24bit/48kHz
// FLAC 的 GStreamer 建链实测要 24 秒才到 RUNNING（OPEN 就 10 秒），12 秒时
// 声卡还在 SETUP，于是"时间开始走却没声音"。改为：
//   - 超时延长到 45 秒，覆盖无损格式的建链开销；
//   - 到点前必须 pcmRunning() 为真才起表，绝不在无声状态下解冻计时；
//   - 播放器进程若已退出（失败/EOS）则立即放弃，不再空等。
//
// UAC 等不走 card0 的场景检测不到 RUNNING，45 秒后兜底起表（与旧行为一致）。
func (p *Player) syncPlayback(seq uint64, pos float64) {
	// 先等旧进程彻底释放声卡，避免把上一次播放的 RUNNING 误判成新的。
	time.Sleep(900 * time.Millisecond)
	deadline := time.Now().Add(45 * time.Second)
	for time.Now().Before(deadline) {
		time.Sleep(200 * time.Millisecond)
		p.mu.Lock()
		alive := seq == p.seq && p.state.Playing && p.buffering
		procAlive := p.cmd != nil && p.cmd.ProcessState == nil
		pid := 0
		if p.cmd != nil && p.cmd.Process != nil {
			pid = p.cmd.Process.Pid
		}
		p.mu.Unlock()
		if !alive {
			return
		}
		if !procAlive {
			// 播放进程已退出：本次播放失败或提前 EOS，不要解冻计时制造假播放
			return
		}
		// r17：只认本进程占着 RUNNING，旧进程残留的 RUNNING 不算出声。
		// r22：再加上"频谱序号在推进"——文件源 RUNNING 要等缓冲区灌满（无损 4~5 秒），
		// 而音频数据一进解码链频谱就在写，用户听到前奏时界面也能立即变「正在播放」。
		if !p.audible(pid) {
			continue
		}
		p.mu.Lock()
		if seq == p.seq && p.buffering {
			p.buffering = false
			p.seeking = false
			p.started = time.Now().Add(-time.Duration(pos * float64(time.Second)))
			p.pauseSum = 0
			if p.state.Paused {
				p.pauseAt = time.Now()
			}
		}
		p.mu.Unlock()
		return
	}
	// 45 秒兜底：仅在声卡确实 RUNNING 时才起表；否则保持 buffering=true 继续等，
	// 避免"时间在走没声音"。另起一个轻量 goroutine 持续监听到真正出声或进程退出。
	p.mu.Lock()
	stillBuffering := seq == p.seq && p.state.Playing && p.buffering
	pid := 0
	if p.cmd != nil && p.cmd.Process != nil {
		pid = p.cmd.Process.Pid
	}
	p.mu.Unlock()
	if stillBuffering {
		if p.audible(pid) {
			p.startPlaybackAt(seq, pos)
		} else {
			go p.waitAndStart(seq, pos, pid, 120*time.Second)
		}
	}
}

// waitAndStart 在超时后继续等「本进程」占着声卡 RUNNING（最长 extra 时间），期间保持时间冻结。
func (p *Player) waitAndStart(seq uint64, pos float64, pid int, extra time.Duration) {
	deadline := time.Now().Add(extra)
	for time.Now().Before(deadline) {
		time.Sleep(300 * time.Millisecond)
		p.mu.Lock()
		alive := seq == p.seq && p.state.Playing && p.buffering
		procAlive := p.cmd != nil && p.cmd.ProcessState == nil
		p.mu.Unlock()
		if !alive || !procAlive {
			return
		}
		if p.audible(pid) {
			p.startPlaybackAt(seq, pos)
			return
		}
	}
}

// startPlaybackAt 把计时基准落到 pos 并解冻 buffering（真正出声时调用）。
func (p *Player) startPlaybackAt(seq uint64, pos float64) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if seq == p.seq && p.buffering {
		p.buffering = false
		p.seeking = false
		p.started = time.Now().Add(-time.Duration(pos * float64(time.Second)))
		p.pauseSum = 0
		if p.state.Paused {
			p.pauseAt = time.Now()
		}
	}
}

// specSeqNow 读频谱文件头两字节的序号（akuplayer 的音频探针每 80ms 递增一次）。
// 序号在推进 = 确实还有音频在解码；序号不动 = 解码已经停了。
func (p *Player) specSeqNow() (uint16, bool) {
	b, err := os.ReadFile(p.specPath)
	if err != nil || len(b) < 2 {
		return 0, false
	}
	return uint16(b[0])<<8 | uint16(b[1]), true
}

// auditStopped 在停止后抽查 3 秒（M21-r40）。
// 现场反馈「网页已显示停止，声音还响好几秒」，两种可能必须分开：
//   - 频谱序号还在推进 → 还有东西在解码（多实例 / 自动续播），是软件问题；
//   - 频谱序号立刻不动   → 播放链路真停了，剩下的声音只可能来自输出端缓冲
//     （某些声卡自身的 jitter buffer），软件无法清空。
//
// 只在异常时写日志，正常停止不占日志。
func (p *Player) auditStopped(pid int) {
	if pid <= 0 {
		return
	}
	base, ok := p.specSeqNow()
	if !ok {
		return
	}
	start := time.Now()
	for _, at := range []time.Duration{700 * time.Millisecond, 1800 * time.Millisecond, 3200 * time.Millisecond} {
		time.Sleep(time.Until(start.Add(at)))
		cur, ok2 := p.specSeqNow()
		if !ok2 {
			return
		}
		alive := false
		if _, err := os.Stat(fmt.Sprintf("/proc/%d", pid)); err == nil {
			alive = true
		}
		if cur != base || alive {
			log.Printf("[music] 停止后 %v：频谱 %d→%d，pid %d 存活=%v（仍在解码，非输出缓冲）",
				at, base, cur, pid, alive)
			base = cur
		}
	}
}

// primeSpectrum 记录当前频谱文件序号作为基线。
// 起播前调用，避免上一曲残留的序号被 audioFlowing() 当成"新曲正在出声"，
// 导致计时提前解冻（又变成"时间在走却没声音"）。
func (p *Player) primeSpectrum() {
	seq, ok := p.specSeqNow()
	if !ok {
		return
	}
	p.specMu.Lock()
	p.specSeq = seq
	p.specAt = time.Time{}
	p.specMu.Unlock()
}

// audioFlowing 判断 akuplayer 是否还在持续产出频谱数据。
//
// 频谱由 akufilter 在音频真正流过解码链时每 80ms 写一次（序号递增），
// 比 ALSA 的 state:RUNNING 更贴近「到底有没有声音」：
//   - 文件源刚建链时 ALSA 可能还在 OPEN/SETUP，RUNNING 要等缓冲区灌满，
//     真机实测无损格式要 4~5 秒；这期间用户已经听到前奏，界面却还写「缓存中」。
//   - USB 声卡（UAC 直放）不走 card0，ALSA 状态根本读不到，只能靠这个信号。
//
// 序号变化在 1.5 秒内即视为正在出声，与 Spectrum() 的"新鲜度"判据一致。
func (p *Player) audioFlowing() bool {
	b, err := os.ReadFile(p.specPath)
	if err != nil || len(b) < 2 {
		return false
	}
	seq := uint16(b[0])<<8 | uint16(b[1])
	p.specMu.Lock()
	defer p.specMu.Unlock()
	now := time.Now()
	if seq != p.specSeq {
		p.specSeq = seq
		p.specAt = now
		return true
	}
	return now.Sub(p.specAt) < 1500*time.Millisecond
}

// audible 汇总「现在真的有声音输出」的两个判据：本进程占着 ALSA RUNNING，
// 或频谱序号仍在推进（覆盖 RUNNING 滞后 / 非 card0 输出）。
func (p *Player) audible(pid int) bool {
	return pcmRunningFor(pid) || p.audioFlowing()
}

// alsaStatusPath 抽成变量，便于单测注入假的 ALSA 状态文件。
var alsaStatusPath = "/proc/asound/card0/pcm0p/sub0/status"

// pcmRunning 读 ALSA 播放子设备状态；路径不存在（PC 开发 / USB 声卡直放）时返回 false。
func pcmRunning() bool { return pcmRunningFor(0) }

// pcmRunningFor 判断「指定进程」是否真的占着 RUNNING 的 ALSA 子设备。
// r17 真机复现：手动点下一曲时旧进程刚被 Kill，ALSA 状态可能还是旧 PID 的
// RUNNING；只看 state 会误判成新曲已经出声，于是时间开始走但实际没声音。
// 状态文件里的 owner_pid 必须匹配当前播放器 PID 才认账；没有 owner_pid 的
// 环境（PC 开发 / USB 声卡直放）退化为只看 state。
func pcmRunningFor(pid int) bool {
	b, err := os.ReadFile(alsaStatusPath)
	if err != nil {
		return false
	}
	return alsaRunningForPID(string(b), pid)
}

// alsaRunningForPID 解析 ALSA status 文本，判断 RUNNING 是否属于 pid。
func alsaRunningForPID(status string, pid int) bool {
	if !strings.Contains(status, "state: RUNNING") {
		return false
	}
	if pid <= 0 {
		return true
	}
	for _, line := range strings.Split(status, "\n") {
		f := strings.Fields(line)
		// 形如：owner_pid   : 32673  → Fields = [owner_pid, :, 32673]
		if len(f) >= 3 && f[0] == "owner_pid" {
			owner, err := strconv.Atoi(f[len(f)-1])
			return err == nil && owner == pid
		}
	}
	return true // 老内核没有 owner_pid 字段时，退化为只看 state
}

// alsaOwnerPID 从 ALSA status 文本里取 owner_pid，取不到返回 -1。
func alsaOwnerPID(status string) int {
	for _, line := range strings.Split(status, "\n") {
		f := strings.Fields(line)
		if len(f) >= 3 && f[0] == "owner_pid" {
			if owner, err := strconv.Atoi(f[len(f)-1]); err == nil {
				return owner
			}
		}
	}
	return -1
}

// waitAudioReleased 等旧播放进程真正释放声卡。
// Kill 只是发信号，单核 ARM 上 ALSA 子设备从 RUNNING 退回 closed 需要几百毫秒；
// 新进程这时抢设备会拿到 "Device or resource busy" 直接退出（切歌无声）。
// 状态文件不存在（非 ALSA 环境）时不等待。
func waitAudioReleased(oldPID int, timeout time.Duration) {
	if oldPID <= 0 {
		return
	}
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		b, err := os.ReadFile(alsaStatusPath)
		if err != nil {
			return // PC 开发 / USB 声卡直放，没有 card0 状态文件
		}
		s := string(b)
		owner := alsaOwnerPID(s)
		if !strings.Contains(s, "state: RUNNING") || (owner >= 0 && owner != oldPID) {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	log.Printf("[music] 等待旧播放进程释放声卡超时 (pid=%d)", oldPID)
}

// shouldForceAdvance 判断播放进度是否已远超音频时长。
// 真机上 akuplayer 偶尔在 EOS 后不退出：ALSA 仍显示 RUNNING，但早已没有音频数据，
// elapsed 会一路越过 duration（现场实测 216 秒的歌走到 493 秒还在「播放中」），
// 用户听到的就是「卡了很久没声音」。超过曲长 8 秒即判定卡死，强制切下一曲。
func shouldForceAdvance(elapsed, dur float64) bool {
	return dur > 0 && elapsed > dur+8
}

// watchdogStuck 盯住当前播放进程：音频播完却卡在 EOS 时杀掉它，
// 让 waitCmd 走正常播完分支触发 auto_next，避免无声卡死和 GStreamer 空转拉高负载。
func (p *Player) watchdogStuck(seq uint64, cmd *exec.Cmd, dur float64) {
	if dur <= 0 {
		return
	}
	ticker := time.NewTicker(2 * time.Second)
	defer ticker.Stop()
	for range ticker.C {
		p.mu.Lock()
		alive := seq == p.seq && p.state.Playing && !p.state.Paused && !p.buffering
		sameCmd := p.cmd == cmd && cmd != nil
		elapsed := p.elapsedLocked(time.Now())
		p.mu.Unlock()
		// r22：这一曲已经结束（换歌 / 停止 / 进程已退出）就退出看门狗。
		// 旧实现只在"卡死"时才 return，正常播完的每一曲都会留下一个每 2 秒
		// 醒一次的 goroutine，长时间连播会累积（单核设备上尤其不该有）。
		if seq != p.seq || !sameCmd {
			return
		}
		if !alive || !shouldForceAdvance(elapsed, dur) {
			continue
		}
		log.Printf("[music] 播放卡死：进度 %.0fs 已超过曲长 %.0fs，强制结束并切下一曲", elapsed, dur)
		p.mu.Lock()
		if seq == p.seq {
			p.forceFinished = true
		}
		p.mu.Unlock()
		if cmd.Process != nil {
			_ = cmd.Process.Kill()
		}
		return
	}
}

func (p *Player) waitCmd(seq uint64, cmd *exec.Cmd) {
	err := cmd.Wait()
	p.mu.Lock()
	if seq != p.seq {
		p.mu.Unlock()
		return // 已被新的播放 / 跳转 / 停止取代
	}
	logText := ""
	if p.cmdLog != nil {
		logText = strings.TrimSpace(p.cmdLog.String())
	}
	p.cmd = nil
	p.cmdLog = nil
	p.stream = streamEntry{}
	// gst-play 遇到「音频设备被占用 / 取流失败」时仍可能以 0 退出，
	// 必须同时看 stderr 与真实存活时长，否则会被误判成「播完了，下一首」。
	hasErr := err != nil || strings.Contains(strings.ToUpper(logText), "ERROR")
	// M21-r20：看门狗因「播完卡死」主动 kill 的进程，err 会是 signal: killed，
	// 但这不是播放失败——按正常播完处理，避免误报错误、误累加失败计数。
	if p.forceFinished {
		p.forceFinished = false
		log.Printf("[music] 卡死进程已强制结束，按正常播完切下一曲")
		hasErr = false
	}
	finishedNormally := !hasErr && p.state.Status == "playing" &&
		time.Since(p.launchAt) > 1500*time.Millisecond
	queue := p.state.Queue
	// r62：下一首即使链接已过期，只要整首已在本地缓存池里就能直接 file:// 起播，
	// 不必再等控制端/兜底取链（浏览器锁屏/后台时这是最容易停播的场景）。
	nextCached := false
	if ni := p.state.Index + 1; !p.state.SingleShot && ni >= 0 && ni < len(queue) {
		nextCached = p.nextPlayableCached(queue[ni])
	}
	plan, streak := planExitCached(p.state, finishedNormally, hasErr, p.autoFailStreak, time.Now().Unix(), nextCached)
	p.autoFailStreak = streak
	p.state.Elapsed = 0
	p.state.AutoNext = plan.AutoNext
	if plan.AutoNext || plan.DirectNext {
		// r22：还有下一首要播（无论是 Go 直连还是交给控制端解析），**保持播放会话**，
		// 界面继续停在音乐面板显示「缓存下一首」，不要瞬间滑回电台、也不要闪一下「已停止」。
		// 控制端 1 秒内会领取 auto_next 并推新曲；20 秒没动静则回落停止。
		p.state.Playing = true
		p.state.Paused = false
		p.state.Status = "connecting"
		p.state.Error = ""
		p.buffering = true
		p.seeking = false
		p.basePos = 0
		p.started = time.Now()
	} else {
		p.state.Playing = false
		p.state.Paused = false
		p.buffering = false
		p.seeking = false
		switch {
		case hasErr && p.state.Status != "stopped":
			p.state.Status = "error"
			if err != nil {
				p.state.Error = err.Error()
			} else {
				p.state.Error = "播放启动失败（音频设备可能被占用或链接失效）"
			}
			if logText != "" {
				log.Printf("[music] gst-play: %s", logText)
			}
		default:
			p.state.Status = "stopped"
			p.state.Error = ""
		}
	}
	st := p.snapshotLocked()
	gen := p.seq
	p.mu.Unlock()
	p.notify(st)
	if err != nil {
		log.Printf("[music] 播放进程异常退出: %v", err)
	}
	if plan.DirectNext {
		log.Printf("[music] 下一首已有链接，直接衔接播放: %s", queue[plan.NextIdx].Name)
		go p.playQueuedNext(queue, plan.NextIdx)
		return
	}
	if plan.AutoNext {
		// r24：控制端可能在后台/已关闭，光等 20 秒会变成「放着放着没声音」。
		// 5 秒内没人送链接就用设备内置兜底自己取链接着播；r62：兜底取链期间
		// 自动延长等待（最多两次 ×25 秒），20 秒到点还有人在解析就不掐断。
		go p.fallbackResolveNext(gen, plan.NextIdx, fallbackResolveWait)
		go p.expireAutoNext(gen, nextWaitTimeout)
	}
}

// queueURLMaxAge 是队列里预解析链接的可用时限（秒）。网易 CDN 直链约 16 分钟
// 过期（预取缓存本身 8 分钟就失效）；留出余量，超过就当作过期链接重新取链，
// 避免 Go 直连硬播过期链接被迫降档。
const queueURLMaxAge = 8 * 60

// queueURLFresh 判断队列里保存的链接是否仍在可信期内。
// ResolvedAt 缺失（老数据 / 重启恢复）一律按过期处理：宁可在前端多音源重解析一次，
// 也不拿一条不知道还能不能用的链接直接起播。
func queueURLFresh(s Song, now int64) bool {
	if strings.TrimSpace(s.URL) == "" || s.ResolvedAt <= 0 {
		return false
	}
	if now <= 0 {
		now = time.Now().Unix()
	}
	return now-s.ResolvedAt <= queueURLMaxAge && s.ResolvedAt-now <= 60
}

// exitPlan 描述一首歌播完之后怎么走。
type exitPlan struct {
	AutoNext   bool // 请控制端解析下一首
	DirectNext bool // 下一首链接已在队列里，Go 自己接着播
	NextIdx    int
}

// planExit 决定一首歌结束后怎么走（纯函数，便于单测）：
//   - DirectNext：下一首已经有「新鲜」的播放链接（控制端预解析时回填且未过期）→
//     Go 直接接上，省掉「等浏览器轮询 → 再取链」的一次往返，衔接最快；
//   - AutoNext  ：下一首还没链接或链接已过期 → 置 auto_next 请控制端用全部音源
//     重新解析（r59：过期链接硬播会触发 Go 兜底，旧兜底只能拿 320k，母带会被降档）；
//   - 两个都 false：队列到底 / 连续失败达上限 → 停下。
func planExit(st State, finishedNormally, hasErr bool, streak int, now int64) (exitPlan, int) {
	return planExitCached(st, finishedNormally, hasErr, streak, now, false)
}

// planExitCached 是 planExit 的 r62 扩展：nextCached 表示下一首整首已在本地
// 缓存池里（即使 URL 过期/为空也能直接 file:// 播放），此时同样直接衔接。
func planExitCached(st State, finishedNormally, hasErr bool, streak int, now int64, nextCached bool) (exitPlan, int) {
	nextIdx := st.Index + 1
	hasNext := nextIdx < len(st.Queue)
	if st.SingleShot {
		// r41：单曲模式（语音点歌）放完就停。队列还留着，用户说「下一首」
		// 仍然能切；只是别自作主张地把搜索结果当连播列表。
		hasNext = false
		nextIdx = -1
	}
	autoNext, streak := autoNextDecision(finishedNormally, hasErr, hasNext, streak)
	direct := autoNext && hasNext && (nextCached || queueURLFresh(st.Queue[nextIdx], now))
	if direct {
		autoNext = false
	}
	return exitPlan{AutoNext: autoNext, DirectNext: direct, NextIdx: nextIdx}, streak
}

// playQueuedNext 是 r22 的「零往返衔接」：队列里下一首已经有 URL（控制端预解析
// 时回填），当前曲播完直接起播，不走浏览器解析。失败则把 auto_next 交还控制端，
// 由它按老路径重试解析，避免整条链路停住。
func (p *Player) playQueuedNext(queue []Song, idx int) {
	if err := p.Play(queue[idx], queue, idx); err != nil {
		log.Printf("[music] 直连衔接失败，交回控制端解析: %s (%v)", queue[idx].Name, err)
		p.mu.Lock()
		// 只有失败后状态仍停在这次尝试的曲目上（没有被用户点别的歌覆盖）才交还。
		same := p.state.Song != nil && p.state.Song.URL == queue[idx].URL && !p.state.Playing
		if same {
			p.state.AutoNext = true
			p.state.Playing = true
			p.state.Status = "connecting"
			p.buffering = true
			p.seeking = false
		}
		st := p.snapshotLocked()
		p.mu.Unlock()
		p.notify(st)
	}
}

// shouldExpireNextWait 判断「等下一首」的超时是否该真正停下。
// r24 的坑：控制端可能已经 ClaimAutoNext 领走了 auto_next（AutoNext 被清成 false），
// 却因为页面在后台 / 音源全挂没把链接推回来。旧逻辑 `!AutoNext 就返回` 会放过这种
// 状态，设备就永久停在 connecting + buffering 且一点声音都没有——现场表现就是
// 「放着放着没声音」，界面还显示播放中 / 缓存中。
func shouldExpireNextWait(autoNext, playing, buffering bool, elapsed float64) bool {
	if !playing {
		return false
	}
	if elapsed > 0.5 {
		return false // 已经有进度，说明下一首真在放，别打断
	}
	return autoNext || buffering
}

// r62：等下一首与控制端解析的时间预算。
const (
	nextWaitTimeout     = 20 * time.Second // 控制端原定等待窗口
	fallbackResolveWait = 5 * time.Second  // 让控制端先来，之后设备兜底接管
	fallbackExtendWait  = 25 * time.Second // 兜底正在取链时每次延长的窗口
	fallbackMaxExtend   = 2                // 最多延长次数，兜底卡死也不会永远等
)

// shouldExtendNextWait 判断「等下一首」是否应因内置兜底正在取链而延长。
func shouldExtendNextWait(fallbackBusy bool, extended, max int) bool {
	return fallbackBusy && extended < max
}

// renewedExtendState 是 r64 的续期计数规则：兜底换了下一首候选（step 变化）
// 就清零重新计，同一首一直卡着则照旧受 max 上限约束。
func renewedExtendState(busy bool, step, lastStep, extended int) (int, int) {
	if busy && step != lastStep {
		return step, 0
	}
	return lastStep, extended
}

// needFallbackResolve（r62）：下一首 URL 为空、缺失解析时间或已过期时，
// 设备兜底都应接管重新取链（旧逻辑只看 URL 为空，过期链接会让兜底直接返回，
// 20 秒后停播）。
func needFallbackResolve(s Song, now int64) bool {
	return strings.TrimSpace(s.URL) == "" || !queueURLFresh(s, now)
}

// expireAutoNext 防止「控制端不在线」时状态永久停在「缓存下一首」：
// 过了给控制端的解析窗口还没人领取，就真正停下（Active 仍保留，面板不跳电台，
// 用户点播放可以继续）。
// r62：若设备内置兜底正在取链（母带多源解析可能要 10~20 秒），到点不掐断，
// 每次再给 25 秒，最多延两次；兜底结束仍未成功则照旧停止。
func (p *Player) expireAutoNext(gen uint64, wait time.Duration) {
	deadline := time.Now().Add(wait)
	extended := 0
	lastStep := -1
	for {
		if d := time.Until(deadline); d > 0 {
			time.Sleep(d)
		}
		p.mu.Lock()
		if gen != p.seq || !shouldExpireNextWait(p.state.AutoNext, p.state.Playing, p.buffering, p.state.Elapsed) {
			p.mu.Unlock()
			return
		}
		busy := p.fallbackBusy && p.fallbackBusyGen == gen
		// r64：兜底开始试下一首候选曲目，说明它还在推进而不是卡死，
		// 续期次数清零重新给（每首最多两次 ×25 秒）。
		lastStep, extended = renewedExtendState(busy, p.fallbackStep, lastStep, extended)
		if shouldExtendNextWait(busy, extended, fallbackMaxExtend) {
			extended++
			deadline = time.Now().Add(fallbackExtendWait)
			log.Printf("[music] 内置兜底正在取链，等待下一首超时延长 %d 秒（第 %d/%d 次）",
				int(fallbackExtendWait.Seconds()), extended, fallbackMaxExtend)
			p.mu.Unlock()
			continue
		}
		log.Printf("[music] 等待下一首超时（控制端未送链接），停止播放")
		p.state.AutoNext = false
		p.state.Playing = false
		p.state.Status = "stopped"
		p.state.Error = ""
		p.buffering = false
		p.seeking = false
		st := p.snapshotLocked()
		p.mu.Unlock()
		p.notify(st)
		return
	}
}

// fallbackResolveNext 是 r24 的「控制端缺席兜底」：当前曲播完、队列里下一首
// 还没有链接时，等 wait 让控制端先来（有控制端时它的 Play 会 +1 代次，本函数自动失效），
// 没人来就用设备内置兜底取链自己接上，避免整条播放链停住。
func (p *Player) fallbackResolveNext(gen uint64, idx int, wait time.Duration) {
	time.Sleep(wait)

	p.mu.Lock()
	// r62：URL 为空或已过期都要兜底接管（过期链接直接硬播会 403 再被降档）。
	ok := gen == p.seq && p.state.Playing && idx == p.state.Index+1 &&
		idx < len(p.state.Queue) &&
		needFallbackResolve(p.state.Queue[idx], time.Now().Unix())
	var next Song
	var queue []Song
	if ok {
		next = p.state.Queue[idx]
		queue = append([]Song(nil), p.state.Queue...)
	}
	p.mu.Unlock()
	if !ok {
		return // 控制端已经接手 / 用户点了别的歌 / 队列已经变了
	}

	// r62：等待期间预取可能已经把下一首整首缓存下来，链接过期也不影响本地播放，
	// 直接 file:// 起播，省掉一次网络取链。
	if p.nextPlayableCached(next) {
		log.Printf("[music] 下一首已完整缓存，跳过取链直接本地续播: %s", next.Name)
		// 同步调用：Play 开头立刻推进代次，堵住「兜底刚成功、超时正好到点」的竞争。
		p.playQueuedNext(queue, idx)
		return
	}

	// 标记兜底进行中：expireAutoNext 看到后会把 20 秒超时往后延，避免把即将
	// 返回的解析结果掐掉。
	p.mu.Lock()
	if gen != p.seq || !p.state.Playing {
		p.mu.Unlock()
		return
	}
	p.fallbackBusy = true
	p.fallbackBusyGen = gen
	p.fallbackStep = 0
	p.mu.Unlock()
	defer func() {
		p.mu.Lock()
		if p.fallbackBusyGen == gen {
			p.fallbackBusy = false
		}
		p.mu.Unlock()
	}()

	res, err := p.resolveFallback(next, true)
	if err != nil || strings.TrimSpace(res.Song.URL) == "" {
		if err != nil {
			log.Printf("[music] 内置兜底取链失败（%s）: %v", next.Name, err)
		}
		// r64：兜底也拿不到链（典型：控制端浏览器不在线，队列后面都是没预解析的
		// 网易 VIP 曲）。旧逻辑只跳到「已经带链接 / 已缓存」的歌，后面全没链接时
		// 只能停下——现场「放着放着停掉，播放列表还有很多没放」。
		// 现在顺着队列往后逐首兜底取链（同名同歌手同版本校验不变，不降档），
		// 取不到的那几首跳过，接上下一首能播的。
		p.fallbackResolveAhead(gen, idx)
		return
	}

	p.mu.Lock()
	if gen != p.seq || !p.state.Playing {
		p.mu.Unlock()
		return
	}
	queue = append([]Song(nil), p.state.Queue...)
	queue[idx] = res.Song
	p.mu.Unlock()

	log.Printf("[music] 控制端未送链接，内置兜底接上下一首: %s", res.Song.Name)
	p.playQueuedNext(queue, idx)
}

// fallbackResolveAhead 是 r64 的「跳过取不到链的歌继续放」：顺着队列从 from+1
// 往后找下一首能播的歌。已经完整缓存或链接仍新鲜的直接接上（零网络开销），
// 否则逐首走兜底取链；每首试之前都核对代次，用户中途点歌 / 切歌立刻让位。
// 总耗时受 skipResolveBudget 限制，单首受 skipPerSongBudget 限制，不会永远卡住。
func (p *Player) fallbackResolveAhead(gen uint64, from int) {
	deadline := time.Now().Add(skipResolveBudget)
	tried := 0
	for j := from + 1; ; j++ {
		p.mu.Lock()
		if gen != p.seq || !p.state.Playing {
			p.mu.Unlock()
			return
		}
		if j >= len(p.state.Queue) {
			p.mu.Unlock()
			log.Printf("[music] 队列已到末尾，兜底往后试了 %d 首都取不到链，停止连播", tried)
			return
		}
		queue := append([]Song(nil), p.state.Queue...)
		p.mu.Unlock()

		cand := queue[j]
		if p.nextPlayableCached(cand) || queueURLFresh(cand, time.Now().Unix()) {
			log.Printf("[music] 兜底跳过 %d 首无链接曲目，接上可播曲目: %s", j-from-1, cand.Name)
			p.playQueuedNext(queue, j)
			return
		}
		if time.Now().After(deadline) {
			log.Printf("[music] 兜底往后取链超时（已试 %d 首），放弃连播", tried)
			return
		}
		tried++
		p.mu.Lock()
		if gen != p.seq || !p.state.Playing {
			p.mu.Unlock()
			return
		}
		p.fallbackStep++ // 让 expireAutoNext 知道兜底在推进，重置续期计数
		p.mu.Unlock()

		res, err := p.resolveWithBudget(cand, skipPerSongBudget)
		if err != nil || strings.TrimSpace(res.URL) == "" {
			if err != nil {
				log.Printf("[music] 兜底跳过无链接曲目（%s）: %v", cand.Name, err)
			}
			continue
		}
		p.mu.Lock()
		if gen != p.seq || !p.state.Playing || j >= len(p.state.Queue) {
			p.mu.Unlock()
			return
		}
		queue = append([]Song(nil), p.state.Queue...)
		queue[j] = res
		p.mu.Unlock()
		log.Printf("[music] 兜底跳过 %d 首无链接曲目，接上: %s", j-from-1, res.Name)
		p.playQueuedNext(queue, j)
		return
	}
}

// maxAutoFailStreak 是连续播放失败仍自动切歌的上限。
// 正常播完会清零；只有连续这么多首都「启动后异常退出」才停止，
// 避免整队列坏链时设备与控制在 auto_next 上无限来回空转。
const maxAutoFailStreak = 5

// autoNextDecision 决定播放结束后是否请求控制端切下一曲，并返回新的连续失败计数。
// finishedNormally：正常播完；hasErr：启动后异常退出；hasNext：队列还有下一首。
// 正常播完或失败但未达上限 → 切下一曲；连续失败达上限 → 停下（由调用方置 error 状态）。
func autoNextDecision(finishedNormally, hasErr, hasNext bool, streak int) (bool, int) {
	if finishedNormally {
		return hasNext, 0 // 成功播完清零，重新给足失败额度
	}
	if !hasErr {
		return false, streak // 用户主动停止等，不切歌、不动计数
	}
	streak++
	if !hasNext || streak >= maxAutoFailStreak {
		return false, streak
	}
	return true, streak
}

// skipIndex 计算切歌目标下标，到头循环；cur<0（尚未开播）时按方向取首尾。
func skipIndex(cur, delta, n int) int {
	if n <= 0 {
		return -1
	}
	if cur < 0 {
		if delta > 0 {
			cur = -1
		} else {
			cur = 0
		}
	}
	idx := (cur + delta) % n
	if idx < 0 {
		idx += n
	}
	return idx
}

// skipAttempts 给出「取链失败继续跳」的候选次序：从当前曲按方向依次往后，
// 最多 n-1 个（整队列绕一圈但不再回到当前曲）；队列只有一首时退回当前这首，
// 允许重试一次（例如刚换过音源）。纯函数，便于单测。
func skipAttempts(cur, delta, n int) []int {
	if n <= 0 || delta == 0 {
		return nil
	}
	limit := n - 1
	if limit < 1 {
		limit = 1
	}
	out := make([]int, 0, limit)
	i := cur
	for k := 0; k < limit; k++ {
		i = skipIndex(i, delta, n)
		if i < 0 {
			break
		}
		out = append(out, i)
	}
	return out
}

// resolveWithBudget 给机身按键的兜底取链加一层硬上限。ResolveFallback 内部
// 要按档位挨个试（每档一次 HTTP 往返），坏链实测 15 秒才回，按键听起来就像
// 「没反应」。超预算就放弃这一首、继续跳下一首；后台那串请求自己会超时结束。
func (p *Player) resolveWithBudget(s Song, d time.Duration) (Song, error) {
	type res struct {
		s   Song
		err error
	}
	ch := make(chan res, 1)
	go func() {
		rs, err := p.ResolveFallback(s)
		ch <- res{rs, err}
	}()
	select {
	case r := <-ch:
		return r.s, r.err
	case <-time.After(d):
		return Song{}, fmt.Errorf("取链超时（%.0f 秒内没拿到链接）", d.Seconds())
	}
}

// skipResolveBudget 是机身按键连续跳过坏链的总时间预算。
// 队列里可能有几十首，每首都去 ResolveFallback 会拖到几分钟，
// 按键像是"没反应"；超过预算就放弃并如实报错。
const skipResolveBudget = 25 * time.Second

// skipPerSongBudget 是单首曲目取链的硬上限（见 resolveWithBudget）。
const skipPerSongBudget = 8 * time.Second

// Skip 用机身音量键切歌，delta=+1 下一曲 / -1 上一曲（到头循环）。
// 队列里的歌曲通常只有元数据、没有可直接播放的 URL（URL 由控制端浏览器
// 里的自定义音源解析），所以这里走 Go 兜底取链，浏览器不在线也能切歌。
// 解析出的结果写回队列副本，来回切歌不再重复请求上游。
//
// r19：这一首取不到链接就继续按同方向找下一首，不停在原来那首上
// （现场「点下一首没反应，还在唱上一首」）。最多绕队列一圈（除当前这首），
// 整队列都取不到链才报错；期间当前曲一直没被停掉，所以失败不会把音乐弄哑。
func (p *Player) Skip(delta int) error {
	if delta == 0 {
		return nil
	}
	p.skipMu.Lock()
	defer p.skipMu.Unlock()

	st := p.State()
	n := len(st.Queue)
	if n == 0 {
		return errors.New("播放列表为空")
	}
	deadline := time.Now().Add(skipResolveBudget)
	var lastErr error
	var lastSong string
	for _, idx := range skipAttempts(st.Index, delta, n) {
		song := st.Queue[idx]
		// r62：整首已在本地缓存池时不需要取链，哪怕链接过期也能直接 file:// 起播。
		cached := p.nextPlayableCached(song)
		// r59：过期 / 来源不明的链接不再直接硬播（会先 403 再被旧兜底降成 320k），
		// 清掉后按原档位重新解析。
		if !cached && !queueURLFresh(song, time.Now().Unix()) {
			song.URL = ""
			if time.Now().After(deadline) {
				lastErr = errors.New("取链超时")
				break
			}
			resolved, err := p.resolveWithBudget(song, skipPerSongBudget)
			if err != nil {
				lastErr = err
				lastSong = song.Name
				log.Printf("[music] 机身按键切歌跳过《%s》: %v", song.Name, err)
				continue
			}
			song = resolved
		}
		queue := append([]Song(nil), st.Queue...)
		queue[idx] = song
		log.Printf("[music] 机身按键切歌: %+d → [%d/%d] %s - %s",
			delta, idx+1, n, song.Name, song.Singer)
		return p.Play(song, queue, idx)
	}
	if lastErr == nil {
		lastErr = errors.New("没有可播放的下一首")
	}
	return fmt.Errorf("队列里没有能播的曲目（最后尝试《%s》取链失败: %v）", lastSong, lastErr)
}

// TogglePause 用 SIGSTOP/SIGCONT 暂停与恢复 GStreamer 进程。
// SIGSTOP 让 ALSA 立刻停止出声，恢复后从缓冲继续，不需要重新取链。
func (p *Player) TogglePause() error {
	p.mu.Lock()
	if !p.state.Playing || p.cmd == nil || p.cmd.Process == nil {
		p.mu.Unlock()
		return errors.New("当前未在播放")
	}
	pid := p.cmd.Process.Pid
	if p.state.Paused {
		if err := resumeProcess(pid); err != nil {
			p.mu.Unlock()
			return err
		}
		p.pauseSum += time.Since(p.pauseAt)
		p.state.Paused = false
	} else {
		if err := pauseProcess(pid); err != nil {
			p.mu.Unlock()
			return err
		}
		p.pauseAt = time.Now()
		p.state.Paused = true
	}
	st := p.snapshotLocked()
	p.mu.Unlock()
	p.notify(st)
	return nil
}

// Stop 停止播放并清空流代理令牌。
func (p *Player) Stop() error {
	p.mu.Lock()
	p.autoFailStreak = 0 // 用户主动停止，重新给足自动跳过的失败额度
	pid := 0
	if p.cmd != nil && p.cmd.Process != nil {
		pid = p.cmd.Process.Pid
	}
	elapsed := p.state.Elapsed
	// r61：停止时中止当前曲还没下完的渐进缓存（母带 100MB+，别在待机时偷偷继续拉）
	if p.cache != nil && p.stream.song.ID != "" {
		p.cache.abortSong(p.stream.song)
	}
	p.stopLocked()
	st := p.snapshotLocked()
	p.mu.Unlock()
	log.Printf("[music] 停止: pid=%d 已播 %.1fs", pid, elapsed)
	p.notify(st)
	go p.auditStopped(pid)
	return nil
}

func (p *Player) stopLocked() {
	p.seq++
	if p.cmd != nil && p.cmd.Process != nil {
		// M21-r40：不再先 SIGCONT。暂停态下点停止时，SIGCONT 会让 alsasink
		// 先把缓冲推一段出去再被 SIGKILL，听起来像"按了停止还漏一声"。
		// SIGKILL 对已 STOP 的进程同样立即生效，直接杀最干净。
		_ = p.cmd.Process.Kill()
	}
	p.cmd = nil
	p.stream = streamEntry{}
	p.fallbackBusy = false
	p.buffering = false
	p.seeking = false
	p.cachePct.Store(0) // r26：会话结束，进度归零
	p.state.Active = false
	p.state.Playing = false
	p.state.Paused = false
	p.state.Status = "stopped"
	p.state.Error = ""
	p.state.Elapsed = 0
	p.state.AutoNext = false
	resetAlsaPos() // r44：上一首的声卡播放位置不能算到下一首头上
	p.lastHeard = 0
}

// ---------------- LRC 解析 ----------------

// lrcMetaPrefixes 是公开 LRC 里常见的制作信息，不是歌词正文。
// GDAPI 等接口会把 [00:00.00] 作曲 : / [00:01.00] 作词 : / [00:02.00] 编曲 :
// 混进时间轴；不过滤的话，开播前二十多秒屏幕上一直显示「编曲 : 屠颖」而不是歌词。
var lrcMetaPrefixes = []string{
	"作词", "作曲", "编曲", "演唱", "制作", "监制", "出品", "发行", "混音", "录音",
	"母带", "配唱",
	"词:", "词：", "曲:", "曲：", "OP:", "OP：", "SP:", "SP：", "版权",
	"Lyric", "Composer", "Arranger", "Producer", "Mixing", "Mastering",
}

// lrcCreditWords 是乐器 / 演奏者署名里的「角色名」。这些词必须以冒号开头
// 才算制作信息 —— 直接按前缀匹配会误杀正文（「鼓起勇气」「钢琴上的灰尘」）。
var lrcCreditWords = []string{
	"吉他", "贝斯", "鼓", "键盘", "弦乐", "钢琴", "和声", "合声", "人声", "伴唱",
	"打击乐", "小提琴", "大提琴", "长笛", "萨克斯", "笛子", "古筝", "二胡", "琵琶",
	"Guitar", "Bass", "Drums", "Piano", "Strings", "Vocals", "Program",
}

func isLRCMeta(text string) bool {
	for _, prefix := range lrcMetaPrefixes {
		if strings.HasPrefix(text, prefix) {
			return true
		}
	}
	// r44：「吉他：蔡科俊」「鼓：陈柏州」这类署名，冒号前是乐器名才认。
	// 《晴天》的 LRC 开头就有三行，不过滤的话屏幕前 30 秒全是乐手名字。
	if i := strings.IndexAny(text, "：:"); i > 0 && i <= 12 {
		head := strings.TrimSpace(text[:i])
		if len([]rune(head)) > 8 {
			return false
		}
		for _, w := range lrcCreditWords {
			// 前缀匹配：「和声编写：周杰伦」也算（head 只有 4 个字）；
			// 正文「合声唱起来」没有冒号，根本走不到这里。
			if strings.HasPrefix(strings.ToLower(head), strings.ToLower(w)) {
				return true
			}
		}
	}
	return false
}

// looksLikeLRCHeader 判断这一行是不是「歌名 - 歌手」这种文件头。
// 网易的 LRC 第一行常常是 [00:00.00]晴天 - 周杰伦 (Jay Chou)，一直挂到
// 第一句真正开唱（实测《晴天》要挂 11 秒），屏幕上看就是「歌词不对」。
// 只在开头 25 秒内、且两侧都很短、不带中文句读时才当文件头丢掉——
// 正文里真有「 - 」的长句（比如副歌）不会命中。
func looksLikeLRCHeader(text string, t float64) bool {
	if t > 25 {
		return false
	}
	i := strings.Index(text, " - ")
	if i <= 0 || i >= len(text)-3 {
		return false
	}
	left, right := text[:i], text[i+3:]
	if len([]rune(left)) > 24 || len([]rune(right)) > 24 {
		return false
	}
	return !strings.ContainsAny(text, "，。！？、；：,?!;\"'“”")
}

// ParseLRC 解析标准 LRC：支持一行多个时间标签，跳过 [ti:/ar:/offset:] 标签
// 与「作曲 / 作词 / 编曲」这类制作信息行。
//
// r44：真正支持 [offset:±N]（毫秒）。旧版只是「跳过」这个标签，于是带非 0
// offset 的歌词整首偏移——压制工具用它做过对齐，最多见过 ±2 秒的，
// 表现出来就是「歌词和音乐完全对不上」。
func ParseLRC(text string) []LyricLine {
	var out []LyricLine
	norm := strings.ReplaceAll(text, "\r\n", "\n")
	shift := lrcShiftSeconds(norm)
	for _, raw := range strings.Split(norm, "\n") {
		rest := strings.TrimSpace(raw)
		var times []float64
		for strings.HasPrefix(rest, "[") {
			end := strings.IndexByte(rest, ']')
			if end < 0 {
				break
			}
			t, ok := parseLRCTime(rest[1:end])
			if !ok {
				break
			}
			times = append(times, t)
			rest = rest[end+1:]
		}
		if len(times) == 0 {
			continue
		}
		txt := strings.TrimSpace(rest)
		if txt == "" || isLRCMeta(txt) {
			continue
		}
		for _, t := range times {
			if v := t + shift; v > 0 {
				t = v
			} else {
				t = 0
			}
			// r44：开头的「歌名 - 歌手」文件头不是歌词，别在屏幕上挂十几秒。
			if looksLikeLRCHeader(txt, t) {
				continue
			}
			out = append(out, LyricLine{Time: t, Text: txt})
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Time < out[j].Time })
	return out
}

// lrcShiftSeconds 取 [offset:±N] 标签（毫秒）换算成秒。
// 按通行约定，正值表示歌词整体提前（时间轴减去该值）；非 0 的多是压制
// 工具对齐用，中文歌词里常见的是 0 或 ±几百毫秒。
func lrcShiftSeconds(text string) float64 {
	i := strings.Index(strings.ToLower(text), "[offset:")
	if i < 0 {
		return 0
	}
	rest := text[i+len("[offset:"):]
	j := strings.IndexByte(rest, ']')
	if j < 0 {
		return 0
	}
	n, err := strconv.Atoi(strings.TrimSpace(rest[:j]))
	if err != nil || n == 0 {
		return 0
	}
	return -float64(n) / 1000
}

func parseLRCTime(s string) (float64, bool) {
	parts := strings.SplitN(s, ":", 2)
	if len(parts) != 2 {
		return 0, false
	}
	m, e1 := strconv.Atoi(strings.TrimSpace(parts[0]))
	sec, e2 := strconv.ParseFloat(strings.TrimSpace(parts[1]), 64)
	if e1 != nil || e2 != nil {
		return 0, false
	}
	return float64(m)*60 + sec, true
}

// ---------------- HTTP 路由 ----------------

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	_ = json.NewEncoder(w).Encode(v)
}

func decodeJSON(r *http.Request, v any) error {
	defer r.Body.Close()
	return json.NewDecoder(io.LimitReader(r.Body, 8<<20)).Decode(v)
}

// Register 把音乐相关路由挂到主 mux 上。
func (p *Player) Register(m *http.ServeMux) {
	m.HandleFunc("GET /api/music/status", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, p.State())
	})
	// M22-r11：控制台大碟片封面（302 到 CDN，图片字节不占设备带宽）。
	m.HandleFunc("GET /api/music/cover", p.handleCover)
	m.HandleFunc("POST /api/music/play", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Song  Song   `json:"song"`
			Queue []Song `json:"queue"`
			Index int    `json:"index"`
			// Single=true：这一首放完就停（语音点歌）。不带则连播队列。
			Single bool `json:"single"`
		}
		if err := decodeJSON(r, &body); err != nil {
			writeJSON(w, map[string]any{"ok": false, "error": err.Error()})
			return
		}
		// r59：这次点播的链接是前端刚解析出来的，按设备时间盖章（时钟偏差不影响
		// 新鲜度判断）；队列里其它曲目沿用它们各自回填时盖的时间。
		if body.Song.URL != "" {
			body.Song.ResolvedAt = time.Now().Unix()
		}
		play := p.Play
		if body.Single {
			play = p.PlayOnce
		}
		if err := play(body.Song, body.Queue, body.Index); err != nil {
			writeJSON(w, map[string]any{"ok": false, "error": err.Error()})
			return
		}
		writeJSON(w, map[string]any{"ok": true, "state": p.State()})
	})
	m.HandleFunc("POST /api/music/pause", func(w http.ResponseWriter, r *http.Request) {
		if err := p.TogglePause(); err != nil {
			writeJSON(w, map[string]any{"ok": false, "error": err.Error()})
			return
		}
		writeJSON(w, map[string]any{"ok": true, "state": p.State()})
	})
	m.HandleFunc("POST /api/music/stop", func(w http.ResponseWriter, r *http.Request) {
		_ = p.Stop()
		// M21-r40：不再回整个 state。它带着整条队列的歌词（30KB+），
		// 单核上序列化 + 传输要几十毫秒，而前端只判断 ok，状态另有 /status 与 WS。
		writeJSON(w, map[string]any{"ok": true})
	})
	m.HandleFunc("POST /api/music/seek", func(w http.ResponseWriter, r *http.Request) {
		// 同时支持 ?pos= 与 JSON body，方便 curl 验收和前端调用。
		var pos float64
		if v := r.URL.Query().Get("pos"); v != "" {
			pos, _ = strconv.ParseFloat(v, 64)
		} else {
			var body struct {
				Pos float64 `json:"pos"`
			}
			if err := decodeJSON(r, &body); err != nil {
				writeJSON(w, map[string]any{"ok": false, "error": err.Error()})
				return
			}
			pos = body.Pos
		}
		if err := p.Seek(pos); err != nil {
			writeJSON(w, map[string]any{"ok": false, "error": err.Error()})
			return
		}
		writeJSON(w, map[string]any{"ok": true, "state": p.State(), "pos": pos})
	})
	p.registerSources(m)
	p.registerNet(m)
	p.registerCharts(m)  // M21-r2：排行榜 / 歌单
	p.registerLibrary(m) // M21-r3：最近播放 / 收藏
	p.registerUI(m)      // M21-r4：跨端界面状态 / 播放队列
	p.registerEQ(m)      // M21-r7：10 段 EQ 预设 / 自定义
	p.registerRepo(m)    // M21-r8：内置 ikun 音源仓库 + 批量导入
	m.HandleFunc("GET /api/music/spectrum", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, map[string]any{"ok": true, "bands": p.Spectrum()})
	})
}
