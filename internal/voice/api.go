package voice

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// API 是 akucenter 本机控制面的薄封装。语音能做的每件事都必须先在这里
// 有一个明确的方法，tools.go 只做「文本 → 方法」的映射，不直接拼 HTTP。
type API struct {
	Base string
	c    *http.Client

	mu         sync.Mutex
	volMax     int
	lastSear   []Song
	lastSearAt time.Time

	// OnPlay 在真正起播后回调一次，语音客户端用它标记「这段队列归我管」。
	OnPlay func()
}

type Song struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	Singer   string `json:"singer"`
	Album    string `json:"album"`
	Source   string `json:"source"`
	Quality  string `json:"quality"`
	Pic      string `json:"pic"`
	Lyric    string `json:"lyric"`
	URL      string `json:"url"`
	Duration int    `json:"duration"`
}

type musicState struct {
	Active   bool    `json:"active"`
	Playing  bool    `json:"playing"`
	Paused   bool    `json:"paused"`
	Status   string  `json:"status"`
	Song     *Song   `json:"song"`
	Queue    []Song  `json:"queue"`
	Index    int     `json:"index"`
	Elapsed  float64 `json:"elapsed"`
	AutoNext bool    `json:"auto_next"`
}

func NewAPI(base string) *API {
	return &API{
		Base:   strings.TrimRight(base, "/"),
		c:      &http.Client{Timeout: 8 * time.Second},
		volMax: 63,
	}
}

func (a *API) do(method, path string, body any) ([]byte, error) {
	var rdr io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return nil, err
		}
		rdr = bytes.NewReader(b)
	}
	req, err := http.NewRequest(method, a.Base+path, rdr)
	if err != nil {
		return nil, err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := a.c.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode >= 400 {
		return data, fmt.Errorf("%s %s -> %d %s", method, path, resp.StatusCode,
			strings.TrimSpace(string(data)))
	}
	return data, nil
}

// ChatClosed 通知屏幕这一场会话已经结束（seq 用来丢弃迟到的旧通知）。
// 屏幕有 500ms 轮询兜底，但退出这一下用户盯着看 —— 推送能把差值
// 从「半秒」压到「几十毫秒」，声音和画面同一拍收。
func (a *API) ChatClosed(reason string, seq int) {
	if a.Base == "" {
		return
	}
	go func() {
		if _, err := a.do("POST", "/api/chat/closed", map[string]any{
			"reason": reason, "seq": seq,
		}); err != nil {
			// 推送失败不要紧：轮询下一拍会跟上
			log.Printf("[voice] 会话结束通知失败: %v", err)
		}
	}()
}

func (a *API) getJSON(path string, out any) error {
	data, err := a.do(http.MethodGet, path, nil)
	if err != nil {
		return err
	}
	return json.Unmarshal(data, out)
}

func (a *API) postJSON(path string, body, out any) error {
	data, err := a.do(http.MethodPost, path, body)
	if err != nil {
		return err
	}
	if out == nil {
		return nil
	}
	return json.Unmarshal(data, out)
}

// ---- 音量 ----
// /api/volume 的 GET 直接返回一个数字（不是对象），最大档位在 /api/state
// 的 sys.VolumeMax 里。两条都要读，音量口径才对得上。
func (a *API) Volume() (int, int) {
	var raw json.RawMessage
	if err := a.getJSON("/api/volume", &raw); err != nil {
		return 0, a.volMax
	}
	cur := 0
	var n int
	if json.Unmarshal(raw, &n) == nil {
		cur = n
	} else {
		var o struct {
			Volume int `json:"volume"`
			Max    int `json:"max"`
		}
		if json.Unmarshal(raw, &o) == nil {
			cur = o.Volume
			if o.Max > 0 {
				a.mu.Lock()
				a.volMax = o.Max
				a.mu.Unlock()
			}
		}
	}
	a.mu.Lock()
	max := a.volMax
	a.mu.Unlock()
	if max <= 0 {
		max = 63
	}
	return cur, max
}

func (a *API) SetVolume(n int) error {
	_, max := a.Volume()
	if max <= 0 {
		max = a.volMax
	}
	if n < 0 {
		n = 0
	}
	if n > max {
		n = max
	}
	return a.postJSON("/api/volume", map[string]int{"volume": n}, nil)
}

