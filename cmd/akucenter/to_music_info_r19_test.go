package main

import (
	"testing"

	"akucenter/internal/music"
)

// r19：播放器状态里的 Buffering 必须传到渲染层，屏幕才能显示「缓存中」。
func TestToMusicInfoBufferingR19(t *testing.T) {
	v := toMusicInfo(music.State{
		Playing: true, Buffering: true, Status: "playing",
		Song: &music.Song{Name: "测试曲", Singer: "测试歌手"},
	})
	if !v.Buffering {
		t.Fatal("toMusicInfo 丢失了 Buffering，屏幕会误显示「正在播放」")
	}
	if !v.Playing || v.Name != "测试曲" {
		t.Fatalf("toMusicInfo 基础字段不对: %+v", v)
	}

	done := toMusicInfo(music.State{Playing: true, Buffering: false})
	if done.Buffering {
		t.Fatal("下载完成后 Buffering 应为 false")
	}
}
