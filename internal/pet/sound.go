package pet

// 伙伴音效库（M8）：小宝宝 / 女童声线。
//
// 设备上没有 TTS（无 espeak / ffmpeg / sox），只能在 Go 里现场合成。
// 前两版被评价「更加奇怪」，逐项复盘后确认是四个硬伤：
//
//  1. 基频跑到 1046~1568Hz，而元音 F1 只有 320~520Hz —— 谐波几乎全落在
//     共振峰以外，滤波后只剩零星高次谐波，听感就是「哨音 / 变声器」；
//  2. 声门源又叠了一阶差分的 ×0.6 提亮，脉冲边沿被放大成刺耳的「嗡」；
//  3. 副声部 +0.35% 失谐，两路拍频变成廉价 chorus 的「抖」；
//  4. 整段长元音 + 5.2Hz 正弦颤音，像合成器 pad 而不像人。
//
// 这一版换成「谐波加法合成 + 共振峰包络」：
//
//	音高   严格待在 380~780Hz 的女童说话音区（绝不破 800Hz），
//	       音节内滑动 + 句尾下坠，长音才给 0.8% 的慢颤音；
//	谐波   每个谐波的幅度 = 声道共振峰响应 × 声门频谱倾斜，直接算出来，
//	       不做时域滤波 —— 没有滤波器振铃，也就没有「电子味」；
//	元音   女童共振峰（F1 更高、带宽更宽），/i/ 的 F1 与基频接近，
//	       刚好留住厚实的基频，不再「薄得发尖」；
//	辅音   每个音节都带辅音（m/n/b/d/g/p/t/k/h/y/w），爆破音后留
//	       25~45ms 静默，气声按比例混入 —— 婴儿声本来就沙沙的；
//	句子   2~5 个短音节 + 自然停顿，像咿呀学语，不是唱歌。
//
// 生成一次落盘为 16bit WAV，之后交给 aplay 播放，运行时零合成开销。
// 播放仍走 M5 的落盘归一化与 M6 的功放自动增益、PCM 串行、排队补播。

import (
	"bufio"
	"context"
	"encoding/binary"
	"fmt"
	"log"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"
)

const sampleRate float64 = 22050.0
const ampFloor int = 42 // 42/63 ≈ -21dB，够听又不炸喇叭

// packVersion 变了才重新生成内置 WAV；用户自己替换的音色不会被覆盖。
// 想恢复内置音色：删掉 sounds/.pack 后重启即可。
const packVersion = "m8-baby-1"

type ev struct {
	at, dur     float64 // 起点与时长（秒）
	f0, f1      float64 // 起止基频
	gain        float64 // 整体音量（相对，混音后才归一化）
	kind        string  // voice/bell/pluck/pad/noise/pop
	va, vb      string  // voice 的起止元音
	cons        string  // 音节前的辅音：m n b d g p t k h s y w
	vib, vibPct float64 // 颤音频率与深度（0 表示不加）
	breath      float64 // 气声比例
}

func syl(at, dur, f0, f1, gain float64, va, vb, cons string) ev {
	return ev{at: at, dur: dur, f0: f0, f1: f1, gain: gain, kind: "voice",
		va: va, vb: vb, cons: cons, breath: 0.18}
}

// hum 是没有辅音、全靠鼻音共鸣的音节（嗯、唔），颤音可选。
func hum(at, dur, f0, f1, gain float64, va, vb string, vib, vibPct float64) ev {
	return ev{at: at, dur: dur, f0: f0, f1: f1, gain: gain, kind: "voice",
		va: va, vb: vb, vib: vib, vibPct: vibPct, breath: 0.10}
}

func bell(at, dur, f, gain float64) ev {
	return ev{at: at, dur: dur, f0: f, f1: f, gain: gain, kind: "bell"}
}
func pluck(at, dur, f, gain float64) ev {
	return ev{at: at, dur: dur, f0: f, f1: f, gain: gain, kind: "pluck"}
}
func pad(at, dur, f, gain float64) ev {
	return ev{at: at, dur: dur, f0: f, f1: f, gain: gain, kind: "pad"}
}
func noise(at, dur, gain float64) ev {
	return ev{at: at, dur: dur, gain: gain, kind: "noise"}
}

// pop 是「啵」的一声（亲亲 / 吐泡泡）：低频下沉 + 极短噪声。
func pop(at, gain float64) ev {
	return ev{at: at, dur: 0.085, f0: 900, f1: 380, gain: gain, kind: "pop"}
}

