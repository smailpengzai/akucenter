// Package webserver 提供 M1 骨架的 Web 控制台与屏幕镜像接口。
package webserver

import (
	"embed"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/pprof"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	"akucenter/internal/arbiter"
	"akucenter/internal/control"
	"akucenter/internal/fb"
	"akucenter/internal/music"
	"akucenter/internal/netcfg"
	"akucenter/internal/pet"
	"akucenter/internal/radio"
	"akucenter/internal/render"
)

// M21：除主页面外还要提供音乐页的独立脚本（浏览器内音源宿主 + 播放器逻辑）。
//
//go:embed assets/*
var assets embed.FS

type Server struct {
	Dev    *fb.Device
	Rend   *render.Renderer
	Addr   string
	FBPath string
	Start  time.Time
	City   string
	CNFont string
	// M2：akumanager 控制面 + 网络收音机，路由与老版 :8080 保持 1:1。
	Control *control.Controller
	Radio   *radio.Player
	// M3：屏幕 / 喇叭资源仲裁器；M4：养成系机器人伙伴。
	// M14：小智三态轮转状态由 main 注入，webserver 不反向依赖 xiaozhi 包。
	Arb     *arbiter.Arbiter
	Pet     *pet.Pet
	Xiaozhi func() map[string]any
	// M21-r39：音乐播放器。实时通道要读它的界面版本号 / 频谱 / 播放状态，
	// 之前只有 main 里 mp.Register(handler) 这一条路，webserver 拿不到。
	Music *music.Player
	// OnUIChange 把主题/亮度的运行时调整落盘，重启后不丢失
	OnUIChange func(theme string, brightness int)
	// OnChatClosed 由 main 注入：akuzhi 推来「会话已结束」，返回是否接管了切页。
	// 语音和画屏是两个进程，退出这一下要靠它同一拍收尾（轮询只是兜底）。
	OnChatClosed func(reason string, seq int) bool

	// M22-r21：磁盘前端目录。非空且目录里能读到同名文件时优先用它，
	// 读不到再回落内嵌资源 —— 改一行 CSS 不用重编 25MB 二进制，
	// 也不用整包部署（借鉴小智音箱那套「只推 www 三件套」的做法）。
	AssetsDir string

	// 屏幕镜像按「画面版本号」缓存：同一帧被多次请求只生成一次，
	// 画面没变化（黑屏页 / 关秒数）时完全不生成。
	cacheMu  sync.Mutex
	pngVer   uint64
	pngBytes []byte
	pngAt    time.Time // 最近一次真正编码的时间（r37：编码节流用）
	bmpVer   uint64
	bmpBytes []byte

	// M21-r39：统一实时通道，第一个 WS 连接进来时才启动
	live     *liveHub
	liveOnce sync.Once
}

// pngMinInterval 限制镜像 PNG 的编码频率。
// 音乐页播放时画面是 10fps，浏览器若每帧都来要，单核 A8 会一直停在
// "编码 20ms + 渲染 30ms" 的循环里，反而拖慢出帧。
//
// r52：从 150ms 放宽到 260ms。162×132 的屏在浏览器里本身就是放大显示的，
// 4fps 的镜像完全够看；编码次数再降 40%，配合前端「后台不请求」，
// 这块在空闲态只占 0.3% 左右的 CPU。
const pngMinInterval = 260 * time.Millisecond

func (s *Server) notify() {
	if s.OnUIChange != nil {
		s.OnUIChange(s.Rend.Theme(), s.Rend.Brightness())
	}
}

func loopbackOnly(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		host, _, err := net.SplitHostPort(r.RemoteAddr)
		if err != nil {
			host = r.RemoteAddr
		}
		if host != "127.0.0.1" && host != "::1" {
			http.NotFound(w, r)
			return
		}
		next(w, r)
	}
}

