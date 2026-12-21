package music

// M21-r2：排行榜 / 歌单。
//
// 抓法照 lxserver 的 /api/music/leaderboard/{boards,list} 与
// /api/music/songList/{tags,list,detail,search} 两段式：这里只负责拿
// 元数据（歌名 / 歌手 / 平台内 ID / hash），播放链接与歌词仍由
// 自定义音源脚本或 /api/music/resolve 兜底解析。
//
// 数据源全部是平台公开接口，aku 真机（ARMv7）已实测直连 200：
//   网易云 music.163.com/api/playlist/detail|list|catlist
//   QQ    c.y.qq.com/v8/fcg-bin/fcg_v8_toplist_cp.fcg
//         u.y.qq.com/cgi-bin/musicu.fcg (PlaylistSquare / GetRecommendWhole)
//         c.y.qq.com/qzone/fcg-bin/fcg_ucc_getcdinfo_byids_cp.fcg
//   酷狗  mobilecdnbj.kugou.com/api/v3/rank/song|api/v5/rank/list|api/v3/special/song
//         www2.kugou.kugou.com/yueku/v9/special/getSpecial
//   酷我  kbangserver.kuwo.cn/ksong.s、wapi.kuwo.cn、nplserver.kuwo.cn/pl.svc
//   咪咕  app.c.nf.migu.cn/MIGUM2.0/v1.0/content/querycontentbyId.do
//
// 不引入 Node / 任何第三方服务，也不实现平台私有加密（weapi / wbdCrypto /
// infSign），只取不需要签名的那部分。

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Board 是一个榜单（对应 lxserver leaderboard/boards 的 {id,name,bangid}）。
type Board struct {
	ID     string `json:"id"`
	Name   string `json:"name"`
	BangID string `json:"bangid"`
	Desc   string `json:"desc,omitempty"`
}

// Playlist 是一张歌单卡片（对应 lxserver songList/list 的返回项）。
type Playlist struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	Pic       string `json:"pic"`
	Author    string `json:"author"`
	Count     int    `json:"count"`
	PlayCount string `json:"play_count"`
	Desc      string `json:"desc"`
}

// ChartTag 是歌单分类（对应 lxserver songList/tags）。
type ChartTag struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

// 榜单清单（照 lxserver musicSdk/*/leaderboard.js 的 boardList / topList，
// 取常用的热门榜；酷狗会优先动态拉全量，静态表只作失败回退）。
var boardWY = []Board{
	{ID: "wy__19723756", Name: "飙升榜", BangID: "19723756"},
	{ID: "wy__3778678", Name: "热歌榜", BangID: "3778678"},
	{ID: "wy__3779629", Name: "新歌榜", BangID: "3779629"},
	{ID: "wy__2884035", Name: "原创榜", BangID: "2884035"},
	{ID: "wy__991319590", Name: "说唱榜", BangID: "991319590"},
	{ID: "wy__71384707", Name: "古典榜", BangID: "71384707"},
	{ID: "wy__1978921795", Name: "电音榜", BangID: "1978921795"},
	{ID: "wy__71385702", Name: "ACG榜", BangID: "71385702"},
	{ID: "wy__745956260", Name: "韩语榜", BangID: "745956260"},
	{ID: "wy__2250011882", Name: "抖音榜", BangID: "2250011882"},
	{ID: "wy__21845217", Name: "KTV唛榜", BangID: "21845217"},
	{ID: "wy__2809513713", Name: "欧美热歌榜", BangID: "2809513713"},
	{ID: "wy__5059642708", Name: "国风榜", BangID: "5059642708"},
	{ID: "wy__5059661515", Name: "民谣榜", BangID: "5059661515"},
	{ID: "wy__6723173524", Name: "网络热歌榜", BangID: "6723173524"},
	{ID: "wy__6886768100", Name: "中文DJ榜", BangID: "6886768100"},
}

var boardTX = []Board{
	{ID: "tx__4", Name: "流行指数榜", BangID: "4"},
	{ID: "tx__26", Name: "热歌榜", BangID: "26"},
	{ID: "tx__27", Name: "新歌榜", BangID: "27"},
	{ID: "tx__62", Name: "飙升榜", BangID: "62"},
	{ID: "tx__58", Name: "说唱榜", BangID: "58"},
	{ID: "tx__28", Name: "网络歌曲榜", BangID: "28"},
	{ID: "tx__5", Name: "内地榜", BangID: "5"},
	{ID: "tx__3", Name: "欧美榜", BangID: "3"},
	{ID: "tx__59", Name: "香港地区榜", BangID: "59"},
	{ID: "tx__16", Name: "韩国榜", BangID: "16"},
	{ID: "tx__60", Name: "抖快榜", BangID: "60"},
	{ID: "tx__29", Name: "影视金曲榜", BangID: "29"},
	{ID: "tx__17", Name: "日本榜", BangID: "17"},
	{ID: "tx__52", Name: "腾讯音乐人原创榜", BangID: "52"},
	{ID: "tx__36", Name: "K歌金曲榜", BangID: "36"},
	{ID: "tx__61", Name: "台湾地区榜", BangID: "61"},
	{ID: "tx__63", Name: "DJ舞曲榜", BangID: "63"},
	{ID: "tx__64", Name: "综艺新歌榜", BangID: "64"},
	{ID: "tx__65", Name: "国风热歌榜", BangID: "65"},
	{ID: "tx__72", Name: "动漫音乐榜", BangID: "72"},
	{ID: "tx__73", Name: "游戏音乐榜", BangID: "73"},
}

