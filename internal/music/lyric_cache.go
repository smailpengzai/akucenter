package music

import (
	"log"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"
)

// 歌词缓存（M22-r13）。
//
// 现象：切一首歌，音乐已经出声了，右侧歌词还要再空一会儿才出来。实测歌词接口
// 本身并不慢（设备上 60~400ms、7KB），慢是因为它在链路里排在最后：
// 取链 → 验活 → 起播 → 音源 lyric（最长 6s 超时）→ 才轮到 Go 兜底。
// 这里做两件事：
//  1. 把「按 source+id 取歌词」的结果缓存起来（歌词是静态文本，几乎不会变），
//     同一首歌第二次播放 / 预取 / 兜底重查都能毫秒返回，不再反复打上游；
//  2. 并发合并：前端的提前预取和起播后的缺词兜底常常同时打同一首，
//     合并成一次上游请求，既省单核 CPU 也省带宽。
//
// 负缓存单独给一个短 TTL：歌词确实不存在（纯音乐）时也要记住，
// 否则每次切到它都要把「网易直连 → 聚合接口 → 按歌名跨源搜索」整条跑一遍。
const (
	lyricHitTTL   = 6 * time.Hour
	lyricMissTTL  = 10 * time.Minute
	lyricCacheMax = 256
)

type lyricEntry struct {
	text    string
	matched string
	at      time.Time
}

type lyricCall struct {
	done    chan struct{}
	text    string
	matched string
}

var (
	lyricMu       sync.Mutex
	lyricStoreMap = map[string]lyricEntry{}
	lyricInflight = map[string]*lyricCall{}
)

// lyricCacheKey 优先用「平台 + 曲目 ID」做键：同一首歌无论从队列、收藏还是
// 收藏夹点进来都是同一条。没有 ID 时退化为平台 + 歌名 + 歌手。
func lyricCacheKey(platform, id, name, singer string) string {
	if id != "" {
		return platform + "|id|" + id
	}
	return platform + "|kw|" + strings.ToLower(name) + "|" + strings.ToLower(singer)
}

func lyricCacheGet(key string) (string, string, bool) {
	lyricMu.Lock()
	defer lyricMu.Unlock()
	e, ok := lyricStoreMap[key]
	if !ok {
		return "", "", false
	}
	ttl := lyricHitTTL
	if e.text == "" {
		ttl = lyricMissTTL
	}
	if time.Since(e.at) > ttl {
		delete(lyricStoreMap, key)
		return "", "", false
	}
	return e.text, e.matched, true
}

func lyricCachePut(key, text, matched string) {
	lyricMu.Lock()
	defer lyricMu.Unlock()
	if len(lyricStoreMap) >= lyricCacheMax {
		// 先清过期项；还满就丢最旧的一条。数量很小，线性扫一遍足够。
		now := time.Now()
		for k, e := range lyricStoreMap {
			ttl := lyricHitTTL
			if e.text == "" {
				ttl = lyricMissTTL
			}
			if now.Sub(e.at) > ttl {
				delete(lyricStoreMap, k)
			}
		}
		for len(lyricStoreMap) >= lyricCacheMax {
			var oldestKey string
			var oldest time.Time
			for k, e := range lyricStoreMap {
				if oldestKey == "" || e.at.Before(oldest) {
					oldestKey, oldest = k, e.at
				}
			}
			if oldestKey == "" {
				break
			}
			delete(lyricStoreMap, oldestKey)
		}
	}
	lyricStoreMap[key] = lyricEntry{text: text, matched: matched, at: time.Now()}
}

