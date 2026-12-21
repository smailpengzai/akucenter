//go:build linux

package input

import (
	"encoding/binary"
	"log"
	"os"
	"sync"
	"syscall"
	"time"
)

const (
	evKey      = 1
	eviocGrab  = 0x40044590 // _IOW('E', 0x90, int)
	clickGap   = 390 * time.Millisecond
	longHold   = 800 * time.Millisecond
	grabTick   = 400 * time.Millisecond
	keyPower   = 116
	keyVolUp   = 115
	keyVolDown = 114
)

// input_event 在 ARM32 上 16 字节、amd64 上 24 字节；用 syscall.Timeval
// 让 binary.Size 按目标架构自己算，避免写死长度。
type inputEvent struct {
	Time       syscall.Timeval
	Type, Code uint16
	Value      int32
}

func keyName(code uint16) string {
	switch code {
	case keyPower:
		return "power"
	case keyVolUp:
		return "volup"
	case keyVolDown:
		return "voldown"
	}
	return ""
}

type gestureFSM struct {
	mu          sync.Mutex
	key         string
	clicks      int
	downAt      time.Time
	lastRelease time.Time
	timer       *time.Timer
	emit        func(string, string)
}

func (g *gestureFSM) press(key string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.timer != nil {
		g.timer.Stop()
		g.timer = nil
	}
	now := time.Now()
	if g.key == key && now.Sub(g.lastRelease) < clickGap {
		g.clicks++
	} else {
		g.clicks, g.key = 1, key
	}
	g.downAt = now
}

func (g *gestureFSM) release(key string) {
	g.mu.Lock()
	now := time.Now()
	if g.key != key {
		g.mu.Unlock()
		return
	}
	held := now.Sub(g.downAt)
	if held >= longHold { // 长按立刻响应，不额外等待多击窗口
		g.key, g.clicks, g.lastRelease = "", 0, time.Time{}
		g.mu.Unlock()
		g.emit(key, "long")
		return
	}
	g.lastRelease = now
	clicks := g.clicks
	g.timer = time.AfterFunc(clickGap, func() {
		g.mu.Lock()
		if g.key != key || g.clicks != clicks {
			g.mu.Unlock()
			return
		}
		g.key = ""
		g.mu.Unlock()
		gest := "click"
		switch {
		case clicks == 2:
			gest = "double"
		case clicks == 3:
			gest = "triple"
		case clicks >= 4:
			// M20-r2：电源键四连击切 USB 声卡直放（原来靠 sys_boot 的 GAudio 页）
			gest = "quad"
		}
		g.emit(key, gest)
	})
	g.mu.Unlock()
}

func (m *Manager) startDevices() {
	m.mu.Lock()
	cfg := m.cfg
	m.mu.Unlock()
	specs := []struct{ path, role string }{
		{cfg.PowerDevice, "power"},
		{cfg.VolumeDev, "volume"},
	}
	for _, s := range specs {
		if s.path == "" {
			continue
		}
		f, err := os.Open(s.path)
		if err != nil {
			log.Printf("物理按键: %s 打不开(%v)，该键不接管", s.path, err)
			continue
		}
		d := &evDevice{path: s.path, role: s.role, f: f}
		m.devMu.Lock()
		m.devList = append(m.devList, d)
		m.devMu.Unlock()
		g := &gestureFSM{emit: func(k, gst string) { m.emit(k, gst) }}
		go m.readLoop(d, g)
	}
	go m.grabLoop()
	m.applyGrab()
}

func (m *Manager) readLoop(d *evDevice, g *gestureFSM) {
	for {
		var ev inputEvent
		if err := binary.Read(d.f, binary.LittleEndian, &ev); err != nil {
			log.Printf("物理按键: %s 读取结束: %v", d.path, err)
			return
		}
		if ev.Type != evKey || ev.Value < 0 || ev.Value > 1 {
			continue // 忽略 EV_SYN 与自动重复(value=2)
		}
		key := keyName(ev.Code)
		if key == "" {
			continue
		}
		if ev.Value == 1 {
			// aku_volum 在按键释放后才写 amixer，所以这里延迟一点点再通知，
			// 避免读到调节前的旧档位；音量轮询还会再兜一次底。
			if m.OnRawKey != nil {
				cb := m.OnRawKey
				go func() {
					time.Sleep(120 * time.Millisecond)
					cb(key)
				}()
			}
			g.press(key)
		} else {
			g.release(key)
		}
	}
}

func (m *Manager) wantGrab() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	// 机器人页独占音量键；M21-r6 起音乐播放时也独占，
	// 否则机身音量键会先被 aku_volum 改掉音量，双击切歌就做不到「只切歌」。
	return m.cfg.Enabled && ((m.cfg.GrabOnPet && m.onPet()) || m.onMusic())
}

func (m *Manager) grabLoop() {
	for {
		m.applyGrab()
		time.Sleep(grabTick)
	}
}

func (m *Manager) applyGrab() {
	want := m.wantGrab()
	m.devMu.Lock()
	defer m.devMu.Unlock()
	for _, d := range m.devList {
		if d.role != "volume" || d.f == nil || d.grabbed == want {
			continue
		}
		v := uintptr(0)
		if want {
			v = 1
		}
		_, _, errno := syscall.Syscall(syscall.SYS_IOCTL, d.f.Fd(), uintptr(eviocGrab), v)
		if errno != 0 {
			log.Printf("物理按键: %s EVIOCGRAB(%v) 失败: %v", d.path, want, errno)
			continue
		}
		d.grabbed = want
		log.Printf("物理按键: %s %s（%s）", d.path,
			map[bool]string{true: "已独占，音量键交给机器人", false: "已释放，音量键交还系统"}[want],
			d.role)
	}
}
