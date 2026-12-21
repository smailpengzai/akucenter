package music

import (
	"os"
	"strings"
	"testing"
)

// r17：酷我搜索回包解析。
// 夹具取自 2026-11-27 真实响应（字段名全大写，多歌手用 & 连接）。
func TestParseKuwoSearch(t *testing.T) {
	raw := `{"HIT":"3549","abslist":[
	 {"MUSICRID":"MUSIC_320462","DC_TARGETID":"320462","NAME":"青花",
	  "SONGNAME":"青花","ARTIST":"周传雄","ALBUM":"蓝色土耳其",
	  "DURATION":"297","ONLINE":"1","web_albumpic_short":"120/64/80/143067840.jpg"},
	 {"MUSICRID":"MUSIC_1","DC_TARGETID":"1","NAME":"青花&nbsp;(片段)","ARTIST":"某人",
	  "DURATION":"25","ONLINE":"1"},
	 {"MUSICRID":"MUSIC_2","DC_TARGETID":"2","NAME":"合唱曲","ARTIST":"甲&乙",
	  "DURATION":"240","ONLINE":"1"},
	 {"MUSICRID":"MUSIC_3","DC_TARGETID":"3","NAME":"下架曲","ARTIST":"丙",
	  "DURATION":"200","ONLINE":"0"}
	]}`
	list, err := parseKuwoSearch([]byte(raw))
	if err != nil {
		t.Fatalf("解析失败: %v", err)
	}
	if len(list) != 2 {
		t.Fatalf("应过滤片段/下架，剩 2 条，实际 %d: %+v", len(list), list)
	}
	if list[0].ID != "320462" || list[0].Source != "kw" || list[0].Duration != 297 {
		t.Fatalf("首条字段不对: %+v", list[0])
	}
	if list[0].Singer != "周传雄" || !strings.Contains(list[0].Pic, "143067840.jpg") {
		t.Fatalf("歌手/封面不对: %+v", list[0])
	}
	if list[1].Singer != "甲 / 乙" {
		t.Fatalf("多歌手应转成 \" / \"，实际 %q", list[1].Singer)
	}
}

// r17：咪咕 MIGUM3.0 搜索回包解析 —— songmid 必须是 contentId。
func TestParseMiguSearch(t *testing.T) {
	raw := `{"code":"000000","info":"成功","songResultData":{"totalCount":"281","result":[
	 {"id":"68469","contentId":"600929000006391305","name":"青花",
	  "singers":[{"id":"271","name":"周传雄"}],
	  "albums":[{"id":"10258","name":"蓝色土耳其"}],
	  "imgItems":[{"img":"https://d.musicapp.migu.cn/x.webp"}]},
	 {"id":"2","contentId":"6009","name":"","singers":[{"name":"丁"}]}
	]}}`
	list, err := parseMiguSearch([]byte(raw))
	if err != nil {
		t.Fatalf("解析失败: %v", err)
	}
	if len(list) != 1 {
		t.Fatalf("空歌名应被丢掉，剩 1 条，实际 %d", len(list))
	}
	s := list[0]
	if s.ID != "600929000006391305" || s.Songmid != "600929000006391305" {
		t.Fatalf("ID 应取 contentId: %+v", s)
	}
	if s.Source != "mg" || s.Singer != "周传雄" || s.Album != "蓝色土耳其" {
		t.Fatalf("字段不对: %+v", s)
	}
}

func TestParseMiguSearchError(t *testing.T) {
	if _, err := parseMiguSearch([]byte(`{"code":"299999","info":"参数校验失败"}`)); err == nil {
		t.Fatal("非 000000 的 code 必须报错，不能当空结果吞掉")
	}
}

// r17：音质降级链。r20：改成七档排序（对齐 LX Music），并且默认最高档。
// 无损组（master / atmos / hires / flac）在聚合站是同一条 740 通道，
// 所以降级链里只出现一次，避免同一档位重复请求。
func TestQualitySteps(t *testing.T) {
	cases := []struct {
		in   string
		want []string
	}{
		{"master", []string{"master", "320k", "192k", "128k"}},
		{"atmos_plus", []string{"atmos_plus", "320k", "192k", "128k"}},
		{"atmos", []string{"atmos", "320k", "192k", "128k"}},
		{"hires", []string{"hires", "320k", "192k", "128k"}},
		{"flac", []string{"flac", "320k", "192k", "128k"}},
		{"320k", []string{"320k", "192k", "128k"}},
		{"192k", []string{"192k", "128k"}},
		{"128k", []string{"128k"}},
		{"", []string{"master", "320k", "192k", "128k"}}, // 未指定 = 默认最高
		{"unknown", []string{"master", "320k", "192k", "128k"}},
		{"lossless", []string{"flac", "320k", "192k", "128k"}}, // 旧别名归一
	}
	for _, c := range cases {
		got := qualitySteps(c.in)
		if strings.Join(got, ",") != strings.Join(c.want, ",") {
			t.Errorf("qualitySteps(%q) = %v, want %v", c.in, got, c.want)
		}
		// 每一档都必须能映射到聚合接口的 br 参数，否则降档链会在中间断掉。
		for _, q := range got {
			if qualityBR[q] == "" {
				t.Errorf("qualitySteps(%q) 里的 %q 没有 br 映射", c.in, q)
			}
		}
	}
}

