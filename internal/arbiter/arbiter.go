// Package arbiter 解决「多个服务抢同一块屏幕 / 同一个喇叭」的问题。
//
// 模型：资源（screen / speaker / mic）+ 声明者（claimant）+ 优先级。
// 同一资源上只允许优先级最高的活跃者占用；其余冲突者被停止或暂停。
// 探测是被动的（读 /proc 与声卡 owner_pid），所以无论小智是从老控制台
// :80 启动、从 systemctl 启动、还是按键启动，仲裁都能自动生效，
// 不需要修改任何厂商程序。
//
// 优先级（数字越大越强）：
//
//	100 小智        screen+speaker+mic   语音交互必须独占
//	 80 UAC 声卡    speaker               USB 声卡输入直放
//	 60 网络收音机  speaker               屏幕信息由 display 代绘
//	 50 AirPlay/DLNA           三者的 speaker 先到先得
//	 20 机器人伙伴  speaker              互动音效，仅用于 CanClaim 守卫
//	 10 display     screen                时钟 / 电台页，基线拥有者
//
// M19：网易云音乐 / 老网络 FM / Showtime 动画 / sys_boot 动画四行从控制台移除，
// 也不再登记为声明者（这些老服务在安装时已 disable，Go 完全接管显示与播放）。
package arbiter