// readAsset 读前端文件：磁盘目录优先，其次内嵌资源。
// 部署脚本可以往 AssetsDir 里只放被改动的文件（比如只有 index.html），
// 其余文件继续用二进制里那份，不用整目录同步。
func (s *Server) readAsset(name string) ([]byte, error) {
	if s.AssetsDir != "" && !strings.Contains(name, "..") {
		if b, err := os.ReadFile(filepath.Join(s.AssetsDir, name)); err == nil {
			return b, nil
		}
	}
	return assets.ReadFile("assets/" + name)
}

// overlayFS 让 /assets/ 走同一套优先级：磁盘 → 内嵌。
// http.FileServer 传进来的 name 带 /assets/ 前缀（http.FS 会自动去掉开头的 /）。
type overlayFS struct{ dir string }

func (o overlayFS) Open(name string) (http.File, error) {
	rel := strings.TrimPrefix(strings.TrimPrefix(name, "/"), "assets/")
	if o.dir != "" && rel != "" && !strings.Contains(rel, "..") {
		if f, err := os.Open(filepath.Join(o.dir, rel)); err == nil {
			return f, nil
		}
	}
	return http.FS(assets).Open("/assets/" + rel)
}

func (s *Server) Routes() *http.ServeMux {
	m := http.NewServeMux()
	m.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/" {
			http.NotFound(w, r)
			return
		}
		b, err := s.readAsset("index.html")
		if err != nil {
			http.Error(w, "index.html 读取失败", 500)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		_, _ = w.Write(b)
	})
	// M21：音乐页的独立脚本走同源静态路由，避免把上千行逻辑塞进 index.html。
	// r21：磁盘目录优先，方便单文件热替换。
	m.Handle("/assets/", http.StripPrefix("/assets/", http.FileServer(overlayFS{dir: s.AssetsDir})))
	m.HandleFunc("/api/health", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "uptime_s": int(time.Since(s.Start).Seconds())})
	})
	// BMP 保留给外部工具/需要零解码开销的场景；固定 64KB，不作为主镜像
	m.HandleFunc("/api/screen.bmp", func(w http.ResponseWriter, r *http.Request) {
		b := s.screenBMP()
		w.Header().Set("Content-Type", "image/bmp")
		w.Header().Set("Cache-Control", "no-store")
		_, _ = w.Write(b)
	})
	// 主镜像：BestSpeed 轻压缩 PNG，单帧约 5~12KB，按画面版本号缓存。
	// r37：带 ETag。前端串行拉取并把上一帧的 ETag 带回来，画面没变就 304，
	// 省掉整帧传输与浏览器解码 —— 2.4GHz 上行本来就窄，
	// 能少传一帧就少一次卡顿。
	m.HandleFunc("/api/screen.png", func(w http.ResponseWriter, r *http.Request) {
		b, ver := s.screenPNG()
		if b == nil {
			http.Error(w, "encode failed", 500)
			return
		}
		tag := `"v` + strconv.FormatUint(ver, 10) + `"`
		h := w.Header()
		h.Set("Content-Type", "image/png")
		h.Set("Cache-Control", "no-store")
		h.Set("ETag", tag)
		if etagMatch(r.Header.Get("If-None-Match"), tag) {
			w.WriteHeader(http.StatusNotModified)
			return
		}
		h.Set("Content-Length", strconv.Itoa(len(b)))
		_, _ = w.Write(b)
	})
	// 显存物理行序原样输出，用于核对屏幕方向（不受 -flip-y 影响）
	m.HandleFunc("/api/screen-raw.png", func(w http.ResponseWriter, r *http.Request) {
		b, err := fb.EncodePNG(s.Dev.SnapshotRaw())
		if err != nil {
			http.Error(w, err.Error(), 500)
			return
		}
		w.Header().Set("Content-Type", "image/png")
		w.Header().Set("Cache-Control", "no-store")
		_, _ = w.Write(b)
	})
	m.HandleFunc("/api/state", s.state)
	// M21-r39：一条 WebSocket 承载全部高频小载荷（音量/频谱/界面版本/系统状态/电台/音乐/镜像）
	m.HandleFunc("/api/ws", s.handleLive)
	m.HandleFunc("/api/page", s.setPage)
	// r40：akuzhi 在会话结束那一刻推一条，屏幕不用等下一拍轮询。
	// 只对小屏内部服务，外部调用没有意义（seq 对不上直接忽略）。
	m.HandleFunc("/api/chat/closed", s.chatClosed)
	m.HandleFunc("/api/theme", s.setTheme)
	m.HandleFunc("/api/brightness", s.setBrightness)
	m.HandleFunc("/api/seconds", s.setSeconds)
	m.HandleFunc("/api/anim", s.setAnim)             // M16：时钟页右下角动画开关
	m.HandleFunc("/api/radio/marquee", s.setMarquee) // M20：电台台名彩色跑马灯开关
	// akumanager 控制面与网络收音机（路径与老版 :8080 完全一致）
	if s.Control != nil {
		s.Control.Register(m)
	}
	if s.Arb != nil {
		s.Arb.Register(m)
	}
	if s.Radio != nil {
		s.Radio.Register(m)
	}
	if s.Pet != nil {
		s.Pet.Register(m)
	}
	// M22-r26：「网络」页（状态与资源之间）—— 概览走 nmcli + iw，配网走 NM profile。
	netcfg.Register(m)
	// pprof 只监听本机回环，外部访问一律 404；平时零开销
	m.HandleFunc("/debug/pprof/", loopbackOnly(pprof.Index))
	m.HandleFunc("/debug/pprof/cmdline", loopbackOnly(pprof.Cmdline))
	m.HandleFunc("/debug/pprof/profile", loopbackOnly(pprof.Profile))
	m.HandleFunc("/debug/pprof/symbol", loopbackOnly(pprof.Symbol))
	m.HandleFunc("/debug/pprof/trace", loopbackOnly(pprof.Trace))
	return m
}

