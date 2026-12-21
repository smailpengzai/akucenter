package voice

import (
	"context"
	"log"
	"sync"
	"time"
)

// ActivationSite 是官方设备绑定入口，OTA 的 message 第一行也是它。
const ActivationSite = "https://xiaozhi.me"

// activationMissingLimit：官方 OTA 会间歇性只回 websocket、不给 activation
// （真机连采 5 次全无 code，但云端 TTS 仍在播报同一个验证码）。
// 所以一次空码绝不能当成「已绑定」，连续这么多次都没有才翻转状态，
// 期间一律保留最后一次有效验证码，免得屏幕上忽有忽无。
const activationMissingLimit = 3

// ActivationInfo 给 HTTP / 屏幕 / 控制台看的一眼状态。
// 未绑定时 Required=true 且 Code 是 6 位验证码；用户在 xiaozhi.me 绑定后
// 官方 OTA 不再下发 activation.code，Bound 随即变 true。
type ActivationInfo struct {
	Required  bool   `json:"required"`
	Bound     bool   `json:"bound"`
	Code      string `json:"code"`
	Message   string `json:"message"`
	URL       string `json:"url"`
	Challenge string `json:"challenge,omitempty"`
	DeviceID  string `json:"device_id"`
	WSURL     string `json:"ws_url,omitempty"`
	Updated   string `json:"updated"`
	Error     string `json:"error,omitempty"`
}

// ActivationManager 保存最近一次 OTA 的完整结果。
// 官方 v1 的 WS 每约 60 秒会被踢一次，connect() 每次重连都会顺手
// Refresh()，所以绑定成功后最多一分钟就能自动感知，不必另起定时器。
type ActivationManager struct {
	mu      sync.Mutex
	st      ActivationInfo
	res     OTAResult
	missing int // 连续多少次 OTA 没给验证码

	endpoint string
	mac      string
	clientID string
}

func NewActivationManager(endpoint, mac, clientID string) *ActivationManager {
	return &ActivationManager{
		endpoint: endpoint, mac: mac, clientID: clientID,
		st: ActivationInfo{DeviceID: mac, URL: ActivationSite},
	}
}

func (m *ActivationManager) Refresh() ActivationInfo {
	res, err := OTAFull(m.endpoint, m.mac, m.clientID, "1.0.0", "akubox")

	m.mu.Lock()
	prev := m.st
	st := prev
	st.DeviceID = m.mac
	st.URL = ActivationSite
	st.Updated = time.Now().Format("15:04:05")
	if err != nil {
		st.Error = err.Error()
		m.st = st
		m.mu.Unlock()
		return st
	}
	st.Error = ""
	m.res = res
	st.WSURL = res.WSURL
	switch {
	case res.Activation.Code != "":
		// 拿到验证码：刷新并清零「缺码」计数。
		m.missing = 0
		st.Code = res.Activation.Code
		st.Message = res.Activation.Message
		st.Challenge = res.Activation.Challenge
		st.Required, st.Bound = true, false
	case prev.Code != "" && prev.Required:
		// 这次没给码：官方经常这样，别当成绑定成功。连续够多次才翻转，
		// 期间一直保留最后一次有效验证码，屏幕上不会忽有忽无。
		m.missing++
		if m.missing >= activationMissingLimit {
			st.Code, st.Message, st.Challenge = "", "", ""
			st.Required, st.Bound = false, true
		}
	default:
		// 一次验证码都没见过：设备本来就是已绑定状态。
		st.Code, st.Message, st.Challenge = "", "", ""
		st.Required, st.Bound = false, true
	}
	m.st = st
	m.mu.Unlock()

	switch {
	case prev.Updated == "" && st.Bound:
		log.Printf("[activation] 设备已绑定（OTA 未下发验证码，设备号 %s）", st.DeviceID)
	case prev.Code == "" && st.Code != "":
		log.Printf("[activation] 设备未绑定：请打开 %s 输入验证码 %s（设备号 %s）",
			st.URL, st.Code, st.DeviceID)
	case prev.Code != "" && st.Code == "":
		log.Printf("[activation] 设备已绑定，验证码已消失")
	case prev.Code != "" && st.Code != "" && prev.Code != st.Code:
		log.Printf("[activation] 绑定码更新为 %s，请到 %s 输入", st.Code, st.URL)
	}
	return st
}

func (m *ActivationManager) Get() ActivationInfo {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.st
}

// Credentials 返回最近一次 OTA 拿到的 ws 地址与 token。绑定后官方可能
// 换成正式凭证，connect() 每次重连都会用最新值。
func (m *ActivationManager) Credentials() (string, string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.res.WSURL, m.res.Token
}

// Activation 返回当前绑定状态，供 /activation、屏幕与控制台读取。
func (c *Client) Activation() ActivationInfo {
	if c.act == nil {
		return ActivationInfo{URL: ActivationSite}
	}
	return c.act.Get()
}

// RefreshActivation 立刻重问一次官方 OTA（用户点「我已绑定」时用）。
func (c *Client) RefreshActivation() ActivationInfo {
	if c.act == nil {
		return ActivationInfo{URL: ActivationSite}
	}
	return c.act.Refresh()
}

// watchActivation 固定 90 秒重问一次 OTA：官方 WS 未必每分钟都断线，
// 不能把「是否感知到绑定」全押在重连上。只读状态，不动现有连接。
func (c *Client) watchActivation(ctx context.Context) {
	t := time.NewTicker(90 * time.Second)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			if c.act != nil {
				c.act.Refresh()
			}
		}
	}
}
