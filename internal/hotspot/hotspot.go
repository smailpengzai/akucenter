// Package hotspot 在设备连不上任何已知 WiFi 时自建一个开放热点 aku-XXXX，
// 让用户用手机连上来配网（配合 captive portal 自动弹窗）。
//
// 为什么不用 NetworkManager 的 hotspot 模式：NM 的 ipv4.method shared 依赖
// dnsmasq 做 DHCP + DNS，而这台机器的 NM 没装 dnsmasq 后端；同时它的 AP
// 生命周期和 nmcli 的 profile 绑定，配网成功后很难干净地退回 STA。这里直接
// 管 hostapd + dnsmasq 两个进程，起停都可控，也不碰 NM 已有的 profile。
//
// 硬件约束（iw list）：#{ managed } <= 1, #{ AP } <= 1, #channels <= 1。
// 也就是 AP 和 STA 必须同信道。离线时没有 STA，AP 固定 6；若在线时手动开
// 热点，则跟随 STA 的信道。
package hotspot

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"akucenter/internal/netcfg"
)

const (
	// Iface 是 AP 用的虚拟接口，不覆盖 wlan0，STA 照常工作。
	Iface = "akuap0"
	// Gateway 同时是 AP 的地址、DHCP 网关与 DNS。手机连上后访问 10.42.0.1
	// 就是这台设备（portal 在 80）。
	Gateway = "10.42.0.1"
	// Prefix 是 SSID 前缀，用户一眼能认出这是设备开的热点。
	Prefix = "aku-"
	// 离线判定：连续这么久没有默认路由才开热点，避免 DHCP 过程中误判。
	offlineDelay = 15 * time.Second
	// 联网后延迟这么久再拆热点，给用户留一眼「已连接」的时间。
	onlineGrace = 20 * time.Second
	// 巡检周期。
	tick = 8 * time.Second
	// SSID 随机串长度。
	ssidLen = 4
)

// 去掉 I / O / 0 / 1：手机上抄 SSID 时最容易看错这四个。
const ssidAlphabet = "ABCDEFGHJKLMNPQRSTUVWXYZ23456789"

// Result 是上一次配网的结果。设备离线起热点、用户连错密码后热点会重建，
// 手机重连上来时 portal 靠它告诉用户「上次为什么没连上」。
type Result struct {
	SSID string    `json:"ssid"`
	OK   bool      `json:"ok"`
	Msg  string    `json:"msg"`
	At   time.Time `json:"at"`
}

// STAInfo 是 wlan0（真正连路由器的那条）的轻量状态。
type STAInfo struct {
	Connected bool   `json:"connected"`
	SSID      string `json:"ssid"`
	IP        string `json:"ip"`
}

// State 是给 portal 页与 /api/hotspot/state 的快照。
type State struct {
	Active  bool    `json:"active"`
	SSID    string  `json:"ssid"`
	IP      string  `json:"ip"`
	Clients int     `json:"clients"`
	Since   string  `json:"since,omitempty"`
	Error   string  `json:"error,omitempty"`
	Busy    bool    `json:"busy"`
	STA     STAInfo `json:"sta"`
	Last    *Result `json:"last,omitempty"`
}

// Config 把依赖外部能力（nmcli 封装、日志目录）注入进来，方便测试。
type Config struct {
	// Prefix 是持久化目录（/opt/aku/akucenter）。SSID 与上次结果存这里，
	// 重启后 SSID 不变 —— 否则用户刚记住的名字就找不到了。
	Prefix string
	// Connect 连接一个 WiFi（内部通常就是 netcfg.Connect）。
	Connect func(ssid, psk string, hidden bool) error
	// Scan 扫描周边 WiFi。
	Scan func() ([]netcfg.AP, error)
	// Saved 已保存的网络。
	Saved func() ([]netcfg.SavedNet, error)
	// Forget 删掉一条已保存的网络（密码错、「忘记」用）。
	Forget func(uuid string) error
	// Logf 可选：进程日志。
	Logf func(format string, a ...any)
}

