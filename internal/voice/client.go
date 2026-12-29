package voice

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/gorilla/websocket"
)

// errBusy 表示上一轮问答还没收尾。会话循环靠它区分「忙」和「真错」。
var errBusy = errors.New("上一句还没说完")

// r47：一轮问答的三个时间口径。旧版把「整轮 12 秒」当唯一超时，
// 小智讲长篇故事时必然踩线 —— 手心按不下停表，屏幕就在它还在说话时
// 显示「在听，请说」。
const (
	// askStall：云端在「回答中」多久没有任何数据（文本或音频）才算真卡死。
	// 正常的长回答里帧是连续的；LLM 换段时的两三秒停顿不算。
	askStall = 25 * time.Second
	// ttsStall：TTS 期间多久没有消息就当 tts stop 丢了。旧版是 1.5 秒，
	// 句间换气就被判「说完了」，一场长回答被截成两半。
	ttsStall = 6 * time.Second
	// audioBusyMax 是「C 侧报告开始出声」的兜底有效期。播放队列上限
	// 200 帧 × 60ms = 12 秒，超过还没有「已安静」的通知就自己过期。
	audioBusyMax = 13 * time.Second
)

// Config 是语音客户端的全部外部依赖。
type Config struct {
	OTAURL     string
	WSURL      string
	Token      string
	DeviceID   string // 上报给服务端的设备号，用网卡 MAC
	ClientID   string // 设备 UUID，首次生成后要持久化，否则服务端每次当新设备
	Dir        string // 安装目录，bin/akuzhi-audio 在里面
	APIBase    string // 本机 akucenter 控制面
	Bandwidth  string // opus 带宽：nb / mb / wb / full
	AskTimeout time.Duration
	// AutoWake 打开后音频桥常驻做能量 VAD，听到人声自动开始问答（r34 的行为）。
	// 默认关闭：小智只由电源键那一站触发 —— 自动唤醒在真实环境里噪声误触发
	// 和「自己听见自己」的问题都不值得，按键是最可控的。
	AutoWake bool
	// SessionIdle 是兜底：人和小智都长时间没动静才收会话，默认 30 分钟。
	// 注意这不是「用户没说话」的计时 —— 小智在讲长篇故事时，用户一句话
	// 不说也属于正常对话，静默计时由小智的 TTS 持续刷新。
	SessionIdle time.Duration
}

// State 给屏和 HTTP 看的一眼状态。
type State struct {
	Connected bool   `json:"connected"`
	Busy      bool   `json:"busy"`
	LastText  string `json:"last_text"`
	LastSay   string `json:"last_say"`
	Emotion   string `json:"emotion"`
	LastErr   string `json:"last_error"`
	TTSRate   int    `json:"tts_rate"`
	Asks      int    `json:"asks"`
}

type Client struct {
	cfg   Config
	api   *API
	tools *Tools
	audio *Audio

	mu    sync.Mutex
	ws    *websocket.Conn
	wmu   sync.Mutex
	st    State
	busy  bool
	done  chan struct{} // 本次问答结束
	ttsOn bool
	lastA time.Time
	// lastTTSStop 是上一句回答播完的时刻。关麦重开的那一下，C 侧 VAD
	// 可能还听得到喇叭的余音，这里再加一层 900ms 静默，别让它自己接话。
	lastTTSStop time.Time
	// muteUntil 之前收到的 TTS 帧一律丢弃：本地接管点歌后，服务端
	// 可能已经把这句错误结论推出去了，靠它挡住尾巴。
	muteUntil time.Time
	pending   []func() // TTS 播完之后再执行的动作
	stopMusic bool
	// 语音点的歌没人按「下一首」：浏览器不开的时候，队列播完就停了。
	// 这里记一个最近点歌时间，在这段时间内由客户端自己接管自动续播。
	voicePlayAt time.Time
	// 服务端会按 descriptors 下发 iot 命令（实测 Music.Next 能下来）。
	// 本地关键词路由是兜底：给服务端 1.5 秒先动手，它动了我们就不重复执行。
	iotUsed atomic.Bool
	// lastSTMAt 是最后一次识别到人声的时间，会话用它算「静默多久」。
	lastSTMAt time.Time
	// lastRx 是最后一次收到云端任何消息（文本或音频帧）的时间。
	// r47：单轮超时和 TTS 卡死判定都改看它 —— 云端在讲长篇故事时帧不断，
	// 只要还在来东西就不能算「没有回应」。
	lastRx time.Time
	// audioUntil 是「喇叭还在响」的截止时刻（C 侧 'S' 帧报告）。
	// 用截止时刻而不是布尔：万一桥没来得及报「已安静」，它自己会过期，
	// 屏幕不会被永久卡在「在回答…」。
	audioUntil time.Time
	// lastBotAt 是小智最后一次出声（TTS 文本 / 下行音频帧）的时间。
	// r46：只有人说话才算活跃是不够的 —— 讲长篇睡前故事时用户一句话都不说，
	// 旧版 60 秒就判静默超时，故事正讲到「用她那如银铃般清脆悦耳的歌声
	// 唤醒小月」就把会话关了。小智还在讲，就不算静默。
	lastBotAt time.Time

	// 连续对话会话（见 session.go）。sessStop 关闭即退出循环。
	sessMu     sync.Mutex
	sess       SessionState
	sessStop   chan struct{}
	sessClosed bool

	// M23-r50：官方 OTA 下发的设备绑定验证码与连接凭证。
	act *ActivationManager

	// r65：复读鸭（本地录音复读，不走云端）。duckState 由音频桥 'D' 帧更新：
	// listening（等宝宝说话）/ hearing（宝宝正在说）/ talking（鸭子复读+跳舞）。
	duck      bool
	duckState string
	duckCount int
	duckErr   string
	duckAt    time.Time

	OnState func(State)
}