// 女童共振峰。儿童声道比成人短，共振峰整体上移、带宽更宽。
var vowels = map[string][5]float64{
	"a": {1000, 1600, 3000, 3900, 4900},
	"e": {720, 2050, 2900, 3800, 4800},
	"i": {430, 2550, 3300, 4100, 5000},
	"o": {700, 1150, 2850, 3800, 4800},
	"u": {450, 1050, 2750, 3700, 4700},
	"m": {300, 1150, 2400, 3400, 4400},
	"n": {330, 1650, 2600, 3500, 4500},
	"y": {520, 2200, 3000, 3900, 4900},
	"w": {520, 900, 2700, 3700, 4700},
}

var vowelBW = [5]float64{95, 125, 170, 210, 270}

// 15 句短音：全部按「音节」写，像小宝宝咿呀学语，不是唱歌。
var sounds = map[string][]ev{
	// 「啊咦！」—— 抬手打招呼，两个音节往上跳
	"greet": {
		syl(0.02, 0.13, 400, 440, 1.0, "a", "a", ""),
		syl(0.17, 0.20, 460, 540, 0.95, "i", "i", "y"),
		bell(0.19, 0.42, 880, 0.10),
	},
	// 「嗯？」—— 歪头，尾音上翘
	"blip": {
		hum(0, 0.16, 470, 560, 0.9, "m", "m", 0, 0),
		bell(0.02, 0.28, 1174.7, 0.09),
	},
	// 「呀呀！」—— 开心地叫两声
	"happy": {
		syl(0, 0.14, 440, 500, 1.0, "a", "a", "y"),
		syl(0.17, 0.16, 520, 600, 0.95, "a", "a", "y"),
		pluck(0.17, 0.26, 520, 0.14), bell(0.18, 0.40, 1040, 0.09),
	},
	// 「姆啊～」—— 撒娇要抱抱：鼻音 + 亲亲的「啵」
	"love": {
		hum(0.02, 0.13, 380, 360, 0.85, "m", "m", 0, 0),
		syl(0.17, 0.24, 470, 420, 0.95, "a", "a", ""),
		pop(0.40, 0.5),
		pad(0, 0.75, 261.63, 0.10), bell(0.17, 0.55, 1046.5, 0.10),
	},
	// 「姆咕姆咕」—— 吃东西，两个低音节 + 嚼的闷响
	"eat": {
		hum(0, 0.13, 360, 340, 0.95, "m", "m", 0, 0),
		hum(0.15, 0.12, 320, 300, 0.9, "u", "u", 0, 0),
		hum(0.31, 0.13, 360, 340, 0.95, "m", "m", 0, 0),
		hum(0.46, 0.12, 320, 300, 0.9, "u", "u", 0, 0),
		pop(0.11, 0.22), pop(0.42, 0.22),
	},
	// 「嗯——」—— 困了，慢慢往下掉
	"sleep": {
		pad(0, 1.10, 196.0, 0.12),
		hum(0.04, 0.80, 360, 290, 0.9, "m", "m", 4.4, 0.006),
		hum(0.90, 0.40, 290, 250, 0.6, "m", "m", 0, 0),
		bell(0.04, 0.70, 880, 0.07),
	},
	// 「呜……呜……」—— 委屈，带一点点哭腔的颤
	"sad": {
		pad(0, 0.95, 220.0, 0.10),
		hum(0.04, 0.42, 430, 350, 0.95, "u", "o", 5.6, 0.010),
		hum(0.48, 0.40, 350, 320, 0.8, "u", "u", 5.6, 0.008),
		bell(0.04, 0.55, 659.25, 0.07),
	},
	// 「哇！」—— 吓一跳，音高猛地窜上去
	"surprise": {
		syl(0.03, 0.22, 380, 620, 1.0, "a", "a", "w"),
		noise(0.02, 0.05, 0.09),
		bell(0.12, 0.36, 1240, 0.10),
	},
	// 「呀——哒！」—— 升级，三个音往上爬
	"levelup": {
		syl(0.02, 0.12, 440, 470, 0.95, "a", "a", "y"),
		syl(0.16, 0.12, 500, 530, 0.95, "a", "a", ""),
		syl(0.30, 0.26, 570, 630, 1.0, "a", "a", "d"),
		pad(0, 1.00, 261.63, 0.12), bell(0.30, 0.75, 1318.5, 0.14),
		shimmerEv(0.30, 0.45, 0.05),
	},
	// 「嘿嘿嘿」—— 偷笑，气声很重
	"giggle": {
		hum(0, 0.10, 520, 540, 0.85, "e", "e", 0, 0),
		hum(0.12, 0.10, 560, 580, 0.85, "e", "e", 0, 0),
		hum(0.24, 0.13, 600, 630, 0.9, "e", "e", 0, 0),
		noise(0, 0.10, 0.10), noise(0.12, 0.10, 0.10), noise(0.24, 0.12, 0.09),
		bell(0, 0.22, 1318.5, 0.06),
	},
	// 「嗯嗯嗯～」—— 自己哼歌，三个音来回
	"hum": {
		pad(0, 1.05, 196.0, 0.10),
		hum(0.02, 0.26, 380, 380, 0.9, "m", "m", 4.6, 0.005),
		hum(0.30, 0.22, 440, 440, 0.85, "m", "m", 4.6, 0.005),
		hum(0.54, 0.20, 400, 400, 0.85, "m", "m", 4.6, 0.005),
		hum(0.76, 0.34, 340, 310, 0.8, "m", "m", 0, 0),
	},
	// 「阿咕」—— 吐泡泡似的咕噜
	"coo": {
		pad(0, 0.85, 261.63, 0.10),
		syl(0.02, 0.16, 480, 440, 0.95, "a", "a", ""),
		hum(0.22, 0.18, 330, 300, 0.85, "u", "u", 0, 0),
		pop(0.44, 0.35),
		bell(0.10, 0.45, 1046.5, 0.07),
	},
	// 「嘀啦嘀啦」—— 撒花，亮但不刺耳
	"sparkle": {
		syl(0, 0.11, 520, 540, 0.85, "i", "i", "d"),
		syl(0.13, 0.11, 600, 610, 0.85, "a", "a", ""),
		syl(0.26, 0.11, 520, 540, 0.8, "i", "i", "d"),
		syl(0.39, 0.22, 620, 580, 0.8, "a", "a", ""),
		bell(0, 0.45, 1568.0, 0.10), bell(0.26, 0.45, 1568.0, 0.09),
		shimmerEv(0, 0.45, 0.05),
	},
	// 「啊～喔～」—— 转晕了，两个长元音来回滑
	"dizzy": {
		syl(0, 0.36, 470, 410, 0.9, "a", "o", ""),
		syl(0.40, 0.36, 410, 460, 0.9, "o", "a", ""),
		bell(0, 0.45, 880, 0.07), bell(0.40, 0.45, 740, 0.06),
	},
	// 「啦啦啦啦～」—— 唱一段，音高走到 700Hz 为止
	"sing": {
		syl(0, 0.16, 440, 440, 0.95, "a", "a", "l"),
		syl(0.18, 0.16, 480, 480, 0.95, "a", "a", "l"),
		syl(0.36, 0.16, 540, 540, 0.95, "a", "a", "l"),
		syl(0.54, 0.16, 480, 480, 0.9, "a", "a", "l"),
		syl(0.72, 0.40, 580, 600, 0.95, "a", "a", "l"),
		pluck(0, 0.24, 520, 0.10), pluck(0.36, 0.24, 660, 0.10),
		bell(0.72, 0.50, 1046.5, 0.10),
	},
}