// screenPNG 返回当前镜像帧以及这帧对应的画面版本号。
// 编码受 pngMinInterval 节流：画面在变（音乐页 10fps）时最多 6~7 帧/秒重新编码，
// 中间直接复用上一帧。返回值里的版本号一定是「这份字节对应的版本」，
// 否则 ETag 会对不上，前端收到 304 后永远等不到新画面。
func (s *Server) screenPNG() ([]byte, uint64) {
	ver := s.Rend.Stats().Versions
	s.cacheMu.Lock()
	defer s.cacheMu.Unlock()
	if s.pngBytes != nil && s.pngVer == ver {
		return s.pngBytes, s.pngVer
	}
	if s.pngBytes != nil && time.Since(s.pngAt) < pngMinInterval {
		return s.pngBytes, s.pngVer
	}
	b := s.Dev.SnapshotPNG()
	if b == nil {
		return nil, 0
	}
	s.pngBytes, s.pngVer, s.pngAt = b, ver, time.Now()
	return s.pngBytes, s.pngVer
}

// etagMatch 判断 If-None-Match 是否命中当前 ETag。
// 兼容弱校验前缀 W/ 与逗号分隔的多值形式（部分代理会合并请求头）。
func etagMatch(ifNoneMatch, tag string) bool {
	if ifNoneMatch == "" {
		return false
	}
	if ifNoneMatch == "*" {
		return true
	}
	for _, part := range strings.Split(ifNoneMatch, ",") {
		part = strings.TrimSpace(part)
		part = strings.TrimPrefix(part, "W/")
		if part == tag {
			return true
		}
	}
	return false
}