// lyricLookup 是对外入口：缓存命中直接返回；未命中时合并同一 key 的并发请求，
// 只让第一个真正去上游取。cached 表示这是缓存结果（调用方可用于日志/调试）。
// dur 是本曲时长（秒），跨源找词时用来排除「同名不同版本」的候选。
func (p *Player) lyricLookup(platform, id, name, singer string, dur int) (text, matched string, cached bool) {
	key := lyricCacheKey(platform, id, name, singer)
	if t, m, ok := lyricCacheGet(key); ok {
		return t, m, true
	}

	lyricMu.Lock()
	if call, ok := lyricInflight[key]; ok {
		lyricMu.Unlock()
		<-call.done
		return call.text, call.matched, true
	}
	call := &lyricCall{done: make(chan struct{})}
	lyricInflight[key] = call
	lyricMu.Unlock()

	started := time.Now()
	text, matched = p.fetchLyricChain(platform, id, name, singer, dur)
	if text == "" {
		log.Printf("[lyric] %s %s 未取到（%.2fs）", platform, id, time.Since(started).Seconds())
	} else {
		log.Printf("[lyric] %s %s 取到 %d 行（%.2fs%s）", platform, id,
			len(ParseLRC(text)), time.Since(started).Seconds(),
			func() string {
				if matched == "" {
					return ""
				}
				return "，" + matched
			}())
	}
	call.text, call.matched = text, matched
	lyricCachePut(key, text, matched)
	lyricMu.Lock()
	delete(lyricInflight, key)
	lyricMu.Unlock()
	close(call.done)
	return text, matched, false
}

// lyricBudget 是整条取词链路的时间预算。
// 实测正常情况直连网易 60~400ms；一旦上游抖了，原来的链路会「直连 → 聚合接口 →
// 按歌名跨源搜索 + 逐个候选取词」串起来跑，最坏拖到七八秒。用户那边的感受就是
// 「歌都唱了两句，歌词还没出来」。所以这里给整条链路上限，超时就当这次没取到
// （前端还能用浏览器本地缓存），后台那条 goroutine 自己跑完就算了。
//
// r44：3.5s 太紧——真机日志里成片的「取词超过 3.5s」，因为非网易/非酷我的歌
// 要走「聚合接口 → 酷我同名搜索 → 网易同名搜索」三段，单段实测就要 1.9s。
// 起播关键路径本来就只做后台补齐，放宽到 6s 不会拖慢出声，却能把大部分歌的
// 歌词救回来。
const lyricBudget = 6 * time.Second

// fetchLyricChain 带时间预算的取词入口：超时返回空，由调用方按「暂无歌词」处理。
func (p *Player) fetchLyricChain(platform, id, name, singer string, dur int) (string, string) {
	type res struct{ lyric, matched string }
	ch := make(chan res, 1) // 带缓冲：超时后后台协程写进去也不会阻塞泄漏
	go func() {
		l, m := p.fetchLyricChainSlow(platform, id, name, singer, dur)
		ch <- res{l, m}
	}()
	select {
	case r := <-ch:
		return r.lyric, r.matched
	case <-time.After(lyricBudget):
		log.Printf("[lyric] 取词超过 %v，本次按无歌词处理（%s %s）", lyricBudget, platform, id)
		return "", ""
	}
}

