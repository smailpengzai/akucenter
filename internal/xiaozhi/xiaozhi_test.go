package xiaozhi

import "testing"

// r65：电源键四态轮转 时钟 → 机器人 → 小智(聊天页) → 复读鸭 → 时钟。
func TestPowerClickCycleFourStations(t *testing.T) {
	d := &stubDisplay{page: "clock"}
	var log []string
	cy := &Cycle{
		XZ:             New("http://127.0.0.1:1"),
		D:              d,
		ExternalActive: func() bool { return false },
		Voice: func() error {
			log = append(log, "voice")
			d.SetPage("chat")
			return nil
		},
		VoiceExit: func() error {
			log = append(log, "voiceExit")
			return nil
		},
		DuckEnter: func() error {
			log = append(log, "duckEnter")
			d.SetPage("duck")
			return nil
		},
		DuckExit: func() error {
			log = append(log, "duckExit")
			d.SetPage("clock")
			return nil
		},
	}

	st, err := cy.Next()
	if err != nil || st != "pet" || d.Page() != "pet" {
		t.Fatalf("时钟 → %q,%v page=%q，期望 pet", st, err, d.Page())
	}
	st, err = cy.Next()
	if err != nil || st != "chat" || d.Page() != "chat" {
		t.Fatalf("机器人 → %q,%v page=%q，期望 chat", st, err, d.Page())
	}
	st, err = cy.Next()
	if err != nil || st != "duck" || d.Page() != "duck" {
		t.Fatalf("小智 → %q,%v page=%q，期望 duck", st, err, d.Page())
	}
	st, err = cy.Next()
	if err != nil || st != "clock" || d.Page() != "clock" {
		t.Fatalf("复读鸭 → %q,%v page=%q，期望 clock", st, err, d.Page())
	}
	want := []string{"voice", "voiceExit", "duckEnter", "duckExit"}
	if len(log) != len(want) {
		t.Fatalf("回调序列 = %v，期望 %v", log, want)
	}
	for i := range want {
		if log[i] != want[i] {
			t.Fatalf("回调序列 = %v，期望 %v", log, want)
		}
	}

	// /api/state 里的轮转顺序：复读鸭紧接在小智后面
	cy.D.SetPage("duck")
	m := cy.State()
	cycle, _ := m["power_click_cycle"].([]string)
	expect := []string{"clock", "pet", "chat", "duck"}
	if len(cycle) != len(expect) {
		t.Fatalf("power_click_cycle = %v，期望 %v", cycle, expect)
	}
	for i := range expect {
		if cycle[i] != expect[i] {
			t.Fatalf("power_click_cycle = %v，期望 %v", cycle, expect)
		}
	}
	if st, _ := m["station"].(string); st != "duck" {
		t.Fatalf("station = %q，期望 duck", st)
	}
}

type stubDisplay struct{ page string }

func (s *stubDisplay) Page() string      { return s.page }
func (s *stubDisplay) SetPage(p string)  { s.page = p }
func (s *stubDisplay) Suspended() bool   { return false }
func (s *stubDisplay) SetSuspended(bool) {}
