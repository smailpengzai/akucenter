package music

// M21-r3：设备端「最近播放 / 收藏」列表。
//
// 数据落在 <Dir>/music_library.json，与 sources.json 同一目录。install.sh 升级时
// 只覆盖程序配置、不删除用户数据，所以列表在版本升级后仍然保留。
// 列表只存重新取链所需的元数据：播放 URL 会过期、LRC 歌词动辄几 KB，
// 1000 首若把这两样存下来会把 json 撑到几 MB，既不必要也会拖慢每次写入。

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

// MaxRecent 是最近播放列表的容量上限（用户要求 1000 首）。
const MaxRecent = 1000

// LibraryItem 是一条列表记录。字段与搜索结果 Song 保持兼容，
// 前端可以直接把列表项塞进播放队列，播放时再走音源重新取链。
type LibraryItem struct {
	Key      string `json:"key"`
	ID       string `json:"id"`
	Name     string `json:"name"`
	Singer   string `json:"singer"`
	Album    string `json:"album,omitempty"`
	Source   string `json:"source"`
	Pic      string `json:"pic,omitempty"`
	Duration int    `json:"duration,omitempty"`
	Songmid  string `json:"songmid,omitempty"`
	Hash     string `json:"hash,omitempty"`
	AlbumID  string `json:"album_id,omitempty"`
	AddedAt  int64  `json:"added_at"`
}

type libraryData struct {
	Recent    []LibraryItem `json:"recent"`
	Favorites []LibraryItem `json:"favorites"`
}

// Library 管理两个列表，所有读写都在设备端完成，控制端刷新/换浏览器都不影响。
type Library struct {
	mu   sync.Mutex
	path string
	data libraryData
	// rev 在每次写入后自增，供控制端判断「另一台设备收藏 / 播放过歌」后刷新列表。
	rev int64
}

func newLibrary(dir string) *Library {
	l := &Library{path: filepath.Join(dir, "music_library.json")}
	_ = os.MkdirAll(dir, 0o755)
	l.load()
	return l
}

func (l *Library) load() {
	b, err := os.ReadFile(l.path)
	if err != nil {
		return
	}
	var d libraryData
	if err := json.Unmarshal(b, &d); err != nil {
		log.Printf("[music] 音乐库解析失败，按空列表启动: %v", err)
		return
	}
	// 旧版本/手工编辑可能产生重复或超限数据，载入时统一整理。
	d.Recent = normalizeItems(d.Recent, MaxRecent)
	d.Favorites = normalizeItems(d.Favorites, 0)
	l.data = d
}

// normalizeItems 按 key 去重、置顶保留最新一条；limit>0 时截断。
func normalizeItems(in []LibraryItem, limit int) []LibraryItem {
	seen := map[string]bool{}
	out := make([]LibraryItem, 0, len(in))
	for _, it := range in {
		if it.Key == "" {
			it.Key = itemKey(Song{ID: it.ID, Name: it.Name, Singer: it.Singer, Source: it.Source})
		}
		if it.Key == "" || seen[it.Key] || strings.TrimSpace(it.Name) == "" {
			continue
		}
		seen[it.Key] = true
		out = append(out, it)
		if limit > 0 && len(out) >= limit {
			break
		}
	}
	return out
}

func (l *Library) saveLocked() {
	l.rev++
	b, err := json.MarshalIndent(l.data, "", "  ")
	if err != nil {
		return
	}
	tmp := l.path + ".tmp"
	if err := os.WriteFile(tmp, append(b, '\n'), 0o644); err != nil {
		log.Printf("[music] 写音乐库失败: %v", err)
		return
	}
	if err := os.Rename(tmp, l.path); err != nil {
		log.Printf("[music] 音乐库落盘失败: %v", err)
	}
}

func itemKey(s Song) string {
	src := strings.ToLower(strings.TrimSpace(s.Source))
	if src == "" {
		src = "unknown"
	}
	id := strings.TrimSpace(s.ID)
	if id == "" {
		id = strings.TrimSpace(s.Name) + "|" + strings.TrimSpace(s.Singer)
	}
	return src + ":" + id
}

func itemFromSong(s Song) LibraryItem {
	return LibraryItem{
		Key: itemKey(s), ID: s.ID, Name: s.Name, Singer: s.Singer,
		Album: s.Album, Source: s.Source, Pic: s.Pic, Duration: s.Duration,
		Songmid: s.Songmid, Hash: s.Hash, AlbumID: s.AlbumID,
		AddedAt: time.Now().Unix(),
	}
}

// libKind 把前端传来的类型收敛成 recent / favorite 两种。
func libKind(s string) string {
	if strings.HasPrefix(strings.ToLower(strings.TrimSpace(s)), "fav") {
		return "favorite"
	}
	return "recent"
}

func (l *Library) slot(kind string) *[]LibraryItem {
	if kind == "favorite" {
		return &l.data.Favorites
	}
	return &l.data.Recent
}

