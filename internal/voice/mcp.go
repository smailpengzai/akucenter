package voice

// 本地 MCP：把「点歌」交给小智直接调，而不是让云端那套小曲库去搜。
//
// 通道是官方给的「MCP 接入点」：设备作为 MCP 服务端，主动连出去
//   wss://api.xiaozhi.me/mcp/?token=<JWT>
// 然后由平台发 JSON-RPC 2.0 请求过来（initialize / tools/list / tools/call）。
// 工具名沿用 xiaozhi 的 self.<模块>.<动作> 命名，模型才认得。
//
// 为什么不用 ASR 关键词点歌：两套曲库结果会打架（云端搜「屠洪刚」说没有，
// 本地其实已经播上了），用户听到的结论和屏幕相反。走 MCP 就只有一套结果。

import (
	"encoding/json"
	"fmt"
	"log"
	"strings"
	"sync"
	"time"

	"github.com/gorilla/websocket"
)

// MCP 是小智接入点的客户端（服务端角色）。
//
// r51：地址可以在控制台改。SetURL 换地址时关掉旧连接，Run 的等待被唤醒，
// 立刻用新地址重连 —— 不用再 ssh 上去改 akuzhi.env 再重启服务。
type MCP struct {
	api *API
	wmu sync.Mutex

	mu    sync.Mutex
	url   string
	conn  *websocket.Conn
	tools int // 工具调用次数
	last  string

	connected   bool
	connectedAt time.Time
	lastErr     string
	lastErrAt   time.Time

	changed chan struct{} // 地址变更唤醒，容量 1、非阻塞发送
}

func NewMCP(url string, api *API) *MCP {
	return &MCP{url: strings.TrimSpace(url), api: api, changed: make(chan struct{}, 1)}
}

// URL 返回当前地址；空串表示不启用。
func (m *MCP) URL() string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.url
}

// SetURL 换地址并断开旧连接，返回换之前的地址。
// 先解锁再 Close：Close 会让 session 返回，session 的 defer 还要拿这把锁。
func (m *MCP) SetURL(u string) (old string) {
	u = strings.TrimSpace(u)
	m.mu.Lock()
	old = m.url
	if old == u {
		m.mu.Unlock()
		return old
	}
	m.url = u
	conn := m.conn
	m.connected = false
	m.lastErr = ""
	m.mu.Unlock()

	if conn != nil {
		_ = conn.Close()
	}
	m.wake()
	return old
}

// wake 非阻塞叫醒 Run 的等待。
func (m *MCP) wake() {
	select {
	case m.changed <- struct{}{}:
	default:
	}
}

// wait 等 d，或等到地址被改。
func (m *MCP) wait(d time.Duration) {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C:
	case <-m.changed:
	}
}

// State 给 HTTP /mcp 与控制台看。url 给编辑框回填，masked 给状态行展示。
func (m *MCP) State() map[string]any {
	m.mu.Lock()
	defer m.mu.Unlock()
	st := map[string]any{
		"configured": m.url != "",
		"url":        m.url,
		"masked":     MaskMCP(m.url),
		"connected":  m.connected,
		"calls":      m.tools,
		"last":       m.last,
		"last_error": m.lastErr,
		"tools":      len(m.toolList()),
	}
	if !m.connectedAt.IsZero() {
		st["connected_at"] = m.connectedAt.Format("15:04:05")
	}
	if !m.lastErrAt.IsZero() {
		st["error_at"] = m.lastErrAt.Format("15:04:05")
	}
	return st
}

// Run 常连常断：没配地址就 5 秒看一眼（网页保存会立刻唤醒），
// 断线 1 秒后重连，地址一变立刻换新地址重连。
func (m *MCP) Run() {
	for {
		u := m.URL()
		if u == "" {
			m.wait(5 * time.Second)
			continue
		}
		err := m.session(u)
		// 地址被改导致的「closed」不是故障，不记错误
		if err != nil && m.URL() == u {
			m.fail(err, u)
		}
		if m.URL() != u {
			continue
		}
		m.wait(time.Second)
	}
}

// fail 记一次失败。错误文本里可能带整条 URL（含 token），落日志前脱敏。
func (m *MCP) fail(err error, tried string) {
	msg := MaskMCP(err.Error())
	m.mu.Lock()
	m.connected = false
	m.lastErr = msg
	m.lastErrAt = time.Now()
	m.mu.Unlock()
	log.Printf("[mcp] %s 断开: %s，稍后重连", MaskMCP(tried), msg)
}

func (m *MCP) session(u string) error {
	d := websocket.Dialer{HandshakeTimeout: 10 * time.Second}
	conn, resp, err := d.Dial(u, nil)
	if err != nil {
		if resp != nil {
			return fmt.Errorf("%w (HTTP %d)", err, resp.StatusCode)
		}
		return err
	}
	defer conn.Close()
	conn.SetReadLimit(1 << 20)

	m.mu.Lock()
	if m.url != u { // 拨号期间地址又被改了，这条连接作废
		m.mu.Unlock()
		return nil
	}
	m.conn = conn
	m.connected = true
	m.connectedAt = time.Now()
	m.lastErr = ""
	m.mu.Unlock()
	defer func() {
		m.mu.Lock()
		if m.conn == conn {
			m.conn = nil
		}
		m.connected = false
		m.mu.Unlock()
	}()

	log.Printf("[mcp] 已连接小智接入点 %s", MaskMCP(u))
	go m.pingLoop(conn)

	for {
		_, data, err := conn.ReadMessage()
		if err != nil {
			return err
		}
		m.handle(data)
	}
}

