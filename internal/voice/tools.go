package voice

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

// Outcome 是一次语音指令的执行结果。
//
// 为什么要 After：TTS 播放和音乐播放抢同一张声卡（sun4i-codec 单卡，
// playback 独占），所以「放一首歌」不能立刻起播 —— 否则 TTS 没声。
// 立即生效的（音量、亮度、切页、查询）放 now；出声的放 After，
// 由 client 在 tts stop 之后再跑。
type Outcome struct {
	Say   string
	After func()
	// Hint 只上屏幕、不出声的提示。本地没有 TTS，「没听清歌名」这种话
	// 只能写到聊天页的「小智」那一行，硬交回云端反而会被念成
	// 「% self.music.search...」（云端有工具定义、两端不互通）。
	Hint string
	// LocalOnly 表示「这件事本地曲库/本地控制比云端强，别再让云端回答」。
	// 云端那套音乐搜索的库很小，点老歌经常回「没有这首歌」，还会把
	// % search_music... 这种工具名直接念出来（实测屠洪刚、林子祥都中招），
	// 和屏幕上已经开播的曲子自相矛盾。
	LocalOnly bool
}

// Tools 把识别文本映射成 akucenter 的动作。
type Tools struct {
	api *API

	mu      sync.Mutex
	prevVol int
	muted   bool

	// 断句续接：ASR 常把一句话切成两段。真机实录 ——
	//   12:18:47 识别: 还好还好，那么放一首比较。
	//   12:18:53 识别: 还庆祝一下王者打胜利了。
	// 前一段只剩「放一首比较」，拿「比较」当歌名就放出莫名其妙的歌。
	// 这里把不合格的片段存下来，下一段到了拼回去再试一次。
	pending   string
	pendingAt time.Time

	// searchFn 是测试注入点：默认走 api.Search。点歌现在「先搜再决定要不要
	// 接管」，用例里不能真联网，所以留一个替换口。
	searchFn func(string) ([]Song, bool)
}

func NewTools(api *API) *Tools { return &Tools{api: api} }

// IsMuted 报告用户是否明确对小智说过「静音」。M23-r49 的会话音量守卫
// 要尊重这个状态，不能把用户主动静音顶回来。
func (t *Tools) IsMuted() bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.muted
}

var rePunct = regexp.MustCompile(`[，。！？、,.!?；;：:\s]+`)

// pureNoise 是「纯填充/纯名词」残片。它们会被 songCheck 判成 half，
// 但**不能进续接缓冲** —— 「比较」还可能是被切断的半句（「放一首比较」），
// 「歌」「播放」则只是动词名词残渣；把它们存起来，下一句就会被拼成
// 「歌听歌」这种不存在的歌名（实测真点了这首）。
var pureNoise = map[string]bool{
	"歌": true, "歌曲": true, "音乐": true, "曲子": true, "首歌": true,
	"一首": true, "一首歌": true, "播放": true, "播放播放": true,
	"放": true, "放播放": true, "来": true, "听": true, "点": true,
	"点歌": true, "放歌": true, "听歌": true,
}
var reNumber = regexp.MustCompile(`\d+`)
var reSong = regexp.MustCompile(`(?:播放|放一首|放一首歌|来一首|来一首歌|我想听|想听|听一下|放)\s*(.+?)(?:这首歌|吧|好吗|可以吗|谢谢)?$`)
var reStation = regexp.MustCompile(`(?:打开|播放|收听|听)\s*(.+?)(?:电台|广播|频道)?$`)

// songName 把「一首周杰伦的晴天」这种口语收拾成可搜索的关键词。
// 本地曲库是按关键词搜的，多带「一首」「的歌」会把结果带偏（搜不到）。
func songName(s string) string {
	s = strings.TrimSpace(s)
	// 循环剥：ASR 偶尔会把动词重复一遍（「播放播放周杰伦的晴天」），
	// 不剥干净就会拿「播放周杰伦的晴天」去搜，搜出《当我穿进周杰伦的晴天》
	// 这种名字相近的翻唱，而不是正主。
	for {
		cut := false
		for _, p := range []string{"播放", "来一首", "一首歌", "一首", "首"} {
			if strings.HasPrefix(s, p) && len([]rune(s)) > len([]rune(p)) {
				s = strings.TrimSpace(s[len(p):])
				cut = true
				break
			}
		}
		if !cut {
			break
		}
	}
	for _, p := range []string{"的歌曲", "的歌", "歌曲"} {
		if strings.HasSuffix(s, p) {
			s = strings.TrimSpace(strings.TrimSuffix(s, p))
			break
		}
	}
	// 尾巴上的动作短语：「放首稻香来庆祝一下」。不剥就会拿整句去搜。
	for _, p := range []string{"来庆祝一下", "庆祝一下", "来庆祝", "庆祝",
		"助个兴", "助兴", "来听听", "听听", "听一下", "来一段", "一段"} {
		if strings.HasSuffix(s, p) && utf8.RuneCountInString(s) > utf8.RuneCountInString(p) {
			s = strings.TrimSpace(strings.TrimSuffix(s, p))
			// 剥完可能又露出「的歌」，再走一遍
			for _, q := range []string{"的歌曲", "的歌", "歌曲"} {
				if strings.HasSuffix(s, q) {
					s = strings.TrimSpace(strings.TrimSuffix(s, q))
					break
				}
			}
			break
		}
	}
	return strings.TrimSpace(s)
}

// songNotName 是「看着像歌名、其实根本不是」的整词。
// ASR 断句后留下的半句、口语填充词都在这里。
var songNotName = map[string]bool{
	"比较": true, "有点": true, "稍微": true, "那个": true, "这个": true,
	"什么": true, "哪个": true, "一个": true, "一下": true, "一点": true,
	"好听": true, "别的": true, "其他": true, "随便": true, "都行": true,
	"歌曲": true, "音乐": true, "的歌": true, "首歌": true, "首": true,
	"一首": true, "的歌来": true, "歌": true,
	// r42：动词残渣。假麦克风循环播放时识别出「放播放。」，songName 剥不干净
	// （剥完还是「播放」两个字），就直接拿「播放」去搜曲库了。
	"播放": true, "放": true, "来": true, "听": true, "点": true,
	"点歌": true, "放歌": true, "来一首歌": true, "听歌": true,
	"播放播放": true, "放播放": true,
}

