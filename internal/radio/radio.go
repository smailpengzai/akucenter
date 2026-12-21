// Package radio 复刻 akumanager 的网络收音机：电台表 + 播放控制 + 状态。
//
// 与 akumanager 原版的差异：
//   - 播放器可插拔：优先 mpv，设备没装 mpv 时自动用系统已有的
//     gst-launch-1.0 playbin（HLS/AAC → alsasink），保证真的能出声。
//   - 电台表远端失败时回落到本地缓存，再回落到 /opt/aku/fm/fm.json，
//     不再因为一个公网 IP 挂掉就整个列表不可用。
//   - 状态里带 format / 来源 / 频道序号 / 播放时长 / 后端，供 fb0 页面展示。
package radio

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"os/exec"
	"sync"
	"time"
)

// ErrBlocked 表示资源仲裁器拒绝本次播放（有更高优先级功能占用喇叭）。
// HTTP 层据此返回 409，而不是笼统的 500。
var ErrBlocked = errors.New("资源被占用")

const (
	DefaultListURL   = "http://39.100.76.89:28080/download/other/fm.json"
	DefaultCachePath = "/opt/aku/akucenter/fm.json"
	DefaultFallback  = "/opt/aku/fm/fm.json"
	listTTL          = 10 * time.Minute
	listFetchTimeout = 6 * time.Second
)

type Channel struct {
	Name   string `json:"name"`
	Format string `json:"format"`
	URL    string `json:"url"`
}

type StationList struct {
	RadioName  string    `json:"radioname"`
	UpdateTime string    `json:"updatetime"`
	Channels   []Channel `json:"channels"`
}

// State 同时供 Web 控制台与 fb0「正在播放」页使用。
type State struct {
	Playing    bool   `json:"is_playing"`
	Name       string `json:"name"`
	URL        string `json:"url"`
	Format     string `json:"format"`
	Source     string `json:"source"`
	Status     string `json:"status"` // idle / connecting / playing / stopped / error
	Error      string `json:"error,omitempty"`
	Backend    string `json:"backend"`
	Index      int    `json:"index"` // 1-based，0 表示未知
	Total      int    `json:"total"`
	Elapsed    string `json:"elapsed"`
	RadioName  string `json:"radio_name"`
	UpdateTime string `json:"update_time"`
	ListFrom   string `json:"list_from"`
}

type Player struct {
	ListURL      string
	CachePath    string
	FallbackPath string
	// OnChange 在播放/停止/异常退出时触发，用来驱动屏幕自动切到「正在播放」页。
	OnChange func(State)
	// Guard 由资源仲裁器注入：开播前检查喇叭是否被更高优先级功能占用。
	// 返回 nil 才允许启动播放器，避免「点了播放又被立刻掐掉」。
	Guard func() error

	mu          sync.Mutex
	list        StationList
	listFrom    string
	listFetched time.Time
	cmd         *exec.Cmd
	backend     string
	name        string
	url         string
	format      string
	index       int
	started     time.Time
	status      string
	errText     string
}

func New() *Player {
	return &Player{
		ListURL: DefaultListURL, CachePath: DefaultCachePath,
		FallbackPath: DefaultFallback, status: "idle",
	}
}

// ---------------- 电台表 ----------------

// List 带 TTL 缓存；force=true 时强制回源。
func (p *Player) List(force bool) (StationList, string, error) {
	p.mu.Lock()
	if !force && len(p.list.Channels) > 0 && time.Since(p.listFetched) < listTTL {
		l, from := p.list, p.listFrom
		p.mu.Unlock()
		return l, from, nil
	}
	url, cache, fallback := p.ListURL, p.CachePath, p.FallbackPath
	p.mu.Unlock()

	if l, err := fetchRemote(url); err == nil && len(l.Channels) > 0 {
		if b, e := json.MarshalIndent(l, "", "  "); e == nil {
			_ = os.WriteFile(cache, b, 0o644)
		}
		p.mu.Lock()
		p.list, p.listFrom, p.listFetched = l, "remote", time.Now()
		p.mu.Unlock()
		return l, "remote", nil
	} else if err != nil {
		log.Printf("电台表回源失败(%v)，改用本地缓存", err)
	}
	for _, f := range []string{cache, fallback} {
		if l, err := readList(f); err == nil && len(l.Channels) > 0 {
			p.mu.Lock()
			p.list, p.listFrom, p.listFetched = l, f, time.Now()
			p.mu.Unlock()
			return l, f, nil
		}
	}
	p.mu.Lock()
	if len(p.list.Channels) > 0 {
		l, from := p.list, p.listFrom
		p.mu.Unlock()
		return l, from, nil
	}
	p.mu.Unlock()
	return StationList{}, "", fmt.Errorf("电台表不可用（远端与本地缓存均失败）")
}

