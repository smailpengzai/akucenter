package music

import (
	"context"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
)

// probe.go：真实码率探测。
//
// 自定义音源声明的 quality 档位（320k / flac …）经常虚标，多个音源都返回
// 「320k」时无从判断谁的音质真的更好。这里对每个候选 URL 发带 Range 的请求，
// 只读前 128KB，解析容器/帧头拿到真实编码、码率、采样率、位深，供浏览器端
// 在「档位并列」时做二次择优。
//
// 设计约束（低端 ARM + 手机浏览器）：
//   - 并发探测，单个请求 6 秒硬超时，整批由调用方（浏览器）限时；
//   - 只读 128KB，不落盘、不解码，纯头部解析，毫秒级；
//   - Range 被上游忽略时靠 LimitReader 兜底，不会把整首歌拉下来。

type probeRequest struct {
	URLs []string `json:"urls"`
}

type probeItem struct {
	URL        string `json:"url"`
	OK         bool   `json:"ok"`
	Codec      string `json:"codec"`       // mp3 / flac / m4a / aac / ogg / unknown
	Bitrate    int    `json:"bitrate"`     // kbps；无损音频为 0，靠 lossless + 位深判断
	SampleRate int    `json:"sample_rate"` // Hz
	Bits       int    `json:"bits"`        // 位深；有损为 0
	Channels   int    `json:"channels"`
	Lossless   bool   `json:"lossless"`
	// M22-r32：整首字节数。探测只取前 128KB，长度得从 Content-Range 的
	// total 或 Content-Length 拿，界面据此显示「150MB 母带」。
	Size int64 `json:"size,omitempty"`
	Err  string `json:"error,omitempty"`
}

const (
	probeReadLimit = 128 << 10
	probeTimeout   = 6 * time.Second
)

// mpeg1L3 / mpeg2L3：MPEG Layer III 位率表，索引来自帧头 bitrate_index(4bit)。
var mpeg1L3 = [16]int{0, 32, 40, 48, 56, 64, 80, 96, 112, 128, 160, 192, 224, 256, 320, 0}
var mpeg2L3 = [16]int{0, 8, 16, 24, 32, 40, 48, 56, 64, 80, 96, 112, 128, 144, 160, 0}
var srMPEG1 = [3]int{44100, 48000, 32000}
var srMPEG2 = [3]int{22050, 24000, 16000}
var srMPEG25 = [3]int{11025, 12000, 8000}

// parseMP3Frame 在前若干字节里找第一个合法 MPEG 音频帧头，返回位率 / 采样率 / 声道。
// 跳过 ID3v2 标签，避免把标签内容里的 0xFF 误判成帧同步。
func parseMP3Frame(b []byte) (bitrate, sampleRate, channels int, ok bool) {
	off := 0
	if len(b) >= 10 && string(b[:3]) == "ID3" {
		// synchsafe size：每字节只用低 7 位。
		sz := int(b[6])<<21 | int(b[7])<<14 | int(b[8])<<7 | int(b[9])
		off = 10 + sz
	}
	for i := off; i+4 <= len(b); i++ {
		if b[i] != 0xFF || b[i+1]&0xE0 != 0xE0 {
			continue
		}
		ver := (b[i+1] >> 3) & 0x03   // 00=MPEG2.5 01=保留 10=MPEG2 11=MPEG1
		layer := (b[i+1] >> 1) & 0x03 // 01=LayerIII 10=LayerII 11=LayerI
		if ver == 1 || layer != 1 {
			continue
		}
		brIdx := (b[i+2] >> 4) & 0x0F
		srIdx := (b[i+2] >> 2) & 0x03
		if brIdx == 0 || brIdx == 15 || srIdx == 3 {
			continue
		}
		if ver == 3 {
			bitrate = mpeg1L3[brIdx]
			sampleRate = srMPEG1[srIdx]
		} else if ver == 2 {
			bitrate = mpeg2L3[brIdx]
			sampleRate = srMPEG2[srIdx]
		} else {
			bitrate = mpeg2L3[brIdx]
			sampleRate = srMPEG25[srIdx]
		}
		channels = 1
		if (b[i+3]>>6)&0x03 != 3 { // 11 = 单声道，其余为立体声
			channels = 2
		}
		return bitrate, sampleRate, channels, true
	}
	return 0, 0, 0, false
}

