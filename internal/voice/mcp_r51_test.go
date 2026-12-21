package voice

// r51：MCP 接入点从「只读 env」变成「网页可改」。这里钉住三件容易回退的事：
// 1) token 不能整串漏到日志/状态行；2) 地址只接受 ws(s)，空串表示关闭；
// 3) SetURL 之后状态立刻变，且唤醒 Run 的等待。

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestMaskMCP(t *testing.T) {
	cases := []struct{ in, want string }{
		{"", ""},
		{"wss://api.xiaozhi.me/mcp/", "wss://api.xiaozhi.me/mcp/"},
		{"wss://x/mcp/?token=abcdefghijklmnop", "wss://x/mcp/?token=abcd…mnop"},
		{"wss://x/mcp/?token=abc", "wss://x/mcp/?token=***"},
		{"wss://x/mcp/?token=abcdefghijkl&foo=1", "wss://x/mcp/?token=abcd…ijkl&foo=1"},
	}
	for _, c := range cases {
		if got := MaskMCP(c.in); got != c.want {
			t.Errorf("MaskMCP(%q) = %q, want %q", c.in, got, c.want)
		}
	}
	// 脱敏后的串必须真的不含原 token 中段
	secret := "eyJhbGciOiJIUzI1NiJ9.payload.signature"
	masked := MaskMCP("wss://x/?token=" + secret)
	if strings.Contains(masked, "payload") {
		t.Errorf("脱敏没盖住 token 中段: %s", masked)
	}
}

func TestValidMCPURL(t *testing.T) {
	ok := []string{"", "  ", "ws://127.0.0.1:8080/mcp", "wss://api.xiaozhi.me/mcp/?token=x"}
	for _, u := range ok {
		if err := ValidMCPURL(u); err != nil {
			t.Errorf("ValidMCPURL(%q) 应通过，实际 %v", u, err)
		}
	}
	bad := []string{"http://x/mcp", "https://x/mcp", "api.xiaozhi.me", "ftp://x"}
	for _, u := range bad {
		if err := ValidMCPURL(u); err == nil {
			t.Errorf("ValidMCPURL(%q) 应拒绝", u)
		}
	}
}

func TestMCPConfigRoundTrip(t *testing.T) {
	dir := t.TempDir()
	if got := LoadMCPURL(dir); got != "" {
		t.Fatalf("文件不存在时应为空，实际 %q", got)
	}
	u := "wss://api.xiaozhi.me/mcp/?token=abcdefghijklmnop"
	if err := SaveMCPURL(dir, "  "+u+"  "); err != nil {
		t.Fatalf("保存失败: %v", err)
	}
	c := LoadMCPConfig(dir)
	if c.URL != u {
		t.Errorf("URL = %q, want %q（应去掉首尾空格）", c.URL, u)
	}
	if c.Source != "web" {
		t.Errorf("Source = %q, want web", c.Source)
	}
	if c.Updated == "" {
		t.Error("Updated 应写入保存时间")
	}
	if _, err := os.Stat(filepath.Join(dir, mcpConfigFile+".tmp")); !os.IsNotExist(err) {
		t.Error("原子写应把 .tmp 改名为正式文件，不该残留")
	}

	// 清空 = 关闭
	if err := SaveMCPURL(dir, ""); err != nil {
		t.Fatalf("清空失败: %v", err)
	}
	if got := LoadMCPURL(dir); got != "" {
		t.Errorf("清空后应为空，实际 %q", got)
	}
}

func TestLoadMCPConfigBrokenFile(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, mcpConfigFile), []byte("{not json"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := LoadMCPURL(dir); got != "" {
		t.Errorf("坏文件应按未配置处理，实际 %q", got)
	}
}

func TestMCPStateFollowsSetURL(t *testing.T) {
	m := NewMCP("", nil)
	if st := m.State(); st["configured"] != false || st["connected"] != false {
		t.Fatalf("空地址状态不对: %v", st)
	}
	if n, _ := m.State()["tools"].(int); n != 2 {
		t.Errorf("内置工具数应为 2，实际 %v", m.State()["tools"])
	}

	u := "wss://api.xiaozhi.me/mcp/?token=abcdefghijklmnop"
	if old := m.SetURL(u); old != "" {
		t.Errorf("旧地址应为空，实际 %q", old)
	}
	st := m.State()
	if st["configured"] != true {
		t.Error("SetURL 后应为已配置")
	}
	if st["url"] != u {
		t.Errorf("url 应给编辑框回填完整值，实际 %v", st["url"])
	}
	if st["masked"] != "wss://api.xiaozhi.me/mcp/?token=abcd…mnop" {
		t.Errorf("masked 没脱敏: %v", st["masked"])
	}

	// 同值不算变更
	if old := m.SetURL(u); old != u {
		t.Errorf("同值 SetURL 应原样返回，实际 %q", old)
	}

	m.SetURL("")
	if st := m.State(); st["configured"] != false {
		t.Error("清空后应为未配置")
	}
}

func TestMCPWakeUnblocksWait(t *testing.T) {
	m := NewMCP("", nil)
	done := make(chan struct{})
	go func() {
		m.wait(5 * time.Second)
		close(done)
	}()
	time.Sleep(20 * time.Millisecond)
	m.SetURL("wss://example.com/mcp/?token=abcdefgh")

	select {
	case <-done:
	case <-time.After(500 * time.Millisecond):
		t.Fatal("SetURL 应唤醒 Run 的等待，否则要等满 5 秒才重连")
	}
}

func TestMCPStateErrorIsMasked(t *testing.T) {
	m := NewMCP("", nil)
	// 模拟一次带完整 token 的拨号失败
	m.fail(errString("dial wss://x/?token=secret-token-value: boom"), "wss://x/?token=secret-token-value")
	st := m.State()
	if strings.Contains(st["last_error"].(string), "secret-token-value") {
		t.Errorf("错误信息没脱敏: %v", st["last_error"])
	}
	if st["connected"] != false {
		t.Error("失败后应为未连接")
	}
}

type errString string

func (e errString) Error() string { return string(e) }