func (s *Server) screenBMP() []byte {
	ver := s.Rend.Stats().Versions
	s.cacheMu.Lock()
	defer s.cacheMu.Unlock()
	if s.bmpBytes != nil && s.bmpVer == ver {
		return s.bmpBytes
	}
	s.bmpBytes = fb.EncodeBMP(s.Dev.Snapshot())
	s.bmpVer = ver
	return s.bmpBytes
}

func (s *Server) state(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(s.stateData())
}

// stateData 组装 /api/state 的载荷。
// r39 抽出来给 WebSocket 复用：同一个结构，HTTP 与 WS 两条路不会飘。
func (s *Server) stateData() map[string]any {
	st := s.Rend.Stats()
	wx := s.Rend.Weather.Current()
	wxReady, wxAttempts, _ := s.Rend.Weather.BootStatus()
	var rs any
	if s.Radio != nil {
		rs = s.Radio.Status()
	}
	var petBrief any
	if s.Pet != nil {
		v := s.Pet.View()
		petBrief = map[string]any{
			"name": v.Name, "level": v.Level, "mode": v.Mode,
			"emote": v.Emote, "sound_on": v.SoundOn,
		}
	}
	var xzBrief any
	if s.Xiaozhi != nil {
		xzBrief = s.Xiaozhi()
	}
	var ms runtime.MemStats
	runtime.ReadMemStats(&ms)
	return map[string]any{
		"page":              st.Page,
		"theme":             s.Rend.Theme(),
		"brightness":        s.Rend.Brightness(),
		"seconds":           s.Rend.Seconds(),
		"anim":              s.Rend.AnimOn(),
		"anim_loaded":       s.Rend.AnimLoaded(),
		"radio_marquee":     s.Rend.RadioMarquee(),
		"font_cn":           s.CNFont,
		"frames":            st.Frames,
		"versions":          st.Versions,
		"full":              st.Full,
		"partial":           st.Partial,
		"render_ms":         st.DrawMs,
		"flush_ms":          st.FlushMs,
		"last_draw":         st.LastDraw.Format("15:04:05"),
		"fb":                s.FBPath,
		"virtual":           s.Dev.IsVirtual(),
		"flip_y":            s.Dev.FlipY,
		"addr":              s.Addr,
		"city":              s.City,
		"uptime_s":          int(time.Since(s.Start).Seconds()),
		"sys":               s.Rend.Sys(),
		"radio":             rs,
		"pet":               petBrief,
		"display_suspended": s.Rend.Suspended(),
		"arbiter_enabled":   s.Arb != nil,
		"xiaozhi":           xzBrief,
		"mem": map[string]any{
			"heap_alloc": ms.HeapAlloc, "heap_sys": ms.HeapSys, "sys": ms.Sys,
			"stack_sys": ms.StackSys, "num_gc": ms.NumGC,
			"goroutines": runtime.NumGoroutine(), "gomaxprocs": runtime.GOMAXPROCS(0),
		},
		"weather": map[string]any{
			"city": wx.City, "text": wx.Text, "temp": wx.Temp, "humidity": wx.Humidity,
			"icon": wx.Icon, "publish": wx.Publish, "source": wx.Source,
			"updated": wx.UpdatedAt.Format("2006-01-02 15:04:05"), "ok": wx.OK, "err": wx.Err,
			// M20-r2：开机天气重试进度，便于确认「没拿到就一直重试」真的在跑
			"boot_ready": wxReady, "attempts": wxAttempts, "retrying": !wxReady,
		},
	}
}