// parseFLAC 解析 fLaC 的 STREAMINFO 元数据块，返回采样率 / 位深 / 声道。
func parseFLAC(b []byte) (sampleRate, bits, channels int, ok bool) {
	if len(b) < 4+4+34 || string(b[:4]) != "fLaC" {
		return 0, 0, 0, false
	}
	// 第一个元数据块必须是 STREAMINFO（type=0），长度 34。
	if b[4]&0x7F != 0 {
		return 0, 0, 0, false
	}
	n := int(b[5])<<16 | int(b[6])<<8 | int(b[7])
	if n != 34 || len(b) < 8+34 {
		return 0, 0, 0, false
	}
	s := b[8 : 8+34]
	sr := uint32(s[10])<<12 | uint32(s[11])<<4 | uint32(s[12]>>4)
	ch := int((s[12]>>1)&0x07) + 1
	// 位深 5 bit：s[12] 的最低 1 位是高位，s[13] 的高 4 位是低位。
	// 旧版写成 (s[13]>>1)，多移了 3 位——16bit 会被算成 121bit。
	// 之前只用于选源打分（Bits 不参与决策）所以没暴露，r32 上屏才现形。
	bps := int((s[12]&0x01)<<4|(s[13]>>4)) + 1
	if sr == 0 || bps == 0 {
		return 0, 0, 0, false
	}
	return int(sr), bps, ch, true
}

// sniffContainer 从头部字节猜测容器类型（用于非 MP3 / FLAC 的兜底识别）。
func sniffContainer(b []byte) string {
	if len(b) >= 4 && string(b[:4]) == "OggS" {
		return "ogg"
	}
	if len(b) >= 12 && string(b[4:8]) == "ftyp" {
		return "m4a"
	}
	// ADTS AAC：sync 之后 layer 恒为 0，所以 b[1] 只能是 0xF0 / 0xF1。
	// 不能简单用 b[1]&0xF0==0xF0 —— MP3 的 0xFF 0xFB 也满足，会被误判成 aac。
	if len(b) >= 2 && b[0] == 0xFF && b[1]&0xFE == 0xF0 {
		return "aac"
	}
	return "unknown"
}

// sniff 对一段头部字节做格式 / 码率解析。
//
// 顺序很重要：先认强特征（FLAC / OggS / ftyp），最后才扫 MP3 帧同步。
// 反过来会把压缩数据里偶然出现的 0xFF 0xEx 当成 MP3 帧头 —— 128KB 里
// 出现一次伪同步的概率并不低，而 r32 起这些数值要直接显示给用户看
// （192kHz / 24bit），错一位就是「参数写着玩」。
func sniff(b []byte) probeItem {
	if sr, bits, ch, ok := parseFLAC(b); ok {
		return probeItem{OK: true, Codec: "flac", SampleRate: sr, Bits: bits, Channels: ch, Lossless: true}
	}
	if codec := sniffContainer(b); codec != "unknown" {
		return probeItem{OK: true, Codec: codec}
	}
	if br, sr, ch, ok := parseMP3Frame(b); ok {
		return probeItem{OK: true, Codec: "mp3", Bitrate: br, SampleRate: sr, Channels: ch}
	}
	return probeItem{Err: "无法识别音频头（前 128KB 未找到帧同步）"}
}

// probeOne 拉单个 URL 的头部并解析。带 UA / 同站 Referer，绕过常见防盗链。
func (p *Player) probeOne(raw string) probeItem {
	u, err := safeURL(raw)
	if err != nil {
		return probeItem{URL: raw, Err: err.Error()}
	}
	ctx, cancel := context.WithTimeout(context.Background(), probeTimeout)
	defer cancel()
	hreq, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return probeItem{URL: raw, Err: err.Error()}
	}
	hreq.Header.Set("Range", "bytes=0-131071")
	hreq.Header.Set("User-Agent", "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 Chrome/124.0 Safari/537.36")
	hreq.Header.Set("Referer", u.Scheme+"://"+u.Host+"/")
	resp, err := p.streamC.Do(hreq)
	if err != nil {
		return probeItem{URL: raw, Err: err.Error()}
	}
	defer resp.Body.Close()
	size := resp.ContentLength
	// 206 分片响应里 Content-Length 只是 128KB，整首长度在 Content-Range
	// 的 total 里，例如 "bytes 0-131071/149809227"。
	if cr := resp.Header.Get("Content-Range"); cr != "" {
		if t := contentRangeTotal(cr); t > 0 {
			size = t
		}
	}
	b, err := io.ReadAll(io.LimitReader(resp.Body, probeReadLimit))
	if err != nil && len(b) == 0 {
		return probeItem{URL: raw, Err: err.Error()}
	}
	out := sniff(b)
	out.URL = raw
	out.Size = size
	return out
}

