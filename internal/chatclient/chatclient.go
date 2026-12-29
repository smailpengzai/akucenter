// Package chatclient 是 akuzhi 会话接口的薄客户端（小屏聊天页用）。
//
// akuzhi 跑语音，akucenter 画屏，两者是独立进程，所以字幕只能靠轮询取。
// 800ms 一次、一次几百字节，对单核 A8 无感，而且比推送省一套长连接。
package chatclient

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"time"
)

// State 与 akuzhi 的 /session 字段一一对应。
type State struct {
	Active  bool   `json:"active"`
	Phase   string `json:"phase"`
	You     string `json:"you"`
	Bot     string `json:"bot"`
	Idle    int    `json:"idle_sec"`
	Rounds  int    `json:"rounds"`
	Reason  string `json:"reason"`
	Updated string `json:"updated"`
	// Seq 会话序号：屏幕拿它给 akuzhi 推来的「已结束」对号。
	Seq int `json:"seq"`
	// M23-r50：设备未绑定 xiaozhi.me 时的 6 位验证码，聊天页会显示。
	ActivationCode string `json:"activation_code"`
}

type Client struct {
	Base string
	hc   *http.Client
}

func New(base string) *Client {
	return &Client{
		Base: strings.TrimRight(base, "/"),
		hc:   &http.Client{Timeout: 2500 * time.Millisecond},
	}
}

func (c *Client) post(path string) (State, error) {
	var st State
	resp, err := c.hc.Post(c.Base+path, "application/json", nil)
	if err != nil {
		return st, err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		return st, errors.New("akuzhi 返回 " + resp.Status)
	}
	err = json.NewDecoder(resp.Body).Decode(&st)
	return st, err
}

func (c *Client) Start() (State, error) { return c.post("/session/start") }
func (c *Client) Stop() (State, error)  { return c.post("/session/stop") }

func (c *Client) Poll() (State, error) {
	var st State
	resp, err := c.hc.Get(c.Base + "/session")
	if err != nil {
		return st, err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		return st, errors.New("akuzhi 返回 " + resp.Status)
	}
	err = json.NewDecoder(resp.Body).Decode(&st)
	return st, err
}

// raw 把 akuzhi 的响应原样透传：控制台的激活卡片直接用 akuzhi 的字段，
// 这里不需要再定义一份结构，也不会因为字段增减而失配。
func (c *Client) raw(method, path string) ([]byte, error) {
	return c.do(method, path, nil)
}

// rawBody 带 JSON 请求体的透传（保存 MCP 接入点用）。
func (c *Client) rawBody(method, path string, body []byte) ([]byte, error) {
	return c.do(method, path, body)
}

func (c *Client) do(method, path string, body []byte) ([]byte, error) {
	var rd io.Reader
	if body != nil {
		rd = bytes.NewReader(body)
	}
	req, err := http.NewRequest(method, c.Base+path, rd)
	if err != nil {
		return nil, err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.hc.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		msg, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		if s := strings.TrimSpace(string(msg)); s != "" {
			return nil, errors.New(s)
		}
		return nil, errors.New("akuzhi 返回 " + resp.Status)
	}
	return io.ReadAll(resp.Body)
}

// Activation 读取设备绑定状态（GET /activation）。
func (c *Client) Activation() ([]byte, error) {
	return c.raw(http.MethodGet, "/activation")
}

// RefreshActivation 让 akuzhi 立刻重问一次官方 OTA（用户点「我已绑定」）。
func (c *Client) RefreshActivation() ([]byte, error) {
	return c.raw(http.MethodPost, "/activation/refresh")
}

// Status 读 akuzhi 的聚合状态：连接 / 会话 / 绑定 / MCP 一次拿全。
func (c *Client) Status() ([]byte, error) {
	return c.raw(http.MethodGet, "/status")
}

// MCP 读 MCP 接入点状态与当前地址。
func (c *Client) MCP() ([]byte, error) {
	return c.raw(http.MethodGet, "/mcp")
}

// SetMCP 保存新的 MCP 接入点（akuzhi 会断开旧连接、用新地址重连）。
func (c *Client) SetMCP(body []byte) ([]byte, error) {
	return c.rawBody(http.MethodPost, "/mcp", body)
}

// DuckState 与 akuzhi 的 /duck/status 字段一一对应（r65）。
type DuckState struct {
	Active  bool   `json:"active"`
	State   string `json:"state"` // listening / hearing / talking / offline
	Count   int    `json:"count"`
	Error   string `json:"error"`
	Updated string `json:"updated"`
}

// duck 通用收发：复读鸭接口失败（比如音频桥打不开）时 akuzhi 可能回非 2xx，
// 但 body 里仍带状态（active=false + error），所以先解析再判错误。
func (c *Client) duck(method, path string) (DuckState, error) {
	var st DuckState
	req, err := http.NewRequest(method, c.Base+path, nil)
	if err != nil {
		return st, err
	}
	resp, err := c.hc.Do(req)
	if err != nil {
		return st, err
	}
	defer resp.Body.Close()
	dec := json.NewDecoder(io.LimitReader(resp.Body, 4096))
	_ = dec.Decode(&st)
	if resp.StatusCode >= 300 {
		if st.Error != "" {
			return st, errors.New(st.Error)
		}
		return st, errors.New("akuzhi 返回 " + resp.Status)
	}
	return st, nil
}

// DuckStart 进入复读鸭模式（开始本地监听宝宝说话）。
func (c *Client) DuckStart() (DuckState, error) { return c.duck(http.MethodPost, "/duck/start") }

// DuckStop 退出复读鸭模式。
func (c *Client) DuckStop() (DuckState, error) { return c.duck(http.MethodPost, "/duck/stop") }

// DuckPoll 读当前复读鸭状态（屏幕轮询用）。
func (c *Client) DuckPoll() (DuckState, error) { return c.duck(http.MethodGet, "/duck/status") }
