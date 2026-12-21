package music

import (
	"os/exec"
	"testing"
	"time"
)

// r20：216 秒的歌走到 493 秒仍在「播放中」，判定必须明确且不能误伤正常播放。
func TestShouldForceAdvanceR20(t *testing.T) {
	cases := []struct {
		name    string
		elapsed float64
		dur     float64
		want    bool
	}{
		{"正常播放中", 10, 216, false},
		{"刚好到曲长", 216, 216, false},
		{"超出 4 秒仍给缓冲余量", 220, 216, false},
		{"超出 8 秒边界不算", 224, 216, false},
		{"超出 9 秒判定卡死", 225, 216, true},
		{"现场卡死数据", 493.6, 216, true},
		{"元数据缺失时不误判", 500, 0, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := shouldForceAdvance(c.elapsed, c.dur); got != c.want {
				t.Fatalf("shouldForceAdvance(%v,%v) = %v, want %v", c.elapsed, c.dur, got, c.want)
			}
		})
	}
}

// r20：看门狗 kill 掉的进程，waitCmd 必须按「正常播完」触发下一曲，
// 不能当成失败去累加 autoFailStreak 或写 error（否则会误报播放失败）。
func TestWaitCmdForceFinishedR20(t *testing.T) {
	cmd := exec.Command("sleep", "30")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	p := &Player{
		seq: 1, launchAt: time.Now().Add(-10 * time.Second),
		forceFinished: true,
		state: State{
			Playing: true, Status: "playing", Index: 0,
			Queue: []Song{{Name: "当前曲"}, {Name: "下一曲"}},
		},
	}
	done := make(chan struct{})
	go func() { p.waitCmd(1, cmd); close(done) }()
	_ = cmd.Process.Kill()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("waitCmd 未返回")
	}
	st := p.State()
	if !st.AutoNext {
		t.Fatal("卡死强制结束后应请求自动切下一曲")
	}
	if st.Status == "error" || st.Error != "" {
		t.Fatalf("不应误报播放失败: status=%q error=%q", st.Status, st.Error)
	}
	if p.autoFailStreak != 0 {
		t.Fatalf("不应累加失败计数: %d", p.autoFailStreak)
	}
}