// fetchLyricChainSlow 是真正的取词链路：
//  1. 先用本平台的 ID 直接取（网易直连 / 酷我直连）——最快也最准；
//  2. 取不到再按「歌名 + 首位歌手」跨源搜同名，候选必须过 lyricTrust；
//  3. 最后才轮到聚合接口（站点 429，熔断期内直接跳过）。
//
// r44 有两处关键调整：
//   - 跨源搜索提到聚合接口**前面**。聚合站 429 光是失败就要等 2.3 秒，
//     放在前面等于每首跨源取词先白等两秒多，6 秒预算直接见底。
//   - 每个上游最多试 2 个可信候选。旧版会把 8 个候选挨个取一遍，
//     每个网易直连约 1 秒，8 个就把预算耗光了（真机日志「取词超过 6s」）。
//
// 跨源取词必须过 lyricTrust 四道关，否则宁可返回空：旧版只比歌名（而且
// normName 会抹掉括号里的版本标记），现场出现过「你的承诺 (Remix女版)」
// 配上「琵琶曲 - 凌芮花」这种整首张冠李戴。
func (p *Player) fetchLyricChainSlow(platform, id, name, singer string, dur int) (lyric, matched string) {
	// 1) 本平台 ID 直取
	if platform == "netease" {
		lyric = p.wyLyricDirect(id)
	} else if id != "" {
		// r16：酷我歌词直连。聚合站挂掉之后，kw 源的歌词只能靠这条。
		if rid := kuwoRID(platform, id); rid != "" {
			lyric = p.kuwoLyric(rid)
		}
	}
	if lyric != "" || name == "" {
		return lyric, ""
	}
	kw := name
	if parts := strings.Split(singer, " / "); len(parts) > 0 && parts[0] != "" {
		kw += " " + parts[0]
	}
	kw = strings.TrimSpace(kw)
	// 2) 跨源同名搜索：先酷我（0.3s，快），再网易搜索 + 直连
	if hits, err := p.kuwoSearchSongs(kw, 8); err == nil {
		tried := 0
		for _, h := range hits {
			if !lyricTrust(name, singer, dur, h.Name, h.Singer, h.Duration) {
				continue
			}
			if tried >= lyricMaxCandidates {
				break
			}
			tried++
			if got := p.kuwoLyric(h.RID); got != "" {
				return got, h.Name + " - " + h.Singer
			}
		}
	}
	if list, err := p.searchNetease(kw, 8, 1); err == nil {
		tried := 0
		for _, cand := range list {
			if !lyricTrust(name, singer, dur, cand.Name, cand.Singer, cand.Duration) {
				continue
			}
			if tried >= lyricMaxCandidates {
				break
			}
			tried++
			if got := p.wyLyricDirect(cand.ID); got != "" {
				return got, cand.Name + " - " + cand.Singer
			}
		}
	}
	// 3) 聚合接口（按原平台 ID）—— 站点 429，熔断期内 fetchLyricFrom 直接返回空
	if id != "" {
		if got := p.fetchLyricFrom(platform, id); got != "" {
			return got, ""
		}
	}
	// 4) 聚合搜索兜底（基本已死，留作历史）
	if aggBlocked() {
		return "", ""
	}
	list, err := p.searchGD(kw, 5, 1)
	if err != nil {
		return "", ""
	}
	for _, cand := range list {
		if !lyricTrust(name, singer, dur, cand.Name, cand.Singer, cand.Duration) {
			continue
		}
		if got := p.fetchLyricFrom("netease", cand.ID); got != "" {
			return got, cand.Name + " - " + cand.Singer
		}
	}
	return "", ""
}

// lyricMaxCandidates 是每个上游最多试几个「通过校验」的候选。每个候选都是
// 一次网络往返（1 秒级），单核设备上试多了只会把预算耗光。
const lyricMaxCandidates = 2

// lyricTrust 判定「跨源候选曲目能不能拿来当这首歌的歌词」。
//
// 四道关：
//  1. 歌名一致（sameSong，去掉空白与标点后完全相同）；
//  2. 版本标记一致（sameVersion）—— Live / DJ / 伴奏 / 钢琴版在另一条音源上
//     往往是完全不同的音频，时间轴天然对不上；
//  3. 歌手能对上（有歌手信息时）；对不上就要求时长几乎一致才放行（翻唱常见）；
//  4. 时长相差超过 8 秒直接拒绝——同名不同编曲的最硬指标。
//
// 任何一道过不去就返回 false，让上层继续找或干脆显示「暂无歌词」。
// 宁可没词，也不要给用户看别人的歌词。
func lyricTrust(name, singer string, dur int, candName, candSinger string, candDur int) bool {
	if !sameSong(name, candName) || !sameVersion(name, candName) {
		return false
	}
	if dur > 0 && candDur > 0 {
		d := dur - candDur
		if d < 0 {
			d = -d
		}
		if d > 8 {
			return false
		}
	}
	if singer == "" || candSinger == "" {
		return true
	}
	if sameSinger(singer, candSinger) {
		return true
	}
	// 歌手对不上：只有时长几乎一致（同一段音频的翻唱/合辑）才认。
	if dur > 0 && candDur > 0 {
		d := dur - candDur
		if d < 0 {
			d = -d
		}
		return d <= 3
	}
	return false
}

