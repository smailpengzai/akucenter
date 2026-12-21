package hotspot

import (
	_ "embed"
	"encoding/json"
	"net"
	"net/http"
	"strings"
)

//go:embed portal.html
var portalHTML []byte

// Register 挂 portal 页与配网接口。路径刻意独立于 /api/net/*：
// AP 开放期间任何人连上来都能访问这几个接口，不能让陌生人有机会调
// /api/net/forget 把设备网络删掉。
func (m *Manager) Register(mm *http.ServeMux) {
	mm.HandleFunc("GET /portal", m.handlePortal)
	mm.HandleFunc("GET /portal/{$}", m.handlePortal)
	mm.HandleFunc("GET /api/hotspot/state", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, map[string]any{"ok": true, "state": m.Snapshot()})
	})
	mm.HandleFunc("GET /api/hotspot/scan", func(w http.ResponseWriter, r *http.Request) {
		if m.cfg.Scan == nil {
			writeJSON(w, map[string]any{"ok": false, "error": "本机没有扫描能力"})
			return
		}
		list, err := m.cfg.Scan()
		if err != nil {
			writeJSON(w, map[string]any{"ok": false, "error": err.Error()})
			return
		}
		writeJSON(w, map[string]any{"ok": true, "list": list})
	})
	mm.HandleFunc("GET /api/hotspot/saved", func(w http.ResponseWriter, r *http.Request) {
		if m.cfg.Saved == nil {
			writeJSON(w, map[string]any{"ok": true, "list": []any{}})
			return
		}
		list, err := m.cfg.Saved()
		if err != nil {
			writeJSON(w, map[string]any{"ok": true, "list": []any{}})
			return
		}
		writeJSON(w, map[string]any{"ok": true, "list": list})
	})
	mm.HandleFunc("POST /api/hotspot/forget", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			UUID string `json:"uuid"`
		}
		defer r.Body.Close()
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			writeJSON(w, map[string]any{"ok": false, "error": "参数解析失败"})
			return
		}
		if m.cfg.Forget == nil {
			writeJSON(w, map[string]any{"ok": false, "error": "本机没有配网能力"})
			return
		}
		if err := m.cfg.Forget(body.UUID); err != nil {
			writeJSON(w, map[string]any{"ok": false, "error": err.Error()})
			return
		}
		writeJSON(w, map[string]any{"ok": true})
	})
	mm.HandleFunc("POST /api/hotspot/connect", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			SSID     string `json:"ssid"`
			Password string `json:"password"`
			Hidden   bool   `json:"hidden"`
		}
		defer r.Body.Close()
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			writeJSON(w, map[string]any{"ok": false, "error": "参数解析失败"})
			return
		}
		res, err := m.ConnectPortal(body.SSID, body.Password, body.Hidden)
		if err != nil {
			writeJSON(w, map[string]any{"ok": false, "error": err.Error(), "result": res})
			return
		}
		writeJSON(w, map[string]any{"ok": true, "result": res, "sta": staInfo()})
	})
}

func (m *Manager) handlePortal(w http.ResponseWriter, r *http.Request) {
	h := w.Header()
	h.Set("Content-Type", "text/html; charset=utf-8")
	h.Set("Cache-Control", "no-store, must-revalidate")
	// 手机浏览器缓存 portal 页会导致「改完密码还是旧页面」，明确禁掉
	h.Set("Pragma", "no-cache")
	_, _ = w.Write(portalHTML)
}

// Wrap 是 captive portal 的核心：热点开着的时候，把一切请求都导到配网页。
//
// Android / iOS / Windows 判定「这个网需要登录」的机制各不相同，但都能被
// 一个 302 触发：它们的探测地址被 DNS 劫持到我们 80 端口，拿到 302 就认定
// 是 captive portal 并弹出登录页，随后浏览器跟随 302 落到 /portal。
func (m *Manager) Wrap(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !m.Active() || !fromPortal(r) {
			next.ServeHTTP(w, r)
			return
		}
		if portalAllowed(r.URL.Path) {
			next.ServeHTTP(w, r)
			return
		}
		if strings.HasPrefix(r.URL.Path, "/api/") {
			w.Header().Set("Content-Type", "application/json; charset=utf-8")
			w.Header().Set("Cache-Control", "no-store")
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(`{"ok":false,"error":"设备正在配网模式，请先在配网页连接 WiFi"}`))
			return
		}
		// 探测 URL 与任意网页都落到配网页
		http.Redirect(w, r, "http://"+Gateway+"/portal", http.StatusFound)
	})
}

// portalAllowed 是开放热点期间唯一放行的路径集合。
func portalAllowed(p string) bool {
	if p == "/portal" || p == "/portal/" {
		return true
	}
	switch p {
	case "/api/hotspot/state", "/api/hotspot/scan",
		"/api/hotspot/saved", "/api/hotspot/connect", "/api/hotspot/forget":
		return true
	}
	return false
}

// fromPortal 判断请求是不是热点里的手机发来的。
//
// 只劫持 10.42.0.0/24：热点开着的时候设备可能已经连回原来的局域网，
// 家里/公司的电脑还有权用控制台。早先按「非回环就劫持」写，结果这种
// 时候局域网访问全被 302/403 挡掉，看着像服务挂了。
func fromPortal(r *http.Request) bool {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = r.RemoteAddr
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.To4() != nil && apNet.Contains(ip)
}

// apNet 是热点 DHCP 发出去的网段（见 dnsmasqConf 的 dhcp-range）。
var apNet = func() *net.IPNet {
	_, n, err := net.ParseCIDR(Gateway + "/24")
	if err != nil {
		panic(err)
	}
	return n
}()

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	_ = json.NewEncoder(w).Encode(v)
}

// ClientCount 给控制台用：显示当前有几个人连在配网热点上。
func (m *Manager) ClientCount() int {
	if !m.isActive() {
		return 0
	}
	return countClients()
}
