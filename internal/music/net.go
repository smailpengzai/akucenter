package music

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
)

// 搜索用的公开聚合接口。lxserver 的在线搜索是服务端逐平台调各音乐平台
// 的公开接口，这里等价地收敛成一个聚合入口：搜索只拿元数据，播放链接
// 一律交给自定义音源脚本解析（两段式，与 lxserver 的
// /api/music/search → /api/music/url 流程一致）。
const searchAPI = "https://music-api.gdstudio.xyz/api.php"

var sourceMap = map[string]string{
	"wy": "netease",
	"tx": "qq",
	"kg": "kugou",
	"kw": "kuwo",
	"mg": "migu",
}

var sourceName = map[string]string{
	"wy": "网易云", "tx": "QQ音乐", "kg": "酷狗",
	"kw": "酷我", "mg": "咪咕", "qs": "汽水",
}

// searchSources 是「聚合搜索」覆盖的平台，顺序即界面按钮顺序。
// 五家全部直连公开搜索接口，不需要音源脚本参与 —— 搜索只拿元数据，
// 真正取播放地址时再按平台交给音源脚本 / 内置兜底。
var searchSources = []string{"wy", "tx", "kg", "kw", "mg"}

func safeURL(raw string) (*url.URL, error) {
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return nil, errors.New("仅支持 http/https 地址")
	}
	return u, nil
}

// ---------------- 通用请求代理（给浏览器里的音源脚本用） ----------------

type fetchRequest struct {
	URL        string            `json:"url"`
	Method     string            `json:"method"`
	Headers    map[string]string `json:"headers"`
	Body       string            `json:"body"`
	BodyBase64 bool              `json:"body_base64"`
	TimeoutMS  int               `json:"timeout_ms"`
}

type fetchResponse struct {
	OK         bool              `json:"ok"`
	Status     int               `json:"status"`
	Headers    map[string]string `json:"headers"`
	Body       string            `json:"body"`
	BodyBase64 bool              `json:"body_base64"`
	Error      string            `json:"error,omitempty"`
}

func (p *Player) doFetch(req fetchRequest) fetchResponse {
	u, err := safeURL(req.URL)
	if err != nil {
		return fetchResponse{Error: err.Error()}
	}
	method := req.Method
	if method == "" {
		method = http.MethodGet
	}
	var body io.Reader
	if req.Body != "" {
		if req.BodyBase64 {
			dec, e := base64.StdEncoding.DecodeString(req.Body)
			if e != nil {
				return fetchResponse{Error: "body base64 解码失败: " + e.Error()}
			}
			body = strings.NewReader(string(dec))
		} else {
			body = strings.NewReader(req.Body)
		}
	}
	timeout := time.Duration(req.TimeoutMS) * time.Millisecond
	if timeout <= 0 || timeout > 30*time.Second {
		timeout = 15 * time.Second
	}
	client := &http.Client{Timeout: timeout}
	hreq, err := http.NewRequest(method, u.String(), body)
	if err != nil {
		return fetchResponse{Error: err.Error()}
	}
	hreq.Header.Set("User-Agent", "lx-music")
	for k, v := range req.Headers {
		hreq.Header.Set(k, v)
	}
	resp, err := client.Do(hreq)
	if err != nil {
		return fetchResponse{Error: err.Error()}
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return fetchResponse{Error: err.Error()}
	}
	hdr := map[string]string{}
	for k, v := range resp.Header {
		if len(v) > 0 {
			hdr[k] = v[0]
		}
	}
	out := fetchResponse{OK: true, Status: resp.StatusCode, Headers: hdr}
	ct := strings.ToLower(resp.Header.Get("Content-Type"))
	if strings.Contains(ct, "json") || strings.Contains(ct, "text") ||
		strings.Contains(ct, "javascript") || strings.Contains(ct, "xml") || ct == "" {
		out.Body = string(b)
	} else {
		out.Body = base64.StdEncoding.EncodeToString(b)
		out.BodyBase64 = true
	}
	return out
}

func (p *Player) handleFetch(w http.ResponseWriter, r *http.Request) {
	var req fetchRequest
	if err := decodeJSON(r, &req); err != nil {
		writeJSON(w, fetchResponse{Error: err.Error()})
		return
	}
	writeJSON(w, p.doFetch(req))
}

// ---------------- 搜索 / 歌词 ----------------

type gdSong struct {
	ID      string   `json:"id"`
	Name    string   `json:"name"`
	Artist  []string `json:"artist"`
	Album   string   `json:"album"`
	PicID   string   `json:"pic_id"`
	URLID   string   `json:"url_id"`
	LyricID string   `json:"lyric_id"`
	Source  string   `json:"source"`
}

// getJSON 是搜索请求的统一出口：带浏览器 UA / Referer，限制响应大小。
func (p *Player) getJSON(endpoint string, headers map[string]string, body io.Reader, method string) ([]byte, error) {
	if method == "" {
		method = http.MethodGet
	}
	hreq, err := http.NewRequest(method, endpoint, body)
	if err != nil {
		return nil, err
	}
	hreq.Header.Set("User-Agent", "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 Chrome/124.0 Safari/537.36")
	hreq.Header.Set("Accept", "application/json, text/plain, */*")
	for k, v := range headers {
		hreq.Header.Set(k, v)
	}
	resp, err := p.fetchC.Do(hreq)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	return io.ReadAll(io.LimitReader(resp.Body, 4<<20))
}

// searchNetease 走网易云公开搜索接口（lxserver 的在线搜索也是服务端直连平台）。
func (p *Player) searchNetease(keyword string, limit, page int) ([]Song, error) {
	form := url.Values{}
	form.Set("s", keyword)
	form.Set("type", "1")
	form.Set("offset", strconv.Itoa((page-1)*limit))
	form.Set("limit", strconv.Itoa(limit))
	b, err := p.getJSON("https://music.163.com/api/search/get", map[string]string{
		"Referer":      "https://music.163.com/",
		"Content-Type": "application/x-www-form-urlencoded",
	}, strings.NewReader(form.Encode()), http.MethodPost)
	if err != nil {
		return nil, err
	}
	var data struct {
		Result struct {
			Songs []struct {
				ID       int64  `json:"id"`
				Name     string `json:"name"`
				Duration int    `json:"duration"`
				Artists  []struct {
					Name string `json:"name"`
				} `json:"artists"`
				Album struct {
					Name  string `json:"name"`
					PicID int64  `json:"picId"`
				} `json:"album"`
			} `json:"songs"`
		} `json:"result"`
	}
	if err := json.Unmarshal(b, &data); err != nil {
		return nil, err
	}
	out := make([]Song, 0, len(data.Result.Songs))
	for _, s := range data.Result.Songs {
		id := strconv.FormatInt(s.ID, 10)
		artists := []string{}
		for _, a := range s.Artists {
			if a.Name != "" {
				artists = append(artists, a.Name)
			}
		}
		out = append(out, Song{
			ID: id, Songmid: id, Name: s.Name, Singer: strings.Join(artists, " / "),
			Album: s.Album.Name, Source: "wy", Pic: strconv.FormatInt(s.Album.PicID, 10),
			Duration: s.Duration / 1000,
		})
	}
	return out, nil
}

// searchQQ 走 QQ 音乐公开搜索接口。
func (p *Player) searchQQ(keyword string, limit, page int) ([]Song, error) {
	q := url.Values{}
	q.Set("format", "json")
	q.Set("p", strconv.Itoa(page))
	q.Set("n", strconv.Itoa(limit))
	q.Set("w", keyword)
	b, err := p.getJSON("https://c.y.qq.com/soso/fcgi-bin/client_search_cp?"+q.Encode(),
		map[string]string{"Referer": "https://y.qq.com/"}, nil, "")
	if err != nil {
		return nil, err
	}
	var data struct {
		Data struct {
			Song struct {
				List []struct {
					Songmid   string `json:"songmid"`
					Songname  string `json:"songname"`
					Albumname string `json:"albumname"`
					Albummid  string `json:"albummid"`
					Interval  int    `json:"interval"`
					Singer    []struct {
						Name string `json:"name"`
					} `json:"singer"`
				} `json:"list"`
			} `json:"song"`
		} `json:"data"`
	}
	if err := json.Unmarshal(b, &data); err != nil {
		return nil, err
	}
	out := make([]Song, 0, len(data.Data.Song.List))
	for _, s := range data.Data.Song.List {
		artists := []string{}
		for _, a := range s.Singer {
			if a.Name != "" {
				artists = append(artists, a.Name)
			}
		}
		out = append(out, Song{
			ID: s.Songmid, Songmid: s.Songmid, Name: s.Songname,
			Singer: strings.Join(artists, " / "), Album: s.Albumname,
			Source: "tx", AlbumID: s.Albummid, Duration: s.Interval,
		})
	}
	return out, nil
}

