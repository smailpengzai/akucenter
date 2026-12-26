package music

import (
	"testing"
	"time"
)

// r64：兜底往后换候选曲目时续期计数清零；同一首卡住仍受上限约束。
func TestRenewedExtendStateR64(t *testing.T) {
	// 第一次进入：busy，step 变了 → 记下 step，extended 归零
	last, ext := renewedExtendState(true, 0, -1, 2)
	if last != 0 || ext != 0 {
		t.Fatalf("新候选应重置: last=%d ext=%d", last, ext)
	}
	// 同一首继续等待：保持不变
	last, ext = renewedExtendState(true, 0, last, 1)
	if last != 0 || ext != 1 {
		t.Fatalf("同一候选不应重置: last=%d ext=%d", last, ext)
	}
	// 换了下一首候选：清零
	last, ext = renewedExtendState(true, 1, last, 2)
	if last != 1 || ext != 0 {
		t.Fatalf("换候选应重置: last=%d ext=%d", last, ext)
	}
	// 兜底已结束：不算推进，保持原计数
	last, ext = renewedExtendState(false, 9, last, 1)
	if last != 1 || ext != 1 {
		t.Fatalf("兜底未进行不应改状态: last=%d ext=%d", last, ext)
	}
}

// r64：兜底失败后的「往后逐首找」在代次不匹配 / 队列到底时立即退出，不发网络请求。
func TestFallbackResolveAheadGuardsR64(t *testing.T) {
	p := &Player{}
	p.seq = 5
	p.state = State{
		Playing: true,
		Queue:   []Song{{Name: "A", URL: "https://a", ResolvedAt: time.Now().Unix()}},
	}
	// 代次已变（用户点了别的歌）：直接返回
	p.fallbackResolveAhead(4, 0)
	// 队列到底：直接返回，不尝试取链
	p.fallbackResolveAhead(5, 0)
}
