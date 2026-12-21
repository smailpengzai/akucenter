// Package pet 实现「养成系机器人伙伴」：状态、表情库、互动、音效与
// 老表情序列兜底。它不依赖渲染层，屏幕只读取 View 快照来画。
package pet

import (
	"encoding/json"
	"fmt"
	"image"
	"log"
	"math/rand"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

type Emote struct {
	ID    string `json:"id"`
	Label string `json:"label"`
	Level int    `json:"level"`
	Sound string `json:"sound"`
	Desc  string `json:"desc"`
}

// Library 是按等级解锁的表情库。绘制逻辑在 render/pet.go，这里只管数据。
//
// M9 扩到 60 套「日常」：从起床刷牙、喝牛奶吃面，到下雨打伞、看书拍照、
// 拆礼物充电，尽量覆盖一台桌面小机器一天里会遇到的场景。
// 门槛只留两级（Lv.1 给 40 套、Lv.2 给剩下 20 套）：等级原本的仪式感
// 交给 EXP / 亲密度，表情本身不该让用户「看不到几十套」。
// 每个 ID 在 render 里有独立的「眼型 + 嘴型 + 眉毛 + 小道具 + 粒子」组合，
// 道具不是贴图，全部用 SDF 图元现画，所以 162px 的屏上也不糊。
var Library = []Emote{
	// ---- Lv.1 见面就会（40 套）----
	{ID: "greet", Label: "打招呼", Level: 1, Sound: "greet", Desc: "见到你就挥挥手"},
	{ID: "blink", Label: "发呆", Level: 1, Sound: "blip", Desc: "什么都没想的时候"},
	{ID: "happy", Label: "开心", Level: 1, Sound: "happy", Desc: "心情很好"},
	{ID: "shy", Label: "害羞", Level: 1, Sound: "love", Desc: "被摸头会脸红"},
	{ID: "curious", Label: "好奇", Level: 1, Sound: "blip", Desc: "歪头看你"},
	{ID: "wink", Label: "眨眼放电", Level: 1, Sound: "giggle", Desc: "偷偷眨一只眼"},
	{ID: "look", Label: "东张西望", Level: 1, Sound: "blip", Desc: "眼睛滴溜溜转"},
	{ID: "hum", Label: "哼小曲", Level: 1, Sound: "hum", Desc: "心情好哼两句"},

	// ---- Lv.1 ----
	{ID: "sleepy", Label: "犯困", Level: 1, Sound: "sleep", Desc: "夜里会打哈欠"},
	{ID: "love", Label: "爱心眼", Level: 1, Sound: "love", Desc: "亲密度高时出现"},
	{ID: "eat", Label: "吃东西", Level: 1, Sound: "eat", Desc: "喂食时嚼嚼嚼"},
	{ID: "giggle", Label: "偷笑", Level: 1, Sound: "giggle", Desc: "想到开心的事"},
	{ID: "tongue", Label: "吐舌头", Level: 1, Sound: "blip", Desc: "做个鬼脸"},
	{ID: "pout", Label: "嘟嘴", Level: 1, Sound: "coo", Desc: "有点小不满"},
	{ID: "wake", Label: "起床", Level: 1, Sound: "sleep", Desc: "早上揉眼睛"},
	{ID: "brush", Label: "刷牙", Level: 1, Sound: "blip", Desc: "早上的第一件事"},

	// ---- Lv.1 ----
	{ID: "surprise", Label: "惊讶", Level: 1, Sound: "surprise", Desc: "被突然搭话"},
	{ID: "excited", Label: "星星眼", Level: 1, Sound: "happy", Desc: "玩耍时最兴奋"},
	{ID: "sad", Label: "委屈", Level: 1, Sound: "sad", Desc: "太久没理它了"},
	{ID: "think", Label: "思考", Level: 1, Sound: "blip", Desc: "认真想事情"},
	{ID: "dazzle", Label: "亮晶晶", Level: 1, Sound: "sparkle", Desc: "眼睛亮亮的"},
	{ID: "dizzy", Label: "晕乎乎", Level: 1, Sound: "dizzy", Desc: "转多了会晕"},
	{ID: "milk", Label: "喝牛奶", Level: 1, Sound: "eat", Desc: "喝完满嘴白胡子"},
	{ID: "tea", Label: "喝奶茶", Level: 1, Sound: "eat", Desc: "要加珍珠的"},

	// ---- Lv.2 ----
	{ID: "angry", Label: "生气", Level: 1, Sound: "sad", Desc: "肚子饿又没人喂"},
	{ID: "sleep", Label: "睡着", Level: 1, Sound: "sleep", Desc: "深夜自动打盹"},
	{ID: "proud", Label: "得意", Level: 1, Sound: "happy", Desc: "升级后的小骄傲"},
	{ID: "cry", Label: "掉眼泪", Level: 1, Sound: "sad", Desc: "委屈到哭"},
	{ID: "stretch", Label: "伸懒腰", Level: 1, Sound: "sleep", Desc: "久坐要活动一下"},
	{ID: "sunny", Label: "晒太阳", Level: 1, Sound: "happy", Desc: "暖洋洋的下午"},
	{ID: "rain", Label: "下雨了", Level: 1, Sound: "coo", Desc: "撑伞看雨滴"},
	{ID: "book", Label: "看书", Level: 1, Sound: "blip", Desc: "捧着书安静一会儿"},

	// ---- Lv.2 ----
	{ID: "sing", Label: "唱歌", Level: 1, Sound: "sing", Desc: "开心到唱出来"},
	{ID: "spin", Label: "转圈圈", Level: 1, Sound: "happy", Desc: "等级高了才会"},
	{ID: "levelup", Label: "升级啦", Level: 1, Sound: "levelup", Desc: "升级瞬间庆祝"},
	{ID: "dance", Label: "跳舞", Level: 1, Sound: "sing", Desc: "跟着节奏摇摆"},
	{ID: "sparkle", Label: "撒花", Level: 1, Sound: "sparkle", Desc: "满屏小星星"},
	{ID: "cool", Label: "装酷", Level: 1, Sound: "coo", Desc: "戴上小墨镜"},
	{ID: "swoon", Label: "陶醉", Level: 1, Sound: "love", Desc: "被夸得晕乎乎"},
	{ID: "bubble", Label: "泡泡梦", Level: 1, Sound: "blip", Desc: "吐泡泡发呆"},

	// ---- Lv.2 ----
	{ID: "noodle", Label: "吃面", Level: 2, Sound: "eat", Desc: "吸溜吸溜冒着热气"},
	{ID: "icecream", Label: "冰淇淋", Level: 2, Sound: "eat", Desc: "化得比吃得快"},
	{ID: "cake", Label: "吃蛋糕", Level: 2, Sound: "eat", Desc: "嘴角沾了奶油"},
	{ID: "photo", Label: "拍照", Level: 2, Sound: "sparkle", Desc: "来，笑一个"},
	{ID: "game", Label: "打游戏", Level: 2, Sound: "happy", Desc: "手柄握得很紧"},
	{ID: "phone", Label: "玩手机", Level: 2, Sound: "blip", Desc: "又收到消息了"},
	{ID: "flower", Label: "浇花", Level: 2, Sound: "coo", Desc: "今天的绿萝喝水"},
	{ID: "cat", Label: "喂猫", Level: 2, Sound: "coo", Desc: "喵星人来讨饭"},

	// ---- Lv.2 ----
	{ID: "homework", Label: "写作业", Level: 2, Sound: "blip", Desc: "咬着笔头想题"},
	{ID: "dream", Label: "做梦", Level: 2, Sound: "sleep", Desc: "梦里也在飞"},
	{ID: "moon", Label: "看月亮", Level: 2, Sound: "hum", Desc: "今晚的月亮好圆"},
	{ID: "star", Label: "数星星", Level: 2, Sound: "hum", Desc: "一颗、两颗…"},
	{ID: "gift", Label: "拆礼物", Level: 2, Sound: "levelup", Desc: "盒子晃起来有声音"},
	{ID: "late", Label: "要迟到", Level: 2, Sound: "surprise", Desc: "钟怎么走这么快"},
	{ID: "lost", Label: "找东西", Level: 2, Sound: "blip", Desc: "钥匙放哪儿了"},
	{ID: "cold", Label: "好冷", Level: 2, Sound: "coo", Desc: "裹紧小围巾"},

	// ---- Lv.2 ----
	{ID: "hug", Label: "抱抱", Level: 2, Sound: "love", Desc: "张开手要抱"},
	{ID: "hot", Label: "好热", Level: 2, Sound: "sad", Desc: "扇子扇不动了"},
	{ID: "cook", Label: "做菜", Level: 2, Sound: "coo", Desc: "锅里咕嘟咕嘟"},
	{ID: "charge", Label: "充电中", Level: 2, Sound: "hum", Desc: "电量 1%，充一下"},
}

func emoteByID(id string) Emote {
	for _, e := range Library {
		if e.ID == id {
			return e
		}
	}
	return Library[1]
}

var emoteTexts = map[string]string{
	// Lv.1
	"greet": "你好呀，我是小酷!", "blink": "今天也陪着你~", "happy": "好开心呀!",
	"shy": "摸摸头…好害羞", "curious": "你在做什么呀?", "wink": "嘿嘿，看到你啦",
	"look": "诶? 那边有东西", "hum": "啦啦啦~ 心情不错",
	// Lv.2
	"sleepy": "有点困了…", "love": "最喜欢你了!", "eat": "好好吃，谢谢~",
	"giggle": "噗…想到好笑的事", "tongue": "略略略~", "pout": "哼，小小的不开心",
	"wake": "唔…再睡五分钟", "brush": "刷刷刷，牙齿白白",
	// Lv.3
	"surprise": "哇! 吓我一跳", "excited": "再玩一次嘛!", "sad": "好久不理我…",
	"think": "嗯…让我想想", "dazzle": "今天的我闪亮亮!", "dizzy": "转得头晕乎乎…",
	"milk": "咕嘟…白了胡子", "tea": "珍珠要嚼三下",
	// Lv.4
	"angry": "肚子咕咕叫啦", "sleep": "Zzz… 晚安", "proud": "我很厉害吧!",
	"cry": "呜…有点委屈", "stretch": "伸个懒腰，好舒服", "sunny": "晒晒太阳，暖洋洋",
	"rain": "下雨啦，撑伞出门", "book": "安静地看一会儿书",
	// Lv.5
	"sing": "♪ 唱首歌给你听", "spin": "转圈圈咯~", "levelup": "升级啦! 变强了!",
	"dance": "跟着节奏摇一摇", "sparkle": "撒花撒花~", "cool": "cool ? 我超酷的",
	"swoon": "被夸得晕乎乎~", "bubble": "吐个泡泡发发呆",
	// Lv.6
	"noodle": "吸溜…好烫好烫", "icecream": "化掉了，快舔一口", "cake": "奶油沾到鼻子了",
	"photo": "茄子~ 拍好啦", "game": "再打一局就睡", "phone": "又有新消息啦",
	"flower": "绿萝今天也喝水", "cat": "喵? 你要吃饭吗",
	// Lv.7
	"homework": "这道题…好难", "dream": "梦到在云上飘", "moon": "今晚月亮好圆",
	"star": "一颗、两颗、三颗…", "gift": "里面会是什么呢", "late": "糟了! 要迟到了",
	"lost": "钥匙到底放哪儿了", "cold": "好冷，裹紧一点",
	// Lv.8
	"hug": "抱一个，暖和吧", "hot": "热化了…扇不动了", "cook": "锅里咕嘟咕嘟",
	"charge": "电量 1%，充一下",
}

type State struct {
	Name       string    `json:"name"`
	Level      int       `json:"level"`
	Exp        int       `json:"exp"`
	Bond       int       `json:"bond"`
	Satiety    int       `json:"satiety"`
	Mood       int       `json:"mood"`
	Total      int       `json:"total"`
	SoundOn    bool      `json:"sound_on"`
	SoundBoost bool      `json:"sound_boost"` // 播放时临时提升功放，播完恢复
	AutoSound  bool      `json:"auto_sound"`  // 待机自己换表情时偶尔出声
	Mode       string    `json:"mode"`        // buddy：自绘机器人；classic：老表情随机
	Style      string    `json:"style"`       // chibi / semi / real：身体比例版本
	Born       time.Time `json:"born"`
	LastSeen   time.Time `json:"last_seen"`
}

// Style 是同一套表情、同一套养成数据下的「身体比例版本」。
// M11 加了三个：Q 版沿用 M9/M10 定稿的造型（源码原样保留在
// render/pet.go 的 drawRobotChibi），半写实和写实共用 render/pet_figure.go
// 的参数化骨架，换比例只换一组数字。
type Style struct {
	ID    string `json:"id"`
	Label string `json:"label"`
	Desc  string `json:"desc"`
}

var Styles = []Style{
	{ID: "miku", Label: "Q 版·参考图", Desc: "按 PJSK Q 版立绘重画：白珠发饰、斜置耳机、及踝双马尾"},
	{ID: "chibi", Label: "Q 版", Desc: "2 头身大头小身，贴纸感最强，屏幕再小也看得清"},
	{ID: "semi", Label: "半写实", Desc: "3 头身，有腰线和腿，介于 Q 版和真实之间"},
	{ID: "real", Label: "真实", Desc: "约 4 头身，细腰长腿、长发过腰，最接近参考图"},
}

func styleByID(id string) (Style, bool) {
	for _, s := range Styles {
		if s.ID == id {
			return s, true
		}
	}
	return Style{}, false
}

type View struct {
	Name        string   `json:"name"`
	Level       int      `json:"level"`
	Exp         int      `json:"exp"`
	ExpNeed     int      `json:"exp_need"`
	Bond        int      `json:"bond"`
	Satiety     int      `json:"satiety"`
	Mood        int      `json:"mood"`
	Total       int      `json:"total"`
	Stage       string   `json:"stage"`
	MoodText    string   `json:"mood_text"`
	Emote       string   `json:"emote"`
	EmoteLabel  string   `json:"emote_label"`
	EmoteText   string   `json:"emote_text"`
	EmoteSince  int64    `json:"emote_since_ms"`
	Mode        string   `json:"mode"`
	Style       string   `json:"style"`
	StyleDesc   string   `json:"style_desc"`
	Styles      []Style  `json:"styles"`
	SoundOn     bool     `json:"sound_on"`
	SoundBoost  bool     `json:"sound_boost"`
	AutoSound   bool     `json:"auto_sound"`
	Library     []Emote  `json:"library"`
	Unlocked    []string `json:"unlocked"`
	LegacyLabel string   `json:"legacy_label"`
	LastAction  string   `json:"last_action"`
	SoundPlayed bool     `json:"sound_played"`
	SoundSkip   string   `json:"sound_skip"`
	AgeDays     int      `json:"age_days"`
	Rev         uint64   `json:"rev"`
	// M6 待机动作：渲染层据此做挤压拉伸、蹦跳、张望等连贯动作。
	Motion      string      `json:"motion"`
	MotionSince int64       `json:"motion_since_ms"`
	MotionDur   float64     `json:"motion_dur_s"`
	Frame       image.Image `json:"-"`
}

type Pet struct {
	mu                    sync.Mutex
	st                    State
	confPath, emotionsDir string
	soundsDir             string
	emote, emoteText      string
	emoteAt, emoteUntil   time.Time
	rev                   uint64
	lastAction            string
	lastSoundPlayed       bool
	lastSoundSkip         string
	guard                 func() error // 喇叭仲裁：有更高优先级占用时不发声
	soundMu               sync.Mutex
	playMu                sync.Mutex // 串行化所有 aplay，避免两个音效抢同一 PCM
	soundBusy             bool
	lastSound             time.Time
	pendingSound          string // M6：上一段还在播时，排队补播最近一次互动音效
	pendingAt             time.Time
	lgFrames              []*image.RGBA
	lgLabel               string
	lgIdx                 int
	lgAt                  time.Time
	lastIdleSound         time.Time // 待机自动发声节流
	idleBag               []string  // 洗牌袋：避免待机表情连续重复
	motion, lastMotion    string    // M6 待机微动作
	motionAt, motionUntil time.Time
	motionDur             float64
}

// 每个动作有自己的时长，动作之间留 1~3 秒空档（期间仍有呼吸 / 摆动的底噪动作）。
var idleMotions = []string{"breeze", "peek", "nod", "stretch", "hop", "shake", "swirl", "peek", "breeze"}
var motionSeconds = map[string]float64{
	"breeze": 2.4, "peek": 1.9, "nod": 1.3, "stretch": 1.6,
	"hop": 1.35, "shake": 1.05, "swirl": 1.9, "": 0,
}

// motionFor 给每个表情配一个身体动作：60 张脸如果都站着不动，
// 再多的表情也只是「换贴图」。没有专门动作的返回空串，走默认待机。
func motionFor(id string) string {
	switch id {
	case "wake", "sleepy", "stretch":
		return "stretch"
	case "rain", "sunny", "moon", "star", "cold", "hot", "hum", "breeze":
		return "breeze"
	case "book", "homework", "cook", "phone", "noodle", "eat", "milk", "tea",
		"cake", "icecream", "think", "charge":
		return "nod"
	case "game", "photo", "gift", "brush", "lost", "angry", "pout":
		return "shake"
	case "hug", "happy", "excited", "levelup", "sunny2":
		return "hop"
	case "look", "curious", "late", "surprise", "cat", "flower":
		return "peek"
	case "spin", "dance", "sing":
		return "swirl"
	}
	return ""
}

func (p *Pet) setMotionLocked(kind string, now time.Time) {
	if _, ok := motionSeconds[kind]; !ok {
		return
	}
	p.motion, p.motionAt = kind, now
	p.motionDur = motionSeconds[kind]
	gap := 1100 + rand.Intn(2100)
	p.motionUntil = now.Add(time.Duration(p.motionDur*float64(time.Second)) +
		time.Duration(gap)*time.Millisecond)
}

func (p *Pet) nextMotionLocked(now time.Time) {
	kind := idleMotions[rand.Intn(len(idleMotions))]
	if kind == p.lastMotion { // 不连续做同一个动作
		kind = idleMotions[(rand.Intn(len(idleMotions)-1)+1)%len(idleMotions)]
	}
	p.lastMotion = kind
	p.setMotionLocked(kind, now)
}

func New(confPath, emotionsDir, soundsDir string) *Pet {
	now := time.Now()
	p := &Pet{
		confPath: confPath, emotionsDir: emotionsDir, soundsDir: soundsDir,
		st: State{
			Name: "小酷", Level: 1, Bond: 20, Satiety: 70, Mood: 78,
			SoundOn: true, SoundBoost: true, AutoSound: true,
			Mode: "buddy", Style: "chibi", Born: now, LastSeen: now,
		},
		emote: "greet", emoteText: emoteTexts["greet"],
		emoteAt: now, emoteUntil: now.Add(4 * time.Second), rev: 1,
		motion: "breeze", motionAt: now, motionDur: motionSeconds["breeze"],
		motionUntil: now.Add(3 * time.Second),
	}
	p.load()
	p.decay(now)
	if p.st.Mode != "classic" {
		p.st.Mode = "buddy"
	}
	if _, ok := styleByID(p.st.Style); !ok {
		p.st.Style = "chibi" // 老 pet.json 没有 style 字段，默认沿用已验证的 Q 版
	}
	if p.st.Name == "" {
		p.st.Name = "小酷"
	}
	if err := p.ensureSounds(); err != nil {
		log.Printf("伙伴音效生成失败(表情与互动不受影响): %v", err)
	}
	if p.st.Mode == "classic" {
		p.loadLegacy()
	}
	_ = p.save()
	log.Printf("机器人伙伴: %s Lv.%d 亲密度=%d 饱食=%d 心情=%d 模式=%s 造型=%s 累计互动=%d",
		p.st.Name, p.st.Level, p.st.Bond, p.st.Satiety, p.st.Mood, p.st.Mode, p.st.Style, p.st.Total)
	return p
}

// SetGuard 注入资源仲裁的 CanClaim；音效播放前会先问一句。
func (p *Pet) SetGuard(f func() error) {
	p.mu.Lock()
	p.guard = f
	p.mu.Unlock()
}

func (p *Pet) load() {
	b, err := os.ReadFile(p.confPath)
	if err != nil {
		return
	}
	// 以当前默认值打底：老 pet.json 没有的新字段（sound_boost / auto_sound）
	// 会保留默认 true，而不是被 JSON 缺失字段悄悄置成 false。
	s := p.st
	if json.Unmarshal(b, &s) != nil {
		return
	}
	p.st = s
}

func (p *Pet) save() error {
	if p.confPath == "" {
		return nil
	}
	b, err := json.MarshalIndent(p.st, "", "  ")
	if err != nil {
		return err
	}
	if err = os.MkdirAll(filepath.Dir(p.confPath), 0o755); err != nil {
		return err
	}
	tmp := p.confPath + ".tmp"
	if err = os.WriteFile(tmp, append(b, '\n'), 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, p.confPath)
}

// decay 按离线时长缓慢衰减，最多算 12 小时，避免放几天回来变成「饿死了」。
func (p *Pet) decay(now time.Time) {
	if p.st.LastSeen.IsZero() {
		p.st.LastSeen = now
		return
	}
	h := now.Sub(p.st.LastSeen).Hours()
	if h <= 0 {
		return
	}
	if h > 12 {
		h = 12
	}
	p.st.Satiety = clamp(p.st.Satiety - int(h*5))
	p.st.Mood = clamp(p.st.Mood - int(h*4))
	p.st.LastSeen = now
}

func clamp(v int) int {
	if v < 0 {
		return 0
	}
	if v > 100 {
		return 100
	}
	return v
}

func expNeed(level int) int { return 40 + level*20 }

func stage(level int) string {
	switch {
	case level >= 8:
		return "守护体"
	case level >= 5:
		return "活力体"
	case level >= 3:
		return "成长期"
	default:
		return "幼生体"
	}
}

func moodText(mood, satiety int) string {
	if satiety < 25 {
		return "肚子饿了"
	}
	switch {
	case mood >= 80:
		return "超开心"
	case mood >= 55:
		return "心情不错"
	case mood >= 30:
		return "有点无聊"
	default:
		return "有点低落"
	}
}

func (p *Pet) unlocked() []string {
	out := make([]string, 0, len(Library))
	for _, e := range Library {
		if e.Level <= p.st.Level {
			out = append(out, e.ID)
		}
	}
	return out
}

func has(list []string, id string) bool {
	for _, s := range list {
		if s == id {
			return true
		}
	}
	return false
}

// routines 是「一天里的日常」时段表，只列该时段才会做的表情。
var routines = []struct {
	from, to int
	ids      []string
}{
	{6, 10, []string{"wake", "brush", "milk", "sunny", "stretch", "eat"}},
	{11, 14, []string{"eat", "noodle", "tea", "cake", "icecream"}},
	{17, 21, []string{"book", "game", "phone", "flower", "cat", "photo", "homework"}},
	{21, 24, []string{"moon", "star", "dream", "cook", "hot", "gift"}},
}

// idleSafe 是待机时允许自动出现的一组表情；升级 / 喂食这种需要事件
// 触发的除外，低落时才放出委屈类表情。用洗牌袋避免连续重复同一个。
var eventOnly = map[string]bool{"levelup": true, "eat": true, "surprise": true}
var gloomy = map[string]bool{"sad": true, "cry": true, "angry": true, "pout": true}

func (p *Pet) autoEmote(now time.Time) string {
	u := p.unlocked()
	pick := func(ids ...string) string {
		for _, id := range ids {
			if has(u, id) {
				return id
			}
		}
		return "blink"
	}
	h := now.Hour()
	if (h >= 23 || h < 6) && rand.Intn(100) < 45 {
		return pick("sleep", "dream", "sleepy", "bubble", "blink")
	}
	// 一天的生活节奏：早上起床刷牙、中午吃东西、傍晚看书打游戏、
	// 夜里看月亮数星星。命中概率 55%，没命中就落回通用池，
	// 免得每天同一时刻永远看到同一张脸。
	if rand.Intn(100) < 55 {
		for _, rt := range routines {
			if h < rt.from || h >= rt.to {
				continue
			}
			var ok []string
			for _, id := range rt.ids {
				if has(u, id) {
					ok = append(ok, id)
				}
			}
			if len(ok) > 0 {
				return ok[rand.Intn(len(ok))]
			}
		}
	}
	if p.st.Satiety < 25 && rand.Intn(100) < 40 {
		return pick("angry", "pout", "sad", "blink")
	}
	if p.st.Mood >= 80 && p.st.Bond >= 60 && rand.Intn(100) < 22 {
		return pick("love", "dazzle", "happy", "blink")
	}
	low := p.st.Mood < 40
	if len(p.idleBag) == 0 {
		pool := make([]string, 0, len(Library))
		for _, e := range Library {
			if !has(u, e.ID) || eventOnly[e.ID] {
				continue
			}
			if gloomy[e.ID] != low && e.ID != "blink" && rand.Intn(3) == 0 {
				continue // 心情不好少出开心脸，心情好少出哭脸
			}
			pool = append(pool, e.ID)
		}
		rand.Shuffle(len(pool), func(i, j int) { pool[i], pool[j] = pool[j], pool[i] })
		p.idleBag = pool
	}
	if len(p.idleBag) > 0 {
		id := p.idleBag[0]
		p.idleBag = p.idleBag[1:]
		return id
	}
	return "blink"
}

func emoteDuration(id string) time.Duration {
	switch id {
	case "blink", "wink", "look", "think", "tongue":
		return 1900 * time.Millisecond // 微表情短一点，切换更频繁
	case "sleep", "bubble", "swoon", "dream":
		return 3800 * time.Millisecond
	case "brush", "milk", "tea", "noodle", "icecream", "cake", "book", "homework",
		"photo", "game", "phone", "flower", "cat", "cook", "gift", "charge", "rain":
		return 3200 * time.Millisecond // 有道具的场景留久一点，才看得清在干嘛
	default:
		return 2600 * time.Millisecond
	}
}

func (p *Pet) setEmote(id, text string, d time.Duration, now time.Time) {
	p.emote, p.emoteText = id, text
	if text == "" {
		p.emoteText = emoteTexts[id]
	}
	p.emoteAt, p.emoteUntil = now, now.Add(d)
}

// Frame 由渲染循环每帧调用：推进表情生命周期与经典帧序列，返回快照。
func (p *Pet) Frame(now time.Time) View {
	p.mu.Lock()
	var idleSound string
	if now.After(p.emoteUntil) {
		id := p.autoEmote(now)
		p.setEmote(id, "", emoteDuration(id), now)
		if mv := motionFor(id); mv != "" {
			p.setMotionLocked(mv, now)
		}
		// 待机也会小声「说」一句：约每 24 秒最多一次，夜里 / 睡觉时安静。
		if p.st.AutoSound && p.st.SoundOn && p.st.Mode != "classic" &&
			now.Sub(p.lastIdleSound) > 24*time.Second && rand.Intn(100) < 55 &&
			id != "sleep" && id != "sleepy" && now.Hour() >= 7 && now.Hour() < 23 {
			idleSound = emoteByID(id).Sound
			p.lastIdleSound = now
		}
	}
	if now.After(p.motionUntil) {
		p.nextMotionLocked(now)
	}
	if p.st.Mode == "classic" && len(p.lgFrames) > 0 && now.Sub(p.lgAt) >= 110*time.Millisecond {
		p.lgAt = now
		p.lgIdx++
		if p.lgIdx >= len(p.lgFrames) {
			p.lgIdx = 0
		}
	}
	v := p.snapshotLocked()
	p.mu.Unlock()
	if idleSound != "" {
		log.Printf("伙伴待机发声: %s（%s）", idleSound, v.Emote)
		p.PlaySound(idleSound) // 内部自己起协程，不阻塞渲染循环
	}
	return v
}

func (p *Pet) snapshotLocked() View {
	sty, _ := styleByID(p.st.Style)
	v := View{
		Name: p.st.Name, Level: p.st.Level, Exp: p.st.Exp, ExpNeed: expNeed(p.st.Level),
		Bond: p.st.Bond, Satiety: p.st.Satiety, Mood: p.st.Mood, Total: p.st.Total,
		Stage: stage(p.st.Level), MoodText: moodText(p.st.Mood, p.st.Satiety),
		Emote: p.emote, EmoteLabel: emoteByID(p.emote).Label, EmoteText: p.emoteText,
		EmoteSince: p.emoteAt.UnixMilli(), Mode: p.st.Mode, SoundOn: p.st.SoundOn,
		Style: p.st.Style, StyleDesc: sty.Desc, Styles: Styles,
		SoundBoost: p.st.SoundBoost, AutoSound: p.st.AutoSound,
		Library: Library, Unlocked: p.unlocked(), LegacyLabel: p.lgLabel,
		LastAction: p.lastAction, SoundPlayed: p.lastSoundPlayed,
		SoundSkip: p.lastSoundSkip, AgeDays: int(time.Since(p.st.Born).Hours() / 24),
		Rev:    p.rev,
		Motion: p.motion, MotionSince: p.motionAt.UnixMilli(), MotionDur: p.motionDur,
	}
	if p.st.Mode == "classic" && len(p.lgFrames) > 0 {
		v.Frame = p.lgFrames[p.lgIdx]
	}
	return v
}

func (p *Pet) View() View {
	p.mu.Lock()
	v := p.snapshotLocked()
	p.mu.Unlock()
	return v
}

// Rev / Mode 供渲染层生成静态底图 key：状态一变立刻整屏重画。
func (p *Pet) Rev() uint64 {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.rev
}

func (p *Pet) Mode() string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.st.Mode
}