// searchKugou 走酷狗公开搜索接口；音源脚本用 hash 取链，所以 hash 必须带上。
func (p *Player) searchKugou(keyword string, limit, page int) ([]Song, error) {
	q := url.Values{}
	q.Set("keyword", keyword)
	q.Set("page", strconv.Itoa(page))
	q.Set("pagesize", strconv.Itoa(limit))
	b, err := p.getJSON("https://songsearch.kugou.com/song_search_v2?"+q.Encode(), nil, nil, "")
	if err != nil {
		return nil, err
	}
	var data struct {
		Data struct {
			Lists []struct {
				SongName   string `json:"SongName"`
				SingerName string `json:"SingerName"`
				AlbumName  string `json:"AlbumName"`
				FileHash   string `json:"FileHash"`
				AlbumID    string `json:"AlbumID"`
				Duration   int    `json:"Duration"`
			} `json:"lists"`
		} `json:"data"`
	}
	if err := json.Unmarshal(b, &data); err != nil {
		return nil, err
	}
	out := make([]Song, 0, len(data.Data.Lists))
	for _, s := range data.Data.Lists {
		hash := s.FileHash
		if hash == "" {
			continue
		}
		out = append(out, Song{
			ID: hash, Songmid: hash, Hash: hash, Name: s.SongName,
			Singer: s.SingerName, Album: s.AlbumName, Source: "kg",
			AlbumID: s.AlbumID, Duration: s.Duration,
		})
	}
	return out, nil
}

// searchGD 是网易搜索失败时的兜底（公开聚合接口目前只支持 netease 搜索）。
func (p *Player) searchGD(keyword string, limit, page int) ([]Song, error) {
	q := url.Values{}
	q.Set("types", "search")
	q.Set("source", "netease")
	q.Set("name", keyword)
	q.Set("count", strconv.Itoa(limit))
	q.Set("pages", strconv.Itoa(page))
	b, err := p.getJSON(searchAPI+"?"+q.Encode(), nil, nil, "")
	if err != nil {
		return nil, err
	}
	var raw []gdSong
	if err := json.Unmarshal(b, &raw); err != nil {
		return nil, fmt.Errorf("搜索结果解析失败: %w", err)
	}
	out := make([]Song, 0, len(raw))
	for _, v := range raw {
		if v.Name == "" {
			continue
		}
		id := v.ID
		out = append(out, Song{
			ID: id, Songmid: id, Name: v.Name, Singer: strings.Join(v.Artist, " / "),
			Album: v.Album, Source: "wy", Pic: v.PicID,
		})
	}
	return out, nil
}

// searchKuwo 走酷我公开搜索接口（search.kuwo.cn/r.s）。
// 注意两点，都是踩过的坑：
//  1. 必须带 ver=kwplayer_ar_* + mobi=1，否则同一接口会回「The request is illegal!」；
//  2. 不带这些参数时返回的是单引号伪 JSON，没法 unmarshal。
//
// ID 用 DC_TARGETID（纯数字 rid），音源脚本取链要的就是它。
func (p *Player) searchKuwo(keyword string, limit, page int) ([]Song, error) {
	q := url.Values{}
	q.Set("client", "kt")
	q.Set("all", keyword)
	q.Set("pn", strconv.Itoa((page-1)*limit))
	q.Set("rn", strconv.Itoa(limit))
	q.Set("uid", "1")
	q.Set("ver", "kwplayer_ar_9.2.2.1")
	q.Set("vipver", "1")
	q.Set("show_copyright_off", "1")
	q.Set("newver", "1")
	q.Set("ft", "music")
	q.Set("cluster", "0")
	q.Set("strategy", "2012")
	q.Set("encoding", "utf8")
	q.Set("rformat", "json")
	q.Set("vermerge", "1")
	q.Set("mobi", "1")
	b, err := p.getJSON("http://search.kuwo.cn/r.s?"+q.Encode(), nil, nil, "")
	if err != nil {
		return nil, err
	}
	return parseKuwoSearch(b)
}

// parseKuwoSearch 是纯解析，便于单测（接口字段名全大写，别顺手改成小写）。
func parseKuwoSearch(b []byte) ([]Song, error) {
	var data struct {
		AbsList []struct {
			MusicRID  string `json:"MUSICRID"`
			TargetID  string `json:"DC_TARGETID"`
			Name      string `json:"NAME"`
			SongName  string `json:"SONGNAME"`
			Artist    string `json:"ARTIST"`
			Album     string `json:"ALBUM"`
			Duration  string `json:"DURATION"`
			Online    string `json:"ONLINE"`
			AlbumPic  string `json:"web_albumpic_short"`
			TargetTyp string `json:"DC_TARGETTYPE"`
		} `json:"abslist"`
	}
	if err := json.Unmarshal(b, &data); err != nil {
		return nil, fmt.Errorf("酷我搜索结果解析失败: %w", err)
	}
	out := make([]Song, 0, len(data.AbsList))
	for _, v := range data.AbsList {
		id := strings.TrimSpace(v.TargetID)
		if id == "" {
			id = strings.TrimPrefix(strings.TrimSpace(v.MusicRID), "MUSIC_")
		}
		name := strings.TrimSpace(v.Name)
		if name == "" {
			name = strings.TrimSpace(v.SongName)
		}
		// 下架的、以及「片段」试听不放进结果（点了也放不出整首）。
		if id == "" || name == "" || v.Online == "0" || strings.Contains(name, "片段") {
			continue
		}
		dur, _ := strconv.Atoi(strings.TrimSpace(v.Duration))
		if dur > 0 && dur < 45 {
			continue
		}
		pic := ""
		if v.AlbumPic != "" {
			pic = "https://img1.kuwo.cn/star/albumcover/" + strings.TrimPrefix(v.AlbumPic, "/")
		}
		out = append(out, Song{
			ID: id, Songmid: id, Name: name,
			// 酷我多歌手用 & 连接，统一成其它平台一样的 " / "
			Singer: strings.ReplaceAll(strings.TrimSpace(v.Artist), "&", " / "),
			Album:  v.Album, Source: "kw", Pic: pic, Duration: dur,
		})
	}
	return out, nil
}

// miguSearchSwitch 只开歌曲，其余品类关掉：关掉后回包小很多，
// 单核设备上少解析几千个字节就是少一次卡顿。
const miguSearchSwitch = `{"song":1,"album":0,"singer":0,"tagSong":0,"mvSong":0,"bestShow":0}`

// searchMigu 走咪咕 MIGUM3.0 搜索接口。
// 老的 m.music.migu.cn/migu/remoting/scr_search_tag 已 301 到 H5 页面（拿到的是
// 一坨 HTML），不要再用了；MIGUM3.0 也不需要签名，带 channel 头即可。
func (p *Player) searchMigu(keyword string, limit, page int) ([]Song, error) {
	q := url.Values{}
	q.Set("text", keyword)
	q.Set("pageNo", strconv.Itoa(page))
	q.Set("pageSize", strconv.Itoa(limit))
	q.Set("searchSwitch", miguSearchSwitch)
	b, err := p.getJSON("https://app.c.nf.migu.cn/MIGUM3.0/v1.0/content/search_all.do?"+q.Encode(),
		mgHeaders, nil, "")
	if err != nil {
		return nil, err
	}
	return parseMiguSearch(b)
}