// styleSongSet 是「按风格/场景点歌」的本地歌单。
//
// 曲库是按歌名/歌手搜的，搜「游戏」「激情」只会返回随机结果（实测搜「欢快」
// 出来《猪猪侠》）。但用户真的会这么说 ——「放首打游戏听的音乐」「来点战斗气息的」。
// 与其拒绝、或者交给云端编一句「正在播放《战斗-激昂》」（本地根本没播），
// 不如给每种场景预置几首，命中就按顺序试，第一首拿不到链接就换下一首。
type styleSongSet struct {
	name  string
	words []string
	songs []string
}

var styleSets = []styleSongSet{
	{"游戏", []string{"打游戏", "游戏", "王者", "吃鸡", "开黑", "上分", "打团", "电竞", "战斗", "热血", "高燃", "燃"},
		[]string{"孤勇者", "Legends Never Die", "The Phoenix", "Natural", "Victory", "Believer"}},
	{"激情", []string{"激情", "劲爆", "嗨", "动感", "带劲", "气势", "史诗"},
		[]string{"海阔天空", "We Will Rock You", "Believer", "Numb", "追梦赤子心"}},
	{"摇滚", []string{"摇滚"},
		[]string{"海阔天空", "无地自容", "Don't Break My Heart", "光辉岁月", "Hotel California"}},
	{"抒情", []string{"抒情", "伤感", "安静", "想念", "失恋"},
		[]string{"晴天", "后来", "演员", "红豆", "说散就散", "慢慢喜欢你"}},
	{"治愈", []string{"治愈", "舒缓", "放松", "轻音乐", "钢琴"},
		[]string{"River Flows in You", "Kiss The Rain", "菊次郎的夏天", "稻香", "平凡之路"}},
	{"欢快", []string{"欢快", "轻快", "开心", "愉快"},
		[]string{"小苹果", "Good Time", "Happy", "学猫叫", "日不落"}},
	{"古风", []string{"古风", "中国风"},
		[]string{"青花瓷", "东风破", "菊花台", "发如雪", "兰亭序"}},
	{"说唱", []string{"说唱", "rap", "嘻哈"},
		[]string{"野狼disco", "中国话", "双截棍", "大碗宽面"}},
	{"电音", []string{"电音", "dj", "DJ", "蹦迪"},
		[]string{"Faded", "Alone", "Wake Me Up", "Animals"}},
}

// styleSongs 找出这段文字对应的场景歌单。没有就返回 nil。
func styleSongs(text string) []string {
	for _, s := range styleSets {
		for _, w := range s.words {
			if strings.Contains(text, w) {
				return s.songs
			}
		}
	}
	return nil
}

// search 搜歌名并排序。found=false 表示曲库真没有。
func (t *Tools) search(name string) ([]Song, bool) {
	if t.searchFn != nil {
		return t.searchFn(name)
	}
	list, err := t.api.Search(name)
	if err != nil || len(list) == 0 {
		return nil, false
	}
	return rankCandidates(name, list), true
}

// playable 在候选里挑一首「真能出声」的：URL 已有，或者能取到链。
//
// 只搜到不够 —— 实录：「孤勇者」搜出来是《孤勇者 (DJ Bo版)》，
// 取链报「网易没有同一版本，不拿别的版本顶替」。这时候如果已经接管静音，
// 用户听到的就是死寂。所以接管前必须先确认放得出来。
//
// limit 控制最多试几首：每次取链可能好几秒，不能把点歌拖到半分钟。
func (t *Tools) playable(list []Song, limit int, budget time.Duration) (Song, int, bool) {
	return t.playableFrom(list, 0, limit, budget)
}

// playableFrom 先试 start（用户点名的那一首），不行再沿候选表往后试。
// r48：选版本时不能因为「原版那首恰好取不到链」就直接放弃整次确认。
func (t *Tools) playableFrom(list []Song, start, limit int, budget time.Duration) (Song, int, bool) {
	if len(list) == 0 {
		return Song{}, 0, false
	}
	if start < 0 || start >= len(list) {
		start = 0
	}
	if limit <= 0 || limit > len(list) {
		limit = len(list)
	}
	order := []int{start}
	for i := range list {
		if i != start && len(order) < limit {
			order = append(order, i)
		}
	}
	deadline := time.Now().Add(budget)
	for n, i := range order {
		if list[i].URL != "" {
			return list[i], i, true
		}
		// 剩下的时间不够 3 秒就别再试了，免得用户说完等半分钟
		left := time.Until(deadline)
		if left < 3*time.Second {
			fmt.Printf("[voice] 预检时间用尽（已试 %d 首），不再往后找\n", n)
			break
		}
		if left > 6*time.Second {
			left = 6 * time.Second // 单首上限：多源探测会跑满 20 秒
		}
		rs, err := t.api.ResolveWithin(list[i], left)
		if err != nil {
			fmt.Printf("[voice] 候选 %q 取不到链: %v\n", list[i].Name, err)
			continue
		}
		fmt.Printf("[voice] 取链通过: %q\n", rs.Name)
		list[i] = rs
		return rs, i, true
	}
	return Song{}, 0, false
}

// baseSongName 从候选里挑最「干净」的歌名：去掉括号版本标记后最短的一条。
// 《三国恋 (DJ歌者达达版)》/《三国恋2022》混在一起时，用它扩搜才不会
// 把关键词带成某个具体版本。
func baseSongName(list []Song) string {
	best := ""
	for _, s := range list {
		n := strings.TrimSpace(s.Name)
		if i := strings.IndexAny(n, "(（[【"); i > 0 {
			n = strings.TrimSpace(n[:i])
		}
		if n == "" {
			continue
		}
		if best == "" || utf8.RuneCountInString(n) < utf8.RuneCountInString(best) {
			best = n
		}
	}
	return best
}

