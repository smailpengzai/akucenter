# AKU Center

给 AKU 桌面音箱（Allwinner sun4i 系列，ARMv7l 单核 Cortex-A8）用的第三方固件增强套件：
**一个 Go 静态二进制接管 162×132 小屏与功放，同时提供完整的 Web 控制台**，把原厂只能看时间/天气的小音箱改造成
「音乐播放器 + 网络电台 + 语音助手 + 养成系桌宠 + 配网门户 + 系统管理面板」。

- 代码仓库：<https://github.com/smailpengzai/akucenter>
- 当前版本：`M23-20261229-r65`（见 `deploy/bundle/VERSION`）
- 开发/验证环境：Ubuntu 24.04（交叉编译），真机 `192.168.0.108`（ARMv7l，494MB 内存）

> 本仓库只收录 **源码 + 运行时资源**（表情帧、音效 WAV、动画包、字体、配置与部署脚本），
> 不包含编译产物、安装包（`dist/`）、调试脚本与历史快照。

---

## 一、功能总览

| 模块 | 能力 |
|---|---|
| 屏幕渲染 | 直接 `mmap /dev/fb0`（162×132 RGB565）；纯 Go 栅格化中文字形（HarmonyOS Sans SC，仿宋缺字惰性回退）、数字字体（wwDigital）；时钟页、天气、农历、CPU/内存/电量/IP、跑马灯 |
| Web 控制台 | 单页应用（内嵌 `go:embed`，可被 `/opt/aku/akucenter/www` 磁盘目录热替换）；实时屏幕镜像（BMP/PNG）；WebSocket 状态推送；十段 EQ 曲线 + DSP 增强调音面板；支持手机访问 |
| 在线音乐 | 聚合 `wy / tx / kg / kw / mg / qs` 六家平台 + 自定义 JS 音源（星海、独家等）；搜索、排行榜、歌单、歌词、封面、EQ 十段调节 + **DSP 增强（前置增益 / 动态低音 / 立体声宽度 / 输出增益）**、频谱、队列预解析、跨端状态同步；**母带 / 全景声 / Hi-Res / 无损 FLAC 全音质取链** |
| 网络电台 | 电台表拉取 + 本地缓存、彩色台名跑马灯、与音乐播放器合并为统一播放控制 |
| 小智语音 | 独立进程 `akuzhi`（`xiaozhi v1` 协议）负责麦克风采集/唤醒/对话；识别文本映射为本机动作（点歌、调音量、查磁盘等），支持 MCP 工具与 OTA 激活 |
| 养成桌宠 | 程序化绘制的机器人伙伴（多种造型：Q 版 / 初音风 `miku` / 半写实 / 真实），60+ 表情与待机/抚摸/喂食/玩耍动作，15 种合成音效，等级与状态持久化 |
| 复读鸭（r65） | 陪伴宝宝的离线互动页：宝宝说一句、停嘴约 0.65 秒后，小黄鸭用宝宝原声（16k 原样回放 + 自适应增益，不变调不加速）复读一遍并蹦跳、扇翅膀、飘音符；本地音频桥完成，不走云端不耗流量；替换原黑屏页，电源键在「小智」后面，Web 按钮同位置 |
| 配网与热点 | 扫描/连接/保存 WiFi；连不上任何已保存网络时自建开放热点 `aku-XXXX` + captive portal（80 端口） |
| 系统管理 | 服务启停与资源互斥仲裁（`arbiter`）、音量守护、物理按键手势（电源键三态轮转 + 音量键）、USB 声卡直放（UAC）、磁盘/负载/温度查看 |
| 开机链路 | 独立开机动画播放器 `akuboot`（framebuffer 交接，避免与主进程抢屏）、开机硬件保障单元、一键安装/回滚 |

Web 控制台标签页：`control`（总控）、`music`（音乐）、`radio`（电台）、`pet`（桌宠）、`net`（网络）、`arb`（仲裁）、`info`（系统信息）。