import (
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

const (
	ResScreen  = "screen"
	ResSpeaker = "speaker"
	ResMic     = "mic"

	LegacyAddr = "http://127.0.0.1:80"
)

var resourceOrder = []string{ResScreen, ResSpeaker, ResMic}

var resourceLabels = map[string]string{
	ResScreen: "屏幕 /dev/fb0", ResSpeaker: "喇叭 PCM", ResMic: "麦克风",
}

// Hooks 把仲裁器与 akucenter 自己的模块接起来，避免包之间互相 import。
type Hooks struct {
	RadioPlaying   func() bool
	RadioStop      func() error
	// M21：自研音乐播放器与电台同级争抢喇叭，屏幕仍由 akucenter 自己绘制。
	MusicPlaying   func() bool
	MusicStop      func() error
	DisplaySuspend func(bool) // true=暂停刷屏，false=恢复并整屏重绘
	XiaozhiRelease func() error
	// M20-r2：USB 声卡直放不再由 sys_boot 的 GAudio 按键页启动，
	// 启停入口改由 Go 侧 uac.Manager 注入；仲裁器在启动前照旧做互斥。
	UACStart func() error
	UACStop  func() error
}

func (h Hooks) filled() Hooks {
	if h.RadioPlaying == nil {
		h.RadioPlaying = func() bool { return false }
	}
	if h.RadioStop == nil {
		h.RadioStop = func() error { return nil }
	}
	if h.MusicPlaying == nil {
		h.MusicPlaying = func() bool { return false }
	}
	if h.MusicStop == nil {
		h.MusicStop = func() error { return nil }
	}
	if h.DisplaySuspend == nil {
		h.DisplaySuspend = func(bool) {}
	}
	if h.XiaozhiRelease == nil {
		h.XiaozhiRelease = func() error { return postJSON(LegacyAddr+"/api/service/stop", `{"service":"xiaozhi"}`) }
	}
	if h.UACStop == nil {
		h.UACStop = func() error {
			cmd := exec.Command("bash", "/opt/aku/web/audio_stop.sh")
			cmd.Dir = "/opt/aku/web"
			return cmd.Run()
		}
	}
	return h
}

// Claimant 是一个「会占用资源的功能」。Probe/Stop/Resume 是运行时闭包，
// 不参与 JSON 序列化；可配置项在 Policy.Claims 里按名字覆盖。
type Claimant struct {
	Name       string
	Label      string
	Resources  []string
	Priority   int
	Kind       string // internal / service / external
	Unit       string // systemd 单元名；为空表示不是 systemctl 可管的服务
	Managed    bool   // 是否允许仲裁器自动停止
	AutoResume bool   // 抢占结束后是否自动恢复
	Note       string

	probe  func(map[string][]int, string) bool
	stop   func() error
	start  func() error // M20-r2：控制台 / 按键直接启动这个功能的入口
	resume func() error
	// release 是「主动释放这个占用者」，供 Web 上手动停用最高优先级者。
	release func() error
}

func (c *Claimant) has(res string) bool {
	for _, r := range c.Resources {
		if r == res {
			return true
		}
	}
	return false
}

// ClaimOverride 是配置文件里对某一项的增量覆盖。
type ClaimOverride struct {
	Priority   *int  `json:"priority,omitempty"`
	Managed    *bool `json:"managed,omitempty"`
	AutoResume *bool `json:"auto_resume,omitempty"`
}

type Policy struct {
	Enabled    bool                     `json:"enabled"`
	AutoResume bool                     `json:"auto_resume"` // 总开关；display 无论如何都要恢复
	IntervalMS int                      `json:"interval_ms"`
	Claims     map[string]ClaimOverride `json:"claims,omitempty"`
}

func defaultPolicy() Policy {
	return Policy{Enabled: true, AutoResume: true, IntervalMS: 1000, Claims: map[string]ClaimOverride{}}
}

type Event struct {
	Time     string `json:"time"`
	Action   string `json:"action"` // preempt / resume / release / error / policy
	Resource string `json:"resource,omitempty"`
	Winner   string `json:"winner,omitempty"`
	Target   string `json:"target,omitempty"`
	Message  string `json:"message"`
}

type ResourceView struct {
	Name      string   `json:"name"`
	Label     string   `json:"label"`
	Owner     string   `json:"owner"`
	OwnerText string   `json:"owner_text"`
	Blocked   []string `json:"blocked"`
}

type ClaimView struct {
	Name       string   `json:"name"`
	Label      string   `json:"label"`
	Resources  []string `json:"resources"`
	Priority   int      `json:"priority"`
	Kind       string   `json:"kind"`
	Unit       string   `json:"unit,omitempty"` // 有值 = 可在服务状态页用 systemctl 启停
	Startable  bool     `json:"startable"`      // 是否提供「启动」按钮
	Stoppable  bool     `json:"stoppable"`      // 是否提供「停止」按钮
	UsesScreen bool     `json:"uses_screen"`    // 是否占用屏幕（决定启停后要不要回到时钟）
	Active     bool     `json:"active"`
	Owner      bool     `json:"owner"`
	Blocked    bool     `json:"blocked"`
	Suppressed bool     `json:"suppressed"`
	Managed    bool     `json:"managed"`
	AutoResume bool     `json:"auto_resume"`
	Note       string   `json:"note"`
	Since      string   `json:"since,omitempty"`
}

type Arbiter struct {
	hooks      Hooks
	policyPath string
	claims     []*Claimant

	mu        sync.RWMutex
	policy    Policy
	active    map[string]bool
	firstSeen map[string]time.Time
	suppress  map[string]time.Time // 本仲裁器停过、等待恢复的项
	cooldown  map[string]time.Time // stop/resume 失败的冷却，避免每秒重试刷日志
	events    []Event
	started   time.Time

	opMu sync.Mutex // tick 与手动 release/resume 互斥，避免同时操作同一个服务

	kick     chan struct{} // 外部（渲染循环发现显存被抢）触发的立即仲裁
	lastTick time.Time
}

func New(hooks Hooks, policyPath string) *Arbiter {
	a := &Arbiter{
		hooks: hooks.filled(), policyPath: policyPath,
		policy: defaultPolicy(), active: map[string]bool{},
		firstSeen: map[string]time.Time{}, suppress: map[string]time.Time{},
		cooldown: map[string]time.Time{}, started: time.Now(),
		kick: make(chan struct{}, 1),
	}
	a.claims = defaultClaims(a.hooks)
	p := defaultPolicy()
	if policyPath != "" {
		if b, err := os.ReadFile(policyPath); err == nil {
			var file Policy
			if json.Unmarshal(b, &file) == nil {
				p.Enabled = file.Enabled
				p.AutoResume = file.AutoResume
				if file.IntervalMS >= 200 && file.IntervalMS <= 10000 {
					p.IntervalMS = file.IntervalMS
				}
				if file.Claims != nil {
					p.Claims = file.Claims
				}
			}
		}
	}
	a.applyPolicy(p, false)
	return a
}

// ClaimActive 返回某个声明者当前是否被探测为活跃。M14 的小智轮转用它判断
// 「小智是不是真在跑」：仲裁器读 /proc 是被动的，无论小智从老控制台、APP
// 还是 akucenter 直接拉起都能认出来，比问 aku-web 的 status 可靠。
func (a *Arbiter) ClaimActive(name string) bool {
	a.mu.RLock()
	defer a.mu.RUnlock()
	return a.active[name]
}

func (a *Arbiter) Start() {
	interval := time.Duration(a.interval()) * time.Millisecond
	go func() {
		a.tick() // 启动即做一次，别等 1 秒才生效
		for {
			t := time.NewTimer(time.Duration(a.interval()) * time.Millisecond)
			select {
			case <-t.C:
			case <-a.kick: // 显存被别人写过：不等满一个周期，立刻仲裁
				if !t.Stop() {
					select {
					case <-t.C:
					default:
					}
				}
			}
			a.tick()
		}
	}()
	log.Printf("资源仲裁器已启动: 间隔=%s 声明者=%d 自动恢复=%v", interval, len(a.claims), a.autoResume())
}

// Kick 请求立刻做一次仲裁（非阻塞，重复调用会合并）。
// 渲染循环发现 /dev/fb0 被别人写过时调用它：小智启动到让出屏幕的
// 延迟从「最多 1 秒」降到「最多一帧（83ms）」，画面不会两边打架。
// 150ms 内最多触发一次，防止某个进程持续刷屏时把 tick 打成忙循环。
func (a *Arbiter) Kick() bool {
	a.mu.RLock()
	recent := time.Since(a.lastTick) < 150*time.Millisecond
	a.mu.RUnlock()
	if recent {
		return false
	}
	select {
	case a.kick <- struct{}{}:
		return true
	default:
		return false
	}
}

func (a *Arbiter) interval() int {
	a.mu.RLock()
	defer a.mu.RUnlock()
	return a.policy.IntervalMS
}

func (a *Arbiter) autoResume() bool {
	a.mu.RLock()
	defer a.mu.RUnlock()
	return a.policy.AutoResume
}

// ---------------- 默认声明表 ----------------

func defaultClaims(h Hooks) []*Claimant {
	proc := func(names ...string) func(map[string][]int, string) bool {
		return func(t map[string][]int, _ string) bool { return anyProcess(t, names...) }
	}
	svc := func(unit string) func() error {
		return func() error { return systemctl("stop", unit) }
	}
	svcResume := func(unit string) func() error {
		return func() error { return systemctl("start", unit) }
	}

	return []*Claimant{
		{
			Name: "xiaozhi", Label: "小智语音", Kind: "external", Unit: "xiaozhi",
			Resources: []string{ResScreen, ResSpeaker, ResMic}, Priority: 100,
			Managed: false, AutoResume: false,
			Note:  "aku-web(:80) 直接 fork 三个 XIAOZHI_AI_* 进程，不走 systemd；语音交互独占屏幕与喇叭",
			probe: proc("XIAOZHI_AI_GUI", "XIAOZHI_AI_MAIN", "XIAOZHI_AI_SOUND", "XIAOZHI_AI_SOUN"),
			release: func() error {
				err1 := postJSON(LegacyAddr+"/api/service/stop", `{"service":"xiaozhi"}`)
				err2 := systemctl("stop", "xiaozhi")
				// aku-web 没在管理它时 stop 会失败，这是正常的，兜底再清一次残留进程
				_ = exec.Command("killall", "-q", "XIAOZHI_AI_GUI", "XIAOZHI_AI_MAIN", "XIAOZHI_AI_SOUND").Run()
				if err1 != nil && err2 != nil {
					return fmt.Errorf("aku-web: %v; systemd: %v", err1, err2)
				}
				return nil
			},
		},
		{
			Name: "uac", Label: "USB 声卡直放", Kind: "external",
			Resources: []string{ResSpeaker}, Priority: 80,
			Managed: true, AutoResume: false,
			Note:  "M20-r2：由控制台 / 电源键四连击 / Web API 启动 aku-uac，不再依赖 sys_boot 的 GAudio 按键页",
			probe: proc("arecord"),
			start: h.UACStart,
			stop:  h.UACStop,
		},
		{
			Name: "radio", Label: "网络收音机", Kind: "internal",
			Resources: []string{ResSpeaker}, Priority: 60,
			Managed: true, AutoResume: false,
			Note:  "屏幕上的电台信息由 display 代绘，因此不单独抢占 screen",
			probe: func(_ map[string][]int, _ string) bool { return h.RadioPlaying() },
			stop:  h.RadioStop,
		},
		{
			// M21：音乐页的歌名 / 歌词同样由 akucenter 自己绘制，只抢喇叭。
			// 与电台同级（60），后启动者会通过 ExclusiveStartClaim 让对方退出。
			Name: "music", Label: "在线音乐", Kind: "internal",
			Resources: []string{ResSpeaker}, Priority: 60,
			Managed: true, AutoResume: false,
			Note:  "自定义音源取链 + GStreamer 本地流代理；屏幕歌词由 display 代绘",
			probe: func(_ map[string][]int, _ string) bool { return h.MusicPlaying() },
			stop:  h.MusicStop,
		},
		{
			Name: "airplay", Label: "AirPlay", Kind: "service", Unit: "shairport-sync",
			Resources: []string{ResSpeaker}, Priority: 50,
			Managed: true, AutoResume: true,
			probe: proc("shairport-sync"),
			stop:  svc("shairport-sync"), resume: svcResume("shairport-sync"),
		},
		{
			Name: "dlna", Label: "DLNA 投放", Kind: "service", Unit: "dlna",
			Resources: []string{ResSpeaker}, Priority: 50,
			Managed: true, AutoResume: true,
			probe: proc("gmediarender"),
			stop:  svc("dlna"), resume: svcResume("dlna"),
		},
		{
			// 伙伴音效只有 0.2~0.7 秒，不参与 winners / 抢占；
			// 这里登记优先级只是为了播放前用 CanClaim("pet") 问一句
			// 「喇叭有没有被更高优先级功能占着」，被占用就静默跳过。
			Name: "pet", Label: "机器人伙伴音效", Kind: "internal",
			Resources: []string{ResSpeaker}, Priority: 20,
			Managed: false, AutoResume: false,
			Note:  "互动时短促发声；小智 / 收音机播放中自动静音，表情照常",
			probe: func(map[string][]int, string) bool { return false },
		},
		{
			Name: "display", Label: "时钟 / 电台页", Kind: "internal",
			Resources: []string{ResScreen}, Priority: 10,
			Managed: true, AutoResume: true,
			Note:   "akucenter 自己的帧缓冲渲染；被抢占时暂停刷屏，避免和别人互相覆盖 fb0",
			probe:  func(map[string][]int, string) bool { return true },
			stop:   func() error { h.DisplaySuspend(true); return nil },
			resume: func() error { h.DisplaySuspend(false); return nil },
		},
	}
}

// ---------------- 配置 ----------------

func (a *Arbiter) applyPolicy(p Policy, persist bool) {
	if p.IntervalMS < 200 || p.IntervalMS > 10000 {
		p.IntervalMS = 1000
	}
	a.mu.Lock()
	a.policy = p
	a.mu.Unlock()
	for _, c := range a.claims {
		if o, ok := p.Claims[c.Name]; ok {
			if o.Priority != nil {
				c.Priority = *o.Priority
			}
			if o.Managed != nil {
				c.Managed = *o.Managed
			}
			if o.AutoResume != nil {
				c.AutoResume = *o.AutoResume
			}
		}
	}
	if persist && a.policyPath != "" {
		b, err := json.MarshalIndent(p, "", "  ")
		if err == nil {
			if err = os.MkdirAll(filepath.Dir(a.policyPath), 0o755); err == nil {
				if err = os.WriteFile(a.policyPath, append(b, '\n'), 0o644); err != nil {
					log.Printf("保存仲裁策略失败: %v", err)
				}
			}
		}
	}
}

func (a *Arbiter) policyCopy() Policy {
	a.mu.RLock()
	defer a.mu.RUnlock()
	return a.policy
}

// ---------------- 核心仲裁 ----------------

func (a *Arbiter) byName(name string) *Claimant {
	for _, c := range a.claims {
		if c.Name == name {
			return c
		}
	}
	return nil
}

func (a *Arbiter) byUnit(unit string) *Claimant {
	for _, c := range a.claims {
		if c.Unit != "" && c.Unit == unit {
			return c
		}
	}
	return nil
}

// ServiceUsesScreen 供控制面判断：启动这个服务后要不要把屏幕留在时钟页。
// 不在仲裁表里的服务（ttyd / akuweb / akuapp）不占屏幕，一律返回 false。
func (a *Arbiter) ServiceUsesScreen(unit string) bool {
	c := a.byUnit(unit)
	return c != nil && c.has(ResScreen)
}

func sharesResource(x, y *Claimant) bool {
	for _, r := range x.Resources {
		if y.has(r) {
			return true
		}
	}
	return false
}

// ExclusiveStart 在 Web「启动」某个 systemd 服务之前调用。
//
// 用户要求「默认只允许一个服务抢占同一个系统资源」：tick 是事后仲裁
// （最多 1 秒延迟），这里则是在启动入口就把与目标共享资源的其它活跃
// 服务停掉，保证启动那一刻该资源上只剩一个占用者，不会有两个进程
// 同时写显存或抢声卡。遇到不能自动停止的高优先级占用者（小智），
// 直接拒绝启动并在事件里留痕，而不是硬起一个必然冲突的服务。
//
// 返回被提前停止的功能标签列表，供控制面提示用户。
func (a *Arbiter) ExclusiveStart(unit string) ([]string, error) {
	c := a.byUnit(unit)
	if c == nil {
		// 不占系统资源的服务（网页终端 / 老控制台）放行，不做互斥。
		return nil, nil
	}
	return a.ExclusiveStartClaim(c.Name)
}

// ExclusiveStartClaim 与 ExclusiveStart 相同，只是按功能名查找；
// 供没有 systemd 单元的功能（网络收音机）在开播前复用同一套互斥规则。
func (a *Arbiter) ExclusiveStartClaim(name string) ([]string, error) {
	a.opMu.Lock()
	defer a.opMu.Unlock()

	target := a.byName(name)
	if target == nil {
		return nil, nil
	}

	procs := procTable()
	pcm := pcmOwner()
	stopped := []string{}
	stoppedNames := []string{}
	for _, c := range a.claims {
		// display 是时钟刷屏基线，不是可停服务；pet 只是音效守卫。
		if c.Name == target.Name || c.Name == "display" || c.Name == "pet" || c.probe == nil {
			continue
		}
		if !sharesResource(target, c) || !c.probe(procs, pcm) {
			continue
		}
		if !c.Managed || c.stop == nil {
			return nil, fmt.Errorf("%s 正在占用%s，已阻止 %s 启动（同一资源只允许一个服务）",
				c.Label, resourceLabels[firstShared(target, c)], target.Label)
		}
		if err := c.stop(); err != nil {
			log.Printf("互斥启动: 停止 %s 失败: %v", c.Name, err)
			a.addEvent(Event{Action: "error", Target: c.Name,
				Message: fmt.Sprintf("启动 %s 前停止 %s 失败: %v", target.Label, c.Label, err)})
			return nil, fmt.Errorf("无法让出%s：停止 %s 失败（%v），已阻止 %s 启动",
				resourceLabels[firstShared(target, c)], c.Label, err, target.Label)
		}
		stopped = append(stopped, c.Label)
		stoppedNames = append(stoppedNames, c.Name)
		a.addEvent(Event{Action: "preempt", Target: c.Name, Winner: target.Name,
			Message: fmt.Sprintf("启动 %s 前让出资源，已停止 %s（同一资源只保留一个服务）", target.Label, c.Label)})
		log.Printf("互斥启动: %s 让出资源 → 已停止 %s", target.Name, c.Name)
	}

	// 这些项是外部手动停的，不能让 tick 的「自动恢复」又把它们拉起来。
	a.mu.Lock()
	for _, n := range stoppedNames {
		delete(a.suppress, n)
	}
	a.mu.Unlock()
	if len(stopped) > 0 {
		a.Kick() // 立刻刷新占用视图，不等下一个 1 秒周期
	}
	return stopped, nil
}

// StartClaim 给「没有 systemd 单元、但有 Go 启动入口」的功能用：
// 先按同一资源只留一个服务的规则让出冲突者，再真正启动。
// M20-r2 的 USB 声卡直放就从这里进，取代 sys_boot 的 GAudio 按键页。
func (a *Arbiter) StartClaim(name string) ([]string, error) {
	stopped, err := a.ExclusiveStartClaim(name)
	if err != nil {
		return nil, err
	}
	c := a.byName(name)
	if c == nil || c.start == nil {
		return stopped, fmt.Errorf("%s 没有可用的启动入口", name)
	}
	if err := c.start(); err != nil {
		return stopped, err
	}
	a.addEvent(Event{Action: "resume", Target: name,
		Message: fmt.Sprintf("已启动 %s（同一资源上其它服务已让出）", c.Label)})
	a.Kick()
	return stopped, nil
}

func (a *Arbiter) seenAt(name string) time.Time {
	a.mu.RLock()
	defer a.mu.RUnlock()
	if t, ok := a.firstSeen[name]; ok {
		return t
	}
	return a.started
}

func (a *Arbiter) addEvent(e Event) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if e.Time == "" {
		e.Time = time.Now().Format("15:04:05")
	}
	a.events = append([]Event{e}, a.events...)
	if len(a.events) > 60 {
		a.events = a.events[:60]
	}
}