func New(cfg Config) (*Client, error) {
	if cfg.OTAURL == "" {
		cfg.OTAURL = DefaultOTA
	}
	if cfg.WSURL == "" {
		cfg.WSURL = DefaultWS
	}
	if cfg.AskTimeout <= 0 {
		cfg.AskTimeout = 30 * time.Second
	}
	if cfg.SessionIdle <= 0 {
		cfg.SessionIdle = SessionIdle
	}
	if cfg.APIBase == "" {
		cfg.APIBase = "http://127.0.0.1:80"
	}
	audio, err := NewAudio(cfg.Dir)
	if err != nil {
		return nil, err
	}
	api := NewAPI(cfg.APIBase)
	c := &Client{
		cfg: cfg, api: api, tools: NewTools(api), audio: audio,
		act: NewActivationManager(cfg.OTAURL, cfg.DeviceID, cfg.ClientID),
		st:  State{},
	}
	// C 侧播放线程报告「喇叭开始响 / 已经安静」。屏幕靠它判断「小智还在
	// 说话」，而不是只看 tts 事件 —— tts stop 之后声卡里还躺着几秒音频
	// （播放队列 200×60ms），这段时间说「在听，请说」就是在骗人。
	audio.SetOnPlayback(func(on bool) {
		c.mu.Lock()
		if on {
			c.audioUntil = time.Now().Add(audioBusyMax)
		} else {
			c.audioUntil = time.Time{}
		}
		c.mu.Unlock()
	})
	api.OnPlay = func() {
		c.mu.Lock()
		c.voicePlayAt = time.Now()
		c.mu.Unlock()
		// 会话里点了歌：把正在听的那一轮立刻收尾，喇叭让给音乐。
		// 不收尾的话 Ask 结束时会发现「音乐在播」再 MusicPause 一次，
		// 刚起播的歌被按掉、页面在聊天页和音乐页之间来回跳。
		c.sessMu.Lock()
		live := c.sess.Active
		c.sessMu.Unlock()
		if live {
			// 先收尾（finishAsk 会把阶段改回 listening），再标回 music
			c.finishAsk()
			c.setPhase("music")
		}
	}
	audio.SetOnVoice(c.onVoice)
	audio.SetOnDuck(c.onDuckFrame)
	return c, nil
}

func (c *Client) Audio() *Audio { return c.audio }

// watchAutoNext 语音点歌后的自动续播。只在自己点过歌的那段时间接管，
// 避免和开着的网页控制台抢「下一首」（两边都 advance 会连跳两首）。
func (c *Client) watchAutoNext(ctx context.Context) {
	t := time.NewTicker(3 * time.Second)
	defer t.Stop()
	busyAdv := false
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		c.mu.Lock()
		recent := time.Since(c.voicePlayAt) < 40*time.Minute
		c.mu.Unlock()
		if !recent || busyAdv {
			continue
		}
		st := c.api.MusicStatus()
		if !st.AutoNext {
			continue
		}
		busyAdv = true
		go func() {
			defer func() { busyAdv = false }()
			if s, err := c.api.MusicNext(false); err != nil {
				log.Printf("[voice] 自动续播失败: %v", err)
			} else {
				log.Printf("[voice] 自动续播: %s - %s", s.Name, s.Singer)
			}
		}()
	}
}
func (c *Client) API() *API { return c.api }

// State 返回状态快照。
func (c *Client) State() State {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.st
}

func (c *Client) setState(f func(*State)) {
	c.mu.Lock()
	f(&c.st)
	st := c.st
	c.mu.Unlock()
	if c.OnState != nil {
		c.OnState(st)
	}
}

// Run 保持长连接：连上 → 读循环 → 断了退避重连。ctx 取消即退出。
func (c *Client) Run(ctx context.Context) {
	go c.watchAutoNext(ctx)
	go c.watchVAD(ctx)
	// M23-r50：绑定状态固定 90 秒重问一次 OTA，不依赖 WS 是否刚好断线。
	go c.watchActivation(ctx)
	backoff := time.Second
	for ctx.Err() == nil {
		if err := c.connect(ctx); err != nil {
			log.Printf("[voice] 连接失败: %v", err)
			c.setState(func(s *State) { s.Connected = false; s.LastErr = err.Error() })
			select {
			case <-ctx.Done():
				return
			case <-time.After(backoff):
			}
			if backoff < 20*time.Second {
				backoff *= 2
			}
			continue
		}
		backoff = time.Second
		c.readLoop(ctx)
		// r65：复读鸭是纯本地功能，云端每 60 秒强制重连时不能把音频桥重启，
		// 否则宝宝正说着话/鸭子正复读就被打断一下。
		c.mu.Lock()
		duckOn := c.duck
		c.mu.Unlock()
		if !duckOn {
			c.audio.Stop()
		}
		c.setState(func(s *State) { s.Connected = false })
		select {
		case <-ctx.Done():
			return
		// 官方云每个会话只给约 60 秒，到点就踢。重连要快 ——
		// 慢一点用户正好在这期间按了按键，整句话就白说了。
		case <-time.After(300 * time.Millisecond):
		}
	}
}