---

## 二、目录结构

```
.
├── cmd/                        # 可执行程序入口
│   ├── akucenter/              #   主程序：fb 渲染 + HTTP 控制台 + 全部业务
│   ├── akuzhi/                 #   小智语音客户端（连官方 v1 服务，触发本机动作）
│   ├── akuboot/                #   独立开机动画播放器（先于 akucenter 运行）
│   ├── clockpreview/           #   本机预览/拼图工具（不部署）
│   ├── musicpreview/           #   音乐页渲染预览工具
│   ├── petpreview/             #   表情逐帧渲染预览工具
│   ├── petsheet/               #   表情总览图拼图工具
│   └── soundgen/               #   内置 15 个音效的离线合成工具
├── internal/                   # 业务包（全部纯 Go，CGO_ENABLED=0）
│   ├── fb/                     #   /dev/fb0 帧缓冲抽象、画布、BMP/PNG 编码
│   ├── render/                 #   屏幕页面绘制：时钟/音乐/电台/桌宠/聊天/字幕
│   ├── webserver/              #   控制台 HTTP 服务、WebSocket、静态资源（assets/）
│   ├── music/                  #   音乐引擎：多平台解析、缓存、队列、歌词、EQ、音源管理
│   ├── radio/                  #   网络电台
│   ├── voice/                  #   小智协议、MCP、OTA 激活、音量守护
│   ├── xiaozhi/                #   akuzhi 进程拉起与状态
│   ├── pet/                    #   桌宠养成逻辑与音效合成（sound.go）
│   ├── control/                #   电源、服务管理、城市配置、音量守卫
│   ├── arbiter/                #   服务/功能间资源抢占仲裁与放行策略
│   ├── netcfg/                 #   WiFi 扫描/连接/保存（wpa_cli / nmcli）
│   ├── hotspot/                #   离线配网热点（hostapd + dnsmasq + 门户页）
│   ├── input/                  #   物理按键事件与手势
│   ├── sysinfo/                #   IP、电量、负载、内存采样
│   ├── uac/                    #   USB 声卡直放（UAC）状态与控制
│   ├── weather/                #   天气实况/预报抓取与图标
│   ├── lunar/                  #   农历（1900–2098 年表）
│   └── chatclient/             #   对话客户端
├── deploy/
│   ├── native/                 # 设备端 C 源码
│   │   ├── akuplayer.c         #   音乐播放器：GStreamer → EQ/DSP v2 → 软膝限幅 → ALSA（固定 48kHz、缓冲可调）
│   │   └── akuzhi-audio.c      #   语音采集/播放小工具
│   ├── bundle/                 # 可刷机安装包模板（install.sh 会把它装到 /opt/aku/akucenter）
│   │   ├── bin/                #   [不入库] 编译后的 ARM 二进制（akucenter / akuzhi / akuboot）
│   │   ├── config/             #   默认配置：电台表、天气城市、按键、开机行为等
│   │   ├── sounds/             #   15 个桌宠音效 WAV（与 internal/pet/sound.go 合成结果一致）
│   │   ├── assets/             #   animation.anim（时钟页右下角动画帧包 AKANIM1）
│   │   ├── fonts/              #   运行时字体（HarmonyOS Sans SC、wwDigital）
│   │   ├── icons/              #   天气与界面图标
│   │   ├── extras/             #   开机动画/硬件保障/UAC 脚本
│   │   ├── voice/              #   akuzhi 单元与安装脚本
│   │   ├── install.sh          #   一键安装/升级/回滚脚本
│   │   └── README*.md          #   详细部署、功能与逐版本迭代记录
│   ├── build_bundle.py         # 打包：deploy/bundle → dist/akucenter-m23-rXX-armv7l.tar.gz
│   ├── push.py / onekey_push.py / webpush.py / onekey.sh   # 真机推送与热更新脚本
│   └── voice/                  # 语音子系统安装材料
├── petpreview/                 # 表情帧（emotions/）、音效包（sounds*/）、各造型渲染图与拼图
├── animation.anim, wwDigital.ttf  # 根目录动画包与数字字体（默认资源副本）
├── go.mod / go.sum
└── .gitignore                  # 白名单式：只放行源码与运行时资源
```