// Manager 管一个 AP 的完整生命周期。方法都可并发调用。
type Manager struct {
	cfg  Config
	ssid string

	mu      sync.Mutex
	active  bool
	busy    bool
	since   time.Time
	lastErr string
	hp      *proc
	dm      *proc

	offlineAt time.Time
	last      *Result
	// disabled 非空表示本机缺依赖，Run 直接退出，别每 8 秒刷一次失败日志。
	disabled string

	// 日志单独用一把锁：Start/Stop 持着 m.mu 的时候也会打日志，
	// 共用的锁会直接死锁。
	logMu   sync.Mutex
	logFile *os.File
}

// New 读取（或首次生成）SSID 并返回管理器。不启动任何东西。
func New(cfg Config) *Manager {
	if cfg.Logf == nil {
		cfg.Logf = func(string, ...any) {}
	}
	m := &Manager{cfg: cfg, ssid: ensureSSID(cfg.Prefix)}
	m.last = loadResult(cfg.Prefix)
	// 没装 hostapd/dnsmasq 时热点永远起不来，提前判掉比循环里反复失败干净。
	if _, err := exec.LookPath("hostapd"); err != nil {
		m.disabled = "本机缺少 hostapd，配网热点不可用（重跑 install.sh 可补齐）"
	} else if _, err := exec.LookPath("dnsmasq"); err != nil {
		m.disabled = "本机缺少 dnsmasq，配网热点不可用（重跑 install.sh 可补齐）"
	}
	return m
}

// SSID 返回当前热点名（aku-XXXX）。即使还没开热点也有值。
func (m *Manager) SSID() string { return m.ssid }

// ensureSSID 优先复用上次生成的，保证重启前后名字一致。
func ensureSSID(dir string) string {
	path := filepath.Join(dir, "hotspot.conf")
	if b, err := os.ReadFile(path); err == nil {
		for _, line := range strings.Split(string(b), "\n") {
			if v, ok := strings.CutPrefix(strings.TrimSpace(line), "ssid="); ok {
				if isValidSSID(v) {
					return v
				}
			}
		}
	}
	ssid := Prefix + randSuffix(ssidLen)
	if dir != "" {
		_ = os.MkdirAll(dir, 0o755)
		_ = os.WriteFile(path, []byte("ssid="+ssid+"\n"), 0o644)
	}
	return ssid
}

func isValidSSID(s string) bool {
	if !strings.HasPrefix(s, Prefix) || len(s) != len(Prefix)+ssidLen {
		return false
	}
	for _, c := range s[len(Prefix):] {
		if !strings.ContainsRune(ssidAlphabet, c) {
			return false
		}
	}
	return true
}

// randSuffix 用 crypto/rand，避免每次开机拿到同一个名字。
func randSuffix(n int) string {
	buf := make([]byte, n)
	if _, err := rand.Read(buf); err != nil {
		// 极端情况下退化成时间戳，也要保证长度对
		ts := strconv.FormatInt(time.Now().UnixNano(), 10)
		out := make([]byte, n)
		for i := range out {
			out[i] = ssidAlphabet[int(ts[len(ts)-1-i])%len(ssidAlphabet)]
		}
		return string(out)
	}
	out := make([]byte, n)
	for i, b := range buf {
		out[i] = ssidAlphabet[int(b)%len(ssidAlphabet)]
	}
	return string(out)
}

func lastPath(dir string) string { return filepath.Join(dir, "hotspot-last.json") }

func loadResult(dir string) *Result {
	if dir == "" {
		return nil
	}
	b, err := os.ReadFile(lastPath(dir))
	if err != nil {
		return nil
	}
	var r Result
	if json.Unmarshal(b, &r) != nil || r.SSID == "" {
		return nil
	}
	return &r
}

func (m *Manager) setLast(r Result) {
	m.mu.Lock()
	m.last = &r
	dir := m.cfg.Prefix
	m.mu.Unlock()
	if dir == "" {
		return
	}
	if b, err := json.MarshalIndent(r, "", "  "); err == nil {
		_ = os.WriteFile(lastPath(dir), b, 0o644)
	}
}

