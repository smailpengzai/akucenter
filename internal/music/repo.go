package music

import (
	"net/http"
)

// BuiltinRepo 是用户提供的 ikun LX 音源仓库（V260817）清单。
// 只收录浏览器宿主实测能注册 request handler 的脚本（20 个）。仓库里另有
// 「野花 / 野草」下载到的是损坏 zip（PK 头）、「独家音源 V5」是服务端下发
// 配置型（混淆后无 lx 事件协议特征、宿主注册不了 handler），均未收录。
// 清单只在 Web 端展示，导入仍走统一的 /sources/import，由用户自行选择启用
// 哪些音源（同时启用过多会拖慢加载）。
type RepoItem struct {
	Name  string `json:"name"`
	URL   string `json:"url"`
	Group string `json:"group"` // 推荐 / 其他
}

const repoBase = "http://39.100.76.89:28080/download/music/lx-ikun-music-sources/V260817/"

// BuiltinRepo 顺序即展示顺序，推荐组在前。
var BuiltinRepo = []RepoItem{
	{"HYWmusic 公益测试", repoBase + "%e6%8e%a8%e8%8d%90/HYWmusic_beta_%e5%85%ac%e7%9b%8a%e6%b5%8b%e8%af%95.js", "推荐"},
	{"K×H 测试 v1.7.17", repoBase + "%e6%8e%a8%e8%8d%90/K%c3%97H%e6%b5%8b%e8%af%95%20v1.7.17.js", "推荐"},
	{"玉宁熙 Pro v1.2.2", repoBase + "%e6%8e%a8%e8%8d%90/lx-%e7%8e%89%e5%ae%81%e7%86%99V1.2.2.js", "推荐"},
	{"星海音乐源（仓库版）", repoBase + "%e6%8e%a8%e8%8d%90/xinghai-music-sourcev2.3.11.js", "推荐"},
	{"墨澜聚合音源 v2.0.0", repoBase + "%e6%8e%a8%e8%8d%90/%e5%a2%a8%e6%be%9c%e8%81%9a%e5%90%88%e9%9f%b3%e6%ba%90%20v2.0.0.js", "推荐"},
	{"屿溪 终章", repoBase + "%e6%8e%a8%e8%8d%90/%e5%b1%bf%e6%ba%aa-%e7%bb%88%e7%ab%a0.js", "推荐"},
	{"裤佬 SVIP 音源", repoBase + "%e5%85%b6%e4%bb%96/%28%e6%8e%a8%e8%8d%90%29%e8%a3%a4%e4%bd%acSVIP%e9%9f%b3%e6%ba%90%ef%bc%88%e9%85%b7%e7%8b%97%e6%8c%82%e4%ba%86%ef%bc%89.js", "其他"},
	{"Hei Music v1.3.1", repoBase + "%e5%85%b6%e4%bb%96/Hei%20Music1.3.1%20%281%29.js", "其他"},
	{"gdstudio 音乐源（仅网易）", repoBase + "%e5%85%b6%e4%bb%96/gdstudio%e9%9f%b3%e4%b9%90%e6%ba%90%20v1.0.1%ef%bc%88%e4%bb%85%e6%94%af%e6%8c%81%e7%bd%91%e6%98%93%ef%bc%89.js", "其他"},
	{"全豆要聚合音源 V4.1", repoBase + "%e5%85%b6%e4%bb%96/%e5%85%a8%e8%b1%86%e8%a6%81-%e8%81%9a%e5%90%88%e9%9f%b3%e6%ba%90-V4.1%ef%bc%88%e9%85%b7%e7%8b%97%e6%8c%82%e4%ba%86%ef%bc%89.js", "其他"},
	{"念心音源 v1.0.2", repoBase + "%e5%85%b6%e4%bb%96/%e5%bf%b5%e5%bf%83%e9%9f%b3%e6%ba%90%20v1.0.2.js", "其他"},
	{"收集の聚合接口", repoBase + "%e5%85%b6%e4%bb%96/%e6%94%b6%e9%9b%86%e3%81%ae%e8%81%9a%e5%90%88%e6%8e%a5%e5%8f%a3.js", "其他"},
	{"星澜聚合音源 v3.1.1", repoBase + "%e5%85%b6%e4%bb%96/%e6%98%9f%e6%be%9c.js", "其他"},
	{"溯音音源 v1", repoBase + "%e5%85%b6%e4%bb%96/%e6%ba%af%e9%9f%b3%e9%9f%b3%e6%ba%90_v1.js", "其他"},
	{"稳定版音源 v1.0.3", repoBase + "%e5%85%b6%e4%bb%96/%e7%a8%b3%e5%ae%9a%e7%89%88%e9%9f%b3%e6%ba%90%20v1.0.3.js", "其他"},
	{"统一音乐源", repoBase + "%e5%85%b6%e4%bb%96/%e7%bb%9f%e4%b8%80%e9%9f%b3%e4%b9%90%e6%ba%90.js", "其他"},
	{"聚合 API 接口 (CF) v3", repoBase + "%e5%85%b6%e4%bb%96/%e8%81%9a%e5%90%88API%e6%8e%a5%e5%8f%a3%20%28CF%29%20v3.js", "其他"},
	{"西瓜聚合源", repoBase + "%e5%85%b6%e4%bb%96/%e8%a5%bf%e7%93%9c%e8%81%9a%e5%90%88.js", "其他"},
	{"非常刀 v5", repoBase + "%e5%85%b6%e4%bb%96/%e9%9d%9e%e5%b8%b8%e5%88%80%20v5.js", "其他"},
	{"Hello World 260809", repoBase + "%e5%85%b6%e4%bb%96/%f0%9d%96%a7%e0%b1%bf%e1%a5%a3%e1%a5%a3%f0%9d%97%88%20%d4%9c%f0%9d%97%88%f0%9d%97%8b%e1%a5%a3%e1%91%af260809.js", "其他"},
}

