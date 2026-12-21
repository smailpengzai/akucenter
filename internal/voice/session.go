package voice

import (
	"errors"
	"log"
	"time"
)

// 会话层：把「按一下问一句」串成连续对话，供小屏的聊天页使用。
//
// 一次会话 = 反复 Ask()。每轮之间不停连接、不重连，所以说话→回答→再说话
// 的间隔只有几百毫秒。时间常数都是现场可感的口径：
//
//   - SessionIdle 是兜底而不是常规出口。r46：现场小智讲长篇睡前故事，人只是
//     在听、一句话都没说，旧版 60 秒就把会话判死（「会话结束：静默超时」，
//     而日志上一行还是「回答: 用她那如银铃般清脆悦耳的歌声唤醒小月」）。
//     用户要的是「聊完再走」，所以只在「人和小智都长时间没有动静」时才收，
//     正常退出交给用户按键或云端连接真断（SessionLinkLost）。
//   - SessionRound 会话内单轮倾听上限。r48 从 12s 放宽到 20s：小智问
//     「你想听哪一首呀」后，真人常要想十几秒，旧版 12 秒就收尾这一轮，
//     确认语进了新一轮，云端丢了「刚报过歌单」的上下文。
//     太长会让「说完最后一句」到「下一轮」
//     拖沓，太短会把一句话切断
//   - SessionLinkLost 云端连接连续断开多久算「小智下线」。300ms 内能重连回来
//     的一律不算 —— 官方云在待机时每 60~70 秒就会踢一次连接
//   - SessionMusicHold 音乐暂停超过 5 分钟算用户走了，别把会话挂死
const (
	SessionIdle      = 30 * time.Minute
	SessionRound     = 20 * time.Second
	SessionLinkLost  = 60 * time.Second
	SessionMusicHold = 5 * time.Minute
)

// SessionState 是聊天页要的全部状态。you/bot 是最近一轮的字幕。
type SessionState struct {
	Active  bool   `json:"active"`
	Phase   string `json:"phase"` // listening / thinking / speaking / music / connecting / closed
	You     string `json:"you"`   // 用户这一句（ASR）
	Bot     string `json:"bot"`   // 小智这一句（TTS 文本）
	Idle    int    `json:"idle_sec"`
	Rounds  int    `json:"rounds"`
	Reason  string `json:"reason"` // 结束原因，屏幕和日志都用它
	Updated string `json:"updated"`
	// Seq 是会话序号，每开一场 +1。屏幕用它给「已结束」通知对号：
	// 上一场的迟到通知不能把刚开的这一场踢掉。
	Seq int `json:"seq"`
	// M23-r50：设备还没绑定 xiaozhi.me 时把 6 位验证码带到聊天页显示，
	// 用户不用开电脑也能看到去哪绑定。
	ActivationCode string `json:"activation_code"`
}

func clockNow() string { return time.Now().Format("15:04:05") }

// Session 返回会话快照。Idle 是「距上一次有人说话 / 小智出声」的秒数。
func (c *Client) Session() SessionState {
	c.sessMu.Lock()
	st := c.sess
	active := st.Active
	c.sessMu.Unlock()
	if active {
		// r47：喇叭还在响就一定不是「在听」。tts stop 只说明云端发完了，
		// 声卡里还躺着几秒还没播出去的音频 —— 旧版这时候就把相位改成
		// listening，屏幕上出现「在听，请说」，而小智明明还在说话。
		// 视听一致优先：只要还听得到声，就按 speaking 报。
		if st.Phase != "music" && st.Phase != "connecting" && c.audibleNow() {
			st.Phase = "speaking"
		}
		c.mu.Lock()
		last := c.lastSTMAt
		if c.lastBotAt.After(last) {
			last = c.lastBotAt
		}
		c.mu.Unlock()
		if d := time.Since(last); d > 0 {
			st.Idle = int(d.Seconds())
		}
	}
	if c.act != nil {
		st.ActivationCode = c.act.Get().Code
	}
	return st
}

