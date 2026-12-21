// Package control 复刻 akumanager 的设备控制面：服务启停、音量、LED、
// 天气城市、磁盘占用。全部走 sysfs / systemctl / 文件，不依赖外部 C 库。
//
// 与 akumanager 原版的差异：
//   - 服务列表不含 sys_boot / showtime / fm（Go 已接管显示，老服务停用）；
//     列表可从 services.json 覆盖。
//   - 状态实时查询，不再用 60 秒缓存；is-active 退出码非 0 时保留
//     inactive / failed / not-found 原文，不再硬编码成 "stop"。
//   - 音量保持 amixer 原始口径 0~63（原版把下限 clamp 到 1，静音值 0 显示成 1）。
package control

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"gopkg.in/yaml.v3"
)

const (
	DefaultCityConf    = "/etc/akutq_city.conf"
	DefaultStationYAML = "/etc/tqstation1.yaml"
	LEDPath            = "/sys/class/leds/aku-logo/brightness"
)

// M22-r23：蓝牙整条链路已下架（音箱输出 / 固件加载 / 配对 agent 全停）。
// 原来这里有一张 bt-chain 虚拟服务表和按序启停的常量，现在只剩本机声卡，
// 服务列表里不再出现蓝牙那一行。

// Service 是服务管理列表的一项。Description 只用于 Web 展示。
type Service struct {
	Name        string `json:"name"`
	Description string `json:"description"`
}

// ServiceStatus 兼容 akumanager 的 /api/services 返回结构。
type ServiceStatus struct {
	Name        string `json:"name"`
	Status      string `json:"status"`
	Description string `json:"description"`
}

// City 兼容 akumanager 的 /api/cities 返回结构（注意原版字段名首字母大写）。
type City struct {
	City     string `json:"city"`
	Code     string `json:"code"`
	Province string `json:"province"`
	URL      string `json:"url"`
}

type DiskUsage struct {
	Total      string `json:"total"`
	Used       string `json:"used"`
	Percentage string `json:"percentage"`
}

// DefaultServices 去掉 sysboot / showtime / fm 三项，也不含 alist
// （用户明确不需要 Alist / HA）。可在 services.json 里自行增删。
var DefaultServices = []Service{
	{Name: "xiaozhi", Description: "小智语音服务"},
	{Name: "ttyd", Description: "网页终端服务"},
	{Name: "shairport-sync", Description: "AirPlay 服务"},
	{Name: "dlna", Description: "DLNA 服务"},
	{Name: "akuweb", Description: "网页控制台服务"},
	{Name: "akuapp", Description: "APP 后台服务"},
}

type Controller struct {
	Services        []Service
	CityConfPath    string
	StationYAMLPath string
	// OnCityChange 让天气客户端跟着切换站点码并立即刷新。
	OnCityChange func(code string)
	// M19：服务启停与资源仲裁联动，由 main 注入，control 不反向依赖 arbiter。
	// OnBeforeStart 在 systemctl start 之前做「同一资源只留一个服务」的互斥，
	// 返回被提前让出的功能标签；OnAfterStart 在启动成功后把不占屏的服务
	// 的画面留在时钟页。
	OnBeforeStart func(name string) ([]string, error)
	OnAfterStart  func(name string)
	// M20：Web 调完音量后立刻通知渲染层重读 amixer，屏幕不用等下一次轮询。
	OnVolumeChange func()
	// M21-r31：关机 / 重启前先让 main 停播放（释放 ALSA），
	// 否则关机时 akuplayer 占着声卡，systemd 要等到超时才强杀。
	OnPower func(action string) error

	cityMu    sync.Mutex
	cities    []City
	cityErr   error
	cityReady bool

	// M21-r23：服务状态改成「一进程多单元 + 3 秒缓存」。
	// 旧实现每项 fork 一次 systemctl，11 个单元要 0.87s；安装时 systemd
	// 正忙着停 4 个老服务 + 起 akucenter，这串调用能拖到 5s 以上，
	// 安装自检超时就误判「/api/services 无响应」并自动回滚。
	svcMu    sync.Mutex // 保护下面三个字段
	svcQuery sync.Mutex // 单飞：同一时刻只允许一个 goroutine 去问 systemd
	svcCache []ServiceStatus
	svcAt    time.Time
	svcBusy  bool

	// M23-r49：区分「用户主动静音」和厂商 aku_volum 的电源键误静音。
	// 只有经 /api/volume 把音量设成 0 才算主动静音；厂商直接写 amixer
	// 不经过这里，播放中的自愈就能把它顶回来，又不会顶回用户的静音。
	volMu     sync.Mutex
	userMuted bool
}

