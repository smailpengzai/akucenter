package voice

import (
	"bufio"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"time"
)

// 与 akuzhi-audio.c 约定的帧类型。
const (
	frameUplink   = 'A'
	frameDownlink = 'P'
	frameControl  = 'C'
	frameStatus   = 'S'
	// frameVoice 是 C 侧 VAD 命中「有人开口」时发来的空帧。
	frameVoice = 'V'
	// frameDuck 是 r65 复读鸭状态帧（payload 1 字节）：
	// 0x40 待机等宝宝说话 / 0x41 听到宝宝在说 / 0x42 开始复读 / 0x43 复读结束。
	frameDuck = 'D'
	// C 侧播放状态（'S' 帧的 payload）。控制应答用 1..7，这两个刻意避开。
	// statusAudioOn 由播放线程真正写进声卡时发出；statusAudioOff 在
	// snd_pcm_drain/close 之后发出 —— 那才是「喇叭真的安静了」的时刻。
	statusAudioOn  = 0x20
	statusAudioOff = 0x21
)

// 控制码
const (
	ctrlStart = 1
	ctrlStop  = 2
	ctrlFlush = 3
	ctrlQuit  = 4
	// 5/6 开关 C 侧 VAD，不是「录音」开关 —— 录音仍然只由 start/stop 控制。
	ctrlVadOff = 5
	ctrlVadOn  = 6
	// ctrlRelease 让 C 侧立刻丢掉未播的 TTS 尾巴并关掉播放设备。
	// 声卡 playback 独占，不交出去音乐播放器会直接起播失败。
	ctrlRelease = 7
	// r65：复读鸭模式开关（C 侧本地录音→停顿→变调复读，不走云端）
	ctrlDuckOn  = 8
	ctrlDuckOff = 9
)

// Audio 是音频桥子进程的句柄。上行帧走 Frames()，下行帧走 Play()。
type Audio struct {
	mu   sync.Mutex
	cmd  *exec.Cmd
	in   io.WriteCloser
	out  *bufio.Reader
	wmu  sync.Mutex
	frm  chan []byte
	done chan struct{}
	rate int
	path string
	exit error
	// onVoice 由 Client 注入：C 侧 VAD 检测到人声时回调。
	onVoice func()
	// onPlayback 由 Client 注入：C 侧喇叭开始出声 / 已经安静时回调。
	onPlayback func(on bool)
	// onDuck 由 Client 注入：C 侧复读鸭状态变化时回调（0x40/0x41/0x42/0x43）。
	onDuck func(code byte)
}

// NewAudio 在 bin 目录下找 akuzhi-audio。找不到就是不可用 ——
// 语音没有音频桥等于废的，调用方应当直接报错而不是静默降级。
func NewAudio(dir string) (*Audio, error) {
	p := filepath.Join(dir, "bin", "akuzhi-audio")
	if st, err := os.Stat(p); err != nil || st.IsDir() {
		return nil, fmt.Errorf("音频桥不存在: %s", p)
	}
	return &Audio{path: p, frm: make(chan []byte, 64)}, nil
}

// Rate 返回当前下行采样率。
func (a *Audio) Rate() int {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.rate
}

// Start 拉起子进程。rate 是服务端 hello 给的 TTS 采样率。
// 编码参数：16kbps / 复杂度 3 / 中带 —— 真机实测 24% 单核（窄带 15%）。
func (a *Audio) Start(rate int, bandwidth string) error {
	if rate < 8000 || rate > 48000 {
		rate = 24000
	}
	if bandwidth == "" {
		bandwidth = "mb"
	}
	a.Stop()

	cmd := exec.Command(a.path, fmt.Sprint(rate), "16000", "3", bandwidth)
	cmd.Stderr = os.Stderr
	in, err := cmd.StdinPipe()
	if err != nil {
		return err
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("启动音频桥失败: %w", err)
	}

	a.mu.Lock()
	a.cmd = cmd
	a.in = in
	a.out = bufio.NewReaderSize(out, 8192)
	a.rate = rate
	a.done = make(chan struct{})
	a.exit = nil
	done := a.done
	a.mu.Unlock()

	log.Printf("[voice] 音频桥就绪 pid=%d 下行=%dHz", cmd.Process.Pid, rate)
	go a.readLoop(done)
	go func() {
		err := cmd.Wait()
		a.mu.Lock()
		a.exit = err
		a.mu.Unlock()
		close(done)
		log.Printf("[voice] 音频桥退出: %v", err)
	}()
	return nil
}

func (a *Audio) readLoop(done chan struct{}) {
	a.mu.Lock()
	r := a.out
	a.mu.Unlock()
	hdr := make([]byte, 3)
	for {
		if _, err := io.ReadFull(r, hdr); err != nil {
			select {
			case <-done:
			default:
				log.Printf("[voice] 音频桥读失败: %v", err)
			}
			return
		}
		typ := hdr[0]
		n := int(binary.LittleEndian.Uint16(hdr[1:3]))
		if n < 0 || n > 4096 {
			log.Printf("[voice] 音频桥帧长度异常 %d", n)
			return
		}
		buf := make([]byte, n)
		if n > 0 {
			if _, err := io.ReadFull(r, buf); err != nil {
				return
			}
		}
		if typ == frameVoice {
			a.mu.Lock()
			cb := a.onVoice
			a.mu.Unlock()
			if cb != nil {
				cb()
			}
			continue
		}
		if typ == frameDuck && n == 1 {
			a.mu.Lock()
			cb := a.onDuck
			a.mu.Unlock()
			if cb != nil {
				cb(buf[0])
			}
			continue
		}
		if typ == frameStatus && n == 1 {
			// 只有 0x20 / 0x21 是播放状态，其它（控制应答 1..7）照旧忽略。
			switch buf[0] {
			case statusAudioOn, statusAudioOff:
				a.mu.Lock()
				cb := a.onPlayback
				a.mu.Unlock()
				if cb != nil {
					cb(buf[0] == statusAudioOn)
				}
			}
			continue
		}
		if typ != frameUplink {
			continue
		}
		select {
		case a.frm <- buf:
		default:
			// Go 侧消费不过来就丢最老的一帧：宁可少 60ms，也不要延迟累积
			select {
			case <-a.frm:
			default:
			}
			select {
			case a.frm <- buf:
			default:
			}
		}
	}
}