func (a *Arbiter) tick() {
	a.opMu.Lock()
	defer a.opMu.Unlock()
	a.mu.Lock()
	a.lastTick = time.Now()
	a.mu.Unlock()

	procs := procTable()
	pcm := pcmOwner()
	now := time.Now()

	type cs struct {
		c      *Claimant
		active bool
	}
	states := make([]cs, 0, len(a.claims))
	for _, c := range a.claims {
		active := false
		if c.probe != nil {
			active = c.probe(procs, pcm)
		}
		states = append(states, cs{c, active})
	}

	a.mu.Lock()
	for _, s := range states {
		a.active[s.c.Name] = s.active
		if s.active {
			if _, ok := a.firstSeen[s.c.Name]; !ok {
				a.firstSeen[s.c.Name] = now
			}
		} else {
			delete(a.firstSeen, s.c.Name)
		}
	}
	enabled := a.policy.Enabled
	a.mu.Unlock()

	if !enabled {
		// 关掉仲裁时把之前压住的都放回来，尤其不能让 display 一直黑屏
		a.releaseSuppressed(nil)
		return
	}

	// 每个资源选出优先级最高的活跃者；同优先级先到先得。
	winners := map[string]*Claimant{}
	losers := map[string][]*Claimant{}
	for _, res := range resourceOrder {
		var cand []*Claimant
		for _, s := range states {
			if s.active && s.c.has(res) {
				cand = append(cand, s.c)
			}
		}
		sort.Slice(cand, func(i, j int) bool {
			if cand[i].Priority != cand[j].Priority {
				return cand[i].Priority > cand[j].Priority
			}
			return a.seenAt(cand[i].Name).Before(a.seenAt(cand[j].Name))
		})
		if len(cand) == 0 {
			continue
		}
		winners[res] = cand[0]
		losers[res] = cand[1:]
	}

	// 1) 抢占：把冲突中的低优先级者停掉。
	newly := map[string]time.Time{}
	for res, list := range losers {
		w := winners[res]
		for _, c := range list {
			if !c.Managed || c.stop == nil {
				continue
			}
			a.mu.RLock()
			_, already := a.suppress[c.Name]
			until := a.cooldown[c.Name]
			a.mu.RUnlock()
			if already || now.Before(until) {
				continue
			}
			err := c.stop()
			if err != nil {
				log.Printf("仲裁: 停止 %s 失败: %v", c.Name, err)
				a.addEvent(Event{Action: "error", Target: c.Name, Message: "停止失败: " + err.Error()})
				a.mu.Lock()
				a.cooldown[c.Name] = now.Add(10 * time.Second)
				a.mu.Unlock()
				continue
			}
			a.mu.Lock()
			delete(a.cooldown, c.Name)
			a.mu.Unlock()
			newly[c.Name] = now
			a.addEvent(Event{
				Action: "preempt", Resource: res, Winner: w.Name, Target: c.Name,
				Message: fmt.Sprintf("%s(%d) 占用%s，已停止 %s(%d)",
					w.Label, w.Priority, resourceLabels[res], c.Label, c.Priority),
			})
			log.Printf("仲裁: %s 抢占%s → 停止 %s", w.Name, res, c.Name)
		}
	}

	// 2) 恢复：只处理上一个 tick 之前就被压住的项，避免刚停又立刻拉起来。
	a.releaseSuppressed(winners)

	a.mu.Lock()
	for n, t := range newly {
		a.suppress[n] = t
	}
	a.mu.Unlock()
}