func fetchRemote(url string) (StationList, error) {
	var l StationList
	client := &http.Client{Timeout: listFetchTimeout}
	resp, err := client.Get(url)
	if err != nil {
		return l, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return l, fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
	if err != nil {
		return l, err
	}
	if err := json.Unmarshal(body, &l); err != nil {
		return l, err
	}
	return l, nil
}

func readList(path string) (StationList, error) {
	var l StationList
	b, err := os.ReadFile(path)
	if err != nil {
		return l, err
	}
	err = json.Unmarshal(b, &l)
	return l, err
}

// ---------------- 播放 ----------------

func detectBackend() string {
	if _, err := exec.LookPath("mpv"); err == nil {
		return "mpv"
	}
	if _, err := exec.LookPath("gst-launch-1.0"); err == nil {
		return "gst-launch"
	}
	return ""
}

func (p *Player) buildCmd(backend, url string) *exec.Cmd {
	if backend == "mpv" {
		return exec.Command("mpv",
			"--no-video", "--really-quiet",
			"--cache=yes", "--cache-secs=30",
			"--demuxer-max-bytes=32M", "--demuxer-readahead-secs=20",
			"--audio-buffer=0.5", url)
	}
	// playbin 自动接 hlsdemux → aacparse → avdec_aac → audioconvert → alsasink。
	// 明确指定 alsasink，避免设备没装 pulseaudio 时落到 autoaudiosink 失败。
	return exec.Command("gst-launch-1.0", "-q",
		"playbin", "uri="+url, "audio-sink=alsasink")
}

// Play 支持 {url,name}，也支持只给 {name}（从电台表里查 URL）。
func (p *Player) Play(name, url string) (State, error) {
	if p.Guard != nil {
		if err := p.Guard(); err != nil {
			return p.Status(), fmt.Errorf("%w: %v", ErrBlocked, err)
		}
	}
	l, _, err := p.List(false)
	if err != nil {
		return p.Status(), err
	}
	var ch Channel
	idx := 0
	for i, c := range l.Channels {
		if url != "" && c.URL == url || name != "" && c.Name == name {
			ch, idx = c, i+1
			break
		}
	}
	if ch.URL == "" && url != "" {
		// 允许播放自定义 URL（不在电台表里）
		ch = Channel{Name: name, URL: url, Format: "自定义"}
		if ch.Name == "" {
			ch.Name = "自定义电台"
		}
	}
	if ch.URL == "" {
		return p.Status(), fmt.Errorf("找不到电台: %s", name)
	}

	backend := detectBackend()
	if backend == "" {
		return p.Status(), fmt.Errorf("没有可用播放器（mpv / gst-launch-1.0 均缺失）")
	}

	p.mu.Lock()
	old := p.cmd
	p.cmd = nil // 先摘掉，Wait 协程就不会把主动切台误判成异常退出
	if err := p.killLocked(old); err != nil {
		log.Printf("停止上一个电台进程: %v", err)
	}
	cmd := p.buildCmd(backend, ch.URL)
	startErr := cmd.Start()

	p.backend = backend
	p.name, p.url, p.format = ch.Name, ch.URL, ch.Format
	p.index, p.started, p.errText = idx, time.Now(), ""
	if startErr != nil {
		p.status = "error"
		p.errText = startErr.Error()
		p.mu.Unlock()
		p.notify()
		return p.Status(), fmt.Errorf("播放器启动失败: %w", startErr)
	}
	p.cmd = cmd
	p.status = "playing"
	p.mu.Unlock()

	log.Printf("电台播放: %s [%s] backend=%s idx=%d/%d", ch.Name, ch.Format, backend, idx, len(l.Channels))

	// 进程异常退出时把状态落到 error，屏幕和 Web 都能看到。
	go func() {
		werr := cmd.Wait()
		p.mu.Lock()
		changed := false
		if p.cmd == cmd {
			p.cmd = nil
			p.status = "stopped"
			if werr != nil {
				p.status, p.errText = "error", werr.Error()
			}
			changed = true
		}
		p.mu.Unlock()
		if changed {
			log.Printf("电台进程退出: %s %v", ch.Name, werr)
			p.notify()
		}
	}()

	p.notify()
	return p.Status(), nil
}

// killLocked 必须在持锁时调用。
func (p *Player) killLocked(cmd *exec.Cmd) error {
	if cmd == nil || cmd.Process == nil {
		return nil
	}
	err := cmd.Process.Kill()
	// Wait 由上面的 goroutine 负责，这里不重复 Wait，避免阻塞 API。
	return err
}

func (p *Player) Stop() State {
	p.mu.Lock()
	old := p.cmd
	p.cmd = nil
	_ = p.killLocked(old)
	p.status = "stopped"
	p.errText = ""
	p.mu.Unlock()
	p.notify()
	return p.Status()
}

func (p *Player) Next() (State, error) { return p.step(1) }
func (p *Player) Prev() (State, error) { return p.step(-1) }

func (p *Player) step(delta int) (State, error) {
	l, _, err := p.List(false)
	if err != nil || len(l.Channels) == 0 {
		return p.Status(), fmt.Errorf("电台列表为空")
	}
	p.mu.Lock()
	cur := p.index
	p.mu.Unlock()
	if cur <= 0 {
		cur = 1
	}
	next := (cur - 1 + delta + len(l.Channels)) % len(l.Channels)
	ch := l.Channels[next]
	return p.Play(ch.Name, ch.URL)
}

func (p *Player) StartedTime() time.Time {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.started
}

func (p *Player) Status() State {
	p.mu.Lock()
	defer p.mu.Unlock()
	playing := p.status == "playing" && p.cmd != nil && p.cmd.Process != nil
	elapsed := ""
	if playing && !p.started.IsZero() {
		d := time.Since(p.started)
		if d < 0 {
			d = 0
		}
		elapsed = fmt.Sprintf("%02d:%02d", int(d.Minutes()), int(d.Seconds())%60)
	}
	l := p.list
	return State{
		Playing: playing, Name: p.name, URL: p.url, Format: p.format,
		Source: l.RadioName, Status: p.status, Error: p.errText,
		Backend: p.backend, Index: p.index, Total: len(l.Channels),
		Elapsed: elapsed, RadioName: l.RadioName,
		UpdateTime: l.UpdateTime, ListFrom: p.listFrom,
	}
}

func (p *Player) notify() {
	if p.OnChange != nil {
		p.OnChange(p.Status())
	}
}

// ---------------- HTTP 路由（与 akumanager 路径 1:1 兼容） ----------------

func (p *Player) Register(m *http.ServeMux) {
	m.HandleFunc("GET /api/fm/list", func(w http.ResponseWriter, r *http.Request) {
		force := r.URL.Query().Get("refresh") == "1"
		l, from, err := p.List(force)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
		}
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		_ = json.NewEncoder(w).Encode(struct {
			StationList
			ListFrom string `json:"list_from"`
		}{l, from})
	})
	m.HandleFunc("POST /api/fm/play", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			URL  string `json:"url"`
			Name string `json:"name"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			http.Error(w, "JSON 解析错误", http.StatusBadRequest)
			return
		}
		st, err := p.Play(body.Name, body.URL)
		if err != nil {
			if errors.Is(err, ErrBlocked) {
				http.Error(w, err.Error(), http.StatusConflict)
			} else {
				http.Error(w, err.Error(), http.StatusInternalServerError)
			}
			return
		}
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		_ = json.NewEncoder(w).Encode(st)
	})
	m.HandleFunc("POST /api/fm/stop", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		_ = json.NewEncoder(w).Encode(p.Stop())
	})
	for _, d := range []struct {
		path string
		fn   func() (State, error)
	}{
		{"/api/fm/next", p.Next}, {"/api/fm/prev", p.Prev},
	} {
		fn := d.fn
		m.HandleFunc("POST "+d.path, func(w http.ResponseWriter, r *http.Request) {
			st, err := fn()
			if err != nil {
				if errors.Is(err, ErrBlocked) {
					http.Error(w, err.Error(), http.StatusConflict)
				} else {
					http.Error(w, err.Error(), http.StatusInternalServerError)
				}
				return
			}
			w.Header().Set("Content-Type", "application/json; charset=utf-8")
			_ = json.NewEncoder(w).Encode(st)
		})
	}
	m.HandleFunc("GET /api/fm/status", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		_ = json.NewEncoder(w).Encode(p.Status())
	})
}