var boardKGFallback = []Board{
	{ID: "kg__8888", Name: "TOP500", BangID: "8888"},
	{ID: "kg__6666", Name: "飙升榜", BangID: "6666"},
	{ID: "kg__52144", Name: "抖音热歌榜", BangID: "52144"},
	{ID: "kg__52767", Name: "快手热歌榜", BangID: "52767"},
	{ID: "kg__24971", Name: "DJ热歌榜", BangID: "24971"},
	{ID: "kg__23784", Name: "网络红歌榜", BangID: "23784"},
	{ID: "kg__44412", Name: "说唱先锋榜", BangID: "44412"},
	{ID: "kg__31308", Name: "内地榜", BangID: "31308"},
	{ID: "kg__33160", Name: "电音榜", BangID: "33160"},
	{ID: "kg__31313", Name: "香港地区榜", BangID: "31313"},
	{ID: "kg__51341", Name: "民谣榜", BangID: "51341"},
	{ID: "kg__54848", Name: "台湾地区榜", BangID: "54848"},
	{ID: "kg__31310", Name: "欧美榜", BangID: "31310"},
	{ID: "kg__33162", Name: "ACG新歌榜", BangID: "33162"},
	{ID: "kg__51340", Name: "伤感榜", BangID: "51340"},
	{ID: "kg__33165", Name: "粤语金曲榜", BangID: "33165"},
	{ID: "kg__33161", Name: "古风新歌榜", BangID: "33161"},
}

var boardKW = []Board{
	{ID: "kw__93", Name: "飙升榜", BangID: "93"},
	{ID: "kw__16", Name: "热歌榜", BangID: "16"},
	{ID: "kw__17", Name: "新歌榜", BangID: "17"},
	{ID: "kw__158", Name: "抖音热歌榜", BangID: "158"},
	{ID: "kw__292", Name: "铃声榜", BangID: "292"},
	{ID: "kw__284", Name: "热评榜", BangID: "284"},
	{ID: "kw__290", Name: "ACG新歌榜", BangID: "290"},
	{ID: "kw__255", Name: "KTV点唱榜", BangID: "255"},
	{ID: "kw__278", Name: "古风音乐榜", BangID: "278"},
	{ID: "kw__242", Name: "电音榜", BangID: "242"},
	{ID: "kw__187", Name: "流行趋势榜", BangID: "187"},
	{ID: "kw__185", Name: "最强翻唱榜", BangID: "185"},
	{ID: "kw__26", Name: "经典怀旧榜", BangID: "26"},
	{ID: "kw__104", Name: "华语榜", BangID: "104"},
	{ID: "kw__182", Name: "粤语榜", BangID: "182"},
	{ID: "kw__22", Name: "欧美榜", BangID: "22"},
	{ID: "kw__184", Name: "韩语榜", BangID: "184"},
	{ID: "kw__183", Name: "日语榜", BangID: "183"},
	{ID: "kw__64", Name: "影视金曲榜", BangID: "64"},
	{ID: "kw__176", Name: "DJ嗨歌榜", BangID: "176"},
}

var boardMG = []Board{
	{ID: "mg__27553319", Name: "尖叫新歌榜", BangID: "27553319"},
	{ID: "mg__27186466", Name: "尖叫热歌榜", BangID: "27186466"},
	{ID: "mg__27553408", Name: "尖叫原创榜", BangID: "27553408"},
	{ID: "mg__75959118", Name: "音乐风向榜", BangID: "75959118"},
	{ID: "mg__76557036", Name: "彩铃分贝榜", BangID: "76557036"},
	{ID: "mg__76557745", Name: "会员臻爱榜", BangID: "76557745"},
	{ID: "mg__23189800", Name: "港台榜", BangID: "23189800"},
	{ID: "mg__23189399", Name: "内地榜", BangID: "23189399"},
	{ID: "mg__19190036", Name: "欧美榜", BangID: "19190036"},
	{ID: "mg__83176390", Name: "国风金曲榜", BangID: "83176390"},
}

var boardTable = map[string][]Board{
	"wy": boardWY, "tx": boardTX, "kg": boardKGFallback, "kw": boardKW, "mg": boardMG,
}

// boardSources / playlistSources 决定 Web 端平台按钮的可点状态。
var boardSources = []string{"wy", "tx", "kg", "kw", "mg"}
var playlistSources = []string{"wy", "tx", "kg", "kw"}

// 歌单分类：lxserver 的 weapi 分类接口需要私有加密，这里内置常用标签，
// 与网易云 /api/playlist/list 的 cat 参数一一对应。
var chartTags = []ChartTag{
	{ID: "", Name: "推荐"}, {ID: "华语", Name: "华语"}, {ID: "流行", Name: "流行"},
	{ID: "摇滚", Name: "摇滚"}, {ID: "民谣", Name: "民谣"}, {ID: "电子", Name: "电子"},
	{ID: "说唱", Name: "说唱"}, {ID: "轻音乐", Name: "轻音乐"}, {ID: "影视原声", Name: "影视"},
	{ID: "怀旧", Name: "怀旧"}, {ID: "ACG", Name: "ACG"}, {ID: "古风", Name: "古风"},
	{ID: "治愈", Name: "治愈"}, {ID: "学习", Name: "学习"}, {ID: "运动", Name: "运动"},
	{ID: "旅行", Name: "旅行"}, {ID: "下午茶", Name: "下午茶"},
}

// kgBoardsCache：酷狗全量榜单接口较慢，单核设备上缓存 10 分钟。
var (
	kgBoardsMu    sync.Mutex
	kgBoardsCache []Board
	kgBoardsAt    time.Time
)

// ---------------- JSON 小工具：平台返回的数字/字符串类型不统一 ----------------

func chartJSON(b []byte) (map[string]any, error) {
	var v map[string]any
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.UseNumber()
	if err := dec.Decode(&v); err != nil {
		return nil, err
	}
	return v, nil
}

func jObj(v any) map[string]any {
	if m, ok := v.(map[string]any); ok {
		return m
	}
	return nil
}

func jArr(v any) []any {
	if a, ok := v.([]any); ok {
		return a
	}
	return nil
}

func jStr(v any) string {
	switch t := v.(type) {
	case string:
		return t
	case json.Number:
		return t.String()
	case float64:
		return strconv.FormatFloat(t, 'f', -1, 64)
	case bool:
		return strconv.FormatBool(t)
	default:
		return ""
	}
}

