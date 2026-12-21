package music

// M21-r4：跨控制端「界面状态」同步 + 播放队列编辑。
//
// 之前只有播放状态（State）在设备端，浏览状态（当前模式、选中的歌单 / 榜单、
// 搜索词、结果列表、滚动位置）全在各浏览器内存里，所以电脑上打开一张歌单，
// 手机打开控制台只能看到「正在放什么」，看不到同一张歌单。
//
// 这里把整个 UI 快照存到 <Dir>/music_ui.json，带一个自增 rev 版本号和
// 最后修改它的 client id。所有控制端每秒轮询 GET /api/music/ui?rev=N：
//   - rev 没变：只回一个几十字节的 {changed:false}，不传列表；
//   - rev 变了且不是自己改的：回完整快照，前端整体套用（不重新发网络请求）。
// 快照随设备重启 / 版本升级保留，和 music_library.json 一样属于用户数据。
//
// 播放队列本身一直在 State.Queue 里（设备端），所以「播放列表」模式直接读
// /api/music/status 就能跨端一致；这里再补上移除 / 清空和原子领取下一首，
// 避免多个控制端同时轮询 auto_next 时把下一首重复播放两次。

import (
	"encoding/json"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
)

// UIMode / UIBrowseKind 用白名单收敛，防止坏数据把前端模式打乱。
var uiModes = map[string]bool{
	"search": true, "board": true, "playlist": true,
	"recent": true, "favorite": true, "queue": true,
}
var uiBrowseKinds = map[string]bool{
	"none": true, "search": true, "board": true, "playlist": true, "library": true,
}

// qualityModelVersion 是音质模型版本（r20 = 2：七档排序 + 默认最高档）。
const qualityModelVersion = 2

// UIState 是一份「控制端音乐页」快照。列表用 map 保留前端字段（例如最近播放的
// added_at），Go 只做长度限制和敏感大字段剥离，不参与业务解释。
type UIState struct {
	Mode            string           `json:"mode"`
	Keyword         string           `json:"keyword"`
	Platform        string           `json:"platform"`
	Quality         string           `json:"quality"`
	BoardSource     string           `json:"board_source"`
	PlaylistSource  string           `json:"playlist_source"`
	PlaylistKeyword string           `json:"playlist_keyword"`
	PlTag           string           `json:"pl_tag"`
	PlSort          string           `json:"pl_sort"`
	Boards          []map[string]any `json:"boards"`
	Playlists       []map[string]any `json:"playlists"`
	Tags            []map[string]any `json:"tags"`
	Platforms       []map[string]any `json:"platforms"`
	ActiveBoard     int              `json:"active_board"`
	ActivePlaylist  int              `json:"active_playlist"`
	Results         []map[string]any `json:"results"`
	ResultTitle     string           `json:"result_title"`
	BrowseKind      string           `json:"browse_kind"`
	BrowseRef       map[string]any   `json:"browse_ref"`
	BrowsePage      int              `json:"browse_page"`
	BrowseTotal     int              `json:"browse_total"`
	ScrollTop       int              `json:"scroll_top"`
	LyricsOpen      bool             `json:"lyrics_open"`
}

type uiFile struct {
	Rev       int64  `json:"rev"`
	By        string `json:"by"`
	UpdatedAt int64  `json:"updated_at"`
	// QualityModel 是音质模型的版本号。r20 起把默认值从 320k 提到最高档
	// （master），旧快照要迁移一次；用版本号标记，避免每次启动都覆盖用户选择。
	QualityModel int     `json:"quality_model"`
	UI           UIState `json:"ui"`
}

// UIStore 管理共享界面快照。
type UIStore struct {
	mu   sync.Mutex
	path string
	data uiFile
}

func newUIStore(dir string) *UIStore {
	u := &UIStore{path: filepath.Join(dir, "music_ui.json")}
	_ = os.MkdirAll(dir, 0o755)
	if b, err := os.ReadFile(u.path); err == nil {
		var d uiFile
		if json.Unmarshal(b, &d) == nil {
			d.UI = cleanUI(d.UI)
			u.data = d
			// r20：音质模型升级。旧模型只有 128k/320k/flac/hires 四档、默认 320k，
			// 现在默认最高档（master）并从所选档位往下找实际支持的音质。
			// 只迁移一次（quality_model 标记），用户后来手动选的档位不会被改。
			if d.QualityModel < qualityModelVersion {
				prev := d.UI.Quality
				d.UI.Quality = "master"
				d.QualityModel = qualityModelVersion
				u.data = d
				u.writeLocked()
				log.Printf("[music] 音质模型升级：默认档位 %q → master（取链会按实际支持向下落）", prev)
			}
		} else {
			log.Printf("[music] UI 快照解析失败，按空状态启动: %v", err)
		}
	}
	return u
}