// retryKeyword 拼「歌名 + 最短歌手别名」。
// 实测「三国恋 Tank吕建忠」搜不出新的完整版，而「三国恋 tank」能带出
// 酷我 556385645（4.47MB 完整音频）—— 中英双名的歌手用短名更容易命中。
func retryKeyword(name, singer string) string {
	kw := strings.TrimSpace(name)
	if kw == "" {
		return ""
	}
	aliases := singerAliases(singer)
	if len(aliases) == 0 {
		return kw
	}
	short := aliases[0]
	for _, a := range aliases {
		if utf8.RuneCountInString(a) < utf8.RuneCountInString(short) {
			short = a
		}
	}
	if utf8.RuneCountInString(short) < 2 {
		return kw
	}
	return kw + " " + short
}

func listSinger(list []Song) string {
	for _, s := range list {
		if strings.TrimSpace(s.Singer) != "" {
			return s.Singer
		}
	}
	return ""
}

// playableRetry 在首批候选整批取不到链时，用「歌名 + 歌手」再搜一轮，
// 只预检这次新出现的候选（旧的重试没意义）。
//
// 真机实录《三国恋》：只搜歌名得到 3 条（酷我 180KB 试听 / 酷狗 / 网易 VIP），
// 加歌手后多出一条 4.47MB 的酷我完整音频 —— 换一次关键词就能出声。
// 成功时把合并后的队列写回候选缓存，后续的「原版的 / 第二首」仍对得上号。
func (t *Tools) playableRetry(name string, list []Song, start int, budget time.Duration) (Song, []Song, int, bool) {
	if s, i, ok := t.playableFrom(list, start, 6, budget); ok {
		return s, list, i, true
	}
	kw := retryKeyword(name, listSinger(list))
	if kw == "" || kw == name {
		return Song{}, list, 0, false
	}
	alt, found := t.search(kw)
	if !found || len(alt) == 0 {
		fmt.Printf("[voice] 扩搜 %q 没有新候选\n", kw)
		return Song{}, list, 0, false
	}
	seen := map[string]bool{}
	merged := append([]Song{}, list...)
	for _, s := range merged {
		seen[s.Source+"|"+s.ID] = true
	}
	for _, s := range alt {
		k := s.Source + "|" + s.ID
		if seen[k] {
			continue
		}
		seen[k] = true
		merged = append(merged, s)
	}
	if len(merged) == len(list) {
		fmt.Printf("[voice] 扩搜 %q 没有新候选\n", kw)
		return Song{}, list, 0, false
	}
	fmt.Printf("[voice] 首批整批取不到链，扩搜 %q 新增 %d 条候选\n", kw, len(merged)-len(list))
	fresh := merged[len(list):]
	half := budget / 2
	if half < 3*time.Second {
		half = 3 * time.Second
	}
	if s, i, ok := t.playableFrom(fresh, 0, len(fresh), half); ok {
		t.api.RememberSearch(merged)
		return s, merged, len(list) + i, true
	}
	t.api.RememberSearch(list) // 别让一次失败的扩搜改掉候选上下文
	return Song{}, merged, 0, false
}

// pick 按场景歌单逐个「搜 + 预检取链」，找到第一首能放的。
// 只试前 3 个名字，免得一次点歌卡十几秒。
func (t *Tools) pick(names []string) (Song, []Song, int, bool) {
	if len(names) > 2 {
		names = names[:2]
	}
	for _, n := range names {
		list, ok := t.search(n)
		if !ok {
			continue
		}
		if song, idx, ok := t.playable(list, 3, 10*time.Second); ok {
			return song, list, idx, true
		}
	}
	return Song{}, nil, 0, false
}

// playStyle 把「按风格点歌」变成一个真的会出声的动作。
// 只在已经确认放得出来（song 非空）时调用。
func (t *Tools) playStyle(label string, song Song, list []Song, idx int) Outcome {
	return Outcome{
		Say:       "按风格点歌：" + label,
		LocalOnly: true,
		After: func() {
			if err := t.api.PlaySong(song, list, idx, true); err != nil {
				fmt.Printf("[voice] 风格点歌失败 %q: %v\n", song.Name, err)
				return
			}
			fmt.Printf("[voice] 风格点歌落地：%q\n", song.Name)
		},
	}
}

// styleSongSet 是风格/情绪词。出现这些说明用户描述的是「想听哪种感觉」，
// 不是具体歌名 —— 本地曲库只能按歌名/歌手搜，硬搜必然搜出乱七八糟的歌。
var songStyle = []string{
	"激情", "欢快", "抒情", "摇滚", "伤感", "治愈", "轻快", "舒缓",
	"劲爆", "节奏感", "嗨曲", "慢歌", "快歌", "燃一点", "带感", "上头",
	// r42 补：真机实录「放一首比较有战斗气息的音乐」。句子没带「播放」时
	// reSong 匹配不上，交回云端它就开始念 % self.music.search，然后
	// 宣称「《RISE》已经开始放了」—— 本地其实一首都没播。
	"战斗", "热血", "燃", "动感", "气势", "史诗", "游戏", "电竞",
	"纯音乐", "轻音乐", "电音", "DJ", "说唱", "民谣", "古风",
	"粤语", "国语", "英文歌", "儿歌", "钢琴曲", "纯享", "高燃",
}

// songPronoun 是指代说法（「就放那首歌」）。它不是歌名，可本地曲库
// 里真有一首叫《那首歌》—— 不拦住就会去播一首同名但毫不相干的歌。
var songPronoun = []string{
	"那首歌", "这首歌", "那首", "这首", "那曲", "刚才那首", "之前那首",
	"刚刚那首", "上一个", "刚才的", "你放的", "你刚才放的", "上一首",
}

