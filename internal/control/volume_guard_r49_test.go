package control

import (
	"errors"
	"testing"
)

func newTestGuard(cur int) (*VolumeGuard, *int, *[]int) {
	sets := []int{}
	v := cur
	get := func() (int, error) { return v, nil }
	set := func(n int) error { sets = append(sets, n); v = n; return nil }
	g := &VolumeGuard{get: get, set: set, min: DefaultPlayVolume, enabled: true}
	return g, &v, &sets
}

func TestVolumeGuardKeepsNonZeroAndRemembers(t *testing.T) {
	g, cur, sets := newTestGuard(40)
	if _, _, changed, err := g.Ensure(); err != nil || changed {
		t.Fatalf("非 0 档位不该改：changed=%v err=%v", changed, err)
	}
	*cur = 0 // 厂商按键把功放打到 0
	from, to, changed, err := g.Ensure()
	if err != nil || !changed || from != 0 || to != 40 {
		t.Fatalf("期望 0→40，实得 %d→%d changed=%v err=%v", from, to, changed, err)
	}
	if len(*sets) != 1 || (*sets)[0] != 40 {
		t.Fatalf("只应写一次 40 档，实得 %v", *sets)
	}
}

func TestVolumeGuardRemembersUserLevel(t *testing.T) {
	g, cur, sets := newTestGuard(25)
	g.Ensure() // 记住 25
	*cur = 0
	_, to, _, _ := g.Ensure()
	if to != 25 || (*sets)[0] != 25 {
		t.Fatalf("应恢复用户自己调的 25 档，实得 %d / %v", to, *sets)
	}
}

func TestVolumeGuardFallsBackToDefault(t *testing.T) {
	g, _, sets := newTestGuard(0) // 进程刚起来就是 0，没有历史档位
	_, to, changed, err := g.Ensure()
	if err != nil || !changed || to != DefaultPlayVolume || len(*sets) != 1 {
		t.Fatalf("应恢复默认 %d 档，实得 %d changed=%v err=%v sets=%v",
			DefaultPlayVolume, to, changed, err, *sets)
	}
}

func TestVolumeGuardDoesNotBlockPlayOnError(t *testing.T) {
	sets := 0
	g := &VolumeGuard{
		get:     func() (int, error) { return 0, errors.New("amixer 挂了") },
		set:     func(int) error { sets++; return nil },
		min:     DefaultPlayVolume,
		enabled: true,
	}
	_, _, changed, err := g.Ensure()
	if err == nil || changed || sets != 0 {
		t.Fatalf("读失败应返回错误且不写：err=%v changed=%v sets=%d", err, changed, sets)
	}

	off := &VolumeGuard{
		get:     func() (int, error) { return 0, nil },
		set:     func(int) error { sets++; return nil },
		min:     DefaultPlayVolume,
		enabled: false,
	}
	if _, _, changed, err := off.Ensure(); err != nil || changed || sets != 0 {
		t.Fatalf("关闭后应完全不动作：err=%v changed=%v sets=%d", err, changed, sets)
	}
}

func TestUserMuteMarker(t *testing.T) {
	c := New()
	if c.UserMuted() {
		t.Fatal("新控制器不该被标记为主动静音")
	}
	c.setUserMuted(true) // 等价于 POST /api/volume {"volume":0}
	if !c.UserMuted() {
		t.Fatal("主动静音标记没生效，播放中的自愈会顶回用户静音")
	}
	c.ClearUserMute() // 音量被外部调回非 0
	if c.UserMuted() {
		t.Fatal("音量恢复后旧标记应清掉，否则下次误静音不会自愈")
	}
}

func TestRestoreVolume(t *testing.T) {
	cases := []struct{ last, min, want int }{
		{40, 40, 40},
		{25, 40, 25},
		{0, 40, 40},
		{0, 0, 0},
		{70, 40, 70},
		{16, 40, 40}, // 现场：按键把音量扫到 16 档，恢复完仍近乎无声
		{2, 40, 40},  // r34 现场 2/63 ≈ -61dB
		{8, 10, 10},  // 用户自定义更低档位时尊重配置
	}
	for _, c := range cases {
		if got := restoreVolume(c.last, c.min); got != c.want {
			t.Errorf("restoreVolume(%d,%d)=%d，期望 %d", c.last, c.min, got, c.want)
		}
	}
}