// chartDuration 兼容 "208"、"00:04:16"、"04:16"、208000(毫秒) 等平台格式。
func chartDuration(v any) int {
	s := strings.TrimSpace(jStr(v))
	if strings.Contains(s, ":") {
		parts := strings.Split(s, ":")
		nums := make([]int, len(parts))
		ok := true
		for i, p := range parts {
			n, err := strconv.Atoi(strings.TrimSpace(p))
			if err != nil {
				ok = false
				break
			}
			nums[i] = n
		}
		if ok {
			if len(nums) == 3 {
				return nums[0]*3600 + nums[1]*60 + nums[2]
			}
			if len(nums) == 2 {
				return nums[0]*60 + nums[1]
			}
		}
	}
	n := jInt(v)
	if n > 10000 { // 毫秒
		n /= 1000
	}
	return n
}

func jInt(v any) int {
	switch t := v.(type) {
	case json.Number:
		n, _ := strconv.Atoi(t.String())
		return n
	case float64:
		return int(t)
	case string:
		n, _ := strconv.Atoi(strings.TrimSpace(t))
		return n
	default:
		return 0
	}
}

// jNames 取 [{name:"A"},{name:"B"}] 里的字段拼成 "A / B"。
func jNames(v any, key string) string {
	var out []string
	for _, it := range jArr(v) {
		if s := strings.TrimSpace(jStr(jObj(it)[key])); s != "" {
			out = append(out, s)
		}
	}
	return strings.Join(out, " / ")
}

func chartPage(list []Song, page, limit int) []Song {
	if page < 1 {
		page = 1
	}
	if limit < 1 {
		limit = 30
	}
	start := (page - 1) * limit
	if start >= len(list) {
		return []Song{}
	}
	end := start + limit
	if end > len(list) {
		end = len(list)
	}
	return list[start:end]
}

func chartLimit(r *http.Request) (int, int) {
	limit := parseInt(r.URL.Query().Get("limit"))
	if limit <= 0 || limit > 100 {
		limit = 30
	}
	page := parseInt(r.URL.Query().Get("page"))
	if page <= 0 || page > 50 {
		page = 1
	}
	return page, limit
}

var wyHeaders = map[string]string{"Referer": "https://music.163.com/"}
var qqHeaders = map[string]string{"Referer": "https://y.qq.com/"}
var mgHeaders = map[string]string{
	"Referer": "https://app.c.nf.migu.cn/", "channel": "0146921",
}

// ---------------- 排行榜 ----------------

func (p *Player) handleChartPlatforms(w http.ResponseWriter, r *http.Request) {
	type item struct {
		Code string `json:"code"`
		Name string `json:"name"`
	}
	board, pl := make([]item, 0, len(boardSources)), make([]item, 0, len(playlistSources))
	for _, c := range boardSources {
		board = append(board, item{Code: c, Name: sourceName[c]})
	}
	for _, c := range playlistSources {
		pl = append(pl, item{Code: c, Name: sourceName[c]})
	}
	writeJSON(w, map[string]any{"ok": true, "board": board, "playlist": pl})
}

func (p *Player) handleBoards(w http.ResponseWriter, r *http.Request) {
	src := r.URL.Query().Get("source")
	list, ok := boardTable[src]
	if !ok {
		writeJSON(w, map[string]any{"ok": false, "error": "不支持的平台：" + src, "list": []Board{}})
		return
	}
	if src == "kg" {
		if got, err := p.kgBoards(); err == nil && len(got) > 0 {
			list = got
		}
	}
	name := ""
	for _, b := range list {
		if b.BangID == r.URL.Query().Get("bangid") {
			name = b.Name
			break
		}
	}
	writeJSON(w, map[string]any{"ok": true, "source": src, "name": name, "list": list, "total": len(list)})
}

func (p *Player) kgBoards() ([]Board, error) {
	kgBoardsMu.Lock()
	defer kgBoardsMu.Unlock()
	if len(kgBoardsCache) > 0 && time.Since(kgBoardsAt) < 10*time.Minute {
		return kgBoardsCache, nil
	}
	u := "http://mobilecdnbj.kugou.com/api/v5/rank/list?version=9108&plat=0&showtype=2&parentid=0&apiver=6&area_code=1&withsong=1"
	b, err := p.getJSON(u, nil, nil, "")
	if err != nil {
		return nil, err
	}
	root, err := chartJSON(b)
	if err != nil {
		return nil, err
	}
	var list []Board
	for _, it := range jArr(jObj(root["data"])["info"]) {
		m := jObj(it)
		id := jStr(m["rankid"])
		name := jStr(m["rankname"])
		if id == "" || name == "" {
			continue
		}
		list = append(list, Board{ID: "kg__" + id, Name: name, BangID: id})
	}
	if len(list) == 0 {
		return nil, fmt.Errorf("酷狗榜单清单为空")
	}
	kgBoardsCache, kgBoardsAt = list, time.Now()
	return list, nil
}

func (p *Player) handleBoardList(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	src, bangid := q.Get("source"), strings.TrimSpace(q.Get("bangid"))
	if _, ok := boardTable[src]; !ok {
		writeJSON(w, map[string]any{"ok": false, "error": "不支持的平台：" + src, "list": []Song{}})
		return
	}
	if bangid == "" {
		writeJSON(w, map[string]any{"ok": false, "error": "缺少榜单 ID", "list": []Song{}})
		return
	}
	page, limit := chartLimit(r)
	list, total, name, err := p.boardSongs(src, bangid, page, limit)
	if err != nil {
		writeJSON(w, map[string]any{"ok": false, "error": err.Error(), "list": []Song{}})
		return
	}
	if list == nil {
		list = []Song{}
	}
	writeJSON(w, map[string]any{
		"ok": true, "source": src, "bangid": bangid, "name": name,
		"list": list, "total": total, "page": page, "limit": limit,
	})
}

func (p *Player) boardSongs(src, bangid string, page, limit int) ([]Song, int, string, error) {
	switch src {
	case "wy":
		list, total, info, err := p.wyPlaylistDetail(bangid, page, limit)
		return list, total, info.Name, err
	case "tx":
		return p.txBoardSongs(bangid, page, limit)
	case "kg":
		return p.kgBoardSongs(bangid, page, limit)
	case "kw":
		return p.kwBoardSongs(bangid, page, limit)
	case "mg":
		return p.mgBoardSongs(bangid, page, limit)
	}
	return nil, 0, "", fmt.Errorf("不支持的平台：%s", src)
}