// ---- r48：在刚才那批候选里选一个 ----
//
// 真机实录（三国恋）：
//   21:32:19 「搜一下三国恋」→ 云端 MCP search 返回 3 条，问「你想听哪一首呀？」
//   21:32:45 「我想听原版的」→ songCheck 判成 half（"的" 结尾），本地
//            「掐掉云端回答」却什么都没做：不放歌、不出声，只留一行字幕，
//            播放器一直 idle。用户看到的就是「确认了，却没播放」。
//
// 候选列表其实一直都在（API.RememberSearch 由 MCP 的 self.music.search 写入），
// 缺的只是把「确认语」落到候选上的这条路径。这里补上：版本 / 序号 /
// 歌手 / 「就这个」都能直接落到一首真能出声的歌上。

const recentPickTTL = 10 * time.Minute

// hasVersionMark 判断歌名是不是某个改编版本（Live / DJ / 伴奏 / 翻唱…）。
func hasVersionMark(name string) bool {
	n := strings.ToLower(name)
	for _, w := range []string{
		"live", "dj", "remix", "混音", "伴奏", "翻唱", "纯音乐", "钢琴",
		"女版", "女声", "男版", "男声", "现场", "演唱会", "重制", "新版",
		"2022", "2023", "2024", "2025", "纯享", "demo",
	} {
		if strings.Contains(n, w) {
			return true
		}
	}
	return false
}

func pickOriginal(list []Song) int {
	for i, s := range list {
		n := strings.ToLower(s.Name)
		if strings.Contains(n, "原版") || strings.Contains(n, "原唱") {
			return i
		}
	}
	// 没明写「原版」的，挑不带任何版本标记的那首
	for i, s := range list {
		if !hasVersionMark(s.Name) {
			return i
		}
	}
	return 0
}

func pickMark(words ...string) func([]Song) int {
	return func(list []Song) int {
		for i, s := range list {
			n := strings.ToLower(s.Name)
			for _, w := range words {
				if strings.Contains(n, w) {
					return i
				}
			}
		}
		return -1
	}
}

type pickRule struct {
	words []string
	sel   func([]Song) int
}

var pickRules = []pickRule{
	{[]string{"原版", "原唱", "原曲", "最初的版本", "不是翻唱"}, pickOriginal},
	{[]string{"dj版", "dj", "remix", "混音版"}, pickMark("dj", "remix", "混音")},
	{[]string{"live版", "live", "现场版", "现场", "演唱会版", "演唱会"}, pickMark("live", "现场", "演唱会")},
	{[]string{"伴奏", "纯伴奏"}, pickMark("伴奏")},
	{[]string{"翻唱版", "翻唱"}, pickMark("翻唱")},
	{[]string{"纯音乐版", "纯音乐", "钢琴版"}, pickMark("纯音乐", "钢琴")},
	{[]string{"女版", "女声版"}, pickMark("女版", "女声")},
	{[]string{"男版", "男声版"}, pickMark("男版", "男声")},
	{[]string{"重制版", "新版", "2022版", "2023版", "2024版"}, pickMark("重制", "新版", "2022", "2023", "2024")},
}

// pos=-1 表示「最后一个」
var pickOrdinal = []struct {
	words []string
	pos   int
}{
	{[]string{"第一首", "第一个", "第1首", "第1个", "1号", "一号"}, 1},
	{[]string{"第二首", "第二个", "第2首", "第2个", "2号", "二号"}, 2},
	{[]string{"第三首", "第三个", "第3首", "第3个", "3号", "三号"}, 3},
	{[]string{"第四首", "第四个", "第4首", "第4个", "4号", "四号"}, 4},
	{[]string{"最后一首", "最后一个", "最后那首"}, -1},
}

var pickConfirm = []string{
	"就这个", "就这首", "就它", "就放这个", "就放这首", "就要这个",
	"就听这个", "这个吧", "那就这个", "那就这首", "那首吧",
}

// stripPickWords 剥掉动词、语气词与所有选择词，剩下的应当是「用户报的新歌名」。
// 先去长词再去单字，否则「就这个」会被「就」拆散。
func stripPickWords(text string) string {
	s := strings.ToLower(text)
	for _, r := range pickRules {
		for _, w := range r.words {
			s = strings.ReplaceAll(s, w, "")
		}
	}
	for _, o := range pickOrdinal {
		for _, w := range o.words {
			s = strings.ReplaceAll(s, w, "")
		}
	}
	for _, w := range pickConfirm {
		s = strings.ReplaceAll(s, w, "")
	}
	for _, w := range []string{
		"我想听", "想听", "听一下", "放一首歌", "放一首", "来一首", "播放", "放",
		"就", "吧", "的", "了", "呀", "啊", "呢", "吗", "那", "这首", "这个",
		"首", "个", "版本", "版", "可以", "好", "嗯", "要", "听", "请", "给", "来",
	} {
		s = strings.ReplaceAll(s, w, "")
	}
	return strings.TrimSpace(s)
}

// firstSinger 取首位歌手；singerAliases 额外给出前导英文名
// （「Tank吕建忠」→ "tank"），因为用户口语只会说「我想听 Tank 的」。
func firstSinger(s string) string {
	s = strings.ToLower(strings.TrimSpace(s))
	if i := strings.Index(s, " / "); i > 0 {
		s = s[:i]
	}
	if utf8.RuneCountInString(s) < 2 {
		return ""
	}
	return s
}

func singerAliases(s string) []string {
	s = firstSinger(s)
	if s == "" {
		return nil
	}
	out := []string{s}
	i := 0
	for i < len(s) && ((s[i] >= 'a' && s[i] <= 'z') || (s[i] >= '0' && s[i] <= '9')) {
		i++
	}
	if i >= 3 && i < len(s) {
		out = append(out, s[:i])
	}
	return out
}

