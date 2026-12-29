// akucenter M1：单进程接管 /dev/fb0 + 提供 Web 控制台与屏幕镜像。
package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"time"

	"akucenter/internal/arbiter"
	"akucenter/internal/chatclient"
	"akucenter/internal/control"
	"akucenter/internal/fb"
	"akucenter/internal/hotspot"
	"akucenter/internal/input"
	"akucenter/internal/music"
	"akucenter/internal/netcfg"
	"akucenter/internal/pet"
	"akucenter/internal/radio"
	"akucenter/internal/render"
	"akucenter/internal/sysinfo"
	"akucenter/internal/uac"
	"akucenter/internal/weather"
	"akucenter/internal/webserver"
	"akucenter/internal/xiaozhi"
)

var buildTime = "dev"

func main() {
	log.SetFlags(log.LstdFlags | log.Lmicroseconds)
	log.SetOutput(os.Stdout)

	defaultFB := "/dev/fb0"
	defaultCN := "" // 留空自动挑最粗的中文字体
	defaultDig := "/opt/aku/showtime/wwDigital.ttf"
	defaultIcons := "/opt/aku/showtime/weather_icons"
	defaultAnim := "/opt/aku/akucenter/animation.anim"
	if runtime.GOOS != "linux" {
		defaultFB, defaultCN, defaultDig, defaultIcons = "", "simfang.ttf", "wwDigital.ttf", "weather_icons"
		defaultAnim = "animation.anim"
	}

	addr := flag.String("addr", ":8090", "Web 控制台监听地址")
	fbPath := flag.String("fb", defaultFB, "帧缓冲设备；留空为虚拟画布（本机预览）")
	fontCN := flag.String("font-cn", defaultCN, "中文 TTF")
	fontDig := flag.String("font-digital", defaultDig, "数字 TTF（缺失则回退中文字体）")
	iconDir := flag.String("icons", defaultIcons, "天气图标目录")
	station := flag.String("station", "", "气象站点代码；留空读 /etc/akutq_city.conf")
	interval := flag.Duration("interval", time.Second, "重绘间隔")
	sysInterval := flag.Duration("sys-interval", 30*time.Second, "IP/电量/CPU/内存刷新间隔")
	volInterval := flag.Duration("vol-interval", time.Second, "音量实时刷新间隔（只跑 amixer，不重算 CPU）")
	marquee := flag.Bool("marquee", true, "电台播放时台名彩色跑马灯")
	refresh := flag.Duration("refresh", 10*time.Minute, "天气刷新间隔（首次成功之后才生效）")
	weatherRetry := flag.Duration("weather-retry", 3*time.Second, "开机首次获取天气失败后的重试起点（指数退避）")
	weatherMaxRetry := flag.Duration("weather-max-retry", 30*time.Second, "开机天气重试的最大间隔")
	dump := flag.String("dump", "", "把首帧另存为 PNG")
	startPage := flag.String("page", "clock", "启动页面（clock/pet/music/chat…，排障与预览用）")
	once := flag.Bool("once", false, "只渲染一帧后退出（配合 -dump）")
	mock := flag.Bool("mock", false, "用固定天气数据，不联网（本机预览）")
	flipY := flag.Bool("flip-y", false, "屏幕物理倒置时才启用 Y 翻转（默认不翻转）")
	theme := flag.String("theme", "vivid", "屏幕配色：vivid（默认）/ mono（纯白实心，最亮）/ neon（极亮彩色）/ standard（首版灰蓝）")
	brightness := flag.Int("brightness", 60, "字体亮度增益 0~100（默认 60），补偿深色镜片")
	seconds := flag.Bool("seconds", true, "显示秒数；关掉后只有整分钟变化才重画，CPU 几乎为零")
	uiConf := flag.String("ui-conf", "/opt/aku/akucenter/ui.conf", "主题/亮度持久化文件")
	legacyPort := flag.String("legacy-port", ":8080", "兼容 akumanager 老端口；端口被占用时自动跳过")
	servicesConf := flag.String("services-conf", "/opt/aku/akucenter/services.json", "服务管理列表配置；不存在则用内置列表")
	cityConf := flag.String("city-conf", control.DefaultCityConf, "天气城市配置文件")
	stationYAML := flag.String("station-yaml", control.DefaultStationYAML, "天气城市表 YAML")
	fmURL := flag.String("fm-url", radio.DefaultListURL, "网络收音机电台表地址")
	fmCache := flag.String("fm-cache", radio.DefaultCachePath, "电台表本地缓存")
	arbConf := flag.String("arbiter-conf", "/opt/aku/akucenter/arbiter.json", "资源抢占策略配置；不存在则用内置默认")
	noArb := flag.Bool("no-arbiter", false, "关闭资源仲裁器（排障 / 回退用）")
	petConf := flag.String("pet-conf", "/opt/aku/akucenter/pet.json", "机器人伙伴养成状态")
	petEmotions := flag.String("pet-emotions", "/opt/aku/web/emotions", "经典表情兜底目录（原厂 BMP 帧）")
	petSounds := flag.String("pet-sounds", "/opt/aku/akucenter/sounds", "表情音效 WAV 目录（首次启动自动合成）")
	keysConf := flag.String("keys-conf", "/opt/aku/akucenter/keys.json", "物理按键手势配置（电源键 / 音量键）")
	animPath := flag.String("anim", defaultAnim, "时钟页右下角动画帧包（AKANIM1）；留空关闭")
	uacUnit := flag.String("uac-unit", "aku-uac", "USB 声卡直放的 systemd 单元；不存在时回退到脚本")
	uacDir := flag.String("uac-dir", "/opt/aku/akucenter/extras/uac", "USB 声卡直放脚本目录（回退用）")
	// M22-r21：前端可热替换目录。目录里有的文件优先于二进制内嵌版本，
	// 空串或目录不存在时行为与以前完全一致。改样式只需 scp 三个文件过去。
	wwwDir := flag.String("www", "/opt/aku/akucenter/www", "磁盘前端目录（优先于内嵌资源；留空则只用内嵌）")
	// M23：小智语音助手（akuzhi）的触发地址。留空则完全禁用语音接管，
	// 电源键第三站退回原厂 /opt/aku/xiaozhi 的老行为。
	voiceURL := flag.String("voice-url", "http://127.0.0.1:8099", "akuzhi 触发地址；空=禁用语音接管")
	// M22-r27：连不上任何已保存的 WiFi 时，自建开放热点 aku-XXXX 让手机来配网。
	// 本机预览（Windows）没有 hostapd，传 -hotspot=false 即可完全关掉。
	enableHotspot := flag.Bool("hotspot", true, "离线时自建配网热点 aku-XXXX（需要 hostapd/dnsmasq）")
	flag.Parse()

	// Web 控制台上改过的主题/亮度在重启后要保留；命令行显式指定的参数优先。
	loadUIConf(*uiConf, theme, brightness, seconds)

	if *station == "" {
		*station = loadStation(*cityConf)
	}
	if *fontCN == "" {
		*fontCN = pickCNFont()
	}
	if _, err := os.Stat(*fontCN); err != nil {
		log.Fatalf("中文字体不可用: %v", err)
	}

	dev, err := fb.Open(*fbPath)
	if err != nil {
		log.Fatalf("帧缓冲: %v", err)
	}
	defer dev.Close()
	dev.FlipY = *flipY

	cn, err := render.NewText(*fontCN)
	if err != nil {
		log.Fatalf("%v", err)
	}
	// 黑体可能缺「廿」等生僻字；惰性登记仿宋，只有真遇到缺字时才解析那 10MB。
	cn.SetFallbackPath(fallbackFont)
	var dig *render.Text
	if *fontDig != "" {
		if d, err := render.NewText(*fontDig); err == nil {
			dig = d
			log.Printf("数字字体: %s", *fontDig)
		} else {
			log.Printf("数字字体不可用(%v)，全部用中文字体", err)
		}
	}

	w := weather.NewClient(*station, *iconDir)
	if *mock {
		w.SetSample(filepath.Join(*iconDir, "7.png"))
	}
	r := render.NewRenderer(cn, dig, w)
	r.SetTheme(*theme)
	r.SetBrightness(*brightness)
	r.SetSeconds(*seconds)
	r.SetRadioMarquee(*marquee)
	r.SetPage(*startPage)
	r.SetSys(sysinfo.Read())

	// ---- M20：音量实时跟随机器 ----
	// 三条触发路径汇到同一个 refreshVolume：① 每秒轮询（兜住 Web /
	// 小智 / 外部 amixer 改音量）② Web 调完音量立即回调 ③ 机身音量键
	// 一按下就重读。读数变化后唤醒渲染循环，屏幕不用等下一秒的帧。
	volWake := make(chan struct{}, 1)
	kickRender := func() {
		select {
		case volWake <- struct{}{}:
		default:
		}
	}
	// 返回这一次的档位：M23-r49 播放中的音量守护复用同一次 amixer 读数，
	// 平时不必再多 fork 一次进程。
	readVolume := func() (int, bool) {
		v, max, ok := sysinfo.ReadVolume()
		if !ok {
			return -1, false
		}
		if r.SetVolume(v, max) {
			kickRender()
		}
		return v, true
	}
	refreshVolume := func() { readVolume() }

	// M16：帧包不存在只降级为「无动画」，时钟页照常工作。
	if *animPath != "" {
		if a, err := render.LoadAnim(*animPath); err == nil {
			r.SetAnim(a)
			log.Printf("时钟动画: %s (%dx%d, %d 帧, %v/帧)",
				*animPath, a.W, a.H, a.Frames, a.Interval())
		} else {
			log.Printf("时钟动画未启用: %v", err)
		}
	}

	// ---- M2：akumanager 控制面 + 网络收音机，全部收进同一个进程 ----
	ctl := control.New()
	ctl.CityConfPath = *cityConf
	ctl.StationYAMLPath = *stationYAML
	if err := ctl.LoadServices(*servicesConf); err != nil {
		log.Printf("服务列表配置不可用(%v)，沿用内置列表", err)
	}
	ctl.OnVolumeChange = refreshVolume
	ctl.OnCityChange = func(code string) {
		*station = code
		w.SetStation(code)
		// M20-r2：切城也走同一条重试循环，失败会一直重试到成功，
		// 不再只试一次就把新城市留在「获取中…」。
		w.Wake()
	}

	// ---- M21：自研在线音乐播放器 ----
	// 自定义音源脚本在控制端浏览器里执行（用到了 async/await），Go 只负责
	// 请求代理、平台搜索、GStreamer 播放与屏幕歌词。声音从本机 alsasink 出。
	selfPort := *addr
	if i := strings.LastIndexByte(selfPort, ':'); i >= 0 {
		selfPort = selfPort[i+1:]
	}
	if selfPort == "" {
		selfPort = "8090"
	}
	mp := music.New("/opt/aku/akucenter", "http://127.0.0.1:"+selfPort)
	// M22-r23：蓝牙音箱输出整条链路已下线（见 README「蓝牙下架」）。
	// 声音只走本机 alsasink → card0，不再有 /etc/asound.conf 重定向、
	// 不再有 20 秒一次的掉线守护，也不再为蓝牙保留一份音量记忆。
	// chatOn：语音会话是否在进行。点歌时屏幕会切到音乐页，歌放完要回到
	// 聊天页接着聊，而不是回时钟 —— 这个标记由下面的会话轮询维护。
	var chatOn atomic.Bool
	// chatStartedAt：刚拉起会话的时间戳。会话是很短的 HTTP 往返，
	// 轮询可能拿到「上一个瞬间的 active=false」，别拿旧结果把刚出现的页面踹掉。
	var chatStartedAt atomic.Int64
	// chatSeq：屏幕上这一场会话的序号。akuzhi 推来的「已结束」要对得上号，
	// 否则上一场的迟到通知会把刚重进的聊天页踢回时钟。
	var chatSeq atomic.Int64
	// userLeftChat 只在「用户主动离开聊天页」时置位：电源键轮转、返回键。
	// r45：云端 MCP 的 Screen.SetPage（实测讲睡前故事时下发 blank）也会把页面
	// 从 chat 切走，旧逻辑把这种情况同样当成「用户走了」→ 掐掉会话 → 全黑，
	// 表现就是「聊着聊着死了」。留着这个标记，才能区分「人走了」和「程序切页」。
	var userLeftChat atomic.Bool
	mp.OnChange = func(st music.State) {
		r.SetMusic(toMusicInfo(st))
		if st.Playing {
			r.SetPage("music")
		} else if r.Page() == "music" {
			if chatOn.Load() {
				log.Printf("音乐放完，回聊天页继续会话")
				r.SetPage("chat")
			} else {
				r.SetPage("clock")
			}
		}
	}
	setMusicFrame(r, mp)

	rp := radio.New()
	rp.ListURL, rp.CachePath = *fmURL, *fmCache
	rp.OnChange = func(st radio.State) {
		r.SetRadio(toRadioInfo(st, rp.StartedTime()))
		if st.Playing {
			r.SetPage("radio") // 播放时自动把电台信息送到屏幕
		} else if r.Page() == "radio" {
			r.SetPage("clock") // 停止后回到时钟页，不覆盖用户手动选的测试/黑屏页
		}
	}
	r.SetRadio(toRadioInfo(rp.Status(), rp.StartedTime()))

	// ---- M20-r2：USB 声卡直放 ----
	// 原来只能靠 sys_boot 的 GAudio 按键页拉起；sysboot 停用后这条链路断了。
	// 现在由独立的 aku-uac.service + Go 管理器接管，控制台 / 电源键四连击 /
	// Web API 都能启停，且照旧走资源仲裁（与电台 / AirPlay 互斥）。
	uacMgr := uac.New(*uacUnit, *uacDir)

	// ---- M3：屏幕 / 喇叭资源仲裁 ----
	// 被动探测进程与声卡 owner_pid，老控制台 :80 启动小智也能自动识别。
	// M14：小智客户端先建好，仲裁器的「释放小智」钩子改成走它 ——
	// 老控制台没开时它还能直接按 /proc 停进程，不会留一份小智占屏。
	xzClient := xiaozhi.New(xiaozhi.DefaultAddr)
	// M23-r49：开播前的功放音量守卫。厂商 aku_volum 的电源键静音会把档位
	// 打到 0，此时播放器照常 RUNNING 却完全无声；守卫在每次开播前顶回来。
	volGuard := control.NewVolumeGuard()
	// akucenter 重启不会触发开机的 aku-audio-init，厂商按键误静音的 0 档
	// 会一直留着；进程起来先自愈一次，别等到下一次点歌才发现没声音。
	if _, to, changed, err := volGuard.Ensure(); err == nil && changed {
		log.Printf("[volume] 启动时功放是 0 档（-∞dB），自动恢复到 %d 档", to)
	}
	var arb *arbiter.Arbiter
	if !*noArb {
		arb = arbiter.New(arbiter.Hooks{
			RadioPlaying:   func() bool { return rp.Status().Playing },
			RadioStop:      func() error { rp.Stop(); return nil },
			MusicPlaying:   func() bool { return mp.State().Playing },
			MusicStop:      func() error { return mp.Stop() },
			DisplaySuspend: r.SetSuspended,
			XiaozhiRelease: xzClient.Stop,
			UACStart:       uacMgr.Start,
			UACStop:        uacMgr.Stop,
		}, *arbConf)
		rp.Guard = func() error {
			// M19：开播前先把同资源的其它服务让出去，同一资源只留一个占用者。
			if _, err := arb.ExclusiveStartClaim("radio"); err != nil {
				return err
			}
			return arb.CanClaim("radio")
		}
		arb.Start()
	} else {
		log.Printf("资源仲裁器已通过 -no-arbiter 关闭")
	}

	// 音乐开播前：先保证功放不是 0 档（喇叭真的能出声），再让同资源的
	// 其它服务让路。放在这里而不是 if 分支里，是为了 -no-arbiter 时守卫也在。
	mp.Guard = func() error {
		if _, to, changed, err := volGuard.Ensure(); err != nil {
			log.Printf("[volume] 开播前读音量失败（不阻断播放）: %v", err)
		} else if changed {
			log.Printf("[volume] 开播前功放是 0 档（-∞dB，喇叭无声），自动恢复到 %d 档", to)
			refreshVolume()
		}
		if arb == nil {
			return nil
		}
		// M21：音乐与电台同级抢喇叭，开播前让对方先退出。
		if _, err := arb.ExclusiveStartClaim("music"); err != nil {
			return err
		}
		return arb.CanClaim("music")
	}

	// ---- M19：服务启停 → 资源互斥 + 画面归属 ----
	// 启动任何 systemd 服务前先让同资源的其它服务退出，保证「同一资源
	// 只允许一个服务占用」；启动成功后，不占屏幕的服务把画面留在时钟页，
	// 不会出现「后台播着 AirPlay，屏幕上却停在机器人 / 电台页」的情况。
	if arb != nil {
		ctl.OnBeforeStart = func(name string) ([]string, error) {
			return arb.ExclusiveStart(name)
		}
	}
	ctl.OnAfterStart = func(name string) {
		if arb != nil {
			arb.Kick()
			if arb.ServiceUsesScreen(name) {
				return // 小智这类占屏服务由仲裁器接管让屏，不强行切时钟
			}
		}
		// test / duck 是用户手动选的页面，不覆盖。
		p := r.Page()
		if p != "clock" && p != "test" && p != "duck" {
			r.SetPage("clock")
		}
	}

	// ---- M4：养成系机器人伙伴 ----
	// 音效播放前问仲裁器一句；喇叭被小智 / 收音机占着时自动静音。
	buddy := pet.New(*petConf, *petEmotions, *petSounds)
	r.Pet = buddy
	if arb != nil {
		buddy.SetGuard(func() error { return arb.CanClaim("pet") })
	}

	// ---- M14：电源键单击三态轮转，把小智接在机器人后面 ----
	// 小智由老控制台 aku-web(:80) fork，启动后 arbiter 会接管让屏；
	// -no-arbiter 时由 Cycle 自己 SetSuspended，否则两边会抢 fb0。
	xzCycle := &xiaozhi.Cycle{XZ: xzClient, D: r, AutoArbiter: arb != nil}
	// M23-r37：小智由 Go 重写（akuzhi 常驻）。电源键第三站是「聊天页」：
	// 进页面就开口，连续对话，静默 60 秒 / 云端断链 / 再按一次电源键退出。
	// 原厂 /opt/aku/xiaozhi 不再拉起，屏幕也不用让出去 —— akucenter 自己画。
	var chatC *chatclient.Client
	if *voiceURL != "" {
		chatC = chatclient.New(*voiceURL)
		xzCycle.Voice = func() error {
			// r39：会话先起来，屏幕再出现。Start 是本地 HTTP（几毫秒），
			// 返回的就是真实状态，直接拿去画第一帧 —— 不用先假装「在听」，
			// 也不会出现「页面在聊天、会话没起来」的空窗。
			st, err := chatC.Start()
			if err != nil {
				return fmt.Errorf("语音会话没起来: %w", err)
			}
			chatOn.Store(st.Active)
			chatStartedAt.Store(time.Now().UnixMilli())
			chatSeq.Store(int64(st.Seq))
			userLeftChat.Store(false) // 新一场开始，清掉上一场残留的「用户离开」
			r.SetChat(render.ChatInfo{
				Active: st.Active, Phase: st.Phase, You: st.You, Bot: st.Bot,
				Idle: st.Idle, Rounds: st.Rounds, Reason: st.Reason,
				ActivationCode: st.ActivationCode,
			})
			r.SetPage("chat")
			return nil
		}
		xzCycle.VoiceExit = func() error {
			userLeftChat.Store(true) // 用户按电源键 / 点了退出，这是真的离开
			chatOn.Store(false)
			_, err := chatC.Stop()
			return err
		}
	}
	if arb != nil {
		xzCycle.Kick = func() { arb.Kick() }
		xzCycle.ExternalActive = func() bool { return arb.ClaimActive("xiaozhi") }
	}

	// r39：屏幕和会话共用一个真相源 —— akuzhi 的 /session。
	// 500ms 一次（几百字节），两个方向都往同一处收敛：
	//   会话没了 → 聊天页立刻走。原来是 800ms 轮询 + 故意留 1.5 秒看原因，
	//              结果小智已经睡了、屏幕还赖在聊天页；
	//   页面走了 → 会话立刻停。原来页面不在聊天页就直接跳过轮询，
	//              会话能在时钟页自己聊到静默超时，麦克风一直开着。
	if chatC != nil {
		go func() {
			fails := 0
			for {
				time.Sleep(500 * time.Millisecond)
				st, err := chatC.Poll()
				if err != nil {
					if r.Page() == "chat" {
						// akuzhi 没在跑：别把屏幕永久停在聊天页
						if fails++; fails >= 3 {
							log.Printf("聊天会话取不到状态(%v)，回时钟", err)
							chatOn.Store(false)
							r.SetPage("clock")
							fails = 0
						}
					}
					continue
				}
				fails = 0
				p := r.Page()
				// Start 到 SetPage 之间只有微秒，但轮询正好插进来就会看到
				// 「会话起来了、页面还在时钟」的中间态，别把它当孤儿收掉。
				fresh := time.Since(time.UnixMilli(chatStartedAt.Load())) < 1500*time.Millisecond

				if !st.Active && p == "chat" && fresh {
					continue // Start 之前的旧快照，等下一拍
				}

				chatOn.Store(st.Active)
				switch {
				case p == "chat":
					r.SetChat(render.ChatInfo{
						Active: st.Active, Phase: st.Phase, You: st.You, Bot: st.Bot,
						Idle: st.Idle, Rounds: st.Rounds, Reason: st.Reason,
						ActivationCode: st.ActivationCode,
					})
					if !st.Active {
						// 静默超时 / 云端断链：会话一停，屏幕同一拍就走
						log.Printf("会话已结束(%s)，回时钟", st.Reason)
						r.SetPage("clock")
					}
				case p == "music":
					// 点歌期间挂在音乐页等歌放完；chatOn 决定放完回聊天还是回时钟
					r.SetChat(render.ChatInfo{
						Active: st.Active, Phase: st.Phase, You: st.You, Bot: st.Bot,
						Idle: st.Idle, Rounds: st.Rounds, Reason: st.Reason,
						ActivationCode: st.ActivationCode,
					})
				default:
					// r45：只有「用户主动离开」才收会话。
					// 旧逻辑是「页面不在 chat 且会话还活着」就直接 Stop —— 云端
					// MCP 一条 Screen.SetPage("blank") 就能把正在讲的睡前故事掐断
					// （现场 20:11:45 下发、20:11:46 会话即被判死，之后屏幕全黑）。
					// 程序切页（云端 / 播放器 / 电台）不该有杀死会话的权力。
					if st.Active && !fresh {
						if userLeftChat.Swap(false) {
							log.Printf("用户离开聊天页，结束残留会话")
							chatOn.Store(false)
							go func() { _, _ = chatC.Stop() }()
						} else if p == "radio" || p == "test" || p == "pet" {
							// 别人的切页请求：会话还在，屏幕必须回到聊天，
							// 否则用户面对无关页面，喊也没有反馈。
							// r65：duck 是用户主动进的复读鸭页，不拉回（切页钩子已收尾会话）。
							log.Printf("聊天中被切到 %s 页，拉回聊天页（会话保持）", p)
							r.SetPage("chat")
						}
					}
				}
			}
		}()
	}

	// ---- r65：复读鸭（宝宝陪伴）----
	// 进入 duck 页：停掉占着喇叭的音乐 / 电台，收尾聊天会话，再让 akuzhi
	// 切到本地复读模式（宝宝说话 → 停顿 → 变调复读 + 屏幕鸭子跳舞）；
	// 离开 duck 页立即退出复读。页面切换统一走 Renderer.SetPage，所以挂在
	// OnPage 钩子上，Web 按钮、语音指令、电源键轮转三条入口都覆盖。
	// 电源键顺序：时钟 → 机器人 → 小智 → 复读鸭 → 时钟（在「小智」后面）。
	r.SetOnPage(func(old, p string) {
		if p == "duck" {
			userLeftChat.Store(true)
			chatOn.Store(false)
			go func() {
				if chatC == nil {
					r.SetDuck(render.DuckInfo{Err: "语音服务未启用"})
					return
				}
				// 先把占用声卡的播放器停掉
				if mp.State().Playing {
					_ = mp.Stop()
				}
				if rp.Status().Playing {
					rp.Stop()
				}
				_, _ = chatC.Stop()
				if r.Page() != "duck" {
					return
				}
				st, err := chatC.DuckStart()
				if r.Page() != "duck" {
					_, _ = chatC.DuckStop()
					return
				}
				if err != nil {
					r.SetDuck(render.DuckInfo{Active: false, State: "offline", Err: err.Error()})
					log.Printf("[duck] 启动失败: %v", err)
					return
				}
				r.SetDuck(render.DuckInfo{Active: st.Active, State: st.State, Count: st.Count, Err: st.Error})
				log.Printf("[duck] 进入复读鸭页（本地复读，不占云端流量）")
			}()
		} else if old == "duck" {
			if chatC != nil {
				go func() {
					_, _ = chatC.DuckStop()
					if r.Page() != "duck" {
						r.SetDuck(render.DuckInfo{})
					}
				}()
			} else {
				r.SetDuck(render.DuckInfo{})
			}
			log.Printf("[duck] 离开复读鸭页")
		}
	})
	if chatC != nil {
		// 电源键轮转接入复读鸭站（接在小智后面）
		xzCycle.DuckEnter = func() error { r.SetPage("duck"); return nil }
		xzCycle.DuckExit = func() error { r.SetPage("clock"); return nil }
		// 复读鸭页状态轮询：400ms 一次，只在停留在 duck 页时发请求。
		go func() {
			fails := 0
			last := ""
			var lastTry time.Time
			for {
				time.Sleep(400 * time.Millisecond)
				if r.Page() != "duck" {
					fails = 0
					last = ""
					continue
				}
				st, err := chatC.DuckPoll()
				if err != nil {
					if fails++; fails >= 3 {
						cur := r.Duck()
						if cur.Active || cur.State != "offline" {
							r.SetDuck(render.DuckInfo{Active: false, State: "offline", Count: cur.Count, Err: "语音服务未就绪"})
						}
					}
					continue
				}
				fails = 0
				if r.Page() != "duck" {
					continue
				}
				// 自愈：akuzhi 重启 / 刚切到复读鸭页时可能还没进入复读模式，
				// 屏幕还停在 duck 页就每 2 秒主动拉一次（不会重复打断已开启的）。
				if !st.Active && st.Error == "" && time.Since(lastTry) > 2*time.Second {
					lastTry = time.Now()
					if ns, e := chatC.DuckStart(); e == nil {
						st = ns
					}
				}
				next := render.DuckInfo{Active: st.Active, State: st.State, Count: st.Count, Err: st.Error}
				if next.Active && next.State == "" {
					next.State = "listening"
				}
				r.SetDuck(next)
				key := fmt.Sprintf("%v|%s|%d|%s", next.Active, next.State, next.Count, next.Err)
				if key != last {
					last = key
					switch {
					case !next.Active && next.Err != "":
						log.Printf("[duck] 状态: 未连接（%s）", next.Err)
					case next.State == "talking":
						log.Printf("[duck] 宝宝说完 → 开始复读 + 鸭子跳舞（第 %d 次）", next.Count)
					case next.State == "hearing":
						log.Printf("[duck] 听到宝宝说话，正在录音")
					case next.State == "listening":
						log.Printf("[duck] 待机，等宝宝说话")
					}
				}
			}
		}()
	}

	// ---- M5 / M14：屏幕不是触摸屏，机身按键直接用来逗机器人 ----
	// 电源键只监听不独占（系统 HandlePowerKey=ignore）；音量键在机器人页
	// 才 EVIOCGRAB，其它页面完全交还 aku_volum，音量行为不变。
	keys := input.New(*keysConf, func(a input.Action) {
		switch a.Do {
		case "toggle":
			// M14：时钟 → 机器人 → 小智 → 时钟。小智那站由 Cycle 负责启停，
			// 屏幕被更高优先级功能占用时它自己会拒绝，这里不再重复判断。
			if _, err := xzCycle.Next(); err != nil {
				log.Printf("物理按键: 轮转未执行: %v", err)
			}
		case "back":
			if !r.Suspended() {
				if r.Page() == "chat" {
					userLeftChat.Store(true) // 返回键同样是用户主动离开
				}
				r.SetPage("clock")
			}
		case "uac":
			// M20-r2：电源键四连击切换 USB 声卡直放（替代 sys_boot 的 GAudio 页）。
			// 启动时走仲裁器的 StartClaim，先让电台等同资源服务退出。
			var err error
			if uacMgr.Running() {
				err = uacMgr.Stop()
				if err == nil {
					log.Printf("物理按键: USB 声卡直放已停止")
				}
			} else if arb != nil {
				_, err = arb.StartClaim("uac")
			} else {
				err = uacMgr.Start()
			}
			if err != nil {
				log.Printf("物理按键: USB 声卡直放切换失败: %v", err)
			}
		case "pat", "talk", "play", "feed", "random":
			// 小智占着屏幕和喇叭时别在后台偷偷逗机器人：互动没声音、
			// 画面也看不见，只会白改养成数值。
			if xzCycle.Station() == "xiaozhi" {
				log.Printf("物理按键: 小智占屏，忽略机器人互动")
				return
			}
			if _, err := buddy.Interact(a.Do); err != nil {
				log.Printf("物理按键互动失败: %v", err)
			}
		case "music_toggle":
			// M21-r6：放音乐时头顶电源键就是暂停 / 继续（暂停态 Playing 仍为 true）。
			if err := mp.TogglePause(); err != nil {
				log.Printf("物理按键: 暂停 / 继续失败: %v", err)
			}
		case "music_next", "music_prev":
			// 机身音量键双击切歌：设备端自己解析下一首并推流，浏览器不在线也能用。
			delta := 1
			if a.Do == "music_prev" {
				delta = -1
			}
			if err := mp.Skip(delta); err != nil {
				log.Printf("物理按键: 切歌失败: %v", err)
			}
		case "volup", "voldown", "music_volup", "music_voldown":
			// 放音乐时音量键已被本机独占，步长改为 1 且只调本机 amixer；
			// 非音乐场景沿用原 ±3（系统 aku_volum 被独占时才走这里）。
			step := 3
			if strings.HasPrefix(a.Do, "music_") {
				step = 1
			}
			v, err := control.GetVolume()
			if err != nil {
				log.Printf("物理按键: 读音量失败 %v", err)
				return
			}
			if a.Do == "volup" || a.Do == "music_volup" {
				v += step
			} else {
				v -= step
			}
			if err := control.SetVolume(v); err != nil {
				log.Printf("物理按键: 调音量失败 %v", err)
			} else {
				refreshVolume()
			}
		}
	}, func() bool { return r.Page() == "pet" })
	// M21-r6：音乐播放期间接管音量键 / 电源键做播放器控制。
	keys.SetMusicAware(func() bool { return mp.State().Playing })
	// 非机器人页音量键归系统 aku_volum；这里只借事件触发一次重读，
	// 不改变原本的按键行为，也不会 EVIOCGRAB。
	keys.OnRawKey = func(k string) {
		if k == "volup" || k == "voldown" {
			refreshVolume()
		}
	}

	go func() {
		if l, from, err := rp.List(false); err != nil {
			log.Printf("电台表加载失败: %v", err)
		} else {
			log.Printf("电台表: %s 来源=%s 频道=%d 更新=%s",
				l.RadioName, from, len(l.Channels), l.UpdateTime)
		}
	}()

	log.Printf("akucenter build=%s fb=%s virtual=%v flip_y=%v theme=%s brightness=%d seconds=%v font=%s station=%s addr=%s sys_interval=%s",
		buildTime, *fbPath, dev.IsVirtual(), *flipY, r.Theme(), r.Brightness(), r.Seconds(),
		*fontCN, *station, *addr, *sysInterval)

	// 天气与系统信息各自定时刷新，渲染循环不跑外部命令。
	// M20-r2：开机联网慢时 nmc.cn 的 DNS 会先失败，旧逻辑要空等 10 分钟
	// 才重试；现在首次成功前 3s→6s→…→30s 一直重试，拿到数据才进入
	// 正常的 10 分钟周期。屏幕天气的变化会自动进 staticKey 触发整屏重绘。
	if !*mock {
		go w.Run(*refresh, *weatherRetry, *weatherMaxRetry, log.Printf)
	}
	go func() {
		for {
			r.SetSys(sysinfo.Read())
			time.Sleep(*sysInterval)
		}
	}()
	// M20：音量单独高频轮询，不跟 30 秒的 CPU / 内存采样绑在一起。
	// amixer 实测单次约 20ms，1 秒一次对 Cortex-A8 基本无感；按键与 Web
	// 改动另外有即时触发，所以这里只是兜住外部 amixer / 小智等路径。
	go func() {
		for {
			time.Sleep(*volInterval)
			v, ok := readVolume()
			if !ok {
				continue
			}
			if v > 0 {
				// 音量已被调回来，之前的「主动静音」标记不再适用。
				ctl.ClearUserMute()
				continue
			}
			// 音乐正在播却掉到 0 档：几乎都是 aku_volum 把电源键短按
			// 当成静音切换（真机 1 秒内反复 40↔0 十几次）。
			// 用户自己经 /api/volume 静音时不顶回去。
			if mp.State().Playing && !ctl.UserMuted() {
				if _, to, changed, err := volGuard.Ensure(); err == nil && changed {
					log.Printf("[volume] 播放中功放掉到 0 档（-∞dB），自动恢复到 %d 档", to)
					refreshVolume()
				}
			}
		}
	}()

	// 渲染循环：画布复用 + 静态底图缓存 + 脏行刷屏。
	// 常规帧只重画秒数并刷 27 行，不再每秒整屏栅格化 + 全屏写 fb0。
	c := fb.NewCanvas()
	renderDone := make(chan struct{})
	go func() {
		first := true
		for {
			t0 := time.Now()
			if r.Page() == "music" {
				// M21：每帧刷新歌词行与进度。屏幕跟着设备播放计时走，
				// 不依赖控制端浏览器的 audio 时钟；关掉页面也能继续显示。
				setMusicFrame(r, mp)
			}
			// M8 抢屏优化：显存被别的进程改过就立刻仲裁，而不是等下一次
			// 1 秒探测。小智启动的那一帧就会让出屏幕，不会两边交替刷屏。
			y0, y1 := r.Draw(c, time.Now())
			if y0 <= y1 {
				ft := time.Now()
				if err := dev.FlushRows(c, y0, y1); err != nil {
					log.Printf("刷屏失败: %v", err)
				}
				r.NoteFlush(float64(time.Since(ft).Microseconds()) / 1000.0)
			}
			if first {
				first = false
				st := r.Stats()
				log.Printf("首帧完成，绘制 %.2f ms / 刷屏 %.2f ms / 帧周期 %.2f ms",
					st.DrawMs, st.FlushMs, float64(time.Since(t0).Microseconds())/1000.0)
				if *dump != "" {
					if b, err := c.PNG(); err == nil {
						_ = os.WriteFile(*dump, b, 0o644)
						log.Printf("预览图已保存: %s", *dump)
					}
				}
				if *once {
					close(renderDone)
					return
				}
			}
			// 伙伴页 12fps；M16 时钟页跟着右下角动画的帧率（10fps）；
			// 其余页面保持原来的 1 秒一帧。动画关掉后自动退回 1 秒。
			d := *interval
			switch {
			case r.Page() == "pet":
				d = render.PetFrameInterval
			case r.Page() == "clock" && r.AnimOn():
				d = r.AnimInterval()
			case r.Page() == "radio" && r.Radio().Playing && r.RadioMarquee():
				// M20 彩色跑马灯按 10fps 滚动才顺滑；台名走动态层局部刷新，
				// 不会触发整屏重建，代价只有多刷 44~100 这几十行。
				d = 100 * time.Millisecond
			case r.Page() == "music" && mp.State().Playing:
				// M21：歌名流光 10fps + LRC 当前行，只刷 44~116 行。
				d = 100 * time.Millisecond
			case r.Page() == "duck" && r.Duck().Active:
				// r65：复读鸭 10fps 动画（蹦跳 / 扇翅膀 / 音符 / 气泡）。
				d = 100 * time.Millisecond
			}
			// 等待切成几段，段间检查 /dev/fb0 有没有被别的进程改过。
			// r52：拆几段按帧率分档 —— 10fps 的动态页只查 1 次（抢屏延迟约
			// 100ms，人眼无感），1fps 的静态页仍查 3 次（延迟 333ms），
			// 配合 ForeignWrote 内部的 1/4 抽样，这块开销从约 12% 降到 1% 出头。
			checks := 1
			if d >= 300*time.Millisecond {
				checks = 3
			}
			step := d / time.Duration(checks)
			for i := 0; i < checks; i++ {
				select {
				case <-volWake: // M20：音量变了，立刻重画底栏，不等下一帧
					i = checks // 让本轮等待提前结束
				case <-time.After(step):
				}
				if i >= checks {
					break
				}
				if arb != nil && !r.Suspended() && dev.ForeignWrote() && arb.Kick() {
					log.Printf("检测到 /dev/fb0 被其他进程写入，立即重新仲裁")
					break
				}
			}
		}
	}()

	if *once {
		<-renderDone
		return
	}

	srv := &webserver.Server{
		Dev: dev, Rend: r, Addr: *addr, FBPath: *fbPath,
		Start: time.Now(), City: *station, CNFont: *fontCN,
		Control: ctl, Radio: rp, Arb: arb, Pet: buddy,
		Xiaozhi: xzCycle.State,
		// r39：实时通道要读音乐播放器的界面版本 / 频谱 / 播放状态
		Music: mp,
		// r21：前端目录存在时用它，否则全走内嵌
		AssetsDir: *wwwDir,
		// r40：会话结束由 akuzhi 主动推——屏幕和声音同一拍收，
		// 不再等 500ms 轮询那一拍（轮询仍留着兜底 akuzhi 直接挂掉的情况）。
		OnChatClosed: func(reason string, seq int) bool {
			if chatC == nil || int64(seq) != chatSeq.Load() || r.Page() != "chat" {
				return false
			}
			log.Printf("会话已结束(%s)，推送回时钟", reason)
			chatOn.Store(false)
			r.SetPage("clock")
			return true
		},
		OnUIChange: func(t string, b int) {
			if err := saveUIConf(*uiConf, t, b); err != nil {
				log.Printf("保存界面配置失败: %v", err)
			}
		},
	}
	// 同一套路由挂两个端口：:8090 是 Go 控制台，:8080 保持老 akumanager 的
	// API 路径不变，旧书签 / 旧脚本不用改。老服务还占着端口时只记一条日志。
	if *wwwDir != "" {
		if _, err := os.Stat(filepath.Join(*wwwDir, "index.html")); err == nil {
			log.Printf("[web] 前端走磁盘目录 %s（改文件即生效，无需重编）", *wwwDir)
		} else {
			log.Printf("[web] 前端走内嵌资源（%s 下没有 index.html）", *wwwDir)
		}
	}
	mux := srv.Routes()
	keys.Register(mux)
	xzCycle.Register(mux)
	uacMgr.Register(mux)
	// M21-r31：关机 / 重启前先停播放。systemd 下电时虽然会发 SIGTERM，
	// 但 akuplayer 若还占着 ALSA 设备，关机流程要等到单元超时才强杀，
	// 表现为「点了关机，画面又亮了几秒」。先停掉播放，声卡立刻释放。
	ctl.OnPower = func(action string) error {
		if err := mp.Stop(); err != nil {
			log.Printf("[power] 停播放失败（继续执行 %s）: %v", action, err)
		}
		return nil
	}
	mp.Register(mux) // M21：搜索 / 音源 / 代理 / 播放控制

	// M23-r50：小智设备绑定。akuzhi 只监听 127.0.0.1:8099，控制台从这里
	// 代理出去：GET 读验证码，POST 立刻重问官方 OTA（绑定后点一下就生效）。
	if chatC != nil {
		mux.HandleFunc("/api/activation", func(w http.ResponseWriter, r *http.Request) {
			var body []byte
			var err error
			if r.Method == http.MethodPost {
				body, err = chatC.RefreshActivation()
			} else {
				body, err = chatC.Activation()
			}
			if err != nil {
				http.Error(w, "小智服务未就绪: "+err.Error(), http.StatusBadGateway)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write(body)
		})

		// M23-r51：小智接入概况 —— 连接 / 会话 / 绑定 / MCP 一次读全，
		// 控制台「设备」页的首屏信息就靠这一条。
		mux.HandleFunc("/api/xiaozhi", func(w http.ResponseWriter, r *http.Request) {
			body, err := chatC.Status()
			if err != nil {
				http.Error(w, "小智服务未就绪: "+err.Error(), http.StatusBadGateway)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write(body)
		})

		// MCP 接入点：GET 读状态与当前地址，POST 换地址（akuzhi 保存并热重连）。
		mux.HandleFunc("/api/mcp", func(w http.ResponseWriter, r *http.Request) {
			var body []byte
			var err error
			if r.Method == http.MethodPost {
				var raw []byte
				raw, err = io.ReadAll(io.LimitReader(r.Body, 1<<16))
				if err != nil {
					http.Error(w, "请求体读取失败: "+err.Error(), http.StatusBadRequest)
					return
				}
				body, err = chatC.SetMCP(raw)
			} else {
				body, err = chatC.MCP()
			}
			if err != nil {
				http.Error(w, err.Error(), http.StatusBadGateway)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write(body)
		})
	}

	// M22-r27：配网热点与 captive portal。
	// SSID / 上次结果落在 -ui-conf 同目录（安装目录），重启后热点名不变。
	hs := hotspot.New(hotspot.Config{
		Prefix:  filepath.Dir(*uiConf),
		Connect: netcfg.Connect,
		Scan:    netcfg.Scan,
		Saved:   netcfg.Saved,
		Forget:  netcfg.Forget,
		Logf:    log.Printf,
	})
	hs.Register(mux)
	var handler http.Handler = mux
	hsCtx, hsCancel := context.WithCancel(context.Background())
	if *enableHotspot {
		// Wrap 放在最外层：热点开着时，除了配网页和四个配网接口，
		// 其它请求（含手机的连通性探测）一律 302 到 /portal。
		handler = hs.Wrap(handler)
		go hs.Run(hsCtx)
	} else {
		log.Printf("[hotspot] 已按 -hotspot=false 关闭")
	}
	keys.Start()
	// r37：镜像卡住的另一条路径是「连接池被半死连接占满」。
	// 页面长期开着、WiFi 掉过又回来时，浏览器那边已经放弃的 keep-alive
	// 连接在服务端不会自己消失，攒够 6 条这个源的并发上限就再也发不出新请求。
	// 只给读头 / 空闲加超时，不设 WriteTimeout —— 音频代理是边读边写，
	// 写超时会把正常播放掐断。
	srvTo := func(addr string) *http.Server {
		return &http.Server{
			Addr:              addr,
			Handler:           handler,
			ReadHeaderTimeout: 10 * time.Second,
			IdleTimeout:       60 * time.Second,
		}
	}
	httpServer := srvTo(*addr)
	go func() {
		if err := httpServer.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			log.Fatalf("Web 服务: %v", err)
		}
	}()
	if *legacyPort != "" && *legacyPort != *addr {
		go func() {
			legacy := srvTo(*legacyPort)
			if err := legacy.ListenAndServe(); err != nil && err != http.ErrServerClosed {
				log.Printf("兼容端口 %s 未启用（多半是老 akumanager 仍占用）: %v", *legacyPort, err)
			} else {
				log.Printf("兼容端口就绪: http://<设备IP>%s （akumanager 旧 API）", *legacyPort)
			}
		}()
	}
	log.Printf("Web 控制台就绪: http://<设备IP>%s", *addr)

	sig := make(chan os.Signal, 1)
	signal.Notify(sig, syscall.SIGINT, syscall.SIGTERM)
	<-sig
	hsCancel()
	hs.Stop() // 别把 akuap0 和 hostapd 留在系统里
	log.Printf("收到退出信号，关闭帧缓冲")
}

const fallbackFont = "/opt/aku/showtime/simfang.ttf"

// pickCNFont 优先用黑体：仿宋笔画 1px，在贴了深色镜片的屏上几乎看不见，
// HarmonyOS Sans / Droid Sans Fallback 是无衬线黑体，笔画实心，接近数字字体的观感。
func pickCNFont() string {
	for _, p := range []string{
		"/opt/aku/xiaozhi/font/HarmonyOS_Sans_SC_Regular.ttf",
		"/usr/share/fonts/truetype/droid/DroidSansFallbackFull.ttf",
		fallbackFont,
	} {
		if _, err := os.Stat(p); err == nil {
			return p
		}
	}
	return fallbackFont
}

// toRadioInfo 把收音机状态转成渲染层需要的结构；Started 单独传入，
// 让屏幕自己每秒算已播时长，不必每秒回调一次。
func toRadioInfo(st radio.State, started time.Time) render.RadioInfo {
	return render.RadioInfo{
		Playing: st.Playing, Name: st.Name, Format: st.Format,
		Source: st.Source, Status: st.Status, Error: st.Error,
		Backend: st.Backend, Index: st.Index, Total: st.Total,
		Started: started, UpdateTime: st.UpdateTime,
	}
}

// M21：平台代码 → 屏幕上的中文名。
var musicPlatformNames = map[string]string{
	"wy": "网易云", "tx": "QQ音乐", "kg": "酷狗",
	"kw": "酷我", "mg": "咪咕", "qs": "汽水",
}

// toMusicInfo 把播放器状态转成渲染层结构。歌词行逐条转换，
// 避免 render 反向依赖 music 包。
func toMusicInfo(st music.State) render.MusicInfo {
	v := render.MusicInfo{
		Playing: st.Playing, Paused: st.Paused, Buffering: st.Buffering, Status: st.Status,
		CachePct: st.CachePct, Error: st.Error, Elapsed: st.Elapsed, Duration: st.Duration,
		LineIdx: st.LineIdx, LyricAt: st.LyricAt, Source: "在线音乐",
	}
	if st.Song != nil {
		v.Name = st.Song.Name
		v.Singer = st.Song.Singer
		v.Album = st.Song.Album
		v.Quality = st.Song.Quality
		if n, ok := musicPlatformNames[st.Song.Source]; ok {
			v.Source = n
		}
	}
	v.Lines = make([]render.MusicLyricLine, 0, len(st.Lines))
	for _, l := range st.Lines {
		v.Lines = append(v.Lines, render.MusicLyricLine{Time: l.Time, Text: l.Text})
	}
	return v
}

// setMusicFrame 给渲染层喂一帧完整状态：播放中才附带实时频谱，
// 暂停/停止时律动柱自然归零落下去。
func setMusicFrame(r *render.Renderer, mp *music.Player) {
	st := mp.State()
	v := toMusicInfo(st)
	if st.Playing && !st.Paused {
		v.Spectrum = mp.Spectrum()
	}
	r.SetMusic(v)
}

func loadStation(path string) string {
	for _, p := range []string{path, "/opt/aku/akutq_city.conf"} {
		if b, err := os.ReadFile(p); err == nil {
			s := strings.TrimSpace(string(b))
			// 原厂文件是 "city_code=DwzZf" 这种 key=value，不是裸站点码
			if i := strings.IndexAny(s, "=:"); i >= 0 {
				s = strings.Trim(strings.TrimSpace(s[i+1:]), `"'`)
			}
			if s != "" {
				return s
			}
		}
	}
	return "DwzZf" // 广州，与原厂默认一致
}

// loadUIConf 恢复上次在 Web 上调过的显示参数；命令行显式给的值不覆盖。
func loadUIConf(path string, theme *string, bright *int, seconds *bool) {
	explicit := map[string]bool{}
	flag.Visit(func(f *flag.Flag) { explicit[f.Name] = true })
	b, err := os.ReadFile(path)
	if err != nil {
		return
	}
	for _, line := range strings.Split(string(b), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		i := strings.IndexByte(line, '=')
		if i < 0 {
			continue
		}
		k, v := strings.TrimSpace(line[:i]), strings.TrimSpace(line[i+1:])
		switch k {
		case "theme":
			if !explicit["theme"] {
				*theme = v
			}
		case "brightness":
			if !explicit["brightness"] {
				if n, e := strconv.Atoi(v); e == nil {
					*bright = n
				}
			}
		case "seconds":
			if !explicit["seconds"] {
				if bv, e := strconv.ParseBool(v); e == nil {
					*seconds = bv
				}
			}
		}
	}
	log.Printf("已载入界面配置: %s", path)
}

func saveUIConf(path, theme string, bright int) error {
	if path == "" {
		return nil
	}
	content := fmt.Sprintf("theme=%s\nbrightness=%d\n", theme, bright)
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, []byte(content), 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}
