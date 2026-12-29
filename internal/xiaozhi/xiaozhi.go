// Package xiaozhi 把「小智」接进 akucenter 的页面轮转。
//
// 小智不是 akucenter 画的页面：它是 aku-web(:80) 用 exec.Command 直接 fork
// 的 XIAOZHI_AI_GUI / _MAIN / _SOUND 三个进程，自己往 /dev/fb0 写 LVGL 界面，
// 不走 systemd（所以 systemctl is-active xiaozhi 会误报）。M3 的资源仲裁器
// 会在探测到它之后暂停 akucenter 刷屏，把屏幕整个让出去。
//
// 这里只做三件事：问状态、启停、以及把「时钟 → 机器人 → 小智 → 时钟」
// 串成电源键单击的轮转。屏幕归属仍由 arbiter 决定，本包不画任何东西。
package xiaozhi

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"strings"
	"sync"
	"time"
)

// DefaultAddr 是老控制台 aku-web 的地址。M2 起 akucenter 同时监听 :8080
// 兼容老 API，但小智的启停只在 :80 上，不能写错端口。
const DefaultAddr = "http://127.0.0.1:80"

type Status struct {
	Running bool   `json:"Running"`
	Name    string `json:"Name"`
	Error   string `json:"Error"`
}

// Client 是 aku-web 小智服务的薄封装。aku-web 挂掉时 Query 会失败，
// 这时退回读 /proc/*/comm —— 老控制台不在了，但小智进程可能还活着，
// 状态不能显示成「没运行」，否则电源键会再启动一份。
type Client struct {
	Addr string
	http *http.Client

	// /proc 全表扫描在单核 A13 上要 40~50ms（M3 测过），/api/state 每次轮询
	// 都扫一遍太贵；缓存 1.5s，启停后主动失效。
	mu        sync.Mutex
	procCache bool
	procAt    time.Time
}

func New(addr string) *Client {
	if addr == "" {
		addr = DefaultAddr
	}
	return &Client{Addr: strings.TrimRight(addr, "/"), http: &http.Client{Timeout: 1200 * time.Millisecond}}
}

func (c *Client) url(path string) string { return c.Addr + path }

// Query 读 aku-web 的服务状态（注意返回字段首字母大写）。
func (c *Client) Query() (Status, error) {
	resp, err := c.http.Get(c.url("/api/service/status?service=xiaozhi"))
	if err != nil {
		return Status{}, err
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 1024))
	if resp.StatusCode >= 400 {
		return Status{}, fmt.Errorf("GET status → HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(b)))
	}
	var s Status
	if err := json.Unmarshal(b, &s); err != nil {
		return Status{}, fmt.Errorf("解析 %q: %w", strings.TrimSpace(string(b)), err)
	}
	if s.Error != "" {
		return s, errors.New(s.Error)
	}
	return s, nil
}