// matchRecentPick 把确认语映射到候选下标。纯函数，便于单测。
// 返回 -1 之外的 idx 时一定在范围内。
func matchRecentPick(list []Song, text string) (int, string, bool) {
	if len(list) == 0 {
		return 0, "", false
	}
	low := strings.ToLower(text)
	rest := stripPickWords(text)

	// 歌手点名：「我想听 Tank 的」——剥掉选择词后只剩歌手名才算，
	// 免得「播放周杰伦的晴天」被旧候选顶掉。
	for i, s := range list {
		for _, singer := range singerAliases(s.Singer) {
			if !strings.Contains(low, singer) {
				continue
			}
			if utf8.RuneCountInString(strings.TrimSpace(strings.ReplaceAll(rest, singer, ""))) < 2 {
				return i, s.Singer, true
			}
		}
	}

	pure := utf8.RuneCountInString(rest) < 2
	if !pure {
		// 「DJ 版的三国恋」这种：剩下的是这批候选的歌名，仍算选版本
		sameName := false
		for _, s := range list {
			if s.Name == "" {
				continue
			}
			n := strings.ToLower(s.Name)
			if strings.Contains(n, rest) || strings.Contains(rest, n) {
				sameName = true
				break
			}
		}
		if !sameName {
			return 0, "", false // 用户报了一个新歌名，别拿旧候选顶替
		}
	}

	for _, o := range pickOrdinal {
		for _, w := range o.words {
			if !strings.Contains(low, w) {
				continue
			}
			idx := o.pos - 1
			if o.pos < 0 {
				idx = len(list) - 1
			}
			if idx < 0 || idx >= len(list) {
				return 0, "", false
			}
			return idx, w, true
		}
	}
	for _, r := range pickRules {
		for _, w := range r.words {
			if !strings.Contains(low, w) {
				continue
			}
			idx := r.sel(list)
			if idx < 0 || idx >= len(list) {
				return 0, "", false
			}
			return idx, w, true
		}
	}
	if !pure {
		return 0, "", false
	}
	for _, w := range pickConfirm {
		if strings.Contains(low, w) {
			return 0, w, true
		}
	}
	return 0, "", false
}

// pickRecent 真正落地：先按下标预检取链，能出声才接管并播放。
func (t *Tools) pickRecent(text string) (Outcome, bool) {
	list, at := t.api.RecentSearch()
	if len(list) == 0 || time.Since(at) > recentPickTTL {
		return Outcome{}, false
	}
	idx, label, ok := matchRecentPick(list, text)
	if !ok {
		return Outcome{}, false
	}
	song, queue, real, ok := t.playableRetry(baseSongName(list), list, idx, 12*time.Second)
	if !ok {
		fmt.Printf("[voice] 候选选择 %q 命中第 %d 条，但整批都取不到链\n", label, idx+1)
		return Outcome{Hint: "这几首都取不到播放链接（可能要 VIP），换个歌名吧", LocalOnly: true, After: func() {}}, true
	}
	t.dropPending() // 别让这次的「原版的」污染下一句
	want := list[idx].Name
	fmt.Printf("[voice] 候选选择 %q → %q（第 %d 条，取链通过）\n", label, song.Name, real+1)
	say := "点歌：" + song.Name
	if song.Singer != "" {
		say += " - " + song.Singer
	}
	if want != "" && want != song.Name {
		fmt.Printf("[voice] 注意：点名的 %q 放不了，改播 %q\n", want, song.Name)
	}
	return Outcome{
		Say:       say,
		LocalOnly: true,
		After: func() {
			if err := t.api.PlaySong(song, queue, real, true); err != nil {
				fmt.Printf("[voice] 候选点歌失败 %q: %v\n", song.Name, err)
				return
			}
			fmt.Printf("[voice] 候选点歌落地：%q\n", song.Name)
		},
	}, true
}

// songCheck 判断这段文字能不能当歌名。
// 返回空 reason 表示可以拿去搜；否则 reason 说明是哪一类不合格：
//
//	"half"  —— 只有半句（句子在这里被切断），值得等下一段拼回来
//	"style" —— 用户说的是风格/心情（「比较激情的歌」），曲库搜不了
//
// 分开的原因是给的话不一样，而且只有 "half" 才需要存 pending。
//
// 这是 r38「放一首比较」事故的兜底：ASR 断句时只留下半句，
// 之前我们照单全收，直接拿「比较」去搜，屏幕上就真放了一首《比较》。
// 风格词也不能硬搜 —— 实测搜「激情」返回一首叫《激情》的歌，
// 搜「欢快」返回《猪猪侠》《红色高跟鞋》，纯随机。
func songCheck(name string) (reason, hint string) {
	if utf8.RuneCountInString(name) < 2 {
		return "half", "歌名没听全，再说一次？"
	}
	if songNotName[name] {
		return "half", "歌名没听全，再说一次？"
	}
	for _, w := range songPronoun {
		if strings.Contains(name, w) {
			return "pron", "说个歌名或歌手吧"
		}
	}
	// 剥完动词还夹着动词短语 → 多半是两句话被续接硬拼在一起
	// （「来一首歌」+「听歌」=「歌听歌」）。真歌名几乎不会长这样。
	for _, w := range []string{"播放", "听歌", "点歌", "放歌", "来一首", "放一首"} {
		if strings.Contains(name, w) {
			return "half", "歌名没听全，再说一次？"
		}
	}
	for _, w := range songStyle {
		if strings.Contains(name, w) {
			return "style", "说个歌名或歌手吧"
		}
	}
	// 以虚词收尾 = 句子在这里被切断了（「放一首比较」的「较」后面本来还有话）
	for _, suf := range []string{"的", "了", "吗", "呀", "啊", "吧", "呢", "个"} {
		if strings.HasSuffix(name, suf) {
			return "half", "歌名没听全，再说一次？"
		}
	}
	return "", ""
}