// 聚合歌词接口熔断（r44）。
//
// music-api.gdstudio.xyz 从 2026-11 起先 503、现在是 429，真机实测每次白等
// 2.3 秒才失败。以前它只是「排在最后」，但代价是每一首跨源取词都要多等这 2.3 秒
// —— 6 秒预算被它吃掉三分之一，日志里就出现了「取词超过 6s，本次按无歌词处理」。
// 熔断后 10 分钟内直接跳过它，预算全部留给酷我 / 网易直连。
const aggDownTTL = 10 * time.Minute

var aggGate struct {
	mu    sync.Mutex
	until time.Time
}

func aggBlocked() bool {
	aggGate.mu.Lock()
	defer aggGate.mu.Unlock()
	return time.Now().Before(aggGate.until)
}

func aggTrip(why string) {
	aggGate.mu.Lock()
	already := time.Now().Before(aggGate.until)
	aggGate.until = time.Now().Add(aggDownTTL)
	aggGate.mu.Unlock()
	if !already {
		log.Printf("[lyric] 聚合歌词接口不可用（%s），%v 内跳过", why, aggDownTTL)
	}
}

// lyricOffsetFromEnv 读歌词整体偏移（毫秒，正数=歌词提前）。默认 0。
// 现场「这首歌唱得比词慢半拍」时改环境变量重启即可，不用重编固件。
func lyricOffsetFromEnv() float64 {
	for _, k := range []string{"AKU_LYRIC_OFFSET_MS", "AKUZHI_LYRIC_OFFSET_MS"} {
		v := strings.TrimSpace(os.Getenv(k))
		if v == "" {
			continue
		}
		n, err := strconv.Atoi(v)
		if err != nil {
			log.Printf("[lyric] %s=%q 不是整数，忽略", k, v)
			continue
		}
		if n < -3000 || n > 3000 {
			log.Printf("[lyric] %s=%d 超出 ±3000ms，忽略", k, n)
			continue
		}
		if n != 0 {
			log.Printf("[lyric] 歌词整体偏移 %+dms（%s）", n, k)
		}
		return float64(n) / 1000
	}
	return 0
}

// fillLyric 在起播后给设备自己补歌词（r44）。
//
// 旧版整个「取词」只发生在浏览器里：页面拿 /api/music/lyric，再 POST 回
// /api/music/meta 写进 state.Lines。于是「语音点歌」和「网页没开着时的自动
// 续播」两条路径上，设备屏幕永远没有歌词可显示。这里在起播后让 Go 自己取一次
// （有 6 小时缓存，同一首重播几乎零成本），拿到就写进 state.Lines，
// 渲染循环下一帧即可显示。
//
// seq 是本次起播的代次：取词期间用户又切歌时 seq 会变，这次结果直接丢弃，
// 绝不能让上一首的歌词盖到新歌上。
func (p *Player) fillLyric(seq uint64, s Song) {
	if s.Name == "" {
		return
	}
	text, matched, cached := p.lyricLookup(s.Source, s.ID, s.Name, s.Singer, s.Duration)
	if text == "" {
		return
	}
	p.mu.Lock()
	if seq != p.seq || p.state.Song == nil {
		p.mu.Unlock()
		return
	}
	p.state.Song.Lyric = text
	p.state.Lines = ParseLRC(text)
	n := len(p.state.Lines)
	st := p.snapshotLocked()
	p.mu.Unlock()
	p.notify(st)
	from := ""
	if matched != "" {
		from = "，跨源匹配 " + matched
	}
	log.Printf("[lyric] 屏幕歌词已就位: %s（%d 行，缓存=%v%s）", s.Name, n, cached, from)
}
