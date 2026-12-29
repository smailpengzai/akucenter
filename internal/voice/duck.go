package voice

import (
	"log"
	"time"
)

// r65：复读鸭（宝宝陪伴模式）。
//
// 玩法：进复读鸭页后，设备本地监听麦克风；宝宝说一句、停嘴约 0.65 秒，
// 音频桥把这一句录下来按小鸭音调（默认 1.2x）复读出来，同时屏幕上的
// 鸭子蹦跳、扇翅膀、飘音符。全程离线，不经过 xiaozhi 云端，也不消耗流量。
//
// 状态由 C 侧 'D' 帧驱动：
//
//	0x40 待机（等宝宝说话）→ State=listening
//	0x41 听到宝宝在说（录音中）→ State=hearing
//	0x42 开始复读（喇叭出声 + 跳舞）→ State=talking，Count+1
//	0x43 复读结束 → 回到 listening

// DuckState 是复读鸭给屏幕 / HTTP 的状态快照。
type DuckState struct {
	Active  bool   `json:"active"`
	State   string `json:"state"` // listening / hearing / talking / offline
	Count   int    `json:"count"` // 已复读次数
	Error   string `json:"error,omitempty"`
	Updated string `json:"updated,omitempty"`
}

// StartDuck 进入复读鸭模式（幂等）。屏幕已经切到复读鸭页时由 akucenter 调用。
func (c *Client) StartDuck() error {
	c.mu.Lock()
	if c.duck {
		c.mu.Unlock()
		return nil
	}
	// 先占位：云端每 60 秒重连一次，connect 循环看到 duck=true 就不会
	// 在启动音频桥的这一瞬间把它重启掉。失败时再回滚。
	c.duck = true
	c.duckState = "listening"
	c.duckErr = ""
	c.duckAt = time.Now()
	c.mu.Unlock()
	fail := func(err error) error {
		c.mu.Lock()
		c.duck = false
		c.duckErr = err.Error()
		c.duckState = "offline"
		c.mu.Unlock()
		log.Printf("[duck] 启动失败: %s", err)
		return err
	}
	// 若正在聊天，先收尾（屏幕已经离开聊天页，不该继续对话）
	if c.sessionLive() {
		c.StopSession("进入复读鸭")
	}
	// 没连上云端时音频桥可能还没起：按默认 24k 下行率单独拉起，纯本地用得上。
	if !c.audio.Running() {
		if err := c.audio.Start(24000, c.cfg.Bandwidth); err != nil {
			return fail(err)
		}
	}
	_ = c.audio.SetVAD(false)
	_ = c.audio.Capture(false)
	c.audio.DrainFrames()
	if err := c.audio.DuckStart(); err != nil {
		return fail(err)
	}
	log.Printf("[duck] 进入复读鸭模式")
	return nil
}

// StopDuck 退出复读鸭模式；幂等，akuzhi 没在跑时静默忽略。
func (c *Client) StopDuck() {
	c.mu.Lock()
	was := c.duck
	c.duck = false
	c.duckState = ""
	c.duckAt = time.Time{}
	c.mu.Unlock()
	if c.audio.Running() {
		_ = c.audio.DuckStop()
		// C 侧退出复读鸭时会还原进入前的 VAD 状态；这里再按当前配置对齐一次，
		// 避免默认关闭自动唤醒的设备退出后又被 VAD 触发自动问答。
		_ = c.audio.SetVAD(c.cfg.AutoWake && !c.api.MusicStatus().Playing)
	}
	if was {
		log.Printf("[duck] 退出复读鸭模式")
	}
}

// DuckState 返回当前复读鸭状态。
func (c *Client) DuckState() DuckState {
	c.mu.Lock()
	defer c.mu.Unlock()
	st := DuckState{Active: c.duck, State: c.duckState, Count: c.duckCount, Error: c.duckErr}
	if st.Active && st.State == "" {
		st.State = "listening"
	}
	if !c.duckAt.IsZero() {
		st.Updated = c.duckAt.Format("15:04:05")
	}
	return st
}

func (c *Client) setDuckErr(msg string) {
	c.mu.Lock()
	c.duckErr = msg
	c.duckState = "offline"
	c.mu.Unlock()
	log.Printf("[duck] 启动失败: %s", msg)
}

// onDuckFrame 接 C 侧 'D' 帧：更新复读鸭状态与复读次数。
func (c *Client) onDuckFrame(code byte) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.duck {
		return
	}
	switch code {
	case 0x41:
		c.duckState = "hearing"
	case 0x42:
		c.duckState = "talking"
		c.duckCount++
	case 0x40, 0x43:
		c.duckState = "listening"
	}
	c.duckAt = time.Now()
}