// VolumeStep 按比例调整，档位用 0~max 的百分比表示。
func (a *API) VolumeStep(delta int) (int, int, error) {
	cur, max := a.Volume()
	n := cur + delta
	if n < 0 {
		n = 0
	}
	if n > max {
		n = max
	}
	return n, max, a.SetVolume(n)
}

// ---- 屏幕 ----
func (a *API) SetBrightness(n int) error {
	return a.postJSON("/api/brightness", map[string]int{"brightness": n}, nil)
}

func (a *API) SetPage(p string) error {
	return a.postJSON("/api/page", map[string]string{"page": p}, nil)
}

// ---- 音乐 ----
func (a *API) MusicStatus() musicState {
	var st musicState
	_ = a.getJSON("/api/music/status", &st)
	return st
}

func (a *API) Search(name string) ([]Song, error) {
	var r struct {
		OK    bool   `json:"ok"`
		List  []Song `json:"list"`
		Error string `json:"error"`
	}
	q := "/api/music/search?limit=8&name=" + urlQuery(name)
	if err := a.getJSON(q, &r); err != nil {
		return nil, err
	}
	if len(r.List) == 0 {
		if r.Error != "" {
			return nil, fmt.Errorf("%s", r.Error)
		}
		return nil, fmt.Errorf("没搜到「%s」", name)
	}
	a.mu.Lock()
	a.lastSear = r.List
	a.lastSearAt = time.Now()
	a.mu.Unlock()
	return r.List, nil
}

// ResolveWithin 给取链加一个硬上限。语音点歌在「说话的人等着」这条路径上，
// 不能为了预检让用户干等 20 秒（实测多源探测经常跑满）。
// 超时后请求本身会自己结束，这里只负责不再阻塞调用方。
func (a *API) ResolveWithin(s Song, d time.Duration) (Song, error) {
	type res struct {
		s   Song
		err error
	}
	ch := make(chan res, 1)
	go func() {
		rs, err := a.Resolve(s)
		ch <- res{rs, err}
	}()
	select {
	case r := <-ch:
		return r.s, r.err
	case <-time.After(d):
		return Song{}, fmt.Errorf("取链超过 %s", d)
	}
}

func (a *API) PlaySong(s Song, queue []Song, index int, once bool) error {
	// once=true 让播放器「这一首放完就停」：语音点歌把整个搜索结果
	// 塞进队列只是为了取链失败时能换候选，不是要连播下去。
	// r50：顺手把同名的重复候选压掉 —— 搜一首歌常带回 3 个同名版本，
	// 落盘的播放列表里就堆成「晴天 / 晴天 / 晴天(原唱)」，按下一首还是它。
	if once && len(queue) > 1 {
		queue, index = compactVoiceQueue(s, queue, index)
	}
	return a.postJSON("/api/music/play", map[string]any{
		"song": s, "queue": queue, "index": index, "single": once,
	}, nil)
}

// songKey 抹掉括号里的版本标记（「晴天 (原唱 周杰伦)」→「晴天」）。
func songKey(name string) string {
	n := strings.TrimSpace(name)
	if i := strings.IndexAny(n, "(（[【"); i > 0 {
		n = strings.TrimSpace(n[:i])
	}
	return strings.ToLower(n)
}

// compactVoiceQueue 只保留当前这首的同名副本中的一个，其它不同歌名的
// 候选照旧留着；index 始终指回真正要播的那一首，界面高亮不会错位。
func compactVoiceQueue(s Song, in []Song, index int) ([]Song, int) {
	key := songKey(s.Name)
	out := make([]Song, 0, len(in))
	idx, found := 0, false
	for i, q := range in {
		isCur := q.ID == s.ID && q.Name == s.Name
		if k := songKey(q.Name); k != "" && k == key && !isCur {
			continue
		}
		if i == index {
			idx, found = len(out), true
		}
		out = append(out, q)
	}
	if !found || idx >= len(out) {
		out = append([]Song{s}, out...)
		idx = 0
	}
	return out, idx
}

