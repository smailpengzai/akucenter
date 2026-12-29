package voice

import (
	"strings"
	"testing"
)


// fakeSearch 让「先搜再接管」的用例不联网。传空表示曲库搜不到。
func fakeSearch(songs ...string) func(string) ([]Song, bool) {
	return func(string) ([]Song, bool) {
		if len(songs) == 0 {
			return nil, false
		}
		out := make([]Song, 0, len(songs))
		for _, n := range songs {
			out = append(out, Song{Name: n, Singer: "test", URL: "http://127.0.0.1/x.mp3"})
		}
		return out, true
	}
}

// 这些用例只测「文本 → 意图」的映射，不碰网络与声卡，
// 保证在没有设备的机器上也能跑。
func TestToolsRouting(t *testing.T) {
	tk := NewTools(NewAPI("http://127.0.0.1:1"))
	tk.searchFn = fakeSearch("晴天")

	cases := []struct {
		in   string
		hit  bool
		says string // 期望 Say 里包含的关键字
	}{
		{"下一首。", true, "下一首"},
		{"换一首歌吧", true, "下一首"},
		{"上一首", true, "上一首"},
		{"暂停一下", true, "暂停"},
		{"停止播放", true, "停止"},
		{"音量调到30", true, "音量"},
		{"声音小一点", true, "音量"},
		{"静音", true, "静音"},
		{"屏幕亮一点", true, "亮度"},
		{"回到时钟页面", true, "clock"},
		{"打开复读鸭", true, "duck"},
		{"黑屏", false, ""},
		{"打开电台", true, "电台"},
		{"摸摸它", true, "宠物"},
		{"播放周杰伦的晴天", true, "点歌"},
		{"今天天气怎么样", true, "天气"},
		{"给我讲个笑话", false, ""},
		{"", false, ""},
	}
	for _, c := range cases {
		got, ok := tk.Exec(c.in)
		if ok != c.hit {
			t.Fatalf("%q: handled=%v，期望 %v", c.in, ok, c.hit)
		}
		if c.hit && c.says != "" && !strings.Contains(got.Say, c.says) {
			t.Fatalf("%q: Say=%q，期望包含 %q", c.in, got.Say, c.says)
		}
	}
}

// 「取消静音」曾被「静音」抢先匹配，导致越说越静。
func TestCancelMuteNotSwallowed(t *testing.T) {
	tk := NewTools(NewAPI("http://127.0.0.1:1"))
	out, ok := tk.Exec("取消静音")
	if !ok {
		t.Fatal("取消静音没有被识别")
	}
	if strings.Contains(out.Say, "已静音") {
		t.Fatalf("取消静音被判成静音：%q", out.Say)
	}
}

// 点歌名里的「的」要能被拆开重搜：语音场景没有第二次机会。
func TestSongNameVariants(t *testing.T) {
	got := strings.ReplaceAll("周杰伦的晴天", "的", " ")
	if got != "周杰伦 晴天" {
		t.Fatalf("拆词结果 %q", got)
	}
}

func TestURLQueryEncodesChinese(t *testing.T) {
	got := urlQuery("晴天")
	if got != "%E6%99%B4%E5%A4%A9" {
		t.Fatalf("urlQuery = %q", got)
	}
}

// 点歌的口语清理 + 「本地接管」标记（r35b）。
// 本地曲库按关键词搜，多带「一首」「的歌」会把搜索结果带偏。
func TestSongNameAndLocalOnly(t *testing.T) {
	cases := map[string]string{
		"播放周杰伦的晴天":   "周杰伦的晴天",
		"放一首晴天":      "晴天",
		"播放一首周杰伦的晴天": "周杰伦的晴天",
		"播放周杰伦的歌":    "周杰伦",
		"我想听林子祥的歌曲":  "林子祥",
		"播放播放周杰伦的晴天": "周杰伦的晴天",
	}
	for in, want := range cases {
		text := strings.TrimSpace(rePunct.ReplaceAllString(in, ""))
		m := reSong.FindStringSubmatch(text)
		if m == nil {
			t.Errorf("%q 没匹配到点歌正则", in)
			continue
		}
		if got := songName(m[1]); got != want {
			t.Errorf("%q → %q，期望 %q", in, got, want)
		}
	}

	tk := NewTools(NewAPI("http://127.0.0.1:1"))
	tk.searchFn = fakeSearch("晴天")
	out, ok := tk.Exec("播放周杰伦的歌")
	if !ok || !out.LocalOnly {
		t.Fatalf("点歌应标 LocalOnly，got ok=%v local=%v", ok, out.LocalOnly)
	}
	// 非点歌的本地意图不能被标成 LocalOnly，否则会把正常回答也掐掉
	if out, ok := tk.Exec("回到时钟页面"); ok && out.LocalOnly {
		t.Fatalf("切页不应标 LocalOnly")
	}
}