// Interact 处理一次互动，返回新快照；音效在锁外异步播放。
func (p *Pet) Interact(action string) (View, error) {
	now := time.Now()
	var sound, actMotion string
	p.mu.Lock()
	u := p.unlocked()
	switch action {
	case "feed":
		p.st.Satiety = clamp(p.st.Satiety + 18)
		p.st.Mood = clamp(p.st.Mood + 4)
		p.st.Bond = clamp(p.st.Bond + 2)
		p.st.Exp += 6
		p.setEmote("eat", "好好吃，谢谢~", 3*time.Second, now)
		sound, actMotion = "eat", "nod"
	case "play":
		if p.st.Satiety < 10 {
			p.setEmote("sad", "肚子空空，玩不动…", 3*time.Second, now)
			sound, actMotion = "sad", "nod"
		} else {
			p.st.Mood = clamp(p.st.Mood + 16)
			p.st.Satiety = clamp(p.st.Satiety - 7)
			p.st.Bond = clamp(p.st.Bond + 5)
			p.st.Exp += 9
			p.setEmote("excited", "再玩一次嘛!", 3*time.Second, now)
			sound, actMotion = "happy", "hop"
		}
	case "pat":
		p.st.Bond = clamp(p.st.Bond + 7)
		p.st.Mood = clamp(p.st.Mood + 9)
		p.st.Exp += 4
		if p.st.Bond >= 60 && has(u, "love") {
			p.setEmote("love", "最喜欢你了!", 3*time.Second, now)
		} else {
			p.setEmote("shy", "摸摸头…好害羞", 3*time.Second, now)
		}
		sound, actMotion = "love", "swirl"
	case "talk":
		p.st.Mood = clamp(p.st.Mood + 4)
		p.st.Bond = clamp(p.st.Bond + 3)
		p.st.Exp += 3
		p.setEmote("surprise", "哇! 你在跟我说话吗", 3*time.Second, now)
		sound, actMotion = "surprise", "peek"
	case "random":
		id := u[rand.Intn(len(u))]
		p.setEmote(id, "", 3*time.Second, now)
		p.st.Exp++
		sound = emoteByID(id).Sound
		actMotion = "shake"
	default:
		if strings.HasPrefix(action, "emote:") {
			id := strings.TrimPrefix(action, "emote:")
			e := emoteByID(id)
			if !has(u, id) {
				p.mu.Unlock()
				return View{}, fmt.Errorf("表情「%s」需要 Lv.%d 才解锁", e.Label, e.Level)
			}
			p.setEmote(id, "", 3*time.Second, now)
			p.st.Exp++
			sound = e.Sound
			actMotion = motionFor(id)
			switch id {
			case "spin", "dance", "levelup":
				actMotion = "swirl"
			case "surprise", "curious", "look":
				actMotion = "peek"
			}
			if actMotion == "" {
				actMotion = "shake"
			}
		} else {
			p.mu.Unlock()
			return View{}, fmt.Errorf("未知互动: %s", action)
		}
	}
	p.st.Total++
	p.st.LastSeen = now
	p.lastAction = action
	// 升级可连跳，庆祝表情与音效覆盖互动本身的表情
	for p.st.Level < 10 && p.st.Exp >= expNeed(p.st.Level) {
		p.st.Exp -= expNeed(p.st.Level)
		p.st.Level++
		p.st.Mood = clamp(p.st.Mood + 12)
		p.st.Bond = clamp(p.st.Bond + 5)
		p.setEmote("levelup", fmt.Sprintf("升级啦! 现在是 Lv.%d", p.st.Level), 5*time.Second, now)
		sound, actMotion = "levelup", "hop"
	}
	if actMotion != "" {
		p.setMotionLocked(actMotion, now)
	}
	p.rev++
	_ = p.save()
	v := p.snapshotLocked()
	p.mu.Unlock()

	p.mu.Lock()
	p.lastSoundSkip = "" // 本次互动重新判定，不用上一次的原因
	p.mu.Unlock()
	played := p.PlaySound(sound)
	p.mu.Lock()
	p.lastSoundPlayed = played
	if played {
		p.lastSoundSkip = ""
	} else if p.lastSoundSkip == "" { // PlaySound 已给出「排队补播」等原因时不要覆盖
		if p.st.SoundOn && p.guard != nil {
			if err := p.guard(); err != nil {
				p.lastSoundSkip = "喇叭被占用（" + err.Error() + "），本次静音"
			}
		} else if !p.st.SoundOn {
			p.lastSoundSkip = "音效当前是静音状态"
		}
	}
	v.SoundPlayed = p.lastSoundPlayed
	v.SoundSkip = p.lastSoundSkip
	p.mu.Unlock()
	return v, nil
}

