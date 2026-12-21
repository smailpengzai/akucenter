// Package input 接管 AKU 机身上的物理按键。屏幕不是触摸屏，所以机器人
// 的「戳一下 / 摸摸头」全部落到头顶电源键与音量 +/- 上。
//
// 设备上有两个 evdev 节点：
//
//	/dev/input/event0  axp20x-pek      KEY_POWER(116)
//	/dev/input/event1  1c22800.lradc   KEY_VOLUMEUP(115) / KEY_VOLUMEDOWN(114)
//
// 音量键平时仍归系统 aku_volum 管（调节音量）；只有切到机器人页时才
// EVIOCGRAB 独占，避免按一下机器人顺带把音量改掉。电源键只监听不独占，
// 系统 logind 已配置 HandlePowerKey=ignore，短按不会关机。
package input

import (
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"time"
)

type Action struct {
	Key     string `json:"key"`
	Gesture string `json:"gesture"`
	Do      string `json:"do"`
	Label   string `json:"label"`
	AtMs    int64  `json:"at_ms"`
}

type Config struct {
	Enabled     bool   `json:"enabled"`
	GrabOnPet   bool   `json:"grab_on_pet"`
	PowerDevice string `json:"power_device"`
	VolumeDev   string `json:"volume_device"`
}

func defaultConfig() Config {
	return Config{
		Enabled: true, GrabOnPet: true,
		PowerDevice: "/dev/input/event0", VolumeDev: "/dev/input/event1",
	}
}

type evDevice struct {
	path, role string
	f          *os.File
	grabbed    bool
}

type Manager struct {
	mu       sync.Mutex
	cfg      Config
	confPath string
	onAction func(Action)
	isPet    func() bool
	// M21-r6：音乐正在播放时，音量键与电源键改做播放器控制（切歌 / 暂停）。
	isMusic func() bool
	// M20：任何物理按键按下的原始通知（含非机器人页被系统接管的音量键）。
	// 音量键归 aku_volum 管时 onAction 会返回 skipped，这里仍能拿到事件，
	// 用来在按键后立刻重读 amixer，让屏幕音量跟着跳。
	OnRawKey func(key string)
	recent   []Action
	started  bool
	devMu    sync.Mutex
	devList  []*evDevice
}

func New(confPath string, onAction func(Action), isPet func() bool) *Manager {
	m := &Manager{cfg: defaultConfig(), confPath: confPath, onAction: onAction, isPet: isPet}
	if b, err := os.ReadFile(confPath); err == nil {
		var c Config
		if json.Unmarshal(b, &c) == nil {
			// 空字符串视为「用默认值」，避免老配置把设备路径清空
			if c.PowerDevice == "" {
				c.PowerDevice = m.cfg.PowerDevice
			}
			if c.VolumeDev == "" {
				c.VolumeDev = m.cfg.VolumeDev
			}
			m.cfg = c
		}
	}
	return m
}

func (m *Manager) save() {
	if m.confPath == "" {
		return
	}
	b, _ := json.MarshalIndent(m.cfg, "", "  ")
	_ = os.MkdirAll(filepath.Dir(m.confPath), 0o755)
	_ = os.WriteFile(m.confPath+".tmp", append(b, '\n'), 0o644)
	_ = os.Rename(m.confPath+".tmp", m.confPath)
}

func (m *Manager) onPet() bool {
	if m.isPet == nil {
		return false
	}
	return m.isPet()
}

// SetMusicAware 注入「音乐是否正在播放」。为 true 时音量 +/- 与电源键
// 改做播放器控制；由 main 在播放器创建后设置一次。
func (m *Manager) SetMusicAware(fn func() bool) { m.isMusic = fn }

func (m *Manager) onMusic() bool {
	if m.isMusic == nil {
		return false
	}
	return m.isMusic()
}

// Start 打开 evdev 并起读取协程；设备不存在时只记日志，不影响其它功能。
func (m *Manager) Start() {
	m.mu.Lock()
	if m.started {
		m.mu.Unlock()
		return
	}
	m.started = true
	m.mu.Unlock()
	m.startDevices()
	log.Printf("物理按键: enabled=%v 电源=%s 音量=%s（机器人页独占音量键=%v）",
		m.cfg.Enabled, m.cfg.PowerDevice, m.cfg.VolumeDev, m.cfg.GrabOnPet)
}

