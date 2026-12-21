package music

// M22-r11：控制台「正在播放」大碟片需要一张真封面。
//
// 为什么不能直接用 Song.Pic：
//   - 网易搜索 / 榜单接口只回专辑 picId（一串数字，如 109951171844247587），
//     不是可以直接放进 <img src> 的地址；
//   - 其它平台（QQ / 酷狗 / 咪咕）大多直接回图片 URL，但也有只回 id 的情况。
//
// 这里提供一个只在控制台用的轻量接口：
//
//	GET /api/music/cover?source=wy&id=65766&pic=<可选，已知 URL>
//	  → 302 Location: https://p1.music.126.net/....jpg
//
// 设计要点（单核 A8）：
//   - 只做「查一次地址 + 302」，图片字节由浏览器直连 CDN，不占设备 CPU / 带宽；
//   - 查到的地址按 source|id 缓存 6 小时，同一首歌翻来覆去不会反复打上游；
//   - 上游失败就 404，前端回落到内置的唱片纹路占位图，不阻塞播放。

import (
	"encoding/json"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

const coverCacheTTL = 6 * time.Hour

type coverEntry struct {
	url string
	at  time.Time
}

var (
	coverMu    sync.Mutex
	coverCache = map[string]coverEntry{}
)

func coverCached(key string) string {
	coverMu.Lock()
	defer coverMu.Unlock()
	if e, ok := coverCache[key]; ok && time.Since(e.at) < coverCacheTTL {
		return e.url
	}
	return ""
}

func coverStore(key, u string) {
	if u == "" {
		return
	}
	coverMu.Lock()
	// 顺手清掉过期项，缓存不会无限长（一首歌一条，量级很小）。
	for k, e := range coverCache {
		if time.Since(e.at) > coverCacheTTL {
			delete(coverCache, k)
		}
	}
	coverCache[key] = coverEntry{url: u, at: time.Now()}
	coverMu.Unlock()
}

// wyCoverURL 用歌曲详情接口拿某个 song id 的专辑封面地址。
// 先试 v3（字段 al.picUrl，最干净），失败再退回老接口（album.picUrl / blurPicUrl）。
func (p *Player) wyCoverURL(id string) string {
	body := `[{"id":` + id + `}]`
	q := url.Values{}
	q.Set("c", body)
	if b, err := p.getJSON("https://music.163.com/api/v3/song/detail?"+q.Encode(), wyHeaders, nil, ""); err == nil {
		var d struct {
			Songs []struct {
				Al struct {
					PicURL  string `json:"picUrl"`
					PicStr  string `json:"pic_str"`
					BlurURL string `json:"blurPicUrl"`
				} `json:"al"`
			} `json:"songs"`
		}
		if json.Unmarshal(b, &d) == nil && len(d.Songs) > 0 {
			al := d.Songs[0].Al
			if strings.HasPrefix(al.PicURL, "http") {
				return al.PicURL
			}
			if strings.HasPrefix(al.BlurURL, "http") {
				return al.BlurURL
			}
		}
	}
	// 老接口：album.picUrl 有时没有，但有 blurPicUrl（模糊版，够当唱片封面）。
	q2 := url.Values{}
	q2.Set("ids", "["+id+"]")
	if b, err := p.getJSON("https://music.163.com/api/song/detail?"+q2.Encode(), wyHeaders, nil, ""); err == nil {
		var d struct {
			Songs []struct {
				Album struct {
					PicURL  string `json:"picUrl"`
					BlurURL string `json:"blurPicUrl"`
				} `json:"album"`
			} `json:"songs"`
		}
		if json.Unmarshal(b, &d) == nil && len(d.Songs) > 0 {
			al := d.Songs[0].Album
			if strings.HasPrefix(al.PicURL, "http") {
				return al.PicURL
			}
			if strings.HasPrefix(al.BlurURL, "http") {
				return al.BlurURL
			}
		}
	}
	return ""
}

// handleCover 把「歌曲 → 封面地址」这一步放在设备端做，控制台只负责 <img src>。
func (p *Player) handleCover(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	source := strings.TrimSpace(q.Get("source"))
	id := strings.TrimSpace(q.Get("id"))
	pic := strings.TrimSpace(q.Get("pic"))

	// 已经是图片地址（QQ / 酷狗等）就直接跳过去，省一次上游请求。
	if strings.HasPrefix(pic, "http://") || strings.HasPrefix(pic, "https://") {
		http.Redirect(w, r, pic, http.StatusFound)
		return
	}

	key := source + "|" + id
	if u := coverCached(key); u != "" {
		http.Redirect(w, r, u, http.StatusFound)
		return
	}

	var out string
	switch source {
	case "wy", "":
		// id 会拼进 JSON，必须是纯数字（网易 song id 都是数字）。
		if id != "" && strings.IndexFunc(id, func(r rune) bool { return r < '0' || r > '9' }) < 0 {
			out = p.wyCoverURL(id)
		}
	}
	if out == "" {
		// 拿不到就干脆让前端走占位图，别让浏览器挂着等。
		http.Error(w, "no cover", http.StatusNotFound)
		return
	}
	coverStore(key, out)
	http.Redirect(w, r, out, http.StatusFound)
}
