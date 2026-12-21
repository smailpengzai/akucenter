package music

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// 酷我通道（M22-r16）。
//
// 背景：原来内置兜底全靠 music-api.gdstudio.xyz 聚合接口，2026-11 起整站 503；
// 网易直连对绝大多数曲目回 `code=-110 / 404`（要登录态或已下架），于是
// 「自定义音源一失败就没有任何备路」——现场表现就是「这首放不了」。
//
// 酷我这两个公开接口目前仍然可用，且队列里的曲目绝大多数就是酷我来源：
//   - 取链：antiserver.kuwo.cn/anti.s（返回 302/直链，支持 Range，206 可拖）
//   - 取词：m.kuwo.cn/newh5/singles/songinfoandlrc（JSON，逐行带时间）
//   - 搜索：search.kuwo.cn/r.s（单引号伪 JSON，用锚点宽松解析）
//
// 取链只给 mp3（antiserver 的 flac 会被 refuse），对我们「先能响」的目标够用；
// 想要无损仍然交给浏览器里的自定义音源，兜底只在它们失败时接手。
const (
	kuwoAntiAPI  = "http://antiserver.kuwo.cn/anti.s"
	kuwoSearch   = "http://search.kuwo.cn/r.s"
	kuwoLyricAPI = "https://m.kuwo.cn/newh5/singles/songinfoandlrc"
)

// kuwoRID 只对酷我来源的 ID 做转换：其它平台的 ID 同样是数字，
// 混用会取到完全无关的歌（「点青花放出别的歌」那类事故）。
func kuwoRID(platform, id string) string {
	switch platform {
	case "kw", "kuwo":
	default:
		return ""
	}
	s := strings.TrimSpace(id)
	s = strings.TrimPrefix(s, "MUSIC_")
	s = strings.TrimPrefix(s, "MP3_")
	if s == "" {
		return ""
	}
	for _, c := range s {
		if c < '0' || c > '9' {
			return ""
		}
	}
	return s
}

// kuwoURL 取酷我直链。convert_url3 回标准 JSON，解析失败再退回纯文本接口。
//
// 关键：酷我对 VIP / 版权受限曲目只回一个约 180KB 的试听文件（长度和码率参数无关，
// 128k / 320k / flac 全是同一个文件），播出来就是「请前往酷我音乐 App 收听」那句提示。
// 所以拿到链接后必须按「字节/秒」校验完整度，不合格一律当没有——
// 宁可提示换源，也不能让设备放一段提示音。
func (p *Player) kuwoURL(rid string, wantDur int) string {
	if rid == "" {
		return ""
	}
	v := url.Values{}
	v.Set("type", "convert_url3")
	v.Set("rid", "MUSIC_"+rid)
	v.Set("format", "mp3")
	v.Set("response", "url")
	v.Set("br", "320kmp3")
	b, err := p.getJSON(kuwoAntiAPI+"?"+v.Encode(), nil, nil, "")
	if err == nil {
		var d struct {
			URL string `json:"url"`
		}
		if json.Unmarshal(b, &d) == nil && strings.HasPrefix(d.URL, "http") {
			if p.linkLooksComplete(d.URL, wantDur) {
				return d.URL
			}
			return "" // 试听片段，不采用
		}
	}
	// 老接口：直接回一行链接（失败时是 "refuse request!" 之类）
	v2 := url.Values{}
	v2.Set("type", "convert_url")
	v2.Set("rid", "MUSIC_"+rid)
	v2.Set("format", "mp3")
	v2.Set("response", "url")
	b2, err := p.getJSON(kuwoAntiAPI+"?"+v2.Encode(), nil, nil, "")
	if err != nil {
		return ""
	}
	link := strings.TrimSpace(string(b2))
	if strings.HasPrefix(link, "http") && p.linkLooksComplete(link, wantDur) {
		return link
	}
	return ""
}

// linkLooksComplete 用「总字节 / 时长」判断是不是完整音频。
// 128kbps ≈ 16KB/s，这里取 8KB/s 作绝对下限：完整的 mp3 一定过得去，
// 而酷我那 180KB 的试听（约 0.6KB/s）会被拦下。时长未知时不拦（没法判断）。
func (p *Player) linkLooksComplete(link string, dur int) bool {
	size := p.contentLength(link)
	if size <= 0 {
		return false
	}
	if dur <= 0 {
		// 时长未知（控制端没带 duration）时只能用绝对值兜底：
		// 单曲基本都超过 900KB，而试听文件固定在 180KB 左右。
		return size >= 900*1024
	}
	return float64(size)/float64(dur) >= 8000
}