func (c *Client) connect(ctx context.Context) error {
	if c.act == nil {
		c.act = NewActivationManager(c.cfg.OTAURL, c.cfg.DeviceID, c.cfg.ClientID)
	}
	wsURL, token := c.cfg.WSURL, c.cfg.Token
	if wsURL == "" || token == "" {
		// M23-r50：一次 OTA 同时干两件事 —— 拿连接凭证、拿绑定验证码。
		// 官方 v1 每分钟踢一次连接，所以每次重连都会自动感知
		// 「用户是否已经去 xiaozhi.me 绑定完」，不用另起轮询。
		info := c.act.Refresh()
		u, t := c.act.Credentials()
		if info.Error != "" || u == "" {
			if info.Error != "" {
				log.Printf("[voice] OTA 未取到信息(%v)，用内置地址继续", info.Error)
			}
			u, t = DefaultWS, "test-token"
		}
		if u != "" {
			wsURL = u
		}
		if t != "" {
			token = t
		}
		if info.Required {
			log.Printf("[activation] 设备待绑定：打开 %s 输入验证码 %s",
				info.URL, info.Code)
		}
	}
	if wsURL == "" {
		wsURL = DefaultWS
	}
	if token == "" {
		token = "test-token"
	}

	hdr := http.Header{}
	hdr.Set("Authorization", "Bearer "+token)
	hdr.Set("Protocol-Version", fmt.Sprint(ProtocolVer))
	hdr.Set("Device-Id", c.cfg.DeviceID)
	hdr.Set("Client-Id", c.cfg.ClientID)

	d := websocket.Dialer{HandshakeTimeout: 10 * time.Second}
	conn, resp, err := d.DialContext(ctx, wsURL, hdr)
	if err != nil {
		if resp != nil {
			return fmt.Errorf("%w (HTTP %d)", err, resp.StatusCode)
		}
		return err
	}
	conn.SetReadDeadline(time.Now().Add(15 * time.Second))

	if err := c.sendJSON(conn, HelloMessage{
		Type: "hello", Version: ProtocolVer, Transport: TransportName,
		AudioParams: AudioParams{
			Format: "opus", SampleRate: UpRate, Channels: UpChannels,
			FrameDuration: UpFrameMS,
		},
	}); err != nil {
		conn.Close()
		return err
	}

	// 等对端 hello 拿到 TTS 采样率，再按这个采样率起音频桥
	rate := 24000
	for {
		mt, data, err := conn.ReadMessage()
		if err != nil {
			conn.Close()
			return fmt.Errorf("等 hello 失败: %w", err)
		}
		if mt != websocket.TextMessage {
			continue
		}
		var head struct {
			Type        string       `json:"type"`
			AudioParams *AudioParams `json:"audio_params"`
		}
		if json.Unmarshal(data, &head) != nil {
			continue
		}
		if head.Type == "hello" {
			if head.AudioParams != nil && head.AudioParams.SampleRate > 0 {
				rate = head.AudioParams.SampleRate
			}
			break
		}
	}
	conn.SetReadDeadline(time.Time{})

	c.mu.Lock()
	c.ws = conn
	// 新连接意味着上一轮问答已经作废：旧 ws 的 tts/stop 永远不会来了。
	// 不清这两个标志就会永久卡在「TTS 播放中 / 上一句还没说完」，
	// 表现是重连一次之后喊破嗓子也没反应（云侧每 60s 断一次，必踩）。
	c.busy = false
	c.ttsOn = false
	c.lastA = time.Time{}
	c.mu.Unlock()

	// r65：复读鸭模式还开着且音频桥还活着时，云端重连不重启动音频桥，
	// 免得打断宝宝正在听/复读的那一句；桥真的挂了才按新采样率拉起并重新进入复读。
	c.mu.Lock()
	duck := c.duck
	c.mu.Unlock()
	if !(duck && c.audio.Running()) {
		if err := c.audio.Start(rate, c.cfg.Bandwidth); err != nil {
			conn.Close()
			return err
		}
		if !c.cfg.AutoWake {
			/* 默认不开自动唤醒：C 侧 VAD 是默认开的，这里连上就关掉，
			 * 只保留电源键（POST /ask）触发。 */
			_ = c.audio.SetVAD(false)
		}
		if duck {
			_ = c.audio.DuckStart()
		}
	}
	c.setState(func(s *State) {
		s.Connected = true
		s.TTSRate = rate
		s.LastErr = ""
	})
	log.Printf("[voice] 已连接 %s（TTS %d Hz）", wsURL, rate)
	return nil
}

func (c *Client) sendJSON(conn *websocket.Conn, v any) error {
	// gorilla/websocket 不允许多个 goroutine 同时写：心跳、iot 上报、
	// listen start/stop 都可能并发，必须串行化，否则偶发 panic。
	c.wmu.Lock()
	defer c.wmu.Unlock()
	conn.SetWriteDeadline(time.Now().Add(8 * time.Second))
	return conn.WriteJSON(v)
}