// UserMuted 报告当前 0 档是不是用户通过控制面主动设置的。
func (c *Controller) UserMuted() bool {
	c.volMu.Lock()
	defer c.volMu.Unlock()
	return c.userMuted
}

// ClearUserMute 在音量已被调到非 0 时清掉标记，免得厂商按键
// 「取消静音 → 又误静音」时被上一次的主动静音挡住自愈。
func (c *Controller) ClearUserMute() {
	c.volMu.Lock()
	c.userMuted = false
	c.volMu.Unlock()
}

func (c *Controller) setUserMuted(v bool) {
	c.volMu.Lock()
	c.userMuted = v
	c.volMu.Unlock()
}

func New() *Controller {
	return &Controller{
		Services:        append([]Service(nil), DefaultServices...),
		CityConfPath:    DefaultCityConf,
		StationYAMLPath: DefaultStationYAML,
	}
}

// LoadServices 从 JSON 覆盖默认列表；文件不存在或格式错误时沿用内置列表。
func (c *Controller) LoadServices(path string) error {
	if path == "" {
		return nil
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return nil // 没配置文件是正常情况
	}
	var list []Service
	if err := json.Unmarshal(b, &list); err != nil {
		return fmt.Errorf("services.json 解析失败: %w", err)
	}
	if len(list) == 0 {
		return nil
	}
	c.Services = list
	return nil
}

// ---------------- 服务 ----------------

func (c *Controller) allowed(name string) bool {
	for _, s := range c.Services {
		if s.Name == name {
			return true
		}
	}
	return false
}

const (
	// servicesCacheTTL 是服务状态的缓存时长。3 秒足够 Web 轮询看到启停结果，
	// 又让连续访问（安装自检 / 页面刷新）全部走内存。
	servicesCacheTTL = 3 * time.Second
	// systemctlTimeout 给单次 systemctl 兜个底：systemd 忙时 dbus 可能长时间
	// 不回包，这里宁可返回 unknown 也不让 HTTP handler 挂住。
	systemctlTimeout = 2500 * time.Millisecond
)

// ServicesStatus 返回服务状态。命中缓存立即返回；过期时先给旧值、后台刷新，
// 保证 /api/services 永远毫秒级响应，不会再把安装自检和 Web 轮询拖垮。
func (c *Controller) ServicesStatus() []ServiceStatus {
	c.svcMu.Lock()
	cache, at, busy := c.svcCache, c.svcAt, c.svcBusy
	c.svcMu.Unlock()

	if cache != nil {
		if time.Since(at) < servicesCacheTTL {
			return cache
		}
		if !busy {
			go c.refreshServices()
		}
		return cache
	}
	// 首次调用（刚启动）没有旧值，同步算一次；此时也只有两个 systemctl。
	return c.refreshServices()
}

// invalidateServices 让启停之后的下一次查询立刻重新采样。
func (c *Controller) invalidateServices() {
	c.svcMu.Lock()
	c.svcAt = time.Time{}
	c.svcMu.Unlock()
}

// refreshServices 真正去问 systemd。svcQuery 单飞，避免并发请求各起一批进程。
func (c *Controller) refreshServices() []ServiceStatus {
	c.svcQuery.Lock()
	defer c.svcQuery.Unlock()

	c.svcMu.Lock()
	// 排队期间别人已经刷过了就直接用。
	if c.svcCache != nil && time.Since(c.svcAt) < 500*time.Millisecond {
		out := c.svcCache
		c.svcMu.Unlock()
		return out
	}
	c.svcBusy = true
	c.svcMu.Unlock()

	out := c.queryServices()

	c.svcMu.Lock()
	c.svcCache, c.svcAt, c.svcBusy = out, time.Now(), false
	c.svcMu.Unlock()
	return out
}

