package music

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
)

// r44：跨源取词的四道关。真机上「你的承诺 (Remix女版)」被配上过
// 「琵琶曲 - 凌芮花」的歌词，这类事故全部由 lyricTrust 拦在门外。
func TestLyricTrust(t *testing.T) {
	cases := []struct {
		name          string
		title, singer string
		dur           int
		cTitle, cSing string
		cDur          int
		want          bool
	}{
		{"完全一致", "晴天", "周杰伦", 269, "晴天", "周杰伦", 269, true},
		{"同名不同歌", "你的承诺 (Remix女版)", "某某", 240, "琵琶曲", "凌芮花", 240, false},
		{"同名不同版本", "晴天", "周杰伦", 269, "晴天 (Live)", "周杰伦", 300, false},
		{"伴奏不能顶原曲", "晴天", "周杰伦", 269, "晴天 (伴奏)", "周杰伦", 269, false},
		{"歌手不同但时长一致（翻唱/合辑）", "晴天", "RyaVocal", 270, "晴天", "周杰伦", 269, true},
		{"歌手不同且时长差很多", "晴天", "RyaVocal", 270, "晴天", "周杰伦", 300, false},
		{"没有时长信息时要求歌手对上", "晴天", "RyaVocal", 0, "晴天", "周杰伦", 0, false},
		{"没有时长但歌手一致", "晴天", "周杰伦", 0, "晴天", "周杰伦", 0, true},
		{"无歌手信息", "晴天", "", 269, "晴天", "周杰伦", 269, true},
		{"空歌名一律拒绝", "", "周杰伦", 269, "晴天", "周杰伦", 269, false},
	}
	for _, c := range cases {
		got := lyricTrust(c.title, c.singer, c.dur, c.cTitle, c.cSing, c.cDur)
		if got != c.want {
			t.Errorf("%s: lyricTrust(%q,%q,%d,%q,%q,%d)=%v want %v",
				c.name, c.title, c.singer, c.dur, c.cTitle, c.cSing, c.cDur, got, c.want)
		}
	}
}

// r44：[offset:±N]（毫秒）必须真的把时间轴整体挪过去。
// 旧版只是把这个标签跳过，带 offset 的歌词整首偏移，现场看就是「完全对不上」。
func TestParseLRCOffsetTag(t *testing.T) {
	// 正值 = 歌词提前（时间轴减去该值）
	lrc := "[ti:x]\n[offset:500]\n[00:10.00]第一句\n[00:20.00]第二句\n"
	lines := ParseLRC(lrc)
	if len(lines) != 2 {
		t.Fatalf("行数 %d want 2", len(lines))
	}
	if lines[0].Time < 9.49 || lines[0].Time > 9.51 {
		t.Errorf("首行 %.3f want 9.5", lines[0].Time)
	}
	if lines[1].Time < 19.49 || lines[1].Time > 19.51 {
		t.Errorf("次行 %.3f want 19.5", lines[1].Time)
	}

	// 负值 = 歌词延后
	lines = ParseLRC("[offset:-1000]\n[00:05.00]词\n")
	if len(lines) != 1 || lines[0].Time < 5.99 || lines[0].Time > 6.01 {
		t.Fatalf("offset -1000 得到 %+v want 6.0", lines)
	}

	// 没有 offset 时行为不变
	lines = ParseLRC("[00:05.00]词\n")
	if len(lines) != 1 || lines[0].Time != 5 {
		t.Fatalf("无 offset 得到 %+v want 5.0", lines)
	}
}

// r44：从 ALSA 的 hw_ptr / 采样率还原「耳朵听到的位置」。
// 用的是真机抓到的数值：48000Hz / hw_ptr 562960 帧 = 11.73s。
func TestReadAlsaPlayed(t *testing.T) {
	dir := t.TempDir()
	status := filepath.Join(dir, "status")
	hw := filepath.Join(dir, "hw_params")
	_ = os.WriteFile(status, []byte(`state: RUNNING
owner_pid   : 15691
delay       : 17360
hw_ptr      : 562960
appl_ptr    : 580320
`), 0o644)
	_ = os.WriteFile(hw, []byte("rate: 48000 (48000/1)\n"), 0o644)
	oldStatus, oldHw := alsaLeadStatusPath, alsaLeadHwPath
	alsaLeadStatusPath, alsaLeadHwPath = status, hw
	alsaRateCache.mu.Lock()
	alsaRateCache.at, alsaRateCache.rate = time.Time{}, 0
	alsaRateCache.mu.Unlock()
	resetAlsaPos()
	defer func() {
		alsaLeadStatusPath, alsaLeadHwPath = oldStatus, oldHw
		alsaRateCache.mu.Lock()
		alsaRateCache.at, alsaRateCache.rate = time.Time{}, 0
		alsaRateCache.mu.Unlock()
		resetAlsaPos()
	}()

	frames, rate, ok := readAlsaPlayed(15691)
	if !ok || rate != 48000 || frames != 562960 {
		t.Fatalf("读到 frames=%d rate=%d ok=%v，期望 562960/48000/true", frames, rate, ok)
	}
	if _, _, ok := readAlsaPlayed(999); ok {
		t.Error("owner_pid 不匹配时不应返回位置")
	}
	_ = os.WriteFile(status, []byte("state: PAUSED\nowner_pid : 15691\nhw_ptr : 562960\n"), 0o644)
	resetAlsaPos()
	if _, _, ok := readAlsaPlayed(15691); ok {
		t.Error("非 RUNNING 时不应返回位置")
	}
}