// keepAlive 官方云在 60 秒无数据时会主动断开（实测稳定每 60s 一次
// close 1006）。待机时不发音频，只能靠 WS ping 维持连接 —— 否则
// 按下按键的那一下很可能正撞在重连窗口里，整句话丢掉。
func (c *Client) keepAlive(ctx context.Context, conn *websocket.Conn) {
	t := time.NewTicker(25 * time.Second)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			c.wmu.Lock()
			err := conn.WriteControl(websocket.PingMessage, nil, time.Now().Add(5*time.Second))
			c.wmu.Unlock()
			if err != nil {
				return
			}
		}
	}
}

func (c *Client) send(v any) error {
	c.mu.Lock()
	conn := c.ws
	c.mu.Unlock()
	if conn == nil {
		return errors.New("未连接")
	}
	return c.sendJSON(conn, v)
}

func (c *Client) readLoop(ctx context.Context) {
	c.mu.Lock()
	conn := c.ws
	c.mu.Unlock()
	if conn == nil {
		return
	}
	go c.keepAlive(ctx, conn)
	for {
		mt, data, err := conn.ReadMessage()
		if err != nil {
			log.Printf("[voice] 读断开: %v", err)
			return
		}
		if mt == websocket.BinaryMessage {
			c.mu.Lock()
			c.lastRx = time.Now()
			mute := time.Now().Before(c.muteUntil)
			busy := c.busy
			c.mu.Unlock()
			// 没有正在进行的问答、也不在会话里，就一个字都不许出声。
			// 之前只看 muteUntil（本地接管才设），会话结束后云端晚到的
			// 半句 / 告别语照样往喇叭里灌 —— 表现就是屏幕回时钟了，
			// 小智还在自言自语（实测拖了 70 秒）。
			if mute || (!busy && !c.sessionLive()) {
				continue
			}
			c.mu.Lock()
			c.lastA = time.Now()
			c.lastBotAt = time.Now() // 小智正在出声，会话不能算静默
			c.mu.Unlock()
			if err := c.audio.Play(data); err != nil {
				log.Printf("[voice] 送播放失败: %v", err)
			}
			continue
		}
		c.handleText(data)
	}
}

func (c *Client) handleText(data []byte) {
	var head struct {
		Type string `json:"type"`
	}
	if json.Unmarshal(data, &head) != nil {
		return
	}
	c.mu.Lock()
	c.lastRx = time.Now()
	c.mu.Unlock()
	switch head.Type {
	case "stt":
		var m STTMessage
		if json.Unmarshal(data, &m) != nil {
			return
		}
		text := strings.TrimSpace(m.Text)
		if text == "" {
			return
		}
		log.Printf("[voice] 识别: %s", text)
		c.mu.Lock()
		c.lastSTMAt = time.Now()
		c.mu.Unlock()
		// 单字幻觉：环境声/喇叭余音被 ASR 听成「就。」「不。」「我。」「没。」。
		// 交给云端它会当成真问题接着答，还会念 % self.music.search...。
		// 这类残片本地直接掐掉，不进对话。
		if isNoiseText(text) {
			log.Printf("[voice] 忽略单字残片 %q", text)
			c.muteAndAbort()
			return
		}
		c.setPhase("thinking") // 会话内：字幕立刻显示「你说了什么」
		c.setCaption(text, "")
		c.setState(func(s *State) { s.LastText = text })
		go c.runTools(text)

	case "tts":
		var m TTSMessage
		if json.Unmarshal(data, &m) != nil {
			return
		}
		switch m.State {
		case "start":
			_ = c.audio.Flush()
			// TTS 一开始就关麦：这张声卡是喇叭贴着麦克风的盒子，
			// 边播边听会把自己的回答再识别一遍（实测会出现「我。」）。
			_ = c.audio.Capture(false)
			c.mu.Lock()
			c.ttsOn = true
			c.lastBotAt = time.Now() // 小智开始回答，静默计时归零
			c.mu.Unlock()
			c.setPhase("speaking")
		case "sentence_start":
			if m.Text != "" {
				log.Printf("[voice] 回答: %s", m.Text)
				c.mu.Lock()
				c.lastBotAt = time.Now()
				c.mu.Unlock()
				c.setCaption("", m.Text)
				c.setState(func(s *State) { s.LastSay = m.Text })
			}
		case "stop":
			c.finishAsk()
		}

	case "llm":
		var m LLMMessage
		if json.Unmarshal(data, &m) == nil && m.Emotion != "" {
			c.setState(func(s *State) { s.Emotion = m.Emotion })
		}

	case "iot":
		var m IoTMessage
		if json.Unmarshal(data, &m) == nil && len(m.Commands) > 0 {
			log.Printf("[voice] 收到 iot 命令 %d 条", len(m.Commands))
			c.runCommands(m.Commands)
		}

	case "alert":
		log.Printf("[voice] alert: %s", string(data))
	}
}

// runTools 本地兜底执行。
// 实测官方云会按照 descriptors 下发 iot 命令，那才是最「懂语义」的执行方；
// 本地关键词只在服务端没动作时补位，所以先等 1.5 秒再看它有没有动手。
func (c *Client) runTools(text string) {
	out, ok := c.tools.Exec(text)
	if !ok {
		return
	}
	if out.Say != "" {
		log.Printf("[voice] 本地意图: %s", out.Say)
	}
	if out.Hint != "" {
		// 本地没有 TTS，「没听清歌名」这种提示只能写在聊天页的字幕上；
		// 再往下会被 LocalOnly 掐掉这一轮云端回答，用户不会听到噪音。
		c.setCaption("", out.Hint)
	}
	if out.After == nil {
		return
	}
	if out.LocalOnly {
		// 本地曲库比云端那套大得多：云端搜「屠洪刚」「林子祥」会回
		// 「没有这首歌」，和屏幕上已经开播的卡片自相矛盾。这类指令
		// 直接掐掉这一轮云端回答，本地立刻执行，别再让人听见相反的结论。
		go func() {
			c.muteAndAbort()
			c.after(fnWrap(out.After, out.Say))
		}()
		return
	}
	go func() {
		time.Sleep(1500 * time.Millisecond)
		if c.iotUsed.Load() {
			log.Printf("[voice] 服务端已下发命令，跳过本地执行")
			return
		}
		c.after(fnWrap(out.After, out.Say))
	}()
}