func (p *Player) txBoardSongs(bangid string, page, limit int) ([]Song, int, string, error) {
	u := "https://c.y.qq.com/v8/fcg-bin/fcg_v8_toplist_cp.fcg?" + url.Values{
		"topid": {bangid}, "format": {"json"}, "inCharset": {"utf-8"}, "outCharset": {"utf-8"},
	}.Encode()
	b, err := p.getJSON(u, qqHeaders, nil, "")
	if err != nil {
		return nil, 0, "", err
	}
	root, err := chartJSON(b)
	if err != nil {
		return nil, 0, "", err
	}
	var list []Song
	for _, it := range jArr(root["songlist"]) {
		d := jObj(jObj(it)["data"])
		if len(d) == 0 {
			continue
		}
		mid := jStr(d["songmid"])
		if mid == "" {
			continue
		}
		list = append(list, Song{
			ID: jStr(d["songid"]), Songmid: mid, Name: jStr(d["songname"]),
			Singer: jNames(d["singer"], "name"), Album: jStr(d["albumname"]),
			AlbumID: jStr(d["albummid"]), Source: "tx", Duration: jInt(d["interval"]),
		})
	}
	name := jStr(root["topinfo"])
	if name == "" {
		for _, b := range boardTX {
			if b.BangID == bangid {
				name = b.Name
				break
			}
		}
	}
	return chartPage(list, page, limit), len(list), name, nil
}

func (p *Player) kgBoardSongs(bangid string, page, limit int) ([]Song, int, string, error) {
	v := url.Values{}
	v.Set("version", "9108")
	v.Set("ranktype", "1")
	v.Set("plat", "0")
	v.Set("pagesize", strconv.Itoa(limit))
	v.Set("area_code", "1")
	v.Set("page", strconv.Itoa(page))
	v.Set("rankid", bangid)
	v.Set("with_res_tag", "0")
	v.Set("show_portrait_mv", "1")
	b, err := p.getJSON("http://mobilecdnbj.kugou.com/api/v3/rank/song?"+v.Encode(), nil, nil, "")
	if err != nil {
		return nil, 0, "", err
	}
	root, err := chartJSON(b)
	if err != nil {
		return nil, 0, "", err
	}
	data := jObj(root["data"])
	list := kgSongs(jArr(data["info"]))
	total := jInt(data["total"])
	if total < len(list) {
		total = len(list)
	}
	name := ""
	for _, b := range boardKGFallback {
		if b.BangID == bangid {
			name = b.Name
			break
		}
	}
	return list, total, name, nil
}

// kgSongs 同时服务酷狗榜单与酷狗狗单（两者 info[] 结构相同）。
func kgSongs(raw []any) []Song {
	out := make([]Song, 0, len(raw))
	for _, it := range raw {
		m := jObj(it)
		id := jStr(m["audio_id"])
		name := jStr(m["songname"])
		singer := jNames(m["authors"], "author_name")
		if name == "" {
			// 歌单详情接口只有 filename「歌手 - 歌名」，榜单接口才有
			// songname + authors，这里做一次兼容拆分。
			fn := jStr(m["filename"])
			if idx := strings.Index(fn, " - "); idx > 0 {
				if singer == "" {
					singer = strings.TrimSpace(fn[:idx])
				}
				name = strings.TrimSpace(fn[idx+3:])
			} else {
				name = fn
			}
		}
		if id == "" && name == "" {
			continue
		}
		hash := jStr(m["320hash"])
		if hash == "" {
			hash = jStr(m["hash"])
		}
		out = append(out, Song{
			ID: id, Songmid: id, Hash: hash, Name: name, Singer: singer,
			Album: jStr(m["remark"]), AlbumID: jStr(m["album_id"]),
			Source: "kg", Duration: jInt(m["duration"]),
		})
	}
	return out
}

func (p *Player) kwBoardSongs(bangid string, page, limit int) ([]Song, int, string, error) {
	v := url.Values{}
	v.Set("from", "pc")
	v.Set("fmt", "json")
	v.Set("pn", strconv.Itoa(page-1))
	v.Set("rn", strconv.Itoa(limit))
	v.Set("type", "bang")
	v.Set("data", "content")
	v.Set("id", bangid)
	v.Set("show_copyright_off", "0")
	v.Set("pcmp4", "1")
	v.Set("isbang", "1")
	b, err := p.getJSON("http://kbangserver.kuwo.cn/ksong.s?"+v.Encode(), nil, nil, "")
	if err != nil {
		return nil, 0, "", err
	}
	root, err := chartJSON(b)
	if err != nil {
		return nil, 0, "", err
	}
	list := kwSongs(jArr(root["musiclist"]))
	total := jInt(root["num"])
	if total < len(list) {
		total = len(list)
	}
	return list, total, jStr(root["name"]), nil
}

func kwSongs(raw []any) []Song {
	out := make([]Song, 0, len(raw))
	for _, it := range raw {
		m := jObj(it)
		id := jStr(m["id"])
		name := jStr(m["name"])
		if name == "" {
			name = jStr(m["displaysongname"])
		}
		if name == "" {
			name = jStr(m["FSONGNAME"])
		}
		if id == "" && name == "" {
			continue
		}
		singer := jStr(m["artist"])
		if singer == "" {
			singer = jStr(m["FARTIST"])
		}
		album := jStr(m["album"])
		if album == "" {
			album = jStr(m["FALBUM"])
		}
		dur := jInt(m["song_duration"])
		if dur <= 0 {
			dur = chartDuration(m["duration"])
		}
		out = append(out, Song{
			ID: id, Songmid: id, Name: name, Singer: singer, Album: album,
			AlbumID: jStr(m["albumid"]), Source: "kw", Duration: dur,
		})
	}
	return out
}