func clipStr(s string, max int) string {
	if len(s) > max {
		return s[:max]
	}
	return s
}

// cleanList 截断列表、删掉会过期又占地方的播放链接 / 歌词，并限制字符串长度。
func cleanList(in []map[string]any, max int) []map[string]any {
	if len(in) > max {
		in = in[:max]
	}
	out := make([]map[string]any, 0, len(in))
	for _, raw := range in {
		if raw == nil {
			continue
		}
		m := make(map[string]any, len(raw))
		for k, v := range raw {
			if k == "url" || k == "lyric" {
				continue
			}
			if s, ok := v.(string); ok {
				v = clipStr(s, 512)
			}
			m[k] = v
		}
		out = append(out, m)
	}
	return out
}

func cleanUI(in UIState) UIState {
	if !uiModes[in.Mode] {
		in.Mode = "search"
	}
	if !uiBrowseKinds[in.BrowseKind] {
		in.BrowseKind = "none"
	}
	in.Keyword = clipStr(in.Keyword, 200)
	in.PlaylistKeyword = clipStr(in.PlaylistKeyword, 200)
	in.ResultTitle = clipStr(in.ResultTitle, 300)
	in.Platform = clipStr(in.Platform, 32)
	in.BoardSource = clipStr(in.BoardSource, 32)
	in.PlaylistSource = clipStr(in.PlaylistSource, 32)
	in.Quality = normalizeQuality(in.Quality)
	in.PlTag = clipStr(in.PlTag, 64)
	in.PlSort = clipStr(in.PlSort, 32)
	in.Boards = cleanList(in.Boards, 100)
	in.Playlists = cleanList(in.Playlists, 100)
	in.Tags = cleanList(in.Tags, 100)
	in.Platforms = cleanList(in.Platforms, 40)
	in.Results = cleanList(in.Results, 300)
	if in.BrowseRef != nil {
		m := make(map[string]any, len(in.BrowseRef))
		for k, v := range in.BrowseRef {
			if s, ok := v.(string); ok {
				v = clipStr(s, 200)
			}
			m[k] = v
		}
		in.BrowseRef = m
	}
	return in
}