// pingLoop 官方云和其它网关一样，长时间没数据会掐连接。
func (m *MCP) pingLoop(conn *websocket.Conn) {
	t := time.NewTicker(25 * time.Second)
	defer t.Stop()
	for range t.C {
		m.wmu.Lock()
		err := conn.WriteControl(websocket.PingMessage, nil, time.Now().Add(5*time.Second))
		m.wmu.Unlock()
		if err != nil {
			return
		}
	}
}

// ---- JSON-RPC ----

type rpcRequest struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params"`
}

func (m *MCP) reply(id json.RawMessage, result any) {
	if len(id) == 0 {
		return // notification：不回应
	}
	m.write(map[string]any{"jsonrpc": "2.0", "id": id, "result": result})
}

func (m *MCP) replyErr(id json.RawMessage, code int, msg string) {
	if len(id) == 0 {
		return
	}
	m.write(map[string]any{"jsonrpc": "2.0", "id": id,
		"error": map[string]any{"code": code, "message": msg}})
}

func (m *MCP) write(v any) {
	m.mu.Lock()
	conn := m.conn
	m.mu.Unlock()
	if conn == nil {
		return
	}
	b, err := json.Marshal(v)
	if err != nil {
		return
	}
	m.wmu.Lock()
	defer m.wmu.Unlock()
	conn.SetWriteDeadline(time.Now().Add(8 * time.Second))
	_ = conn.WriteMessage(websocket.TextMessage, b)
}

func (m *MCP) handle(data []byte) {
	var req rpcRequest
	if err := json.Unmarshal(data, &req); err != nil {
		return
	}
	if strings.HasPrefix(req.Method, "notifications/") {
		return
	}
	switch req.Method {
	case "initialize":
		m.reply(req.ID, map[string]any{
			"protocolVersion": "2024-11-05",
			"capabilities":    map[string]any{"tools": map[string]any{}},
			"serverInfo":      map[string]any{"name": "aku-center", "version": "M23-r37"},
		})
		log.Printf("[mcp] 握手完成")

	case "ping":
		m.reply(req.ID, map[string]any{})

	case "tools/list":
		list := m.toolList()
		log.Printf("[mcp] 平台拉取工具清单：%d 个", len(list))
		m.reply(req.ID, map[string]any{"tools": list})

	case "tools/call":
		var p struct {
			Name      string          `json:"name"`
			Arguments json.RawMessage `json:"arguments"`
		}
		if err := json.Unmarshal(req.Params, &p); err != nil {
			m.replyErr(req.ID, -32602, "参数解析失败")
			return
		}
		text, err := m.call(p.Name, p.Arguments)
		m.mu.Lock()
		m.tools++
		m.last = p.Name
		m.mu.Unlock()
		if err != nil {
			m.reply(req.ID, map[string]any{
				"content": []any{map[string]any{"type": "text", "text": err.Error()}},
				"isError": true,
			})
			return
		}
		m.reply(req.ID, map[string]any{
			"content": []any{map[string]any{"type": "text", "text": text}},
			"isError": false,
		})

	default:
		m.replyErr(req.ID, -32601, "不支持的方法: "+req.Method)
	}
}

func (m *MCP) toolList() []any {
	str := func(desc string) map[string]any {
		return map[string]any{"type": "string", "description": desc}
	}
	return []any{
		map[string]any{
			"name":        "self.music.search",
			"description": "在本机五家曲库（网易/QQ/酷狗/酷我/咪咕）里搜歌。返回候选列表（序号、歌名、歌手、来源），让用户挑一首后用 self.music.play 播放。",
			"inputSchema": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"query": str("搜索词，可以是歌名、歌手，或「歌手 歌名」"),
				},
				"required": []any{"query"},
			},
		},
		map[string]any{
			"name":        "self.music.play",
			"description": "播放歌曲。可以直接给「歌手 歌名」，也可以给 self.music.search 返回的序号（index）。播放会立刻在设备上开始。",
			"inputSchema": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"query": str("歌名或「歌手 歌名」；和 index 二选一"),
					"index": map[string]any{"type": "number", "description": "上一次 search 结果里的序号，从 1 开始"},
				},
			},
		},
	}
}

func (m *MCP) call(name string, args json.RawMessage) (string, error) {
	var a struct {
		Query string `json:"query"`
		Index int    `json:"index"`
	}
	_ = json.Unmarshal(args, &a)

	switch name {
	case "self.music.search":
		q := strings.TrimSpace(a.Query)
		if q == "" {
			return "", fmt.Errorf("query 不能为空")
		}
		list, err := m.api.Search(q)
		if err != nil {
			return "", err
		}
		m.api.RememberSearch(list)
		var b strings.Builder
		for i, s := range list {
			if i >= 8 {
				break
			}
			fmt.Fprintf(&b, "%d. %s - %s（%s）\n", i+1, s.Name, s.Singer, s.Source)
		}
		log.Printf("[mcp] 搜索 %q，返回 %d 条", q, len(list))
		return strings.TrimSpace(b.String()), nil

	case "self.music.play":
		if a.Index > 0 {
			s, err := m.api.PlayByIndex(a.Index)
			if err != nil {
				return "", err
			}
			log.Printf("[mcp] 播放第 %d 条: %s - %s", a.Index, s.Name, s.Singer)
			return fmt.Sprintf("正在播放《%s》- %s", s.Name, s.Singer), nil
		}
		q := strings.TrimSpace(a.Query)
		if q == "" {
			return "", fmt.Errorf("query 和 index 至少给一个")
		}
		s, err := m.api.PlayByName(q)
		if err != nil {
			return "", err
		}
		log.Printf("[mcp] 播放 %q → %s - %s", q, s.Name, s.Singer)
		return fmt.Sprintf("正在播放《%s》- %s", s.Name, s.Singer), nil
	}
	return "", fmt.Errorf("未知工具: %s", name)
}