// after 把「出声类」动作排到 TTS 播完之后。TTS 还在播就排队，
// 已经播完就直接执行 —— 否则用户说完「下一首」要等半秒才开始。
func (c *Client) after(fn func()) {
	c.mu.Lock()
	busy := c.busy
	if busy {
		c.pending = append(c.pending, fn)
	}
	c.mu.Unlock()
	if !busy {
		// TTS 已经说完了，把喇叭交出去再执行 —— 后面的动作多半是开音乐，
		// 不交出去 akuplayer 会因为设备忙直接退出（码 5）。
		_ = c.audio.Release()
		fn()
	}
}

func fnWrap(fn func(), say string) func() {
	return func() {
		if say != "" {
			log.Printf("[voice] 执行: %s", say)
		}
		fn()
	}
}

// runCommands 处理服务端下发的 iot 命令（实测官方云会下发）。
// 出声类（音乐/电台）必须排到 TTS 之后：喇叭只有一只，先让它把话说完。
func (c *Client) runCommands(cmds []IoTCommand) {
	c.iotUsed.Store(true)
	for _, cmd := range cmds {
		cmd := cmd
		audio := cmd.Name == "Music" || cmd.Name == "Radio"
		run := func() {
			if err := c.applyCommand(cmd); err != nil {
				log.Printf("[voice] 命令 %s.%s%v 失败: %v", cmd.Name, cmd.Method, cmd.Parameters, err)
			} else {
				log.Printf("[voice] 命令 %s.%s%v 完成", cmd.Name, cmd.Method, cmd.Parameters)
			}
		}
		if audio {
			c.after(run)
		} else {
			run()
			c.reportStates()
		}
	}
}

// screenPageAllowed 决定云端能不能在会话进行中切页（r45）。
//
// 现场根因：用户说「讲个睡前故事」，云端一边回答一边下发
// Screen.SetPage("blank")。屏幕离开聊天页后，本地的会话轮询把它当成
// 「用户走了」，20:11:46 直接把会话掐掉 —— 故事断在半句、屏幕全黑，
// 之后喊小智完全没有反应。所以会话期间只放行 chat / music（点歌要露
// 封面），其余切页请求明确拒绝：宁可让云端知道切不了，也不能让它
// 有杀死一场对话的能力。
func screenPageAllowed(live bool, page string) error {
	if !live || page == "chat" || page == "music" {
		return nil
	}
	return fmt.Errorf("会话进行中，忽略切页 %q", page)
}

func (c *Client) applyCommand(cmd IoTCommand) error {
	n := func(k string) int {
		switch v := cmd.Parameters[k].(type) {
		case float64:
			return int(v)
		case int:
			return v
		}
		return 0
	}
	s := func(k string) string {
		if v, ok := cmd.Parameters[k].(string); ok {
			return v
		}
		return ""
	}
	switch cmd.Name {
	case "Speaker":
		switch cmd.Method {
		case "SetVolume":
			// 服务端按 0~100 的百分比下发（实测「音量调到30」给的就是 30），
			// 本机档位是 0~63，必须换算，否则 30 会被当成接近一半的响度。
			_, max := c.api.Volume()
			if max <= 0 {
				max = 63
			}
			v := n("volume")
			if v <= 100 {
				v = v * max / 100
			}
			return c.api.SetVolume(v)
		}
	case "Backlight":
		switch cmd.Method {
		case "SetBrightness":
			return c.api.SetBrightness(n("brightness"))
		}
	case "Music":
		switch cmd.Method {
		case "Play":
			_, err := c.api.PlayByName(s("name"))
			return err
		case "Pause":
			return c.api.MusicPause()
		case "Stop":
			return c.api.MusicStop()
		case "Next":
			_, err := c.api.MusicNext(false)
			return err
		case "Prev":
			_, err := c.api.MusicNext(true)
			return err
		}
	case "Radio":
		switch cmd.Method {
		case "Open":
			_, err := c.api.RadioOpen(s("name"))
			return err
		case "Stop":
			return c.api.RadioStop()
		}
	case "Screen":
		if cmd.Method == "SetPage" {
			page := s("page")
			if err := screenPageAllowed(c.sessionLive(), page); err != nil {
				return err
			}
			return c.api.SetPage(page)
		}
	case "System":
		if cmd.Method == "GetInfo" {
			return nil // 状态由 reportStates 带回去
		}
	case "Pet":
		return c.api.PetInteract(s("action"))
	}
	return fmt.Errorf("未知命令")
}