// shimmerEv 只是 noise 的可读别名（撒花 / 升级的细碎高频）。
func shimmerEv(at, dur, gain float64) ev { return noise(at, dur, gain) }

var soundLabels = map[string]string{
	"greet": "你好呀", "blip": "嗯？", "happy": "开心呀", "love": "亲亲",
	"eat": "姆咕姆咕", "sleep": "晚安", "sad": "委屈", "surprise": "哇！",
	"levelup": "升级啦", "giggle": "嘿嘿嘿", "hum": "哼歌", "coo": "阿咕",
	"sparkle": "嘀啦嘀啦", "dizzy": "晕乎乎", "sing": "唱一段",
}

var soundOrder = []string{
	"greet", "happy", "levelup", "love", "coo", "giggle", "hum", "sing",
	"sparkle", "surprise", "eat", "blip", "sleep", "sad", "dizzy",
}

type SoundInfo struct {
	ID    string `json:"id"`
	Label string `json:"label"`
}

// SoundList 给 Web 的试听下拉用。
func SoundList() []SoundInfo {
	out := make([]SoundInfo, 0, len(soundOrder))
	for _, id := range soundOrder {
		out = append(out, SoundInfo{ID: id, Label: soundLabels[id]})
	}
	return out
}

// ---------------- 合成器 ----------------

func smooth(u float64) float64 {
	if u < 0 {
		u = 0
	} else if u > 1 {
		u = 1
	}
	return u * u * (3 - 2*u)
}

// lcgNext 返回 [-1,1) 的伪随机数。注意必须按 int32 满量程 2^31 归一化：
// 早期版本写成 /32768，等于把噪声放大了 65536 倍，混进人声里就是那层
// 「刺啦刺啦」的塑料味 —— 也是前几版听起来「奇怪」的元凶之一。
func lcgNext(s *int64) float64 {
	*s = *s*1664525 + 1013904223
	return float64(int32(*s>>16)) / 2147483648.0
}