// r20：档位排序必须与前端 QUALITY_RANK 一致（master > atmos_plus > atmos >
// hires > flac > 320k > 192k > 128k），否则界面按 master 请求、服务端却按
// hires 降档，用户看到的「实际档位」永远对不上。
func TestQualityOrderR20(t *testing.T) {
	want := []string{"master", "atmos_plus", "atmos", "hires", "flac", "320k", "192k", "128k"}
	if strings.Join(qualityOrder, ",") != strings.Join(want, ",") {
		t.Fatalf("qualityOrder = %v, want %v", qualityOrder, want)
	}
	for i := 1; i < len(qualityOrder); i++ {
		if qualityRankOf(qualityOrder[i-1]) <= qualityRankOf(qualityOrder[i]) {
			t.Fatalf("%s 的排序没有高于 %s", qualityOrder[i-1], qualityOrder[i])
		}
	}
	// 旧快照 / 音源脚本里可能出现的别名也要认得出档位。
	aliases := map[string]string{
		"lossless": "flac", "sq": "flac", "sky": "atmos",
		"spatial": "atmos_plus", "jymaster": "master",
	}
	for a, base := range aliases {
		if qualityRankOf(a) != qualityRankOf(base) {
			t.Errorf("别名 %q 的档位与 %q 不一致", a, base)
		}
	}
	// 未指定 / 乱填都按最高档处理。
	for _, q := range []string{"", "unknown"} {
		if qualityRankOf(q) != 0 {
			t.Errorf("%q 不该有排序值", q)
		}
		if got := qualitySteps(q); got[0] != "master" {
			t.Errorf("qualitySteps(%q) 首档 = %q, want master", q, got[0])
		}
	}
}

// r20：网易回包的 level 优先于 br/type —— 请求 999000 时免费曲只回 exhigh。
func TestBrLabelR20(t *testing.T) {
	cases := []struct {
		br    int
		typ   string
		level string
		want  string
	}{
		{999000, "flac", "lossless", "flac"},
		{999000, "flac", "hires", "hires"},
		{999000, "flac", "jymaster", "master"},
		{999000, "flac", "sky", "atmos"},
		{320000, "mp3", "exhigh", "320k"},
		{192000, "mp3", "higher", "192k"},
		{128000, "mp3", "standard", "128k"},
		// level 缺失时退回码率推断
		{999000, "flac", "", "flac"},
		{320000, "mp3", "", "320k"},
		{128000, "mp3", "", "128k"},
	}
	for _, c := range cases {
		if got := brLabel(c.br, c.typ, c.level); got != c.want {
			t.Errorf("brLabel(%d,%q,%q) = %q, want %q", c.br, c.typ, c.level, got, c.want)
		}
	}
}

// r17：聚合搜索必须覆盖五家，且每家都有中文名（前端按钮直接用）。
func TestSearchSourcesComplete(t *testing.T) {
	want := []string{"wy", "tx", "kg", "kw", "mg"}
	if strings.Join(searchSources, ",") != strings.Join(want, ",") {
		t.Fatalf("searchSources = %v, want %v", searchSources, want)
	}
	for _, c := range searchSources {
		if sourceName[c] == "" {
			t.Errorf("%s 缺少中文名", c)
		}
	}
}

// TestLiveSearchR17 是真机/本机联调用的活接口测试：AKU_LIVE=1 才跑，
// 平时不联网。用来确认五家公开接口在「当前网络出口」都还通。
func TestLiveSearchR17(t *testing.T) {
	if os.Getenv("AKU_LIVE") == "" {
		t.Skip("设置 AKU_LIVE=1 才跑联网测试")
	}
	p := New(t.TempDir(), "http://127.0.0.1:8090")
	for _, code := range searchSources {
		list, err := p.searchOne("青花", code, 5, 1)
		if err != nil {
			t.Errorf("%s 搜索失败: %v", sourceName[code], err)
			continue
		}
		if len(list) == 0 {
			t.Errorf("%s 搜索返回 0 条", sourceName[code])
			continue
		}
		t.Logf("%s: %d 条，首条 %s - %s (id=%s)", sourceName[code], len(list), list[0].Name, list[0].Singer, list[0].ID)
	}
}

// TestLiveWyDirectR17：网易直连播放地址 + 档位降级。
// 用 id=1330348068（免费曲）验证：请求无损但拿不到时应该自动降到 320k/128k。
func TestLiveWyDirectR17(t *testing.T) {
	if os.Getenv("AKU_LIVE") == "" {
		t.Skip("设置 AKU_LIVE=1 才跑联网测试")
	}
	p := New(t.TempDir(), "http://127.0.0.1:8090")
	link, q := p.wyDirectURL("1330348068", "flac")
	if link == "" {
		t.Fatal("免费曲应按档位降级取到播放地址")
	}
	t.Logf("命中档位 %s: %s", q, link[:min(60, len(link))])
	if qualityRankOf(q) > 4 {
		t.Fatalf("档位异常: %s", q)
	}
}