func (p *Player) mgBoardSongs(bangid string, page, limit int) ([]Song, int, string, error) {
	u := "https://app.c.nf.migu.cn/MIGUM2.0/v1.0/content/querycontentbyId.do?" + url.Values{
		"columnId": {bangid}, "needAll": {"0"},
	}.Encode()
	b, err := p.getJSON(u, mgHeaders, nil, "")
	if err != nil {
		return nil, 0, "", err
	}
	root, err := chartJSON(b)
	if err != nil {
		return nil, 0, "", err
	}
	col := jObj(root["columnInfo"])
	var list []Song
	for _, it := range jArr(col["contents"]) {
		m := jObj(jObj(it)["objectInfo"])
		name := jStr(m["songName"])
		if name == "" {
			continue
		}
		id := jStr(m["songId"])
		if id == "" {
			id = jStr(m["contentId"])
		}
		list = append(list, Song{
			ID: id, Songmid: jStr(m["contentId"]), Name: name,
			Singer: jStr(m["singer"]), Album: jStr(m["album"]),
			AlbumID: jStr(m["albumId"]), Source: "mg",
			Duration: chartDuration(m["length"]),
		})
	}
	return chartPage(list, page, limit), len(list), jStr(col["columnTitle"]), nil
}

// ---------------- 歌单 ----------------

func (p *Player) handleChartTags(w http.ResponseWriter, r *http.Request) {
	src := r.URL.Query().Get("source")
	if src == "" {
		src = "wy"
	}
	list := chartTags
	if src != "wy" {
		// 其它平台的分类接口要签名，只给「推荐 / 最新」两个排序选项。
		list = []ChartTag{{ID: "", Name: "推荐"}}
	}
	writeJSON(w, map[string]any{
		"ok": true, "source": src, "list": list,
		"sort": []ChartTag{{ID: "hot", Name: "最热"}, {ID: "new", Name: "最新"}},
	})
}

func (p *Player) handlePlaylistList(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	src, tag, sortID := q.Get("source"), q.Get("tagId"), q.Get("sortId")
	if src == "" {
		src = "wy"
	}
	if _, ok := sourceMap[src]; !ok || !inList(src, playlistSources) {
		writeJSON(w, map[string]any{"ok": false, "error": "该平台暂未开放歌单：" + src, "list": []Playlist{}})
		return
	}
	page, limit := chartLimit(r)
	list, total, err := p.playlistList(src, tag, sortID, page, limit)
	if err != nil {
		writeJSON(w, map[string]any{"ok": false, "error": err.Error(), "list": []Playlist{}})
		return
	}
	if list == nil {
		list = []Playlist{}
	}
	writeJSON(w, map[string]any{
		"ok": true, "source": src, "list": list, "total": total, "page": page, "limit": limit,
	})
}

func inList(s string, list []string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}

func (p *Player) playlistList(src, tag, sortID string, page, limit int) ([]Playlist, int, error) {
	switch src {
	case "wy":
		return p.wyPlaylists(tag, sortID, page, limit)
	case "tx":
		return p.txPlaylists(page, limit)
	case "kg":
		return p.kgPlaylists(sortID, page, limit)
	case "kw":
		return p.kwPlaylists(tag, sortID, page, limit)
	}
	return nil, 0, fmt.Errorf("该平台暂未开放歌单：%s", src)
}

func (p *Player) wyPlaylists(tag, sortID string, page, limit int) ([]Playlist, int, error) {
	order := "hot"
	if sortID == "new" {
		order = "new"
	}
	v := url.Values{}
	v.Set("cat", tag)
	v.Set("order", order)
	v.Set("limit", strconv.Itoa(limit))
	v.Set("offset", strconv.Itoa((page-1)*limit))
	b, err := p.getJSON("https://music.163.com/api/playlist/list?"+v.Encode(), wyHeaders, nil, "")
	if err != nil {
		return nil, 0, err
	}
	root, err := chartJSON(b)
	if err != nil {
		return nil, 0, err
	}
	var list []Playlist
	for _, it := range jArr(root["playlists"]) {
		m := jObj(it)
		id := jStr(m["id"])
		if id == "" {
			continue
		}
		list = append(list, Playlist{
			ID: id, Name: jStr(m["name"]), Pic: jStr(m["coverImgUrl"]),
			Author: jStr(jObj(m["creator"])["nickname"]), Count: jInt(m["trackCount"]),
			PlayCount: jStr(m["playCount"]),
		})
	}
	total := jInt(root["total"])
	if total < len(list) {
		total = len(list)
	}
	return list, total, nil
}

func (p *Player) txPlaylists(page, limit int) ([]Playlist, int, error) {
	payload := map[string]any{
		"comm": map[string]any{"cv": 1602, "ct": 20},
		"playlist": map[string]any{
			"module": "music.playlist.PlaylistSquare",
			"method": "GetRecommendWhole",
			"param": map[string]any{
				"IsReqFeed": true,
				"FeedReq":   map[string]any{"From": (page - 1) * limit, "Size": limit},
			},
		},
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return nil, 0, err
	}
	u := "https://u.y.qq.com/cgi-bin/musicu.fcg?format=json&data=" + url.QueryEscape(string(body))
	b, err := p.getJSON(u, qqHeaders, nil, "")
	if err != nil {
		return nil, 0, err
	}
	root, err := chartJSON(b)
	if err != nil {
		return nil, 0, err
	}
	feed := jObj(jObj(jObj(root["playlist"])["data"])["FeedRsp"])
	var list []Playlist
	for _, it := range jArr(feed["List"]) {
		basic := jObj(jObj(jObj(it)["Playlist"])["basic"])
		id := jStr(basic["tid"])
		if id == "" {
			continue
		}
		cover := jObj(basic["cover"])
		pic := jStr(cover["medium_url"])
		if pic == "" {
			pic = jStr(cover["default_url"])
		}
		list = append(list, Playlist{
			ID: id, Name: jStr(basic["title"]), Pic: pic,
			Author: jStr(jObj(basic["creator"])["nick"]), Count: jInt(basic["song_cnt"]),
			PlayCount: jStr(basic["play_cnt"]), Desc: jStr(basic["desc"]),
		})
	}
	total := jInt(feed["FromLimit"])
	if total < len(list) {
		total = len(list)
	}
	return list, total, nil
}