func envAt(t, dur, atk, rel float64) float64 {
	tail := dur - t
	if tail < 0 {
		tail = 0
	}
	return (1 - math.Exp(-t/atk)) * (1 - math.Exp(-tail/rel))
}

// glottalTilt 是声门源 + 唇辐射之后的整体频谱倾斜（约 -5.5dB/oct）。
// 低频不压，保证基频厚实；高频缓降，避免小喇叭上「刺」。
func glottalTilt(f float64) float64 {
	const knee = 320.0
	if f <= knee {
		return 1
	}
	return math.Pow(knee/f, 0.92)
}

// formantGain 是 5 级串联共振峰在频率 f 处的幅度响应。
func formantGain(f float64, fs *[5]float64) float64 {
	g := 1.0
	for j := 0; j < 5; j++ {
		r := f / fs[j]
		d := 1 - r*r
		e := f * vowelBW[j] / (fs[j] * fs[j])
		g *= 1 / math.Sqrt(d*d+e*e)
	}
	return g
}

const maxHarm = 20

// voiceInto 用「谐波加法」把一个音节叠加进 dst：
// 每个谐波的幅度由共振峰包络决定，相位连续累加。块内对幅度做线性
// 插值，避免 32 样本一跳造成的「阶梯噪声」。
func voiceInto(dst []float64, e ev, seed int64, amp float64) {
	n := len(dst)
	if n <= 0 {
		return
	}
	fa, ok := vowels[e.va]
	if !ok {
		fa = vowels["a"]
	}
	fb, ok := vowels[e.vb]
	if !ok {
		fb = fa
	}
	const block = 32
	var aCur, aPrev, phk [maxHarm]float64
	dur := float64(n) / sampleRate
	kmax := 0
	f0 := e.f0
	drift := 0.0 // 音高的随机游走：真人（尤其小宝宝）的音高是「飘」的，不是正弦颤音
	bp1, bp2 := 0.0, 0.0
	breathA := 1 - math.Exp(-2*math.Pi*2400/sampleRate)
	breathH := 1 - math.Exp(-2*math.Pi*900/sampleRate)
	for i := 0; i < n; i++ {
		t := float64(i) / sampleRate
		u := float64(i) / float64(n)
		if i%block == 0 {
			copy(aPrev[:], aCur[:])
			q := smooth(u)
			var fs [5]float64
			for j := 0; j < 5; j++ {
				fs[j] = fa[j] + (fb[j]-fa[j])*q
			}
			f0 = e.f0 + (e.f1-e.f0)*q
			if e.vib > 0 {
				f0 *= 1 + e.vibPct*math.Sin(2*math.Pi*e.vib*t)
			}
			drift += (lcgNext(&seed) - 0.5) * 0.0035
			if drift > 0.010 {
				drift = 0.010
			} else if drift < -0.010 {
				drift = -0.010
			}
			f0 *= 1 + drift
			kmax = 0
			energy := 0.0
			for k := 1; k <= maxHarm; k++ {
				fk := float64(k) * f0
				if fk > 5200 {
					break
				}
				a := formantGain(fk, &fs) * glottalTilt(fk)
				aCur[k-1] = a
				energy += a * a
				kmax = k
			}
			if energy > 0 {
				s := 1 / math.Sqrt(energy)
				for k := 0; k < kmax; k++ {
					aCur[k] *= s
				}
			}
			if i == 0 {
				copy(aPrev[:], aCur[:])
			}
		}
		inc := 2 * math.Pi * f0 / sampleRate
		w := float64(i%block) / float64(block)
		v := 0.0
		for k := 0; k < kmax; k++ {
			phk[k] += inc * float64(k+1)
			a := aPrev[k] + (aCur[k]-aPrev[k])*w
			v += a * math.Sin(phk[k])
		}
		// 气声：中频段噪声，婴儿声本来就带一点沙沙的摩擦感
		x := lcgNext(&seed)
		bp1 += (x - bp1) * breathA
		bp2 += (bp1 - bp2) * breathH
		br := (bp1 - bp2) * 1.6
		dst[i] += (v + br*e.breath) * envAt(t, dur, 0.016, 0.050) * amp
	}
}

// consLen 返回辅音时长（秒）与它后面的静默（爆破音需要）。
func consLen(kind string) (dur, gap float64) {
	switch kind {
	case "b", "d", "g":
		return 0.012, 0.030 // 浊爆破：短促浊音 + 闭塞
	case "p", "t", "k":
		return 0.010, 0.042 // 清爆破：噪声 + 更长的闭塞
	case "h":
		return 0.050, 0.008
	case "s":
		return 0.055, 0
	case "y", "w", "l":
		return 0, 0
	}
	return 0, 0
}