func plausibleSong(name string) bool {
	r, _ := songCheck(name)
	return r == ""
}

// Exec 执行一条识别文本。handled=false 表示没命中任何本地能力，
// 这时完全交给服务端的通用对话回答。
func (t *Tools) Exec(raw string) (Outcome, bool) {
	text := strings.TrimSpace(rePunct.ReplaceAllString(raw, ""))
	if text == "" {
		return Outcome{}, false
	}

	// ---- 音乐控制（不带歌名的短指令优先，避免「停止」被当成歌名）----
	switch {
	case hasAny(text, "停止播放", "停止音乐", "关掉音乐", "别放了", "别唱了"):
		return Outcome{Say: "已停止音乐", After: func() { _ = t.api.MusicStop() }}, true

	case hasAny(text, "暂停", "停一下"):
		return Outcome{Say: "已暂停", After: func() { _ = t.api.MusicPause() }}, true

	case hasAny(text, "继续播放", "接着放", "恢复播放", "继续"):
		return Outcome{Say: "继续播放", After: func() { _ = t.api.MusicPause() }}, true

	case hasAny(text, "下一首", "切歌", "换一首", "换首歌", "跳过", "下一曲"):
		return Outcome{Say: "下一首", After: func() { _, _ = t.api.MusicNext(false) }}, true

	case hasAny(text, "上一首", "前一首", "上一曲", "往回"):
		return Outcome{Say: "上一首", After: func() { _, _ = t.api.MusicNext(true) }}, true
	}

	// ---- 音量 ----
	if strings.Contains(text, "音量") || strings.Contains(text, "声音") ||
		strings.Contains(text, "静音") {
		return t.volume(text)
	}

	// ---- 屏幕亮度 / 切页 ----
	if strings.Contains(text, "亮度") || strings.Contains(text, "屏幕") ||
		strings.Contains(text, "背光") {
		return t.brightness(text)
	}
	if p, ok := pageOf(text); ok {
		return Outcome{Say: "切到" + p + "页", After: func() { _ = t.api.SetPage(p) }}, true
	}

	// ---- 电台 ----
	if hasAny(text, "电台", "广播", "收音机", "听新闻") {
		return t.radio(text)
	}

	// ---- 宠物 ----
	if hasAny(text, "摸摸", "摸一下", "喂它", "喂一下", "逗它", "宠物") {
		return Outcome{Say: "和宠物互动", After: func() { _ = t.api.PetInteract("pet") }}, true
	}

	// ---- 状态查询 ----
	if hasAny(text, "磁盘", "空间", "存储", "内存", "温度", "状态", "多少度") {
		return t.status(), true
	}
	if hasAny(text, "天气", "气温", "下雨") {
		st := t.api.State()
		if st.WeatherTxt != "" {
			return Outcome{Say: "当前天气：" + st.WeatherTxt}, true
		}
		return Outcome{Say: "天气数据还没就绪"}, true
	}

	// ---- r48：在刚才那批候选里选版本 / 序号（必须先于点歌判定）----
	// 「我想听原版的」不含歌名，songCheck 只会把本地接管变成一声不吭；
	// 但用户其实已经完成了确认，这里直接把它落到候选上。
	if o, ok := t.pickRecent(text); ok {
		return o, true
	}

	// ---- 点歌（放在最后：前面都没命中，且句子里有播放动词）----
	if name, raw, stitched, ok := t.songQuery(text); ok {
		reason, hint := songCheck(name)
		if reason == "" {
			// 先搜（纯 HTTP，不占声卡），搜到才接管。
			//
			// 为什么必须搜：本地没有 TTS，一旦接管就只能静音 + 字幕。
			// 歌名搜不到时接管，用户听到的是「它一声不吭」，比说错话还难受。
			// 搜不到就不接管，交回云端让它说「没找到这首歌」—— 这时它没有
			// 可编的空间（本地确实什么都没有）。
			if list, found := t.search(name); found {
				if song, queue, idx, ok := t.playableRetry(name, list, 0, 12*time.Second); ok {
					t.dropPending()
					return Outcome{
						Say:       "点歌：" + name,
						LocalOnly: true,
						After: func() {
							if err := t.api.PlaySong(song, queue, idx, true); err != nil {
								fmt.Printf("[voice] 点歌失败 %q: %v\n", name, err)
							}
						},
					}, true
				}
				// 搜得到、但真播不出来（同名翻唱没版权、取链 404）。
				// 这时候接管就是死寂，交回云端让它说「放不了」。
				t.dropPending()
				fmt.Printf("[voice] %q 搜到 %d 首但都取不到播放链接，交回云端\n", name, len(list))
				return Outcome{}, false
			}
			t.dropPending()
			fmt.Printf("[voice] 本地搜不到 %q，交回云端让它说没找到\n", name)
			return Outcome{}, false
		}
		// 不能拿去搜。本地掐掉这一轮 —— 绝对不能交回云端：
		// 云端有 music 工具定义（我们通过 MCP 暴露的），但语音走 tenclass、
		// MCP 接入点属 xiaozhi.me，两端不互通，它就会把
		// 「% self.music.search...」当话念出来，还接着念歌单。实测：
		//   识别「播放周杰伦的」→ 交回云端 → 回答「% self.music.search...」
		// After 给个空函数才走得到 LocalOnly 分支；掐完立刻进下一轮听，
		// 后半句到了还能靠 pending 拼回来。
		switch {
		case reason == "style":
			// 是风格描述，不是断句 —— 存 pending 没意义，清掉
			t.dropPending()
			if names := styleSongs(name); len(names) > 0 {
				if song, list, idx, ok := t.pick(names); ok {
					return t.playStyle(name, song, list, idx), true
				}
				fmt.Printf("[voice] 场景歌单没有一首放得了，交回云端\n")
				return Outcome{}, false
			}
			fmt.Printf("[voice] 按风格点歌 %q，曲库搜不了\n", name)
		case reason == "pron":
			// 「就放那首歌」：指代的是云端刚推荐的那首，我们并不知道是哪首
			// （MCP 两端不互通）。绝不能拿「那首歌」去搜 —— 曲库里真有同名歌
			// 《那首歌》，会放出一首毫不相干的曲子。
			t.dropPending()
			fmt.Printf("[voice] 指代点歌 %q，不知道指哪首\n", name)
		case stitched:
			// 已经续接过一次还不行：不再往回存，否则会跟后面每句话
			// 越拼越长，「比较还庆祝一下王者打胜利了还…」这种没人搜得到。
			fmt.Printf("[voice] 续接后仍不像歌名 %q，放弃\n", raw)
		default:
			if pureNoise[raw] || pureNoise[name] {
				// 动词/名词残渣没有续接价值，存进去只会污染下一句
				t.dropPending()
				fmt.Printf("[voice] 纯残片 %q，不存续接\n", raw)
				break
			}
			t.setPending(raw)
			fmt.Printf("[voice] 歌名不像话 %q，留作续接片段\n", raw)
		}
		// r48：如果这批候选还在，别只丢一句「歌名没听全」——
		// 用户其实已经确认过了，告诉他怎么说才能落到一首歌上。
		hintOut := hint
		if list, at := t.api.RecentSearch(); len(list) > 0 && time.Since(at) <= recentPickTTL {
			hintOut = "刚才那几首，说「第一首」「原版」或直接说歌名就行"
		}
		return Outcome{Hint: hintOut, LocalOnly: true, After: func() {}}, true
	}

	// ---- 音乐话题兜底：绝不让云端替我们「点歌」----
	//
	// 实录：用户说「比较有战斗气息的音乐」（句子里没有「播放」，reSong 匹配不上），
	// 交回云端后它先念「% self.music.search...」，再宣称
	// 「第一首是《RISE》，超燃的战斗音乐，要不要放来听听看？」，用户答「就放那首歌」，
	// 它接着说「《RISE》已经开始放了」—— 本地一首都没播。
	// 云端有 music 工具定义（我们通过 MCP 暴露的），但语音走 tenclass、
	// MCP 接入点属 xiaozhi.me，两端不互通，它只能编。
	//
	// 判据收得比较窄：必须提到「歌/音乐/曲子」且带强风格词，避免把
	// 「这首歌真好听」这种闲聊也掐掉。
	if hasAny(text, "歌", "音乐", "曲子", "曲儿", "BGM", "bgm") {
		// 先看能不能直接落到本地场景歌单 —— 这才是「打游戏听的音乐」该有的结果
		if names := styleSongs(text); len(names) > 0 {
			if song, list, idx, ok := t.pick(names); ok {
				fmt.Printf("[voice] 场景点歌：%q → %q\n", text, song.Name)
				return t.playStyle(text, song, list, idx), true
			}
			fmt.Printf("[voice] 场景歌单没有一首放得了 %q，交回云端\n", text)
			return Outcome{}, false
		}
		if hitStyleTalk(text) {
			fmt.Printf("[voice] 音乐话题兜底，本地没有可搜的歌名：%q\n", text)
			return Outcome{Hint: "我按歌名或歌手找，说个歌名吧", LocalOnly: true, After: func() {}}, true
		}
	}
	return Outcome{}, false
}