// StartSession 进入连续对话。幂等：已经在会话里就原样返回。
func (c *Client) StartSession() SessionState {
	c.sessMu.Lock()
	if c.sess.Active {
		st := c.sess
		c.sessMu.Unlock()
		return st
	}
	stop := make(chan struct{})
	c.sessStop = stop
	c.sessClosed = false
	// 先报「接通中」：真正开麦是 sessionLoop 里第一轮起来的那一刻，
	// 由它改成 listening。屏幕上的「出现」和实际能听之间差多少，一眼能看见。
	seq := c.sess.Seq + 1
	c.sess = SessionState{Active: true, Phase: "connecting", Updated: clockNow(), Seq: seq}
	st := c.sess
	c.sessMu.Unlock()

	// 静默计时从这里起算，否则零值时间会让第一轮刚进来就判定超时
	c.mu.Lock()
	c.lastSTMAt = time.Now()
	c.lastBotAt = time.Now()
	c.mu.Unlock()

	go c.sessionLoop(stop)
	return st
}

// StopSession 结束会话（电源键再按一下、网页按钮、或者云端断链）。
func (c *Client) StopSession(reason string) { c.closeSession(reason) }

func (c *Client) closeSession(reason string) {
	c.sessMu.Lock()
	if !c.sess.Active || c.sessClosed {
		c.sessMu.Unlock()
		return
	}
	c.sessClosed = true
	stop := c.sessStop
	c.sessStop = nil
	seq := c.sess.Seq
	c.sess.Active = false
	c.sess.Phase = "closed"
	c.sess.Reason = reason
	c.sess.Updated = clockNow()
	c.sessMu.Unlock()

	if stop != nil {
		close(stop)
	}
	// 硬刹车：会话一结束，喇叭必须跟屏幕同时闭嘴。
	// 云端在 listen stop 之后还会补半句（实测有「拜拜啦～」），只关麦
	// 不静音的话，屏幕已经回时钟页，声音还在继续。
	c.mu.Lock()
	c.muteUntil = time.Now().Add(8 * time.Second)
	c.mu.Unlock()
	_ = c.send(map[string]any{"type": "abort", "reason": "session_closed"})
	// 队列里没播完的 TTS 直接丢（C 侧 snd_pcm_drop），不是 drain。
	_ = c.audio.Flush()
	// 正在听的那一轮要立刻收尾，不然采集和 listen 会挂在那里
	c.finishAsk()
	// 推一条给屏幕：退出这一下用户是盯着看的，等下一拍轮询（500ms）
	// 能看出「小智已经停了、屏幕还没走」。
	c.api.ChatClosed(reason, seq)
	log.Printf("[session] 会话结束：%s", reason)
}

// sessionLive 供下行链路判断「现在到底该不该出声」。
func (c *Client) sessionLive() bool {
	c.sessMu.Lock()
	defer c.sessMu.Unlock()
	return c.sess.Active
}

// setPhase 只改会话内的阶段；会话结束后不再动（屏幕靠 active=false 退出）。
func (c *Client) setPhase(p string) {
	c.sessMu.Lock()
	if !c.sess.Active || c.sessClosed || c.sess.Phase == p {
		c.sessMu.Unlock()
		return
	}
	c.sess.Phase = p
	c.sess.Updated = clockNow()
	c.sessMu.Unlock()
}

// setCaption 更新字幕。分两路各传空串以外的值，避免旧句子被另一路覆盖。
func (c *Client) setCaption(you, bot string) {
	c.sessMu.Lock()
	if !c.sess.Active {
		c.sessMu.Unlock()
		return
	}
	if you != "" {
		c.sess.You = you
	}
	if bot != "" {
		c.sess.Bot = bot
	}
	c.sess.Updated = clockNow()
	c.sessMu.Unlock()
}

func sleepOrStop(stop chan struct{}, d time.Duration) bool {
	select {
	case <-stop:
		return false
	case <-time.After(d):
		return true
	}
}