// descriptors 是我们上报给服务端的能力清单，等价于 MCP 的 tools/list。
func descriptors() []Descriptor {
	num := func(desc string) Property { return Property{Description: desc, Type: "number"} }
	param := func(desc string) Parameter { return Parameter{Description: desc, Type: "number"} }
	strp := func(desc string) Parameter { return Parameter{Description: desc, Type: "string"} }
	return []Descriptor{
		{
			Name: "Speaker", Description: "扬声器，控制音量",
			Properties: map[string]Property{"volume": num("当前音量")},
			Methods: map[string]Method{
				"SetVolume": {Description: "设置音量", Parameters: map[string]Parameter{
					"volume": param("0 到 100 的整数"),
				}},
			},
		},
		{
			Name: "Backlight", Description: "屏幕背光",
			Properties: map[string]Property{"brightness": num("亮度百分比")},
			Methods: map[string]Method{
				"SetBrightness": {Description: "设置亮度", Parameters: map[string]Parameter{
					"brightness": param("0 到 100 的整数"),
				}},
			},
		},
		// Music 刻意不上报。
		//
		// 上报了它，云端就会以为点歌成功：实测它会先念「% self.music.search...」，
		// 再宣称「《RISE》已经开始放了」「正在给你播放《晴天》」—— 本地一首都没播。
		// 根因是语音走 tenclass、MCP 接入点属 xiaozhi.me，两端不互通，云端手里
		// 只有工具定义、没有真实执行结果，只能编。
		//
		// 点歌全由本地 tools 处理：能播就接管（音乐本身就是回应），
		// 播不了就不接管 —— 这时云端没有音乐工具可用，只会说人话
		// （「我这边没法直接放」「没找到这首歌」），正好是用户想听到的。
		{
			Name: "Radio", Description: "网络电台",
			Methods: map[string]Method{
				"Open": {Description: "打开电台", Parameters: map[string]Parameter{"name": strp("台名，可为空")}},
				"Stop": {Description: "关闭电台"},
			},
		},
		{
			Name: "Screen", Description: "屏幕显示内容",
			Methods: map[string]Method{
				"SetPage": {Description: "切换页面：clock 时钟 / radio 电台 / pet 宠物 / music 音乐 / duck 复读鸭",
					Parameters: map[string]Parameter{"page": strp("页面名")}},
			},
		},
		{
			Name: "System", Description: "设备系统状态：磁盘、内存、CPU、运行时长",
			Methods: map[string]Method{
				"GetInfo": {Description: "查询设备当前状态"},
			},
		},
		{
			Name: "Pet", Description: "桌面宠物",
			Methods: map[string]Method{
				"Interact": {Description: "和宠物互动", Parameters: map[string]Parameter{"action": strp("pet 抚摸 / feed 喂食")}},
			},
		},
	}
}

func (c *Client) reportDescriptors() {
	_ = c.send(IoTMessage{
		Type: "iot", Update: true, Descriptors: descriptors(),
	})
}

func (c *Client) reportStates() {
	v, max := c.api.Volume()
	st := c.api.State()
	_ = c.send(IoTMessage{
		Type: "iot", Update: true,
		States: []StateItem{
			{Name: "Speaker", State: map[string]any{"volume": v * 100 / max}},
			{Name: "Backlight", State: map[string]any{"brightness": st.Brightness}},
			{Name: "System", State: map[string]any{
				"disk_used": st.DiskUsed, "disk_total": st.DiskTotal, "disk_pct": st.DiskPct,
				"cpu": int(st.CPU), "mem_mb": int(st.MemMB), "uptime": st.Uptime,
			}},
		},
	})
}

// Ask 触发一次问答：暂停音乐 → 开麦 → 等 TTS 播完 → 执行动作 → 恢复音乐。
// onVoice 是 C 侧 VAD 报「有人开口了」。这里再做最后一道判断：
// 正在问答、或 TTS 正在播、或音乐正放着，都不接。
// 音乐那条很关键 —— 同一张声卡上喇叭紧挨着麦克风，放歌时 VAD 会被
// 音乐本身触发，变成「一放歌就自己问一句」。
func (c *Client) onVoice() {
	c.mu.Lock()
	busy, tts := c.busy, c.ttsOn
	// 回答刚播完的头 900ms 不接：喇叭余音还在，接了就是自己跟自己聊。
	// C 侧已经有 last_play_ms 保护，这是第二道闸 —— 两边时钟和 drain
	// 时机都不一样，宁可多等半秒，也不要让小智复读自己的话。
	quiet := !c.lastTTSStop.IsZero() && time.Since(c.lastTTSStop) < 900*time.Millisecond
	c.mu.Unlock()
	if busy || tts || quiet {
		return
	}
	if st := c.api.MusicStatus(); st.Playing {
		return
	}
	log.Printf("[voice] VAD 检测到人声，自动开始问答")
	// 必须异步：onVoice 是在 readLoop 里被调用的，同步跑 Ask 会把读循环
	// 卡住 18 秒 —— 服务端回的 TTS 音频和 tts/stop 消息全都读不到，必超时。
	go func() {
		if err := c.Ask(); err != nil {
			log.Printf("[voice] 自动问答未开始: %v", err)
		}
	}()
}

