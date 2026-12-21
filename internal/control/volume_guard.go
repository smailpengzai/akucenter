package control

import (
	"os"
	"strconv"
	"sync"
)

// DefaultPlayVolume 是功放被静音（0 档）时，开播前恢复到的默认档位。
// 0~63 里的 40 ≈ 63%，也就是厂商 aku_volum 取消静音时用的那个值。
const DefaultPlayVolume = 40

// MinAudibleVolume 是「真的听得见」的下限。r34 现场 2/63（约 -61dB）
// 时识别和回答都正常、只是耳朵听不见；按键抖动把音量扫到 14~16 档
// 时人也会觉得「一点声音都没有」。恢复时若上次档位低于它，直接用默认档。
const MinAudibleVolume = 20

// VolumeGuard 记住最近一次非 0 的功放档位，在「马上要出声」的动作前
// 把误静音顶回来。
//
// 现场（M23-r49）：厂商 /usr/bin/aku_volum 的电源键短按会直接
// `amixer set 'Power Amplifier' 0`（-99999.99dB）。这时候音乐播放器
// 一切正常 —— /api/music/status playing=True、PCM state=RUNNING、
// hw_ptr 一直往前走 —— 但喇叭一个字都不出，看起来就像「播放器坏了」。
// 点歌 / 切歌本身就是「我要听声音」的明确意图，所以在开播前检查一次。
//
// 只在开播那一瞬间生效：用户播完之后再按静音键不会被顶回来。
// AKU_PLAY_VOLUME_GUARD=0 可整体关闭，AKU_PLAY_MIN_VOLUME 可改默认档位。
type VolumeGuard struct {
	mu       sync.Mutex
	lastGood int

	get     func() (int, error)
	set     func(int) error
	min     int
	enabled bool
}

func NewVolumeGuard() *VolumeGuard {
	g := &VolumeGuard{
		get:     GetVolume,
		set:     SetVolume,
		min:     DefaultPlayVolume,
		enabled: os.Getenv("AKU_PLAY_VOLUME_GUARD") != "0",
	}
	if v, err := strconv.Atoi(os.Getenv("AKU_PLAY_MIN_VOLUME")); err == nil && v > 0 && v <= 63 {
		g.min = v
	}
	return g
}

// Ensure 返回 (原档位, 恢复后档位, 是否改过, 错误)。
// 读 amixer 失败时不阻断播放，交给调用方决定（音量守卫是兜底，不是前置条件）。
func (g *VolumeGuard) Ensure() (int, int, bool, error) {
	if !g.enabled {
		return 0, 0, false, nil
	}
	cur, err := g.get()
	if err != nil {
		return 0, 0, false, err
	}
	if cur > 0 {
		g.mu.Lock()
		g.lastGood = cur // 记住用户自己调到的档位，下次误静音照它恢复
		g.mu.Unlock()
		return cur, cur, false, nil
	}

	g.mu.Lock()
	last := g.lastGood
	g.mu.Unlock()
	to := restoreVolume(last, g.min)
	if to <= 0 {
		return cur, cur, false, nil
	}
	if err := g.set(to); err != nil {
		return cur, cur, false, err
	}
	g.mu.Lock()
	g.lastGood = to
	g.mu.Unlock()
	return cur, to, true, nil
}

// restoreVolume：优先恢复用户上次的可听档位；上次档位太低（或者本来就是
// 0）就退回默认档，免得「自愈完还是听不见」。抽成纯函数方便单测。
func restoreVolume(last, min int) int {
	if last >= MinAudibleVolume {
		return last
	}
	return min
}