// actionFor 把「哪个键 + 什么手势」映射成机器人动作。
func actionFor(key, gesture string) (string, string) {
	type entry struct{ do, label string }
	var table map[string]entry
	switch key {
	case "power":
		table = map[string]entry{
			"click":  {"toggle", "切换 时钟 / 机器人 / 小智"},
			"double": {"play", "玩耍"},
			"triple": {"random", "随机表情"},
			"quad":   {"uac", "USB 声卡直放 开 / 关"},
			"long":   {"random", "随机表情"},
		}
	case "volup":
		table = map[string]entry{
			"click":  {"pat", "摸头"},
			"double": {"volup", "音量 +3"},
			"triple": {"random", "随机表情"},
			"long":   {"feed", "喂食"},
		}
	case "voldown":
		table = map[string]entry{
			"click":  {"talk", "说话"},
			"double": {"voldown", "音量 -3"},
			"triple": {"play", "玩耍"},
			"long":   {"back", "回到时钟"},
		}
	default:
		return "", ""
	}
	if e, ok := table[gesture]; ok {
		return e.do, e.label
	}
	return "", ""
}

// musicActionFor 是音乐播放时的按键映射。此时音量键已被本机独占，
// 音量由 Go 直接写 amixer（步长 1），切歌 / 暂停也全部在设备端完成，
// 不依赖控制端浏览器是否在线。
func musicActionFor(key, gesture string) (string, string) {
	switch key {
	case "power":
		// 头顶电源键：按一下就是暂停 / 继续；连按也只认作同一个意图，
		// 避免双击、四连击又跑回机器人互动或 UAC 切换打断播放。
		switch gesture {
		case "click", "double", "triple", "quad", "long":
			return "music_toggle", "暂停 / 继续播放"
		}
	case "volup":
		switch gesture {
		case "click":
			return "music_volup", "音量 +1"
		case "double":
			return "music_next", "下一曲"
		}
	case "voldown":
		switch gesture {
		case "click":
			return "music_voldown", "音量 -1"
		case "double":
			return "music_prev", "上一曲"
		}
	}
	return "", ""
}

func (m *Manager) resolveAction(key, gesture string) (string, string) {
	if m.onMusic() {
		return musicActionFor(key, gesture)
	}
	return actionFor(key, gesture)
}

func (m *Manager) emit(key, gesture string) *Action {
	do, label := m.resolveAction(key, gesture)
	if do == "" {
		return nil
	}
	m.mu.Lock()
	if !m.cfg.Enabled {
		m.mu.Unlock()
		return &Action{Key: key, Gesture: gesture, Do: "skipped", Label: "按键接管已停用", AtMs: time.Now().UnixMilli()}
	}
	// 音量键平时只在机器人页接管；音乐播放时要连音量键一起独占，
	// 所以这条「交还系统」的跳过条件在音乐模式下不成立。
	if key != "power" && !m.onPet() && !m.onMusic() {
		m.mu.Unlock()
		return &Action{Key: key, Gesture: gesture, Do: "skipped", Label: "当前不在机器人页，音量键归系统", AtMs: time.Now().UnixMilli()}
	}
	a := Action{Key: key, Gesture: gesture, Do: do, Label: label, AtMs: time.Now().UnixMilli()}
	m.recent = append(m.recent, a)
	if len(m.recent) > 12 {
		m.recent = m.recent[len(m.recent)-12:]
	}
	cb := m.onAction
	m.mu.Unlock()
	log.Printf("物理按键: %s %s → %s（%s）", key, gesture, do, label)
	if cb != nil {
		cb(a)
	}
	return &a
}

// Simulate 供 Web 控制台远程验证手势链路，不需要真的按机身按键。
func (m *Manager) Simulate(key, gesture string) Action {
	if a := m.emit(key, gesture); a != nil {
		return *a
	}
	return Action{Key: key, Gesture: gesture, Do: "skipped", Label: "未知按键或手势", AtMs: time.Now().UnixMilli()}
}