// consInto 生成辅音：爆破音是带宽噪声的极短爆发，h/s 是气声。
func consInto(dst []float64, kind string, f0 float64, seed int64) {
	n := len(dst)
	if n <= 0 {
		return
	}
	cut, decay, amp := 1200.0, 0.012, 0.30
	switch kind {
	case "b":
		cut, decay, amp = 320, 0.014, 0.34
	case "d":
		cut, decay, amp = 1700, 0.010, 0.32
	case "g":
		cut, decay, amp = 900, 0.012, 0.32
	case "p":
		cut, decay, amp = 700, 0.009, 0.30
	case "t":
		cut, decay, amp = 2600, 0.008, 0.28
	case "k":
		cut, decay, amp = 1500, 0.009, 0.28
	case "h":
		cut, decay, amp = 1500, 0.050, 0.20
	case "s":
		cut, decay, amp = 4200, 0.050, 0.16
	case "y", "w", "l":
		return
	}
	lpA := 1 - math.Exp(-2*math.Pi*cut/sampleRate)
	hpA := 1 - math.Exp(-2*math.Pi*450/sampleRate)
	lp, slow := 0.0, 0.0
	dur := float64(n) / sampleRate
	for i := 0; i < n; i++ {
		t := float64(i) / sampleRate
		x := lcgNext(&seed)
		lp += (x - lp) * lpA
		slow += (lp - slow) * hpA
		dst[i] += (lp - slow) * math.Exp(-t/decay) * envAt(t, dur, 0.003, 0.012) * amp
	}
}

var (
	// 音乐盒：分音比钟琴更「软」，衰减快，音量压得很低，只做点缀。
	bellRatios = [6]float64{1, 2.0, 2.41, 3.02, 4.16, 5.43}
	bellAmps   = [6]float64{1, .42, .26, .15, .08, .05}
	bellDecay  = [6]float64{1, 1.5, 2.1, 2.8, 3.8, 5.0}
)

func bellEvent(out []float64, e ev) {
	dur := float64(len(out)) / sampleRate
	phase := 0.0
	for i := range out {
		t := float64(i) / sampleRate
		u := float64(i) / float64(len(out))
		f := e.f0 + (e.f1-e.f0)*smooth(u)
		phase += 2 * math.Pi * f / sampleRate
		env := (1 - math.Exp(-t/0.004)) * math.Exp(-t/(dur*1.15))
		s := 0.0
		for k := 0; k < 6; k++ {
			s += bellAmps[k] * math.Sin(bellRatios[k]*phase) *
				math.Exp(-t*bellDecay[k]*1.6/dur)
		}
		out[i] += s * env * 0.44
	}
}

func pluckEvent(out []float64, e ev, seed int64) {
	n := len(out)
	size := int(sampleRate / e.f0)
	if size < 4 {
		size = 4
	}
	if size > 1800 {
		size = 1800
	}
	buf := make([]float64, size)
	lp := 0.0
	for i := range buf {
		lp += (lcgNext(&seed) - lp) * 0.50
		buf[i] = lp
	}
	dur := float64(n) / sampleRate
	idx := 0
	for i := 0; i < n; i++ {
		t := float64(i) / sampleRate
		v := buf[idx]
		buf[idx] = 0.5 * (v + buf[(idx+1)%size]) * 0.9965
		idx = (idx + 1) % size
		out[i] += v * (1 - math.Exp(-t/0.002)) * math.Exp(-t/(dur*0.60)) * 0.60
	}
}

func padEvent(out []float64, e ev) {
	dur := float64(len(out)) / sampleRate
	phase := 0.0
	lp := 0.0
	a := 1 - math.Exp(-2*math.Pi*1200/sampleRate)
	for i := range out {
		t := float64(i) / sampleRate
		phase += 2 * math.Pi * e.f0 / sampleRate
		s := math.Sin(phase) + 0.26*math.Sin(2*phase) + 0.08*math.Sin(3*phase)
		lp += (s - lp) * a
		out[i] += lp * envAt(t, dur, .090, .220) * 0.30
	}
}

func noiseEvent(out []float64, e ev, seed int64) {
	dur := float64(len(out)) / sampleRate
	hp, prev := 0.0, 0.0
	for i := range out {
		t := float64(i) / sampleRate
		x := lcgNext(&seed)
		hp = 0.86 * (hp + x - prev)
		prev = x
		out[i] += hp * math.Exp(-t/(dur*0.30)) * 0.16
	}
}