// watchVAD 按音乐播放状态开关 VAD。音乐一响就关，停了再开。
// 连接重建会重启音频桥（C 侧 VAD 默认打开），所以这个轮询一直跑着兜底。
func (c *Client) watchVAD(ctx context.Context) {
	t := time.NewTicker(3 * time.Second)
	defer t.Stop()
	on := c.cfg.AutoWake // connect() 里已经按这个把 C 侧 VAD 设过一次
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		c.mu.Lock()
	duckOn := c.duck
	c.mu.Unlock()
	want := c.cfg.AutoWake && !duckOn && !c.api.MusicStatus().Playing
		if want == on {
			continue
		}
		if err := c.audio.SetVAD(want); err != nil {
			// 音频桥正在重建，下一轮再说
			continue
		}
		on = want
		if want {
			log.Printf("[voice] 音乐已停，VAD 恢复监听")
		} else {
			log.Printf("[voice] 音乐播放中，VAD 暂停")
		}
	}
}

// waitConn 等连接就绪。官方云每 60 秒强制断开一次，重连要 1 秒左右；
// 用户按键的时间点是随机的，撞上的概率不低，所以宁可等一会儿再问，
// 也不要直接回「还没连上」。
func (c *Client) waitConn(d time.Duration) error {
	deadline := time.Now().Add(d)
	for {
		c.mu.Lock()
		ok := c.ws != nil && c.st.Connected
		c.mu.Unlock()
		if ok {
			return nil
		}
		if time.Now().After(deadline) {
			return errors.New("还没连上小智服务")
		}
		time.Sleep(100 * time.Millisecond)
	}
}

func (c *Client) Ask() error { return c.askWith(c.cfg.AskTimeout) }

// askWith 是 Ask 的本体：会话内单轮用更短的超时，静默判定才够细。
func (c *Client) askWith(timeout time.Duration) error {
	if err := c.waitConn(4 * time.Second); err != nil {
		return err
	}
	c.mu.Lock()
	if c.ws == nil {
		c.mu.Unlock()
		return errors.New("还没连上小智服务")
	}
	if c.busy {
		c.mu.Unlock()
		return errBusy
	}
	c.busy = true
	c.iotUsed.Store(false)
	c.done = make(chan struct{})
	c.ttsOn = false
	c.pending = nil
	done := c.done
	c.mu.Unlock()

	c.setState(func(s *State) { s.Busy = true; s.Asks++ })

	// 声卡只有一张：TTS 要出声，音乐必须先让位
	ms := c.api.MusicStatus()
	c.mu.Lock()
	c.stopMusic = ms.Playing || ms.Paused
	c.mu.Unlock()
	if ms.Playing {
		_ = c.api.MusicPause()
	}

	c.reportDescriptors()
	c.reportStates()
	// 上一轮的残帧先清掉再开麦，否则会把旧话当新输入送上去
	c.audio.DrainFrames()
	if err := c.send(ListenMessage{Type: "listen", State: "start", Mode: "auto"}); err != nil {
		c.finishAsk()
		return err
	}
	if err := c.audio.Capture(true); err != nil {
		c.finishAsk()
		return err
	}

	go c.pumpUplink(done)
	go c.watchAsk(done)

	started := time.Now()
	tick := time.NewTicker(250 * time.Millisecond)
	defer tick.Stop()
	for {
		select {
		case <-done:
			return nil
		case <-tick.C:
			c.mu.Lock()
			tts := c.ttsOn
			lastRx := c.lastRx
			c.mu.Unlock()
			// r47：只有「等你说」这一段才按轮次计时。云端一旦开始给答案
			// （stt → thinking → 一句句 TTS），音频帧会连续来几百毫秒到
			// 几分钟，这段按回答算，不能拿 12 秒一刀切 —— 否则小智正讲到
			// 一半，本地就把这一轮收尾、相位改回 listening，屏幕显示
			// 「在听，请说」，麦克风也提前打开了（一人一句的规矩随之破掉）。
			if answerStreaming(tts, c.phase(), c.audibleNow()) {
				if !lastRx.IsZero() && time.Since(lastRx) > askStall {
					log.Printf("[voice] 回答中断：%v 没收到任何数据", askStall)
					c.finishAsk()
					return errors.New("回答中断，服务端没有数据")
				}
				continue
			}
			if time.Since(started) > timeout {
				log.Printf("[voice] 本次问答超时（等你说 %v）", timeout)
				c.finishAsk()
				return errors.New("超时，服务端没有回应")
			}
		}
	}
}

// answerStreaming 判断这一轮是不是「云端正在给答案」。是的话，单轮超时
// 就不能按「等你说」的时长来掐 —— 一段长故事可能要讲几分钟。
func answerStreaming(tts bool, phase string, audible bool) bool {
	if tts || audible {
		return true
	}
	return phase == "thinking" || phase == "speaking"
}

// phase 返回会话阶段；没有会话时返回空串。
func (c *Client) phase() string {
	c.sessMu.Lock()
	defer c.sessMu.Unlock()
	return c.sess.Phase
}

// audibleNow 判断「喇叭此刻是否还在响」。
// ttsOn 覆盖整段 TTS 流；tts stop 之后 C 侧队列 + 声卡缓冲还有最多十几秒
// （队列上限 200 帧 × 60ms），要靠桥报「已安静」才能确定真的没声了。
func (c *Client) audibleNow() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.ttsOn {
		return true
	}
	return !c.audioUntil.IsZero() && time.Now().Before(c.audioUntil)
}

