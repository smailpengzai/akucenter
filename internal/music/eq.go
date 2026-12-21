package music

import (
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
)

// EQ 使用 GStreamer equalizer-10bands 的十段中心频率：
// 29 / 59 / 119 / 237 / 474 / 947 / 1889 / 3770 / 7523 / 15011 Hz。
// 增益范围 -24 ~ +12 dB，与插件一致。

type EQBands [10]float64

type EQProfile struct {
	ID    string  `json:"id"`
	Name  string  `json:"name"`
	Bands EQBands `json:"bands"`
}

// EQPresets 是内置的常规听感预设。数值是经验曲线，可在 Web 端微调后另存。
// r30：新增嘻哈 / 民谣 / 重金属 / 播客 / 影院五条曲线；音量不再靠静态衰减
// 换 headroom（见 akuplayer.c 的软膝限幅），所以正增益可以放心给。
var EQPresets = []EQProfile{
	{"flat", "平坦 / 原声", EQBands{0, 0, 0, 0, 0, 0, 0, 0, 0, 0}},
	{"pop", "流行", EQBands{4, 3, 1, 0, 0, 1, 2, 3, 4, 3}},
	{"rock", "摇滚", EQBands{6, 5, 2, -2, -4, 1, 4, 6, 7, 6}},
	{"jazz", "爵士", EQBands{5, 4, 2, 1, -1, -1, 1, 3, 4, 5}},
	{"classical", "古典", EQBands{5, 4, 3, 1, 0, 0, 1, 2, 4, 5}},
	{"vocal", "人声", EQBands{-3, -2, -1, 2, 4, 5, 5, 3, 1, -1}},
	{"electronic", "电子", EQBands{7, 5, 3, 0, -1, 2, 4, 6, 7, 7}},
	{"bass", "重低音", EQBands{9, 8, 7, 4, 1, -1, -2, -2, -2, -2}},
	{"treble", "高音增强", EQBands{-3, -3, -2, 0, 2, 5, 7, 8, 9, 9}},
	{"night", "夜间", EQBands{3, 2, 0, -1, -2, -1, 1, 2, 3, 2}},
	{"hiphop", "嘻哈", EQBands{7, 6, 4, 1, 0, 0, 1, 2, 3, 2}},
	{"metal", "重金属", EQBands{6, 5, 2, -3, -4, 0, 3, 6, 7, 6}},
	{"folk", "民谣", EQBands{1, 2, 2, 2, 1, 2, 3, 2, 1, 0}},
	{"podcast", "播客 / 有声书", EQBands{-8, -6, -3, 1, 4, 5, 4, 3, 1, -2}},
	{"cinema", "影院", EQBands{6, 5, 2, -1, -3, 0, 2, 4, 5, 4}},
}

// DSPConfig 是 r60 DSP v2（Phase 1）的模块参数，对应 akuplayer 探针里的
// 前置增益 → 动态低音低架 → 立体声宽度 → 输出增益；全部 0/100 时整组旁路。
type DSPConfig struct {
	Preamp   float64 `json:"preamp"`   // 前置增益 dB, -12..+12
	Bass     float64 `json:"bass"`     // 动态低音最大增益 dB, 0..+12
	BassFreq float64 `json:"bassfreq"` // 低音低架拐点 Hz, 60..200
	Width    float64 `json:"width"`    // 立体声宽度 %, 50..200（100=原样）
	Out      float64 `json:"out"`      // 输出增益 dB, -12..+12
}

func defaultDSP() DSPConfig {
	return DSPConfig{Width: 100, BassFreq: 100}
}

type eqData struct {
	Preset   string    `json:"preset"`
	Custom   EQBands   `json:"custom"`
	Disabled bool      `json:"disabled,omitempty"` // 关掉 EQ 但保留曲线
	DSP      DSPConfig `json:"dsp"`                // r60：DSP 增强参数
}

// EQStore 持久化当前 EQ 选择，并把生效值写成一行 CSV 供
// akuplayer 热重载（不重启播放进程即可切预设 / 拖滑块）。
type EQStore struct {
	mu       sync.Mutex
	jsonPath string
	csvPath  string
	data     eqData
}