func (p *Player) kgPlaylists(sortID string, page, limit int) ([]Playlist, int, error) {
	t := "5"
	if sortID == "new" {
		t = "3"
	}
	// 参数顺序和 Referer 保持一致：这个老 CDN 对重排后的查询串会回 404。
	u := "http://www2.kugou.kugou.com/yueku/v9/special/getSpecial?is_ajax=1&cdn=cdn&t=" +
		url.QueryEscape(t) + "&c=&p=" + strconv.Itoa(page)
	hdr := map[string]string{"Referer": "http://www2.kugou.com/"}
	b, err := p.getJSON(u, hdr, nil, "")
	if err != nil {
		// 这个老 CDN 偶发把复用连接判成 404；清掉空闲连接后重试一次，
		// 与天气重试修 keep-alive 旧连接是同一个坑。
		p.fetchC.CloseIdleConnections()
		b, err = p.getJSON(u, hdr, nil, "")
	}
	if err != nil {
		return nil, 0, err
	}
	root, err := chartJSON(b)
	if err != nil {
		return nil, 0, err
	}
	var list []Playlist
	for _, it := range jArr(root["special_db"]) {
		m := jObj(it)
		id := jStr(m["specialid"])
		if id == "" {
			continue
		}
		list = append(list, Playlist{
			ID: id, Name: jStr(m["specialname"]), Pic: jStr(m["img"]),
			Author: jStr(m["nickname"]), Count: jInt(m["song_count"]),
			PlayCount: jStr(m["total_play_count"]), Desc: jStr(m["intro"]),
		})
	}
	if len(list) > limit {
		list = list[:limit]
	}
	return list, len(list), nil
}

func (p *Player) kwPlaylists(tag, sortID string, page, limit int) ([]Playlist, int, error) {
	order := "hot"
	if sortID == "new" {
		order = "new"
	}
	v := url.Values{}
	v.Set("loginUid", "0")
	v.Set("loginSid", "0")
	v.Set("appUid", "76039576")
	v.Set("pn", strconv.Itoa(page))
	v.Set("rn", strconv.Itoa(limit))
	v.Set("order", order)
	endpoint := "http://wapi.kuwo.cn/api/pc/classify/playlist/getRcmPlayList?" + v.Encode()
	if tag != "" {
		v.Set("id", tag)
		endpoint = "http://wapi.kuwo.cn/api/pc/classify/playlist/getTagPlayList?" + v.Encode()
	}
	b, err := p.getJSON(endpoint, nil, nil, "")
	if err != nil {
		return nil, 0, err
	}
	root, err := chartJSON(b)
	if err != nil {
		return nil, 0, err
	}
	data := jObj(root["data"])
	var list []Playlist
	for _, it := range jArr(data["data"]) {
		m := jObj(it)
		id := jStr(m["id"])
		if id == "" {
			continue
		}
		list = append(list, Playlist{
			ID: id, Name: jStr(m["name"]), Pic: jStr(m["img"]),
			Author: jStr(m["uname"]), Count: jInt(m["total"]),
			PlayCount: jStr(m["listencnt"]), Desc: jStr(m["desc"]),
		})
	}
	return list, jInt(data["total"]), nil
}

func (p *Player) handlePlaylistDetail(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	src, id := q.Get("source"), strings.TrimSpace(q.Get("id"))
	if id == "" {
		writeJSON(w, map[string]any{"ok": false, "error": "缺少歌单 ID", "list": []Song{}})
		return
	}
	page, limit := chartLimit(r)
	list, total, info, err := p.playlistDetail(src, id, page, limit)
	if err != nil {
		writeJSON(w, map[string]any{"ok": false, "error": err.Error(), "list": []Song{}})
		return
	}
	if list == nil {
		list = []Song{}
	}
	writeJSON(w, map[string]any{
		"ok": true, "source": src, "id": id, "info": info,
		"list": list, "total": total, "page": page, "limit": limit,
	})
}

func (p *Player) playlistDetail(src, id string, page, limit int) ([]Song, int, Playlist, error) {
	switch src {
	case "wy", "":
		return p.wyPlaylistDetail(id, page, limit)
	case "tx":
		return p.txPlaylistDetail(id, page, limit)
	case "kg":
		return p.kgPlaylistDetail(id, page, limit)
	case "kw":
		return p.kwPlaylistDetail(id, page, limit)
	}
	return nil, 0, Playlist{}, fmt.Errorf("该平台暂未开放歌单详情：%s", src)
}

// wyPlaylistDetail 同时服务「网易排行榜」与「网易歌单」。
//
// r41（M22）：网易把 /api/playlist/detail 对「用户歌单」收紧成只回前 10 首
// （trackCount 仍是真实总数，tracks 只有 10 条），前端因此只看到 10 首、
// 分页也算不出第二页。这里改成双层：
//  1. 先用 v6/playlist/detail：榜单会一次给全量 tracks，用户歌单给全量
//     trackIds + 前 10 条 tracks；
//  2. 需要的那一页超出 tracks 覆盖范围时，按 trackIds 切片走
//     /api/song/detail 批量换元数据（一次最多 100 条，正好覆盖一页）。
// v6 失败再退回旧接口，保证榜单这条本来就好的路不受影响。
func (p *Player) wyPlaylistDetail(id string, page, limit int) ([]Song, int, Playlist, error) {
	if list, total, info, err := p.wyDetailV6(id, page, limit); err == nil {
		return list, total, info, nil
	}
	return p.wyDetailLegacy(id, page, limit)
}

