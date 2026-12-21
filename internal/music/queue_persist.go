package music

// M22-r1：播放队列持久化。
//
// 队列以前只在内存里（State.Queue），设备重启 / 升级安装后一律清空。现场表现：
// 升级完打开控制台，播放列表是空的，点「上一首 / 下一首」什么都不发生 ——
// 看着像按钮坏了。这里把队列与当前下标落到 <Dir>/music_queue.json，
// 启动时恢复（只恢复列表，不自动起播）。
//
// 只存元数据（歌名 / 歌手 / 平台 ID），不存 URL 与歌词：
//   - 平台取链的 URL 带时效（网易约 20 分钟），存下来也是坏的；
//   - 歌词几 KB 一首，1000 首会把文件撑到几 MB，单核设备读写都慢。
// 恢复后播放某一首时，控制端会重新取链；控制端不在线时机身按键走
// ResolveFallback（网易兜底）同样能取到新链接。

import (
	"encoding/json"
	"log"
	"os"
	"path/filepath"
	"time"
)

// queueFile 是落盘结构。
type queueFile struct {
	Queue []Song `json:"queue"`
	Index int    `json:"index"`
}

// queueMaxPersist 与「最近播放」上限对齐：超过这个量级的内存列表本来也不会用。
const queueMaxPersist = 1000

func (p *Player) queuePath() string {
	return filepath.Join(p.Dir, "music_queue.json")
}

// loadQueue 在启动时恢复上次的播放队列（不自动播放）。
func (p *Player) loadQueue() {
	b, err := os.ReadFile(p.queuePath())
	if err != nil {
		return
	}
	var f queueFile
	if err := json.Unmarshal(b, &f); err != nil {
		log.Printf("[music] 播放队列解析失败，按空列表启动: %v", err)
		return
	}
	q := make([]Song, 0, len(f.Queue))
	for _, s := range f.Queue {
		if s.Name == "" {
			continue
		}
		s.URL, s.Lyric, s.Alts = "", "", nil // 链接和歌词都可能在重启后失效，不恢复
		q = append(q, s)
		if len(q) >= queueMaxPersist {
			break
		}
	}
	if len(q) == 0 {
		return
	}
	idx := f.Index
	if idx < 0 || idx >= len(q) {
		idx = 0
	}
	p.state.Queue = q
	p.state.Index = idx
	log.Printf("[music] 已恢复播放列表: %d 首（上次停在第 %d 首）", len(q), idx+1)
}

// queueChanged 通知后台落盘。非阻塞：落盘失败 / 正在写都不影响播放。
func (p *Player) queueChanged() {
	if p.queueSave == nil {
		return
	}
	select {
	case p.queueSave <- struct{}{}:
	default: // 已有一次待写，合并掉
	}
}

// runQueueSaver 是后台落盘协程：把短时间内的多次改动合并成一次写盘。
func (p *Player) runQueueSaver() {
	for {
		select {
		case <-p.queueDone:
			return
		case <-p.queueSave:
		}
		// 合并窗口：连续点「下一首」或批量入队时不至于每次都写文件。
		select {
		case <-p.queueDone:
			return
		case <-time.After(400 * time.Millisecond):
		}
		p.mu.Lock()
		q := append([]Song(nil), p.state.Queue...)
		idx := p.state.Index
		p.mu.Unlock()
		p.writeQueueFile(q, idx)
	}
}

func (p *Player) writeQueueFile(q []Song, idx int) {
	out := make([]Song, 0, len(q))
	for _, s := range q {
		if s.Name == "" {
			continue
		}
		s.URL, s.Lyric, s.Alts = "", "", nil
		out = append(out, s)
		if len(out) >= queueMaxPersist {
			break
		}
	}
	// 清空队列也要落盘（写一个空列表），否则重启后老队列又回来了。
	data, err := json.Marshal(queueFile{Queue: out, Index: idx})
	if err != nil {
		return
	}
	path := p.queuePath()
	tmp := path + ".tmp"
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return
	}
	if err := os.WriteFile(tmp, data, 0o644); err != nil {
		log.Printf("[music] 播放队列落盘失败: %v", err)
		return
	}
	if err := os.Rename(tmp, path); err != nil {
		log.Printf("[music] 播放队列落盘失败: %v", err)
	}
}