func newEQStore(dir string) *EQStore {
	e := &EQStore{
		jsonPath: filepath.Join(dir, "eq.json"),
		csvPath:  filepath.Join(dir, "eq.txt"),
		data:     eqData{Preset: "flat", Custom: EQPresets[0].Bands, DSP: defaultDSP()},
	}
	if b, err := os.ReadFile(e.jsonPath); err == nil {
		var d eqData
		if json.Unmarshal(b, &d) == nil {
			if d.Preset == "" {
				d.Preset = "flat"
			}
			// 旧版 eq.json 没有 dsp 字段：零值宽 0/拐点 0 会旁路掉宽度与低音分频，
			// 这里补回安全默认（宽 100%、低音分频 100Hz）。
			if d.DSP.Width == 0 {
				d.DSP.Width = 100
			}
			if d.DSP.BassFreq == 0 {
				d.DSP.BassFreq = 100
			}
			e.data = d
		}
	}
	e.writeCSVLocked()
	return e
}

// bandsLocked 返回当前选择对应的曲线（不含开关状态）；调用方需持锁。
func (e *EQStore) bandsLocked() EQBands {
	if e.data.Preset == "custom" {
		return e.data.Custom
	}
	if b, ok := presetBands(e.data.Preset); ok {
		return b
	}
	return EQPresets[0].Bands
}

// writeCSVLocked 必须在持有 e.mu 时调用；不能复用 Current()，否则重复加锁死锁。
// 第一行是十段增益（关掉 EQ 时写全 0，akuplayer 看到全 0 就旁路十段 EQ，曲线
// 仍保留在 eq.json 里）；r60 起第二行是 DSP 增强配置 key=value，独立于 EQ 总开关。
func (e *EQStore) writeCSVLocked() {
	bands := e.bandsLocked()
	if e.data.Disabled {
		bands = EQPresets[0].Bands
	}
	parts := make([]string, 10)
	for i, v := range bands {
		parts[i] = strconv.FormatFloat(v, 'f', 1, 64)
	}
	d := e.data.DSP
	line2 := fmt.Sprintf("preamp=%.1f;bass=%.1f;bassf=%.0f;width=%.0f;out=%.1f",
		d.Preamp, d.Bass, d.BassFreq, d.Width, d.Out)
	_ = os.WriteFile(e.csvPath, []byte(strings.Join(parts, ",")+"\n"+line2+"\n"), 0o644)
}

func presetBands(id string) (EQBands, bool) {
	for _, p := range EQPresets {
		if p.ID == id {
			return p.Bands, true
		}
	}
	return EQBands{}, false
}

// Current 返回当前真正生效的十段增益（EQ 关闭时是十段 0dB）。
func (e *EQStore) Current() EQBands {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.data.Disabled {
		return EQPresets[0].Bands
	}
	return e.bandsLocked()
}

func (e *EQStore) snapshot() map[string]any {
	e.mu.Lock()
	defer e.mu.Unlock()
	// 不调用 Current()：它也会加锁，Go 的 Mutex 不可重入。
	return map[string]any{
		"ok": true, "preset": e.data.Preset, "bands": e.bandsLocked(),
		"custom": e.data.Custom, "presets": EQPresets,
		"enabled": !e.data.Disabled,
		"dsp":     e.data.DSP,
	}
}

func (e *EQStore) setPreset(id string) bool {
	if _, ok := presetBands(id); !ok && id != "custom" {
		return false
	}
	e.mu.Lock()
	e.data.Preset = id
	e.data.Disabled = false // 选预设即视为要在听 EQ
	e.mu.Unlock()
	e.flush()
	return true
}

func (e *EQStore) setCustom(b EQBands) {
	e.mu.Lock()
	e.data.Custom = b
	e.data.Preset = "custom"
	e.data.Disabled = false // 拖滑块即视为要在听 EQ
	e.mu.Unlock()
	e.flush()
}

// setEnabled 只切开关，不动曲线：A/B 对比音色时不用来回选预设。
func (e *EQStore) setEnabled(on bool) {
	e.mu.Lock()
	e.data.Disabled = !on
	e.mu.Unlock()
	e.flush()
}

