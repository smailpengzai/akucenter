package hotspot

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// SSID 必须能跨重启复用：用户记住的名字不能每次开机都变。
func TestEnsureSSIDPersists(t *testing.T) {
	dir := t.TempDir()
	a := ensureSSID(dir)
	if !isValidSSID(a) {
		t.Fatalf("生成的 SSID 不合法：%q", a)
	}
	b := ensureSSID(dir)
	if a != b {
		t.Fatalf("第二次应复用同一个 SSID：%q != %q", a, b)
	}
	raw, err := os.ReadFile(filepath.Join(dir, "hotspot.conf"))
	if err != nil {
		t.Fatalf("没写出配置文件：%v", err)
	}
	if !strings.Contains(string(raw), a) {
		t.Fatalf("配置文件里没有 SSID：%s", raw)
	}
}

// 手改坏了配置就重新生成，不能让设备带着一个非法 SSID 起热点。
func TestEnsureSSIDRejectsGarbage(t *testing.T) {
	dir := t.TempDir()
	_ = os.WriteFile(filepath.Join(dir, "hotspot.conf"), []byte("ssid=我的热点\n"), 0o644)
	got := ensureSSID(dir)
	if !isValidSSID(got) {
		t.Fatalf("非法配置应被忽略，实际 %q", got)
	}
}

// 去掉 I/O/0/1 就是为了手机上别念错，这里守住这条约束。
func TestSSIDAlphabetNoConfusables(t *testing.T) {
	for _, ch := range "IO01" {
		if strings.ContainsRune(ssidAlphabet, ch) {
			t.Fatalf("字母表不该包含易混字符 %q", ch)
		}
	}
	for i := 0; i < 200; i++ {
		s := randSuffix(ssidLen)
		if len(s) != ssidLen {
			t.Fatalf("长度不对：%q", s)
		}
		for _, c := range s {
			if !strings.ContainsRune(ssidAlphabet, c) {
				t.Fatalf("出现字母表外的字符：%q", s)
			}
		}
	}
}

func TestPortalAllowed(t *testing.T) {
	yes := []string{"/portal", "/portal/", "/api/hotspot/state",
		"/api/hotspot/scan", "/api/hotspot/saved", "/api/hotspot/connect",
		"/api/hotspot/forget"}
	for _, p := range yes {
		if !portalAllowed(p) {
			t.Fatalf("%s 应该放行", p)
		}
	}
	no := []string{"/", "/index.html", "/api/net/forget", "/api/net/connect",
		"/api/music/play", "/api/hotspot/../net/forget"}
	for _, p := range no {
		if portalAllowed(p) {
			t.Fatalf("%s 不该放行", p)
		}
	}
}

// 热点开着时：任意网页/探测地址 302 到门户，API 直接 403，
// 但门户自身与本机回环必须正常。
func TestWrapWhileActive(t *testing.T) {
	m := &Manager{active: true, ssid: "aku-TEST"}
	next := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("next"))
	})
	h := m.Wrap(next)

	cases := []struct {
		path string
		from string
		want int
	}{
		{"/generate_204", "10.42.0.23:5555", http.StatusFound},
		{"/hotspot-detect.html", "10.42.0.23:5555", http.StatusFound},
		{"/", "10.42.0.23:5555", http.StatusFound},
		{"/api/net/forget", "10.42.0.23:5555", http.StatusForbidden},
		{"/portal", "10.42.0.23:5555", http.StatusOK},
		{"/api/hotspot/state", "10.42.0.23:5555", http.StatusOK},
		{"/api/health", "127.0.0.1:4444", http.StatusOK},
		// 热点开着但设备已连回局域网：LAN 客户端照常访问控制台
		{"/api/health", "192.168.0.50:5555", http.StatusOK},
		{"/", "192.168.0.50:5555", http.StatusOK},
	}
	for _, c := range cases {
		r := httptest.NewRequest("GET", c.path, nil)
		r.RemoteAddr = c.from
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != c.want {
			t.Fatalf("%s 来自 %s：期望 %d，实际 %d", c.path, c.from, c.want, w.Code)
		}
		if c.want == http.StatusFound {
			if loc := w.Header().Get("Location"); loc != "http://"+Gateway+"/portal" {
				t.Fatalf("%s 的跳转地址不对：%s", c.path, loc)
			}
		}
	}
}

// 热点没开时一切照旧，控制台不能被拦。
func TestWrapWhenInactive(t *testing.T) {
	m := &Manager{}
	next := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("next"))
	})
	r := httptest.NewRequest("GET", "/api/music/status", nil)
	r.RemoteAddr = "10.42.0.23:5555"
	w := httptest.NewRecorder()
	m.Wrap(next).ServeHTTP(w, r)
	if w.Code != http.StatusOK || w.Body.String() != "next" {
		t.Fatalf("未开热点时应直通，实际 %d %q", w.Code, w.Body.String())
	}
}