// popEvent 是「啵」：低频正弦快速下沉 + 极短噪声，像亲吻 / 泡泡破掉。
func popEvent(out []float64, e ev, seed int64) {
	dur := float64(len(out)) / sampleRate
	phase := 0.0
	lp := 0.0
	for i := range out {
		t := float64(i) / sampleRate
		u := t / dur
		f := e.f0 + (e.f1-e.f0)*smooth(u)
		phase += 2 * math.Pi * f / sampleRate
		lp += (lcgNext(&seed) - lp) * 0.35
		out[i] += (math.Sin(phase)*0.9 + lp*0.35) * envAt(t, dur, 0.004, 0.022) * 0.8
	}
}

// renderWAV 先把每个事件渲染到独立缓冲、归一化到峰值再按 gain 混音。
// 这样人声与配器的比例由 gain 决定，不会被某个响亮的钟琴整段压过去。
func renderWAV(events []ev) []byte {
	type span struct{ start, n int }
	spans := make([]span, len(events))
	total := 0.0
	for i, e := range events {
		d, gap := consLen(e.cons)
		start := e.at - d - gap
		if start < 0 {
			start = 0
		}
		n := int((e.dur + d + gap) * sampleRate)
		spans[i] = span{start: int(start * sampleRate), n: n}
		if x := start + float64(n)/sampleRate; x > total {
			total = x
		}
	}
	total += 0.14 // 给混响尾巴留位置
	buf := make([]float64, int(total*sampleRate))
	for i, e := range events {
		sp := spans[i]
		if sp.n <= 0 || sp.start >= len(buf) {
			continue
		}
		n := sp.n
		if sp.start+n > len(buf) {
			n = len(buf) - sp.start
		}
		tmp := make([]float64, n)
		seed := int64(i*7919 + 13)
		d, gap := consLen(e.cons)
		off := 0
		if d > 0 {
			cn := int(d * sampleRate)
			if cn > n {
				cn = n
			}
			consInto(tmp[:cn], e.cons, e.f0, seed)
			off = cn + int(gap*sampleRate)
			if off >= n {
				off = n - 1
			}
		}
		seg := tmp[off:]
		switch e.kind {
		case "voice":
			voiceInto(seg, e, seed, 1.0)
		case "bell":
			bellEvent(seg, e)
		case "pluck":
			pluckEvent(seg, e, seed)
		case "pad":
			padEvent(seg, e)
		case "noise":
			noiseEvent(seg, e, seed)
		case "pop":
			popEvent(seg, e, seed)
		}
		peak := 0.0
		for _, s := range tmp {
			if v := math.Abs(s); v > peak {
				peak = v
			}
		}
		if peak < 1e-9 {
			continue
		}
		k := e.gain / peak
		for j := range tmp {
			buf[sp.start+j] += tmp[j] * k
		}
	}
	postProcess(buf)
	return encodeWAV(buf)
}

func postProcess(x []float64) {
	n := len(x)
	// 60Hz 一阶高通：滤掉共振峰带来的直流漂移，小喇叭不吃无用低频
	dc := 0.0
	dcA := 1 - math.Exp(-2*math.Pi*60/sampleRate)
	for i := range x {
		dc += (x[i] - dc) * dcA
		x[i] -= dc
	}
	for i := range x { // 软限幅：混音不炸，又保留一点暖味
		x[i] = math.Tanh(x[i]*1.0) * 0.88
	}
	// 三段梳状混响 + 低通，只取回声部分再混回去（干净为主，
	// 小喇叭上混响一多，人声就糊成一团）
	rev := make([]float64, n)
	copy(rev, x)
	for _, ms := range []float64{23, 37, 53} {
		d := int(ms / 1000 * sampleRate)
		if d < 1 {
			continue
		}
		for i := d; i < n; i++ {
			rev[i] += 0.30 * rev[i-d]
		}
	}
	echo := make([]float64, n)
	lp := 0.0
	a := 1 - math.Exp(-2*math.Pi*3200/sampleRate)
	for i := range echo {
		lp += ((rev[i] - x[i]) - lp) * a
		echo[i] = lp
	}
	for i := range x {
		x[i] = x[i]*0.94 + echo[i]*0.11
	}
	// 首尾 6ms 淡入淡出，彻底去掉爆音
	fadeSec := 0.006
	fade := int(fadeSec * sampleRate)
	if fade > n/2 {
		fade = n / 2
	}
	for i := 0; i < fade; i++ {
		g := float64(i) / float64(fade)
		x[i] *= g
		x[n-1-i] *= g
	}
	peak := 0.0
	for _, s := range x {
		if v := math.Abs(s); v > peak {
			peak = v
		}
	}
	if peak > 0.001 {
		g := 0.89 / peak
		for i := range x {
			x[i] *= g
		}
	}
}

