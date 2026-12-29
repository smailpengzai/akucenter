// akuzhi —— 小智语音客户端（M23 重构版）。
//
// 它只做三件事：连官方 xiaozhi v1 服务、把麦克风的话送上去、把服务端的
// 回答放出来；识别出的文本由 internal/voice 映射成本机 akucenter 的动作，
// 于是「放一首歌」「音量大一点」「看看磁盘」都能用嘴说。
//
// 触发方式：POST /ask、命令行 -ask、或者往 stdin 敲一下回车。
package main

import (
	"bufio"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"akucenter/internal/voice"
)

func main() {
	var (
		dir      = flag.String("dir", "/opt/aku/akucenter", "安装目录（bin/akuzhi-audio 所在）")
		apiBase  = flag.String("api", "http://127.0.0.1:80", "本机 akucenter 控制面")
		otaURL   = flag.String("ota", voice.DefaultOTA, "OTA 接口")
		wsURL    = flag.String("ws", "", "直接指定 ws 地址（留空则走 OTA）")
		token    = flag.String("token", "", "直接指定 token（留空则走 OTA）")
		deviceID = flag.String("device-id", "", "设备号，默认取 wlan0 MAC")
		bw       = flag.String("bw", "mb", "opus 带宽：nb / mb / wb / full")
		once     = flag.Bool("ask", false, "启动后立刻问一次")
		autoWake = flag.Bool("auto-wake", false, "常驻 VAD 自动唤醒（默认关，只认电源键）")
		httpAddr = flag.String("http", "127.0.0.1:8099", "触发用 HTTP 监听地址，空则不监听")
		mcpURL   = flag.String("mcp", "", "小智 MCP 接入点 wss://api.xiaozhi.me/mcp/?token=…；留空则取 mcp.json，其次 AKUZHI_MCP")
		timeout  = flag.Duration("timeout", 18*time.Second, "单次问答超时")
		sessIdle = flag.Duration("session-idle", envDur("AKUZHI_SESSION_IDLE", voice.SessionIdle),
			"连续对话「双方都长时间没动静」的兜底退出时长，默认 30m；正常退出只认用户按键 / 小智连接断开")
		verbose = flag.Bool("v", true, "打印详细日志")
	)
	flag.Parse()
	if !*verbose {
		log.SetOutput(io.Discard)
	}
	// 毫秒：会话退出要和屏幕的「推送回时钟」对齐看，秒级不够
	log.SetFlags(log.Ltime | log.Lmicroseconds)

	mac := *deviceID
	if mac == "" {
		mac = readMAC()
	}
	cid := readClientID(*dir)

	cfg := voice.Config{
		OTAURL: *otaURL, WSURL: *wsURL, Token: *token,
		DeviceID: mac, ClientID: cid, Dir: *dir, APIBase: *apiBase,
		Bandwidth: *bw, AskTimeout: *timeout, AutoWake: *autoWake, SessionIdle: *sessIdle,
	}
	log.Printf("设备号 %s，客户端 UUID %s", mac, cid)

	cli, err := voice.New(cfg)
	if err != nil {
		log.Fatalf("初始化失败: %v", err)
	}
	cli.OnState = func(st voice.State) {
		if st.Busy || st.LastText != "" {
			// 状态变化留给屏/HTTP 用，这里只打呼吸线
		}
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	go cli.Run(ctx)

	/* 本地 MCP：让云端直接调「搜索/播放」，不再让它的曲库去猜。
	 *
	 * r51：地址在控制台「设备」页可改，落在 <dir>/mcp.json，保存即热重连。
	 * 取值优先级：-mcp 参数（临时覆盖） > mcp.json（网页保存的） > AKUZHI_MCP。
	 * 首次启动若只有 AKUZHI_MCP，会把它导入 mcp.json —— 否则用户改完网页、
	 * 一重启又被旧 env 顶回去。 */
	mcpURLVal, mcpSrc := strings.TrimSpace(*mcpURL), "flag"
	if mcpURLVal == "" {
		if c := voice.LoadMCPConfig(*dir); c.URL != "" {
			mcpURLVal, mcpSrc = c.URL, "config"
		} else if e := strings.TrimSpace(os.Getenv("AKUZHI_MCP")); e != "" {
			mcpURLVal, mcpSrc = e, "env"
			if err := voice.SaveMCPConfig(*dir, voice.MCPConfig{URL: e, Source: "env"}); err != nil {
				log.Printf("[mcp] 导入 %s 失败: %v", voice.MCPConfigPath(*dir), err)
			} else {
				log.Printf("[mcp] 已把 AKUZHI_MCP 写入 %s", voice.MCPConfigPath(*dir))
			}
		}
	}
	mcpClient := voice.NewMCP(mcpURLVal, cli.API())
	go mcpClient.Run()
	log.Printf("[mcp] 接入点(%s) %s", mcpSrc, voice.MaskMCP(mcpURLVal))

	startedAt := time.Now()
	if *httpAddr != "" {
		go serveHTTP(*httpAddr, cli, serverDeps{
			mcp: mcpClient, dir: *dir, mac: mac, cid: cid, ota: *otaURL, started: startedAt,
		})
	}

	// stdin 回车触发 / 也行（ssh 上调试最省事）
	go func() {
		sc := bufio.NewScanner(os.Stdin)
		for sc.Scan() {
			if err := cli.Ask(); err != nil {
				fmt.Println("触发失败:", err)
			}
		}
	}()

	if *once {
		// 等连接就绪再问：最多等 12 秒
		for i := 0; i < 120; i++ {
			if cli.State().Connected {
				break
			}
			time.Sleep(100 * time.Millisecond)
		}
		if !cli.State().Connected {
			log.Fatalf("连不上小智服务")
		}
		if err := cli.Ask(); err != nil {
			log.Printf("问答失败: %v", err)
		}
		// 留出时间让「点歌/电台」这类排到 TTS 之后的动作真正跑完，
		// 否则 -ask 一退出就把 goroutine 带走了（现场踩过）。
		time.Sleep(3500 * time.Millisecond)
		st := cli.State()
		fmt.Printf("识别=%q 回答=%q\n", st.LastText, st.LastSay)
		if st.LastText == "" {
			os.Exit(1)
		}
		return
	}

	sig := make(chan os.Signal, 1)
	signal.Notify(sig, syscall.SIGINT, syscall.SIGTERM)
	<-sig
	cancel()
}

// serverDeps 是只读控制台接口需要的额外依赖（除语音客户端之外）。
type serverDeps struct {
	mcp     *voice.MCP
	dir     string
	mac     string
	cid     string
	ota     string
	started time.Time
}

func serveHTTP(addr string, cli *voice.Client, d serverDeps) {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /ask", func(w http.ResponseWriter, r *http.Request) {
		// 按键触发要立刻返回，不能把调用方（akucenter 的按键回调）卡 30 秒
		if r.URL.Query().Get("async") != "" {
			go func() {
				if err := cli.Ask(); err != nil {
					log.Printf("问答失败: %v", err)
				}
			}()
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "async": true})
			return
		}
		if err := cli.Ask(); err != nil {
			http.Error(w, err.Error(), http.StatusConflict)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(cli.State())
	})
	// GET /route?text=...&run=1 —— 本机调试：把一句话当识别结果跑本地意图，
	// 不用录测试音频就能核对「这句话会被怎么处理」。run=1 会真的执行。
	mux.HandleFunc("GET /route", func(w http.ResponseWriter, r *http.Request) {
		text := r.URL.Query().Get("text")
		run := r.URL.Query().Get("run") == "1"
		out, ok := cli.RouteText(text, run)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"text": text, "hit": ok, "say": out.Say, "hint": out.Hint,
			"local_only": out.LocalOnly, "ran": run && out.After != nil,
		})
	})
	mux.HandleFunc("GET /state", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(cli.State())
	})
	// M23-r50：设备绑定。GET 读状态，POST 立刻重问一次官方 OTA
	// （用户点「我已绑定」后不用等下一次 60 秒重连）。
	mux.HandleFunc("GET /activation", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(cli.Activation())
	})
	mux.HandleFunc("POST /activation/refresh", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(cli.RefreshActivation())
	})
	// M23-r51：控制台「小智」卡片一次读全 —— 连接 / 会话 / 绑定 / MCP，
	// 免得前端为这三类信息各发一条请求。
	mux.HandleFunc("GET /status", func(w http.ResponseWriter, r *http.Request) {
		mcpState := d.mcp.State()
		// 聚合接口只给脱敏值：完整地址（含 token）留给 GET /mcp，
		// 只在你点「显示」时按需拉一次，日常读页面不会把凭证带出来。
		delete(mcpState, "url")
		out := map[string]any{
			"state":      cli.State(),
			"session":    cli.Session(),
			"activation": cli.Activation(),
			"mcp":        mcpState,
			"version":    readVersion(d.dir),
			"device_id":  d.mac,
			"client_id":  d.cid,
			"ota_url":    d.ota,
			"started_at": d.started.Format("15:04:05"),
			"uptime_sec": int(time.Since(d.started).Seconds()),
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(out)
	})
	// 小智 MCP 接入点：GET 读状态与当前地址，POST 换地址并热重连。
	mux.HandleFunc("GET /mcp", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(d.mcp.State())
	})
	mux.HandleFunc("POST /mcp", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			URL string `json:"url"`
		}
		if err := json.NewDecoder(io.LimitReader(r.Body, 1<<16)).Decode(&body); err != nil {
			http.Error(w, "请求体解析失败: "+err.Error(), http.StatusBadRequest)
			return
		}
		u := strings.TrimSpace(body.URL)
		if err := voice.ValidMCPURL(u); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		if err := voice.SaveMCPURL(d.dir, u); err != nil {
			http.Error(w, "保存失败: "+err.Error(), http.StatusInternalServerError)
			return
		}
		if old := d.mcp.SetURL(u); old != u {
			log.Printf("[mcp] 接入点已更新：%s → %s", voice.MaskMCP(old), voice.MaskMCP(u))
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(d.mcp.State())
	})
	// ---- 连续对话（小屏聊天页）----
	// 进去就听，一直聊；静默 60 秒、云端断链、或者显式 stop 才退出。
	mux.HandleFunc("POST /session/start", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(cli.StartSession())
	})
	mux.HandleFunc("POST /session/stop", func(w http.ResponseWriter, r *http.Request) {
		cli.StopSession("用户结束")
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(cli.Session())
	})
	mux.HandleFunc("GET /session", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(cli.Session())
	})
	// ---- r65：复读鸭（宝宝陪伴，本地录音复读，不走云端）----
	mux.HandleFunc("POST /duck/start", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if err := cli.StartDuck(); err != nil {
			w.WriteHeader(http.StatusServiceUnavailable)
		}
		_ = json.NewEncoder(w).Encode(cli.DuckState())
	})
	mux.HandleFunc("POST /duck/stop", func(w http.ResponseWriter, r *http.Request) {
		cli.StopDuck()
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(cli.DuckState())
	})
	mux.HandleFunc("GET /duck/status", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(cli.DuckState())
	})
	log.Printf("触发接口 http://%s/ask", addr)
	if err := http.ListenAndServe(addr, mux); err != nil {
		log.Printf("触发接口启动失败: %v", err)
	}
}