---

## 三、构建

环境要求：Go 1.25+、Python 3（仅打包用）、交叉编译目标 `linux/arm`（GOARM=7）。

### 1. 交叉编译主程序（Linux ARMv7）

```bash
GOOS=linux GOARCH=arm GOARM=7 CGO_ENABLED=0 \
  go build -ldflags "-s -w" -o deploy/bundle/bin/akucenter ./cmd/akucenter
```

同理可编译 `./cmd/akuzhi`、`./cmd/akuboot` 到 `deploy/bundle/bin/`。

### 2. 本机预览（Windows / macOS / Linux x86）

```bash
# 只渲染一帧导出 PNG，不需要真实帧缓冲与网络
go run ./cmd/akucenter -once -mock -theme=vivid -dump=out/preview.png
go run ./cmd/akucenter -addr=:8090 -fb= -mock -hotspot=false   # 本机起控制台（虚拟画布）
```

### 3. 设备端 C 播放器（在音箱上本机编译）

`akuplayer.c` 依赖 GStreamer 1.0 与 ALSA，通常在设备上直接编译：

```bash
gcc -O3 -ffast-math -mfpu=neon -mfloat-abi=hard \
  deploy/native/akuplayer.c -o /opt/aku/akucenter/bin/akuplayer \
  $(pkg-config --cflags --libs gstreamer-1.0) -lm
```

可用环境变量：`AUKU_OUT_RATE`（输出采样率，默认 48000）、`AUKU_RESAMPLE_Q`（重采样质量，默认 2）、
`AUKU_BUFFER_MS`（ALSA 缓冲毫秒，默认 800）、`AUKU_SINK` / `AUKU_ALSA_DEV`（输出设备）、
`AUKU_NO_EQ`（整条 EQ/DSP 旁路）、`AUKU_NO_DSP`（只跳过 r60 新模块）、`AUKU_NO_SPEC`、`AUKU_STAT`、`AUKU_DUMP`；
`AKU_BIG_CACHE_DIR`（r61 大曲磁盘缓存目录，默认 `<安装目录>/cache-big`）。

### 4. 打安装包

```bash
python deploy/build_bundle.py
# 产物：dist/akucenter-m23-r65-armv7l.tar.gz 及 .sha256
# 脚本会自动归一化文本换行为 LF，并生成包内 SHA256SUMS
```

---

## 四、部署与运行

把安装包解压到设备后执行 `install.sh`（详见 `deploy/bundle/README-DEPLOY.md`）：

```bash
tar xzf akucenter-m23-r65-armv7l.tar.gz && cd akucenter-m23-r65
sudo ./install.sh                 # 全新安装或覆盖升级；装完立即启动并设开机自启
sudo ./install.sh --check         # 只做前置检查
sudo ./install.sh --reset-data    # 升级时同时重置养成数据
./rollback.sh                     # 回滚到安装前备份
```

安装脚本要点：

- 默认装到 `/opt/aku/akucenter`，控制台端口 **80**（同时承担离线配网门户）；升级保留现有 `*.json / *.conf / sounds`。
- systemd 单元：`akucenter.service`（主程序）、`aku-boot-anim.service`（开机动画）、`aku-boot-hw.service`（硬件保障）、`aku-uac.service`（USB 声卡直放）、`akuzhi.service`（语音）。
- 停用并 mask 原厂占 80 / 抢屏的服务（`akuweb`、`akuapp` 等）。
- 失败自动回滚，旧目录打包在 `/opt/aku/akucenter.pre-install-*.tar.gz`。

运行时目录（`/opt/aku/akucenter/`）主要文件：