// wyDetailV6 用 v6 接口拿「全量 trackIds + 已展开的 tracks」，按页拼装。
func (p *Player) wyDetailV6(id string, page, limit int) ([]Song, int, Playlist, error) {
	q := url.Values{"id": {id}, "n": {"1000"}}
	b, err := p.getJSON("https://music.163.com/api/v6/playlist/detail?"+q.Encode(), wyHeaders, nil, "")
	if err != nil {
		return nil, 0, Playlist{}, err
	}
	root, err := chartJSON(b)
	if err != nil {
		return nil, 0, Playlist{}, err
	}
	if jInt(root["code"]) != 200 {
		return nil, 0, Playlist{}, fmt.Errorf("网易歌单接口异常（code=%s）", jStr(root["code"]))
	}
	pl := jObj(root["playlist"])
	if pl == nil {
		return nil, 0, Playlist{}, fmt.Errorf("网易未返回该歌单")
	}
	tracks := jArr(pl["tracks"])
	ids := make([]string, 0, len(jArr(pl["trackIds"])))
	for _, it := range jArr(pl["trackIds"]) {
		if s := jStr(jObj(it)["id"]); s != "" {
			ids = append(ids, s)
		}
	}
	total := len(ids)
	if total == 0 {
		total = jInt(pl["trackCount"])
	}
	if total == 0 {
		total = len(tracks)
	}
	info := Playlist{
		ID: id, Name: jStr(pl["name"]), Pic: jStr(pl["coverImgUrl"]),
		Author: jStr(jObj(pl["creator"])["nickname"]), Count: jInt(pl["trackCount"]),
		PlayCount: jStr(pl["playCount"]), Desc: jStr(pl["description"]),
	}
	if info.Count < total {
		info.Count = total
	}
	if page < 1 {
		page = 1
	}
	if limit < 1 {
		limit = 30
	}
	start := (page - 1) * limit
	if start >= total {
		return []Song{}, total, info, nil
	}
	end := start + limit
	if end > total {
		end = total
	}
	// tracks 够长（榜单 / 短歌单）：直接切片，省一次请求。
	if len(tracks) >= end {
		return wySongsFromTracks(tracks[start:end]), total, info, nil
	}
	// tracks 被截断（用户歌单只给 10 条）：只补这一页需要的 ID。
	if len(ids) >= end {
		if songs, err := p.wySongsByIDs(ids[start:end]); err == nil && len(songs) > 0 {
			return songs, total, info, nil
		}
	}
	// song/detail 也失败时，把手里已有的部分交回去，至少不是空列表。
	return chartPage(wySongsFromTracks(tracks), page, limit), total, info, nil
}

func wySongsFromTracks(tracks []any) []Song {
	list := make([]Song, 0, len(tracks))
	for _, it := range tracks {
		m := jObj(it)
		songID := jStr(m["id"])
		if songID == "" {
			continue
		}
		list = append(list, Song{
			ID: songID, Songmid: songID, Name: jStr(m["name"]),
			Singer:  jNames(m["artists"], "name"),
			Album:   jStr(jObj(m["album"])["name"]),
			AlbumID: jStr(jObj(m["album"])["id"]), Source: "wy",
			Duration: jInt(m["duration"]) / 1000,
			Pic:      jStr(jObj(m["album"])["picId"]),
		})
	}
	return list
}

// wySongsByIDs 批量换歌曲元数据（/api/song/detail 一次最多 100 个 ID），
// 返回顺序按传入的 ids 对齐——接口回包的顺序不保证。
func (p *Player) wySongsByIDs(ids []string) ([]Song, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	if len(ids) > 100 {
		ids = ids[:100]
	}
	raw, _ := json.Marshal(ids)
	q := url.Values{"ids": {string(raw)}}
	b, err := p.getJSON("https://music.163.com/api/song/detail?"+q.Encode(), wyHeaders, nil, "")
	if err != nil {
		return nil, err
	}
	root, err := chartJSON(b)
	if err != nil {
		return nil, err
	}
	byID := make(map[string]Song, len(ids))
	for _, it := range jArr(root["songs"]) {
		m := jObj(it)
		sid := jStr(m["id"])
		if sid == "" {
			continue
		}
		byID[sid] = Song{
			ID: sid, Songmid: sid, Name: jStr(m["name"]),
			Singer:  jNames(m["artists"], "name"),
			Album:   jStr(jObj(m["album"])["name"]),
			AlbumID: jStr(jObj(m["album"])["id"]), Source: "wy",
			Duration: jInt(m["duration"]) / 1000,
			Pic:      jStr(jObj(m["album"])["picId"]),
		}
	}
	out := make([]Song, 0, len(ids))
	for _, sid := range ids {
		if s, ok := byID[sid]; ok {
			out = append(out, s)
		}
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("网易歌曲详情为空")
	}
	return out, nil
}

// wyDetailLegacy 是 r41 之前的实现：一次拿全量 tracks（榜单仍走这条最省事）。
func (p *Player) wyDetailLegacy(id string, page, limit int) ([]Song, int, Playlist, error) {
	u := "https://music.163.com/api/playlist/detail?" + url.Values{"id": {id}}.Encode()
	b, err := p.getJSON(u, wyHeaders, nil, "")
	if err != nil {
		return nil, 0, Playlist{}, err
	}
	root, err := chartJSON(b)
	if err != nil {
		return nil, 0, Playlist{}, err
	}
	res := jObj(root["result"])
	list := wySongsFromTracks(jArr(res["tracks"]))
	info := Playlist{
		ID: id, Name: jStr(res["name"]), Pic: jStr(res["coverImgUrl"]),
		Author: jStr(jObj(res["creator"])["nickname"]), Count: jInt(res["trackCount"]),
		PlayCount: jStr(res["playCount"]), Desc: jStr(res["description"]),
	}
	return chartPage(list, page, limit), len(list), info, nil
}