// contentRangeTotal 从 "bytes 0-131071/149809227" 里取整首字节数。
// 上游返回 "*" 或不带 total 时返回 0（界面就不显示大小）。
func contentRangeTotal(v string) int64 {
	i := strings.LastIndexByte(v, '/')
	if i < 0 || i == len(v)-1 {
		return 0
	}
	n, err := strconv.ParseInt(strings.TrimSpace(v[i+1:]), 10, 64)
	if err != nil || n <= 0 {
		return 0
	}
	return n
}

// probeLocalFile 读内存盘缓存文件的头部做同样的解析（M22-r32）。
// 命中缓存时整首已在本地，不用再为「显示参数」发一次网络请求。
func probeLocalFile(path string) probeItem {
	f, err := os.Open(path)
	if err != nil {
		return probeItem{Err: err.Error()}
	}
	defer f.Close()
	buf := make([]byte, probeReadLimit)
	n, _ := io.ReadFull(f, buf) // ErrUnexpectedEOF 也接受：小文件只读到实际长度
	it := sniff(buf[:n])
	if st, err := f.Stat(); err == nil {
		it.Size = st.Size()
	}
	it.URL = "file://" + filepath.ToSlash(path)
	return it
}

// specFromItem 把探测结果整理成界面要展示的规格。duration 来自曲目元数据，
// 用来给无损音频算平均码率（FLAC 帧头里没有「码率」这种概念）。
func specFromItem(it probeItem, duration float64, origin string) *AudioInfo {
	if !it.OK {
		return nil
	}
	info := &AudioInfo{
		Codec: it.Codec, SampleRate: it.SampleRate, Bits: it.Bits, Bitrate: it.Bitrate,
		Channels: it.Channels, Lossless: it.Lossless, Size: it.Size, Origin: origin,
	}
	if info.Bitrate == 0 && info.Size > 0 && duration > 1 {
		info.Bitrate = int(float64(info.Size)*8/duration/1000 + 0.5)
	}
	// 什么都没有就等于没探到，别在界面上留一行空标签。
	if info.Codec == "" && info.SampleRate == 0 && info.Size == 0 {
		return nil
	}
	return info
}

func (p *Player) handleProbe(w http.ResponseWriter, r *http.Request) {
	var req probeRequest
	if err := decodeJSON(r, &req); err != nil {
		writeJSON(w, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	if len(req.URLs) == 0 {
		writeJSON(w, map[string]any{"ok": true, "list": []probeItem{}})
		return
	}
	// 防止一次探测过多 URL 拖垮低端设备。
	if len(req.URLs) > 24 {
		req.URLs = req.URLs[:24]
	}
	// 复用 stream 的 transport（已配 ResponseHeaderTimeout），另加整体超时靠
	// context：浏览器侧也会限时，这里再兜一层避免 goroutine 悬挂。
	items := make([]probeItem, len(req.URLs))
	var wg sync.WaitGroup
	for i, raw := range req.URLs {
		if _, e := safeURL(raw); e != nil {
			items[i] = probeItem{URL: raw, Err: e.Error()}
			continue
		}
		wg.Add(1)
		go func(idx int, u string) {
			defer wg.Done()
			items[idx] = p.probeOne(u)
		}(i, raw)
	}
	wg.Wait()
	writeJSON(w, map[string]any{"ok": true, "list": items})
}

// probeSpec 在本曲起播后取一次真实规格并写进 State（M22-r32）。
//
// 三个细节：
//   - 延迟 1.2 秒再探：起播瞬间最缺带宽（150MB 母带边下边播），128KB 的
//     探测请求放到出声之后，用户完全感知不到；
//   - 命中缓存就读本地文件头，连网络都不用；
//   - 代次（gen）校验：期间用户切歌 / 停止就丢弃结果，绝不覆盖新歌的状态。
func (p *Player) probeSpec(gen uint64, s Song, localPath string) {
	time.Sleep(1200 * time.Millisecond)
	p.mu.Lock()
	same := p.seq == gen
	p.mu.Unlock()
	if !same || p.streamC == nil {
		return
	}

	origin := "stream"
	var it probeItem
	if localPath != "" {
		if _, err := os.Stat(localPath); err == nil {
			it = probeLocalFile(localPath)
			origin = "cache"
		}
	}
	if !it.OK {
		it = p.probeOne(s.URL)
		origin = "stream"
	}
	info := specFromItem(it, float64(s.Duration), origin)
	if info == nil {
		return
	}

	p.mu.Lock()
	if p.seq != gen {
		p.mu.Unlock()
		return
	}
	p.state.Audio = info
	st := p.snapshotLocked()
	p.mu.Unlock()
	p.notify(st)
}