// releaseSuppressed 清理「已经不再被压制」的项。
// winners == nil 表示仲裁总开关被关掉，全部无条件恢复。
func (a *Arbiter) releaseSuppressed(winners map[string]*Claimant) {
	now := time.Now()
	a.mu.RLock()
	snapshot := make(map[string]time.Time, len(a.suppress))
	for k, v := range a.suppress {
		snapshot[k] = v
	}
	autoResumeAll := a.policy.AutoResume
	a.mu.RUnlock()

	for name := range snapshot {
		c := a.byName(name)
		if c == nil {
			continue
		}
		// 判据必须是「抢占者还在不在」，不能看被压者自己是否 active：
		// 被停掉的服务 active 天然变 false，若据此判定空闲就会立刻 resume，
		// 下一个 tick 又被抢占，形成 preempt↔resume 无限震荡。
		// display 的 probe 恒为 true，同样靠 winner 判断（自己成为 winner 即空闲）。
		stillBlocked := false
		if winners != nil {
			for _, res := range c.Resources {
				w := winners[res]
				if w != nil && w.Name != name && w.Priority > c.Priority {
					stillBlocked = true
					break
				}
			}
		}
		if stillBlocked {
			continue
		}
		wantResume := c.resume != nil && (name == "display" || (autoResumeAll && c.AutoResume))
		if wantResume {
			a.mu.RLock()
			until := a.cooldown[name]
			a.mu.RUnlock()
			if now.Before(until) {
				continue
			}
			if err := c.resume(); err != nil {
				log.Printf("仲裁: 恢复 %s 失败: %v", name, err)
				a.addEvent(Event{Action: "error", Target: name, Message: "恢复失败: " + err.Error()})
				a.mu.Lock()
				a.cooldown[name] = now.Add(10 * time.Second)
				a.mu.Unlock()
				continue
			}
			a.mu.Lock()
			delete(a.cooldown, name)
			a.mu.Unlock()
			a.addEvent(Event{Action: "resume", Target: name,
				Message: fmt.Sprintf("%s 资源已空闲，恢复 %s", strings.Join(resourceTexts(c.Resources), "/"), c.Label)})
			log.Printf("仲裁: 恢复 %s", name)
		} else {
			a.addEvent(Event{Action: "resume", Target: name,
				Message: c.Label + " 已退出，解除压制（不自动重播）"})
		}
		a.mu.Lock()
		delete(a.suppress, name)
		a.mu.Unlock()
	}
}