// queryServices 用「一次 systemctl 带多个单元」取状态：11 个单元 77ms、
// 整体比逐个 fork（0.87s）快 5 倍以上。
func (c *Controller) queryServices() []ServiceStatus {
	names := make([]string, 0, len(c.Services))
	for _, s := range c.Services {
		names = append(names, s.Name)
	}

	active := systemctlStates("is-active", names)

	out := make([]ServiceStatus, 0, len(c.Services))
	for _, s := range c.Services {
		// is-active 退出码非 0 时 stdout 仍是 inactive/failed/unknown，
		// 不能因为 err != nil 就把文本丢掉（原版正是这样写出 "stop"）。
		st := active[s.Name]
		if st == "" {
			st = "unknown"
		}
		out = append(out, ServiceStatus{Name: s.Name, Status: st, Description: s.Description})
	}
	return out
}

// systemctlStates 一次进程查多个单元，按入参顺序返回 unit → 状态。
// systemctl 支持 `is-active u1 u2 ...`，逐行输出；有单元非 active 时退出码
// 非 0，但 stdout 依然是完整文本，所以只看输出不看 err。
func systemctlStates(verb string, units []string) map[string]string {
	out := make(map[string]string, len(units))
	if len(units) == 0 {
		return out
	}
	// -- 之后的参数才当单元名，避免以 - 开头的名字被当成选项。
	args := append([]string{verb, "--"}, units...)
	ctx, cancel := context.WithTimeout(context.Background(), systemctlTimeout)
	defer cancel()
	b, _ := exec.CommandContext(ctx, "systemctl", args...).Output()
	lines := strings.Split(strings.TrimRight(string(b), "\n"), "\n")
	for i, u := range units {
		if i >= len(lines) {
			break
		}
		out[u] = strings.TrimSpace(lines[i])
	}
	return out
}

func (c *Controller) startStop(name, action string) ([]string, error) {
	if !c.allowed(name) {
		return nil, fmt.Errorf("服务不在管理列表: %s", name)
	}
	var stopped []string
	if action == "start" && c.OnBeforeStart != nil {
		var err error
		stopped, err = c.OnBeforeStart(name)
		if err != nil {
			return nil, err // 资源被更高优先级服务占着时，拒绝启动而不是硬起一个冲突的服务
		}
	}
	out, err := exec.Command("systemctl", action, name).CombinedOutput()
	if err != nil {
		return nil, fmt.Errorf("%s %s 失败: %v %s", action, name, err, strings.TrimSpace(string(out)))
	}
	c.invalidateServices()
	if action == "start" && c.OnAfterStart != nil {
		c.OnAfterStart(name)
	}
	return stopped, nil
}

// ---------------- 音量（amixer 原始口径 0~63） ----------------

var monoRe = regexp.MustCompile(`Mono:\s*(\d+)`)

func GetVolume() (int, error) {
	out, err := exec.Command("amixer", "get", "Power Amplifier").Output()
	if err != nil {
		return 0, err
	}
	sc := bufio.NewScanner(strings.NewReader(string(out)))
	for sc.Scan() {
		if m := monoRe.FindStringSubmatch(sc.Text()); len(m) == 2 {
			n, _ := strconv.Atoi(m[1])
			return n, nil
		}
	}
	return 0, fmt.Errorf("amixer 输出里没有 Mono 行")
}

func SetVolume(v int) error {
	if v < 0 {
		v = 0
	}
	if v > 63 {
		v = 63
	}
	out, err := exec.Command("amixer", "set", "Power Amplifier", strconv.Itoa(v)).CombinedOutput()
	if err != nil {
		return fmt.Errorf("%v %s", err, strings.TrimSpace(string(out)))
	}
	return nil
}

// ---------------- LED ----------------

func GetLED() (bool, error) {
	b, err := os.ReadFile(LEDPath)
	if err != nil {
		return false, err
	}
	return strings.TrimSpace(string(b)) != "0", nil
}

func SetLED(on bool) error {
	v := "0"
	if on {
		v = "1"
	}
	return os.WriteFile(LEDPath, []byte(v), 0o666)
}