// Run 是巡检主循环：离线够久就开热点，联网了就拆。
func (m *Manager) Run(ctx context.Context) {
	if m.disabled != "" {
		m.logf("%s", m.disabled)
		return
	}
	// 开机给 NM 一点时间自己连上，别一上来就抢着开热点。
	time.Sleep(10 * time.Second)
	t := time.NewTicker(tick)
	defer t.Stop()
	m.evaluate()
	for {
		select {
		case <-ctx.Done():
			m.Stop()
			return
		case <-t.C:
			m.evaluate()
		}
	}
}

func (m *Manager) evaluate() {
	online := STAOnline()

	m.mu.Lock()
	active, busy := m.active, m.busy
	since := m.since
	m.mu.Unlock()

	if busy {
		return // 正在连网，别插手
	}
	if online {
		m.mu.Lock()
		m.offlineAt = time.Time{}
		m.mu.Unlock()
		if active && time.Since(since) > onlineGrace {
			m.logf("已联网，拆除热点 %s", m.ssid)
			if err := m.Stop(); err != nil {
				m.logf("拆除热点失败: %v", err)
			}
		}
		return
	}
	m.mu.Lock()
	if m.offlineAt.IsZero() {
		m.offlineAt = time.Now()
		m.mu.Unlock()
		return
	}
	offline := time.Since(m.offlineAt)
	m.mu.Unlock()
	if active || offline < offlineDelay {
		return
	}
	m.logf("离线 %s，启动热点 %s", offline.Round(time.Second), m.ssid)
	if err := m.Start(); err != nil {
		m.logf("启动热点失败: %v", err)
		m.mu.Lock()
		m.lastErr = err.Error()
		m.mu.Unlock()
	}
}

// STAOnline 用默认路由判断「真的通了」—— 有 IP 但没网关（比如 DHCP 半途）
// 不算联网，否则会一直不开热点、用户也没法配网。
func STAOnline() bool {
	out, err := exec.Command("ip", "-4", "route", "show", "default", "dev", netcfg.Iface).Output()
	return err == nil && strings.TrimSpace(string(out)) != ""
}

func (m *Manager) isActive() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.active
}

// Active 给 HTTP 中间件用：AP 开着才劫持请求。
func (m *Manager) Active() bool { return m.isActive() }

// Snapshot 返回当前状态。轻量：只跑 iw / ip，不跑 nmcli。
func (m *Manager) Snapshot() State {
	m.mu.Lock()
	st := State{
		Active: m.active,
		SSID:   m.ssid,
		IP:     Gateway,
		Busy:   m.busy,
		Error:  m.lastErr,
		Last:   m.last,
	}
	if m.disabled != "" {
		st.Error = m.disabled
	}
	if m.active && !m.since.IsZero() {
		st.Since = m.since.Format("2006-01-02 15:04:05")
	}
	m.mu.Unlock()

	st.STA = staInfo()
	if st.Active {
		st.Clients = countClients()
	}
	return st
}

func staInfo() STAInfo {
	var s STAInfo
	out, err := exec.Command("iw", "dev", netcfg.Iface, "link").Output()
	if err != nil {
		return s
	}
	for _, line := range strings.Split(string(out), "\n") {
		line = strings.TrimSpace(line)
		if v, ok := strings.CutPrefix(line, "SSID: "); ok {
			s.SSID, s.Connected = v, true
		}
	}
	if s.Connected {
		if o, err := exec.Command("ip", "-4", "-o", "addr", "show", "dev", netcfg.Iface).Output(); err == nil {
			// 形如 "2: wlan0    inet 192.168.0.108/24 brd ..."
			for _, f := range strings.Fields(string(o)) {
				if strings.Contains(f, "/") && strings.Count(f, ".") == 3 &&
					!strings.HasPrefix(f, "inet") {
					s.IP = strings.SplitN(f, "/", 2)[0]
					break
				}
			}
		}
	}
	return s
}