// contentLength 先 HEAD，不支持 HEAD 的 CDN 再用 Range 0-0 读 Content-Range。
func (p *Player) contentLength(link string) int64 {
	req, err := http.NewRequest(http.MethodHead, link, nil)
	if err != nil {
		return 0
	}
	req.Header.Set("User-Agent", "Mozilla/5.0")
	if resp, err := p.fetchC.Do(req); err == nil {
		resp.Body.Close()
		if resp.StatusCode == http.StatusOK && resp.ContentLength > 0 {
			return resp.ContentLength
		}
	}
	req2, err := http.NewRequest(http.MethodGet, link, nil)
	if err != nil {
		return 0
	}
	req2.Header.Set("User-Agent", "Mozilla/5.0")
	req2.Header.Set("Range", "bytes=0-0")
	resp, err := p.fetchC.Do(req2)
	if err != nil {
		return 0
	}
	defer resp.Body.Close()
	io.Copy(io.Discard, io.LimitReader(resp.Body, 16))
	cr := resp.Header.Get("Content-Range") // bytes 0-0/123456
	if i := strings.LastIndex(cr, "/"); i >= 0 {
		if n, err := strconv.ParseInt(strings.TrimSpace(cr[i+1:]), 10, 64); err == nil {
			return n
		}
	}
	return resp.ContentLength
}

// kuwoLyric 取酷我歌词并转成标准 LRC。接口回的是「行 + 秒」的 JSON，
// 设备端和网页都只认 LRC，这里就地转换。
func (p *Player) kuwoLyric(rid string) string {
	if rid == "" {
		return ""
	}
	q := url.Values{}
	q.Set("musicId", rid)
	// 这个接口挑 UA（桌面 Chrome 回 status=301「音乐查询失败」），而且服务端
	// 会间歇性拒答——实测连发 5 次是「成功、失败、成功、失败、失败」这样交替，
	// 重试 3 次基本都能拿到。歌词有 6 小时缓存，多这一两百毫秒不心疼。
	var lrclist []struct {
		Line string `json:"lineLyric"`
		Time string `json:"time"`
	}
	for attempt := 0; attempt < 3 && len(lrclist) == 0; attempt++ {
		if attempt > 0 {
			time.Sleep(time.Duration(120+attempt*100) * time.Millisecond)
		}
		b, err := p.getJSON(kuwoLyricAPI+"?"+q.Encode(), map[string]string{
			"User-Agent": "Mozilla/5.0 (iPhone; CPU iPhone OS 14_0 like Mac OS X) AppleWebKit/605.1.15",
			"Referer":    "https://m.kuwo.cn/",
		}, nil, "")
		if err != nil {
			continue
		}
		var d struct {
			Data struct {
				LRCLIST []struct {
					Line string `json:"lineLyric"`
					Time string `json:"time"`
				} `json:"lrclist"`
			} `json:"data"`
		}
		if json.Unmarshal(b, &d) != nil {
			continue
		}
		for _, ln := range d.Data.LRCLIST {
			lrclist = append(lrclist, struct {
				Line string `json:"lineLyric"`
				Time string `json:"time"`
			}{ln.Line, ln.Time})
		}
	}
	if len(lrclist) == 0 {
		return ""
	}
	var sb strings.Builder
	for _, ln := range lrclist {
		text := strings.TrimSpace(ln.Line)
		sec, err := strconv.ParseFloat(ln.Time, 64)
		if err != nil || sec < 0 {
			continue
		}
		m := int(sec) / 60
		s := int(sec) % 60
		cs := int((sec - float64(int(sec))) * 100)
		fmt.Fprintf(&sb, "[%02d:%02d.%02d]%s\n", m, s, cs, text)
	}
	text := sb.String()
	if !lyricLooksValid(text) {
		return ""
	}
	return text
}

// kuwoHit 是酷我搜索命中的最小信息。
type kuwoHit struct {
	RID      string
	Name     string
	Singer   string
	Album    string
	Duration int
}

var (
	kuwoField = func(key string) *regexp.Regexp {
		return regexp.MustCompile(`'` + key + `':'([^']*)'`)
	}
)

