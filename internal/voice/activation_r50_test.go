package voice

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
)

func TestActivationManagerRefreshAndBound(t *testing.T) {
	var mu sync.Mutex
	// 真机 OTA 响应：websocket 可用，但设备仍待绑定。
	body := `{"websocket":{"url":"wss://api.tenclass.net/xiaozhi/v1/","token":"test-token"},` +
		`"activation":{"code":"676221","message":"xiaozhi.me\n676221",` +
		`"challenge":"6ce929b5-1b51-41a8-af26-77ef099f1cfb"}}`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.Header.Get("Device-Id") != "44:2c:05:f9:26:64" {
			t.Errorf("OTA 请求头不对: %s %v", r.Method, r.Header)
		}
		mu.Lock()
		b := body
		mu.Unlock()
		fmt.Fprint(w, b)
	}))
	defer srv.Close()

	m := NewActivationManager(srv.URL, "44:2c:05:f9:26:64", "cid-1")
	st := m.Refresh()
	if !st.Required || st.Bound || st.Code != "676221" || st.URL != ActivationSite ||
		st.Challenge != "6ce929b5-1b51-41a8-af26-77ef099f1cfb" {
		t.Fatalf("未绑定状态解析错误: %+v", st)
	}
	if u, tok := m.Credentials(); u == "" || tok != "test-token" {
		t.Fatalf("连接凭证丢了: %q %q", u, tok)
	}

	// 用户去 xiaozhi.me 绑定后，官方 OTA 不再下发 activation。
	// 但官方也会间歇性漏发，所以前两次仍保留旧验证码，不误判已绑定。
	mu.Lock()
	body = `{"websocket":{"url":"wss://api.tenclass.net/xiaozhi/v1/","token":"real-token"}}`
	mu.Unlock()
	for i := 1; i < activationMissingLimit; i++ {
		st = m.Refresh()
		if !st.Required || st.Bound || st.Code != "676221" {
			t.Fatalf("第 %d 次缺码不该翻转状态: %+v", i, st)
		}
	}
	// 中间又给了一次码（间歇性下发），计数必须清零，不能累积到误判。
	mu.Lock()
	body = `{"websocket":{"url":"wss://x","token":"t"},"activation":{"code":"676221","message":"xiaozhi.me\n676221"}}`
	mu.Unlock()
	m.Refresh()
	mu.Lock()
	body = `{"websocket":{"url":"wss://api.tenclass.net/xiaozhi/v1/","token":"real-token"}}`
	mu.Unlock()
	st = m.Refresh()
	if st.Bound {
		t.Fatalf("重新给码后不该累积成已绑定: %+v", st)
	}

	// 真正绑定完成：连续够多次都没有 activation，才翻转为已绑定。
	for i := 0; i < activationMissingLimit; i++ {
		st = m.Refresh()
	}
	if st.Required || !st.Bound || st.Code != "" || st.Updated == "" {
		t.Fatalf("绑定后状态应翻转: %+v", st)
	}
	if _, tok := m.Credentials(); tok != "real-token" {
		t.Fatalf("绑定后的新凭证没被采用: %q", tok)
	}
}

func TestActivationManagerStartsBoundWhenNeverNeeded(t *testing.T) {
	// 已经绑定好的设备重启：第一次 OTA 就没有 activation，应立刻显示已绑定，
	// 不能让用户再等三次刷新才看到「已绑定」。
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"websocket":{"url":"wss://x","token":"real-token"}}`)
	}))
	defer srv.Close()
	st := NewActivationManager(srv.URL, "mac", "cid").Refresh()
	if !st.Bound || st.Required || st.Code != "" {
		t.Fatalf("已绑定设备应一次识别: %+v", st)
	}
}

func TestActivationManagerOTAError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadGateway)
		fmt.Fprint(w, "upstream down")
	}))
	defer srv.Close()
	m := NewActivationManager(srv.URL, "mac", "cid")
	st := m.Refresh()
	if st.Error == "" || st.DeviceID != "mac" {
		t.Fatalf("OTA 失败应带 error 且保留设备号: %+v", st)
	}
	if u, _ := m.Credentials(); u != "" {
		t.Fatalf("OTA 失败不该留下连接凭证: %q", u)
	}
}

func TestOTAFullParsesActivation(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"websocket":{"url":"wss://x","token":"t"},"activation":{"code":"123456","message":"xiaozhi.me\n123456"}}`)
	}))
	defer srv.Close()
	res, err := OTAFull(srv.URL, "mac", "cid", "1.0.0", "akubox")
	if err != nil || res.WSURL != "wss://x" || res.Activation.Code != "123456" {
		t.Fatalf("OTAFull 解析错误: %+v err=%v", res, err)
	}
	b, _ := json.Marshal(res.Activation)
	if string(b) == "" {
		t.Fatal("activation 应可序列化给控制台")
	}
}