// parseMiguSearch 纯解析，便于单测。
// contentId 才是音源脚本认的 songmid；id 是曲库内部短 ID，只能当兜底。
func parseMiguSearch(b []byte) ([]Song, error) {
	var data struct {
		Code           string `json:"code"`
		Info           string `json:"info"`
		SongResultData struct {
			Result []struct {
				ID        string `json:"id"`
				ContentID string `json:"contentId"`
				Name      string `json:"name"`
				Singers   []struct {
					Name string `json:"name"`
				} `json:"singers"`
				Albums []struct {
					ID   string `json:"id"`
					Name string `json:"name"`
				} `json:"albums"`
				ImgItems []struct {
					Img string `json:"img"`
				} `json:"imgItems"`
				Copyright string `json:"copyright"`
			} `json:"result"`
		} `json:"songResultData"`
	}
	if err := json.Unmarshal(b, &data); err != nil {
		return nil, fmt.Errorf("咪咕搜索结果解析失败: %w", err)
	}
	if data.Code != "" && data.Code != "000000" {
		return nil, fmt.Errorf("咪咕搜索失败: %s %s", data.Code, data.Info)
	}
	out := make([]Song, 0, len(data.SongResultData.Result))
	for _, v := range data.SongResultData.Result {
		name := strings.TrimSpace(v.Name)
		if name == "" {
			continue
		}
		id := strings.TrimSpace(v.ContentID)
		if id == "" {
			id = strings.TrimSpace(v.ID)
		}
		if id == "" {
			continue
		}
		artists := make([]string, 0, len(v.Singers))
		for _, a := range v.Singers {
			if n := strings.TrimSpace(a.Name); n != "" {
				artists = append(artists, n)
			}
		}
		s := Song{ID: id, Songmid: id, Name: name, Singer: strings.Join(artists, " / "), Source: "mg"}
		if len(v.Albums) > 0 {
			s.Album, s.AlbumID = v.Albums[0].Name, v.Albums[0].ID
		}
		if len(v.ImgItems) > 0 {
			s.Pic = v.ImgItems[0].Img
		}
		if len(artists) == 0 {
			continue
		}
		out = append(out, s)
	}
	return out, nil
}

// searchOne 按平台分派；网易官方接口失败时自动回落到聚合接口。
func (p *Player) searchOne(keyword, lxSource string, limit, page int) ([]Song, error) {
	switch lxSource {
	case "wy":
		if out, err := p.searchNetease(keyword, limit, page); err == nil && len(out) > 0 {
			return out, nil
		}
		return p.searchGD(keyword, limit, page)
	case "tx":
		return p.searchQQ(keyword, limit, page)
	case "kg":
		return p.searchKugou(keyword, limit, page)
	case "kw":
		return p.searchKuwo(keyword, limit, page)
	case "mg":
		return p.searchMigu(keyword, limit, page)
	case "qs":
		return nil, fmt.Errorf("%s 的公开搜索暂不可用，请选择其它平台", sourceName[lxSource])
	default:
		return p.searchGD(keyword, limit, page)
	}
}

func (p *Player) handleSearch(w http.ResponseWriter, r *http.Request) {
	keyword := strings.TrimSpace(r.URL.Query().Get("name"))
	if keyword == "" {
		keyword = strings.TrimSpace(r.URL.Query().Get("q"))
	}
	if keyword == "" {
		writeJSON(w, map[string]any{"ok": false, "error": "搜索关键词为空", "list": []Song{}})
		return
	}
	limit := 20
	if n := parseInt(r.URL.Query().Get("limit")); n > 0 && n <= 50 {
		limit = n
	}
	page := 1
	if n := parseInt(r.URL.Query().Get("page")); n > 0 && n <= 20 {
		page = n
	}
	src := r.URL.Query().Get("source")
	var list []Song
	hasMore := false
	if src == "" || src == "all" {
		// 聚合模式：并发取五家可用平台（网易 / QQ / 酷狗 / 酷我 / 咪咕）。
		// 任一平台失败不影响其它结果，全部失败才报错。
		//
		// r22：每个平台只取 limit/平台数 条，合并去重后再截到 limit。
		// 否则"单页 50 条"会被放大成 250 条，翻页与前端渲染都对不上。
		per := limit / len(searchSources)
		if per < 1 {
			per = 1
		}
		var mu sync.Mutex
		var wg sync.WaitGroup
		var errs []string
		for _, s := range searchSources {
			wg.Add(1)
			go func(code string) {
				defer wg.Done()
				got, err := p.searchOne(keyword, code, per, page)
				mu.Lock()
				defer mu.Unlock()
				if err != nil {
					errs = append(errs, sourceName[code]+": "+err.Error())
					return
				}
				// 咪咕的 pageSize 不完全听劝（实测要 5 条也回 20 条），
				// 聚合时必须自己截，否则五家合起来一页能炸到上百条。
				if len(got) > per {
					got = got[:per]
				}
				if len(got) >= per {
					hasMore = true // 任一平台这一页取满，就认为还有下一页
				}
				list = append(list, got...)
			}(s)
		}
		wg.Wait()
		if len(list) == 0 && len(errs) > 0 {
			writeJSON(w, map[string]any{"ok": false, "error": strings.Join(errs, "；"), "list": []Song{}})
			return
		}
		list = dedupeSongs(list, limit)
	} else {
		got, err := p.searchOne(keyword, src, limit, page)
		if err != nil {
			writeJSON(w, map[string]any{"ok": false, "error": err.Error(), "list": []Song{}})
			return
		}
		list = got
		hasMore = len(got) >= limit
	}
	if list == nil {
		list = []Song{}
	}
	writeJSON(w, map[string]any{
		"ok": true, "list": list, "total": len(list),
		"source": src, "page": page, "has_more": hasMore,
	})
}

// dedupeSongs 按「歌名 + 歌手」去重并截断到 limit 条。
// 聚合搜索会把网易 / QQ / 酷狗同一首歌各返一次，不去重的话一页里
// 能看到三份《晴天》，翻页时还会重复出现。
func dedupeSongs(list []Song, limit int) []Song {
	if len(list) == 0 {
		return list
	}
	out := make([]Song, 0, len(list))
	seen := make(map[string]bool, len(list))
	for _, s := range list {
		key := strings.ToLower(strings.TrimSpace(s.Name)) + "|" +
			strings.ToLower(strings.TrimSpace(s.Singer))
		if seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, s)
		if limit > 0 && len(out) >= limit {
			break
		}
	}
	return out
}

func parseInt(s string) int {
	n := 0
	for _, c := range s {
		if c < '0' || c > '9' {
			return 0
		}
		n = n*10 + int(c-'0')
		if n > 100000 {
			return 0
		}
	}
	return n
}

// lrcTimeTag 匹配 LRC 时间戳行起始，如 [00:18.210] / [01:23] / [00:00.00]。
// 合法歌词至少有一行以它开头。用它把「503 HTML 页」「source not supported JSON」
// 等上游错误响应挡在歌词之外——聚合接口崩的时候会把错误页当 200 正文返回。
var lrcTimeTag = regexp.MustCompile(`(?m)^\[\d{1,3}:\d{1,2}(?:[.:]\d{1,3})?\]`)

func lyricLooksValid(lyric string) bool {
	return lrcTimeTag.MatchString(lyric) && len(ParseLRC(lyric)) > 0
}

// wyLyricDirect 直连网易取歌词（M22-r11）。
// 背景：原来的兜底只走聚合接口 music-api.gdstudio.xyz，那个站一挂（实测 503），
// 网易歌曲也一起没歌词——唱片大卡右侧就空了。设备本来就能直连 music.163.com
// 搜索/取榜单，这里加一条官方接口的直连路径，作为第一优先，聚合接口退居备份。
func (p *Player) wyLyricDirect(id string) string {
	if id == "" || strings.IndexFunc(id, func(r rune) bool { return r < '0' || r > '9' }) >= 0 {
		return ""
	}
	q := url.Values{}
	q.Set("id", id)
	q.Set("lv", "1")
	q.Set("kv", "1")
	q.Set("tv", "-1")
	b, err := p.getJSON("https://music.163.com/api/song/lyric?"+q.Encode(), wyHeaders, nil, "")
	if err != nil {
		return ""
	}
	var d struct {
		Lrc struct {
			Lyric string `json:"lyric"`
		} `json:"lrc"`
		Tlyric struct {
			Lyric string `json:"lyric"`
		} `json:"tlyric"`
	}
	if json.Unmarshal(b, &d) != nil {
		return ""
	}
	if lyricLooksValid(d.Lrc.Lyric) {
		return d.Lrc.Lyric
	}
	// 纯音乐/翻唱偶发只有翻译轨
	if lyricLooksValid(d.Tlyric.Lyric) {
		return d.Tlyric.Lyric
	}
	return ""
}