// Resolve 取真实播放地址。搜索结果里的 url 永远是空的 —— 必须先让
// 音源把 musicUrl 解出来，否则 /api/music/play 会直接拒绝
// （「缺少播放链接：请先让自定义音源解析 musicUrl」）。
func (a *API) Resolve(s Song) (Song, error) {
	q := fmt.Sprintf("/api/music/resolve?id=%s&name=%s&singer=%s&source=%s&quality=%s&duration=%d",
		urlQuery(s.ID), urlQuery(s.Name), urlQuery(s.Singer), urlQuery(s.Source),
		urlQuery(s.Quality), s.Duration)
	var r struct {
		OK      bool   `json:"ok"`
		URL     string `json:"url"`
		Lyric   string `json:"lyric"`
		Error   string `json:"error"`
		Quality string `json:"quality"`
	}
	// 多源并发探测，最慢的一路要十几秒
	old := a.c.Timeout
	a.c.Timeout = 20 * time.Second
	defer func() { a.c.Timeout = old }()
	if err := a.getJSON(q, &r); err != nil {
		return Song{}, err
	}
	if !r.OK || r.URL == "" {
		if r.Error == "" {
			r.Error = "没有取到播放地址"
		}
		return Song{}, fmt.Errorf("%s", r.Error)
	}
	s.URL = r.URL
	if r.Lyric != "" {
		s.Lyric = r.Lyric
	}
	if r.Quality != "" {
		s.Quality = r.Quality
	}
	return s, nil
}

// PlayByName 搜第一首并播；队列用搜索结果，方便接着往下听。
//
// 用户口语里常带「的」和歌手名（「周杰伦的晴天」），聚合搜索对这种长串
// 命中率很差。先按原样搜，失败再拆成「歌手 + 歌名」和「只留歌名」两档。
func (a *API) PlayByName(name string) (Song, error) {
	list, err := a.Search(name)
	if err != nil {
		alt := strings.ReplaceAll(name, "的", " ")
		if alt != name {
			list, err = a.Search(alt)
		}
	}
	if err != nil {
		parts := strings.Fields(strings.ReplaceAll(name, "的", " "))
		if len(parts) > 1 {
			list, err = a.Search(parts[len(parts)-1])
		}
	}
	if err != nil {
		return Song{}, err
	}
	list = rankCandidates(name, list)
	return a.PlayResolved(list[0], list, 0, true)
}

// rankCandidates 按「查询词里提到的歌手/歌名」给候选打分重排。
// 不排的话「周杰伦的晴天」会命中《晴天 (原唱 周杰伦)》这种翻唱
// （歌手是 RyaVocal），用户一听就知道不是原唱。
func rankCandidates(query string, list []Song) []Song {
	q := strings.ReplaceAll(query, " ", "")
	if q == "" || len(list) < 2 {
		return list
	}
	score := func(s Song) int {
		n := 0
		name := strings.ReplaceAll(s.Name, " ", "")
		singer := strings.ReplaceAll(s.Singer, " ", "")
		if singer != "" && strings.Contains(q, singer) {
			n += 4
		}
		if name != "" && strings.Contains(q, name) {
			n += 3
		}
		// 「原唱 周杰伦」这种标题其实是别人翻的，压在真原唱后面
		for _, bad := range []string{"翻唱", "原唱", "cover", "Cover", "COVER"} {
			if strings.Contains(s.Name, bad) {
				n -= 3
				break
			}
		}
		return n
	}
	type scored struct {
		s Song
		v int
	}
	arr := make([]scored, len(list))
	for i, s := range list {
		arr[i] = scored{s, score(s)}
	}
	sort.SliceStable(arr, func(i, j int) bool { return arr[i].v > arr[j].v })
	out := make([]Song, len(arr))
	for i := range arr {
		out[i] = arr[i].s
	}
	return out
}

// RememberSearch 记下最近一次搜索结果。MCP 那边常是「先 search 再按序号
// play」，模型会把 index 传回来，所以这张表要留着。
func (a *API) RememberSearch(list []Song) {
	a.mu.Lock()
	a.lastSear = list
	a.lastSearAt = time.Now()
	a.mu.Unlock()
}

