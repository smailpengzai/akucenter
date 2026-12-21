package music

import (
	"crypto/md5"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// cache.go —— M21-r13 性能核心：把音频从本地 HTTP 流代理改成"预下载到内存盘 + file:// 播放"。
//
// 背景（真机实测）：这台单核 ARMv7 上，GStreamer 的 souphttpsrc/queue2 在读本地
// HTTP 流代理时会 busy-loop（source/queue 线程占 45~50% CPU，R 状态 / wchan=0），
// 把单核吃满导致音频欠载、播放启动失败/无声。而读本地文件（file://）时 queue2≈0，
// 读网易直连 HTTP/2 时 8%。根因是 libsoup 在低速单核 + 回环 HTTP 上的调度问题。
//
// 方案（r16 修订）：
//   - Go 收到播放请求后，用带防盗链的请求把整首歌下载到 /dev/shm（内存盘）；
//   - r16 关键修复：不再"前 128KB 就起播"。真机实测，半截文件（预分配后尾部全是
//     零空洞）会让 GStreamer 的 FLAC demuxer 探测错乱，24bit/48kHz 无损要卡 20-40 秒
//     才出声、甚至直接 EOS。改为【整首下载完成才起播】：下载期间 buffering=true、
//     播放时间冻结，下载完成后 GStreamer 读到的是完整文件，稳定起播。用户看到的就是
//     "缓冲时时间不走，缓冲完才响"，与真实听感一致。
//   - 完整性：下载完成后写同名 .done 标记（含真实字节数），复用必须校验 .done 且
//     文件大小匹配；预分配的 Size 永远等于 Content-Length，不能只靠 Size 判断完整。
//   - 预缓存：当前曲开播后，后台预取队列里接下来最多 5 首；但 /dev/shm 只有 248MB，
//     按【字节预算】淘汰（默认 176MB，留余量），避免多首 hires 撑爆内存盘 OOM。
//   - 下载失败 / 无 Content-Length 的流：回退到原 HTTP 代理，行为与 r12 一致。

const (
	cacheReadyBytes = 128 << 10 // 保留：仅用于"文件过短"判断的下限
	cacheMaxBytes   = 176 << 20 // r16：缓存总字节预算（176MB，/dev/shm 248MB 留余量）
	// r26：缓存池上限 5 首（含当前播放曲）。用户要求"维持在 5 首以内"：
	// 当前曲 + 向后 4 首，正好覆盖「顺序听歌 + 手动点后面几首」，
	// 再多就是拿内存盘和单核 CPU 换一个几乎用不到的深度。
	cacheMaxFiles   = 5
	cacheTTLSeconds = 10 * 60 // 10 分钟未访问即失效
	cacheDirName    = "aku-cache"
	doneSuffix      = ".done" // 下载完成标记文件后缀
	// M22-r31：单曲超过这个大小就不做「整首下载再播」。
	// 网易「母带 / master」是 192kHz/24bit FLAC，单曲 100~160MB，整首下完
	// 要 40s 以上（现场 3~4MB/s），/dev/shm 也塞不下几首。用户点歌后干等
	// 半分钟、还常常超时回落 HTTP —— 不如直接流式播放：播放器侧已把处理
	// 采样率封顶 96kHz、ALSA 缓冲加到 400ms，扛得住 6Mbps 的母带码流。
	// 普通无损 44.1/16 单曲 25~40MB，仍然走整首缓存。
	cacheHugeBytes = 80 << 20
)

// cacheEntry 表示一首歌的下载任务 / 缓存状态。
type cacheEntry struct {
	// r26：下载进度。原来只报「缓存中」不给进度，用户不知道是在动还是卡死了。
	// 用 atomic 是为了让播放协程不必和 cleanup 抢 cm.mu 就能读（32 位 ARM 上
	// atomic.Int64 自带 8 字节对齐，放结构体任意位置都安全）。
	prog     atomic.Int64 // 已落盘字节
	total    atomic.Int64 // 总字节（Content-Length）；未知时为 0
	path     string
	donePath string
	size     int64
	written  int64         // 实际已下载字节数（r16：用于完整性校验与字节预算）
	readyCh  chan struct{} // 兼容保留：前 cacheReadyBytes 就绪时关闭
	doneCh   chan struct{} // 整首下载完成时关闭
	failCh   chan struct{} // 下载失败时关闭（与 doneCh 互斥）
	err      error
	onceR    sync.Once
	onceD    sync.Once
	onceF    sync.Once
	lastUse  time.Time

	// M22-r31：太大不走整首缓存的标记（网易母带 150MB+）。
	// 标记后不再重试，否则预取队列会对同一首反复发起 HEAD/GET。
	huge bool
	// M22-r31：可中止的在途响应。回退 HTTP 流播时用它掐掉后台下载，
	// 否则下载和播放流抢同一份带宽，表现为「缓冲完了又卡」。
	bodyMu  sync.Mutex
	body    io.ReadCloser
	aborted bool
}

// progress 返回（已下载, 总字节），供界面显示「缓存中 62%」。
func (e *cacheEntry) progress() (int64, int64) { return e.prog.Load(), e.total.Load() }

// failed 判断下载是否失败（failCh 已关闭且 doneCh 未带成功）。
// 用它而不是直接读 e.err：err 没有锁保护，channel 的关闭才是可见的同步点。
func (e *cacheEntry) failed() bool {
	select {
	case <-e.failCh:
		return true
	default:
		return false
	}
}

func (e *cacheEntry) ready() { e.onceR.Do(func() { close(e.readyCh) }) }
func (e *cacheEntry) done()  { e.onceD.Do(func() { close(e.doneCh) }) }
func (e *cacheEntry) fail(err error) {
	e.err = err
	e.onceF.Do(func() { close(e.failCh) })
	// 失败时也要放开等待者，避免永久阻塞
	e.ready()
	e.done()
	// M22-r31：失败 / 取消的半截文件立刻删。download 用 Truncate 预分配，
	// 半截文件的 Size 也等于完整长度，留着既不会被复用，又实实在在占着
	// /dev/shm（现场见过 5 首失败残留共 159MB，把 248MB 的内存盘吃到 75%）。
	if e.path != "" {
		_ = os.Remove(e.path)
		_ = os.Remove(e.donePath)
	}
}

// abort 中止正在进行的整首下载（M22-r31）。
// 播放侧等 waitDone 超时后回退 HTTP 流播，此时后台下载还在跑，
// 和播放流抢同一份链路带宽 —— 这正是「刚缓冲好又卡、一下有声一下没声」的来源。
func (e *cacheEntry) abort() {
	e.bodyMu.Lock()
	e.aborted = true
	b := e.body
	e.body = nil
	e.bodyMu.Unlock()
	if b != nil {
		_ = b.Close()
	}
}

// waitReady 等待可开播的前缀落盘（兼容保留，r16 起主流程改用 waitDone）。
func (e *cacheEntry) waitReady(timeout time.Duration) error {
	select {
	case <-e.readyCh:
		if e.err != nil {
			return e.err
		}
		return nil
	case <-time.After(timeout):
		return fmt.Errorf("音频缓存就绪超时")
	}
}

// waitDone 等待【整首】音频下载完成（r16：完成后才起播，避免读零空洞卡死）。
// 下载失败立即返回错误，调用方据此回退 HTTP 代理。
func (e *cacheEntry) waitDone(timeout time.Duration) error {
	select {
	case <-e.doneCh:
		if e.err != nil {
			return e.err
		}
		return nil
	case <-time.After(timeout):
		return fmt.Errorf("音频缓存下载超时")
	}
}

// complete 判断该条目是否已完整下载（done 关闭且无错误）。
func (e *cacheEntry) complete() bool {
	select {
	case <-e.doneCh:
		return e.err == nil
	default:
		return false
	}
}

// cacheManager 管理内存盘缓存，按 key 去重并做 LRU 清理。
type cacheManager struct {
	dir        string
	mu         sync.Mutex
	items      map[string]*cacheEntry
	client     *http.Client
	protectKey string // r16：当前播放曲的 key，cleanup 不得淘汰，避免删掉正在播的文件
	nextKey    string // r24：队列下一首的 key，也不淘汰——否则播完那一刻又要现下载，中间空 5~10 秒没声
}

// setProtected 设置受保护的当前播放曲 key。
func (cm *cacheManager) setProtected(key string) {
	cm.mu.Lock()
	cm.protectKey = key
	cm.mu.Unlock()
}

// setNextProtected 设置「下一首」保护 key：切歌前不许被字节预算淘汰掉。
func (cm *cacheManager) setNextProtected(key string) {
	cm.mu.Lock()
	cm.nextKey = key
	cm.mu.Unlock()
}

// isProtected 判断某个 key 是否受保护（当前曲 / 下一首）。
func (cm *cacheManager) isProtected(key string) bool {
	return key != "" && (key == cm.protectKey || key == cm.nextKey)
}

func newCacheManager() *cacheManager {
	dir := "/dev/shm/" + cacheDirName
	if _, err := os.Stat("/dev/shm"); err != nil {
		dir = filepath.Join(os.TempDir(), cacheDirName)
	}
	_ = os.MkdirAll(dir, 0755)
	c := &cacheManager{
		dir:    dir,
		items:  make(map[string]*cacheEntry),
		client: &http.Client{Timeout: 0}, // 整首下载不设总超时，靠 transport 的 header 超时 + context
	}
	// r27：先把上次进程遗留的完整缓存重新登记进 items，再按上限淘汰。
	// 以前只在 prepare 时才看目录，导致旧文件既不参与淘汰、也不参与计数，
	// /dev/shm（248MB）里只涨不消（现场见过 6 首残留）；而它们其实还能直接命中复用。
	c.scanExisting()
	go c.cleanup()
	return c
}

// scanExisting 扫描缓存目录：完整的旧文件登记成「已完成」条目，过期/半截的删掉。
//   - 过期或 .done 与字节数对不上的半截文件必须删：download 用 Truncate 预分配，
//     半截文件的 Size 也是完整长度，复用会让 GStreamer 读到零空洞、卡死无声；
//   - 完整的登记后既能被 prepare 秒命中，也会计入 cacheMaxFiles 的淘汰名额。
func (cm *cacheManager) scanExisting() {
	ents, err := os.ReadDir(cm.dir)
	if err != nil {
		return
	}
	now := time.Now()
	ttl := time.Duration(cacheTTLSeconds) * time.Second
	cm.mu.Lock()
	defer cm.mu.Unlock()
	for _, de := range ents {
		name := de.Name()
		if de.IsDir() || !strings.HasSuffix(name, ".bin") {
			continue
		}
		path := filepath.Join(cm.dir, name)
		donePath := path + doneSuffix
		st, err := os.Stat(path)
		if err != nil {
			continue
		}
		if now.Sub(st.ModTime()) > ttl || !cacheFileComplete(path, donePath, st.Size()) {
			_ = os.Remove(path)
			_ = os.Remove(donePath)
			continue
		}
		e := &cacheEntry{
			path: path, donePath: donePath, size: st.Size(), written: st.Size(),
			readyCh: make(chan struct{}), doneCh: make(chan struct{}), failCh: make(chan struct{}),
			lastUse: st.ModTime(),
		}
		e.prog.Store(st.Size())
		e.total.Store(st.Size())
		e.ready()
		e.done()
		cm.items[strings.TrimSuffix(name, ".bin")] = e
	}
	// 顺手清掉没有对应 .bin 的 .done 孤儿，别让它们一直占目录名额。
	for _, de := range ents {
		name := de.Name()
		if !strings.HasSuffix(name, doneSuffix) {
			continue
		}
		bin := filepath.Join(cm.dir, strings.TrimSuffix(name, doneSuffix))
		if _, err := os.Stat(bin); err != nil {
			_ = os.Remove(filepath.Join(cm.dir, name))
		}
	}
}

// songCacheKey 生成稳定唯一 key（URL 每次解析都不同，用 id+source+quality 更稳）。
func songCacheKey(s Song) string {
	raw := s.ID + "|" + s.Source + "|" + s.Quality + "|" + s.Name
	sum := md5.Sum([]byte(raw))
	return hex.EncodeToString(sum[:])
}

// prepare 返回歌曲的缓存条目，必要时启动下载。
func (cm *cacheManager) prepare(s Song, fetch func(string) (*http.Response, error)) *cacheEntry {
	key := songCacheKey(s)
	cm.mu.Lock()
	if e, ok := cm.items[key]; ok {
		// r28：条目可能指向一个已经被外部删掉的文件（手动清 /dev/shm、系统清理、
		// OOM 回收 tmpfs）。直接复用会让 waitDone 立刻返回「完成」，GStreamer 却去
		// 打开一个不存在的路径 —— 现象是界面显示「正在播放」、设备一点声音没有。
		// 完成态必须复核文件仍在、大小还对得上，否则丢掉条目走下面的重新下载。
		if e.complete() {
			if st, err := os.Stat(e.path); err != nil || st.Size() != e.size {
				delete(cm.items, key)
				log.Printf("[cache] 缓存文件已不在，重新下载: %s", s.Name)
			}
		}
		if _, still := cm.items[key]; still {
			e.lastUse = time.Now()
			cm.mu.Unlock()
			return e
		}
	}
	path := filepath.Join(cm.dir, key+".bin")
	donePath := path + doneSuffix
	// r16：只复用真正下载完成（.done 存在且字节数匹配）且新鲜的文件。
	// 旧逻辑只看 Size —— 但 download 用 Truncate 预分配，Size 永远=完整长度，
	// 半截文件（尾部零空洞）会被误当成完整缓存复用，导致 GStreamer 卡死无声。
	if st, err := os.Stat(path); err == nil && cacheFileComplete(path, donePath, st.Size()) &&
		time.Since(st.ModTime()) < time.Duration(cacheTTLSeconds)*time.Second {
		e := &cacheEntry{
			path: path, donePath: donePath, size: st.Size(), written: st.Size(),
			readyCh: make(chan struct{}), doneCh: make(chan struct{}), failCh: make(chan struct{}),
			lastUse: time.Now(),
		}
		e.prog.Store(st.Size())
		e.total.Store(st.Size())
		e.ready()
		e.done()
		cm.items[key] = e
		cm.mu.Unlock()
		log.Printf("[cache] 复用完整缓存: %s (%.1fMB)", s.Name, float64(st.Size())/1048576)
		return e
	}
	e := &cacheEntry{
		path: path, donePath: donePath,
		readyCh: make(chan struct{}), doneCh: make(chan struct{}), failCh: make(chan struct{}),
		lastUse: time.Now(),
	}
	cm.items[key] = e
	cm.mu.Unlock()

	// 启动后台下载
	go cm.download(e, s, fetch)
	go cm.cleanup()
	return e
}

// download 执行实际下载：先探测长度，预分配文件，边下边按 offset 写入。
func (cm *cacheManager) download(e *cacheEntry, s Song, fetch func(string) (*http.Response, error)) {
	resp, err := fetch(s.URL)
	if err != nil {
		e.fail(fmt.Errorf("缓存下载失败: %w", err))
		return
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		e.fail(fmt.Errorf("缓存下载 HTTP %d", resp.StatusCode))
		return
	}
	// M22-r31：登记在途响应，供 abort() 掐断（见 cacheEntry.abort 注释）
	e.bodyMu.Lock()
	if e.aborted {
		e.bodyMu.Unlock()
		e.fail(errors.New("下载已取消"))
		return
	}
	e.body = resp.Body
	e.bodyMu.Unlock()

	// 预分配文件到 Content-Length（file:// 播放需要文件有确定大小，否则 GStreamer
	// 会按当前文件大小提前 EOS）。无 Content-Length 的流放弃缓存。
	total := resp.ContentLength
	if total <= cacheReadyBytes {
		e.fail(fmt.Errorf("音频过短或无 Content-Length (%d)", total))
		return
	}
	// M22-r31：母带级大文件（网易 master 常见 150MB）不整首缓存，直接流播。
	// 下载要 40s+，用户点歌后干等，超时还会回退 HTTP 让两边抢带宽。
	if total > cacheHugeBytes {
		e.huge = true
		e.fail(fmt.Errorf("单曲 %.0fMB 超过缓存上限 %.0fMB，改走流式播放",
			float64(total)/1048576, float64(cacheHugeBytes)/1048576))
		return
	}
	f, err := os.OpenFile(e.path, os.O_CREATE|os.O_RDWR|os.O_TRUNC, 0644)
	if err != nil {
		e.fail(fmt.Errorf("创建缓存文件失败: %w", err))
		return
	}
	if err := f.Truncate(total); err != nil {
		f.Close()
		e.fail(fmt.Errorf("预分配缓存失败: %w", err))
		return
	}
	e.size = total
	e.total.Store(total)

	buf := make([]byte, 128<<10)
	var written int64
	readySent := false
	for {
		n, rerr := io.ReadFull(resp.Body, buf)
		if n > 0 {
			if _, werr := f.WriteAt(buf[:n], written); werr != nil {
				f.Close()
				e.fail(fmt.Errorf("写缓存失败: %w", werr))
				return
			}
			written += int64(n)
			e.prog.Store(written) // r26：让界面能算出百分比
			if !readySent && written >= cacheReadyBytes {
				readySent = true
				e.ready()
			}
		}
		if rerr != nil {
			if rerr == io.EOF || rerr == io.ErrUnexpectedEOF {
				break
			}
			f.Close()
			e.fail(fmt.Errorf("读音频流失败: %w", rerr))
			return
		}
	}
	f.Close()
	if written < cacheReadyBytes {
		e.fail(fmt.Errorf("音频内容不足 (%d bytes)", written))
		return
	}
	e.written = written
	e.prog.Store(written)
	e.total.Store(written) // 上游给的 Content-Length 可能偏大，完成时以真实字节数为准
	// r16：写完成标记（内容为真实字节数），供重启后复用校验用。
	// 必须先写 .done 再 done()，保证 waitDone 返回后可安全复用磁盘文件。
	if err := os.WriteFile(e.donePath, []byte(strconv.FormatInt(written, 10)), 0644); err != nil {
		log.Printf("[cache] 写完成标记失败(不影响本次播放): %s (%v)", s.Name, err)
	}
	e.done()
	log.Printf("[cache] 下载完成: %s (%.1fMB)", s.Name, float64(written)/1048576)
}

// cacheFileComplete 校验缓存文件是否完整：需存在 .done 标记且其中记录的字节数与
// 实际文件大小一致。仅看 Size 不够——Truncate 预分配让半截文件大小也等于完整长度。
func cacheFileComplete(path, donePath string, size int64) bool {
	b, err := os.ReadFile(donePath)
	if err != nil {
		return false
	}
	var want int64
	if _, err := fmt.Sscanf(string(b), "%d", &want); err != nil || want <= 0 {
		return false
	}
	return want == size
}

// cleanup 清理过期 / 超预算 / 超量的缓存文件。
// r16：/dev/shm 只有 248MB，hires 单首可达 50MB+, 必须按【字节预算】淘汰，
// 不能只按文件数——否则预取 5 首无损直接 OOM。当前播放曲受保护，绝不淘汰。
func (cm *cacheManager) cleanup() {
	cm.mu.Lock()
	defer cm.mu.Unlock()
	now := time.Now()
	// 1) 过期清理（保护当前曲）；r31 起失败/取消的条目也顺手清掉，
	// 它们已经没有文件了，留着只会占用 cacheMaxFiles 的名额。
	for k, e := range cm.items {
		if cm.isProtected(k) {
			continue
		}
		if e.failed() {
			// huge 的条目留着，避免预取对同一首反复探测（见 prefetchQueue）
			if !e.huge {
				cm.removeLocked(k, e)
			}
			continue
		}
		if now.Sub(e.lastUse) > time.Duration(cacheTTLSeconds)*time.Second {
			cm.removeLocked(k, e)
		}
	}
	// 2) 按最后使用时间从旧到新排序
	type kv struct {
		k string
		t time.Time
	}
	list := make([]kv, 0, len(cm.items))
	for k, e := range cm.items {
		list = append(list, kv{k, e.lastUse})
	}
	sort.Slice(list, func(i, j int) bool { return list[i].t.Before(list[j].t) })

	var total int64
	for _, e := range cm.items {
		total += e.written
	}
	// 3) 先按文件数上限淘汰最旧的（保护当前曲）
	// r31：只数真正有文件的条目，失败/取消的不能把正常缓存挤掉
	cnt := 0
	for _, e := range cm.items {
		if !e.failed() {
			cnt++
		}
	}
	for _, kv := range list {
		if cnt <= cacheMaxFiles {
			break
		}
		if cm.isProtected(kv.k) {
			continue
		}
		if e, ok := cm.items[kv.k]; ok {
			total -= e.written
			cm.removeLocked(kv.k, e)
			cnt--
		}
	}
	// 4) 再按字节预算淘汰最旧的（保护当前曲）
	for _, kv := range list {
		if total <= cacheMaxBytes {
			break
		}
		if cm.isProtected(kv.k) {
			continue
		}
		if e, ok := cm.items[kv.k]; ok {
			total -= e.written
			cm.removeLocked(kv.k, e)
		}
	}
}

// removeLocked 删除一个缓存条目及其 .done 标记（调用方持锁）。
func (cm *cacheManager) removeLocked(k string, e *cacheEntry) {
	delete(cm.items, k)
	_ = os.Remove(e.path)
	_ = os.Remove(e.donePath)
}

// prefetchDepth 是当前曲开播后向后预取的曲目数（不含当前曲）。
// r22 曾从 5 降到 3：单核 ARM 上整首下载要吃 TLS 解密 + 内存盘写，预取太深会和
// 正在播放的解码线程抢 CPU。r26 回到 4 —— 用户明确要求「缓存池维持 5 首以内」，
// 也就是当前曲 + 4 首。为了不把 r22 的 CPU 问题带回来，同时做了两件事：
//   - 预取严格串行（下面的 prefetchQueue），一次只有一首在下载；
//   - 每首之间留 prefetchGap，让解码线程有整块时间片。
// 5 首 = 当前 + 下 4 首，已经覆盖顺序播放和手动往后点几首的场景。
// M22-r31 降到 3：母带级大文件已不走缓存，但普通无损也要 30MB/首，
// 单核上同时解码 + 下载很吃紧，少预取一首换播放稳定更值。
const prefetchDepth = 3

// prefetchGap 是两首预取之间的间歇，给解码线程让出时间片。
const prefetchGap = 400 * time.Millisecond

// prefetchQueue 从 fromIndex 起串行预取队列里接下来最多 prefetchDepth 首。
// 串行是为了不抢带宽/内存：hires 单首 50MB+，并发下载会拖慢当前曲甚至撑爆 /dev/shm。
func (cm *cacheManager) prefetchQueue(queue []Song, fromIndex int) {
	go func() {
		for i := fromIndex; i < len(queue) && i < fromIndex+prefetchDepth; i++ {
			s := queue[i]
			if !isCacheable(s) {
				continue
			}
			// 已在缓存里（下载中或完成）就跳过，避免重复下载；
			// 但预取失败的条目不能被永久记住，否则轮到它时又得现下载 —— 清掉重试。
			key := songCacheKey(s)
			cm.mu.Lock()
			old, exists := cm.items[key]
			if exists && old.failed() && !old.huge {
				cm.removeLocked(key, old)
				exists = false
			}
			cm.mu.Unlock()
			if exists {
				continue
			}
			e := cm.prepare(s, cm.fetchAudio)
			select {
			case <-e.doneCh:
				if e.err == nil {
					log.Printf("[cache] 已预取: %s", s.Name)
				}
			case <-e.failCh:
				// 预取失败不影响播放，切歌时会自动重试或回退 HTTP 代理
			}
			cm.cleanup() // 每首下载完做一次字节预算淘汰
			time.Sleep(prefetchGap)
		}
	}()
}

// fileURI 返回 file:// URI 供 GStreamer 直接播放本地缓存文件。
func (e *cacheEntry) fileURI() string {
	// 路径都是 / 开头的绝对路径（/dev/shm/... 或 /tmp/...）
	return "file://" + filepath.ToSlash(e.path)
}

// streamURLFromOffset 生成带 Range 的本地代理 URL（缓存未命中时的回退）。
func streamURLWithRange(base, token string, offset int64) string {
	if offset <= 0 {
		return base + "/api/music/stream?token=" + token
	}
	return base + "/api/music/stream?token=" + token + "&start=" + strconv.FormatInt(offset, 10)
}

// isCacheable 判断歌曲是否适合走缓存（URL 可下载、长度已知）。
func isCacheable(s Song) bool {
	return s.URL != "" && (strings.HasPrefix(s.URL, "http://") || strings.HasPrefix(s.URL, "https://"))
}

// fetchAudio 用带防盗链的请求下载音频（供缓存使用）。与 handleStream 里的
// fetch 闭包等价：浏览器 UA + 同站 Referer，绕过网易/酷狗等常见防盗链。
func (cm *cacheManager) fetchAudio(raw string) (*http.Response, error) {
	u, err := safeURL(raw)
	if err != nil {
		return nil, err
	}
	hreq, err := http.NewRequest(http.MethodGet, u.String(), nil)
	if err != nil {
		return nil, err
	}
	hreq.Header.Set("User-Agent", "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 Chrome/124.0 Safari/537.36")
	hreq.Header.Set("Accept", "*/*")
	hreq.Header.Set("Referer", u.Scheme+"://"+u.Host+"/")
	return cm.client.Do(hreq)
}
