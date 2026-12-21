package voice

import (
	"bufio"
	"os"
	"testing"
	"time"
)

// r47：单轮超时的口径 —— 「等你说」按 12 秒掐，「正在回答」只防卡死。
// 现场：小智讲长篇睡前故事，用户在听、不说话，12 秒一到本地就收尾，
// 屏幕在它还在说话的时候显示「在听，请说」。
func TestAnswerStreamingNotSubjectToRoundTimeout(t *testing.T) {
	cases := []struct {
		name    string
		tts     bool
		phase   string
		audible bool
		want    bool
	}{
		{"空等用户说话", false, "listening", false, false},
		{"接通中", false, "connecting", false, false},
		{"云端在想", false, "thinking", false, true},
		{"TTS 流中", true, "speaking", true, true},
		{"tts stop 了但声卡还在响", false, "listening", true, true},
		{"会话未开、单次问答在播", true, "", true, true},
		{"没有会话、也没声", false, "", false, false},
	}
	for _, c := range cases {
		if got := answerStreaming(c.tts, c.phase, c.audible); got != c.want {
			t.Errorf("%s: answerStreaming(%v,%q,%v)=%v want %v",
				c.name, c.tts, c.phase, c.audible, got, c.want)
		}
	}
}

// r47：喇叭还在响就绝不能报「在听」。tts stop 之后声卡里还躺着最多十几秒
// （播放队列 200 帧 × 60ms），靠 C 侧的「已安静」通知或兜底过期才放开。
func TestSessionReportsSpeakingWhileAudible(t *testing.T) {
	c := &Client{}
	c.sess = SessionState{Active: true, Phase: "listening", Rounds: 3}
	c.lastSTMAt = time.Now()
	c.lastBotAt = time.Now()

	st := c.Session()
	if st.Phase != "listening" {
		t.Fatalf("没有声音时应当 listening，得到 %q", st.Phase)
	}

	c.mu.Lock()
	c.audioUntil = time.Now().Add(audioBusyMax)
	c.mu.Unlock()
	if st = c.Session(); st.Phase != "speaking" {
		t.Errorf("喇叭还在响时必须报 speaking，得到 %q", st.Phase)
	}

	// 音乐 / 接通中有自己的文案，不能被改成「在回答…」
	c.sess.Phase = "music"
	if st = c.Session(); st.Phase != "music" {
		t.Errorf("音乐阶段不该被覆盖，得到 %q", st.Phase)
	}
	c.sess.Phase = "connecting"
	if st = c.Session(); st.Phase != "connecting" {
		t.Errorf("接通阶段不该被覆盖，得到 %q", st.Phase)
	}

	// 桥一直没报「已安静」时，兜底有效期到了必须自己放开，
	// 否则屏幕永远停在「在回答…」。
	c.sess.Phase = "listening"
	c.mu.Lock()
	c.audioUntil = time.Now().Add(-time.Second)
	c.mu.Unlock()
	if st = c.Session(); st.Phase != "listening" {
		t.Errorf("兜底过期后应当回到 listening，得到 %q", st.Phase)
	}

	// ttsOn 仍然是最硬的信号：只要 TTS 流没停就算在说
	c.mu.Lock()
	c.ttsOn = true
	c.mu.Unlock()
	if st = c.Session(); st.Phase != "speaking" {
		t.Errorf("ttsOn 时应报 speaking，得到 %q", st.Phase)
	}
}

// r47：TTS 期间有停顿不能立刻收尾，停太久了才收。
func TestTTSSilenceWindow(t *testing.T) {
	if ttsStall <= 3*time.Second {
		t.Errorf("ttsStall=%v 太短，句间换气会被当成说完", ttsStall)
	}
	if askStall <= ttsStall {
		t.Errorf("askStall=%v 必须比 ttsStall=%v 宽松", askStall, ttsStall)
	}
	if audioBusyMax < 12*time.Second {
		t.Errorf("audioBusyMax=%v 短于播放队列上限（200×60ms）", audioBusyMax)
	}
}

// r47：C 侧 'S' 帧里的播放状态要被认出来，控制应答（1..7）不能误触发。
func TestAudioPlaybackStatusFrames(t *testing.T) {
	pr, pw, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer pr.Close()
	a := &Audio{frm: make(chan []byte, 8), out: bufio.NewReaderSize(pr, 8192)}
	got := make(chan bool, 4)
	a.SetOnPlayback(func(on bool) { got <- on })

	done := make(chan struct{})
	go a.readLoop(done)
	write := func(typ byte, payload []byte) {
		hdr := []byte{typ, byte(len(payload)), byte(len(payload) >> 8)}
		if _, err := pw.Write(append(hdr, payload...)); err != nil {
			t.Fatal(err)
		}
	}
	write(frameStatus, []byte{3})              // 控制应答，忽略
	write(frameStatus, []byte{statusAudioOn})  // 喇叭开始响
	write(frameStatus, []byte{statusAudioOff}) // 真安静
	write(frameUplink, []byte{9, 9, 9})        // 上行帧仍要进通道

	select {
	case on := <-got:
		if !on {
			t.Fatal("第一帧应当是「开始出声」")
		}
	case <-time.After(time.Second):
		t.Fatal("没有收到 playback 回调（控制应答不该触发，0x20 该触发）")
	}
	select {
	case on := <-got:
		if on {
			t.Fatal("第二帧应当是「已安静」")
		}
	case <-time.After(time.Second):
		t.Fatal("没有收到「已安静」")
	}
	select {
	case f := <-a.Frames():
		if len(f) != 3 {
			t.Errorf("上行帧长度=%d want 3", len(f))
		}
	case <-time.After(time.Second):
		t.Fatal("上行帧没进通道")
	}
	_ = pw.Close()
	close(done)
}