func readMAC() string {
	for _, n := range []string{"wlan0", "eth0", "end0"} {
		b, err := os.ReadFile(filepath.Join("/sys/class/net", n, "address"))
		if err == nil {
			m := strings.TrimSpace(string(b))
			if m != "" && m != "00:00:00:00:00:00" {
				return m
			}
		}
	}
	return "02:00:00:00:00:01"
}

// readVersion 读安装目录的 VERSION（控制台展示 akuzhi 与整包是否同版）。
func readVersion(dir string) string {
	b, err := os.ReadFile(filepath.Join(dir, "VERSION"))
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(b))
}

// readClientID 读持久化的设备 UUID。第一次生成后一定要存下来：
// 服务端按 Client-Id 记设备，每次换 UUID 都会被当成新设备。
func readClientID(dir string) string {
	p := filepath.Join(dir, "akuzhi.id")
	if b, err := os.ReadFile(p); err == nil {
		if s := strings.TrimSpace(string(b)); len(s) >= 8 {
			return s
		}
	}
	id := newUUID()
	_ = os.MkdirAll(dir, 0o755)
	if err := os.WriteFile(p, []byte(id+"\n"), 0o644); err != nil {
		log.Printf("客户端 UUID 无法保存(%v)，本次临时使用 %s", err, id)
	}
	return id
}

func newUUID() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	s := hex.EncodeToString(b[:])
	return fmt.Sprintf("%s-%s-%s-%s-%s", s[0:8], s[8:12], s[12:16], s[16:20], s[20:32])
}

// envDur 读「秒数」形式的环境变量；没设或写错就用默认值。
// 静默时长这种要按现场调的量走环境变量，省得每次改都要重编。
func envDur(key string, def time.Duration) time.Duration {
	v := strings.TrimSpace(os.Getenv(key))
	if v == "" {
		return def
	}
	n, err := strconv.Atoi(v)
	if err != nil || n <= 0 {
		return def
	}
	return time.Duration(n) * time.Second
}