func resourceTexts(rs []string) []string {
	out := make([]string, 0, len(rs))
	for _, r := range rs {
		out = append(out, resourceLabels[r])
	}
	return out
}

// ---------------- 供其它模块调用的守卫 ----------------

// CanClaim 在启动某个功能前即时检查：有没有更高优先级者正占用相同资源。
// 不依赖 tick 的状态缓存，避免 1 秒窗口里漏判。
func (a *Arbiter) CanClaim(name string) error {
	a.mu.RLock()
	enabled := a.policy.Enabled
	a.mu.RUnlock()
	if !enabled {
		return nil
	}
	target := a.byName(name)
	if target == nil {
		return nil
	}
	procs := procTable()
	pcm := pcmOwner()
	for _, c := range a.claims {
		if c.Name == name || c.Priority <= target.Priority || c.probe == nil {
			continue
		}
		shared := false
		for _, r := range target.Resources {
			if c.has(r) {
				shared = true
				break
			}
		}
		if shared && c.probe(procs, pcm) {
			return fmt.Errorf("%s 正在使用%s（优先级 %d > %d），已阻止 %s 启动",
				c.Label, resourceLabels[firstShared(target, c)], c.Priority, target.Priority, target.Label)
		}
	}
	return nil
}

func firstShared(a, b *Claimant) string {
	for _, r := range a.Resources {
		if b.has(r) {
			return r
		}
	}
	return ResSpeaker
}