func countClients() int {
	out, err := exec.Command("iw", "dev", Iface, "station", "dump").Output()
	if err != nil {
		return 0
	}
	n := 0
	for _, line := range strings.Split(string(out), "\n") {
		if strings.HasPrefix(strings.TrimSpace(line), "Station ") {
			n++
		}
	}
	return n
}

// Start 建接口 -> 起 hostapd -> 起 dnsmasq。重复调用是安全的。
func (m *Manager) Start() error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.active {
		return nil
	}
	m.busy = true
	defer func() { m.busy = false }()

	// 上一次可能留下半死的接口/进程
	m.stopLocked()
	m.lastErr = ""

	if err := exec.Command("iw", "dev", netcfg.Iface, "interface", "add", Iface, "type", "__ap").Run(); err != nil {
		// 已存在（EEXIST）不算错，后面 set type 兜底
		_ = exec.Command("iw", "dev", Iface, "set", "type", "__ap").Run()
	}

	ch := pickChannel()
	_ = os.MkdirAll("/var/run/hostapd", 0o755)
	hpConf := fmt.Sprintf(hostapdConf, Iface, m.ssid, ch)
	hpPath := "/run/aku-hostapd.conf"
	dmPath := "/run/aku-dnsmasq.conf"
	if err := os.WriteFile(hpPath, []byte(hpConf), 0o644); err != nil {
		m.cleanupIface()
		return fmt.Errorf("写 hostapd 配置失败：%w", err)
	}
	if err := os.WriteFile(dmPath, []byte(dnsmasqConf), 0o644); err != nil {
		m.cleanupIface()
		return fmt.Errorf("写 dnsmasq 配置失败：%w", err)
	}

	// 先配地址再起 hostapd：hostapd 会把接口 up 起来，地址必须提前挂上，
	// 否则 dnsmasq 起来时找不到 10.42.0.1 会直接退出。
	_ = exec.Command("ip", "addr", "add", Gateway+"/24", "dev", Iface).Run()

	hp, err := m.spawn("hostapd", "-P", "/run/aku-hostapd.pid", hpPath)
	if err != nil {
		m.cleanupIface()
		return fmt.Errorf("hostapd 启动失败：%w", err)
	}
	// 等 beacon 起来（ssid 出现在 iw info 里）
	ready := false
	for i := 0; i < 25; i++ {
		time.Sleep(200 * time.Millisecond)
		if apReady() {
			ready = true
			break
		}
	}
	if !ready {
		m.killProc(hp)
		m.cleanupIface()
		return errors.New("hostapd 没能进入 AP 状态（驱动拒绝？）")
	}
	// hostapd 可能把接口 down 过，地址再确认一次
	_ = exec.Command("ip", "addr", "add", Gateway+"/24", "dev", Iface).Run()
	_ = exec.Command("ip", "link", "set", Iface, "up").Run()

	// --keep-in-foreground 是关键：dnsmasq 默认 daemonize，父进程 fork 完
	// 立刻退出。那样我们拿到的 pid 是个僵尸，Stop 时杀不到真正的服务进程，
	// 残留实例会一直占着 10.42.0.1:53，下次启动直接失败。
	dm, err := m.spawn("dnsmasq", "--keep-in-foreground",
		"--log-facility=-", "--conf-file="+dmPath, "--pid-file=/run/aku-dnsmasq.pid")
	if err != nil {
		m.killProc(hp)
		m.cleanupIface()
		return fmt.Errorf("dnsmasq 启动失败：%w", err)
	}
	// 端口被占 / 地址没配上时 dnsmasq 会立刻退出，别把它当成功。
	time.Sleep(400 * time.Millisecond)
	if !dm.alive() {
		err := dm.err
		m.killProc(hp)
		m.cleanupIface()
		return fmt.Errorf("dnsmasq 启动后立即退出（%v），手机将拿不到地址", err)
	}

	m.hp, m.dm = hp, dm
	m.active = true
	m.since = time.Now()
	m.logf("热点已启动：%s（信道 %d，网关 %s）", m.ssid, ch, Gateway)
	return nil
}