func (p *Player) txPlaylistDetail(id string, page, limit int) ([]Song, int, Playlist, error) {
	v := url.Values{}
	v.Set("type", "1")
	v.Set("json", "1")
	v.Set("utf8", "1")
	v.Set("onlysong", "0")
	v.Set("new_format", "1")
	v.Set("disstid", id)
	v.Set("loginUin", "0")
	v.Set("hostUin", "0")
	v.Set("format", "json")
	v.Set("inCharset", "utf8")
	v.Set("outCharset", "utf-8")
	v.Set("notice", "0")
	v.Set("platform", "yqq.json")
	v.Set("needNewCode", "0")
	u := "https://c.y.qq.com/qzone/fcg-bin/fcg_ucc_getcdinfo_byids_cp.fcg?" + v.Encode()
	b, err := p.getJSON(u, qqHeaders, nil, "")
	if err != nil {
		return nil, 0, Playlist{}, err
	}
	root, err := chartJSON(b)
	if err != nil {
		return nil, 0, Playlist{}, err
	}
	arr := jArr(root["cdlist"])
	if len(arr) == 0 {
		return nil, 0, Playlist{}, fmt.Errorf("QQ音乐未返回该歌单（可能已下架）")
	}
	cd := jObj(arr[0])
	var list []Song
	for _, it := range jArr(cd["songlist"]) {
		m := jObj(it)
		mid := jStr(m["mid"])
		if mid == "" {
			continue
		}
		list = append(list, Song{
			ID: jStr(m["id"]), Songmid: mid, Name: jStr(m["name"]),
			Singer:  jNames(m["singer"], "name"),
			Album:   jStr(jObj(m["album"])["name"]),
			AlbumID: jStr(jObj(m["album"])["mid"]), Source: "tx",
			Duration: jInt(m["interval"]),
		})
	}
	info := Playlist{
		ID: id, Name: jStr(cd["dissname"]), Pic: jStr(cd["logo"]),
		Author: jStr(cd["nickname"]), Count: jInt(cd["songnum"]),
		PlayCount: jStr(cd["visitnum"]), Desc: jStr(cd["desc"]),
	}
	return chartPage(list, page, limit), len(list), info, nil
}

func (p *Player) kgPlaylistDetail(id string, page, limit int) ([]Song, int, Playlist, error) {
	v := url.Values{}
	v.Set("version", "9108")
	v.Set("plat", "0")
	v.Set("pagesize", strconv.Itoa(limit))
	v.Set("page", strconv.Itoa(page))
	v.Set("specialid", id)
	b, err := p.getJSON("http://mobilecdnbj.kugou.com/api/v3/special/song?"+v.Encode(), nil, nil, "")
	if err != nil {
		return nil, 0, Playlist{}, err
	}
	root, err := chartJSON(b)
	if err != nil {
		return nil, 0, Playlist{}, err
	}
	data := jObj(root["data"])
	list := kgSongs(jArr(data["info"]))
	return list, jInt(data["total"]), Playlist{ID: id}, nil
}

func (p *Player) kwPlaylistDetail(id string, page, limit int) ([]Song, int, Playlist, error) {
	v := url.Values{}
	v.Set("op", "getlistinfo")
	v.Set("pid", id)
	v.Set("pn", strconv.Itoa(page-1))
	v.Set("rn", strconv.Itoa(limit))
	v.Set("encode", "utf8")
	v.Set("keyset", "pl2012")
	v.Set("identity", "kuwo")
	v.Set("pcmp4", "1")
	v.Set("vipver", "MUSIC_9.0.5.0_W1")
	v.Set("newver", "1")
	v.Set("digest", "8")
	b, err := p.getJSON("http://nplserver.kuwo.cn/pl.svc?"+v.Encode(), nil, nil, "")
	if err != nil {
		return nil, 0, Playlist{}, err
	}
	root, err := chartJSON(b)
	if err != nil {
		return nil, 0, Playlist{}, err
	}
	list := kwSongs(jArr(root["musiclist"]))
	info := Playlist{
		ID: id, Name: jStr(root["title"]), Pic: jStr(root["pic"]),
		Author: jStr(root["uname"]), Count: jInt(root["total"]),
		PlayCount: jStr(root["playnum"]), Desc: jStr(root["info"]),
	}
	return list, jInt(root["total"]), info, nil
}

// 歌单搜索：网易云公开接口支持 type=1000，其它平台需要签名，
// 统一走网易云并把结果标成 wy，避免用户点了没反应。
func (p *Player) handlePlaylistSearch(w http.ResponseWriter, r *http.Request) {
	text := strings.TrimSpace(r.URL.Query().Get("text"))
	if text == "" {
		writeJSON(w, map[string]any{"ok": false, "error": "歌单搜索关键词为空", "list": []Playlist{}})
		return
	}
	page, limit := chartLimit(r)
	v := url.Values{}
	v.Set("s", text)
	v.Set("type", "1000")
	v.Set("offset", strconv.Itoa((page-1)*limit))
	v.Set("limit", strconv.Itoa(limit))
	b, err := p.getJSON("https://music.163.com/api/search/get?"+v.Encode(), wyHeaders, nil, "")
	if err != nil {
		writeJSON(w, map[string]any{"ok": false, "error": err.Error(), "list": []Playlist{}})
		return
	}
	root, err := chartJSON(b)
	if err != nil {
		writeJSON(w, map[string]any{"ok": false, "error": err.Error(), "list": []Playlist{}})
		return
	}
	var list []Playlist
	for _, it := range jArr(jObj(root["result"])["playlists"]) {
		m := jObj(it)
		id := jStr(m["id"])
		if id == "" {
			continue
		}
		list = append(list, Playlist{
			ID: id, Name: jStr(m["name"]), Pic: jStr(m["coverImgUrl"]),
			Author: jStr(jObj(m["creator"])["nickname"]), Count: jInt(m["trackCount"]),
			PlayCount: jStr(m["playCount"]),
		})
	}
	writeJSON(w, map[string]any{
		"ok": true, "source": "wy", "list": list, "total": jInt(jObj(root["result"])["playlistCount"]),
		"page": page, "limit": limit,
	})
}

func (p *Player) registerCharts(m *http.ServeMux) {
	m.HandleFunc("GET /api/music/chart/platforms", p.handleChartPlatforms)
	m.HandleFunc("GET /api/music/leaderboard/boards", p.handleBoards)
	m.HandleFunc("GET /api/music/leaderboard/list", p.handleBoardList)
	m.HandleFunc("GET /api/music/songList/tags", p.handleChartTags)
	m.HandleFunc("GET /api/music/songList/list", p.handlePlaylistList)
	m.HandleFunc("GET /api/music/songList/detail", p.handlePlaylistDetail)
	m.HandleFunc("GET /api/music/songList/search", p.handlePlaylistSearch)
}