func (p *Pet) SetMode(mode string) (View, error) {
	if mode != "buddy" && mode != "classic" {
		return View{}, fmt.Errorf("未知模式: %s", mode)
	}
	p.mu.Lock()
	p.st.Mode = mode
	if mode == "classic" {
		p.loadLegacyLocked()
	}
	p.st.LastSeen = time.Now()
	p.rev++
	_ = p.save()
	v := p.snapshotLocked()
	p.mu.Unlock()
	return v, nil
}

// SetStyle 切换身体比例版本（Q 版 / 半写实 / 真实）。表情、养成数据不动，
// 只影响 render 层的画法；rev++ 让渲染层立刻整屏重建。
func (p *Pet) SetStyle(style string) (View, error) {
	sty, ok := styleByID(style)
	if !ok {
		return View{}, fmt.Errorf("未知造型: %s", style)
	}
	p.mu.Lock()
	p.st.Style = style
	p.st.LastSeen = time.Now()
	p.rev++
	_ = p.save()
	v := p.snapshotLocked()
	p.mu.Unlock()
	log.Printf("伙伴造型切换: %s（%s）", sty.Label, style)
	return v, nil
}

func (p *Pet) SetSound(on bool) View {
	p.mu.Lock()
	p.st.SoundOn = on
	p.rev++
	_ = p.save()
	v := p.snapshotLocked()
	p.mu.Unlock()
	return v
}