// RecentSearch 返回最近一次搜索的候选与时间（r48）。
//
// 为什么要时间戳：候选是给「原版的」「第二首」这种确认语用的。
// 半小时前搜过的列表如果还留着，用户随口一句「就这个」就会放出一首
// 完全不相干的歌 —— 那比不响应更糟。
func (a *API) RecentSearch() ([]Song, time.Time) {
	a.mu.Lock()
	list, at := a.lastSear, a.lastSearAt
	a.mu.Unlock()
	if len(list) == 0 {
		return nil, time.Time{}
	}
	out := make([]Song, len(list))
	copy(out, list)
	return out, at
}

// PlayByIndex 播上一次搜索结果里的第 i 条（从 1 开始）。
func (a *API) PlayByIndex(i int) (Song, error) {
	a.mu.Lock()
	list := a.lastSear
	a.mu.Unlock()
	if i < 1 || i > len(list) {
		return Song{}, fmt.Errorf("序号 %d 超出范围（上一次搜索只有 %d 条）", i, len(list))
	}
	return a.PlayResolved(list[i-1], list, i-1, true)
}

// PlayResolved 先解析地址再播。
//
// 搜索结果第一名经常是「晴天 (Live)」这种无源版本，直接播会报
// 「网易没有同一版本」。所以解析失败时沿队列往后试几首同名候选，
// 拿到能用的就播它 —— 语音点歌没人会再点第二次。
func (a *API) PlayResolved(s Song, queue []Song, idx int, once bool) (Song, error) {
	order := []int{idx}
	for i := 0; i < len(queue) && len(order) < 4; i++ {
		if i != idx {
			order = append(order, i)
		}
	}
	var lastErr error
	for _, i := range order {
		cand := s
		if i != idx && i < len(queue) {
			cand = queue[i]
		}
		got, err := a.Resolve(cand)
		if err != nil {
			lastErr = err
			continue
		}
		if queue != nil && i >= 0 && i < len(queue) {
			queue[i] = got
		}
		if err := a.PlaySong(got, queue, i, once); err != nil {
			lastErr = err
			continue
		}
		if a.OnPlay != nil {
			a.OnPlay()
		}
		return got, nil
	}
	if lastErr == nil {
		lastErr = fmt.Errorf("没有可用的播放地址")
	}
	return Song{}, lastErr
}

func (a *API) MusicPause() error { return a.postJSON("/api/music/pause", nil, nil) }
func (a *API) MusicStop() error  { return a.postJSON("/api/music/stop", nil, nil) }

// MusicNext 走「读状态 → 播下一首」。没有独立的 next 接口，
// 队列里没有下一首时就从头开始。
func (a *API) MusicNext(prev bool) (Song, error) {
	st := a.MusicStatus()
	if len(st.Queue) == 0 {
		return Song{}, fmt.Errorf("队列是空的")
	}
	idx := st.Index + 1
	if prev {
		idx = st.Index - 1
	}
	if idx < 0 {
		idx = len(st.Queue) - 1
	}
	if idx >= len(st.Queue) {
		idx = 0
	}
	s := st.Queue[idx]
	// 语音切的每一首同样按单曲放 —— 「下一首」是切歌，不是开一场连播。
	return a.PlayResolved(s, st.Queue, idx, true)
}

// ---- 电台 ----
type Station struct {
	Name string `json:"name"`
	URL  string `json:"url"`
}

func (a *API) RadioList() ([]Station, error) {
	var r struct {
		List        []Station `json:"list"`
		StationList []Station `json:"stations"`
	}
	if err := a.getJSON("/api/fm/list", &r); err != nil {
		return nil, err
	}
	if len(r.List) > 0 {
		return r.List, nil
	}
	return r.StationList, nil
}

func (a *API) RadioPlay(name, u string) error {
	return a.postJSON("/api/fm/play", map[string]string{"name": name, "url": u}, nil)
}

func (a *API) RadioStop() error { return a.postJSON("/api/fm/stop", nil, nil) }