// ---------------- 状态与 HTTP ----------------

func (a *Arbiter) State() map[string]any {
	a.mu.RLock()
	p := a.policy
	active := make(map[string]bool, len(a.active))
	for k, v := range a.active {
		active[k] = v
	}
	suppress := make(map[string]time.Time, len(a.suppress))
	for k, v := range a.suppress {
		suppress[k] = v
	}
	events := append([]Event(nil), a.events...)
	a.mu.RUnlock()

	// 资源视图
	resViews := make([]ResourceView, 0, len(resourceOrder))
	ownerSet := map[string]bool{}
	blockedSet := map[string]bool{}
	for _, res := range resourceOrder {
		var cand []*Claimant
		for _, c := range a.claims {
			if active[c.Name] && c.has(res) {
				cand = append(cand, c)
			}
		}
		sort.Slice(cand, func(i, j int) bool {
			if cand[i].Priority != cand[j].Priority {
				return cand[i].Priority > cand[j].Priority
			}
			return a.seenAt(cand[i].Name).Before(a.seenAt(cand[j].Name))
		})
		v := ResourceView{Name: res, Label: resourceLabels[res], Blocked: []string{}}
		if len(cand) > 0 {
			v.Owner, v.OwnerText = cand[0].Name, cand[0].Label
			ownerSet[cand[0].Name] = true
			for _, c := range cand[1:] {
				v.Blocked = append(v.Blocked, c.Label)
				blockedSet[c.Name] = true
			}
		}
		resViews = append(resViews, v)
	}

	claims := make([]ClaimView, 0, len(a.claims))
	for _, c := range a.claims {
		cv := ClaimView{
			Name: c.Name, Label: c.Label, Resources: c.Resources, Priority: c.Priority,
			Kind: c.Kind, Unit: c.Unit, UsesScreen: c.has(ResScreen),
			Active: active[c.Name], Owner: ownerSet[c.Name],
			Blocked: blockedSet[c.Name], Managed: c.Managed, AutoResume: c.AutoResume,
			Note: c.Note,
		}
		// 有 systemd 单元的可直接启停；收音机走电台页的播放接口；
		// USB 声卡只能停（由机身按键启动）；display 是时钟基线，给了「显示时钟」而不是启停。
		cv.Startable = c.Unit != "" || c.Name == "radio" || c.start != nil
		cv.Stoppable = c.Name != "display" && (c.Unit != "" || c.stop != nil || c.release != nil)
		if t, ok := suppress[c.Name]; ok {
			cv.Suppressed = true
			cv.Since = t.Format("15:04:05")
		}
		claims = append(claims, cv)
	}

	return map[string]any{
		"enabled":     p.Enabled,
		"auto_resume": p.AutoResume,
		"interval_ms": p.IntervalMS,
		"resources":   resViews,
		"claims":      claims,
		"events":      events,
		"policy_path": a.policyPath,
		"uptime_s":    int(time.Since(a.started).Seconds()),
	}
}