// Frames 是上行 opus 帧通道。
func (a *Audio) Frames() <-chan []byte { return a.frm }

// DrainFrames 丢掉通道里还没发出去的残留帧。
// 必须在每一轮问答开始前调：上一轮的 done 一关，pumpUplink 就退出了，
// 剩下的帧会在通道里躺着，下一轮开头原样送给服务端 —— ASR 会把旧话
// 再识别一遍，听起来就是小智在复读自己。
func (a *Audio) DrainFrames() {
	for {
		select {
		case <-a.frm:
		default:
			return
		}
	}
}

func (a *Audio) write(typ byte, payload []byte) error {
	a.mu.Lock()
	in := a.in
	a.mu.Unlock()
	if in == nil {
		return errors.New("音频桥未启动")
	}
	hdr := make([]byte, 3)
	hdr[0] = typ
	binary.LittleEndian.PutUint16(hdr[1:3], uint16(len(payload)))
	a.wmu.Lock()
	defer a.wmu.Unlock()
	if _, err := in.Write(hdr); err != nil {
		return err
	}
	if len(payload) > 0 {
		if _, err := in.Write(payload); err != nil {
			return err
		}
	}
	return nil
}

// Play 把服务端的 TTS opus 帧送进播放队列。
func (a *Audio) Play(frame []byte) error { return a.write(frameDownlink, frame) }

// Capture 开关上行录音。
func (a *Audio) Capture(on bool) error {
	c := byte(ctrlStop)
	if on {
		c = ctrlStart
	}
	return a.write(frameControl, []byte{c})
}

// SetOnVoice 注册「有人开口」的回调。
func (a *Audio) SetOnVoice(f func()) {
	a.mu.Lock()
	a.onVoice = f
	a.mu.Unlock()
}

// SetVAD 开关 C 侧 VAD。音乐播放时必须关掉：喇叭和麦克风在同一个盒子里，
// 音乐声会被当成有人说话，导致一放歌就自己触发问答。
func (a *Audio) SetVAD(on bool) error {
	c := byte(ctrlVadOff)
	if on {
		c = ctrlVadOn
	}
	return a.write(frameControl, []byte{c})
}

// SetOnPlayback 注册「喇叭开始出声 / 已经安静」的回调。
func (a *Audio) SetOnPlayback(f func(on bool)) {
	a.mu.Lock()
	a.onPlayback = f
	a.mu.Unlock()
}

// SetOnDuck 注册复读鸭状态回调（C 侧 'D' 帧）。
func (a *Audio) SetOnDuck(f func(code byte)) {
	a.mu.Lock()
	a.onDuck = f
	a.mu.Unlock()
}

// Running 报告音频桥子进程是否还活着（r65：复读鸭在没连云端时也能单独拉起它）。
func (a *Audio) Running() bool {
	a.mu.Lock()
	cmd, done := a.cmd, a.done
	a.mu.Unlock()
	if cmd == nil || done == nil {
		return false
	}
	select {
	case <-done:
		return false
	default:
		return true
	}
}

// DuckStart / DuckStop 进入 / 退出 C 侧的复读鸭模式。
func (a *Audio) DuckStart() error { return a.write(frameControl, []byte{ctrlDuckOn}) }
func (a *Audio) DuckStop() error  { return a.write(frameControl, []byte{ctrlDuckOff}) }

// Flush 丢掉还没播完的 TTS 帧（下一句开始时调用）。
func (a *Audio) Flush() error { return a.write(frameControl, []byte{ctrlFlush}) }

// Release 把播放设备交还出去（关掉 pcm_play）。开音乐前必须调一次：
// 空出来之前 akuplayer 的 gst set_state 会失败（退出码 5）。
func (a *Audio) Release() error {
	if err := a.write(frameControl, []byte{ctrlRelease}); err != nil {
		return err
	}
	time.Sleep(120 * time.Millisecond) // 等 C 侧 drain 完再让对端开设备
	return nil
}

// Stop 让子进程退出并等它结束。
func (a *Audio) Stop() {
	a.mu.Lock()
	cmd, in, done := a.cmd, a.in, a.done
	a.cmd, a.in, a.out = nil, nil, nil
	a.mu.Unlock()
	if cmd == nil {
		return
	}
	_ = a.write2(in, frameControl, []byte{byte(ctrlQuit)})
	select {
	case <-done:
	case <-time.After(800 * time.Millisecond):
		_ = cmd.Process.Kill()
		<-done
	}
}

// write2 用调用方给的 pipe 写（Stop 已经把 a.in 清空了）。
func (a *Audio) write2(in io.WriteCloser, typ byte, payload []byte) error {
	if in == nil {
		return nil
	}
	hdr := make([]byte, 3)
	hdr[0] = typ
	binary.LittleEndian.PutUint16(hdr[1:3], uint16(len(payload)))
	a.wmu.Lock()
	defer a.wmu.Unlock()
	if _, err := in.Write(hdr); err != nil {
		return err
	}
	if len(payload) > 0 {
		_, err := in.Write(payload)
		return err
	}
	return nil
}