// fetchLyricFrom 从聚合接口取指定平台 ID 的歌词，并做合法性校验。
// 只接受含 LRC 时间戳行的内容；HTML / JSON 报错 / 空串一律返回 ""。
func (p *Player) fetchLyricFrom(platform, id string) string {
	if id == "" {
		return ""
	}
	// r44：这个站长期 429/503（实测每次白等 2.3 秒），熔断期内直接跳过。
	if aggBlocked() {
		return ""
	}
	q := url.Values{}
	q.Set("types", "lyric")
	q.Set("source", platform)
	q.Set("id", id)
	hreq, err := http.NewRequest(http.MethodGet, searchAPI+"?"+q.Encode(), nil)
	if err != nil {
		return ""
	}
	hreq.Header.Set("User-Agent", "Mozilla/5.0 (compatible; akucenter/1.0)")
	resp, err := p.fetchC.Do(hreq)
	if err != nil {
		aggTrip("请求失败")
		return ""
	}
	defer resp.Body.Close()
	// 429 / 5xx 是站点级故障，不是「这首没有歌词」，短路一段时间。
	if resp.StatusCode == 429 || resp.StatusCode >= 500 {
		aggTrip("HTTP " + strconv.Itoa(resp.StatusCode))
		return ""
	}
	b, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return ""
	}
	lyric := string(b)
	var obj struct {
		Lyric string `json:"lyric"`
	}
	if json.Unmarshal(b, &obj) == nil && obj.Lyric != "" {
		lyric = obj.Lyric
	}
	if !lyricLooksValid(lyric) {
		return ""
	}
	return lyric
}

// handleLyric 是音源脚本没有返回歌词时的兜底。
// 聚合接口当前只对 netease 有效，其它平台（kugou/kuwo/qq/mg）直接返回
// "source is not supported" JSON；偶发还会返回 503 HTML 页。二者旧版都被当成
// 歌词 ok:true 回包，屏幕上就显示不出歌词。策略：
//  1. 原平台有 ID 先试一次（仅 netease 通常有效），校验内容合法才用；
//  2. 失败则按「歌名 + 首位歌手」在网易检索同名曲目，用其 ID 取歌词；
//  3. 仍失败返回 ok:false，让前端据此显示「暂无歌词」而不是错误页。
func (p *Player) handleLyric(w http.ResponseWriter, r *http.Request) {
	qq := r.URL.Query()
	platform, ok := sourceMap[qq.Get("source")]
	if !ok {
		platform = "netease"
	}
	id := qq.Get("id")
	name := strings.TrimSpace(qq.Get("name"))
	singer := strings.TrimSpace(qq.Get("singer"))
	// r44：曲长用来排除「同名不同版本」的跨源候选（翻唱 / Live / DJ 版），
	// 没有也能取词，只是少一道校验。
	duration := parseInt(qq.Get("duration"))
	if id == "" && name == "" {
		writeJSON(w, map[string]any{"ok": false, "error": "缺少歌曲 id 或歌名"})
		return
	}

	// M22-r13：取词链路整体搬进 lyric_cache.go —— 结果按 source+id 缓存 6 小时，
	// 并发请求同一首时只打一次上游。前端可以在取链的同时先来问歌词（几 KB，快），
	// 命中缓存基本是「立刻」。cached=true 说明走的是缓存，前端可据此跳过二次校验。
	lyric, matched, cached := p.lyricLookup(platform, id, name, singer, duration)
	if lyric == "" {
		writeJSON(w, map[string]any{"ok": false, "error": "未取到可用歌词", "cached": cached})
		return
	}
	writeJSON(w, map[string]any{
		"ok": true, "lyric": lyric, "lines": ParseLRC(lyric), "matched": matched, "cached": cached,
	})
}