// normalizeQuality 把各种写法收敛成 qualityOrder 里的标准档位名。
// 空值 / 不认识的值一律按最高档（master）：这既是界面默认，也避免旧前端
// 不带 quality 时被当成「随便给一档」而只出 320k。
func normalizeQuality(q string) string {
	switch strings.ToLower(strings.TrimSpace(q)) {
	case "master", "jymaster", "dsd":
		return "master"
	case "atmos_plus", "spatial":
		return "atmos_plus"
	case "atmos", "sky":
		return "atmos"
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
	return "master"
}

func (u *UIStore) writeLocked() {
	b, err := json.MarshalIndent(u.data, "", "  ")
	if err != nil {
		return
	}
	tmp := u.path + ".tmp"
	if err := os.WriteFile(tmp, append(b, '\n'), 0o644); err != nil {
		log.Printf("[music] 写 UI 快照失败: %v", err)
		return
	}
	if err := os.Rename(tmp, u.path); err != nil {
		log.Printf("[music] UI 快照落盘失败: %v", err)
	}
}

// Set 保存一份新快照并递增 rev。
func (u *UIStore) Set(client string, in UIState) int64 {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.data.Rev++
	u.data.By = clipStr(client, 64)
	u.data.UpdatedAt = time.Now().Unix()
	u.data.QualityModel = qualityModelVersion // 已按新模型保存，重启不再迁移
	u.data.UI = cleanUI(in)
	u.writeLocked()
	return u.data.Rev
}

type uiSnapshot struct {
	Rev       int64
	By        string
	UpdatedAt int64
	UI        UIState
}

func (u *UIStore) Snapshot() uiSnapshot {
	u.mu.Lock()
	defer u.mu.Unlock()
	return uiSnapshot{u.data.Rev, u.data.By, u.data.UpdatedAt, u.data.UI}
}

// UIRev 只回版本号与最后修改者，供 WebSocket 推送「界面变了」的通知用。
// 前端收到后仍走 GET /api/music/ui 取快照——大对象留在 HTTP 上，
// WS 只负责把「原来每秒一次的空轮询」变成「有变化才通知」。
func (p *Player) UIRev() (rev int64, by string, updatedAt int64) {
	if p.ui == nil {
		return 0, "", 0
	}
	s := p.ui.Snapshot()
	return s.Rev, s.By, s.UpdatedAt
}

// ---------------- 播放队列编辑 ----------------

// EditQueue 修改设备端的播放队列。remove 不允许删掉正在播放的那首；
// clear 会一并停止播放并让屏幕回时钟页，避免留下「歌还在响但列表空了」的状态。
func (p *Player) EditQueue(action string, index int) (State, error) {
	st, _, err := p.EditQueueSongs(action, index, nil, nil)
	return st, err
}

// EditQueueSongs 在 EditQueue 的基础上支持 r22 的两个新操作：
//
//	add    —— 把 songs 追加到队列末尾（去重，返回第一首的下标），
//	          用于「播放」旁的「＋ 添加到播放列表」。
//	update —— 用 song 覆盖队列第 index 首的元数据（控制端预解析拿到 URL/歌词后
//	          回填），这样一首歌播完 Go 能直接接着播下一首，不必再等浏览器取链。
func (p *Player) EditQueueSongs(action string, index int, songs []Song, song *Song) (State, int, error) {
	p.mu.Lock()
	var st State
	first := -1
	switch action {
	case "remove":
		q := p.state.Queue
		if index < 0 || index >= len(q) {
			p.mu.Unlock()
			return st, first, errQueue("队列里没有第 " + strconv.Itoa(index+1) + " 首")
		}
		if p.state.Playing && index == p.state.Index {
			p.mu.Unlock()
			return st, first, errQueue("正在播放的歌曲不能从队列移除")
		}
		next := make([]Song, 0, len(q)-1)
		next = append(next, q[:index]...)
		next = append(next, q[index+1:]...)
		p.state.Queue = next
		if index < p.state.Index {
			p.state.Index--
		}
	case "clear":
		p.stopLocked()
		p.state.Queue = []Song{}
		p.state.Index = -1
		p.state.Song = nil
		p.state.Lines = []LyricLine{}
		p.state.Duration = 0
	case "add":
		if len(songs) == 0 {
			p.mu.Unlock()
			return st, first, errQueue("没有要添加的歌曲")
		}
		seen := make(map[string]bool, len(p.state.Queue)+len(songs))
		for _, s := range p.state.Queue {
			seen[queueDedupKey(s)] = true
		}
		for _, s := range songs {
			if strings.TrimSpace(s.Name) == "" {
				continue
			}
			k := queueDedupKey(s)
			if seen[k] {
				continue
			}
			seen[k] = true
			p.state.Queue = append(p.state.Queue, s)
			if first < 0 {
				first = len(p.state.Queue) - 1
			}
		}
		if first < 0 {
			p.mu.Unlock()
			return st, -1, errQueue("这些歌曲已经在播放列表里了")
		}
		if p.state.Index < 0 && p.state.Song != nil {
			p.state.Index = 0
		}
	case "update":
		if index < 0 || index >= len(p.state.Queue) || song == nil {
			p.mu.Unlock()
			return st, first, errQueue("队列里没有第 " + strconv.Itoa(index+1) + " 首")
		}
		cur := p.state.Queue[index]
		// 预解析结果回填必须"对上号"：别的控制端可能刚改过队列，
		// 下标指到的已经不是同一首歌，这时宁可不写，避免把 A 的链接喂给 B。
		if want := strings.TrimSpace(song.Name); want != "" && want != strings.TrimSpace(cur.Name) {
			p.mu.Unlock()
			return st, first, errQueue("队列第 " + strconv.Itoa(index+1) + " 首不是「" + want + "」")
		}
		// 只覆盖能被"预解析结果"改善的字段，避免把标题 / 歌手改成空。
		if song.URL != "" {
			cur.URL = song.URL
			// r59：设备端按收到新链接的时刻盖章，过期判断不依赖浏览器时钟；
			// 同时带上这次解析验活过的备选地址（主链 403 时可直接切换）。
			cur.ResolvedAt = time.Now().Unix()
			cur.Alts = append([]string(nil), song.Alts...)
		}
		if song.Lyric != "" {
			cur.Lyric = song.Lyric
		}
		if song.Pic != "" {
			cur.Pic = song.Pic
		}
		if song.Quality != "" {
			cur.Quality = song.Quality
		}
		if song.Duration > 0 {
			cur.Duration = song.Duration
		}
		if song.ID != "" {
			cur.ID = song.ID
		}
		p.state.Queue[index] = cur
		// 正好是当前播放曲时同步 Song 指针，歌词面板能立即拿到回填的歌词。
		if p.state.Song != nil && index == p.state.Index {
			cp := cur
			p.state.Song = &cp
			if len(p.state.Lines) == 0 && cur.Lyric != "" {
				p.state.Lines = ParseLRC(cur.Lyric)
			}
		}
	default:
		p.mu.Unlock()
		return st, first, errQueue("不支持的队列操作：" + action)
	}
	st = p.snapshotLocked()
	p.mu.Unlock()
	p.notify(st)
	p.queueChanged() // M22-r1：增删 / 清空都落盘，重启后播放列表还在
	return st, first, nil
}

// queueDedupKey 是队列去重用的键：优先平台 + 歌曲 ID，没有 ID 时用歌名 + 歌手。
func queueDedupKey(s Song) string {
	id := strings.TrimSpace(s.ID)
	if id == "" {
		id = strings.TrimSpace(s.Name) + "|" + strings.TrimSpace(s.Singer)
	}
	return strings.ToLower(strings.TrimSpace(s.Source)) + ":" + id
}

type queueError string

func (e queueError) Error() string { return string(e) }

func errQueue(s string) error { return queueError(s) }

// ClaimAutoNext 原子领取「播完自动切下一首」。多个控制端每秒都在轮询 status，
// 若各自看到 auto_next 就解析播放，同一首会被重复推送两次；只有第一个调用
// 拿到 ok=true，其余拿到 false。
func (p *Player) ClaimAutoNext() (int, []Song, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if !p.state.AutoNext {
		return -1, p.state.Queue, false
	}
	p.state.AutoNext = false
	next := p.state.Index + 1
	if next >= len(p.state.Queue) {
		return -1, p.state.Queue, false
	}
	return next, p.state.Queue, true
}

// ---------------- HTTP ----------------

func (p *Player) registerUI(m *http.ServeMux) {
	m.HandleFunc("GET /api/music/ui", func(w http.ResponseWriter, r *http.Request) {
		s := p.ui.Snapshot()
		rev, _ := strconv.ParseInt(r.URL.Query().Get("rev"), 10, 64)
		changed := s.Rev > 0 && s.Rev != rev
		out := map[string]any{
			"ok": true, "rev": s.Rev, "changed": changed,
			"by": s.By, "updated_at": s.UpdatedAt,
			"lib_rev": p.library.Rev(),
		}
		if changed {
			out["ui"] = s.UI
		}
		writeJSON(w, out)
	})
	m.HandleFunc("POST /api/music/ui", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Client string  `json:"client"`
			UI     UIState `json:"ui"`
		}
		if err := decodeJSON(r, &body); err != nil {
			writeJSON(w, map[string]any{"ok": false, "error": err.Error()})
			return
		}
		if strings.TrimSpace(body.Client) == "" {
			writeJSON(w, map[string]any{"ok": false, "error": "缺少 client 标识"})
			return
		}
		rev := p.ui.Set(body.Client, body.UI)
		writeJSON(w, map[string]any{
			"ok": true, "rev": rev, "client": body.Client,
			"lib_rev": p.library.Rev(),
		})
	})
	m.HandleFunc("POST /api/music/queue", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Action string `json:"action"`
			Index  int    `json:"index"`
			Songs  []Song `json:"songs"` // r22：add 一次可追加多首
			Song   *Song  `json:"song"`  // r22：update 回填单曲的 URL / 歌词
		}
		if err := decodeJSON(r, &body); err != nil {
			writeJSON(w, map[string]any{"ok": false, "error": err.Error()})
			return
		}
		st, first, err := p.EditQueueSongs(body.Action, body.Index, body.Songs, body.Song)
		if err != nil {
			writeJSON(w, map[string]any{"ok": false, "error": err.Error()})
			return
		}
		writeJSON(w, map[string]any{"ok": true, "state": st, "index": first})
	})
	m.HandleFunc("POST /api/music/advance", func(w http.ResponseWriter, r *http.Request) {
		idx, queue, got := p.ClaimAutoNext()
		writeJSON(w, map[string]any{
			"ok": got, "index": idx, "queue": queue,
		})
	})
}