// pumpUplink 把音频桥上行的 opus 帧持续送到 ws，直到本次问答结束。
func (c *Client) pumpUplink(done chan struct{}) {
	c.mu.Lock()
	conn := c.ws
	c.mu.Unlock()
	if conn == nil {
		return
	}
	for {
		select {
		case <-done:
			return
		case frame := <-c.audio.Frames():
			// TTS 正在播就一个字都不上行。关麦指令到 C 侧有一帧左右的延迟，
			// 这段时间采集到的正是喇叭里自己的声音，送上去必然被识别成
			// 用户的新问题 —— 表现就是小智答完自己又接一句。
			c.mu.Lock()
			tts := c.ttsOn
			c.mu.Unlock()
			if tts {
				continue
			}
			// 音频是高频写（每 60ms 一帧），必须和 sendJSON 共用一把写锁，
			// 否则 gorilla 会因并发写直接 panic。
			c.wmu.Lock()
			conn.SetWriteDeadline(time.Now().Add(2 * time.Second))
			err := conn.WriteMessage(websocket.BinaryMessage, frame)
			c.wmu.Unlock()
			if err != nil {
				log.Printf("[voice] 上行失败: %v", err)
				return
			}
		}
	}
}

// watchAsk 兜底：服务端有时不发 tts stop，只把音频帧送完。
// 音频静默 1.5 秒且已经出过 TTS，就当这句话说完了。
func (c *Client) watchAsk(done chan struct{}) {
	tick := time.NewTicker(300 * time.Millisecond)
	defer tick.Stop()
	for {
		select {
		case <-done:
			return
		case <-tick.C:
			c.mu.Lock()
			ttsOn := c.ttsOn
			last := c.lastRx
			c.mu.Unlock()
			// r47：不再看「最后一帧音频」1.5 秒 —— 云端换段时的停顿很常见，
			// 那样会把一场长回答当成「说完了」收尾。改看任何消息，放宽到 6 秒，
			// 只有真的丢了 tts stop 才收。
			if ttsOn && !last.IsZero() && time.Since(last) > ttsStall {
				log.Printf("[voice] TTS 停止后 %v 没新消息，收尾本轮", ttsStall)
				c.finishAsk()
				return
			}
		}
	}
}

// muteAndAbort 掐掉服务端这一轮的回答。先静音挡住已经在路上的 TTS 帧，
// 再发 abort 让云端停止生成，最后本地收尾（不然后面要干等 18 秒超时）。
func (c *Client) muteAndAbort() {
	c.mu.Lock()
	c.muteUntil = time.Now().Add(4 * time.Second)
	c.mu.Unlock()
	_ = c.send(map[string]any{"type": "abort", "reason": "local_handled"})
	// abort 只是请云端别再发，已经下发的几百毫秒 PCM 还躺在声卡缓冲里。
	// 不清掉的话「本地接管」等于没接管 —— 实测 12:58:18 打完这行日志，
	// 云端还接着说了 8 秒「《RISE》已经开始放了」。Flush 走 snd_pcm_drop，
	// 立刻哑掉，不是 drain。
	if c.audio != nil {
		_ = c.audio.Flush()
	}
	log.Printf("[voice] 本地接管，掐掉云端回答")
	c.finishAsk()
}

func (c *Client) finishAsk() {
	c.mu.Lock()
	if !c.busy || c.done == nil {
		c.mu.Unlock()
		return
	}
	c.busy = false
	// ttsOn 必须一起复位：它只在 tts/start 时置 true，忘了清就会出现
	// 「聊过一次之后 VAD 永远被当成 TTS 期间」—— 表现就是喊破嗓子也没反应。
	c.ttsOn = false
	c.lastA = time.Time{}
	c.lastTTSStop = time.Now()
	done := c.done
	c.done = nil
	pending := c.pending
	c.pending = nil
	resume := c.stopMusic
	c.stopMusic = false
	c.mu.Unlock()

	select {
	case <-done:
	default:
		close(done)
	}

	_ = c.audio.Capture(false)
	_ = c.send(ListenMessage{Type: "listen", State: "stop"})
	c.setState(func(s *State) { s.Busy = false })
	c.setPhase("listening") // 会话内：这一轮说完了，回到听

	for _, fn := range pending {
		// TTS 的音频还在队列里往外吐，等它吐完再抢喇叭
		time.Sleep(600 * time.Millisecond)
		_ = c.audio.Release()
		fn()
	}
	if resume && len(pending) == 0 {
		_ = c.api.MusicPause()
	}
}

// isNoiseText 判断这条识别结果是不是纯噪声残片。
//
// 真机实录（静置、以及喇叭余音被拾取时）会出现「我。」「没。」「就。」「不。」，
// 交给云端它会当成真问题回答，还会把 MCP 工具名念出来。
// 只挡「去标点后只剩一个无实义字」的情况，正常短指令（停 / 好 / 对）不挡。
func isNoiseText(s string) bool {
	clean := strings.TrimSpace(rePunct.ReplaceAllString(s, ""))
	n := utf8.RuneCountInString(clean)
	if n == 0 {
		return true
	}
	if n == 1 {
		switch clean {
		case "就", "不", "我", "没", "的", "了", "和", "在", "是", "啊", "呀", "吗", "呢", "嗯", "哦", "呃":
			return true
		}
		return false
	}
	// 「播放。」「放播放。」这类只有动词、没有宾语：交回云端它就会念
	// 「% self.music.search...」再编一句「正在给你播放《晴天》」，
	// 而本地什么都没放。直接在本地掐掉。
	if n <= 4 && pureNoise[clean] {
		return true
	}
	return false
}