// handleMeta 是 r15 新增：起播后浏览器再把歌词/封面补齐推给设备。
// 起播关键路径只带 URL（歌词/封面在音源侧串行最长 12s），设备拿到链接立即开播，
// 后台拿到歌词后经此接口写入 state.Lines —— 屏幕渲染循环每帧从 mp.State() 读，
// 下一帧即可显示，无需重启播放。用 id+source 校验当前曲，避免切歌后旧歌词串台。
func (p *Player) handleMeta(w http.ResponseWriter, r *http.Request) {
	var req struct {
		ID     string `json:"id"`
		Source string `json:"source"`
		Lyric  string `json:"lyric"`
		Pic    string `json:"pic"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&req); err != nil {
		writeJSON(w, map[string]any{"ok": false, "error": "invalid body"})
		return
	}
	p.mu.Lock()
	cur := p.state.Song
	if cur == nil || !p.state.Playing ||
		(req.ID != "" && req.ID != cur.ID) ||
		(req.Source != "" && req.Source != cur.Source) {
		p.mu.Unlock()
		writeJSON(w, map[string]any{"ok": false, "error": "not current song"})
		return
	}
	updated := false
	if req.Lyric != "" && lyricLooksValid(req.Lyric) {
		cur.Lyric = req.Lyric
		p.state.Lines = ParseLRC(req.Lyric)
		updated = true
	}
	if req.Pic != "" {
		cur.Pic = req.Pic
		updated = true
	}
	st := p.snapshotLocked()
	p.mu.Unlock()
	if updated {
		p.notify(st) // 驱动屏幕下一帧带上新歌词
	}
	writeJSON(w, map[string]any{"ok": true, "lines": len(st.Lines), "updated": updated})
}

// ---------------- 内置兜底取链 ----------------

// 自定义音源的上游服务可能临时不可用（例如星海音源的令牌服务器 502）。
// 这时 Go 直接走公开聚合接口拿链接与歌词，保证播放器仍可用；
// 音源恢复后 Web 端仍优先使用自定义音源。
// qualityOrder 是全局唯一的音质排序（高 → 低），与 LX Music（lx-netease-music-mobile
// 的 QUALITY_RANK）保持一致。前端 music.js 里有一份同样的数值表，两边必须同序，
// 否则会出现「界面按 master 请求、服务端却按 hires 降档」的错位。
var qualityOrder = []string{
	"master", "atmos_plus", "atmos", "hires", "flac", "320k", "192k", "128k",
}

// qualityBR 是聚合站（gdstudio）的码率参数。无损组都填 740 —— 那个站只有一个
// 无损档，分不出 master / hires。它长期 503，这里只保留历史兜底。
var qualityBR = map[string]string{
	"master": "740", "atmos_plus": "740", "atmos": "740", "spatial": "740",
	"hires": "740", "flac": "740",
	"320k": "320", "192k": "192", "128k": "128",
}

// qualityRankOf 把档位名折算成排序值（越大越高）。旧别名一并认，避免老快照
// 里的 "sq" / "lossless" / "spatial" 变成「未知档位」。
func qualityRankOf(q string) int {
	switch strings.ToLower(strings.TrimSpace(q)) {
	case "master", "jymaster", "dsd":
		return 8
	case "atmos_plus", "spatial":
		return 7
	case "atmos", "sky":
		return 6
	case "hires", "hi-res", "hr":
		return 5
	case "flac", "lossless", "sq":
		return 4
	case "320k", "320":
		return 3
	case "192k", "192":
		return 2
	case "128k", "128":
		return 1
	}
	return 0
}

// qualityChannel 把档位归并到「实际会发出去的请求通道」：网易 / 聚合站对
// master / atmos / hires / flac 都只有一条无损通道，逐档重复请求只是多等几秒。
func qualityChannel(q string) string {
	switch qualityRankOf(q) {
	case 8, 7, 6, 5, 4:
		return "lossless"
	case 3:
		return "320k"
	case 2:
		return "192k"
	}
	return "128k"
}

// qualitySteps 把用户请求的档位展开成「逐级下降」的尝试链。
// 现场问题：选了 FLAC / Hi-Res，但那首歌在音源侧只有 320k，旧逻辑只试一次
// 请求档位（外加 320k 兜一次），取不到就整首失败——用户看到的是「不能播放」，
// 其实只是「这个档位没有」。现在从所选档位往下逐级试，拿到哪一档就用哪一档，
// 并在回包里带上实际档位。未指定档位按最高（master）走，与界面默认一致。
func qualitySteps(q string) []string {
	rank := qualityRankOf(q)
	if rank == 0 {
		rank = qualityRankOf("master")
	}
	out := make([]string, 0, len(qualityOrder))
	seen := make(map[string]bool, len(qualityOrder))
	for _, item := range qualityOrder {
		if qualityRankOf(item) > rank {
			continue
		}
		ch := qualityChannel(item)
		if seen[ch] {
			continue // 同一无损通道只请求一次
		}
		seen[ch] = true
		out = append(out, item)
	}
	if len(out) == 0 {
		return []string{"128k"}
	}
	return out
}

func (p *Player) gdGet(values url.Values) ([]byte, error) {
	return p.getJSON(searchAPI+"?"+values.Encode(), nil, nil, "")
}

func (p *Player) gdURL(id, br string) string {
	if id == "" {
		return ""
	}
	v := url.Values{}
	v.Set("types", "url")
	v.Set("source", "netease")
	v.Set("id", id)
	v.Set("br", br)
	b, err := p.gdGet(v)
	if err != nil {
		return ""
	}
	var d struct {
		URL string `json:"url"`
	}
	if json.Unmarshal(b, &d) != nil {
		return ""
	}
	return d.URL
}

func (p *Player) gdLyric(id string) string {
	if id == "" {
		return ""
	}
	v := url.Values{}
	v.Set("types", "lyric")
	v.Set("source", "netease")
	v.Set("id", id)
	b, err := p.gdGet(v)
	if err != nil {
		return ""
	}
	lyric := string(b)
	var obj struct {
		Lyric string `json:"lyric"`
	}
	if json.Unmarshal(b, &obj) == nil && obj.Lyric != "" {
		lyric = obj.Lyric
	}
	if !lyricLooksValid(lyric) {
		return "" // 过滤 503 HTML / "source not supported" JSON
	}
	return lyric
}

// fallbackResult 是兜底取链的结果，handleResolve 用它回包，
// 设备端物理按键切歌用它拿到带 URL / 歌词的 Song。
type fallbackResult struct {
	Song    Song
	UsedID  string
	Matched string
	BR      string
}

// wyBRLadder 是网易播放地址接口的码率阶梯（br 单位 bps）。
// 无损 999000 需要账号权限，免费曲只回 320000 及以下 —— 正好是「高分位没命中就降档」。
// 实际档位以回包的 level 为准（见 brLabel）：请求 999000 也可能只回 exhigh。
var wyBRLadder = []struct{ br, q string }{
	{"999000", "flac"},
	{"320000", "320k"},
	{"192000", "192k"},
	{"128000", "128k"},
}

func isDigits(s string) bool {
	if s == "" {
		return false
	}
	for _, c := range s {
		if c < '0' || c > '9' {
			return false
		}
	}
	return true
}

// brLabel 把网易回包里的 level / br / type 折算成界面档位名。
// 优先用 level：请求 999000 时免费曲往往只回 exhigh（320k mp3），
// 只看 br / type 会把「320k」误标成无损。level 缺失时才退回码率推断。
func brLabel(br int, typ, level string) string {
	switch strings.ToLower(strings.TrimSpace(level)) {
	case "jymaster", "master":
		return "master"
	case "sky", "atmos":
		return "atmos"
	case "hires":
		return "hires"
	case "lossless":
		return "flac"
	case "exhigh":
		return "320k"
	case "higher":
		return "192k"
	case "standard":
		return "128k"
	}
	if strings.EqualFold(typ, "flac") || br >= 900000 {
		return "flac"
	}
	switch {
	case br >= 300000:
		return "320k"
	case br >= 190000:
		return "192k"
	case br > 0:
		return "128k"
	}
	return "320k"
}

// wyDirectURL 走网易官方播放地址接口，按「请求档位 → 逐级下降」取链。
// 相比聚合站：不需要第三方服务、不返回试听片段（VIP 曲干脆回 404 / -110），
// 而且返回的 size 是真实文件大小，可以直接用来判断「是不是整首」。
func (p *Player) wyDirectURL(id, wantQ string) (string, string) {
	wantRank := qualityRankOf(wantQ)
	if wantRank == 0 {
		wantRank = qualityRankOf("master") // 未指定：按最高档往下找
	}
	for _, st := range wyBRLadder {
		if qualityRankOf(st.q) > wantRank {
			continue
		}
		v := url.Values{}
		v.Set("ids", "["+id+"]")
		v.Set("br", st.br)
		b, err := p.getJSON("https://music.163.com/api/song/enhance/player/url?"+v.Encode(),
			map[string]string{
				"Referer": "https://music.163.com/",
				// appver 让接口按「旧版客户端」返回直链，不带会要求登录态。
				"Cookie": "appver=2.0.2",
			}, nil, "")
		if err != nil {
			continue
		}
		var d struct {
			Data []struct {
				URL   string `json:"url"`
				Code  int    `json:"code"`
				Br    int    `json:"br"`
				Type  string `json:"type"`
				Level string `json:"level"`
				Size  int64  `json:"size"`
			} `json:"data"`
		}
		if json.Unmarshal(b, &d) != nil || len(d.Data) == 0 {
			continue
		}
		it := d.Data[0]
		if it.Code == 200 && strings.HasPrefix(it.URL, "http") && it.Size > 0 {
			// 注意：请求 999000 时接口可能只回 320000（免费曲没无损权限），
			// 档位以回包里的 level 为准，不能拿请求值当结果 —— 否则界面
			// 会显示无损、实际放的却是 320k mp3。
			return it.URL, brLabel(it.Br, it.Type, it.Level)
		}
	}
	return "", ""
}

// r59：高音质（无损及以上）取链后端。与网页「自定义音源」里的星海音源用的是
// 同一个接口：能按 master / hires / atmos / flac 原档位返回整首文件；而 Go 原来
// 走的网易公开接口（enhance/player/url，不带登录态）最多只回 320k。队列里预解析
// 的网易 CDN 链接约 16 分钟过期，自动续播/拖动触发重解析时，旧兜底会把「母带」
// 悄悄换成 320k，界面却还显示母带。高音质重解析必须先走这里，把档位守住。
// 可用环境变量 AKU_HQ_API 覆盖接口地址（域名更换时不用重编）。
const hqResolveAPI = "https://yy.kxwa.top/lx/api/"

var hqHTTPClient = &http.Client{Timeout: 8 * time.Second}

func hqResolveEndpoint() string {
	if v := strings.TrimSpace(os.Getenv("AKU_HQ_API")); v != "" {
		return v
	}
	return hqResolveAPI
}

// hqQualityParam 把内部档位名翻成高位取链接口认识的 quality 参数。
func hqQualityParam(q string) string {
	switch strings.ToLower(strings.TrimSpace(q)) {
	case "master", "jymaster", "dsd":
		return "master"
	case "atmos_plus":
		return "atmos_plus"
	case "atmos", "sky":
		return "atmos"
	case "spatial":
		return "spatial"
	case "hires", "hi-res", "hr":
		return "hires"
	case "flac", "lossless", "sq":
		return "flac"
	case "320k", "320":
		return "320k"
	case "192k", "192":
		return "192k"
	case "128k", "128":
		return "128k"
	}
	return ""
}

// hqSourceCode 把平台代码翻成取链后端使用的 source（tx→qq、mg→migu）。
func hqSourceCode(src string) string {
	switch strings.ToLower(strings.TrimSpace(src)) {
	case "wy":
		return "wy"
	case "tx":
		return "qq"
	case "mg":
		return "migu"
	case "kw":
		return "kw"
	case "kg":
		return "kg"
	case "qs":
		return "qs"
	}
	return ""
}

// hqResolveURL 按原档位向多档位取链后端要链接，返回 (直链, 实际档位)。
// 失败返回空串，调用方继续走原有兜底链；不在这里吞掉重试，避免拖慢过期恢复。
func (p *Player) hqResolveURL(s Song, wantQ string) (string, string) {
	bs := hqSourceCode(s.Source)
	q := hqQualityParam(wantQ)
	if bs == "" || q == "" || strings.TrimSpace(s.Name) == "" {
		return "", ""
	}
	songmid := strings.TrimSpace(s.Songmid)
	if songmid == "" {
		songmid = strings.TrimSpace(s.ID)
	}
	v := url.Values{}
	v.Set("source", bs)
	v.Set("quality", q)
	if bs == "kw" {
		// 酷我分支：后端按 songmid + albumId + mainHash 取链（与星海音源一致）。
		v.Set("songmid", songmid)
		if s.AlbumID != "" {
			v.Set("albumId", s.AlbumID)
		}
		if s.Hash != "" {
			v.Set("mainHash", s.Hash)
		}
	} else {
		v.Set("name", s.Name)
		v.Set("singer", s.Singer)
		v.Set("songmid", songmid)
		if s.Duration > 0 {
			v.Set("interval", strconv.Itoa(s.Duration))
		}
		v.Set("albumName", s.Album)
	}
	endpoint := hqResolveEndpoint()
	sep := "?"
	if strings.Contains(endpoint, "?") {
		sep = "&"
	}
	hreq, err := http.NewRequest(http.MethodGet, endpoint+sep+v.Encode(), nil)
	if err != nil {
		return "", ""
	}
	hreq.Header.Set("User-Agent", "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 Chrome/124.0 Safari/537.36")
	hreq.Header.Set("Accept", "application/json, text/plain, */*")
	resp, err := hqHTTPClient.Do(hreq)
	if err != nil {
		return "", ""
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", ""
	}
	b, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return "", ""
	}
	var d struct {
		Code    int    `json:"code"`
		URL     string `json:"url"`
		Quality string `json:"quality"`
		Format  string `json:"format"`
		Msg     string `json:"msg"`
	}
	if json.Unmarshal(b, &d) != nil || d.Code != 200 {
		return "", ""
	}
	link := strings.TrimSpace(d.URL)
	if !strings.HasPrefix(link, "http://") && !strings.HasPrefix(link, "https://") {
		return "", ""
	}
	got := brLabel(0, d.Format, d.Quality)
	if qualityRankOf(got) == 0 {
		got = q
	}
	return link, got
}

// resolveFallback 是兜底取链的唯一实现：网易直连取链；其它平台先按
// 「歌名 + 首位歌手」在网易检索同名曲目再取链。浏览器 / 机身按键共用。
// withLyric 决定要不要顺手把歌词也取回来：设备端按键 / 自动衔接需要（屏幕要显示），
// 浏览器路径不需要 —— 前端本来就并行取词并会推给设备，在这里同步取词只会让
// 「点歌到出声」多等一两秒（实测 0.3s → 3.8s）。
func (p *Player) resolveFallback(s Song, withLyric bool) (fallbackResult, error) {
	wantRank := qualityRankOf(s.Quality)
	// r59：无损及以上（母带 / 全景声 / Hi-Res / FLAC）先按原档位走高音质后端。
	// 旧兜底的网易公开接口不带登录态，最高只能回 320k；不先问这里，
	// 链接过期重解析就会把母带打成 320k。
	var hqLink, hqQ string
	if wantRank >= qualityRankOf("flac") {
		hqLink, hqQ = p.hqResolveURL(s, s.Quality)
		if hqLink != "" && qualityRankOf(hqQ) >= wantRank {
			out := s
			out.URL = hqLink
			out.Quality = hqQ
			out.ResolvedAt = time.Now().Unix()
			if withLyric && s.Source == "wy" && isDigits(s.ID) {
				if lyric := p.wyLyricDirect(s.ID); lyric != "" {
					out.Lyric = lyric
				}
			}
			return fallbackResult{Song: out, UsedID: s.ID, BR: qualityBR[hqQ]}, nil
		}
	}

	// r48：kw 源先试自己的直链。
	//
	// r16 下线了整条酷我兜底（VIP 曲只回 180KB 的试听片段），但
	// linkLooksComplete 早就按「字节/秒」把试听挡掉了 —— 免费曲本来就能
	// 拿到完整链，一起放弃太可惜。实测《三国恋》酷我 ID 556385645 返回
	// 4.47MB / 279s 的完整音频，而旧逻辑把它转去网易找同名原版（网易已下架），
	// 于是三首候选全灭，用户只看到「确认了却没播放」。
	// 拿到试听片段或接口失败时继续往下走网易兜底，行为与旧版一致。
	if rid := kuwoRID(s.Source, s.ID); rid != "" {
		if link := p.kuwoURL(rid, s.Duration); link != "" {
			// 高音质后端已经给到无损以上时，别被酷我直链的 320k 盖掉。
			if hqLink != "" && qualityRankOf(hqQ) > qualityRankOf("320k") {
				out := s
				out.URL = hqLink
				out.Quality = hqQ
				out.ResolvedAt = time.Now().Unix()
				return fallbackResult{Song: out, UsedID: s.ID, BR: qualityBR[hqQ]}, nil
			}
			out := s
			out.URL = link
			out.Quality = "320k"
			out.ResolvedAt = time.Now().Unix()
			if withLyric && out.Lyric == "" {
				out.Lyric = p.kuwoLyric(rid)
			}
			return fallbackResult{Song: out, UsedID: rid, BR: qualityBR["320k"]}, nil
		}
	}

	// r17：取链不再只赌一个档位。旧逻辑「请求档位 → 320k」两步，用户选 FLAC
	// 而源里只有 320k 时经常一步到位失败；现在按无损→320k→192k→128k 逐级降，
	// 取到哪档用哪档（实际档位回给前端显示）。
	steps := qualitySteps(s.Quality)

	// r16：酷我兜底已下线 —— 实测它只对免费曲给完整链，VIP/版权曲目一律回一个
	// 约 180KB 的试听文件（128k / 320k / flac 都是同一个文件），播出来就是
	// 「请前往酷我音乐 App 收听」。宁可如实报错让前端换源，也不能让设备放提示音。
	// 兜底现在只走网易直连：它对一部分歌仍然可用（实测《甲乙丙丁》《我好像在
	// 哪见过你》都能取到完整直链），失败时把错误原样抛给前端。

	// 最后才走网易（原路径，留作兜底：网易偶尔能回免费曲）。
	id, matched := s.ID, ""
	if s.Source != "wy" || id == "" {
		kw := fallbackKeyword(s)
		if kw == "" {
			return fallbackResult{}, errors.New("兜底取链缺少歌名")
		}
		// 聚合站（gdstudio）已 503，优先用网易官方搜索；
		// 官方也查不到时再退回聚合，留作历史兜底。
		list, err := p.searchNetease(kw, 10, 1)
		if err != nil || len(list) == 0 {
			list, err = p.searchGD(kw, 10, 1)
		}
		if err != nil || len(list) == 0 {
			return fallbackResult{}, errors.New("没有搜到同名歌曲，内置兜底取不到链接")
		}
		// r18：跨平台兜底绝不「拿相似歌顶替」。
		// 现场：点酷狗的《青花 (DJ版)》，兜底取了网易搜索结果第一条
		// 《青花 - 周传雄》就开播 —— 用户听到的是完全另一首歌，而且必然只有
		// 320k（原版有没有无损与 DJ 版无关）。现在要求「同名 + 同歌手 + 同版本
		// 标记」，拿不到就如实失败，让控制端换源或换歌。
		pick := pickNeteaseMatch(s, list)
		if pick == nil {
			return fallbackResult{}, fmt.Errorf("网易没有《%s》的同一版本（同名同歌手），不拿别的版本顶替",
				strings.TrimSpace(s.Name))
		}
		id = pick.ID
		if pick.Name != s.Name || pick.Singer != s.Singer {
			matched = pick.Name + " - " + pick.Singer
		}
	}
	link, usedBR, usedQ := "", "", ""

	// r17：先走网易官方「播放地址」接口（enhance/player/url）。
	// 聚合站 gdstudio 已长期 503，旧兜底实际上等于没有；这个接口不需要登录，
	// 免费曲直接回 CDN 直链，VIP 曲回 404 / -110 —— 正好用来做档位降级：
	// 999000(无损) → 320000 → 192000 → 128000，取到哪档算哪档。
	if link == "" && isDigits(id) {
		link, usedQ = p.wyDirectURL(id, s.Quality)
		if link != "" {
			usedBR = qualityBR[usedQ]
		}
	}

	// 网易直连没给（VIP / 版权曲）才轮到聚合站，留作历史兜底。
	if link == "" {
		for _, q := range steps {
			br := qualityBR[q]
			if br == "" {
				continue
			}
			if l := p.gdURL(id, br); l != "" {
				link, usedBR, usedQ = l, br, q
				break
			}
		}
	}
	if link == "" && hqLink != "" {
		// 旧链全灭但高音质后端给过低档链接：总比彻底失败强。
		link, usedQ, usedBR = hqLink, hqQ, qualityBR[hqQ]
	}
	if link == "" {
		return fallbackResult{}, fmt.Errorf("网易与聚合接口在 %s 各档位都未返回播放链接（歌曲可能需 VIP）",
			strings.Join(steps, " / "))
	}
	// 新高音质后端没达到所选档位、但比旧链结果高时，仍选更高质量的那条。
	if hqLink != "" && qualityRankOf(hqQ) > qualityRankOf(usedQ) {
		link, usedQ, usedBR = hqLink, hqQ, qualityBR[hqQ]
		matched = ""
	}
	out := s
	out.URL = link
	out.Quality = usedQ // 实际命中档位（可能低于用户所选）
	out.ResolvedAt = time.Now().Unix()
	if withLyric {
		// 先直连网易取词（几百毫秒，且不依赖聚合站）；失败再退回聚合站。
		lyric := p.wyLyricDirect(id)
		if lyric == "" {
			lyric = p.gdLyric(id)
		}
		if lyric != "" {
			out.Lyric = lyric
		}
	}
	return fallbackResult{Song: out, UsedID: id, Matched: matched, BR: usedBR}, nil
}

// versionWords 是歌名括号里常见的「版本标记」。
// 跨平台兜底时用它区分「同一首歌的不同版本」：DJ 版、Live、伴奏、钢琴版
// 在网易那边可能是另一首完全不同的音频，不能互相顶替。
var versionWords = []string{
	"dj", "live", "现场", "伴奏", "纯音乐", "钢琴", "remix", "女声", "男声",
	"粤语", "抖音", "片段", "cover", "翻唱", "加速", "降速", "acoustic", "instrumental",
}

var versionTagRE = regexp.MustCompile(`[\(（\[【]([^\)）\]】]*)[\)）\]】]`)

// versionTags 抽歌名里括号内的版本标记（只保留命中词表的）。
func versionTags(name string) map[string]bool {
	out := map[string]bool{}
	for _, m := range versionTagRE.FindAllStringSubmatch(name, -1) {
		inner := strings.ToLower(m[1])
		for _, w := range versionWords {
			if strings.Contains(inner, w) {
				out[w] = true
			}
		}
	}
	return out
}

// sameVersion 要求两首歌的版本标记集合完全一致。
// 原曲没有标记时，Live / DJ / 钢琴版都会被拒 —— 宁可没声音，也不放错版本。
func sameVersion(a, b string) bool {
	ta, tb := versionTags(a), versionTags(b)
	if len(ta) != len(tb) {
		return false
	}
	for k := range ta {
		if !tb[k] {
			return false
		}
	}
	return true
}

// pickNeteaseMatch 在网易候选里挑「同名 + 同歌手 + 同版本标记」的一条。
// 三条缺一不可：只看同名会把《青花》和《青花 (DJ版)》混为一谈，
// 只看歌手会放过换版本，只看版本会放过翻唱。
func pickNeteaseMatch(s Song, list []Song) *Song {
	for i := range list {
		c := &list[i]
		if !sameSong(s.Name, c.Name) {
			continue
		}
		if s.Singer != "" && !sameSinger(s.Singer, c.Singer) {
			continue
		}
		if !sameVersion(s.Name, c.Name) {
			continue
		}
		return c
	}
	return nil
}

// fallbackKeyword 拼「歌名 + 首位歌手」，跨源检索用。
func fallbackKeyword(s Song) string {
	kw := strings.TrimSpace(s.Name)
	if parts := strings.Split(s.Singer, " / "); len(parts) > 0 && strings.TrimSpace(parts[0]) != "" {
		kw += " " + strings.TrimSpace(parts[0])
	}
	return strings.TrimSpace(kw)
}

// ResolveFallback 供设备端物理按键切歌使用：浏览器不在线时也能给队列里的
// 下一首解析出可用链接与歌词。
func (p *Player) ResolveFallback(s Song) (Song, error) {
	r, err := p.resolveFallback(s, true)
	return r.Song, err
}

// handleResolve 是非网易平台 / 音源失效时的兜底：网易直连取链，
// 其它平台先按「歌名 + 歌手」在网易检索同名曲目再取链。
func (p *Player) handleResolve(w http.ResponseWriter, r *http.Request) {
	qq := r.URL.Query()
	s := Song{
		ID: qq.Get("id"), Name: strings.TrimSpace(qq.Get("name")),
		Singer: strings.TrimSpace(qq.Get("singer")),
		Source: qq.Get("source"), Quality: qq.Get("quality"),
		// Duration 用于校验取到的链接是不是「整首」——酷我对 VIP 曲目只回
		// 180KB 试听，没有时长就无法按字节/秒识别。
		Duration: parseInt(qq.Get("duration")),
	}
	// 浏览器路径不取词：前端 earlyLyricFor 已经并行在取，且会随起播推给设备。
	res, err := p.resolveFallback(s, false)
	if err != nil {
		writeJSON(w, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	writeJSON(w, map[string]any{
		"ok": true, "url": res.Song.URL, "lyric": res.Song.Lyric,
		"used_id": res.UsedID, "used_source": "wy", "br": res.BR,
		// quality 是实际命中的档位名（可能是降级后的），前端据此显示真实音质。
		"quality": res.Song.Quality, "matched": res.Matched,
	})
}

// ---------------- 本地流代理（给 GStreamer 用） ----------------

// refreshStreamURL 在检测到上游 CDN 链接过期（404/403/410）时，用当前歌曲
// 元数据走内置兜底重新取链，并热更新 p.stream.url。对正在播放的 GStreamer
// 透明——它下次 Range 请求就会拿到新链接。串行 + 节流 + 失败上限，避免
// 多个 Range 请求同时重解析把公开接口打爆。
// 返回更新后的 URL；失败返回空串。
func (p *Player) refreshStreamURL(token string) string {
	p.reResolveMu.Lock()
	defer p.reResolveMu.Unlock()

	p.mu.Lock()
	cur := p.stream
	p.mu.Unlock()
	if cur.token != token || cur.song.Name == "" {
		return ""
	}
	// 15 秒内已重解析过：直接复用当前 URL，不重复请求。
	if time.Since(p.reResolvedAt) < 15*time.Second && cur.url != "" {
		return cur.url
	}
	// 连续失败 3 次后放弃，避免失效歌曲反复打公开接口。
	if p.reResolveFail >= 3 {
		return ""
	}
	p.reResolvedAt = time.Now()

	// r59：重解析成功后同步更新流、当前曲和队列里的 URL/档位 ——
	// 后续 seek / 下一轮续播不再拿着旧链接，界面显示的档位也与真正在播的一致。
	apply := func(song Song, via string) {
		now := time.Now().Unix()
		var st State
		updated := false
		p.mu.Lock()
		if p.stream.token == token {
			p.stream.url = song.URL
			p.stream.song.URL = song.URL
			if song.Quality != "" {
				p.stream.song.Quality = song.Quality
			}
			p.stream.song.ResolvedAt = now
			if song.Lyric != "" {
				p.stream.song.Lyric = song.Lyric
			}
			if p.state.Song != nil && p.state.Song.ID == cur.song.ID && p.state.Song.Source == cur.song.Source {
				p.state.Song.URL = song.URL
				if song.Quality != "" {
					p.state.Song.Quality = song.Quality
				}
				p.state.Song.ResolvedAt = now
				if song.Lyric != "" {
					p.state.Song.Lyric = song.Lyric
					p.state.Lines = ParseLRC(song.Lyric)
				}
			}
			if p.state.Index >= 0 && p.state.Index < len(p.state.Queue) {
				q := &p.state.Queue[p.state.Index]
				if q.ID == cur.song.ID && q.Source == cur.song.Source {
					q.URL = song.URL
					if song.Quality != "" {
						q.Quality = song.Quality
					}
					q.ResolvedAt = now
				}
			}
			st = p.snapshotLocked()
			updated = true
		}
		p.mu.Unlock()
		if updated {
			p.notify(st)
			p.queueChanged()
		}
		log.Printf("[music] 上游链接过期，已自动重解析: %s · %s -> %s (%s)",
			cur.song.Name, cur.song.Quality, song.Quality, via)
	}

	curRank := qualityRankOf(cur.song.Quality)
	highQ := curRank >= qualityRankOf("flac")
	tryAlts := func() string {
		for _, alt := range cur.song.Alts {
			if alt == "" || alt == cur.url {
				continue
			}
			it := p.probeOne(alt)
			if !it.OK {
				continue
			}
			// 高音质请求不能为了「能播」悄悄切到有损备选；
			// 母带 / 高解析还要求实测规格不缩水（避免 192k 母带换成 48k 无损）。
			if highQ {
				if !it.Lossless {
					continue
				}
				if curRank >= qualityRankOf("hires") && (it.SampleRate < 96000 || it.Bits < 24) {
					continue
				}
			}
			p.reResolveFail = 0
			apply(Song{URL: alt, Quality: cur.song.Quality}, "备选链接")
			return alt
		}
		return ""
	}

	// r26：低档位（有损）先换「并发解析时已验活」的备选链接，快且准。
	// r59：高音质不先切备选 —— 队列回填的备选可能只是 320k，直接切就是降档；
	// 先按原档位重新取链，确实拿不到再退回备选。
	if !highQ {
		if alt := tryAlts(); alt != "" {
			return alt
		}
	}

	res, err := p.resolveFallback(cur.song, false)
	if err == nil && res.Song.URL != "" {
		p.reResolveFail = 0
		apply(res.Song, "按原档位重取")
		return res.Song.URL
	}
	if err != nil {
		p.reResolveFail++
		log.Printf("[music] 上游链接过期，重解析失败: %s (%v)", cur.song.Name, err)
	}
	if highQ {
		if alt := tryAlts(); alt != "" {
			return alt
		}
	}
	return ""
}

func (p *Player) handleStream(w http.ResponseWriter, r *http.Request) {
	token := r.URL.Query().Get("token")
	p.mu.Lock()
	cur := p.stream
	p.mu.Unlock()
	if token == "" || cur.token != token || cur.url == "" {
		http.Error(w, "stream expired", http.StatusNotFound)
		return
	}
	// r61：大曲渐进缓存 —— 当前曲正在由缓存下载线程写入本地大曲文件，直接
	// 从缓存文件按 offset 读（serveEntry，支持 Range/等新数据），不再向上游
	// 发起第二路请求（否则下载和播放流抢同一条带宽，正是 r31 的断音来源）。
	// 缓存未启用/条目失败/尚未拿到总长时返回 false，走下面的上游代理。
	if p.cache != nil {
		if e := p.cache.entryFor(cur.song); e != nil {
			if p.cache.serveEntry(w, r, e) {
				return
			}
		}
	}
	// fetch 构造一次带防盗链头的上游请求。抽成闭包，便于过期后重解析重试。
	fetch := func(raw string) (*http.Response, error) {
		upstream, err := safeURL(raw)
		if err != nil {
			return nil, err
		}
		hreq, err := http.NewRequestWithContext(r.Context(), http.MethodGet, upstream.String(), nil)
		if err != nil {
			return nil, err
		}
		// 防盗链常见要求：浏览器 UA + 同站 Referer。
		hreq.Header.Set("User-Agent", "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 Chrome/124.0 Safari/537.36")
		hreq.Header.Set("Accept", "*/*")
		if ref := r.URL.Query().Get("referer"); ref != "" {
			hreq.Header.Set("Referer", ref)
		} else {
			hreq.Header.Set("Referer", upstream.Scheme+"://"+upstream.Host+"/")
		}
		if v := r.Header.Get("Range"); v != "" {
			hreq.Header.Set("Range", v)
		}
		if v := r.Header.Get("If-Range"); v != "" {
			hreq.Header.Set("If-Range", v)
		}
		return p.streamC.Do(hreq)
	}

	resp, err := fetch(cur.url)
	if err != nil {
		http.Error(w, "上游音频不可达: "+err.Error(), http.StatusBadGateway)
		return
	}
	// M21-r13：网易 CDN 链接带时效（约 20 分钟），取链验活到真正开播 /
	// 拖动进度条之间可能有时间差，过期后上游回 404/403/410。此时用保存的
	// 歌曲元数据走内置兜底重新取链，热更新 p.stream.url 并重连一次，
	// 整个过程对 GStreamer 透明——它下次 Range 请求就拿到新链接。
	if resp.StatusCode == http.StatusNotFound ||
		resp.StatusCode == http.StatusForbidden ||
		resp.StatusCode == http.StatusGone {
		newURL := p.refreshStreamURL(token)
		if newURL != "" && newURL != cur.url {
			resp.Body.Close()
			resp, err = fetch(newURL)
			if err != nil {
				http.Error(w, "重解析后音频不可达: "+err.Error(), http.StatusBadGateway)
				return
			}
		}
	}
	defer resp.Body.Close()
	for _, k := range []string{"Content-Type", "Content-Length", "Content-Range", "Accept-Ranges", "Cache-Control"} {
		if v := resp.Header.Get(k); v != "" {
			w.Header().Set(k, v)
		}
	}
	// M21-r3：网易 CDN 支持 206 却不回 Accept-Ranges 头，GStreamer 需要这个
	// 声明才愿意做 seek；主动补上，让进度条跳转在设备端真正生效。
	if w.Header().Get("Accept-Ranges") == "" {
		w.Header().Set("Accept-Ranges", "bytes")
	}
	if w.Header().Get("Content-Type") == "" {
		w.Header().Set("Content-Type", "audio/mpeg")
	}
	// M21-r13：大块转发。io.Copy 默认 32KB buffer，在本地回环 + 单核 ARM 上
	// 每首歌要几千次 Read/Write syscall（内核态拷贝占比高）。加大到 128KB 后
	// syscall 次数降到 1/4，配合 akuplayer 关闭 queue2 下载缓冲，整机负载明显下降。
	buf := make([]byte, 128<<10)

	// 有些上游会忽略 Range 直接回 200：本地丢弃前缀并伪造成 206，
	// 这样 gst-play 的 --start-position 在不带 Range 的 CDN 上也能落到新位置。
	rangeStart, hasRange := parseRangeStart(r.Header.Get("Range"))
	if hasRange && rangeStart > 0 && resp.StatusCode == http.StatusOK && resp.ContentLength > rangeStart {
		total := resp.ContentLength
		if _, err := io.CopyN(io.Discard, resp.Body, rangeStart); err == nil {
			w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", rangeStart, total-1, total))
			w.Header().Set("Content-Length", strconv.FormatInt(total-rangeStart, 10))
			w.WriteHeader(http.StatusPartialContent)
			_, _ = io.CopyBuffer(w, resp.Body, buf)
			return
		}
	}
	w.WriteHeader(resp.StatusCode)
	_, _ = io.CopyBuffer(w, resp.Body, buf)
}

// parseRangeStart 只取单段 Range 的起点；多段 Range 交给上游原样处理。
func parseRangeStart(v string) (int64, bool) {
	if !strings.HasPrefix(v, "bytes=") {
		return 0, false
	}
	spec := strings.TrimPrefix(v, "bytes=")
	if c := strings.IndexByte(spec, ','); c >= 0 {
		spec = spec[:c]
	}
	dash := strings.IndexByte(spec, '-')
	if dash <= 0 {
		return 0, false
	}
	n, err := strconv.ParseInt(strings.TrimSpace(spec[:dash]), 10, 64)
	if err != nil || n < 0 {
		return 0, false
	}
	return n, true
}

func (p *Player) registerNet(m *http.ServeMux) {
	// 流式响应不能被短超时掐断，但仍要对「连上了却不返回头」设上限。
	p.streamC.Transport = &http.Transport{
		ResponseHeaderTimeout: 20 * time.Second,
		IdleConnTimeout:       60 * time.Second,
	}
	m.HandleFunc("POST /api/music/fetch", p.handleFetch)
	m.HandleFunc("POST /api/music/probe", p.handleProbe) // r10：并发探测真实码率，档位并列时择优
	m.HandleFunc("GET /api/music/search", p.handleSearch)
	m.HandleFunc("GET /api/music/lyric", p.handleLyric)
	m.HandleFunc("POST /api/music/meta", p.handleMeta) // r15：起播后异步补歌词/封面
	m.HandleFunc("GET /api/music/resolve", p.handleResolve)
	m.HandleFunc("GET /api/music/stream", p.handleStream)
	// 平台清单给 Web 端渲染筛选按钮。
	m.HandleFunc("GET /api/music/platforms", func(w http.ResponseWriter, r *http.Request) {
		type item struct {
			Code string `json:"code"`
			Name string `json:"name"`
			OK   bool   `json:"ok"`
		}
		list := []item{{Code: "all", Name: "聚合", OK: true}}
		for _, code := range searchSources {
			list = append(list, item{Code: code, Name: sourceName[code], OK: true})
		}
		writeJSON(w, map[string]any{"ok": true, "list": list})
	})
}