// kuwoSearchSongs 按关键词搜酷我，返回可用候选（过滤掉 30 秒的试听片段）。
//
// 这个接口回的是单引号伪 JSON（不是合法 JSON），没法直接 Unmarshal。
// 用 MUSICRID 当锚点、在锚点附近的小窗口里抓字段：字段顺序变了也不影响，
// 且不会把相邻记录串起来。
func (p *Player) kuwoSearchSongs(keyword string, limit int) ([]kuwoHit, error) {
	keyword = strings.TrimSpace(keyword)
	if keyword == "" {
		return nil, fmt.Errorf("酷我搜索缺少关键词")
	}
	if limit <= 0 || limit > 20 {
		limit = 8
	}
	q := url.Values{}
	q.Set("all", keyword)
	q.Set("ft", "music")
	q.Set("itemset", "web_2013")
	q.Set("client", "kt")
	q.Set("pn", "0")
	q.Set("rn", strconv.Itoa(limit))
	q.Set("rformat", "json")
	q.Set("encoding", "utf8")
	b, err := p.getJSON(kuwoSearch+"?"+q.Encode(),
		map[string]string{"Referer": "http://www.kuwo.cn/"}, nil, "")
	if err != nil {
		return nil, err
	}
	raw := string(b)
	anchors := regexp.MustCompile(`'MUSICRID':'MUSIC_(\d+)'`).FindAllStringSubmatchIndex(raw, -1)
	if len(anchors) == 0 {
		return nil, fmt.Errorf("酷我未检索到同名歌曲")
	}
	out := make([]kuwoHit, 0, len(anchors))
	for _, a := range anchors {
		start := a[0] - 1200
		if start < 0 {
			start = 0
		}
		end := a[1] + 1200
		if end > len(raw) {
			end = len(raw)
		}
		win := raw[start:end]
		pick := func(key string) string {
			// 取离锚点最近的那一个匹配：相邻记录的字段一般落在窗口边缘。
			best, bestDist := "", 1<<30
			for _, m := range kuwoField(key).FindAllStringSubmatchIndex(win, -1) {
				dist := m[0] - (a[0] - start)
				if dist < 0 {
					dist = -dist
				}
				if dist < bestDist {
					best, bestDist = win[m[2]:m[3]], dist
				}
			}
			return strings.TrimSpace(best)
		}
		name := pick("SONGNAME")
		if name == "" {
			name = pick("NAME")
		}
		name = strings.ReplaceAll(name, "&nbsp;", " ")
		name = strings.TrimSpace(name)
		dur, _ := strconv.Atoi(pick("DURATION"))
		hit := kuwoHit{
			RID: raw[a[2]:a[3]], Name: name, Singer: pick("ARTIST"),
			Album: pick("ALBUM"), Duration: dur,
		}
		// 酷我的「片段」条目只有 25~30 秒，放出来就是响一下停住，直接丢掉。
		if hit.RID == "" || hit.Name == "" || dur < 60 {
			continue
		}
		if strings.Contains(hit.Name, "片段") {
			continue
		}
		out = append(out, hit)
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("酷我只检索到试听片段")
	}
	return out, nil
}

// sameSong 判断候选是不是目标那一首：歌名归一化后必须**完全相等**
// （括号里的 Live/DJ 版注记已忽略）。
//
// 特意不用「包含」：现场「青花」被匹配成「青花瓷」，歌词整段张冠李戴。
// 宁可这次没词，也不要给错词。
func sameSong(name, candName string) bool {
	if name == "" || candName == "" {
		return false
	}
	return normName(name) == normName(candName)
}

// sameSinger 宽松比对歌手：候选串里含目标首位歌手（或反之）就算对上。
func sameSinger(singer, candSinger string) bool {
	first := strings.TrimSpace(strings.Split(singer, " / ")[0])
	if first == "" || candSinger == "" {
		return false
	}
	return strings.Contains(candSinger, first) || strings.Contains(first, candSinger)
}

// kuwoBest 在候选里挑与目标最接近的一条：同名 + 歌手对得上优先，其次只要同名。
// 没有同名的就返回 nil —— 交给上层继续找别的通道，绝不拿相似歌顶替。
func kuwoBest(hits []kuwoHit, name, singer string) *kuwoHit {
	if len(hits) == 0 {
		return nil
	}
	for i := range hits {
		if sameSong(name, hits[i].Name) && sameSinger(singer, hits[i].Singer) {
			return &hits[i]
		}
	}
	for i := range hits {
		if sameSong(name, hits[i].Name) {
			return &hits[i]
		}
	}
	return nil
}

// normName 去掉括号注释与空白，用于歌名比对（「青花 (Live)」≈「青花」）。
func normName(s string) string {
	s = strings.ToLower(strings.TrimSpace(s))
	if i := strings.IndexAny(s, "(（[【"); i > 0 {
		s = s[:i]
	}
	s = strings.ReplaceAll(s, " ", "")
	return s
}

// probeHTTP 只用来确认链接真能取到音频头（antiserver 偶尔回 200 但内容是错误页）。
func (p *Player) probeHTTP(link string) bool {
	req, err := http.NewRequest(http.MethodGet, link, nil)
	if err != nil {
		return false
	}
	req.Header.Set("User-Agent", "Mozilla/5.0")
	req.Header.Set("Range", "bytes=0-1023")
	resp, err := p.fetchC.Do(req)
	if err != nil {
		return false
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusPartialContent {
		return false
	}
	ct := resp.Header.Get("Content-Type")
	io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
	return strings.Contains(ct, "audio") || strings.Contains(ct, "octet-stream") || ct == ""
}
