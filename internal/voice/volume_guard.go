package voice

import (
	"log"
	"os"
	"strconv"
)

// ensureAudible 在会话开始（要开口说话）前检查功放档位。
//
// M23-r49 现场：厂商 aku_volum 的电源键短按会把 'Power Amplifier' 设成 0
// （-99999.99dB），此时 TTS 帧照常下行、音频桥照常写声卡，屏幕也显示
// 「在回答…」，但喇叭一点声音都没有。唤醒小智 = 要听她说话，所以会话
// 开始时顺手把误静音顶回来。
//
// 尊重用户主动静音：对小智说过「静音」时 tools.muted=true，直接跳过。
// AKU_VOICE_VOLUME_GUARD=0 可关闭，AKU_VOICE_MIN_VOLUME 可指定恢复档位。
func (c *Client) ensureAudible(why string) {
	if c == nil || c.api == nil || os.Getenv("AKU_VOICE_VOLUME_GUARD") == "0" {
		return
	}
	if c.tools != nil && c.tools.IsMuted() {
		return
	}
	cur, max := c.api.Volume()
	if cur > 0 {
		return
	}
	if max <= 0 {
		max = 63
	}
	to := max * 2 / 3 // 63 档里约 42，和音乐侧的 40 档基本一致
	if v, err := strconv.Atoi(os.Getenv("AKU_VOICE_MIN_VOLUME")); err == nil && v > 0 && v <= max {
		to = v
	}
	if to <= 0 {
		return
	}
	if err := c.api.SetVolume(to); err != nil {
		log.Printf("[volume] %s：功放 0 档，恢复 %d/%d 失败: %v", why, to, max, err)
		return
	}
	log.Printf("[volume] %s：功放 0 档（-∞dB，喇叭无声），自动恢复到 %d/%d", why, to, max)
}
