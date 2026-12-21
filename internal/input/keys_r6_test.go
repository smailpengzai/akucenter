package input

import "testing"

// 音乐播放时机身按键改做播放器控制，普通映射不能串进来。
func TestMusicActionFor(t *testing.T) {
	cases := []struct{ key, gesture, want string }{
		{"power", "click", "music_toggle"},
		{"power", "double", "music_toggle"},
		{"power", "triple", "music_toggle"},
		{"power", "quad", "music_toggle"},
		{"power", "long", "music_toggle"},
		{"volup", "click", "music_volup"},
		{"volup", "double", "music_next"},
		{"voldown", "click", "music_voldown"},
		{"voldown", "double", "music_prev"},
		// 音乐播放时不再触发机器人互动 / 系统音量，避免抢喇叭或多调一档。
		{"volup", "triple", ""},
		{"volup", "long", ""},
		{"voldown", "triple", ""},
		{"voldown", "long", ""},
	}
	for _, c := range cases {
		got, _ := musicActionFor(c.key, c.gesture)
		if got != c.want {
			t.Errorf("musicActionFor(%s,%s) = %q, want %q", c.key, c.gesture, got, c.want)
		}
	}
}

func TestMusicModeEmit(t *testing.T) {
	var got []string
	m := &Manager{cfg: defaultConfig(), onAction: func(a Action) { got = append(got, a.Do) }}
	m.SetMusicAware(func() bool { return true })
	for _, tc := range []struct{ key, gesture, want string }{
		{"volup", "click", "music_volup"},
		{"volup", "double", "music_next"},
		{"voldown", "click", "music_voldown"},
		{"voldown", "double", "music_prev"},
		{"power", "click", "music_toggle"},
	} {
		a := m.Simulate(tc.key, tc.gesture)
		if a.Do != tc.want {
			t.Errorf("Simulate(%s,%s).Do = %q, want %q", tc.key, tc.gesture, a.Do, tc.want)
		}
	}
	if len(got) != 5 {
		t.Errorf("回调次数 = %d, want 5", len(got))
	}

	// 退出音乐模式后恢复原映射：音量键非机器人页应交还系统。
	m.SetMusicAware(func() bool { return false })
	if a := m.Simulate("volup", "double"); a.Do != "skipped" {
		t.Errorf("非音乐模式音量键 Do = %q, want skipped", a.Do)
	}
}
