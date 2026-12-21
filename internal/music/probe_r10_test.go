package music

import "testing"

func TestParseMP3Frame(t *testing.T) {
	// MPEG1 LayerIII 320kbps 44100Hz 立体声：FF FB E0 00
	// b1=0xFB: sync(111) + ver=11(MPEG1) + layer=01(L3) + prot=1
	// b2=0xE0: brIdx=1110(320) + srIdx=00(44100) + pad=0
	// b3=0x00: channel mode=00(立体声)
	h := []byte{0xFF, 0xFB, 0xE0, 0x00}
	br, sr, ch, ok := parseMP3Frame(h)
	if !ok || br != 320 || sr != 44100 || ch != 2 {
		t.Fatalf("mp3 320k: got br=%d sr=%d ch=%d ok=%v", br, sr, ch, ok)
	}

	// MPEG1 LayerIII 128kbps 44100Hz 立体声：FF FB 90 00 (brIdx=1001)
	h = []byte{0xFF, 0xFB, 0x90, 0xC0} // b3=0xC0 → 单声道
	br, sr, ch, ok = parseMP3Frame(h)
	if !ok || br != 128 || sr != 44100 || ch != 1 {
		t.Fatalf("mp3 128k mono: got br=%d sr=%d ch=%d ok=%v", br, sr, ch, ok)
	}

	// ID3v2 头（size=0）之后跟帧，验证能跳过标签。
	tagged := []byte{'I', 'D', '3', 0x03, 0x00, 0x00, 0, 0, 0, 0, 0xFF, 0xFB, 0xE0, 0x00}
	br, sr, _, ok = parseMP3Frame(tagged)
	if !ok || br != 320 || sr != 44100 {
		t.Fatalf("mp3 after ID3: got br=%d sr=%d ok=%v", br, sr, ok)
	}

	// 全 0 不应误判。
	if _, _, _, ok := parseMP3Frame([]byte{0, 0, 0, 0, 0, 0}); ok {
		t.Fatal("全 0 被误判为 MP3 帧")
	}
}

func TestParseFLAC(t *testing.T) {
	b := make([]byte, 8+34)
	copy(b[:4], "fLaC")
	b[4] = 0x00 // STREAMINFO, last-meta=false 也接受
	b[5], b[6], b[7] = 0, 0, 34
	// STREAMINFO 起点在 b[8]；sr/ch/bps 落在 s[10..13]（即 b[18..21]）。
	// 这组是网易母带 FLAC 的真实前 22 字节（44.1kHz / 16bit / 2ch）：
	//   s10=0x0A s11=0xC4 s12=0x42 → sr=0x0AC44=44100, ch-1=1
	//   s12 最低位 0 + s13 高 4 位 0xF → bps-1=15
	// 旧实现写成 (s[13]>>1) 会算出 121bit（r32 修）。
	b[18], b[19], b[20], b[21] = 0x0A, 0xC4, 0x42, 0xF0
	sr, bits, ch, ok := parseFLAC(b)
	if !ok || sr != 44100 || bits != 16 || ch != 2 {
		t.Fatalf("flac: got sr=%d bits=%d ch=%d ok=%v", sr, bits, ch, ok)
	}

	// 192kHz / 24bit：sr 低 4 位为 0，bps 的 5 位跨 s12/s13 两个字节
	// （s12 的 bit0 是 bps-1 的高位，s13 高 4 位 = 0b0111 是低 4 位；
	//   s12 的 bit1..3 是 ch-1=1）。
	b[18], b[19], b[20], b[21] = 0x2E, 0xE0, 0x03, 0x70
	sr, bits, ch, ok = parseFLAC(b)
	if !ok || sr != 192000 || bits != 24 || ch != 2 {
		t.Fatalf("flac 24bit: got sr=%d bits=%d ch=%d ok=%v", sr, bits, ch, ok)
	}

	// 魔数不对应失败。
	bad := append([]byte(nil), b...)
	bad[0] = 'X'
	if _, _, _, ok := parseFLAC(bad); ok {
		t.Fatal("非 fLaC 被误判")
	}
}

func TestSniff(t *testing.T) {
	if got := sniff([]byte{0xFF, 0xFB, 0xE4, 0x00}).Codec; got != "mp3" {
		t.Fatalf("mp3 sniff = %s", got)
	}
	if got := sniff([]byte("OggSxxxx")).Codec; got != "ogg" {
		t.Fatalf("ogg sniff = %s", got)
	}
	if got := sniff([]byte("xxxxftypisom")).Codec; got != "m4a" {
		t.Fatalf("m4a sniff = %s", got)
	}
	if got := sniff([]byte{1, 2, 3, 4}).Err; got == "" {
		t.Fatal("乱码应返回错误")
	}
}