func (a *Arbiter) Register(m *http.ServeMux) {
	m.HandleFunc("/api/arbiter/state", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, a.State())
	})
	m.HandleFunc("POST /api/arbiter/policy", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Enabled    *bool                    `json:"enabled"`
			AutoResume *bool                    `json:"auto_resume"`
			IntervalMS *int                     `json:"interval_ms"`
			Claims     map[string]ClaimOverride `json:"claims"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			http.Error(w, "JSON 解析错误", http.StatusBadRequest)
			return
		}
		p := a.policyCopy()
		if body.Enabled != nil {
			p.Enabled = *body.Enabled
		}
		if body.AutoResume != nil {
			p.AutoResume = *body.AutoResume
		}
		if body.IntervalMS != nil {
			p.IntervalMS = *body.IntervalMS
		}
		if p.Claims == nil {
			p.Claims = map[string]ClaimOverride{}
		}
		for name, o := range body.Claims {
			if a.byName(name) == nil {
				continue
			}
			cur := p.Claims[name]
			if o.Priority != nil {
				cur.Priority = o.Priority
			}
			if o.Managed != nil {
				cur.Managed = o.Managed
			}
			if o.AutoResume != nil {
				cur.AutoResume = o.AutoResume
			}
			p.Claims[name] = cur
		}
		a.applyPolicy(p, true)
		a.addEvent(Event{Action: "policy", Message: fmt.Sprintf("策略更新: 启用=%v 自动恢复=%v 间隔=%dms", p.Enabled, p.AutoResume, p.IntervalMS)})
		writeJSON(w, a.State())
	})
	// release：手动停掉某个占用者（最常用的是释放小智）
	m.HandleFunc("POST /api/arbiter/release", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Name string `json:"name"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			http.Error(w, "JSON 解析错误", http.StatusBadRequest)
			return
		}
		a.opMu.Lock()
		c := a.byName(body.Name)
		if c == nil {
			a.opMu.Unlock()
			http.Error(w, "未知功能: "+body.Name, http.StatusNotFound)
			return
		}
		var err error
		if c.release != nil {
			err = c.release()
		} else if c.stop != nil {
			err = c.stop()
		}
		a.opMu.Unlock()
		if err != nil {
			log.Printf("仲裁: 手动释放 %s 失败: %v", c.Name, err)
			a.addEvent(Event{Action: "error", Target: c.Name, Message: "释放失败: " + err.Error()})
			writeJSON(w, map[string]any{"ok": false, "error": err.Error()})
			return
		}
		a.addEvent(Event{Action: "release", Target: c.Name, Message: "手动释放 " + c.Label})
		writeJSON(w, map[string]any{"ok": true, "name": c.Name})
	})
	// M20-r2：控制台「启动」某个资源功能（USB 声卡直放）走这里，
	// 内部先做互斥再调真正的启动入口。
	m.HandleFunc("POST /api/arbiter/start", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Name string `json:"name"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			http.Error(w, "JSON 解析错误", http.StatusBadRequest)
			return
		}
		stopped, err := a.StartClaim(body.Name)
		if err != nil {
			writeJSON(w, map[string]any{"ok": false, "error": err.Error()})
			return
		}
		if stopped == nil {
			stopped = []string{}
		}
		writeJSON(w, map[string]any{"ok": true, "name": body.Name, "stopped": stopped})
	})
	m.HandleFunc("POST /api/arbiter/tick", func(w http.ResponseWriter, r *http.Request) {
		a.tick()
		writeJSON(w, a.State())
	})
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	_ = json.NewEncoder(w).Encode(v)
}

// ---------------- 小工具 ----------------

func systemctl(action, unit string) error {
	out, err := exec.Command("systemctl", action, unit).CombinedOutput()
	if err != nil {
		return fmt.Errorf("systemctl %s %s: %v %s", action, unit, err, strings.TrimSpace(string(out)))
	}
	return nil
}

func postJSON(url, body string) error {
	client := &http.Client{Timeout: 3 * time.Second}
	resp, err := client.Post(url, "application/json", strings.NewReader(body))
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
	if resp.StatusCode >= 400 {
		return fmt.Errorf("POST %s → HTTP %d: %s", url, resp.StatusCode, strings.TrimSpace(string(b)))
	}
	return nil
}