// IsRunning 先问老控制台；它说没跑（或干脆不在）时还得看进程表 ——
// 小智可能是由 akucenter 走 xiaozhi.sh 直接拉起的，aku-web 并不知道。
func (c *Client) IsRunning() bool {
	if s, err := c.Query(); err == nil && s.Running {
		return true
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.procAt.IsZero() || time.Since(c.procAt) > 1500*time.Millisecond {
		c.procCache, c.procAt = procRunning(), time.Now()
	}
	return c.procCache
}

func (c *Client) invalidate() {
	c.mu.Lock()
	c.procAt = time.Time{}
	c.mu.Unlock()
}

// Start 先走老控制台的 :80 接口；老控制台没开（设备上 akuweb 会被外部停掉，
// 并不保证常驻）就退回执行原厂 xiaozhi.sh。两条路拉起的是同一组进程，
// arbiter 的 /proc 探测都能认出来。
func (c *Client) Start() error {
	var err error
	if err = c.call("start"); err != nil {
		log.Printf("小智: 老控制台启动不可用(%v)，改用 xiaozhi.sh 直接拉起", err)
		err = startDirect()
	}
	c.invalidate()
	return err
}

// Stop 先让老控制台自己收，等它的三个子进程退干净；收不掉（或 :80 不通）
// 就直接按 comm 找进程发信号，保证不会留一份小智在后台占着屏幕和喇叭。
func (c *Client) Stop() error {
	if c.call("stop") == nil {
		for i := 0; i < 8; i++ {
			if !procRunning() {
				c.invalidate()
				return nil
			}
			time.Sleep(150 * time.Millisecond)
		}
	}
	err := killDirect()
	c.invalidate()
	return err
}

func (c *Client) call(action string) error {
	url := c.url("/api/service/" + action)
	body := `{"service":"xiaozhi"}`
	resp, err := c.http.Post(url, "application/json", strings.NewReader(body))
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
	if resp.StatusCode >= 400 {
		return fmt.Errorf("POST %s → HTTP %d: %s", url, resp.StatusCode, strings.TrimSpace(string(b)))
	}
	// aku-web 成功时返回空 body；只要不是 4xx/5xx 就算成功。
	return nil
}

// Display 是轮转控制器唯一依赖的渲染层接口，避免 xiaozhi 包反向依赖 render。
type Display interface {
	Page() string
	SetPage(string)
	Suspended() bool
	SetSuspended(bool)
}

// Cycle 把电源键单击从「时钟 ↔ 机器人」两态扩成三态。
// AutoArbiter=true 时让屏/恢复全交给 arbiter（M3 的默认行为）；
// 关掉仲裁器（-no-arbiter）时自己调 SetSuspended，不然两边会交替刷 fb0 花屏。
type Cycle struct {
	mu          sync.Mutex
	XZ          *Client
	D           Display
	AutoArbiter bool
	Kick        func() // 让 arbiter 立刻重新探测，不必等下一个 tick
	// ExternalActive 接 M3 仲裁器的被动探测（读 /proc/*/comm）。
	// 小智既可能由老控制台启动，也可能由 akucenter 直接跑 xiaozhi.sh 拉起，
	// 光问 aku-web 的 status 会漏掉后者；仲裁器两条路都认得。
	ExternalActive func() bool
	LastErr        string
	LastAt         time.Time

	// Voice 非空时，「小智」这一站换成本机语音助手（akuzhi）：
	// 不再拉起 /opt/aku/xiaozhi 的三个闭源进程，也不让出屏幕。
	// 屏幕仍归 akucenter，这一站画的是聊天页（进入时已由 main 切好页）。
	Voice func() error
	// VoiceExit 在离开聊天站时调用（结束 akuzhi 的连续对话会话）。
	VoiceExit func() error
	// r65：复读鸭接在「小智」后面（时钟 → 机器人 → 小智 → 复读鸭 → 时钟）。
	// 为 nil 时轮转保持原来的三态。
	DuckEnter func() error
	DuckExit  func() error
}

// running 先信仲裁器（查内存 map，零开销），关掉仲裁器时才退回 HTTP + /proc。
func (cy *Cycle) running() bool {
	if cy.ExternalActive != nil && cy.ExternalActive() {
		return true
	}
	return cy.XZ.IsRunning()
}

func (cy *Cycle) note(err error) {
	if err == nil {
		cy.LastErr = ""
	} else {
		cy.LastErr = err.Error()
		log.Printf("小智轮转: %v", err)
	}
	cy.LastAt = time.Now()
}

// Station 返回当前站点：xiaozhi / pet / clock。
func (cy *Cycle) Station() string {
	if cy.running() {
		return "xiaozhi"
	}
	switch cy.D.Page() {
	case "pet":
		return "pet"
	case "chat":
		return "chat" // r37：小智这一站现在是「聊天页」
	case "duck":
		return "duck" // r65：复读鸭站
	}
	return "clock"
}

func (cy *Cycle) State() map[string]any {
	cy.mu.Lock()
	defer cy.mu.Unlock()
	cycle := []string{"clock", "pet", "chat"}
	if cy.DuckEnter != nil {
		cycle = append(cycle, "duck")
	}
	return map[string]any{
		"running":           cy.running(),
		"station":           cy.Station(),
		"page":              cy.D.Page(),
		"display_suspended": cy.D.Suspended(),
		"auto_arbiter":      cy.AutoArbiter,
		"legacy_addr":       cy.XZ.Addr,
		"last_error":        cy.LastErr,
		"last_at":           cy.LastAt.Format("15:04:05"),
		"power_click_cycle": cycle,
	}
}

// Enter 直接进小智（Web 按钮用）。已运行就幂等返回。
func (cy *Cycle) Enter() (string, error) {
	cy.mu.Lock()
	defer cy.mu.Unlock()
	if cy.Voice != nil {
		// r37：这一站是「聊天页」——进页面就开始连续对话，静默自动退出。
		// r39：先起会话、成功了才切页。反过来会出现「屏幕已经在聊天页、
		// 会话还没起来」的空窗（akuzhi 挂了更是干等 3 秒才回时钟）。
		if err := cy.Voice(); err != nil {
			cy.note(err)
			return "", err
		}
		cy.note(nil)
		log.Printf("小智轮转: 进入聊天页")
		return "chat", nil
	}
	if cy.running() {
		return "xiaozhi", nil
	}
	if cy.D.Suspended() {
		return "", errors.New("屏幕被更高优先级功能占用，暂不启动小智")
	}
	if err := cy.XZ.Start(); err != nil {
		cy.note(err)
		return "", err
	}
	// 离开机器人页很重要：M5 只在 pet 页用 EVIOCGRAB 独占音量键，
	// 小智占屏时若 page 还停在 pet，用户按音量 +/- 会变成「摸头 / 喂食」
	// 而不是调音量（而且喇叭被小智占着，一点反馈都没有）。
	cy.D.SetPage("clock")
	if !cy.AutoArbiter {
		cy.D.SetSuspended(true)
	}
	cy.note(nil)
	log.Printf("小智轮转: 启动小智，akucenter 让出屏幕")
	if cy.Kick != nil {
		cy.Kick()
	}
	return "xiaozhi", nil
}

// Leave 停小智并回到时钟页（三态轮转的下一站）。
func (cy *Cycle) Leave() (string, error) {
	cy.mu.Lock()
	defer cy.mu.Unlock()
	if cy.Voice != nil {
		// r39：先收会话（小智立刻闭嘴、喇叭丢队列），再把屏幕切走。
		// 原来是先切页后收尾 —— 那几十毫秒里屏幕和声音各说各的。
		var err error
		if cy.VoiceExit != nil {
			err = cy.VoiceExit()
		}
		cy.D.SetPage("clock")
		if err != nil {
			cy.note(err)
			return "clock", err
		}
		cy.note(nil)
		log.Printf("小智轮转: 离开聊天页，回到时钟")
		return "clock", nil
	}
	if cy.running() {
		if err := cy.XZ.Stop(); err != nil {
			cy.note(err)
			return "", err
		}
	}
	if !cy.AutoArbiter {
		cy.D.SetSuspended(false)
	}
	cy.D.SetPage("clock")
	cy.note(nil)
	log.Printf("小智轮转: 停止小智，回到时钟页")
	if cy.Kick != nil {
		cy.Kick()
	}
	return "clock", nil
}

// Toggle 给 Web 的「小智」按钮：没开就开，开着就停。
func (cy *Cycle) Toggle() (string, error) {
	cy.mu.Lock()
	running := cy.running()
	cy.mu.Unlock()
	if running {
		return cy.Leave()
	}
	return cy.Enter()
}

// Next 给电源键单击：时钟 → 机器人 → 小智 → 时钟。
// 判断依据用「小智是否真在跑」而不是上一次点了什么，这样从 Web 手动切页、
// 或者小智被老控制台 / APP 启动，轮转也不会走错。
func (cy *Cycle) Next() (string, error) {
	cy.mu.Lock()
	running := cy.running()
	suspended := cy.D.Suspended()
	page := cy.D.Page()
	cy.mu.Unlock()

	if cy.Voice != nil {
		// 时钟 → 机器人 → 小智(聊天页) → 复读鸭 → 时钟（r65；未接复读鸭时三态）
		switch page {
		case "pet":
			return cy.Enter()
		case "chat":
			if cy.DuckEnter == nil {
				// 聊页再按一次就是退出，顺带结束会话（Leave 里统一收尾）
				return cy.Leave()
			}
			// r65：先收尾聊天会话（喇叭与麦克风都要让出来），再进复读鸭站
			if _, err := cy.Leave(); err != nil {
				return "clock", err
			}
			if err := cy.DuckEnter(); err != nil {
				cy.note(err)
				return "clock", err
			}
			cy.note(nil)
			log.Printf("小智轮转: 进入复读鸭页")
			return "duck", nil
		case "duck":
			if cy.DuckExit != nil {
				if err := cy.DuckExit(); err != nil {
					cy.note(err)
					return "clock", err
				}
			} else {
				cy.D.SetPage("clock")
			}
			cy.note(nil)
			log.Printf("小智轮转: 离开复读鸭页，回到时钟")
			return "clock", nil
		}
		cy.D.SetPage("pet")
		return "pet", nil
	}
	if running {
		return cy.Leave()
	}
	if suspended {
		return "", errors.New("屏幕被更高优先级功能占用，忽略切页")
	}
	if page == "pet" {
		return cy.Enter()
	}
	cy.D.SetPage("pet")
	return "pet", nil
}

func (cy *Cycle) Register(m *http.ServeMux) {
	m.HandleFunc("GET /api/xiaozhi/state", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, cy.State())
	})
	// toggle 给 Web 按钮，next 给需要模拟电源键单击的脚本 / 自动化。
	for _, path := range []string{
		"/api/xiaozhi/toggle", "/api/xiaozhi/next",
		"/api/xiaozhi/start", "/api/xiaozhi/stop",
	} {
		p := path
		m.HandleFunc("POST "+p, func(w http.ResponseWriter, r *http.Request) {
			var station string
			var err error
			switch p {
			case "/api/xiaozhi/start":
				station, err = cy.Enter()
			case "/api/xiaozhi/stop":
				station, err = cy.Leave()
			case "/api/xiaozhi/next":
				station, err = cy.Next()
			default:
				station, err = cy.Toggle()
			}
			if err != nil {
				writeJSON(w, map[string]any{"ok": false, "error": err.Error(), "state": cy.State()})
				return
			}
			writeJSON(w, map[string]any{"ok": true, "station": station, "state": cy.State()})
		})
	}
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	_ = json.NewEncoder(w).Encode(v)
}
