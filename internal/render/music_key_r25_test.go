package render

import "testing"

// r25：状态胶囊画在静态底图上，key 必须带上 Buffering，否则缓存结束
// 变成「正在播放」时底图不重建，屏幕会永远停在「缓存中」。
func TestMusicKeyIncludesBufferingR25(t *testing.T) {
	r := &Renderer{}
	base := MusicInfo{Name: "晴天", Singer: "周杰伦", Playing: true, Status: "playing"}

	r.SetMusic(base)
	kPlaying := r.musicKey()

	buf := base
	buf.Buffering = true
	r.SetMusic(buf)
	kBuffering := r.musicKey()

	if kPlaying == kBuffering {
		t.Fatalf("Buffering 变化后 musicKey 没变（%q），屏幕会一直停在缓存中", kPlaying)
	}

	// 反过来也要能识别：出缓存回到正在播放，key 必须和最初一致，
	// 这样底图会重建一次，胶囊改回「正在播放」。
	r.SetMusic(base)
	if got := r.musicKey(); got != kPlaying {
		t.Fatalf("回到非缓存态 key 不一致: %q != %q", got, kPlaying)
	}
}
