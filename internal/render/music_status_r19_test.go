package render

import "testing"

// r19：缓存期间设备屏幕不能再显示「正在播放」，否则用户会以为已经出声。
func TestMusicStatusBufferingR19(t *testing.T) {
	cases := []struct {
		name string
		in   MusicInfo
		want string
	}{
		{"缓存中优先于正在播放", MusicInfo{Playing: true, Buffering: true}, "缓存中"},
		{"缓存中优先于连接中", MusicInfo{Playing: true, Buffering: true, Status: "connecting"}, "缓存中"},
		{"暂停优先于缓存中", MusicInfo{Playing: true, Paused: true, Buffering: true}, "已暂停"},
		{"失败优先于缓存中", MusicInfo{Playing: true, Buffering: true, Status: "error"}, "播放失败"},
		{"正常播放仍是正在播放", MusicInfo{Playing: true}, "正在播放"},
		{"未播放仍是待机", MusicInfo{}, "待机"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, _ := musicStatus(c.in)
			if got != c.want {
				t.Fatalf("musicStatus(%+v) = %q, want %q", c.in, got, c.want)
			}
		})
	}
}
