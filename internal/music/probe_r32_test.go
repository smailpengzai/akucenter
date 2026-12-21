package music

import (
	"os"
	"path/filepath"
	"testing"
)

// M22-r32：界面要显示「这一首到底什么规格」，数值必须来自真实头部，
// 不能是音源声明的档位。这几条测试钉住三个关键换算。

func TestContentRangeTotal(t *testing.T) {
	cases := []struct {
		in   string
		want int64
	}{
		{"bytes 0-131071/149809227", 149809227},
		{"bytes 0-1/3", 3},
		{"bytes 0-131071/*", 0},
		{"bytes 0-131071", 0},
		{"", 0},
	}
	for _, c := range cases {
		if got := contentRangeTotal(c.in); got != c.want {
			t.Fatalf("contentRangeTotal(%q) = %d, want %d", c.in, got, c.want)
		}
	}
}

func TestSpecFromItem(t *testing.T) {
	// 网易母带：192kHz/24bit FLAC，149.8MB / 185s。FLAC 头里没有码率，
	// 必须用「大小 ÷ 时长」算平均码率，约 6.5Mbps。
	master := probeItem{
		OK: true, Codec: "flac", SampleRate: 192000, Bits: 24, Channels: 2,
		Lossless: true, Size: 149809227,
	}
	info := specFromItem(master, 185, "stream")
	if info == nil {
		t.Fatal("母带规格不应为 nil")
	}
	if info.Bitrate < 6400 || info.Bitrate > 6600 {
		t.Fatalf("无损平均码率 = %d kbps, want 6400~6600", info.Bitrate)
	}
	if info.Codec != "flac" || info.SampleRate != 192000 || info.Bits != 24 || !info.Lossless {
		t.Fatalf("母带字段不对: %+v", info)
	}
	if info.Origin != "stream" {
		t.Fatalf("Origin = %q, want stream", info.Origin)
	}

	// 有损：帧头码率是真实的，不能被「大小÷时长」覆盖。
	mp3 := probeItem{OK: true, Codec: "mp3", SampleRate: 44100, Bitrate: 320, Channels: 2, Size: 9_800_000}
	if got := specFromItem(mp3, 245, "cache"); got.Bitrate != 320 {
		t.Fatalf("MP3 码率被覆盖成 %d，want 320", got.Bitrate)
	}

	// 探测失败 / 什么都没有：返回 nil，界面整行隐藏，不留空壳。
	if specFromItem(probeItem{Err: "连接超时"}, 100, "stream") != nil {
		t.Fatal("探测失败不应生成 AudioInfo")
	}
}

// 命中缓存时必须直接读本地文件头（不打网络），且大小取 stat 而不是 Content-Length。
func TestProbeLocalFileFLAC(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "a.flac")
	b := make([]byte, 8+34)
	copy(b[:4], "fLaC")
	b[7] = 34
	// 44.1kHz / 16bit / 2ch，用真实文件的同一组字节。
	b[18], b[19], b[20], b[21] = 0x0A, 0xC4, 0x42, 0xF0
	if err := os.WriteFile(p, b, 0o644); err != nil {
		t.Fatalf("写测试文件失败: %v", err)
	}
	it := probeLocalFile(p)
	if !it.OK || it.Codec != "flac" || it.SampleRate != 44100 || it.Bits != 16 || it.Channels != 2 {
		t.Fatalf("本地 FLAC 解析不对: %+v", it)
	}
	if it.Size != int64(len(b)) {
		t.Fatalf("Size = %d, want %d", it.Size, len(b))
	}
	if it.URL != "file://"+filepath.ToSlash(p) {
		t.Fatalf("URL = %q", it.URL)
	}

	// 文件不存在不能 panic，返回 OK=false。
	if got := probeLocalFile(filepath.Join(dir, "nope.flac")); got.OK {
		t.Fatal("不存在的文件被当成探测成功")
	}
}