// dspPatch 允许只提交被拖动的那一个模块，其余保持原值。
type dspPatch struct {
	Preamp   *float64 `json:"preamp"`
	Bass     *float64 `json:"bass"`
	BassFreq *float64 `json:"bassfreq"`
	Width    *float64 `json:"width"`
	Out      *float64 `json:"out"`
}

// setDSP 校验范围（越界直接拒绝，不悄悄截断）并写入 eq.json / eq.txt。
func (e *EQStore) setDSP(p dspPatch) error {
	if p.Preamp != nil && (*p.Preamp < -12 || *p.Preamp > 12) {
		return fmt.Errorf("preamp 需在 -12~+12 dB 之间")
	}
	if p.Bass != nil && (*p.Bass < 0 || *p.Bass > 12) {
		return fmt.Errorf("bass 需在 0~+12 dB 之间")
	}
	if p.BassFreq != nil && (*p.BassFreq < 60 || *p.BassFreq > 200) {
		return fmt.Errorf("bassfreq 需在 60~200 Hz 之间")
	}
	if p.Width != nil && (*p.Width < 50 || *p.Width > 200) {
		return fmt.Errorf("width 需在 50~200%% 之间")
	}
	if p.Out != nil && (*p.Out < -12 || *p.Out > 12) {
		return fmt.Errorf("out 需在 -12~+12 dB 之间")
	}
	round1 := func(v float64) float64 { return math.Round(v*10) / 10 }
	e.mu.Lock()
	if p.Preamp != nil {
		e.data.DSP.Preamp = round1(*p.Preamp)
	}
	if p.Bass != nil {
		e.data.DSP.Bass = round1(*p.Bass)
	}
	if p.BassFreq != nil {
		e.data.DSP.BassFreq = math.Round(*p.BassFreq)
	}
	if p.Width != nil {
		e.data.DSP.Width = math.Round(*p.Width)
	}
	if p.Out != nil {
		e.data.DSP.Out = round1(*p.Out)
	}
	e.mu.Unlock()
	e.flush()
	return nil
}

func (e *EQStore) flush() {
	e.mu.Lock()
	b, _ := json.MarshalIndent(e.data, "", "  ")
	_ = os.WriteFile(e.jsonPath, b, 0o644)
	e.writeCSVLocked()
	e.mu.Unlock()
}

func parseBands(v any) (EQBands, bool) {
	var b EQBands
	arr, ok := v.([]any)
	if !ok || len(arr) != 10 {
		return b, false
	}
	for i, raw := range arr {
		f, ok := raw.(float64)
		if !ok || f < -24 || f > 12 {
			return b, false
		}
		b[i] = f
	}
	return b, true
}

func (p *Player) registerEQ(m *http.ServeMux) {
	m.HandleFunc("GET /api/music/eq", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, p.eq.snapshot())
	})
	m.HandleFunc("POST /api/music/eq", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Preset  string    `json:"preset"`
			Bands   any       `json:"bands"`
			Enabled *bool     `json:"enabled"`
			DSP     *dspPatch `json:"dsp"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			writeJSON(w, map[string]any{"ok": false, "error": "JSON 解析失败"})
			return
		}
		changed := false
		if body.Bands != nil {
			b, ok := parseBands(body.Bands)
			if !ok {
				writeJSON(w, map[string]any{"ok": false, "error": "bands 必须是 10 个 -24~12 的数字"})
				return
			}
			p.eq.setCustom(b)
			changed = true
		} else if body.Preset != "" {
			if !p.eq.setPreset(body.Preset) {
				writeJSON(w, map[string]any{"ok": false, "error": "未知预设"})
				return
			}
			changed = true
		}
		// enabled 放在最后：同时带 preset 时以「选预设并开启」为准
		if body.Enabled != nil {
			p.eq.setEnabled(*body.Enabled)
			changed = true
		}
		// r60：DSP 增强参数可单独提交（可与 preset/bands 同批）
		if body.DSP != nil {
			if err := p.eq.setDSP(*body.DSP); err != nil {
				writeJSON(w, map[string]any{"ok": false, "error": err.Error()})
				return
			}
			changed = true
		}
		if !changed {
			writeJSON(w, map[string]any{"ok": false, "error": "缺少 preset / bands / enabled / dsp"})
			return
		}
		writeJSON(w, p.eq.snapshot())
	})
}