// Add 加入列表；最近播放去重后置顶并截断到 1000 首，收藏去重但不覆盖原有时间。
func (l *Library) Add(kind string, s Song) (LibraryItem, bool) {
	it := itemFromSong(s)
	if strings.TrimSpace(it.Name) == "" {
		return it, false
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	slot := l.slot(libKind(kind))
	for i, old := range *slot {
		if old.Key == it.Key {
			if libKind(kind) == "recent" {
				// 置顶：保留原来的收藏时间语义由 AddedAt 更新为本次播放时间。
				*slot = append((*slot)[:i:i], (*slot)[i+1:]...)
				out := make([]LibraryItem, 0, len(*slot)+1)
				out = append(out, it)
				out = append(out, *slot...)
				*slot = out
			} else {
				return old, false
			}
			l.saveLocked()
			return it, true
		}
	}
	out := make([]LibraryItem, 0, len(*slot)+1)
	out = append(out, it)
	out = append(out, *slot...)
	if libKind(kind) == "recent" && len(out) > MaxRecent {
		out = out[:MaxRecent]
	}
	*slot = out
	l.saveLocked()
	return it, true
}

// AddRecent 在每次成功开播时由 Player 调用，保证任何控制端点播都会记入历史。
func (l *Library) AddRecent(s Song) { l.Add("recent", s) }

func (l *Library) Remove(kind, key string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	slot := l.slot(libKind(kind))
	for i, it := range *slot {
		if it.Key == key {
			*slot = append((*slot)[:i:i], (*slot)[i+1:]...)
			l.saveLocked()
			return true
		}
	}
	return false
}

func (l *Library) Clear(kind string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	*l.slot(libKind(kind)) = []LibraryItem{}
	l.saveLocked()
}

// List 返回分页数据；limit 最大 1000，避免一次把全库塞给浏览器。
func (l *Library) List(kind string, limit, offset int) ([]LibraryItem, int) {
	l.mu.Lock()
	defer l.mu.Unlock()
	all := *l.slot(libKind(kind))
	if limit <= 0 || limit > MaxRecent {
		limit = 100
	}
	if offset < 0 {
		offset = 0
	}
	if offset >= len(all) {
		return []LibraryItem{}, len(all)
	}
	end := offset + limit
	if end > len(all) {
		end = len(all)
	}
	out := make([]LibraryItem, end-offset)
	copy(out, all[offset:end])
	return out, len(all)
}

// Keys 给前端渲染 ♥ 状态用，只回 key 数组，避免每次刷新页面拉整份列表。
func (l *Library) Keys(kind string) []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	all := *l.slot(libKind(kind))
	out := make([]string, 0, len(all))
	for _, it := range all {
		out = append(out, it.Key)
	}
	return out
}

// Rev 返回列表版本号（最近播放 / 收藏任一变动都会 +1）。
func (l *Library) Rev() int64 {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.rev
}

func (l *Library) Counts() (int, int) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return len(l.data.Recent), len(l.data.Favorites)
}

// ---------------- HTTP ----------------

func (p *Player) registerLibrary(m *http.ServeMux) {
	m.HandleFunc("GET /api/music/library", func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		limit, _ := strconv.Atoi(q.Get("limit"))
		offset, _ := strconv.Atoi(q.Get("offset"))
		list, total := p.library.List(q.Get("type"), limit, offset)
		if list == nil {
			list = []LibraryItem{}
		}
		writeJSON(w, map[string]any{
			"ok": true, "type": libKind(q.Get("type")), "list": list,
			"total": total, "limit": limit, "offset": offset,
			"max_recent": MaxRecent, "lib_rev": p.library.Rev(),
		})
	})
	m.HandleFunc("GET /api/music/library/keys", func(w http.ResponseWriter, r *http.Request) {
		keys := p.library.Keys(r.URL.Query().Get("type"))
		if keys == nil {
			keys = []string{}
		}
		writeJSON(w, map[string]any{
			"ok": true, "keys": keys, "total": len(keys), "lib_rev": p.library.Rev(),
		})
	})
	m.HandleFunc("POST /api/music/library/add", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Type string `json:"type"`
			Song Song   `json:"song"`
		}
		if err := decodeJSON(r, &body); err != nil {
			writeJSON(w, map[string]any{"ok": false, "error": err.Error()})
			return
		}
		it, added := p.library.Add(body.Type, body.Song)
		writeJSON(w, map[string]any{"ok": true, "added": added, "item": it})
	})
	m.HandleFunc("POST /api/music/library/remove", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Type string `json:"type"`
			Key  string `json:"key"`
			Song *Song  `json:"song"`
		}
		if err := decodeJSON(r, &body); err != nil {
			writeJSON(w, map[string]any{"ok": false, "error": err.Error()})
			return
		}
		key := body.Key
		if key == "" && body.Song != nil {
			key = itemKey(*body.Song)
		}
		if key == "" {
			writeJSON(w, map[string]any{"ok": false, "error": "缺少 key"})
			return
		}
		writeJSON(w, map[string]any{
			"ok": true, "removed": p.library.Remove(body.Type, key), "key": key,
		})
	})
	m.HandleFunc("POST /api/music/library/clear", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Type string `json:"type"`
		}
		if err := decodeJSON(r, &body); err != nil {
			writeJSON(w, map[string]any{"ok": false, "error": err.Error()})
			return
		}
		p.library.Clear(body.Type)
		recent, fav := p.library.Counts()
		writeJSON(w, map[string]any{"ok": true, "recent": recent, "favorites": fav})
	})
}