// hitStyleTalk 判断这句话是不是「按风格要歌」——本地曲库做不到，
// 但也不能交给云端去编一个「已经在放」的回答。
func hitStyleTalk(text string) bool {
	if !hasAny(text, "歌", "音乐", "曲子", "曲儿", "BGM", "bgm") {
		return false
	}
	// 强风格词才触发；「带感」「上头」这类口头称赞容易出现在闲聊里
	for _, w := range []string{
		"战斗", "热血", "激情", "劲爆", "摇滚", "抒情", "伤感", "治愈",
		"欢快", "轻快", "动感", "史诗", "气势", "游戏", "电竞", "纯音乐",
		"轻音乐", "电音", "说唱", "民谣", "古风", "高燃", "嗨",
	} {
		if strings.Contains(text, w) {
			return true
		}
	}
	return false
}

// songQuery 从这句话里抽「想放什么」。
// raw 是未加工的片段（断句续接时要拼回去）；stitched 表示这次已经
// 和上一段的半句拼过——拼过就不许再存，避免无限累积。
func (t *Tools) songQuery(text string) (name, raw string, stitched, ok bool) {
	t.mu.Lock()
	pend, pat := t.pending, t.pendingAt
	if pend != "" {
		// 无论拼没拼成功，pending 只消费一次 —— 否则会跟后面每句话
		// 搅在一起，越拼越离谱。
		t.pending = ""
	}
	t.mu.Unlock()

	joined := text
	// 新这段自己就带播放动词（「请播放周杰伦的」）说明它是独立一句，
	// 不是上一句的后半截 —— 直接用它自己的歌名，别拼出一句
	// 「周杰伦的请播放周杰伦的」这种没人搜得到的串。
	if pend != "" && time.Since(pat) < 8*time.Second && !reSong.MatchString(text) {
		// 上一段是被切断的半句，补回动词再试
		joined = "放一首" + pend + text
		stitched = true
		fmt.Printf("[voice] 续接断句：%q + %q\n", pend, text)
	}
	m := reSong.FindStringSubmatch(joined)
	if m == nil {
		return "", "", stitched, false
	}
	raw = strings.TrimSpace(m[1])
	return songName(raw), raw, stitched, true
}

func (t *Tools) setPending(s string) {
	t.mu.Lock()
	t.pending, t.pendingAt = s, time.Now()
	t.mu.Unlock()
}

func (t *Tools) dropPending() {
	t.mu.Lock()
	t.pending = ""
	t.mu.Unlock()
}