func (s *Server) setPage(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "POST only", http.StatusMethodNotAllowed)
		return
	}
	var body struct {
		Page string `json:"page"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		body.Page = r.FormValue("page")
	}
	switch body.Page {
	case "clock", "test", "blank", "radio", "pet", "music", "chat":
		s.Rend.SetPage(body.Page)
	default:
		http.Error(w, "unknown page", http.StatusBadRequest)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "page": body.Page})
}

// chatClosed 接 akuzhi 的会话结束推送。seq 对不上（上一场的迟到通知）就忽略，
// 免得刚重进聊天页又被上一场的尾巴踢回时钟。
func (s *Server) chatClosed(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "POST only", http.StatusMethodNotAllowed)
		return
	}
	var body struct {
		Reason string `json:"reason"`
		Seq    int    `json:"seq"`
	}
	_ = json.NewDecoder(io.LimitReader(r.Body, 512)).Decode(&body)
	ok := false
	if s.OnChatClosed != nil {
		ok = s.OnChatClosed(body.Reason, body.Seq)
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{"ok": ok, "seq": body.Seq})
}

func (s *Server) setTheme(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "POST only", http.StatusMethodNotAllowed)
		return
	}
	var body struct {
		Theme string `json:"theme"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		body.Theme = r.FormValue("theme")
	}
	switch body.Theme {
	case "vivid", "standard", "neon", "mono":
		s.Rend.SetTheme(body.Theme)
		s.notify()
	default:
		http.Error(w, "unknown theme", http.StatusBadRequest)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "theme": s.Rend.Theme()})
}

// setBrightness 调整字体亮度增益（0~100），立即作用于下一帧。
func (s *Server) setBrightness(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "POST only", http.StatusMethodNotAllowed)
		return
	}
	var body struct {
		Brightness int `json:"brightness"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		v, e := strconv.Atoi(r.FormValue("brightness"))
		if e != nil {
			http.Error(w, "bad brightness", http.StatusBadRequest)
			return
		}
		body.Brightness = v
	}
	s.Rend.SetBrightness(body.Brightness)
	s.notify()
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "brightness": s.Rend.Brightness()})
}

// setSeconds 关闭秒数后，只有整分钟/天气/系统信息变化才需要重画与刷屏。
// setAnim 控制 M16 时钟页动画。GET 返回当前状态，POST {"anim":true/false}
// 切换；帧包未加载时开关恒为 false，不会让渲染循环空转。
func (s *Server) setAnim(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	if r.Method == http.MethodGet {
		_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "anim": s.Rend.AnimOn()})
		return
	}
	if r.Method != http.MethodPost {
		http.Error(w, "POST only", http.StatusMethodNotAllowed)
		return
	}
	var body struct {
		Anim *bool `json:"anim"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body.Anim == nil {
		v, e := strconv.ParseBool(r.FormValue("anim"))
		if e != nil {
			http.Error(w, "bad anim", http.StatusBadRequest)
			return
		}
		body.Anim = &v
	}
	s.Rend.SetAnimOn(*body.Anim)
	_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "anim": s.Rend.AnimOn()})
}

// setMarquee 控制 M20 电台页台名的彩色跑马灯；关掉后退回居中静态白字。
func (s *Server) setMarquee(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	if r.Method == http.MethodGet {
		_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "marquee": s.Rend.RadioMarquee()})
		return
	}
	if r.Method != http.MethodPost {
		http.Error(w, "POST only", http.StatusMethodNotAllowed)
		return
	}
	var body struct {
		Marquee *bool `json:"marquee"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body.Marquee == nil {
		v, e := strconv.ParseBool(r.FormValue("marquee"))
		if e != nil {
			http.Error(w, "bad marquee", http.StatusBadRequest)
			return
		}
		body.Marquee = &v
	}
	s.Rend.SetRadioMarquee(*body.Marquee)
	_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "marquee": s.Rend.RadioMarquee()})
}

func (s *Server) setSeconds(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "POST only", http.StatusMethodNotAllowed)
		return
	}
	var body struct {
		Seconds *bool `json:"seconds"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body.Seconds == nil {
		v, e := strconv.ParseBool(r.FormValue("seconds"))
		if e != nil {
			http.Error(w, "bad seconds", http.StatusBadRequest)
			return
		}
		body.Seconds = &v
	}
	s.Rend.SetSeconds(*body.Seconds)
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "seconds": s.Rend.Seconds()})
}