| 文件 | 说明 |
|---|---|
| `akucenter.log` | 主日志 |
| `pet.json` | 桌宠养成状态（名字、等级、亲密度、造型、音效开关…） |
| `music_queue.json` | 播放队列持久化（含解析链接与取得时间 `resolved_at`） |
| `sources.json` / `sources/` | 自定义音源配置与 JS 脚本 |
| `ui.conf` / `volume.conf` | 屏幕主题/亮度、音量 |
| `eq.json` / `eq.txt` | 十段 EQ 曲线与 DSP 增强参数（`preamp/bass/bassf/width/out`）；`eq.txt` 两行热重载 |
| `keys.json` / `arbiter.json` / `services.json` | 按键手势、资源仲裁策略、服务列表 |
| `www/` | 可选前端覆盖目录（放 `index.html` / `music.js` 等即可热替换内嵌版本） |
| `sources/`、`cache-big`（`/opt/aku/akucenter/cache-big`） | 音源与大曲磁盘缓存（>80MB 母带，512MB / 2 首）；小曲仍在 `/dev/shm/aku-cache`（176MB / 10 分钟 TTL） |

---

## 五、HTTP 接口速览

控制台（默认 `:80`，开发默认 `:8090`）同时提供页面与 JSON API，主要分组：

| 分组 | 示例接口 |
|---|---|
| 屏幕/状态 | `GET /api/health`、`/api/state`、`/api/screen.bmp`、`/api/screen.png`、`/api/screen-raw.png`、`WS /api/ws`、`POST /api/page`、`/api/theme`、`/api/brightness` |
| 音乐 | `GET /api/music/status`、`/api/music/search`、`/api/music/resolve`、`/api/music/stream`、`/api/music/lyric`、`/api/music/cover`、`/api/music/spectrum`、`/api/music/eq`、`/api/music/sources`、`/api/music/library`；`POST /api/music/play`、`/api/music/pause`、`/api/music/seek`、`/api/music/queue`、`/api/music/eq`、`/api/music/sources/*` |
| 电台 | `GET /api/fm/list`、`/api/fm/status`；`POST /api/fm/play`、`/api/fm/stop` |
| 桌宠 | `GET /api/pet/state`、`/api/pet/sounds`；`POST /api/pet/interact`、`/api/pet/mode`、`/api/pet/style`、`/api/pet/name`、`/api/pet/sound` |
| 网络 | `GET /api/net/status`、`/api/net/scan`、`/api/net/saved`、`/api/hotspot/state`；`POST /api/net/connect`、`/api/net/forget`、`/api/hotspot/connect` |
| 系统 | `GET /api/volume`、`/api/diskusage`、`/api/sysload`、`/api/services`、`/api/uac/state`；`POST /api/volume`、`/api/power`、`/api/service/{name}/start|stop`、`/api/arbiter/*` |
| 语音 | `GET /api/xiaozhi/state` |

`/debug/pprof/*` 仅允许 `127.0.0.1` 访问，便于真机上采 CPU/内存剖析。

---

## 六、关键设计与排障经验

