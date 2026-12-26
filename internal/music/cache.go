package music

import (
	"crypto/md5"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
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
	// M22-r31：单曲超过这个大小分段处理。
	// 网易「母带 / master」是 192kHz/24bit FLAC，单曲 100~160MB，整首下完
	// 要 40s 以上（现场 3~4MB/s），/dev/shm 248MB 塞不下几首。
	// 普通无损 44.1/16 单曲 25~40MB，仍走 /dev/shm 小曲池（≤80MB）。
	// r61：超过本值的「大曲」不再直接放弃缓存回退 HTTP 流式（流式时 GStreamer
	// 的 queue2 拉流线程在单核上要占 37%+ CPU，整进程 58%，和母带解码抢核），
	// 改为写到根分区磁盘大曲池并「边下边播」：见下方 cacheBig* 常量。
	cacheHugeBytes = 80 << 20

	// r61：磁盘大曲池（根分区 /opt/aku/akucenter/cache-big，UBIFS 实测写 43MB/s）。
	// 点歌后不等整首下完：handleStream 直接从正在写的缓存文件按 offset 读
	//（serveEntry），下载完成写 .done 后自动用 file:// 无缝续播，下次点歌秒命中。
	cacheBigMaxBytes  = 512 << 20 // 磁盘大曲池总预算（根分区可用 1.7GB，留余量）
	cacheBigMaxFiles  = 2         // 大曲池最多保留 2 首（母带单首 150~200MB）
	cacheBigDirName   = "cache-big"
	cacheBigReserve   = 64 << 20 // 建大曲缓存前要求磁盘至少多留 64MB，避免写满根分区
	cacheBigTTLSecond = 60 * 60  // 大曲下载慢，缓存保留 60 分钟（小曲仍是 10 分钟）

	// r63：大曲优先放回内存盘 /dev/shm（用户要求「还是使用内存缓存的方式」）。
	// 单曲 ≤ cacheShmBigMax 且腾出空间后能放下就写内存盘：读 0 延迟、不磨损
	// UBIFS、也不受根分区写速影响；只有更大的（或内存盘腾不出空）才落磁盘池。
	cacheShmBigMax       = 176 << 20 // 进内存盘的大曲上限（= 内存盘缓存总预算）
	cacheShmBigReserve   = 16 << 20  // 写大曲前给 /dev/shm 至少留的空余
	cacheDownloadRetries = 24        // 渐进下载断流 / 提前 EOF 的续传次数（Range）
	// r63 真机：yy.kxwa.top 中继走 HTTP/2，约每 15~20s 就 RST_STREAM 一次
	//（stream ID n; INTERNAL_ERROR），124MB 母带要断 6~7 次，所以给足 24 次。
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
	// r61：只有「没有磁盘大曲池/磁盘空间不足」时才标记 huge；正常母带走 big。
	huge bool
	// r61/r63：big 表示大曲（>cacheHugeBytes，走渐进缓存）。在 download 拿到
	// Content-Length 后、e.total.Store(total) 之前设置；读方以 atomic total
	// 为同步点（total>0 时 path/big/diskBig 已定型）。
	big bool
	// r63：diskBig 表示文件实际落在根分区磁盘大曲池（超出内存盘上限时才用）；
	// 否则大曲同样存在 /dev/shm 内存盘里（big=true, diskBig=false），计入内存预算。
	diskBig bool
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
	bigDir     string // r61：磁盘大曲池目录（空=不可用，大曲退回流式）
	shmBigMax  int64  // r63：测试可覆写内存大曲上限；0 用 cacheShmBigMax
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

func newCacheManager(root string) *cacheManager {
	dir := "/dev/shm/" + cacheDirName
	if _, err := os.Stat("/dev/shm"); err != nil {
		dir = filepath.Join(os.TempDir(), cacheDirName)
	}
	_ = os.MkdirAll(dir, 0755)
	// r61：大曲磁盘缓存目录。优先 bundle 根目录下（真机 /opt/aku/akucenter，
	// 根分区 1.7GB 余量，UBIFS 实测 43MB/s）；根目录不可写时依次退到
	// AKU_BIG_CACHE_DIR、系统临时目录；都不行就留空 → 大曲退回流式播放。
	bigDir := ""
	for _, cand := range cacheBigDirCandidates(root) {
		if err := os.MkdirAll(cand, 0755); err != nil {
			continue
		}
		if cacheDirWritable(cand) {
			bigDir = cand
			break
		}
	}
	if bigDir != "" {
		log.Printf("[cache] 大曲磁盘缓存目录: %s", bigDir)
	}
	// r63：缓存下载专用 HTTP/1.1 客户端。真机实测 yy.kxwa.top 中继走 HTTP/2 时
	// 每 15~20 秒就被对端 RST_STREAM（INTERNAL_ERROR），124MB 母带要断 6~7 次；
	// 强制 HTTP/1.1 后不再出现流重置，单连接吞吐也更稳。
	tr := &http.Transport{
		Proxy:                 http.ProxyFromEnvironment,
		DialContext:           (&net.Dialer{Timeout: 15 * time.Second, KeepAlive: 30 * time.Second}).DialContext,
		TLSHandshakeTimeout:   15 * time.Second,
		ResponseHeaderTimeout: 30 * time.Second,
		DisableCompression:    true,
		ForceAttemptHTTP2:     false,
		MaxIdleConns:          8,
		MaxIdleConnsPerHost:   4,
		IdleConnTimeout:       60 * time.Second,
	}
	c := &cacheManager{
		dir:    dir,
		bigDir: bigDir,
		items:  make(map[string]*cacheEntry),
		client: &http.Client{Transport: tr, Timeout: 0}, // 整首下载不设总超时，靠 transport 的 header 超时
	}
	// r27：先把上次进程遗留的完整缓存重新登记进 items，再按上限淘汰。
	// 以前只在 prepare 时才看目录，导致旧文件既不参与淘汰、也不参与计数，
	// /dev/shm（248MB）里只涨不消（现场见过 6 首残留）；而它们其实还能直接命中复用。
	c.scanExisting()
	go c.cleanup()
	return c
}

// cacheBigDirCandidates 返回大曲磁盘缓存目录候选（按优先级）。
func cacheBigDirCandidates(root string) []string {
	var out []string
	if env := strings.TrimSpace(os.Getenv("AKU_BIG_CACHE_DIR")); env != "" {
		out = append(out, env)
	}
	if root != "" {
		out = append(out, filepath.Join(root, cacheBigDirName))
	}
	out = append(out, filepath.Join(os.TempDir(), cacheDirName+"-big"))
	return out
}

// cacheDirWritable 探测目录是否可写（不留下探测文件）。
func cacheDirWritable(dir string) bool {
	f, err := os.CreateTemp(dir, ".probe-*")
	if err != nil {
		return false
	}
	name := f.Name()
	_ = f.Close()
	_ = os.Remove(name)
	return true
}

// scanExisting 扫描缓存目录：完整的旧文件登记成「已完成」条目，过期/半截的删掉。
//   - 过期或 .done 与字节数对不上的半截文件必须删：download 用 Truncate 预分配，
//     半截文件的 Size 也是完整长度，复用会让 GStreamer 读到零空洞、卡死无声；
//   - 完整的登记后既能被 prepare 秒命中，也会计入 cacheMaxFiles 的淘汰名额。
func (cm *cacheManager) scanExisting() {
	// r27/r61：/dev/shm 小曲池与磁盘大曲池都要扫描登记。
	cm.scanDir(cm.dir, false)
	if cm.bigDir != "" {
		cm.scanDir(cm.bigDir, true)
	}
}

func (cm *cacheManager) scanDir(dir string, isBig bool) {
	ents, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	now := time.Now()
	ttl := time.Duration(cacheTTLSeconds) * time.Second
	if isBig {
		ttl = time.Duration(cacheBigTTLSecond) * time.Second
	}
	cm.mu.Lock()
	defer cm.mu.Unlock()
	for _, de := range ents {
		name := de.Name()
		if de.IsDir() || !strings.HasSuffix(name, ".bin") {
			continue
		}
		path := filepath.Join(dir, name)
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
			big: isBig, diskBig: isBig,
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
		bin := filepath.Join(dir, strings.TrimSuffix(name, doneSuffix))
		if _, err := os.Stat(bin); err != nil {
			_ = os.Remove(filepath.Join(dir, name))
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
	// r16/r61：只复用真正下载完成（.done 存在且字节数匹配）且新鲜的文件。
	// 旧逻辑只看 Size —— 但 download 用 Truncate 预分配，Size 永远=完整长度，
	// 半截文件（尾部零空洞）会被误当成完整缓存复用，导致 GStreamer 卡死无声。
	// 依次查 /dev/shm 小曲池、磁盘大曲池（各自 TTL：小曲 10 分钟、大曲 60 分钟）。
	dirs := []string{cm.dir}
	if cm.bigDir != "" {
		dirs = append(dirs, cm.bigDir)
	}
	for _, d := range dirs {
		p := filepath.Join(d, key+".bin")
		dp := p + doneSuffix
		ttl := time.Duration(cacheTTLSeconds) * time.Second
		isBig := d != cm.dir
		if isBig {
			ttl = time.Duration(cacheBigTTLSecond) * time.Second
		}
		st, err := os.Stat(p)
		if err != nil || !cacheFileComplete(p, dp, st.Size()) || time.Since(st.ModTime()) >= ttl {
			continue
		}
		e := &cacheEntry{
			path: p, donePath: dp, size: st.Size(), written: st.Size(), big: isBig,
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

// reserveShm（r63）：大曲要写内存盘前先腾地方。
// 先看 /dev/shm 现有余量够不够（total + cacheShmBigReserve）；不够就删掉
// 所有非保护（非当前曲 / 非下一首）的缓存条目再复查一次。statfs 不可用
// （非 Linux 测试环境）时按可用处理。
func (cm *cacheManager) reserveShm(e *cacheEntry, total int64) bool {
	dir := cm.dir
	need := total + cacheShmBigReserve
	if free := cacheDiskFreeBytes(dir); free < 0 || free >= need {
		return true
	}
	cm.mu.Lock()
	for k, other := range cm.items {
		if other == e || cm.isProtected(k) {
			continue
		}
		cm.removeLocked(k, other)
	}
	cm.mu.Unlock()
	free := cacheDiskFreeBytes(dir)
	return free < 0 || free >= need
}

// fetchRange（r63）：带 Range 的续传请求。大曲渐进下载中途被上游断开
// （单核盒子走 yy.kxwa.top 中继常见 502/504/连接重置）时，从已写字节续传，
// 不重新下整首；之前直接 fail 会让 handleStream 退回代理，表现就是「没声音」。
func (cm *cacheManager) fetchRange(raw string, from int64) (*http.Response, error) {
	u, err := safeURL(raw)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequest(http.MethodGet, u.String(), nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 Chrome/124.0 Safari/537.36")
	req.Header.Set("Accept", "*/*")
	req.Header.Set("Referer", u.Scheme+"://"+u.Host+"/")
	if from > 0 {
		req.Header.Set("Range", "bytes="+strconv.FormatInt(from, 10)+"-")
	}
	return cm.client.Do(req)
}

// download 执行实际下载：先探测长度，预分配文件，边下边按 offset 写入。
// r63：大曲优先写内存盘（/dev/shm），放不下才落磁盘大曲池；下载中途断流
// 自动用 Range 从已写位置续传（最多 cacheDownloadRetries 次）。
func (cm *cacheManager) download(e *cacheEntry, s Song, fetch func(string) (*http.Response, error)) {
	attach := func(body io.ReadCloser) bool {
		e.bodyMu.Lock()
		defer e.bodyMu.Unlock()
		if e.aborted {
			_ = body.Close()
			return false
		}
		e.body = body
		return true
	}
	detach := func(body io.ReadCloser) {
		e.bodyMu.Lock()
		if e.body == body {
			e.body = nil
		}
		e.bodyMu.Unlock()
	}
	aborted := func() bool {
		e.bodyMu.Lock()
		defer e.bodyMu.Unlock()
		return e.aborted
	}

	// 1) 首次打开（含 2 次瞬时失败重试；HTTP 5xx/连接失败都算）
	var resp *http.Response
	var err error
	for i := 0; i < 3; i++ {
		resp, err = fetch(s.URL)
		if err == nil && resp.StatusCode >= 200 && resp.StatusCode < 300 {
			break
		}
		if resp != nil {
			resp.Body.Close()
			err = fmt.Errorf("缓存下载 HTTP %d", resp.StatusCode)
		}
		if i < 2 {
			time.Sleep(time.Duration(i+1) * 500 * time.Millisecond)
		}
	}
	if err != nil {
		if err == nil {
			err = errors.New("缓存下载失败")
		}
		e.fail(err)
		return
	}
	if !attach(resp.Body) {
		e.fail(errors.New("下载已取消"))
		return
	}

	// 2) 预分配文件到 Content-Length（file:// 播放需要文件有确定大小，否则 GStreamer
	// 会按当前文件大小提前 EOS）。无 Content-Length 的流放弃缓存。
	total := resp.ContentLength
	if total <= cacheReadyBytes {
		detach(resp.Body)
		resp.Body.Close()
		e.fail(fmt.Errorf("音频过短或无 Content-Length (%d)", total))
		return
	}
	// 3) r63：落盘池选择 —— 小曲（≤80MB）与放得进内存盘的大曲都写 /dev/shm；
	//    大曲在内存盘放不下时才落磁盘大曲池；两者都不行才退回流式播放。
	if total > cacheHugeBytes {
		shmLimit := cm.shmBigMax
		if shmLimit <= 0 {
			shmLimit = cacheShmBigMax
		}
		useDisk := total > shmLimit
		if !useDisk && !cm.reserveShm(e, total) {
			useDisk = true
		}
		if useDisk {
			if cm.bigDir == "" {
				detach(resp.Body)
				resp.Body.Close()
				e.huge = true
				e.fail(fmt.Errorf("单曲 %.0fMB 超过 /dev/shm 缓存上限 %.0fMB 且无磁盘缓存池，走流式播放",
					float64(total)/1048576, float64(shmLimit)/1048576))
				return
			}
			if free := cacheDiskFreeBytes(cm.bigDir); free >= 0 && free < total+cacheBigReserve {
				detach(resp.Body)
				resp.Body.Close()
				e.huge = true
				e.fail(fmt.Errorf("磁盘余量不足（剩 %.0fMB，需要 %.0fMB），走流式播放",
					float64(free)/1048576, float64(total+cacheBigReserve)/1048576))
				return
			}
			p2 := filepath.Join(cm.bigDir, filepath.Base(e.path))
			dp2 := p2 + doneSuffix
			cm.mu.Lock()
			e.path, e.donePath, e.big, e.diskBig = p2, dp2, true, true
			cm.mu.Unlock()
		} else {
			cm.mu.Lock()
			e.big = true
			cm.mu.Unlock()
		}
	}
	f, err := os.OpenFile(e.path, os.O_CREATE|os.O_RDWR|os.O_TRUNC, 0644)
	if err != nil {
		detach(resp.Body)
		resp.Body.Close()
		e.fail(fmt.Errorf("创建缓存文件失败: %w", err))
		return
	}
	if err := f.Truncate(total); err != nil {
		detach(resp.Body)
		resp.Body.Close()
		f.Close()
		e.fail(fmt.Errorf("预分配缓存失败: %w", err))
		return
	}
	e.size = total
	e.total.Store(total)

	buf := make([]byte, 128<<10)
	var written int64
	attempts := 0
	var lastErr error
	cur := resp.Body
	for {
		if cur == nil {
			// r63：断流后按已写字节 Range 续传（含 5xx / 连接失败重试）。
			attempts++
			if attempts > cacheDownloadRetries {
				f.Close()
				e.fail(fmt.Errorf("下载中断于 %.1f/%.1fMB，续传 %d 次仍失败: %v",
					float64(written)/1048576, float64(total)/1048576, cacheDownloadRetries, lastErr))
				return
			}
			log.Printf("[cache] 下载中断于 %.1f/%.1fMB，第 %d/%d 次续传: %s (%v)",
				float64(written)/1048576, float64(total)/1048576, attempts, cacheDownloadRetries, s.Name, lastErr)
			backoff := attempts
			if backoff > 3 {
				backoff = 3
			}
			time.Sleep(time.Duration(backoff) * 700 * time.Millisecond)
			r2, err2 := cm.fetchRange(s.URL, written)
			if err2 != nil {
				lastErr = err2
				continue
			}
			switch r2.StatusCode {
			case http.StatusPartialContent:
				if !attach(r2.Body) {
					f.Close()
					e.fail(errors.New("下载已取消"))
					return
				}
				cur = r2.Body
				lastErr = nil
			case http.StatusOK:
				// 服务端忽略 Range：清空重下
				r2.Body.Close()
				if err := f.Truncate(total); err != nil {
					f.Close()
					e.fail(fmt.Errorf("预分配缓存失败: %w", err))
					return
				}
				written = 0
				e.prog.Store(0)
				resp0, err0 := fetch(s.URL)
				if err0 != nil || resp0.StatusCode < 200 || resp0.StatusCode >= 300 {
					if resp0 != nil {
						resp0.Body.Close()
					}
					lastErr = fmt.Errorf("重下失败: %v", err0)
					continue
				}
				if !attach(resp0.Body) {
					f.Close()
					e.fail(errors.New("下载已取消"))
					return
				}
				cur = resp0.Body
				lastErr = nil
			case http.StatusRequestedRangeNotSatisfiable:
				// Content-Length 虚高（上游声称长度大于实际）：按已写字节收尾
				r2.Body.Close()
				if written >= cacheReadyBytes {
					total = written
					goto finished
				}
				lastErr = fmt.Errorf("续传 HTTP 416")
			default:
				r2.Body.Close()
				lastErr = fmt.Errorf("续传 HTTP %d", r2.StatusCode)
			}
			continue
		}
		// 顺序读当前连接并写入文件（按 offset 写，续传不重写前面的数据）
		eof := false
		for {
			n, rerr := io.ReadFull(cur, buf)
			if n > 0 {
				if _, werr := f.WriteAt(buf[:n], written); werr != nil {
					detach(cur)
					cur.Close()
					f.Close()
					e.fail(fmt.Errorf("写缓存失败: %w", werr))
					return
				}
				written += int64(n)
				e.prog.Store(written)
			}
			if rerr != nil {
				if rerr == io.EOF || rerr == io.ErrUnexpectedEOF {
					eof = true
				} else {
					lastErr = rerr
				}
				break
			}
		}
		detach(cur)
		cur.Close()
		cur = nil
		if aborted() {
			f.Close()
			e.fail(errors.New("下载已取消"))
			return
		}
		if written >= total {
			break
		}
		if !eof && lastErr == nil {
			lastErr = io.ErrUnexpectedEOF
		}
		// 没读满 → 回到顶部走 Range 续传
	}

finished:
	if written < cacheReadyBytes {
		f.Close()
		e.fail(fmt.Errorf("音频内容不足 (%d bytes)", written))
		return
	}
	// 416 收尾时补齐实际大小，保证文件 Size == .done 记录
	if written != e.size {
		_ = f.Truncate(written)
	}
	f.Close()
	e.written = written
	e.size = written
	e.prog.Store(written)
	e.total.Store(written) // 上游给的 Content-Length 可能偏大，完成时以真实字节数为准
	// r16：写完成标记（内容为真实字节数），供重启后复用校验用。
	// 必须先写 .done 再 done()，保证 waitDone 返回后可安全复用磁盘文件。
	if err := os.WriteFile(e.donePath, []byte(strconv.FormatInt(written, 10)), 0644); err != nil {
		log.Printf("[cache] 写完成标记失败(不影响本次播放): %s (%v)", s.Name, err)
	}
	// r61：完成即刷新最后使用时间（大曲下载要几分钟，TTL 从下完那一刻算起）。
	cm.mu.Lock()
	e.lastUse = time.Now()
	cm.mu.Unlock()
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
		// r61/r63：磁盘大曲池 TTL 60 分钟；内存盘条目（含内存大曲）仍 10 分钟，
		// 别让一首 120MB+ 的大曲长期占着 /dev/shm 把内存挤爆。
		ttl := time.Duration(cacheTTLSeconds) * time.Second
		if e.diskBig {
			ttl = time.Duration(cacheBigTTLSecond) * time.Second
		}
		if now.Sub(e.lastUse) > ttl {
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

	// 3) r61：分池统计 —— /dev/shm 小曲池受 cacheMaxBytes（176MB）约束；
	//    磁盘大曲池受 cacheBigMaxBytes（512MB）与 cacheBigMaxFiles（2 首）约束；
	//    全部文件合计仍不超过 cacheMaxFiles（5 首）。失败的条目不占名额。
	var (
		cnt                int
		shmBytes, bigBytes int64
		bigCnt             int
	)
	for _, e := range cm.items {
		if e.failed() {
			continue
		}
		cnt++
		if e.diskBig {
			bigCnt++
			bigBytes += e.written
		} else {
			shmBytes += e.written
		}
	}
	overBudget := func() bool {
		return cnt > cacheMaxFiles || shmBytes > cacheMaxBytes ||
			bigBytes > cacheBigMaxBytes || bigCnt > cacheBigMaxFiles
	}
	// 4) 超限时从最旧的开始淘汰（保护当前曲 / 下一首）
	for _, kv := range list {
		if !overBudget() {
			break
		}
		if cm.isProtected(kv.k) {
			continue
		}
		e, ok := cm.items[kv.k]
		if !ok || e.failed() {
			continue
		}
		cnt--
		if e.diskBig {
			bigCnt--
			bigBytes -= e.written
		} else {
			shmBytes -= e.written
		}
		cm.removeLocked(kv.k, e)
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
//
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
			// r61：大曲不预取 —— 母带单首 150MB+，后台下载会在当前曲播放时抢带宽/写盘，
			// 还要下 2~3 分钟把整条预取链堵住。等响应头判出大小后立即中止并清掉条目，
			// 真轮到它时再走「渐进缓存」（Play 里不等整首）。
			cm.waitTotal(e, 4*time.Second)
			if !e.complete() && e.total.Load() > cacheHugeBytes {
				// r63：探测期间用户已经点了这首歌（它成了当前播放曲），不能中止/删除，
				// 交给 Play 的渐进缓存继续下 —— 否则刚起播几秒文件就被预取线程删掉，
				// 播放只剩代理流，表现就是大曲「没声音」。
				cm.mu.Lock()
				isCur := cm.protectKey == key
				if isCur {
					cm.mu.Unlock()
					time.Sleep(prefetchGap)
					continue
				}
				e.abort()
				cm.mu.Unlock()
				select {
				case <-e.failCh:
				case <-time.After(2 * time.Second):
				}
				cm.mu.Lock()
				if cur, ok := cm.items[key]; ok && cur == e {
					cm.removeLocked(key, cur)
				}
				cm.mu.Unlock()
				time.Sleep(prefetchGap)
				continue
			}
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

// waitTotal 等下载线程拿到响应头（total>0）或失败，最多 timeout。
// r61：Play 用它判断是不是大曲（>cacheHugeBytes）；prefetch 用它跳过母带预取。
func (cm *cacheManager) waitTotal(e *cacheEntry, timeout time.Duration) {
	deadline := time.Now().Add(timeout)
	for {
		if e.total.Load() > 0 || e.failed() {
			return
		}
		left := time.Until(deadline)
		if left <= 0 {
			return
		}
		if left > 25*time.Millisecond {
			left = 25 * time.Millisecond
		}
		select {
		case <-e.doneCh:
			return
		case <-e.failCh:
			return
		case <-time.After(left):
		}
	}
}

// abortSong 中止该曲正在进行的未完成缓存下载（切歌/停止时调用，r61）。
// 只对未完成的条目动手，避免刚切走的大曲在后台继续拉 100MB+ 抢带宽。
func (cm *cacheManager) abortSong(s Song) {
	if cm == nil || (s.ID == "" && s.Name == "") {
		return
	}
	key := songCacheKey(s)
	cm.mu.Lock()
	e := cm.items[key]
	cm.mu.Unlock()
	if e != nil && !e.complete() && !e.failed() {
		e.abort()
	}
}

// entryFor 返回该曲对应的可用缓存条目（r61）：渐进缓存播放时 handleStream
// 据它直接从本地缓存文件读，不再发起第二次上游请求。
func (cm *cacheManager) entryFor(s Song) *cacheEntry {
	if cm == nil {
		return nil
	}
	key := songCacheKey(s)
	cm.mu.Lock()
	e := cm.items[key]
	cm.mu.Unlock()
	if e == nil || e.failed() || e.total.Load() <= 0 {
		return nil
	}
	return e
}

// completeEntryFor 返回已经完整落盘的缓存条目（不触发下载）。
// r62：队列里下一首的解析链接可能已过期，但只要整首文件还在缓存池里，
// 就不该再去等浏览器/网络重新取链 —— 直接读本地 file:// 起播。
func (cm *cacheManager) completeEntryFor(s Song) *cacheEntry {
	if cm == nil {
		return nil
	}
	key := songCacheKey(s)
	cm.mu.Lock()
	e := cm.items[key]
	cm.mu.Unlock()
	if e == nil || !e.complete() {
		return nil
	}
	// 与 prepare 相同的 r28 复核：文件可能被外部删掉或改短，别把不存在的路径
	// 交给播放器（表现是显示播放中但没声音）。
	if st, err := os.Stat(e.path); err != nil || st.Size() != e.size {
		cm.mu.Lock()
		if cur, ok := cm.items[key]; ok && cur == e {
			delete(cm.items, key)
		}
		cm.mu.Unlock()
		return nil
	}
	return e
}

// nextPlayableCached 判断下一首是否已有完整缓存，可跳过取链直接本地起播。
func (p *Player) nextPlayableCached(s Song) bool {
	return p.cache != nil && p.cache.completeEntryFor(s) != nil
}

// serveEntry 从正在下载（或已完成）的缓存文件给 GStreamer 提供 HTTP 流，
// 支持单段 Range（本地播放器 seek 时会带）。返回 false 表示无法服务（尚未
// 拿到总长等），调用方走原来的上游代理。
//
// 数据流：download 线程顺序写文件（每 128KB 更新 prog），这里按 offset 用
// ReadAt 读已经落盘的区间；还没写到就等（25ms 轮询），写完即发。
// r61：这样点母带后不用等整首下完就能出声，同时只占一份上游带宽。
func (cm *cacheManager) serveEntry(w http.ResponseWriter, r *http.Request, e *cacheEntry) bool {
	if e.failed() {
		return false
	}
	total := e.total.Load()
	if total <= 0 {
		return false
	}
	// total.Store 之前的 path/big 写对这里有 happens-before（atomic）。
	path := e.path
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	defer f.Close()

	start, end := int64(0), total-1
	status := http.StatusOK
	if rng := r.Header.Get("Range"); rng != "" {
		st, en, ok, bad := parseByteRange(rng, total)
		if bad {
			w.Header().Set("Content-Range", "bytes */"+strconv.FormatInt(total, 10))
			http.Error(w, "range not satisfiable", http.StatusRequestedRangeNotSatisfiable)
			return true
		}
		if ok {
			start, end, status = st, en, http.StatusPartialContent
		}
	}
	length := end - start + 1
	if length <= 0 {
		return false
	}
	h := w.Header()
	h.Set("Content-Type", "application/octet-stream")
	h.Set("Accept-Ranges", "bytes")
	h.Set("Content-Length", strconv.FormatInt(length, 10))
	if status == http.StatusPartialContent {
		h.Set("Content-Range", "bytes "+strconv.FormatInt(start, 10)+"-"+
			strconv.FormatInt(end, 10)+"/"+strconv.FormatInt(total, 10))
	}
	if r.Method == http.MethodHead {
		w.WriteHeader(status)
		return true
	}
	w.WriteHeader(status)
	flusher, _ := w.(http.Flusher)
	ctx := r.Context()
	buf := make([]byte, 128<<10)
	off := start
	for off <= end {
		avail := e.prog.Load()
		if avail > off {
			n := end - off + 1
			if n > int64(len(buf)) {
				n = int64(len(buf))
			}
			if avail-off < n {
				n = avail - off
			}
			nr, rerr := f.ReadAt(buf[:n], off)
			if nr > 0 {
				if _, werr := w.Write(buf[:nr]); werr != nil {
					return true
				}
				off += int64(nr)
				if flusher != nil {
					flusher.Flush()
				}
			}
			if nr == 0 && rerr != nil {
				return true
			}
			if nr == 0 && rerr == nil {
				return true
			}
			continue
		}
		if e.failed() {
			return true
		}
		if e.complete() {
			// 下载已结束（本曲真实字节数可能少于响应头声明的长度）
			if e.prog.Load() <= off {
				return true
			}
			continue
		}
		select {
		case <-ctx.Done():
			return true
		case <-time.After(25 * time.Millisecond):
		}
	}
	return true
}

// parseByteRange 解析单段 HTTP Range 头（bytes=S-E / bytes=S- / bytes=-N）。
// 返回闭区间 [start,end]。多段/非法格式按「忽略 Range 返回整段」（ok=false）；
// 起点越界返回 bad=true（应回 416）。
func parseByteRange(v string, total int64) (start, end int64, ok, bad bool) {
	if total <= 0 || !strings.HasPrefix(v, "bytes=") {
		return 0, 0, false, false
	}
	spec := strings.TrimSpace(strings.TrimPrefix(v, "bytes="))
	if strings.Contains(spec, ",") {
		return 0, 0, false, false
	}
	dash := strings.IndexByte(spec, '-')
	if dash < 0 {
		return 0, 0, false, false
	}
	left := strings.TrimSpace(spec[:dash])
	right := strings.TrimSpace(spec[dash+1:])
	if left == "" {
		n, err := strconv.ParseInt(right, 10, 64)
		if err != nil || n <= 0 {
			return 0, 0, false, false
		}
		if n > total {
			n = total
		}
		return total - n, total - 1, true, false
	}
	s, err := strconv.ParseInt(left, 10, 64)
	if err != nil || s < 0 {
		return 0, 0, false, false
	}
	if s >= total {
		return 0, 0, false, true
	}
	e := total - 1
	if right != "" {
		e2, err := strconv.ParseInt(right, 10, 64)
		if err != nil || e2 < s {
			return 0, 0, false, false
		}
		if e2 < e {
			e = e2
		}
	}
	return s, e, true, false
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
