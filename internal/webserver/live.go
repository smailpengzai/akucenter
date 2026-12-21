package webserver

// M21-r39：统一实时通道（一条 WebSocket 取代一堆 HTTP 轮询）。
//
// 改之前页面靠这些轮询撑着：
//   GET /api/volume            5s     （每次 fork 一个 amixer，28~33ms）
//   GET /api/state             5s
//   GET /api/fm/status         1s
//   GET /api/music/status      1s     （17KB，音乐页开着时）
//   GET /api/music/ui?rev=N    1s     （界面版本没变也要走一遍完整 HTTP）
//   GET /api/music/spectrum    200ms  （5Hz，78B 一次）
//   GET /api/screen.png        2s     （8KB 一帧，WiFi 抖动时会被打断）
//
// 每条都是一次 TCP + 一套 HTTP 头，单核 A13 上解析请求本身就要几十毫秒，
// 2.4GHz 带宽本来就窄。这里把「高频、小载荷」的读取收敛到
// 一条 WebSocket 上：
//   - 服务端按各自节奏**采样一次**，推给所有订阅者（10 个浏览器也只采一次）
//   - 客户端切页 / 切后台就退订；没有订阅者的 topic 服务端完全不计算
//   - 所有 HTTP 接口原样保留：WS 连不上（旧浏览器、代理不放行）时前端自动退回轮询
//
// 协议（JSON 文本帧；屏幕镜像是二进制帧，一个连接只有这一种二进制）：
//   客户端 → 服务端  {"t":"sub","topics":["vol","ui"],"screen":2000}
//                    {"t":"ping"}
//   服务端 → 客户端  {"t":"ready"}                    连上就有
//                    {"t":"vol","v":37}
//                    {"t":"spec","b":[16 个 0~255]}
//                    {"t":"ui","rev":12,"lib_rev":8,"by":"xxx"}
//                    {"t":"state","d":{...}}            与 GET /api/state 同构
//                    {"t":"fm","s":{...}}               与 GET /api/fm/status 同构
//                    {"t":"music","s":{...}}            与 GET /api/music/status 同构
//                    二进制帧 = PNG（162×132，约 5~12KB）
//                    {"t":"pong"}

import (
	"encoding/json"
	"log"
	"net/http"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/gorilla/websocket"

	"akucenter/internal/control"
)

const (
	tpVol = iota
	tpSpec
	tpUI
	tpState
	tpFM
	tpMusic
	tpScreen
	tpCount
)

var tpNames = [tpCount]string{"vol", "spec", "ui", "state", "fm", "music", "screen"}

func tpBit(i int) uint32 { return 1 << uint(i) }

func tpIndex(name string) int {
	for i, n := range tpNames {
		if n == name {
			return i
		}
	}
	return -1
}

// 采样间隔。音量按用户要求放到 10 秒（机器按键调节 10 秒内反映即可，
// 网页自己拖动是实时改本地显示 + POST，不用等这一拍）。
const (
	ivVol   = 10 * time.Second
	ivSpec  = 200 * time.Millisecond
	ivUI    = 400 * time.Millisecond // 界面快照只在有改动时变，查 rev 是纯内存读
	ivState = 5 * time.Second
	ivFM    = 1 * time.Second
	ivMusic = 1 * time.Second
	ivScan  = 120 * time.Millisecond // 扫一遍镜像订阅者的节奏
)

var wsUpgrader = websocket.Upgrader{
	ReadBufferSize:  512,
	WriteBufferSize: 16 << 10, // 屏幕帧约 8KB，一次写完不分片
	// 设备在局域网内，管理页本身就没有登录（和 :8090 其它接口一致）。
	// 这里宽松放行，免得「手机用 A 地址打开页面、WS 连到 B 地址」被同源判断拦掉。
	CheckOrigin:     func(r *http.Request) bool { return true },
	EnableCompression: false, // 单核上压缩 8KB PNG 纯属浪费
}

// 数值封顶，防止前端传个巨大值把屏幕推成幻灯片或洪水。
const (
	screenMsMin = 0
	screenMsMax = 60000
)

type liveConn struct {
	hub *liveHub
	ws  *websocket.Conn

	// 多个 topic 协程会同时往同一个连接写，必须串行
	wmu sync.Mutex

	mask      atomic.Uint32 // 订阅位图
	screenMs  atomic.Int32  // 镜像是按客户端自选的间隔发（0=不订阅）
	screenVer atomic.Uint64 // 这个客户端手上是哪一版画面
	screenAt  atomic.Int64  // 上次发帧的 unixnano

	closed atomic.Bool
}

func (c *liveConn) writeMsg(kind int, b []byte) bool {
	c.wmu.Lock()
	defer c.wmu.Unlock()
	if c.closed.Load() {
		return false
	}
	// 2 秒：局域网写一帧 8KB 只要几十毫秒；太长会让一个卡死的客户端
	// 把广播循环（进而把所有订阅者）一起拖住。
	_ = c.ws.SetWriteDeadline(time.Now().Add(2 * time.Second))
	if err := c.ws.WriteMessage(kind, b); err != nil {
		return false
	}
	return true
}

