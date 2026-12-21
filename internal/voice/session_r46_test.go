package voice

import (
	"testing"
	"time"
)

// r46：静默计时必须以「人说话 / 小智出声」里较晚的那个为准。
//
// 现场事故：用户让小智讲长篇睡前故事，人只是听、不说话，
// 21:01:26 被判「静默超时」——而日志上一行还是「回答: 用她那如银铃般
// 清脆悦耳的歌声唤醒小月」。小智还在讲，就不能算静默。
func TestSessionIdleCountsBotSpeech(t *testing.T) {
	c := &Client{}
	c.sess.Active = true
	now := time.Now()
	c.mu.Lock()
	c.lastSTMAt = now.Add(-100 * time.Second) // 用户 100 秒没说话
	c.lastBotAt = now.Add(-5 * time.Second)   // 但小智 5 秒前还在讲
	c.mu.Unlock()

	if st := c.Session(); st.Idle < 4 || st.Idle > 7 {
		t.Fatalf("idle=%d，希望 ≈5（以小智出声为准，而不是 100 秒前的用户说话）", st.Idle)
	}

	// 用户刚开口：取两者较晚的，立刻回到「刚说过话」
	c.mu.Lock()
	c.lastSTMAt = now.Add(-1 * time.Second)
	c.mu.Unlock()
	if st := c.Session(); st.Idle > 2 {
		t.Errorf("idle=%d，希望 ≤2（用户刚说话）", st.Idle)
	}
}

// 兜底时长不能再回到「60 秒踢人」那种口径，否则这个 bug 会原样复发。
func TestSessionIdleIsLongEnough(t *testing.T) {
	if SessionIdle < 10*time.Minute {
		t.Errorf("SessionIdle=%v 太短：讲一个长篇故事就会被判死", SessionIdle)
	}
	if SessionLinkLost < 30*time.Second {
		t.Errorf("SessionLinkLost=%v 太短：云端待机每 60~70 秒踢一次连接，会误判成小智下线", SessionLinkLost)
	}
}