func (c *Client) sessionLoop(stop chan struct{}) {
	idle := c.cfg.SessionIdle
	log.Printf("[session] 会话开始，静默 %d 秒退出", int(idle.Seconds()))
	// M23-r49：功放被厂商按键静音成 0 档时，TTS 全链路正常却完全无声。
	c.ensureAudible("会话开始")
	rounds := 0
	quiet := 0
	tailWait := 0
	var heldFrom, discFrom time.Time
	for {
		select {
		case <-stop:
			return
		default:
		}

		// 音乐占着喇叭：不采集（喇叭贴着麦克风），等它播完再自动回到会话。
		// 点歌走 MCP，云端让本地播，播放期间会话挂起而不是退出 ——
		// 用户要的就是「歌放完还能接着聊」。
		ms := c.api.MusicStatus()
		if ms.Playing || ms.Paused {
			if heldFrom.IsZero() {
				heldFrom = time.Now()
			}
			c.setPhase("music")
			// 听歌期间不算「没人说话」：不然一首歌放完，静默正好攒满 60 秒，
			// 会话当场结束 —— 用户要的是放完还能接着聊。
			c.mu.Lock()
			c.lastSTMAt = time.Now()
			c.mu.Unlock()
			if ms.Paused && time.Since(heldFrom) > SessionMusicHold {
				c.closeSession("音乐暂停太久")
				return
			}
			if !sleepOrStop(stop, 1500*time.Millisecond) {
				return
			}
			continue
		}
		heldFrom = time.Time{}

		// r47：上一句的音频可能还没播完（播放队列上限 200 帧 × 60ms）。
		// 这时候开麦就是自己听自己 —— C 侧的 1.5 秒回声保护挡不住这么长的
		// 尾巴。等桥报「已安静」再进下一轮；最多等 15 秒，防止桥不报告时卡死。
		if c.audibleNow() && tailWait < 75 {
			tailWait++
			c.setPhase("speaking")
			if !sleepOrStop(stop, 200*time.Millisecond) {
				return
			}
			continue
		}
		tailWait = 0

		// 云端在待机时每 60~70 秒必踢一次，300ms 就重连回来了 —— 这种不算
		// 小智走了。连续 SessionLinkLost 都连不回来，才认定连接真断。
		if !c.State().Connected {
			if discFrom.IsZero() {
				discFrom = time.Now()
			}
			c.setPhase("connecting")
			if time.Since(discFrom) > SessionLinkLost {
				c.closeSession("小智连接断开")
				return
			}
			if !sleepOrStop(stop, 500*time.Millisecond) {
				return
			}
			continue
		}
		discFrom = time.Time{}

		c.setPhase("listening")
		c.mu.Lock()
		before := c.lastSTMAt
		c.mu.Unlock()

		err := c.askWith(SessionRound)
		rounds++
		// 一人一句：这一轮收尾（关麦 + listen stop）发出去后，先缓一下
		// 再开下一轮。C 侧有 1.5s 回声保护兜底，这里只让节奏像对话，
		// 不是等对方回答 —— 真要打断，用户明确说了不需要。
		if !sleepOrStop(stop, 350*time.Millisecond) {
			return
		}
		if err != nil && errors.Is(err, errBusy) {
			// 上一轮还没收尾（按键刚触发过），别原地空转
			if !sleepOrStop(stop, 600*time.Millisecond) {
				return
			}
		}

		c.mu.Lock()
		spoke := c.lastSTMAt.After(before)
		// r46：小智在讲长篇故事时，用户只是听、不说话 —— 静默计时必须
		// 把「小智还在出声」算成活跃，否则故事说到一半就被判「静默超时」。
		last := c.lastSTMAt
		if c.lastBotAt.After(last) {
			last = c.lastBotAt
		}
		c.mu.Unlock()
		if err != nil && !spoke {
			quiet++
			// 静默已不是退出条件，日志留前几轮 + 每 25 轮（约 5 分钟）一条，
			// 既能确认还在待命，又不会把 journal 刷满。
			if quiet <= 3 || quiet%25 == 0 {
				log.Printf("[session] 这一轮没人说话（已静默约 %d 秒，会话保持）：%v",
					quiet*int(SessionRound/time.Second), err)
			}
		} else {
			quiet = 0
		}

		st := c.State()
		c.sessMu.Lock()
		if spoke {
			c.sess.You = st.LastText
		}
		if st.LastSay != "" {
			c.sess.Bot = st.LastSay
		}
		c.sess.Rounds = rounds
		c.sess.Updated = clockNow()
		c.sessMu.Unlock()

		if time.Since(last) >= idle {
			// 兜底：人没说话、小智也没出声，连着 idle 这么久才收。
			// 这不是「聊到一半被踢」的通道 —— 小智只要还在讲，
			// lastBotAt 就会一直被刷新。
			c.closeSession("长时间无活动")
			return
		}
	}
}