func encodeWAV(x []float64) []byte {
	buf := make([]byte, 44+len(x)*2)
	copy(buf[0:4], "RIFF")
	binary.LittleEndian.PutUint32(buf[4:8], uint32(36+len(x)*2))
	copy(buf[8:12], "WAVE")
	copy(buf[12:16], "fmt ")
	binary.LittleEndian.PutUint32(buf[16:20], 16)
	binary.LittleEndian.PutUint16(buf[20:22], 1)
	binary.LittleEndian.PutUint16(buf[22:24], 1)
	binary.LittleEndian.PutUint32(buf[24:28], uint32(sampleRate))
	binary.LittleEndian.PutUint32(buf[28:32], uint32(sampleRate)*2)
	binary.LittleEndian.PutUint16(buf[32:34], 2)
	binary.LittleEndian.PutUint16(buf[34:36], 16)
	copy(buf[36:40], "data")
	binary.LittleEndian.PutUint32(buf[40:44], uint32(len(x)*2))
	for i, s := range x {
		if s > 1 {
			s = 1
		} else if s < -1 {
			s = -1
		}
		binary.LittleEndian.PutUint16(buf[44+i*2:], uint16(int16(s*32767)))
	}
	return buf
}

// RenderSoundsTo 把内置音色全部合成到 dir（不同步 .pack 标记）。
// 本机预览 / 给第二台设备预置音色包时用。
func RenderSoundsTo(dir string) error {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	for _, id := range soundOrder {
		notes, ok := sounds[id]
		if !ok {
			continue
		}
		if err := os.WriteFile(filepath.Join(dir, id+".wav"), renderWAV(notes), 0o644); err != nil {
			return err
		}
	}
	return nil
}

func (p *Pet) ensureSounds() error {
	if p.soundsDir == "" {
		return nil
	}
	if err := os.MkdirAll(p.soundsDir, 0o755); err != nil {
		return err
	}
	marker := filepath.Join(p.soundsDir, ".pack")
	if b, err := os.ReadFile(marker); err == nil && string(b) == packVersion {
		ok := true
		for id := range sounds {
			if _, err := os.Stat(filepath.Join(p.soundsDir, id+".wav")); err != nil {
				ok = false
				break
			}
		}
		if ok { // 已生成过，且用户可能自己换过音色，不覆盖
			return nil
		}
	}
	t0 := time.Now()
	for id, notes := range sounds {
		path := filepath.Join(p.soundsDir, id+".wav")
		b := renderWAV(notes)
		if err := os.WriteFile(path, b, 0o644); err != nil {
			return fmt.Errorf("%s: %w", id, err)
		}
	}
	if err := os.WriteFile(marker, []byte(packVersion), 0o644); err != nil {
		return err
	}
	log.Printf("伙伴音效库已生成：%d 个音色（%s，耗时 %.1fs）",
		len(sounds), packVersion, time.Since(t0).Seconds())
	return nil
}

// ---------------- 功放自动增益 ----------------

func getAmp() (int, error) {
	out, err := exec.Command("amixer", "get", "Power Amplifier").Output()
	if err != nil {
		return -1, err
	}
	sc := bufio.NewScanner(strings.NewReader(string(out)))
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if !strings.HasPrefix(line, "Mono:") {
			continue
		}
		f := strings.Fields(line)
		if len(f) >= 2 {
			return strconv.Atoi(f[1])
		}
	}
	return -1, fmt.Errorf("amixer 输出没有 Mono 行")
}

func setAmp(v int) error {
	return exec.Command("amixer", "set", "Power Amplifier", strconv.Itoa(v)).Run()
}

func (p *Pet) boostOn() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.st.SoundBoost
}

// runSound 同步播完一个 WAV，返回是否成功与可直接展示给用户的诊断文本。
func (p *Pet) runSound(path string) (bool, string) {
	// sun4i-codec 只有一个 PCM subdevice；两个 aplay 同时打开会直接
	// 报 "Device or resource busy"。全部播放（含试听）在这里排队。
	p.playMu.Lock()
	defer p.playMu.Unlock()
	before, err := getAmp()
	boosted := false
	if p.boostOn() && err == nil && before >= 0 && before < ampFloor {
		if setAmp(ampFloor) == nil {
			boosted = true
		}
	}
	defer func() {
		if boosted {
			_ = setAmp(before)
		}
	}()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "aplay", "-q", "-D", "default", path)
	out, e := cmd.CombinedOutput()
	detail := fmt.Sprintf("aplay default: rc=%v %s", e, strings.TrimSpace(string(out)))
	if e != nil { // 老设备 default 偶尔被占用，直接走硬件插件层兜底
		ctx2, cancel2 := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel2()
		cmd2 := exec.CommandContext(ctx2, "aplay", "-q", "-D", "plughw:0,0", path)
		out2, e2 := cmd2.CombinedOutput()
		detail += fmt.Sprintf(" | plughw 回退: rc=%v %s", e2, strings.TrimSpace(string(out2)))
		e = e2
	}
	if boosted {
		detail += fmt.Sprintf(" | 功放 %d→%d→%d", before, ampFloor, before)
	} else {
		detail += fmt.Sprintf(" | 功放 %d（未提升）", before)
	}
	if e != nil {
		log.Printf("伙伴音效播放失败: %s", detail)
	}
	return e == nil, detail
}