// r40：ASR 断句后只剩半句时，绝不能拿半句当歌名去搜。
// 现场事故 —— 说「放一首比较激情的歌来庆祝一下」，只识别出
// 「放一首比较」，屏幕真放了一首《比较》。
func TestPlausibleSong(t *testing.T) {
	bad := []string{"比较", "什么", "一下", "的歌", "一首", "比较激情", "比较激情的歌", "欢快的"}
	for _, s := range bad {
		if plausibleSong(s) {
			t.Errorf("%q 不该被当成歌名", s)
		}
	}
	good := []string{"晴天", "金达来花", "周杰伦的晴天", "稻香"}
	for _, s := range good {
		if !plausibleSong(s) {
			t.Errorf("%q 应该允许点播", s)
		}
	}
}

// 尾巴上的动作短语要剥掉，否则「放首稻香来庆祝一下」整句去搜必然搜不到。
func TestSongNameTrimsActionTail(t *testing.T) {
	cases := map[string]string{
		"一首周杰伦的晴天":   "周杰伦的晴天",
		"播放播放周杰伦的晴天": "周杰伦的晴天",
		"稻香来庆祝一下":    "稻香",
		"金达来花的歌":     "金达来花",
		"稻香的歌来庆祝一下":  "稻香",
	}
	for in, want := range cases {
		if got := songName(in); got != want {
			t.Errorf("songName(%q) = %q，期望 %q", in, got, want)
		}
	}
}

// 断句续接：第一段存下来，第二段拼回去仍不像歌名 → 依然不点歌。
func TestSongQueryStitchesSplitSentence(t *testing.T) {
	tk := NewTools(NewAPI("http://127.0.0.1:1"))

	// 第一段：识别成「放一首比较」——不能点歌，要把「比较」存下来
	if out, ok := tk.Exec("还好还好那么放一首比较"); !ok {
		t.Fatal("应该本地接管（交回云端会念工具名），返回 handled=false")
	} else if !out.LocalOnly || out.After == nil {
		t.Fatalf("可疑歌名要掐掉云端，got local=%v afterNil=%v", out.LocalOnly, out.After == nil)
	}
	if tk.pending != "比较" {
		t.Fatalf("应该把半句存下来，pending=%q", tk.pending)
	}

	// 第二段拼回去仍不是歌名 → 依然不点歌，但同样本地掐掉
	if out, ok := tk.Exec("还庆祝一下王者打胜利了"); !ok || !out.LocalOnly {
		t.Fatalf("拼起来仍不是歌名，应本地掐掉云端，got ok=%v", ok)
	}
	if tk.pending != "" {
		t.Fatal("pending 只能消费一次，应该已清空")
	}
}

// 完整的一句话（停顿没被切断）要能正确抽出歌名。
func TestSongQueryFullSentence(t *testing.T) {
	tk := NewTools(NewAPI("http://127.0.0.1:1"))
	name, _, _, ok := tk.songQuery("那么放一首周杰伦的晴天吧")
	if !ok || name != "周杰伦的晴天" {
		t.Fatalf("拿到 %q ok=%v", name, ok)
	}
}

// 断句的后半截没有动词时，要补回动词拼起来：
// 「播放周杰伦的」+「晴天」→ 周杰伦的晴天。这是断句能救回来的主路径。
func TestSongQueryStitchesTailWithoutVerb(t *testing.T) {
	tk := NewTools(NewAPI("http://127.0.0.1:1"))
	tk.setPending("周杰伦的")
	name, _, stitched, ok := tk.songQuery("晴天")
	if !ok || !stitched || name != "周杰伦的晴天" {
		t.Fatalf("拿到 %q stitched=%v ok=%v", name, stitched, ok)
	}
	if !plausibleSong(name) {
		t.Fatalf("%q 应该能点播", name)
	}
}

// 新这段自己就带播放动词，说明是独立一句，不能和 pending 拼成一串。
func TestSongQueryPrefersOwnVerb(t *testing.T) {
	tk := NewTools(NewAPI("http://127.0.0.1:1"))
	tk.setPending("周杰伦的")
	name, _, stitched, ok := tk.songQuery("请播放稻香")
	if !ok || stitched || name != "稻香" {
		t.Fatalf("拿到 %q stitched=%v ok=%v，不该拼接", name, stitched, ok)
	}
}