// Stop 拆热点。重复调用安全。
func (m *Manager) Stop() error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if !m.active && m.hp == nil && m.dm == nil {
		return nil
	}
	m.stopLocked()
	m.logf("热点已停止")
	return nil
}

func (m *Manager) stopLocked() {
	if m.hp != nil {
		m.killProc(m.hp)
		m.hp = nil
	}
	if m.dm != nil {
		m.killProc(m.dm)
		m.dm = nil
	}
	m.cleanupIface()
	m.active = false
	m.since = time.Time{}
}

// killProc 先 SIGINT，1.5 秒不退再 KILL。hostapd 收到信号会发 deauth，
// 客户端能立刻感知到 AP 消失，比硬杀体验好。
func (m *Manager) killProc(p *proc) {
	if p == nil || p.cmd == nil || p.cmd.Process == nil {
		return
	}
	if !p.alive() {
		return
	}
	_ = p.cmd.Process.Signal(os.Interrupt)
	select {
	case <-p.done:
	case <-time.After(1500 * time.Millisecond):
		_ = p.cmd.Process.Kill()
		<-p.done
	}
}

func (m *Manager) cleanupIface() {
	_ = exec.Command("iw", "dev", Iface, "del").Run()
	_ = os.Remove("/run/aku-hostapd.conf")
	_ = os.Remove("/run/aku-dnsmasq.conf")
	_ = os.Remove("/run/aku-hostapd.pid")
	_ = os.Remove("/run/aku-dnsmasq.pid")
}

// proc 包装一个子进程。Wait 只能调一次，统一在这个结构里做完：
// 之前 dnsmasq 会被当成「已退出」的僵尸，就是因为它的父进程 fork 完
// 立刻退出（dnsmasq 默认 daemonize），真正干活的子进程没人回收。
type proc struct {
	cmd  *exec.Cmd
	done chan struct{}
	err  error
}

func (p *proc) alive() bool {
	select {
	case <-p.done:
		return false
	default:
		return true
	}
}

// spawn 起子进程并把输出接到日志文件。日志不接 os.Stdout：systemd 的
// journal 在这台机器上会吃掉不少内存，热点日志又特别吵（每台手机 DHCP 都打）。
func (m *Manager) spawn(name string, args ...string) (*proc, error) {
	c := exec.Command(name, args...)
	if w := m.logWriter(); w != nil {
		c.Stdout, c.Stderr = w, w
	}
	if err := c.Start(); err != nil {
		return nil, err
	}
	p := &proc{cmd: c, done: make(chan struct{})}
	go func() {
		p.err = c.Wait()
		close(p.done)
	}()
	return p, nil
}

func (m *Manager) logWriter() *os.File {
	m.logMu.Lock()
	defer m.logMu.Unlock()
	if m.logFile != nil {
		return m.logFile
	}
	dir := m.cfg.Prefix
	if dir == "" {
		return nil
	}
	path := filepath.Join(dir, "hotspot.log")
	// 超过 256 KB 就滚一次，只留一份旧的：长期运行也不至于吃满存储
	if fi, err := os.Stat(path); err == nil && fi.Size() > 256<<10 {
		_ = os.Rename(path, path+".1")
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return nil
	}
	m.logFile = f
	return f
}

func (m *Manager) logf(format string, a ...any) {
	line := fmt.Sprintf("[hotspot] "+format+"\n", a...)
	if w := m.logWriter(); w != nil {
		m.logMu.Lock()
		_, _ = w.WriteString(time.Now().Format("2006-01-02 15:04:05 ") + line)
		m.logMu.Unlock()
	}
	m.cfg.Logf("%s", strings.TrimRight(line, "\n"))
}

func apReady() bool {
	out, err := exec.Command("iw", "dev", Iface, "info").Output()
	if err != nil {
		return false
	}
	s := string(out)
	return strings.Contains(s, "type AP") && strings.Contains(s, "ssid "+Prefix)
}