// ---------------- 城市表 ----------------

func str(v any) string {
	if s, ok := v.(string); ok {
		return s
	}
	return ""
}

// Cities 解析 /etc/tqstation1.yaml。结构是
//
//	上海市:
//	  code/name/url: ...        <- 省份元信息，跳过
//	  嘉定: {city,code,province,url}   <- 城市
func (c *Controller) Cities() ([]City, error) {
	c.cityMu.Lock()
	defer c.cityMu.Unlock()
	if c.cityReady {
		return c.cities, c.cityErr
	}
	c.cityReady = true
	b, err := os.ReadFile(c.StationYAMLPath)
	if err != nil {
		c.cityErr = err
		return nil, err
	}
	var raw map[string]map[string]any
	if err := yaml.Unmarshal(b, &raw); err != nil {
		c.cityErr = err
		return nil, err
	}
	for _, fields := range raw {
		for k, v := range fields {
			if k == "code" || k == "name" || k == "url" {
				continue
			}
			m, ok := v.(map[string]any)
			if !ok {
				continue
			}
			city := City{
				City: str(m["city"]), Code: str(m["code"]),
				Province: str(m["province"]), URL: str(m["url"]),
			}
			if city.Code != "" {
				c.cities = append(c.cities, city)
			}
		}
	}
	return c.cities, nil
}

func (c *Controller) cityCode() (string, error) {
	b, err := os.ReadFile(c.CityConfPath)
	if err != nil {
		return "", err
	}
	s := strings.TrimSpace(string(b))
	if i := strings.IndexAny(s, "=:"); i >= 0 {
		s = strings.Trim(strings.TrimSpace(s[i+1:]), `"'`)
	}
	if s == "" {
		return "", fmt.Errorf("城市配置为空")
	}
	return s, nil
}

func (c *Controller) CurrentCity() (map[string]any, error) {
	code, err := c.cityCode()
	if err != nil {
		return nil, err
	}
	cities, err := c.Cities()
	if err != nil {
		return nil, err
	}
	for _, city := range cities {
		if city.Code == code {
			return map[string]any{"city": city.City, "code": city.Code, "province": city.Province}, nil
		}
	}
	return map[string]any{"city": "未知", "code": code, "province": "—"}, nil
}

func (c *Controller) SetCity(code string) error {
	code = strings.TrimSpace(code)
	if code == "" {
		return fmt.Errorf("城市代码为空")
	}
	// 只允许字母数字，避免写坏配置文件
	for _, r := range code {
		if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9') {
			return fmt.Errorf("城市代码含非法字符")
		}
	}
	if err := os.WriteFile(c.CityConfPath, []byte("city_code="+code), 0o644); err != nil {
		return err
	}
	if c.OnCityChange != nil {
		c.OnCityChange(code)
	}
	return nil
}

// ---------------- 磁盘 ----------------

// DiskUsageInfo 走 df 而不是 syscall.Statfs：同一份代码能在 Windows
// 本机预览时编译通过，也不依赖 32 位 ARM 上 Statfs_t 字段宽度的差异。
func DiskUsageInfo() (DiskUsage, error) {
	out, err := exec.Command("df", "-k", "/").Output()
	if err != nil {
		return DiskUsage{}, err
	}
	lines := strings.Split(strings.TrimSpace(string(out)), "\n")
	if len(lines) < 2 {
		return DiskUsage{}, fmt.Errorf("df 输出异常")
	}
	f := strings.Fields(lines[len(lines)-1])
	if len(f) < 5 {
		return DiskUsage{}, fmt.Errorf("df 字段不足: %s", lines[len(lines)-1])
	}
	total, _ := strconv.ParseUint(f[1], 10, 64)
	used, _ := strconv.ParseUint(f[2], 10, 64)
	return DiskUsage{
		Total: humanBytes(total * 1024), Used: humanBytes(used * 1024),
		Percentage: strings.TrimSuffix(f[4], "%"),
	}, nil
}

func humanBytes(n uint64) string {
	f := float64(n) / (1024 * 1024 * 1024)
	if f >= 1 {
		return fmt.Sprintf("%.1fG", f)
	}
	return fmt.Sprintf("%.0fM", float64(n)/(1024*1024))
}