// repoStatus 是单条清单项加上「是否已导入」状态。
type repoStatus struct {
	RepoItem
	Imported bool `json:"imported"`
}

func (p *Player) registerRepo(m *http.ServeMux) {
	// 返回仓库清单，并标记哪些 URL 已经在音源库里（按 URL 精确匹配）。
	m.HandleFunc("GET /api/music/sources/repo", func(w http.ResponseWriter, r *http.Request) {
		existing := map[string]bool{}
		for _, v := range p.sources.List() {
			existing[v.URL] = true
		}
		out := make([]repoStatus, 0, len(BuiltinRepo))
		for _, it := range BuiltinRepo {
			out = append(out, repoStatus{RepoItem: it, Imported: existing[it.URL]})
		}
		writeJSON(w, map[string]any{"ok": true, "list": out})
	})

	// 批量导入：body 可给 {"urls": [...]}；省略则导入清单里未导入的全部。
	// 逐个同步下载，串行避免把仓库站打爆；单项失败不影响其它项。
	m.HandleFunc("POST /api/music/sources/import-repo", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			URLs []string `json:"urls"`
		}
		_ = decodeJSON(r, &body)
		urls := body.URLs
		if len(urls) == 0 {
			existing := map[string]bool{}
			for _, v := range p.sources.List() {
				existing[v.URL] = true
			}
			for _, it := range BuiltinRepo {
				if !existing[it.URL] {
					urls = append(urls, it.URL)
				}
			}
		}
		nameOf := map[string]string{}
		for _, it := range BuiltinRepo {
			nameOf[it.URL] = it.Name
		}
		type item struct {
			Name string `json:"name"`
			URL  string `json:"url"`
			OK   bool   `json:"ok"`
			Msg  string `json:"msg,omitempty"`
		}
		results := make([]item, 0, len(urls))
		for _, url := range urls {
			v, err := p.sources.importURL(url, nameOf[url])
			if err != nil {
				results = append(results, item{Name: nameOf[url], URL: url, Msg: err.Error()})
			} else {
				results = append(results, item{Name: v.Name, URL: url, OK: true})
			}
		}
		okCount := 0
		for _, it := range results {
			if it.OK {
				okCount++
			}
		}
		writeJSON(w, map[string]any{
			"ok": true, "total": len(results), "imported": okCount,
			"results": results, "list": p.sources.List(),
		})
	})
}