// r44：snapshot 的 elapsed 直接采用 hw_ptr，而不是墙钟推出来的值。
// 墙钟 20s（起表偏晚）→ hw_ptr 折算 16.5s 时必须以 16.5s 为准。
func TestSnapshotUsesAlsaPosition(t *testing.T) {
	dir := t.TempDir()
	status := filepath.Join(dir, "status")
	hw := filepath.Join(dir, "hw_params")
	_ = os.WriteFile(status, []byte("state: RUNNING\nowner_pid   : 4242\nhw_ptr      : 792000\n"), 0o644)
	_ = os.WriteFile(hw, []byte("rate: 48000 (48000/1)\n"), 0o644)
	oldStatus, oldHw := alsaLeadStatusPath, alsaLeadHwPath
	alsaLeadStatusPath, alsaLeadHwPath = status, hw
	alsaRateCache.mu.Lock()
	alsaRateCache.at, alsaRateCache.rate = time.Time{}, 0
	alsaRateCache.mu.Unlock()
	resetAlsaPos()
	defer func() {
		alsaLeadStatusPath, alsaLeadHwPath = oldStatus, oldHw
		alsaRateCache.mu.Lock()
		alsaRateCache.at, alsaRateCache.rate = time.Time{}, 0
		alsaRateCache.mu.Unlock()
		resetAlsaPos()
	}()

	p := New(dir, "")
	p.state = State{
		Playing: true, Status: "playing", Song: &Song{Name: "x"},
		Lines: []LyricLine{{Time: 0, Text: "a"}, {Time: 16, Text: "b"}},
	}
	p.cmd = &exec.Cmd{Process: &os.Process{Pid: 4242}}
	p.started = time.Now().Add(-20 * time.Second) // 墙钟 20s（起表偏晚）
	st := p.snapshotLocked()
	if st.Elapsed < 16.4 || st.Elapsed > 16.6 {
		t.Errorf("elapsed=%.2f want ≈16.5（以 hw_ptr 为准）", st.Elapsed)
	}
	if st.LineIdx != 1 {
		t.Errorf("line_idx=%d want 1", st.LineIdx)
	}
	if st.LyricAt != st.Elapsed {
		t.Errorf("无偏移时 lyric_at=%.2f 应等于 elapsed=%.2f", st.LyricAt, st.Elapsed)
	}

	// 手动偏移（正数=歌词提前）只影响歌词时间轴，不改真实进度
	p.lyricOffset = 0.5
	st = p.snapshotLocked()
	if st.LyricAt < st.Elapsed+0.49 || st.LyricAt > st.Elapsed+0.51 {
		t.Errorf("lyric_at=%.2f want elapsed+0.5=%.2f", st.LyricAt, st.Elapsed+0.5)
	}

	// xrun 把 hw_ptr 归零：异常值丢弃，退回墙钟
	_ = os.WriteFile(status, []byte("state: RUNNING\nowner_pid   : 4242\nhw_ptr      : 480\n"), 0o644)
	resetAlsaPos()
	st = p.snapshotLocked()
	if st.Elapsed < 19.5 {
		t.Errorf("hw_ptr 异常时应退回墙钟 elapsed，得到 %.2f", st.Elapsed)
	}
}

// r44：文件头（歌名 - 歌手）与制作信息行不能当成歌词挂到屏幕上。
// 《晴天》的 LRC 第一行就是「晴天 - 周杰伦 (Jay Chou)」，一直挂到 11 秒。
func TestParseLRCDropsHeaderAndCredits(t *testing.T) {
	lrc := "[00:00.00]晴天 - 周杰伦 (Jay Chou)\n" +
		"[00:11.25]合声：周杰伦\n" +
		"[00:13.50]编曲 : 屠颖\n" +
		"[00:20.00]故事的小黄花\n" +
		"[00:30.00]从出生那年就飘着\n"
	lines := ParseLRC(lrc)
	if len(lines) != 2 {
		t.Fatalf("应当只剩 2 行正文，得到 %d 行: %+v", len(lines), lines)
	}
	if lines[0].Text != "故事的小黄花" || lines[1].Text != "从出生那年就飘着" {
		t.Errorf("正文被误删: %+v", lines)
	}

	// 正文里出现「 - 」且已进入正式段落（>25s）时必须保留
	keep := ParseLRC("[00:40.00]我爱你 - 就像风走了八千里\n")
	if len(keep) != 1 {
		t.Errorf("40 秒处的正文不该被当文件头删掉: %+v", keep)
	}
}

// r44：聚合歌词站长期 429，熔断后不能再让每首歌白等 2.3 秒。
func TestLyricAggBreaker(t *testing.T) {
	aggGate.mu.Lock()
	aggGate.until = time.Time{}
	aggGate.mu.Unlock()
	if aggBlocked() {
		t.Fatal("初始状态不应熔断")
	}
	aggTrip("HTTP 429")
	if !aggBlocked() {
		t.Fatal("429 之后应当熔断")
	}
	aggTrip("HTTP 429") // 重复触发幂等
	aggGate.mu.Lock()
	aggGate.until = time.Time{}
	aggGate.mu.Unlock()
	if aggBlocked() {
		t.Fatal("复位后不应熔断")
	}
}

// r44：乐手署名（「吉他：蔡科俊」）要按冒号识别，但不能误杀正文。
func TestIsLRCMetaCredits(t *testing.T) {
	for _, s := range []string{"吉他：蔡科俊Again", "贝斯:陈任佑", "鼓：陈柏州", "弦乐：国际首席爱乐", "Vocals:xxx", "合声：周杰伦"} {
		if !isLRCMeta(s) {
			t.Errorf("%q 应当被当成制作信息", s)
		}
	}
	for _, s := range []string{"鼓起勇气说爱你", "钢琴上的灰尘", "贝斯手走了", "合声唱起来"} {
		if isLRCMeta(s) {
			t.Errorf("%q 是正文，不该被删", s)
		}
	}
}