// ---------------- HTTP 路由（与 akumanager 路径 1:1 兼容） ----------------

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	_ = json.NewEncoder(w).Encode(v)
}

func fail(w http.ResponseWriter, err error) {
	http.Error(w, err.Error(), http.StatusInternalServerError)
}

func decodeBody(r *http.Request, v any) error {
	return json.NewDecoder(r.Body).Decode(v)
}

func (c *Controller) Register(m *http.ServeMux) {
	// 启动即预热服务状态缓存：安装自检的第一次请求就能直接命中，
	// 不必等 systemd 从「批量停老服务 + 起新进程」里缓过来。
	go c.refreshServices()

	// M21-r31：关机 / 重启 + 整机负载读数（/api/power、/api/sysload）。
	c.registerPower(m)

	m.HandleFunc("GET /api/services", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, c.ServicesStatus())
	})
	m.HandleFunc("POST /api/service/{name}/start", func(w http.ResponseWriter, r *http.Request) {
		stopped, err := c.startStop(r.PathValue("name"), "start")
		if err != nil {
			fail(w, err)
			return
		}
		if stopped == nil {
			stopped = []string{}
		}
		writeJSON(w, map[string]any{"message": "服务已启动", "stopped": stopped})
	})
	m.HandleFunc("POST /api/service/{name}/stop", func(w http.ResponseWriter, r *http.Request) {
		stopped, err := c.startStop(r.PathValue("name"), "stop")
		if err != nil {
			fail(w, err)
			return
		}
		if stopped == nil {
			stopped = []string{}
		}
		writeJSON(w, map[string]any{"message": "服务已停止", "stopped": stopped})
	})

	m.HandleFunc("GET /api/volume", func(w http.ResponseWriter, r *http.Request) {
		v, err := GetVolume()
		if err != nil {
			fail(w, err)
			return
		}
		writeJSON(w, v)
	})
	m.HandleFunc("POST /api/volume", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Volume int `json:"volume"`
		}
		if err := decodeBody(r, &body); err != nil {
			http.Error(w, "请求解析失败", http.StatusBadRequest)
			return
		}
		if err := SetVolume(body.Volume); err != nil {
			fail(w, err)
			return
		}
		c.setUserMuted(body.Volume == 0)
		if c.OnVolumeChange != nil {
			c.OnVolumeChange()
		}
		writeJSON(w, map[string]any{"ok": true, "volume": body.Volume})
	})

	m.HandleFunc("GET /api/led", func(w http.ResponseWriter, r *http.Request) {
		v, err := GetLED()
		if err != nil {
			fail(w, err)
			return
		}
		writeJSON(w, v)
	})
	m.HandleFunc("POST /api/led", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			State bool `json:"state"`
		}
		if err := decodeBody(r, &body); err != nil {
			http.Error(w, "请求解析失败", http.StatusBadRequest)
			return
		}
		if err := SetLED(body.State); err != nil {
			fail(w, err)
			return
		}
		writeJSON(w, map[string]any{"success": true, "state": body.State})
	})

	m.HandleFunc("GET /api/cities", func(w http.ResponseWriter, r *http.Request) {
		v, err := c.Cities()
		if err != nil {
			fail(w, err)
			return
		}
		writeJSON(w, v)
	})
	m.HandleFunc("GET /api/currentcity", func(w http.ResponseWriter, r *http.Request) {
		v, err := c.CurrentCity()
		if err != nil {
			fail(w, err)
			return
		}
		writeJSON(w, v)
	})
	m.HandleFunc("POST /api/city", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Code string `json:"code"`
		}
		if err := decodeBody(r, &body); err != nil {
			http.Error(w, "请求解析失败", http.StatusBadRequest)
			return
		}
		if err := c.SetCity(body.Code); err != nil {
			fail(w, err)
			return
		}
		writeJSON(w, map[string]string{"message": "城市已更新"})
	})

	m.HandleFunc("GET /api/diskusage", func(w http.ResponseWriter, r *http.Request) {
		v, err := DiskUsageInfo()
		if err != nil {
			fail(w, err)
			return
		}
		writeJSON(w, v)
	})
}