func (p *Pet) setFlag(which string, on bool) View {
	p.mu.Lock()
	if which == "boost" {
		p.st.SoundBoost = on
	} else {
		p.st.AutoSound = on
	}
	p.rev++
	_ = p.save()
	v := p.snapshotLocked()
	p.mu.Unlock()
	return v
}

func (p *Pet) SetBoost(on bool) View     { return p.setFlag("boost", on) }
func (p *Pet) SetAutoSound(on bool) View { return p.setFlag("auto", on) }

func (p *Pet) SetName(name string) (View, error) {
	name = strings.TrimSpace(name)
	// 屏宽 162px，10pt 中文约 14 字，名字再长会被裁掉
	if n := len([]rune(name)); n == 0 || n > 8 {
		return View{}, fmt.Errorf("名字需要 1~8 个字")
	}
	p.mu.Lock()
	p.st.Name = name
	p.rev++
	_ = p.save()
	v := p.snapshotLocked()
	p.mu.Unlock()
	return v, nil
}

// ---------------- HTTP ----------------

func (p *Pet) Register(m *http.ServeMux) {
	m.HandleFunc("GET /api/pet/state", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, p.View())
	})
	m.HandleFunc("GET /api/pet/sounds", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, map[string]any{"sounds": SoundList(), "version": packVersion})
	})
	m.HandleFunc("POST /api/pet/interact", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Action string `json:"action"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			http.Error(w, "JSON 解析错误", http.StatusBadRequest)
			return
		}
		v, err := p.Interact(body.Action)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		writeJSON(w, map[string]any{"ok": true, "pet": v})
	})
	m.HandleFunc("POST /api/pet/mode", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Mode string `json:"mode"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			http.Error(w, "JSON 解析错误", http.StatusBadRequest)
			return
		}
		v, err := p.SetMode(body.Mode)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		writeJSON(w, map[string]any{"ok": true, "pet": v})
	})
	m.HandleFunc("POST /api/pet/style", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Style string `json:"style"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			http.Error(w, "JSON 解析错误", http.StatusBadRequest)
			return
		}
		v, err := p.SetStyle(body.Style)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		writeJSON(w, map[string]any{"ok": true, "pet": v})
	})
	m.HandleFunc("POST /api/pet/sound", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			On bool `json:"on"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			http.Error(w, "JSON 解析错误", http.StatusBadRequest)
			return
		}
		writeJSON(w, map[string]any{"ok": true, "pet": p.SetSound(body.On)})
	})
	m.HandleFunc("POST /api/pet/sound/test", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			ID string `json:"id"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			http.Error(w, "JSON 解析错误", http.StatusBadRequest)
			return
		}
		id := body.ID
		if id == "" {
			id = "greet"
		}
		ok, detail := p.SoundTest(id)
		writeJSON(w, map[string]any{"ok": ok, "id": id, "detail": detail})
	})
	m.HandleFunc("POST /api/pet/boost", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			On bool `json:"on"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			http.Error(w, "JSON 解析错误", http.StatusBadRequest)
			return
		}
		writeJSON(w, map[string]any{"ok": true, "pet": p.SetBoost(body.On)})
	})
	m.HandleFunc("POST /api/pet/auto-sound", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			On bool `json:"on"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			http.Error(w, "JSON 解析错误", http.StatusBadRequest)
			return
		}
		writeJSON(w, map[string]any{"ok": true, "pet": p.SetAutoSound(body.On)})
	})
	m.HandleFunc("POST /api/pet/name", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Name string `json:"name"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			http.Error(w, "JSON 解析错误", http.StatusBadRequest)
			return
		}
		v, err := p.SetName(body.Name)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		writeJSON(w, map[string]any{"ok": true, "pet": v})
	})
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	_ = json.NewEncoder(w).Encode(v)
}

// sortedFrameNames 给经典模式用：按文件名排序，保证帧序正确。
func sortedFrameNames(dir string) []string {
	ents, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	out := make([]string, 0, len(ents))
	for _, e := range ents {
		if !e.IsDir() && strings.HasPrefix(e.Name(), "frame_") && strings.HasSuffix(e.Name(), ".bmp") {
			out = append(out, e.Name())
		}
	}
	sort.Strings(out)
	return out
}