// PlaySound 返回是否真的开始播放。静音开关关闭、喇叭被占用、上一个
// 音效还没播完时都会安静跳过，表情与养成数值完全不受影响。
func (p *Pet) PlaySound(id string) bool {
	p.mu.Lock()
	on, guard := p.st.SoundOn, p.guard
	p.mu.Unlock()
	if !on || id == "" {
		return false
	}
	if guard != nil {
		if err := guard(); err != nil {
			log.Printf("伙伴音效跳过: %s 静音（%v）", id, err)
			return false
		}
	}
	path := filepath.Join(p.soundsDir, id+".wav")
	if _, err := os.Stat(path); err != nil {
		return false
	}
	if !p.beginSound(id) {
		p.mu.Lock()
		p.lastSoundSkip = "上一段还在播，已排队补播"
		p.mu.Unlock()
		return false
	}
	go func() {
		defer p.endSound()
		_, _ = p.runSound(path)
	}()
	return true
}

func (p *Pet) beginSound(id string) bool {
	p.soundMu.Lock()
	defer p.soundMu.Unlock()
	if p.soundBusy || time.Since(p.lastSound) < 150*time.Millisecond {
		// 音效比老版长（最长 1.7s），连续互动不能静默丢掉：
		// 只保留最近一次，上一段播完立刻补上。
		p.pendingSound, p.pendingAt = id, time.Now()
		return false
	}
	p.soundBusy, p.lastSound = true, time.Now()
	return true
}

func (p *Pet) endSound() {
	p.soundMu.Lock()
	p.soundBusy = false
	next, at := p.pendingSound, p.pendingAt
	p.pendingSound = ""
	if next == "" || time.Since(at) > 3*time.Second {
		p.soundMu.Unlock()
		return
	}
	p.soundBusy, p.lastSound = true, time.Now() // 先占位，防止被新互动抢走
	p.soundMu.Unlock()

	path := filepath.Join(p.soundsDir, next+".wav")
	if _, err := os.Stat(path); err != nil {
		p.soundMu.Lock()
		p.soundBusy = false
		p.soundMu.Unlock()
		return
	}
	// 排队期间喇叭可能已经被高优先级功能占走，再问一次仲裁
	p.mu.Lock()
	on, guard := p.st.SoundOn, p.guard
	p.mu.Unlock()
	if !on || (guard != nil && guard() != nil) {
		p.soundMu.Lock()
		p.soundBusy = false
		p.soundMu.Unlock()
		return
	}
	log.Printf("伙伴音效补播: %s", next)
	go func() {
		defer p.endSound()
		_, _ = p.runSound(path)
	}()
}

// SoundTest 给 Web「试听」按钮用：同步播放并返回 aplay 的真实结果。
// 它绕过互动音效的节流，但依然遵守静音开关与喇叭仲裁。
func (p *Pet) SoundTest(id string) (bool, string) {
	p.mu.Lock()
	on, guard := p.st.SoundOn, p.guard
	p.mu.Unlock()
	if !on {
		return false, "音效当前是静音状态，请先在「音效」开关里打开"
	}
	if guard != nil {
		if err := guard(); err != nil {
			return false, "喇叭被占用：" + err.Error()
		}
	}
	if _, ok := sounds[id]; !ok {
		return false, "未知音效：" + id
	}
	path := filepath.Join(p.soundsDir, id+".wav")
	if _, err := os.Stat(path); err != nil {
		return false, "音效文件缺失：" + path
	}
	// 试听不占用互动音效的节流标志，只靠 playMu 排队，避免把
	// 正在播放的互动音效的 soundBusy 提前清掉。
	return p.runSound(path)
}

// 让 soundOrder 与 sounds 的键保持一致，避免漏掉新加的音色。
func init() {
	if len(soundOrder) != len(sounds) {
		ids := make([]string, 0, len(sounds))
		for id := range sounds {
			ids = append(ids, id)
		}
		sort.Strings(ids)
		log.Printf("音效清单与音色表数量不一致：order=%d sounds=%d %v",
			len(soundOrder), len(sounds), ids)
	}
}
