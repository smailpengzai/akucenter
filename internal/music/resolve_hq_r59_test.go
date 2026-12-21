package music

// r59：过期重解析保持原档位。
//
// 现场：队列里预解析好的网易母带链接约 16 分钟过期，自动续播/拖动触发 Go
// 重解析时，旧兜底走不带登录态的网易公开接口，最高只回 320k —— 界面还写着
// 「母带」，实际已经掉到 320k。
// 修复两层：
//   1) 队列链接带 ResolvedAt，超过 queueURLMaxAge 不再由 Go 直连硬播，交给
//      浏览器按当前全部自定义音源重新解析（前端多音源并发取链）；
//   2) 浏览器不在线 / 播放中 seek 等必须由 Go 重解析时，无损及以上先按原档位
//      请求多档位取链后端，保住母带 / 高解析；失败才逐级降到旧兜底。

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
	"time"
)

func TestHQQualityParamAndSourceR59(t *testing.T) {
	qc := map[string]string{
		"master": "master", "jymaster": "master", "dsd": "master",
		"atmos": "atmos", "sky": "atmos", "atmos_plus": "atmos_plus",
		"hires": "hires", "Hi-Res": "hires", "flac": "flac", "lossless": "flac",
		"320k": "320k", "192k": "192k", "128k": "128k", "": "",
	}
	for in, want := range qc {
		if got := hqQualityParam(in); got != want {
			t.Errorf("hqQualityParam(%q) = %q, want %q", in, got, want)
		}
	}
	sc := map[string]string{
		"wy": "wy", "tx": "qq", "mg": "migu", "kw": "kw", "kg": "kg", "qs": "qs", "xx": "",
	}
	for in, want := range sc {
		if got := hqSourceCode(in); got != want {
			t.Errorf("hqSourceCode(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestHqResolveAndFallbackKeepMasterR59(t *testing.T) {
	var got url.Values
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = r.URL.Query()
		_ = json.NewEncoder(w).Encode(map[string]any{
			"code": 200, "url": "http://cdn.example.com/master.flac",
			"quality": "master", "format": "flac", "br": "4.9e6",
		})
	}))
	defer srv.Close()
	t.Setenv("AKU_HQ_API", srv.URL+"/lx/api/")

	p := &Player{}
	s := Song{
		ID: "1964850580", Songmid: "1964850580", Source: "wy", Quality: "master",
		Name: "我本将心向明月", Singer: "王朝1982 / 朱旭BooBoo",
		Album: "我本将心向明月", Duration: 221,
	}
	link, q := p.hqResolveURL(s, "master")
	if link != "http://cdn.example.com/master.flac" || q != "master" {
		t.Fatalf("hqResolveURL = (%q,%q), want master link", link, q)
	}
	if got.Get("source") != "wy" || got.Get("quality") != "master" ||
		got.Get("songmid") != "1964850580" || got.Get("interval") != "221" {
		t.Fatalf("请求参数不对: %v", got)
	}

	// 过期重解析：母带请求必须原样保住 master
	res, err := p.resolveFallback(s, false)
	if err != nil {
		t.Fatalf("resolveFallback 失败: %v", err)
	}
	if res.Song.URL != "http://cdn.example.com/master.flac" || res.Song.Quality != "master" {
		t.Fatalf("重解析未保住母带: url=%q quality=%q", res.Song.URL, res.Song.Quality)
	}
	if res.Song.ResolvedAt <= 0 {
		t.Fatal("重解析结果应带 ResolvedAt 时间戳")
	}
	// 酷我分支：高音质后端给的母带不能被酷我直链的 320k 覆盖
	kw := s
	kw.Source = "kw"
	res, err = p.resolveFallback(kw, false)
	if err != nil {
		t.Fatalf("kw resolveFallback 失败: %v", err)
	}
	if res.Song.Quality != "master" {
		t.Fatalf("酷我分支没保住母带: quality=%q", res.Song.Quality)
	}
	// 高音质后端响应里的低档位不能虚标
	srv.Close()
	srv2 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"code": 200, "url": "http://cdn.example.com/320.mp3",
			"quality": "exhigh", "format": "mp3", "br": 320000,
		})
	}))
	defer srv2.Close()
	t.Setenv("AKU_HQ_API", srv2.URL+"/lx/api/")
	if link, q := p.hqResolveURL(s, "master"); link == "" || q != "320k" {
		t.Fatalf("应如实标注实际档位 320k: link=%q q=%q", link, q)
	}
}

func TestEditQueueStampResolvedAtR59(t *testing.T) {
	p := &Player{}
	if _, _, err := p.EditQueueSongs("add", 0, []Song{{ID: "9", Source: "wy", Name: "X"}}, nil); err != nil {
		t.Fatal(err)
	}
	before := time.Now().Unix()
	st, _, err := p.EditQueueSongs("update", 0, nil, &Song{
		ID: "9", Source: "wy", URL: "http://cdn/x.flac", Quality: "master",
		Alts: []string{"http://cdn/alt.flac"},
	})
	if err != nil {
		t.Fatal(err)
	}
	q := st.Queue[0]
	if q.ResolvedAt < before || q.ResolvedAt > time.Now().Unix()+1 {
		t.Fatalf("回填链接时应盖章 ResolvedAt: %d", q.ResolvedAt)
	}
	if len(q.Alts) != 1 || q.Alts[0] != "http://cdn/alt.flac" {
		t.Fatalf("备选地址也应随回填写入: %v", q.Alts)
	}
	// 超过时限后不再视为新鲜
	if !queueURLFresh(q, q.ResolvedAt+queueURLMaxAge) {
		t.Fatal("时限内应视为新鲜")
	}
	if queueURLFresh(q, q.ResolvedAt+queueURLMaxAge+1) {
		t.Fatal("超时后应视为过期")
	}
}