func (c *liveConn) kill() {
	if !c.closed.CompareAndSwap(false, true) {
		return
	}
	_ = c.ws.Close()
	c.hub.remove(c)
}

type liveGen func(force bool) []byte

type liveHub struct {
	srv *Server

	mu    sync.RWMutex
	conns map[*liveConn]struct{}

	gens [tpCount]liveGen

	vol    atomic.Int32 // 最近一次读到的音量，-1 = 还没读过
	uiRev  atomic.Int64
	uiLib  atomic.Int64
	uiInit atomic.Bool
}

func newLiveHub(s *Server) *liveHub {
	h := &liveHub{srv: s, conns: map[*liveConn]struct{}{}}
	h.vol.Store(-1)
	h.gens[tpVol] = h.volGen
	h.gens[tpSpec] = h.specGen
	h.gens[tpUI] = h.uiGen
	h.gens[tpState] = h.stateGen
	h.gens[tpFM] = h.fmGen
	h.gens[tpMusic] = h.musicGen
	return h
}

func (h *liveHub) start() {
	go h.loop(tpVol, ivVol, h.volGen)
	go h.loop(tpSpec, ivSpec, h.specGen)
	go h.loop(tpUI, ivUI, h.uiGen)
	go h.loop(tpState, ivState, h.stateGen)
	go h.loop(tpFM, ivFM, h.fmGen)
	go h.loop(tpMusic, ivMusic, h.musicGen)
	go h.screenLoop()
}

// ensureLive 懒启动：进程起来时不占任何资源，第一个 WS 连接才开采样协程。
func (s *Server) ensureLive() *liveHub {
	s.liveOnce.Do(func() {
		h := newLiveHub(s)
		s.live = h
		h.start()
		log.Printf("[ws] 实时通道已就绪（/api/ws）")
	})
	return s.live
}

func (h *liveHub) add(c *liveConn) {
	h.mu.Lock()
	h.conns[c] = struct{}{}
	h.mu.Unlock()
}

func (h *liveHub) remove(c *liveConn) {
	h.mu.Lock()
	delete(h.conns, c)
	h.mu.Unlock()
}

func (h *liveHub) subs(bit uint32) int {
	h.mu.RLock()
	defer h.mu.RUnlock()
	n := 0
	for c := range h.conns {
		if c.mask.Load()&bit != 0 {
			n++
		}
	}
	return n
}

func (h *liveHub) targets(bit uint32) []*liveConn {
	h.mu.RLock()
	defer h.mu.RUnlock()
	out := make([]*liveConn, 0, len(h.conns))
	for c := range h.conns {
		if c.mask.Load()&bit != 0 {
			out = append(out, c)
		}
	}
	return out
}

func (h *liveHub) broadcast(bit uint32, b []byte) {
	for _, c := range h.targets(bit) {
		if !c.writeMsg(websocket.TextMessage, b) {
			go c.kill() // 写失败说明连接已经废了，别在广播循环里纠缠
		}
	}
}

func (h *liveHub) loop(topic int, every time.Duration, gen liveGen) {
	bit := tpBit(topic)
	t := time.NewTicker(every)
	defer t.Stop()
	for range t.C {
		if h.subs(bit) == 0 {
			continue // 没人订阅：一次计算都不做
		}
		if b := gen(false); b != nil {
			h.broadcast(bit, b)
		}
	}
}

// pushNow 给「刚订阅」的客户端立刻补一份当前值，
// 否则切到状态页要先干等 5 秒、切到音乐页要等 1 秒。
func (h *liveHub) pushNow(c *liveConn, topic int) {
	if topic < 0 || topic >= tpCount || topic == tpScreen {
		return
	}
	gen := h.gens[topic]
	if gen == nil {
		return
	}
	if b := gen(true); b != nil {
		if !c.writeMsg(websocket.TextMessage, b) {
			go c.kill()
		}
	}
}

func (h *liveHub) screenLoop() {
	t := time.NewTicker(ivScan)
	defer t.Stop()
	bit := tpBit(tpScreen)
	for range t.C {
		list := h.targets(bit)
		if len(list) == 0 {
			continue
		}
		var (
			have bool
			b    []byte
			ver  uint64
		)
		for _, c := range list {
			ms := int(c.screenMs.Load())
			if ms <= 0 {
				continue
			}
			last := c.screenAt.Load()
			if last > 0 && time.Since(time.Unix(0, last)) < time.Duration(ms)*time.Millisecond {
				continue
			}
			if !have {
				// 编码本身受 pngMinInterval 节流且带缓存，这里只拿一次给所有客户端复用
				b, ver = h.srv.screenPNG()
				have = true
				if b == nil || ver == 0 {
					break
				}
			}
			if c.screenVer.Load() == ver {
				// 画面没变：不重复发同一帧，只把下次检查时间往后挪
				c.screenAt.Store(time.Now().UnixNano())
				continue
			}
			if c.writeMsg(websocket.BinaryMessage, b) {
				c.screenVer.Store(ver)
			}
			c.screenAt.Store(time.Now().UnixNano())
		}
	}
}

// ---------------- 各 topic 的载荷 ----------------

