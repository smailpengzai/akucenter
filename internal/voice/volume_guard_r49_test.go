package voice

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
)

type volMock struct {
	mu    sync.Mutex
	cur   int
	posts []int
}

func (s *volMock) serve(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	switch {
	case r.Method == http.MethodGet && r.URL.Path == "/api/volume":
		fmt.Fprintf(w, "%d", s.cur)
	case r.Method == http.MethodPost && r.URL.Path == "/api/volume":
		var body map[string]int
		_ = json.NewDecoder(r.Body).Decode(&body)
		s.posts = append(s.posts, body["volume"])
		s.cur = body["volume"]
		w.Write([]byte(`{"ok":true}`))
	default:
		w.Write([]byte(`{}`))
	}
}

func (s *volMock) snapshot() (int, []int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.cur, append([]int(nil), s.posts...)
}

func newAudibleClient(t *testing.T, start int) (*Client, *volMock) {
	t.Helper()
	m := &volMock{cur: start}
	srv := httptest.NewServer(http.HandlerFunc(m.serve))
	t.Cleanup(srv.Close)
	api := NewAPI(srv.URL)
	return &Client{api: api, tools: NewTools(api)}, m
}

func TestEnsureAudibleRestoresZeroVolume(t *testing.T) {
	c, m := newAudibleClient(t, 0)
	c.ensureAudible("会话开始")
	cur, posts := m.snapshot()
	if cur != 42 || len(posts) != 1 || posts[0] != 42 {
		t.Fatalf("功放 0 档应恢复到 42，实得 cur=%d posts=%v", cur, posts)
	}
}

func TestEnsureAudibleLeavesNonZeroAlone(t *testing.T) {
	c, m := newAudibleClient(t, 40)
	c.ensureAudible("会话开始")
	cur, posts := m.snapshot()
	if cur != 40 || len(posts) != 0 {
		t.Fatalf("非 0 档位不该动，实得 cur=%d posts=%v", cur, posts)
	}
}

func TestEnsureAudibleRespectsUserMute(t *testing.T) {
	c, m := newAudibleClient(t, 0)
	c.tools.muted = true // 用户明确说过「静音」
	c.ensureAudible("会话开始")
	cur, posts := m.snapshot()
	if cur != 0 || len(posts) != 0 {
		t.Fatalf("用户主动静音不该被顶回，实得 cur=%d posts=%v", cur, posts)
	}
}

func TestEnsureAudibleEnvOverrideAndDisable(t *testing.T) {
	t.Setenv("AKU_VOICE_MIN_VOLUME", "30")
	c, m := newAudibleClient(t, 0)
	c.ensureAudible("会话开始")
	if _, posts := m.snapshot(); len(posts) != 1 || posts[0] != 30 {
		t.Fatalf("环境变量应指定 30 档，实得 %v", posts)
	}

	t.Setenv("AKU_VOICE_VOLUME_GUARD", "0")
	c2, m2 := newAudibleClient(t, 0)
	c2.ensureAudible("会话开始")
	if _, posts := m2.snapshot(); len(posts) != 0 {
		t.Fatalf("关闭后不该动作，实得 %v", posts)
	}
}