1. **单核资源极省**：除秒数/进度等动态区域外整屏内容缓存为静态底图，常规帧只重画变化行（绘制 ~0.9ms、刷屏 ~0.4ms，稳态 CPU 约 2%）；Web 镜像用无压缩 BMP 并从 RGB565 影子缓冲直接拼 PNG；字体只读 `mmap`、仿宋缺字惰性加载。
2. **输出固定 48kHz（r55）**：`sun4i-codec` 的播放与录音共用 `pll-audio`，播放 44.1k 时小智 16k 采集启动会把 PLL 切到 48k 族导致播放变快 8.84%、变调。`akuplayer` 用 `audioresample` 统一输出 48kHz（48k 输入直通透传），问题消失。
3. **高负载不欠载 + 大曲本地渐进缓存（r57 / r61）**：192kHz/24bit 母带实测吃满单核，`akuplayer` 用 `nice -10` + 800ms ALSA 缓冲吸收调度抖动。超过 80MB 的母带单曲不再回退本地 HTTP 流式（GStreamer `queue2` 拉流线程单核占 37%、整进程约 58%）：r61 改为写根分区磁盘池（`/opt/aku/akucenter/cache-big`，预算 512MB / 最多 2 首，`AKU_BIG_CACHE_DIR` 可改），点歌后不等整首下完——`handleStream` 直接从正在写的缓存文件按 offset 读（`serveEntry`，支持 Range），下载完成写 `.done` 后自动切 `file://` 从当前位置续播，下次点歌秒命中磁盘缓存。≤80MB 的小曲仍走 `/dev/shm/aku-cache`（176MB 预算 / 10 分钟 TTL）。频谱探针的 Goertzel 递推由 double 改为 float，192k 母带整进程 CPU 再降约 6 个百分点（实测 73%→67%）；剩余主要是 192k/24bit FLAC 实时软解与 48k 重采样的保音质固有成本。
   - **连播不再中途停（r62）**：歌播完 20 秒后自动停播的根因是控制端（浏览器）锁屏/后台没送下一首链接；设备内置兜底只在下一首「链接为空」时才出手，队列里「链接已过期」的下一首被直接放过，20 秒硬超时到点就停。r62 让兜底同时接管过期链接（`needFallbackResolve`）；下一首整首已在缓存池时直接本地 `file://` 衔接，不等网络（`planExitCached` / `completeEntryFor`）；兜底取链期间每次延长 25 秒超时（最多两次），不把即将返回的解析结果掐掉；机身按键切歌同样优先复用完整缓存。
   - **大曲改回内存盘缓存 + 断流续传（r63）**：大曲优先写 `/dev/shm/aku-cache` 内存盘（≤176MB 且腾得出空间，计入 176MB 预算 / 10 分钟 TTL；放不下才落 `cache-big` 磁盘池 512MB / 2 首 / 60 分钟）。`yy.kxwa.top` 中继 HTTP/2 每 15~20 秒 RST_STREAM 导致下载约 10MB 就失败，这是 r62 现场大曲「没声音」的真因：① 下载失败删文件后播放器只剩被截断的本地流；② 预取线程误判当前播放的大曲并中止删除。r63 下载中断按已写字节 `Range` 续传（最多 24 次）、缓存下载强制 HTTP/1.1 避开 h2 流重置、大曲渐进下载期间暂停预取、预取不中止已是当前曲的条目、渐进失败记日志并从当前位置重启播放器一次。
   - **兜底失败往后逐首取链，不再被 VIP 曲卡停（r64）**：r62 的「跳过无链接曲目」只挑队列里已经带 URL 或已缓存的歌；控制端网页不在线时，后面的曲目全都没预解析链接，下一首又恰好是网易 VIP 取不到链，于是跳过逻辑找不到目标，20 秒超时后整条播放链停止（现场 16:31《小小的太陽》VIP 取链失败 → 10 秒后停播，后面还有 79 首没放）。r64 在兜底失败后沿队列往后逐首尝试：先接已缓存/链接仍新鲜的（零网络），否则逐首用兜底取链（同名同歌手同版本校验不变、仍按所选档位取链不降档），单首 8 秒、总 25 秒预算，取不到的歌打了日志跳过，接上第一首能播的；兜底每换一首候选就让「等下一首」超时续期计数清零，用户中途点歌/切歌立即让位。