// RadioOpen 打开电台：给了台名就在列表里找，没给就播第一个。
func (a *API) RadioOpen(name string) (Station, error) {
	list, err := a.RadioList()
	if err != nil {
		return Station{}, err
	}
	if len(list) == 0 {
		return Station{}, fmt.Errorf("电台列表为空")
	}
	if name == "" {
		if err := a.RadioPlay(list[0].Name, list[0].URL); err != nil {
			return Station{}, err
		}
		return list[0], nil
	}
	for _, s := range list {
		if strings.Contains(s.Name, name) || strings.Contains(name, s.Name) {
			if err := a.RadioPlay(s.Name, s.URL); err != nil {
				return Station{}, err
			}
			return s, nil
		}
	}
	return Station{}, fmt.Errorf("没找到电台「%s」", name)
}

// ---- 宠物 ----
func (a *API) PetInteract(action string) error {
	if action == "" {
		action = "pet"
	}
	return a.postJSON("/api/pet/interact", map[string]string{"action": action}, nil)
}

// ---- 状态 ----
// /api/state 里没有 disk 与温度：磁盘在 /api/diskusage，音量在 sys.Volume。
type StateInfo struct {
	Page       string
	Brightness int
	Volume     int
	VolumeMax  int
	DiskUsed   string
	DiskTotal  string
	DiskPct    int
	CPU        float64
	MemMB      float64
	MemTotalMB float64
	Uptime     string
	WeatherTxt string
	City       string
	Temp       float64
}

func (a *API) State() StateInfo {
	raw := map[string]any{}
	_ = a.getJSON("/api/state", &raw)
	si := StateInfo{Page: str(raw["page"]), Brightness: num(raw["brightness"])}
	if sys, ok := raw["sys"].(map[string]any); ok {
		si.Volume = num(sys["Volume"])
		si.VolumeMax = num(sys["VolumeMax"])
		if si.VolumeMax > 0 {
			a.mu.Lock()
			a.volMax = si.VolumeMax
			a.mu.Unlock()
		}
		if ld, ok := sys["load"].(map[string]any); ok {
			si.CPU = numf(ld["cpu_percent"])
			si.MemMB = numf(ld["mem_used_mb"])
			si.MemTotalMB = numf(ld["mem_total_mb"])
		}
	}
	if v, ok := raw["uptime_s"].(float64); ok && v > 0 {
		si.Uptime = fmtDuration(int(v))
	}
	if wx, ok := raw["weather"].(map[string]any); ok {
		si.WeatherTxt = str(wx["text"])
		si.City = str(wx["city"])
		si.Temp = numf(wx["temp"])
	}
	var disk struct {
		Total string `json:"total"`
		Used  string `json:"used"`
		Pct   string `json:"percentage"`
	}
	if err := a.getJSON("/api/diskusage", &disk); err == nil {
		si.DiskTotal, si.DiskUsed = disk.Total, disk.Used
		si.DiskPct = num(disk.Pct)
	}
	return si
}

func fmtDuration(sec int) string {
	d := sec / 86400
	h := (sec % 86400) / 3600
	m := (sec % 3600) / 60
	switch {
	case d > 0:
		return fmt.Sprintf("%d天%d小时", d, h)
	case h > 0:
		return fmt.Sprintf("%d小时%d分", h, m)
	default:
		return fmt.Sprintf("%d分钟", m)
	}
}

func str(v any) string {
	switch x := v.(type) {
	case string:
		return x
	case nil:
		return ""
	default:
		return fmt.Sprint(x)
	}
}

func num(v any) int {
	switch x := v.(type) {
	case float64:
		return int(x)
	case int:
		return x
	case string:
		n, _ := strconv.Atoi(x)
		return n
	}
	return 0
}

func numf(v any) float64 {
	switch x := v.(type) {
	case float64:
		return x
	case int:
		return float64(x)
	}
	return 0
}

func urlQuery(s string) string {
	// 只需要处理中文与空格：用 QueryEscape 之外的最小实现，避免引入 net/url 的重复编码
	var b strings.Builder
	for _, r := range s {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9',
			r == '-', r == '_', r == '.', r == '~':
			b.WriteRune(r)
		default:
			for _, by := range []byte(string(r)) {
				fmt.Fprintf(&b, "%%%02X", by)
			}
		}
	}
	return b.String()
}