func (h *liveHub) volGen(force bool) []byte {
	v, err := control.GetVolume()
	if err != nil {
		return nil
	}
	if !force && h.vol.Load() == int32(v) {
		return nil // 没变就不推：机器按键不动时，10 秒一次的读取只有 28ms 开销
	}
	h.vol.Store(int32(v))
	return []byte(`{"t":"vol","v":` + strconv.Itoa(v) + `}`)
}

func (h *liveHub) specGen(force bool) []byte {
	if h.srv.Music == nil {
		return nil
	}
	bands := h.srv.Music.Spectrum()
	b, err := json.Marshal(map[string]any{"t": "spec", "b": bands})
	if err != nil {
		return nil
	}
	return b
}

func (h *liveHub) uiGen(force bool) []byte {
	m := h.srv.Music
	if m == nil {
		return nil
	}
	rev, by, _ := m.UIRev()
	lib := m.Library().Rev()
	if !force && h.uiInit.Load() && rev == h.uiRev.Load() && lib == h.uiLib.Load() {
		return nil
	}
	h.uiRev.Store(rev)
	h.uiLib.Store(lib)
	h.uiInit.Store(true)
	b, err := json.Marshal(map[string]any{
		"t": "ui", "rev": rev, "lib_rev": lib, "by": by,
	})
	if err != nil {
		return nil
	}
	return b
}

func (h *liveHub) stateGen(force bool) []byte {
	if h.srv.Rend == nil {
		return nil
	}
	b, err := json.Marshal(map[string]any{"t": "state", "d": h.srv.stateData()})
	if err != nil {
		return nil
	}
	return b
}

func (h *liveHub) fmGen(force bool) []byte {
	if h.srv.Radio == nil {
		return nil
	}
	b, err := json.Marshal(map[string]any{"t": "fm", "s": h.srv.Radio.Status()})
	if err != nil {
		return nil
	}
	return b
}

func (h *liveHub) musicGen(force bool) []byte {
	if h.srv.Music == nil {
		return nil
	}
	b, err := json.Marshal(map[string]any{"t": "music", "s": h.srv.Music.State()})
	if err != nil {
		return nil
	}
	return b
}

// ---------------- 连接 ----------------

func (s *Server) handleLive(w http.ResponseWriter, r *http.Request) {
	hub := s.ensureLive()
	ws, err := wsUpgrader.Upgrade(w, r, nil)
	if err != nil {
		return // Upgrader 已经写过应答
	}
	c := &liveConn{hub: hub, ws: ws}
	c.screenMs.Store(0)
	hub.add(c)
	go c.readLoop()
	_ = c.writeMsg(websocket.TextMessage, []byte(`{"t":"ready","v":1}`))
}

type liveSubMsg struct {
	T      string   `json:"t"`
	Topics []string `json:"topics"`
	Screen *int     `json:"screen"` // 毫秒；缺省保持不变
	Force  bool     `json:"force"`  // 立刻补一帧（点「刷新」/改主题后）
}

func (c *liveConn) readLoop() {
	defer c.kill()
	c.ws.SetReadLimit(4096)
	_ = c.ws.SetReadDeadline(time.Now().Add(90 * time.Second))
	c.ws.SetPongHandler(func(string) error {
		return c.ws.SetReadDeadline(time.Now().Add(90 * time.Second))
	})
	for {
		_, data, err := c.ws.ReadMessage()
		if err != nil {
			return
		}
		// 任何一条消息都算活着的证据
		_ = c.ws.SetReadDeadline(time.Now().Add(90 * time.Second))
		var m liveSubMsg
		if json.Unmarshal(data, &m) != nil {
			continue
		}
		switch m.T {
		case "sub":
			c.applySubs(m.Topics, m.Screen, m.Force)
		case "ping":
			if !c.writeMsg(websocket.TextMessage, []byte(`{"t":"pong"}`)) {
				return
			}
		}
	}
}

func (c *liveConn) applySubs(names []string, screen *int, force bool) {
	old := c.mask.Load()
	var mask uint32
	var added []int
	for _, n := range names {
		i := tpIndex(n)
		if i < 0 || i == tpScreen {
			continue // 镜像单独用 screen 字段控制
		}
		mask |= tpBit(i)
		if old&tpBit(i) == 0 {
			added = append(added, i)
		}
	}
	if screen != nil {
		ms := *screen
		if ms < screenMsMin {
			ms = screenMsMin
		}
		if ms > screenMsMax {
			ms = screenMsMax
		}
		wasOn := old&tpBit(tpScreen) != 0
		c.screenMs.Store(int32(ms))
		if ms > 0 {
			mask |= tpBit(tpScreen)
			if !wasOn || force {
				// 重新打开镜像：清掉旧版本号，保证马上给一帧（哪怕画面没变）
				c.screenVer.Store(0)
				c.screenAt.Store(0)
			}
		}
	} else if old&tpBit(tpScreen) != 0 {
		mask |= tpBit(tpScreen) // 没提镜像就沿用原来的设置
	}
	c.mask.Store(mask)
	for _, i := range added {
		c.hub.pushNow(c, i)
	}
}