4. **全音质取链（r58）**：取消对母带/全景声/Hi-Res 的降档封顶，按用户所选档位原样取链，只有音源本身没有该档位时才自然降级。
5. **过期链接保档位（r59）**：队列里预解析链接约 16 分钟过期。队列项记录设备端 `resolved_at`，8 分钟内的新鲜链接才允许 Go 直连衔接；否则交回浏览器用全部自定义音源重新并发解析。播放中 seek/断链必须由 Go 重解析时，无损及以上先按原档位走高音质取链接口，并同步更新当前曲与队列项，界面档位与实际流保持一致。
6. **切歌不抖动（r56）**：播放卡片各区块固定占位/固定高度、歌词与队列原地更新、pending 期间保持旧态淡出淡入，避免切歌瞬间的高度跳变。
7. **DSP 增强 v2（r60）**：对标 ViPER 常用模块的轻量自研方案——处理顺序 `前置增益 → 10 段 EQ → 动态低音低架 → 立体声宽度(M/S) → 输出增益 → 软膝限幅`，全部在现有音频探针内 float32 原地完成。动态低音按峰值包络在安静段给满、大动态自动收到 35%；参数约 60ms 平滑过渡，配置走 `eq.txt` 第二行热重载。真机实测 DSP 仅占单核 4%（动态低音+宽度+前级）~9%（叠加十段 EQ），无欠载。
9. **资源互斥（arbiter）**：电台、音乐、语音、桌宠等按策略抢占音频/网络/屏幕资源，避免同时出声或抢屏。
10. **前端热替换**：`/opt/aku/akucenter/www` 下的同名文件优先于二进制内嵌资源，改页面无需重编。
11. **复读鸭替代黑屏（r65）**：黑屏页下架，Web 按钮与电源键轮转都改为「时钟 → 机器人 → 小智 → 复读鸭 → 时钟」。音频桥 `akuzhi-audio` 新增本地复读模式（控制码 8/9、状态帧 `'D'`）：16k 单声道 PCM 内存录音（≤8 秒、开口前 300ms 预录）、停嘴 650ms 收尾、按 1.0x 原声（可用 `AKU_DUCK_PITCH` 调）回放，播放端按 16k 单独打开声卡（避免 TTS 的 24k 采样率把录音放成 1.5 倍速），并按整段 RMS 补 ≤3.5 倍温和增益；复读期间与结束后 450ms 不录自己的回声。Go 侧 `voice/duck.go` 维护状态机并经 `akuzhi` 的 `/duck/start|stop|status` 暴露给 `akucenter`，进页时停音乐/电台并收尾聊天会话、400ms 轮询状态、`akuzhi` 重启后每 2 秒自动重进；`render/duck.go` 画题栏/气泡/小黄鸭动画，10fps 刷新。单测：`internal/voice/duck_test.go`、`internal/xiaozhi/xiaozhi_test.go`、`internal/voice/tools_test.go`。

更完整的逐版本迭代记录（M1 → M23，含每次真机数据）见：

- `deploy/bundle/README.md`：主功能演进与实测
- `deploy/bundle/README-voice.md`：小智语音子系统
- `deploy/bundle/README-DEPLOY.md`：部署、刷机与恢复

---

## 七、测试与质量

```bash
go test ./internal/music ./internal/webserver     # 音乐引擎与控制台
go test ./...                                     # 全量（部分快照类用例在非设备环境会失败）
go vet ./internal/music
```

- 单测按迭代轮次命名（如 `resolve_hq_r59_test.go`、`switch_r22_test.go`、`volume_guard_r49_test.go`），覆盖解析档位映射、过期重解析保母带、8 分钟时效、桌宠音效、音量守护、按键手势、OTA 激活等关键逻辑。
- 真机验证常用辅助脚本需要本机 SSH 环境（不随仓库分发）：`_debug/rsh.py` 传文件/执行命令、`_eqtest/*` 做浏览器点播与卡顿/时钟监测。

---

## 八、致谢与说明

- 天气数据来自 nmc.cn；歌词与音源解析依赖各公开平台及第三方聚合接口，仅供个人设备研究使用。
- 小智语音接入官方 `xiaozhi v1` 协议，MCP 地址与令牌保存在设备本地配置中，不入库。
- 本项目为个人自用改造，未提供开源许可证；如需引用代码请先联系仓库作者。