// 按风格点歌（「放一首比较激情的歌来庆祝一下」）曲库搜不了 ——
// 实测「欢快」能搜出《猪猪侠》。提示语要和「没听全」区分开，
// 也不能留下来当续接片段（它不是断句）。
func TestStyleRequestPlaysLocalList(t *testing.T) {
	tk := NewTools(NewAPI("http://127.0.0.1:1"))
	tk.searchFn = fakeSearch("海阔天空")
	tk.setPending("垃圾片段")
	out, ok := tk.Exec("放一首比较激情的歌来庆祝一下")
	if !ok || !out.LocalOnly {
		t.Fatalf("风格点歌应本地接管，got ok=%v local=%v", ok, out.LocalOnly)
	}
	// r43：不再只弹一句提示，落本地场景歌单真放
	if out.After == nil || !strings.HasPrefix(out.Say, "按风格点歌") {
		t.Fatalf("应落到场景歌单，got say=%q after=%v", out.Say, out.After != nil)
	}
	if tk.pending != "" {
		t.Fatalf("风格描述不是断句，不该存续接片段，pending=%q", tk.pending)
	}
}

// 实录：用户说「比较有战斗气息的音乐」—— 句子里没有「播放」，
// reSong 匹配不上，之前整句交回云端，它就编出「《RISE》已经开始放了」。
// 现在必须本地接管，不让云端开口。
func TestStyleTalkWithoutVerbIsLocal(t *testing.T) {
	tk := NewTools(NewAPI("http://127.0.0.1:1"))
	tk.searchFn = fakeSearch("孤勇者")
	out, ok := tk.Exec("比较有战斗气息的音乐")
	if !ok || !out.LocalOnly {
		t.Fatalf("应本地接管，got ok=%v local=%v out=%+v", ok, out.LocalOnly, out)
	}
	// 战斗气息 → 游戏场景歌单，真的会放出声
	if out.After == nil || !strings.HasPrefix(out.Say, "按风格点歌") {
		t.Fatalf("应落到场景歌单，got say=%q after=%v", out.Say, out.After != nil)
	}
}

// 闲聊里出现场景词不能触发点歌。
func TestSceneWordInChatNoPlay(t *testing.T) {
	tk := NewTools(NewAPI("http://127.0.0.1:1"))
	for _, s := range []string{"我今天打游戏好累", "王者荣耀太难了"} {
		if out, ok := tk.Exec(s); ok && out.After != nil {
			t.Fatalf("%q 不该触发播放，got %+v", s, out)
		}
	}
}

// 「就放那首歌」是指代，不是歌名。曲库里真有一首《那首歌》，
// 不拦住就会播出一首毫不相干的同名歌。
func TestPronounSongRejected(t *testing.T) {
	tk := NewTools(NewAPI("http://127.0.0.1:1"))
	out, ok := tk.Exec("就放那首歌")
	if !ok || !out.LocalOnly {
		t.Fatalf("指代点歌应本地接管，got ok=%v local=%v", ok, out.LocalOnly)
	}
	if out.Hint != "说个歌名或歌手吧" {
		t.Fatalf("Hint=%q", out.Hint)
	}
	if tk.pending != "" {
		t.Fatalf("指代不是断句，不该存 pending：%q", tk.pending)
	}
}

// 真歌名不能被新加的风格词误伤。
func TestRealSongStillPasses(t *testing.T) {
	tk := NewTools(NewAPI("http://127.0.0.1:1"))
	tk.searchFn = fakeSearch("晴天")
	for _, s := range []string{"播放周杰伦的晴天", "来一首孤勇者", "放一首海阔天空"} {
		if out, ok := tk.Exec(s); !ok || !out.LocalOnly || out.Hint != "" {
			t.Fatalf("%q 应正常点歌，got ok=%v out=%+v", s, ok, out)
		}
	}
}

// 「放播放。」这种动词残渣不能被当成歌名 —— 实测它会去搜「播放」。
func TestVerbOnlyRejected(t *testing.T) {
	tk := NewTools(NewAPI("http://127.0.0.1:1"))
	for _, s := range []string{"放播放", "播放播放", "来一首歌", "听歌"} {
		if out, ok := tk.Exec(s); ok && out.Hint == "" {
			t.Fatalf("%q 不该被当成歌名去搜，out=%+v", s, out)
		}
	}
}

// 曲库确实没有这首歌时不接管 —— 交回云端，让它说「没找到这首歌」。
// 本地没有 TTS，接管了就只能是静音，用户以为它死了。
func TestSongNotFoundFallsBackToCloud(t *testing.T) {
	tk := NewTools(NewAPI("http://127.0.0.1:1"))
	tk.searchFn = fakeSearch() // 搜不到
	out, ok := tk.Exec("播放周杰伦的晴天")
	if ok {
		t.Fatalf("搜不到不该接管，got %+v", out)
	}
}
