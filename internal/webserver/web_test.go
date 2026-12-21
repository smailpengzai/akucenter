package webserver

import (
	"strings"
	"testing"
)

// r37：镜像改串行拉取后，画面没变要能走 304。
// ETag 解析错会让前端「收到 304 但画面其实是旧的」或「永远 200 白传帧」。
func TestEtagMatch(t *testing.T) {
	cases := []struct {
		hdr, tag string
		want     bool
	}{
		{"", `"v12"`, false},
		{`"v12"`, `"v12"`, true},
		{`"v11"`, `"v12"`, false},
		{`W/"v12"`, `"v12"`, true},          // 弱校验
		{`"v9", "v12"`, `"v12"`, true},      // 多值
		{"*", `"v12"`, true},                // 通配
		{` "v12" `, `"v12"`, true},          // 前后空格
	}
	for _, c := range cases {
		if got := etagMatch(c.hdr, c.tag); got != c.want {
			t.Errorf("etagMatch(%q, %q) = %v, 期望 %v", c.hdr, c.tag, got, c.want)
		}
	}
}

// M22-r29：页脚那行端口说明换成了开发者署名。
// 这行以前写着「控制台 :8090 / 兼容 :8080」，r27 把服务并到 :80 之后就变成错的，
// 顺手钉住：不能再回到旧文案，金色署名要真的在页面里。
func TestFooterSignature(t *testing.T) {
	raw, err := assets.ReadFile("assets/index.html")
	if err != nil {
		t.Fatalf("读 index.html 失败：%v", err)
	}
	html := string(raw)
	if strings.Contains(html, ":8090 / 兼容 :8080") {
		t.Fatal("页脚还留着旧的 :8090 端口说明")
	}
	if !strings.Contains(html, `class="ft-dev"`) || !strings.Contains(html, "决风小啰啰") {
		t.Fatal("页脚缺少开发者署名")
	}
	if !strings.Contains(html, "animation:ftGold") || !strings.Contains(html, "background-clip:text") {
		t.Fatal("署名的鎏金跑马灯样式缺失（需要渐变裁剪 + ftGold 动画）")
	}
	// 手写草书要真的挂上，字体文件也得在包里 —— 少了它五个字会掉回印刷体，
	// 而且「啰」本来就不在草书字库的 GB2312 范围里，这里连子集一起守住。
	if !strings.Contains(html, `font-family:"aku-sign"`) {
		t.Fatal("署名没有用 aku-sign 手写体")
	}
	if _, err := assets.ReadFile("assets/fonts/aku-sign.woff2"); err != nil {
		t.Fatalf("字体子集缺失：%v", err)
	}
}

// M22-r30：EQ 面板要能在不丢曲线的前提下 A/B（总开关），并且有曲线缩略图。
// 之前只有「恢复平坦」——关掉 EQ 只能把曲线一起丢掉，没法快速对比。
func TestEQPanel(t *testing.T) {
	raw, err := assets.ReadFile("assets/index.html")
	if err != nil {
		t.Fatalf("读 index.html 失败：%v", err)
	}
	html := string(raw)
	for _, want := range []string{`id="eqOn"`, `id="eqLine"`, "eqCurvePoints", "eq-off"} {
		if !strings.Contains(html, want) {
			t.Fatalf("EQ 面板缺少 %q", want)
		}
	}
	// POST 只带 enabled 的路径必须存在，否则关开关会被服务端当成「缺参数」
	if !strings.Contains(html, "JSON.stringify({enabled:on})") {
		t.Fatal("EQ 开关没有接后端的 enabled 参数")
	}
	// 文案要说明「开 EQ 不再整体压音量」，否则用户还是会以为音质变差了
	if !strings.Contains(html, "峰值超过 0dB 时自动限幅") {
		t.Fatal("EQ 面板缺少响度限幅说明")
	}
}

// M22-r32：播放卡片要显示本曲真实音频规格（编码/采样率/位深/码率/大小）。
// 后端只在探到数据时才给 audio；前端必须有一行承载，且 0 值不渲染假数据。
func TestAudioSpecPanel(t *testing.T) {
	raw, err := assets.ReadFile("assets/index.html")
	if err != nil {
		t.Fatalf("读 index.html 失败：%v", err)
	}
	html := string(raw)
	for _, want := range []string{
		`id="musSpec"`, `.np-spec{`, `function renderAudioSpec`, `window.__akuAudioSpec = renderAudioSpec`,
		`fmtKhz`, `fmtKbps`, `fmtAudioSize`,
	} {
		if !strings.Contains(html, want) {
			t.Fatalf("播放卡片缺少音频规格展示 %q", want)
		}
	}
	// 函数名不能叫 fmtBytes：网络页已有同名函数，声明提升会后者覆盖前者，
	// 码率/大小那几段会变成流量格式（"5.17 MB"），真机上踩过。
	if strings.Contains(html, "function fmtBytes") && strings.Contains(html, "fmtAudioSize(a.size)") {
		if c := strings.Count(html, "function fmtBytes"); c != 1 {
			t.Fatalf("index.html 里 fmtBytes 定义 %d 处，参数行会和网络页函数冲突", c)
		}
	}

	// 空数据要整行隐藏，不能显示成「 · · 」或者 0kHz。
	if !strings.Contains(html, "if (!a || (!a.codec && !a.sample_rate && !a.size))") {
		t.Fatal("音频规格行缺少空值隐藏逻辑")
	}
	// 书签提示要说明来源，避免被误当成音源声明的档位。
	if !strings.Contains(html, "真实解析，不是音源声明的档位") {
		t.Fatal("音频规格行缺少来源说明")
	}

	// music.js 是音乐页的状态渲染者，切歌时也要同步这一行，否则会残留上一首参数。
	js, err := assets.ReadFile("assets/music.js")
	if err != nil {
		t.Fatalf("读 music.js 失败：%v", err)
	}
	if c := strings.Count(string(js), "window.__akuAudioSpec"); c < 2 {
		t.Fatalf("music.js 里 __akuAudioSpec 调用次数 = %d，至少要在 pending 与正常两路都刷", c)
	}
}