func (m *Manager) State() map[string]any {
	m.mu.Lock()
	rec := append([]Action(nil), m.recent...)
	cfg := m.cfg
	m.mu.Unlock()
	return map[string]any{
		"enabled": cfg.Enabled, "grab_on_pet": cfg.GrabOnPet,
		"power_device": cfg.PowerDevice, "volume_device": cfg.VolumeDev,
		"on_pet_page": m.onPet(), "music_mode": m.onMusic(),
		"devices": m.deviceState(), "recent": rec,
		"mapping": []map[string]string{
			{"key": "电源键", "gesture": "单击", "do": "时钟 → 机器人 → 小智 → 时钟（三态轮转）"},
			{"key": "电源键", "gesture": "双击", "do": "玩耍"},
			{"key": "电源键", "gesture": "长按", "do": "随机表情"},
			{"key": "电源键", "gesture": "四连击", "do": "USB 声卡直放 开 / 关（不依赖 sys_boot）"},
			{"key": "音量 +", "gesture": "单击", "do": "摸头（有音效）"},
			{"key": "音量 +", "gesture": "双击", "do": "音量 +3"},
			{"key": "音量 +", "gesture": "长按", "do": "喂食（有音效）"},
			{"key": "音量 -", "gesture": "单击", "do": "说话（有音效）"},
			{"key": "音量 -", "gesture": "双击", "do": "音量 -3"},
			{"key": "音量 -", "gesture": "长按", "do": "回到时钟"},
			{"key": "任一键", "gesture": "三连击", "do": "随机表情 / 玩耍"},
		},
		"music_mapping": []map[string]string{
			{"key": "电源键", "gesture": "单击 / 连按 / 长按", "do": "暂停 / 继续播放（放音乐时）"},
			{"key": "音量 +", "gesture": "单击", "do": "音量 +1（放音乐时）"},
			{"key": "音量 +", "gesture": "双击", "do": "下一曲（放音乐时）"},
			{"key": "音量 -", "gesture": "单击", "do": "音量 -1（放音乐时）"},
			{"key": "音量 -", "gesture": "双击", "do": "上一曲（放音乐时）"},
		},
	}
}

func (m *Manager) deviceState() []map[string]any {
	m.devMu.Lock()
	defer m.devMu.Unlock()
	out := make([]map[string]any, 0, len(m.devList))
	for _, d := range m.devList {
		out = append(out, map[string]any{
			"path": d.path, "role": d.role, "open": d.f != nil, "grabbed": d.grabbed,
		})
	}
	return out
}

func (m *Manager) setBool(which string, on bool) {
	m.mu.Lock()
	if which == "enabled" {
		m.cfg.Enabled = on
	} else {
		m.cfg.GrabOnPet = on
	}
	m.mu.Unlock()
	m.save()
	m.applyGrab()
}

func (m *Manager) Register(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/keys/state", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, m.State())
	})
	mux.HandleFunc("POST /api/keys/config", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Enabled   *bool `json:"enabled"`
			GrabOnPet *bool `json:"grab_on_pet"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			http.Error(w, "JSON 解析错误", http.StatusBadRequest)
			return
		}
		if body.Enabled != nil {
			m.setBool("enabled", *body.Enabled)
		}
		if body.GrabOnPet != nil {
			m.setBool("grab", *body.GrabOnPet)
		}
		writeJSON(w, map[string]any{"ok": true, "state": m.State()})
	})
	mux.HandleFunc("POST /api/keys/simulate", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Key     string `json:"key"`
			Gesture string `json:"gesture"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			http.Error(w, "JSON 解析错误", http.StatusBadRequest)
			return
		}
		if _, ok := map[string]bool{"power": true, "volup": true, "voldown": true}[body.Key]; !ok {
			http.Error(w, "未知按键", http.StatusBadRequest)
			return
		}
		if _, ok := map[string]bool{"click": true, "double": true, "triple": true, "long": true}[body.Gesture]; !ok {
			http.Error(w, "未知手势", http.StatusBadRequest)
			return
		}
		writeJSON(w, map[string]any{"ok": true, "action": m.Simulate(body.Key, body.Gesture), "state": m.State()})
	})
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	_ = json.NewEncoder(w).Encode(v)
}

func describe(cfg Config) string {
	return fmt.Sprintf("power=%s volume=%s grab=%v", cfg.PowerDevice, cfg.VolumeDev, cfg.GrabOnPet)
}
