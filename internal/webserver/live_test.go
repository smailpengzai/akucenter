package webserver

// r39：统一实时通道的回归测试。
// 重点锁住「订阅位图」和「topic 名 → 位」的映射：这段算错的表现是
// 页面看起来连上了、却一直收不到某一类数据（或者退订没生效、后台继续空转）。

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
)

func TestTopicIndex(t *testing.T) {
	for i, name := range tpNames {
		if got := tpIndex(name); got != i {
			t.Errorf("tpIndex(%q) = %d, 期望 %d", name, got, i)
		}
	}
	if tpIndex("nope") != -1 {
		t.Error("未知 topic 必须返回 -1，否则会算出一个野位")
	}
	if tpIndex("screen") != tpScreen {
		t.Error("screen 要能认出来，但只能通过 screen 字段订阅")
	}
}

func TestApplySubsMask(t *testing.T) {
	h := newLiveHub(&Server{})
	h.gens = [tpCount]liveGen{} // 关掉立即补发，只验证位图
	c := &liveConn{hub: h}

	c.applySubs([]string{"vol", "ui"}, nil, false)
	m := c.mask.Load()
	if m&tpBit(tpVol) == 0 || m&tpBit(tpUI) == 0 {
		t.Fatalf("vol/ui 未订阅上，mask=%b", m)
	}
	if m&tpBit(tpSpec) != 0 {
		t.Error("没点名的 spec 不该被订阅")
	}

	// 打开镜像：screen 字段是毫秒，同时要被算进位图
	ms := 2000
	c.applySubs([]string{"vol", "ui"}, &ms, false)
	m = c.mask.Load()
	if m&tpBit(tpScreen) == 0 {
		t.Fatal("screen=2000 应订阅镜像")
	}
	if c.screenMs.Load() != 2000 {
		t.Fatalf("间隔应为 2000，得到 %d", c.screenMs.Load())
	}

	// 关掉镜像不能连其它 topic 一起丢
	zero := 0
	c.applySubs([]string{"vol"}, &zero, false)
	m = c.mask.Load()
	if m&tpBit(tpScreen) != 0 {
		t.Error("screen=0 应退订镜像")
	}
	if m&tpBit(tpUI) != 0 {
		t.Error("这次没提 ui，应该真的退订（切页时要能减订阅）")
	}
	if m&tpBit(tpVol) == 0 {
		t.Error("vol 仍在订阅列表里")
	}

	// 非法间隔要被夹住，别让前端传个巨大值把屏幕推成幻灯片
	big := 10 * 60 * 1000
	c.applySubs([]string{"vol"}, &big, false)
	if got := c.screenMs.Load(); got != screenMsMax {
		t.Errorf("超大间隔应夹到 %d，得到 %d", screenMsMax, got)
	}
}

func TestScreenResubForcesFrame(t *testing.T) {
	h := newLiveHub(&Server{})
	h.gens = [tpCount]liveGen{}
	c := &liveConn{hub: h}
	c.screenVer.Store(42)
	c.screenAt.Store(time.Now().UnixNano())

	ms := 2000
	c.applySubs(nil, &ms, false)
	if c.screenVer.Load() != 0 || c.screenAt.Load() != 0 {
		t.Error("重新打开镜像必须清掉旧版本号，否则画面没变时一帧都不发、看着像卡住")
	}
	// 已经开着的情况下只改间隔，不该重置（否则每次都重发同一帧）
	c.screenVer.Store(7)
	ms2 := 500
	c.applySubs(nil, &ms2, false)
	if c.screenVer.Load() != 7 {
		t.Error("只是改间隔不该清版本号")
	}
}

// 端到端：连一条真 WS，订阅后应立刻收到当前值；推给别人的消息不能串台。
func TestLiveSubPush(t *testing.T) {
	srv := &Server{}
	h := newLiveHub(srv)
	h.gens = [tpCount]liveGen{}
	h.gens[tpVol] = func(force bool) []byte { return []byte(`{"t":"vol","v":9}`) }
	h.gens[tpFM] = func(force bool) []byte { return []byte(`{"t":"fm","s":{"status":"idle"}}`) }
	srv.live = h
	srv.liveOnce.Do(func() {}) // 标记已初始化：不要启动真实采样协程

	ts := httptest.NewServer(http.HandlerFunc(srv.handleLive))
	defer ts.Close()

	dial := func() *websocket.Conn {
		u := "ws" + strings.TrimPrefix(ts.URL, "http")
		c, _, err := websocket.DefaultDialer.Dial(u, nil)
		if err != nil {
			t.Fatalf("连接失败: %v", err)
		}
		return c
	}

	c1 := dial()
	defer c1.Close()
	c2 := dial()
	defer c2.Close()

	read := func(c *websocket.Conn, want string) string {
		_ = c.SetReadDeadline(time.Now().Add(3 * time.Second))
		for {
			_, b, err := c.ReadMessage()
			if err != nil {
				t.Fatalf("等 %s 时读失败: %v", want, err)
			}
			if strings.Contains(string(b), `"t":"`+want+`"`) {
				return string(b)
			}
			// ready / 别的 topic 跳过
		}
	}

	read(c1, "ready")
	read(c2, "ready")

	// 订阅 vol：立刻补一份当前值（否则切页要干等 10 秒）
	if err := c1.WriteJSON(map[string]any{"t": "sub", "topics": []string{"vol"}, "screen": 0}); err != nil {
		t.Fatal(err)
	}
	if got := read(c1, "vol"); !strings.Contains(got, `"v":9`) {
		t.Fatalf("vol 载荷不对: %s", got)
	}

	// c2 只订阅 fm：广播 vol 不能发给它
	if err := c2.WriteJSON(map[string]any{"t": "sub", "topics": []string{"fm"}, "screen": 0}); err != nil {
		t.Fatal(err)
	}
	read(c2, "fm")
	h.broadcast(tpBit(tpVol), []byte(`{"t":"vol","v":1}`))
	h.broadcast(tpBit(tpFM), []byte(`{"t":"fm","s":{"status":"playing"}}`))

	// c1 应该收到 vol 广播；c2 应该只收到 fm 广播
	if got := read(c1, "vol"); !strings.Contains(got, `"v":1`) {
		t.Fatalf("c1 的 vol 广播不对: %s", got)
	}
	if got := read(c2, "fm"); !strings.Contains(got, "playing") {
		t.Fatalf("c2 的 fm 广播不对: %s", got)
	}

	// ping/pong 保活
	if err := c1.WriteJSON(map[string]any{"t": "ping"}); err != nil {
		t.Fatal(err)
	}
	read(c1, "pong")

	// 断线后 hub 里不能留尸体（否则之后每次广播都写一条废连接）
	time.Sleep(200 * time.Millisecond)
	if n := len(h.targets(tpBit(tpVol))); n != 1 {
		t.Errorf("应只剩 c1 订阅 vol，得到 %d", n)
	}
}