func (t *Tools) volume(text string) (Outcome, bool) {
	_, max := t.api.Volume()
	if max <= 0 {
		max = 63
	}
	// 「取消静音」必须在「静音」之前判，否则会被当成要静音
	if hasAny(text, "取消静音", "恢复声音", "开声音", "解除静音", "取消静音状态") {
		t.mu.Lock()
		v, m := t.prevVol, t.muted
		t.muted = false
		t.mu.Unlock()
		if !m || v <= 0 {
			v = max / 2
		}
		_ = t.api.SetVolume(v)
		return Outcome{Say: fmt.Sprintf("音量恢复到 %d", v)}, true
	}
	if strings.Contains(text, "静音") {
		t.mu.Lock()
		if !t.muted {
			t.prevVol, _ = t.api.Volume()
			t.muted = true
		}
		t.mu.Unlock()
		_ = t.api.SetVolume(0)
		return Outcome{Say: "已静音"}, true
	}
	if n := reNumber.FindString(text); n != "" {
		nv, _ := strconv.Atoi(n)
		// 用户说的「音量 30」是按百分比理解，内部口径是 0~63
		if nv <= 100 {
			nv = nv * max / 100
		}
		_ = t.api.SetVolume(nv)
		return Outcome{Say: fmt.Sprintf("音量设为 %d", nv)}, true
	}
	step := max / 6
	if step < 2 {
		step = 2
	}
	if hasAny(text, "大", "高", "响", "升") {
		nv, m, _ := t.api.VolumeStep(step)
		return Outcome{Say: fmt.Sprintf("音量升到 %d/%d", nv, m)}, true
	}
	if hasAny(text, "小", "低", "轻", "降", "减") {
		nv, m, _ := t.api.VolumeStep(-step)
		return Outcome{Say: fmt.Sprintf("音量降到 %d/%d", nv, m)}, true
	}
	v, m := t.api.Volume()
	return Outcome{Say: fmt.Sprintf("当前音量 %d/%d", v, m)}, true
}

func (t *Tools) brightness(text string) (Outcome, bool) {
	st := t.api.State()
	cur := st.Brightness
	if cur <= 0 {
		cur = 75
	}
	if n := reNumber.FindString(text); n != "" {
		nv, _ := strconv.Atoi(n)
		if nv > 100 {
			nv = 100
		}
		_ = t.api.SetBrightness(nv)
		return Outcome{Say: fmt.Sprintf("亮度设为 %d", nv)}, true
	}
	if hasAny(text, "亮", "大", "高", "强") {
		nv := cur + 20
		if nv > 100 {
			nv = 100
		}
		_ = t.api.SetBrightness(nv)
		return Outcome{Say: fmt.Sprintf("亮度升到 %d", nv)}, true
	}
	if hasAny(text, "暗", "小", "低", "弱") {
		nv := cur - 20
		if nv < 5 {
			nv = 5
		}
		_ = t.api.SetBrightness(nv)
		return Outcome{Say: fmt.Sprintf("亮度降到 %d", nv)}, true
	}
	return Outcome{Say: fmt.Sprintf("当前亮度 %d", cur)}, true
}

func (t *Tools) radio(text string) (Outcome, bool) {
	if hasAny(text, "关掉电台", "停止电台", "关广播", "不听广播", "关掉收音机") {
		return Outcome{Say: "已关闭电台", After: func() { _ = t.api.RadioStop() }}, true
	}
	name := ""
	if m := reStation.FindStringSubmatch(text); m != nil {
		name = strings.TrimSpace(m[1])
	}
	name = strings.TrimSuffix(name, "电台")
	if hasAny(name, "打开", "播放", "收听", "听", "个") {
		name = ""
	}
	return Outcome{
		Say: "打开电台 " + name,
		After: func() {
			if _, err := t.api.RadioOpen(name); err != nil {
				fmt.Printf("[voice] 电台失败 %q: %v\n", name, err)
			}
		},
	}, true
}

func (t *Tools) status() Outcome {
	st := t.api.State()
	parts := make([]string, 0, 5)
	parts = append(parts, fmt.Sprintf("音量 %d/%d", st.Volume, st.VolumeMax))
	parts = append(parts, fmt.Sprintf("亮度 %d%%", st.Brightness))
	if st.DiskTotal != "" {
		parts = append(parts, fmt.Sprintf("磁盘已用 %s/%s（%d%%）", st.DiskUsed, st.DiskTotal, st.DiskPct))
	}
	if st.CPU > 0 {
		parts = append(parts, fmt.Sprintf("CPU %.0f%%", st.CPU))
	}
	if st.MemTotalMB > 0 {
		parts = append(parts, fmt.Sprintf("内存 %.0f/%.0fMB", st.MemMB, st.MemTotalMB))
	}
	if st.Uptime != "" {
		parts = append(parts, "已运行 "+st.Uptime)
	}
	return Outcome{Say: strings.Join(parts, "，")}
}

func pageOf(text string) (string, bool) {
	switch {
	case hasAny(text, "回到时钟", "时钟页", "看时间", "显示时钟"):
		return "clock", true
	case hasAny(text, "宠物页", "看看宠物", "显示宠物"):
		return "pet", true
	case hasAny(text, "音乐页", "看歌词", "显示音乐"):
		return "music", true
	case hasAny(text, "电台页", "显示电台"):
		return "radio", true
	case hasAny(text, "黑屏", "关屏", "息屏"):
		return "blank", true
	}
	return "", false
}

func hasAny(s string, subs ...string) bool {
	for _, sub := range subs {
		if sub != "" && strings.Contains(s, sub) {
			return true
		}
	}
	return false
}

// RouteText 把一段文本当成识别结果跑一遍本地意图（调试用）。
// exec=false 只回判定不执行，适合远程核对路由；exec=true 会真的去播/切页。
func (c *Client) RouteText(text string, exec bool) (Outcome, bool) {
	out, ok := c.tools.Exec(text)
	if exec && ok && out.After != nil {
		go out.After()
	}
	return out, ok
}