// pickChannel 跟随 STA 的信道 —— 硬件约束要求 managed 与 AP 同信道。
// 离线时没有 STA，固定 6（2.4G 中间，兼容性最好）。
func pickChannel() int {
	out, err := exec.Command("iw", "dev", netcfg.Iface, "info").Output()
	if err != nil {
		return 6
	}
	// 形如 "channel 11 (2462 MHz), width: 20 MHz"。
	// 不能直接找 1~14 的整数：同一行还有 ifindex 2 之类，会误判成信道 2。
	f := strings.Fields(string(out))
	for i := 0; i+1 < len(f); i++ {
		if f[i] != "channel" {
			continue
		}
		if n, err := strconv.Atoi(f[i+1]); err == nil && n >= 1 && n <= 14 {
			return n
		}
	}
	return 6
}

// ConnectPortal 是配网门户的专用连接流程：必须先拆热点再连，否则
// managed + AP 必须同信道，换到别的信道必然失败。
func (m *Manager) ConnectPortal(ssid, psk string, hidden bool) (Result, error) {
	ssid = strings.TrimSpace(ssid)
	if ssid == "" {
		return Result{}, errors.New("SSID 不能为空")
	}
	m.mu.Lock()
	if m.busy {
		m.mu.Unlock()
		return Result{}, errors.New("上一个配网请求还在进行")
	}
	m.busy = true
	wasActive := m.active
	m.mu.Unlock()

	res := Result{SSID: ssid, At: time.Now()}
	err := error(nil)

	// 先撤热点（手机此刻会掉线，这是预期行为）
	if wasActive {
		if e := m.Stop(); e != nil {
			m.logf("拆热点失败（继续连网）: %v", e)
		}
		time.Sleep(1200 * time.Millisecond) // 等 wlan0 从 AP 角色里退出来
	}

	if m.cfg.Connect == nil {
		err = errors.New("本机没有配网能力")
	} else {
		err = m.cfg.Connect(ssid, psk, hidden)
	}

	if err != nil {
		res.OK = false
		res.Msg = err.Error()
		m.logf("配网失败 %s: %v", ssid, err)
	} else {
		res.OK = true
		res.Msg = "已连接"
		m.logf("配网成功 %s", ssid)
	}
	m.setLast(res)

	m.mu.Lock()
	m.busy = false
	m.mu.Unlock()

	// 失败就把热点重新拉起来，让用户重连重试。
	// 但先等几秒看旧网络会不会自己回来：配的是「改密码」而密码打错时，
	// 设备会退回原来的网络继续在线，这时候再开热点，手机刚看到热点又没了，
	// 比不开更让人困惑。
	if err != nil && wasActive {
		m.mu.Lock()
		m.offlineAt = time.Time{}
		m.mu.Unlock()
		go func() {
			for i := 0; i < 8; i++ {
				time.Sleep(time.Second)
				if s := staInfo(); s.Connected {
					m.logf("配网失败，但设备已退回「%s」（%s），不再开热点", s.SSID, s.IP)
					return
				}
			}
			if e := m.Start(); e != nil {
				m.logf("重建热点失败: %v", e)
			}
		}()
	}
	return res, err
}

const hostapdConf = `interface=%s
driver=nl80211
ctrl_interface=/var/run/hostapd
ssid=%s
hw_mode=g
channel=%d
ieee80211n=1
ht_capab=[HT20]
wmm_enabled=1
auth_algs=1
wpa=0
beacon_int=100
dtim_period=2
`

// 全量 DNS 劫持：任何域名都指向网关，手机的连通性探测自然会打到 :80。
const dnsmasqConf = `interface=akuap0
bind-interfaces
except-interface=lo
dhcp-range=10.42.0.10,10.42.0.99,255.255.255.0,2h
dhcp-option=3,10.42.0.1
dhcp-option=6,10.42.0.1
# RFC 8910：直接把门户地址塞进 DHCP，Android 11+ / iOS 15+ 会立刻弹窗，
# 不用等它们自己探测失败。
dhcp-option=114,http://10.42.0.1/portal
dhcp-authoritative
address=/#/10.42.0.1
filter-AAAA
no-resolv
no-hosts
local-ttl=1
log-dhcp
`
