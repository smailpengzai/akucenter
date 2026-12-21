# AKU Center · M1 骨架（2026-11-05）

全 Go 重构的第一版可运行骨架：**一个静态二进制**同时做帧缓冲渲染和 Web 控制台，
用来验证「不用 sys_boot / FreeType / stb_image / libpng，Go 能不能独立把屏幕画出来」。

## 这次做了什么

| 能力 | 实现 |
|---|---|
| 帧缓冲 | Go 直接 `mmap /dev/fb0`，162×132 RGB565，画布行 = 显存行（直接映射） |
| 中文字形 | `golang.org/x/image/font/opentype` 纯 Go 栅格化 HarmonyOS Sans SC 黑体，带字形缓存；仿宋惰性回退 |
| 数字字体 | wwDigital.ttf，时间大字自动缩字号防溢出 |
| 农历 | 从 showtime_v2/lunar.c 移植 1900–2098 年表（逐日比对差异 0） |
| 天气 | nmc.cn 实况，实况 `img=9999` 时回退当天预报；图标 PNG 用标准库解码 |
| 系统信息 | wlan0/eth0 IP、amixer 音量、axp20x 电量，30s 定时刷新不进渲染循环 |
| Web | `:8090` 控制台 + `/api/screen.bmp` 免压缩实时镜像（PNG 端点保留兼容） |
| 页面 | 时钟页 / 渲染测试页 / 黑屏，Web 上可切；秒数开关可关 |

交叉编译：`GOOS=linux GOARCH=arm GOARM=7 CGO_ENABLED=0`，产物 7.7 MB 静态 ELF。
当前二进制 `2026-11-05-M1.9-fastpng`，7,733,432 B，md5 `05cb3338c6a9521314b218e4b0d3eb90`。
本机预览版可在 Windows 上用 `-once -mock -theme=vivid -dump=x.png` 直接出图检查排版与配色。

## 资源优化（2026-11-05 M1.9）

设备是单核 Cortex-A8 / 494MB 内存。初版在 `top` 里显示 `%CPU 12.9`、`RES 48MB`，
用 `pprof` 实测后定位到三个热点，逐项改掉：

| 热点 | 原因 | 优化 |
|---|---|---|
| 每秒整屏重建 | 每帧新建 85KB RGBA 画布、全屏 Fill、重新栅格化所有文字、全屏写 fb0 | 画布复用；除秒数外的整屏内容缓存成静态底图，只在分钟/天气/系统信息/主题变化时重建；常规帧只画秒数并刷 44~70 共 27 行 |
| Web 镜像 PNG 压缩 | `image/png` 的 flate 占进程 CPU 的 **81%**（pprof 实测） | 主镜像改 24 位 BMP，PNG 端点改为直接从 RGB565 影子缓冲拼「无压缩 PNG」（filter 0 + zlib stored block），按画面版本号缓存，同一帧只生成一次 |
| 字体内存 | 黑体 8.2MB + 仿宋 10.6MB 被 `os.ReadFile` 整份读进 Go 堆 | 字体改用只读 `mmap`（sfnt.Parse 直接持有字节不复制）；仿宋改为**惰性**加载，只有真遇到缺字时才解析；`GOGC=200` |

真机实测（`192.168.0.108`，浏览器开着控制台）：

| 指标 | 优化前 | 优化后 |
|---|---|---|
| 稳态 CPU（单核） | 8.2% | **2.35%**（关秒数 1.91%） |
| `RES` / `Pss` | 47.9 MB / 47.9 MB | **17.0 MB / 17.7 MB** |
| `Private_Dirty` | 41.3 MB | 9.6 MB |
| Go 堆 `HeapAlloc` | 约 20 MB+ | 1.7~4.8 MB |
| 单帧绘制 / 刷屏（增量帧） | 19.3 ms / 全屏 | **0.9 ms / 0.4 ms** |

注意 `top` 里的 `VIRT ≈ 540MB` 是 Go 运行时预留的**虚拟地址空间**，不是物理内存，
32 位进程上可以远大于实际内存；是否吃资源请看 `RES` / `Pss`，不要看 `VIRT`。
刚重启时 `top` 的 `%CPU` 是进程启动以来的平均值，会偏高，跑几十秒后自然回落到 2~3%。

新增调试能力：`/debug/pprof/*` 仅允许 127.0.0.1 访问（外部 404），可在设备上
`curl -o /tmp/cpu.pprof 'http://127.0.0.1:8090/debug/pprof/profile?seconds=20'` 取回用
`go tool pprof` 分析；`/api/state` 现在返回 `draw_ms / flush_ms / full / partial / versions / mem`。

## 部署

把本目录整体传到设备，执行：

```bash
bash install-m1.sh
```

脚本只**新增** `/opt/aku/akucenter/`，不覆盖任何原厂文件。它会：
记录安装前 systemd 状态 → 停 `showtime` / `sysboot`（避免抢屏）→ 装 service（**不 enable**）→
启动 → 校验 health、屏幕镜像 → 打印首帧日志。

浏览器访问 `http://设备IP:8090`。

## 恢复

```bash
bash /opt/aku/akucenter/restore-sysboot.sh
```

按 `.pre-state` 里的记录把 sysboot / showtime 的 active、enabled 状态还原。

## 屏幕配色（2026-11-05 新增）

首版除了 38pt 数字时间，其余小字都用 `simfang.ttf` 仿宋 + 灰蓝色：笔画只有 1px，
8~10pt 经 hinting 和 RGB565 量化后基本糊成一片。现在提供三档整屏配色：

| 主题 | 效果 | 适用 |
|---|---|---|
| `vivid`（默认） | 黑体伪粗体 + 分类高饱和亮色（青/紫/白/黄/绿/橙）+ 头部与底栏色块 | 日常使用 |
| `neon` | 纯黑底 + 最高饱和色 + 亮青分隔线，最亮但更抢眼 | 光线强 / 远距离看 |
| `mono` | 全部纯白实心，和时间数字同一观感 | 深色镜片下最清楚 |
| `standard` | 首版灰蓝细笔画，用于 A/B 对比 | 对照 |

三处一起改，缺一不可：① `Text.DrawBold` 把反锯齿边缘压实；② 每行换成不同亮色，
不再共用 `dim`；③ 下半屏四行重新留出 1px 间距（日期 106 / 农历 117 / 分隔线 119 /
底栏字 129），避免加粗后字形越出 132 行被裁。

粗体实现上做了一次等价优化：初版把每串小字画两遍（`x` 与 `x+1`），
现在改为**预膨胀字形**（`dilate`：把字形水平扩 1px，覆盖率按两遍 alpha 混合合成）
+ 单遍绘制。像素级比对 99% 差异仅为 ±1 的整数舍入，肉眼完全一致，
渲染开销回落到与 `standard` 同档。

切换方式（**立即生效、无需重启、无需重编译**）：

- Web 控制台 `:8090` 的「屏幕配色」下拉框，状态表会显示当前主题。
- 接口：`curl -X POST -H 'Content-Type: application/json' -d '{"theme":"neon"}' http://设备IP:8090/api/theme`
- 启动默认值：`akucenter -theme=vivid|neon|mono|standard`（service 里不写即 vivid）。
- 字体亮度 `-brightness 0~100` / Web 滑杆，与主题一起写入 `/opt/aku/akucenter/ui.conf`，
  **重启后自动恢复**（命令行显式传参优先）。
- 秒数开关 `-seconds=false` 或 `POST /api/seconds {"seconds":false}`：关掉后只有整分钟、
  天气、系统信息变化才重画，CPU 再降一档。

只读状态：`/api/state` 返回 `theme / brightness / seconds / mem` 等字段。控制台另有
「显存原始」按钮，切到 `/api/screen-raw.png` 按物理行序显示，配色怎么变、屏幕上就是什么样。

## 屏幕方向（2026-11-05 修正）

第一版把画面写反了：原厂 C 用的是 **y 从屏幕底部往上**的逻辑坐标
（`draw_text` 里 `pen_y - row`，`fb_write_pixel` 里 `mirrored_y = H-1-y` 只是把
Bottom-up 坐标换算成 Top-down 显存行号）；Go 版画布已经是标准 Top-down，
却又照搬了一次 `H-1-y`，等于多翻一次，屏幕上下颠倒。

现在默认 **直接映射**（画布行 = 显存行，显存行 0 = 屏幕第一行）。
保险起见留了兜底：

- 若某台屏幕是物理倒置安装，给 service 的 `ExecStart` 加 `-flip-y` 即可切回翻转，
  不用重新编译：`systemctl edit akucenter` 或改 `/etc/systemd/system/akucenter.service` 后
  `systemctl daemon-reload && systemctl restart akucenter`。
- Web 控制台新增「显存原始」按钮，切到 `/api/screen-raw.png`，按显存物理行序原样显示；
  状态表里会显示当前是「直接映射」还是「Y 翻转」。
- 不依赖 Web 自检的判定命令（在设备上）：

  ```bash
  dd if=/dev/fb0 bs=324 count=132 2>/dev/null | base64 -w0   # 拿回本地按 RGB565 逐行解码
  ```

  按行序直读应当是正立画面；若仍是倒的，说明该屏幕需要 `-flip-y`。

## 蓝牙友好优化（2026-11-06，M1.11 + bt-tune v1）

起因：蓝牙播放时 `bluealsad` 占 CPU 9%（峰值 17.6%），日志持续出现
`Missing RTP packets` 与 `Draining ALSA playback PCM to avoid underrun`，听感一顿一顿。
设备是单核 1GHz，BCM43438 的 WiFi 与 BT 共用 2.4GHz，任何持续上行流量都会挤占 A2DP 时隙。

| 改动 | 位置 | 效果 |
|---|---|---|
| Web 屏幕镜像改 `flate.BestSpeed` 轻压缩 PNG | `internal/fb/pngfast.go` `EncodePNGLight` | 单帧 **64KB → 8KB**；修正 M1.8 为省 CPU 改免压缩 BMP 带来的流量副作用 |
| 控制台新增「镜像刷新」2s / 5s / 关闭 | `assets/index.html` | 听蓝牙时可一键关掉镜像，完全消除该路 WiFi 流量 |
| `--io-rt-priority=8` + `LimitRTPRIO=20` | `bt-tune/bluealsad.service` | A2DP IO/解码线程走 SCHED_FIFO，不被单核上的突发负载抢占；systemd 默认 `LimitRTPRIO=0` 必须放开 |
| `--pcm-buffer-time=400000 --pcm-period-time=40000` | `bt-tune/bluealsad-aplay.service` | 播放缓冲 200ms → 400ms。**实测对 drain 无效**（见下节，aplay 维持低水位），保留是因为它给静音补齐留足了空间 |

**故意没改**：不改 codec（继续 AAC，音质不变）；不改 `--volume=software`（声卡硬件音量由
`aku_volum` 按键服务控制，改 mixer 会两边抢控件）；不降 `--loglevel`（保留丢包日志便于 A/B）；
不固定 CPU governor（A/B 实测固定高频无显著收益）。

设备上相关文件：

```bash
bash /opt/aku/bt-tune/check.sh                          # 播放后核对 RT 线程 / 缓冲 / 丢包 / 镜像体积
bash /opt/aku/bt-tune/restore-bluetooth.sh             # 只回滚蓝牙 unit
bash /opt/aku/bt-tune/restore-bluetooth.sh --all       # 连 akucenter 二进制一起回滚
```

备份在 `/opt/aku/bt-tune/backup/`（原 unit + M1.10 二进制）。重启蓝牙服务会短暂断音，
手机需重新点一下 AKU-BOX；脚本可从设备侧主动连回：`bluetoothctl connect <手机MAC>`。

## 蓝牙丢包根因与播放端修复（2026-11-06，bt-tune v2）

### 结论：丢包在空中，不在本机

v1 上线后 `Missing RTP` 仍在（约 0.7~1.5%），但参数**全部生效**：
`ba-a2dp-aac` 是 `FF / RTPRIO=8`、`buffer_size=17640`、`period_size=1764`、
`crtscts` 硬件流控已开、`--enable_lpm` 未启用。

用 `btmon -w` 抓 25 秒 HCI，从 hexdump 提取 RTP 序号（在 ACL SDU 的第 3、4 字节）：
**控制器交给主机的包里序号就已经跳了**（约 14 次，与 bluealsad 报的 14 次吻合）。
即丢包发生在「手机 → BT 控制器」这一段（A2DP 媒体包不重传），
加大缓冲 / RT 优先级 / 降 CPU 都不可能让它归零。

### 真正造成「抖动」的是播放端 drain

- `src/a2dp-aac.c`：算出 `missing_rtp_frames` 后**什么都不做**，没有丢包隐藏；
  丢一包 PCM 就少 1024 帧（23ms）。
- `utils/aplay/alsa-pcm.c` 的 `alsa_pcm_write()`：条件
  `frames + hw_avail < period_frames` 命中就 `snd_pcm_drain()` + `snd_pcm_prepare()`，
  清空缓冲并停机 → 每丢一包听到一次顿挫。
- v1 把缓冲加到 400ms 没用：aplay 为低延迟维持**低水位**，`start_threshold` 仅 3×period。

### 修复：短缺口补静音续播（不动 bluealsad、不断手机连接）

`alsa-pcm.c` 在短缺口时把 PCM 补齐到一个 period 的静音再走正常写，
只有真正没数据时才沿用原来的 drain。补丁 `D:/work/aku/bluez-alsa-patch/alsa-pcm.patch`；
设备源码备份 `alsa-pcm.c.aku-orig`，原二进制 `/opt/aku/bt-tune/backup/bluealsa-aplay`。
在设备上 `cd /root/bluetooth/bluez-alsa/build && make -j1` 增量编译，只替换
`/usr/bin/bluealsa-aplay` 并 `systemctl restart bluealsad-aplay`。

真机对比（同为静默窗口）：

| 指标 | 修复前（3 分钟折算/分） | 修复后（60 秒） |
|---|---|---|
| `Missing RTP`（空中） | ~36 / 分 | 42 / 分（**不降，射频事实**） |
| `Draining` | 12.7 / 分 | **0** |
| `ALSA underrun` | 0.67 / 分 | 0~1.2 / 分（低水位残留，非 0） |
| PCM | 反复停机重启 | 全程 `RUNNING` |

v2 并没有根治顿挫：空中丢包还在，日志实测丢帧数 `1/2/3/4/5` 帧不等
（3 帧 = 69ms 静音），且同一秒内可能连丢 5 次，补静音段累积起来仍可听出。

### 继续压低空中丢包数

A/B 45 秒窗口：完全静默 14 次；持续拉屏幕镜像（7KB/s WiFi）20 次（**+43%**）。
听歌时把控制台「镜像刷新」设为**关闭**、手机靠近设备/远离路由器最直接。

若仍嫌丢包数字高，可选 `-c -AAC` 强制 SBC（包更少、抗干扰更好，
解码 CPU 8.5%→2~3%），代价是音质略降且需重启 bluealsad 断连一次 —— **尚未执行**。

```bash
bash /opt/aku/bt-tune/check.sh             # 播放后核对：空中丢包 / drain / underrun / 补丁状态
bash /opt/aku/bt-tune/restore-aplay.sh    # 只回滚播放端补丁（重启 aplay，不断蓝牙连接）
```

## v3 尝试：AAC 解码侧丢包隐藏（失败，已回滚，勿再启用）

用户反馈 v2 后仍有顿挫，于是尝试在 `src/a2dp-aac.c` 解码循环里对
`missing_rtp_frames > 0` 调用 FDK-AAC 的
`aacDecoder_DecodeFrame(..., AACDEC_CONCEAL)` 生成隐藏帧，让 PCM 流本身连续。
补丁 `D:/work/aku/bluez-alsa-patch/a2dp-aac-conceal.patch` — **已废弃**。

**结果：声音明显失真、怪异，已立即回滚到原版 `bluealsad`。**

失败原因：

- 这套 AAC-LATM 流存在分片（源码里的 `markbit_quirk` 就是为此），
  `missing_rtp_frames` 统计的是「RTP 包数」而不是「AAC 帧数」；
  按包数补 conceal 帧会把 PCM 流成倍拉长，产生变调 / 金属声。
- conceal 调用插在 `aacDecoder_Fill` 之前，扰动了解码器内部输入状态与输出延迟。
- 该窗口内 RTP 异常计数飙到 **931 次 / 分**（此前约 28~40 次 / 分），
  conceal 循环持续补帧灌满播放缓冲，听感彻底失控。

当前设备状态：

| 组件 | md5 | 状态 |
|---|---|---|
| `/usr/bin/bluealsad` | `aef7f1c0520182a462b48a153a07146d` | 原版（v3 已回滚） |
| `/usr/bin/bluealsa-aplay` | `37e119a6d0a1b7e4f9ec9031c115e2b7` | v2 静音补齐版，声音正常、偶有轻微顿挫 |
| 设备源码 | `a2dp-aac.c.aku-orig` 已恢复 | 与备份二进制一致 |

```bash
bash /opt/aku/bt-tune/restore-bluealsad.sh   # 幂等：恢复原版 bluealsad + 源码
bash /opt/aku/bt-tune/check.sh               # 播放后核对各组件 md5 与丢包/中断计数
```

**结论：不要再在 `bluealsad` 侧做补偿。** 剩下的方向只有两类，都尚未执行：
① `-c -AAC` 强制 SBC，从编码侧降低空口丢包率（音质略降、需重启 bluealsad 断连一次）；
② 从射频侧减少 2.4GHz 干扰（听歌时关控制台镜像 / 关设备 WiFi / 手机靠近设备、
远离路由器）。BCM43438 是 WiFi/BT combo，内核没有暴露 coex 控制节点。

## v4：全量回滚（2026-11-06 12:55，当前生效状态）

> 上面 v1 / v2 / v3 三节都是**历史实验记录**。所有实验参数与补丁现已全部撤回，不要照着它们改回去。

### 现象与判断

12:51 用户反馈「声音彻底坏了 卡得不行了」。设备实测：

| 指标 | 数值 |
|---|---|
| `Missing RTP`（最近 5 分钟） | **1994 次**（≈400/分，约 40~50% 空口丢包） |
| 按分钟趋势 | 前 3 分钟 **0** → 730 / 954 / 942，突发而非渐变 |
| ALSA underrun（5 分钟） | 22 次，`Draining` 0 |
| CPU / load | 0.51；bluealsad 1.2%、akucenter 1.0%，不是算力问题 |
| RT 线程 | `ba-a2dp-aac` FF / RTPRIO=8 正常在跑 |
| 蓝牙链路 | RSSI 20、Link quality 255，信号强度正常 |

`dmesg` 另有 `hci0: Frame reassembly failed (-84)` / `SCO packet for unknown connection handle`，
出现在 12:27~12:35 的编译/重启窗口，与本次突发时点不重合。

**判断**：丢包发生在射频侧 / 这一次 A2DP 会话本身，v1~v3 的本机补偿都救不了；继续叠加补丁只会更糟。

### 已执行

1. 停服务后把 `/usr/bin/bluealsad`、`/usr/bin/bluealsa-aplay` 覆盖回备份原版（覆盖 ELF 必须先停服务）；
2. 两个 unit 恢复出厂版本，去掉 `--io-rt-priority`、`LimitRTPRIO`、400ms 缓冲；
3. 设备源码 `alsa-pcm.c`、`a2dp-aac.c` 从 `.aku-orig` 恢复；
4. `daemon-reload` + 重启服务 + `bluetoothctl disconnect/connect` 重建 A2DP 会话。

当前校验：

| 组件 | md5 / 参数 | 状态 |
|---|---|---|
| `/usr/bin/bluealsad` | `aef7f1c0520182a462b48a153a07146d` | 出厂原版 |
| `/usr/bin/bluealsa-aplay` | `e5f0e086acad17dbdf81f93e6138ab3f` | 出厂原版 |
| `bluealsad` ExecStart | `/usr/bin/bluealsad -S -p a2dp-sink -c SBC` | 无 RT |
| `bluealsad-aplay` ExecStart | `/usr/bin/bluealsa-aplay -S --volume=software` | 200ms 缓冲 |

手机 `9C:FB:77:51:FC:BC`（一加 Ace 2 Pro）已 `Connected: yes`，PCM 需用户按播放后才建立。

### 一个被忽略的坑：`-c SBC` 不是「只用 SBC」

`bluealsad --help`：`-c, --codec=[-]NAME  enable/disable audio codec by NAME`。
默认所有 codec 都是启用的，所以出厂 unit 里的 `-c SBC` 只是**冗余地启用 SBC**，
AAC 依旧可用 —— 线程名一直是 `ba-a2dp-aac`。要强制 SBC 必须显式 `--codec=-AAC`。

### 后续（均未执行，等用户试听后再定）

1. 手机重新播放 → `check.sh`，看 2 分钟丢包是否回落到 ≈28~40/分。
2. 若仍 >200/分：先做射频侧（关 PC 上的控制台镜像页面、手机靠近设备 1m 内、
   手机关 WiFi / 远离 2.4G 路由器）。设备 SSH 走 `wlan0`，**不要直接关 wlan0**，会断连。
3. 射频侧无效再 `use-sbc.sh` 强制 SBC（SBC 帧独立、无 LATM 分片，丢一个 RTP 包只影响一帧；
   代价是音质略降 + 断连一次）。回滚用 `restore-bluetooth.sh`。
4. HCI UART 是 `/dev/ttyS3 @ 1500000` 且 `brcm_patchram_plus` 未带硬件流控，
   历史上出现过 frame reassembly failed；若前面都无效，可评估降波特率/加流控，风险高，暂不动。

```bash
bash /opt/aku/bt-tune/check.sh                # 播放后核对（已改为通用基线检查）
bash /opt/aku/bt-tune/restore-bluetooth.sh    # 幂等完整回滚到出厂
bash /opt/aku/bt-tune/use-sbc.sh              # 可选：强制 SBC（默认不执行）
```

## v5：出厂仍爆 → 强制 SBC + HCI 控制器复位（2026-11-06 13:25~13:28）

> 本节取代 v4 结尾的「后续建议」。v4 的全量回滚仍有效，但它不是解药。

### 复查：回滚不是解药

用户重播后反馈「真的坏了」。13:25 实测（**已经是完全出厂状态**）：

| 指标 | 数值 |
|---|---|
| 播放一恢复 | 538 次/分 `Missing RTP`、55 次/分 `Draining`、55 次/分 underrun |
| PCM | `state: PREPARED`，200ms 缓冲（period 2205 / buffer 8820）反复停启 |
| 静默期 | 前 10 分钟全是 0 —— 只是没播放，不是修好了 |
| CPU / load | 0.30，`ba-a2dp-aac` 5.7% |
| codec | AAC / 44100Hz / S16_LE / 2ch，Delay 38.2ms |
| 系统库 | `libfdk-aac`、ALSA bluealsa 插件全是 11-03 或 2021 年时间戳，编译**未污染** |

**丢包数分布全是奇数**：`1×214、3×34、5×7、7×3、9×2、11×1`，零个偶数。
即相邻收到的 RTP 序号差恒为偶数 —— 不是随机射频丢包，是**系统性隔包丢**。
结合 `dmesg` 的 `hci0: Frame reassembly failed (-84/-90)`（12:22 / 12:27），
怀疑蓝牙控制器 / HCI UART 状态异常。

### 用户问「能不能重新编译一个系统修复」

**不能**，理由：库没污染、二进制已回出厂、出厂版今早还正常（28~40 次/分）；
RTP 序号在到达 `bluealsad` 之前就已跳变，用户态编译产物够不到这一层。
真正等效于「重刷蓝牙固件」的是**重启设备**：BCM43438 固件每次开机由
`brcm_patchram_plus --baudrate 1500000 /dev/ttyS3` 重新加载。

### 已执行（都不动 wlan0，SSH 未断）

1. `use-sbc.sh`：出厂 unit 追加 `--codec=-AAC`。
   `bluealsactl status` 确认 `A2DP-sink : SBC`、`Available codecs: SBC`、`Selected codec: SBC`。
   SBC 帧独立、无 LATM 分片，丢一包只影响一帧。
2. `reset-bt-controller.sh`：disconnect → 停服务 → `hciconfig hci0 reset` → 重启服务 → connect。
   复位后 `hci0 UP RUNNING`、RX/TX `errors:0`、三个服务 active、手机 Connected、内核无新增错误。

### 待验证 / 下一步

手机重新播放 → `check.sh`：丢包 <60 次/分即恢复。
若仍 >200 次/分：整机 `reboot`（重新加载蓝牙固件），注意 `akucenter` / `sys_boot` 是 disabled，
重启后需手动 `systemctl start akucenter`。
若重启后依然：锁定手机 / 射频侧 —— 手机放设备 1m 内、关手机 WiFi、远离 2.4G 路由器。
真要改系统根治，唯一可做的是给 HCI UART 加硬件流控或降波特率（1.5Mbps 无 `crtscts`），
风险高，前面排除完再评估。

## 已知限制（M1 故意没做）

- `sys_boot` 停用期间**头顶按键、双击/长按、开关机动画全部失效**；`:80` / `:8080` / `:2268` 三个老后台照常运行。
- 没有 evdev 输入、没有页面状态机、没有服务监管、没有 FM/音乐/小智控制。
- Web 无鉴权（仅限局域网试装）。
- 不做开机自启，重启设备后 sysboot 仍是 disabled、`akucenter` 也不会自动起。

## M2：集成 akumanager + 网络收音机上屏（2026-11-07 15:34，已上线）

用户要求：把 akumanager 功能集成进 Go 工程；**不要 sysboot / showtime / fm 三个服务**；
akumanager 自带的网络收音机播放时把电台信息显示到屏幕。

### 调研结论

设备上跑的 akumanager 就是 GitHub 版（:8080，`/api/fm/{list,play,stop,status}`），
用 `mpv` 播 `http://39.100.76.89:28080/download/other/fm.json`（300 台）。
但**设备全盘搜不到 mpv** —— 也就是说老版点了播放其实起不来；系统自带完整 GStreamer
（`hlsdemux` / `souphttpsrc` / `playbin` / `alsasink` 均 primary），实测 `playbin` 播
喜马拉雅 HLS/AAC 到 fakesink 12 秒无错误。

### 实现

| 模块 | 文件 | 内容 |
|---|---|---|
| 控制面 | `internal/control/control.go` | 服务启停、音量(0~63)、LED、城市表(yaml.v3)、磁盘；修掉原版状态缓存 60 秒与 `is-active` 退出码写成 `stop` 的 bug |
| 收音机 | `internal/radio/radio.go` | 电台表远端→本地缓存→`/opt/aku/fm/fm.json` 三级回落；播放器可插拔 mpv / `gst-launch-1.0 playbin`；状态含台名/格式/来源/频道号/时长/后端 |
| 屏幕页 | `internal/render/radio.go` + `page.go` | 新增 `radio` 页，复用同一套头部/分区线/底栏；时长走 44~70 行局部脏刷新，不每秒整屏重建 |
| 接线 | `cmd/akucenter/main.go` | `OnChange` 播放自动切 `radio`、停止回 `clock`；城市切换联动天气站点；同一 mux 挂 `:8090` + `:8080` |
| 控制台 | `internal/webserver/assets/index.html` | 新增网络收音机（搜索/上一台/播放/停止/下一台/300 台列表）与设备控制（服务/音量/LED/磁盘/城市） |
| 部署 | `deploy/install-m2.sh`、`services.json`、`push.py --install-m2` | 先停服务再覆盖 ELF、备份 `akucenter.m1.bak`、停用老 akumanager、保持三服务 disabled、`--rollback` 一键回退 |

服务列表由 `/opt/aku/akucenter/services.json` 配置，默认 7 项（xiaozhi / ttyd /
shairport-sync / bluealsad-aplay / dlna / akuweb / akuapp）；
**不含 sysboot / showtime / fm**，也不含用户此前明确不需要的 alist。

### 真机验证（全部通过）

- `:8090` 与 `:8080` 同一套路由；7 个 akumanager 旧 API 全 200。
- `POST /api/fm/play` → `backend=gst-launch`、`gst-launch-1.0` 进程在跑、
  声卡 `hw_params` 打开（S32_LE / 44100 / 2ch），`elapsed` 正常走动；
  `page` 自动变成 `radio`，停止后回 `clock` 且无残留进程。
- 屏幕实拍：喜马拉雅FM / 频道 1 / 300 / AAC · gst-launch / 清晨音乐台（大字）/
  正在播放 / 列表更新时间 / 右上 00:03 / 底栏 IP·V·B，无裁切重叠。
- 常驻 CPU 3.1%、RSS 16.5 MB（与 M1 的 ~2% / 17 MB 持平）。
- akumanager / sysboot / showtime / fm 均 inactive + disabled；`aku-web(:80)` 与
  `AKUBox(:2268)` 未动；`akucenter` 沿用 M1 的**不开机自启**。

### 注意

- 设备当前音量是 **0**（底栏 `V0`），试听前请在控制台把音量拉到 30 左右。
- `akucenter` 仍是 `disabled`，设备重启后控制台不会自动起来（老 akumanager 的自启也被取消了）。
  **2026-11-07 用户决定：暂不开启开机自启**（后续还要继续加功能），等功能收敛、验收通过后再单独决定。
  M1/M2 安装脚本都未执行 `systemctl enable akucenter`；`install-m2.sh --rollback` 里的 enable 只针对老 `akumanager`。
- 回退：`bash /opt/aku/akucenter/install-m2.sh --rollback`（恢复 M1 二进制 + 老 akumanager）。

## M2.1：Web 与屏幕布局改版（2026-11-07 16:10，已上线）

反馈是「布局好丑」。原版屏幕上每类信息各占一个色相（白/青/紫/黄/绿/橙同时出现），
行与行紧贴、秒数孤立漂浮；Web 端是六张卡片堆叠 + 四行控件条 + 一大段说明文字，信息过载。

### 屏幕（`internal/render/page.go`、`radio.go`）

- **三色制**：近黑底 + 纯白主信息 + 单一青绿强调色；次要信息统一浅灰蓝，
  靠明度而不是色相区分层级。`vivid` 改为极简双色，`neon` 收敛成它的高饱和版
  （不再是彩虹方案），`mono` 仍保持「全部纯白实心」的承诺。
- **亮度分档**：`brighten()` 里主信息按 t 提亮，农历按 `t*0.35`、底栏按 `t*0.6`；
  强调色与分区线刻意不提亮。解决亮度拉到 100 时日期/农历粘成一整块白的问题。
- **删信息、留呼吸**：去掉「发布 15:15」这一行；头部不再铺 1/3 的大色块，
  只留左上角一条 32px 短条；分区线改为 y=42 / y=118 两条暗细线。
- **统一 8px 栅格**：时钟页时间 34pt baseline=78、秒数紧贴时间右端（上标式，
  带右边界钳制）、日期 baseline=98、农历 112；电台页状态点 + 时长胶囊框在上排
  （框画在静态底图、数字走 `drawDynamic` 局部刷新）、台名 16pt baseline=92、元信息 110。
- 动态脏行区间仍是 `secondsY0=44 / secondsY1=70`，**性能零回退**。

### Web（`internal/webserver/assets/index.html`，整页重写）

- 左栏固定「屏幕镜像（深色设备内框）+ Now Playing 播放条 + 折叠的显示设置」；
  右栏用「电台 / 设备 / 状态」三个 Tab 分流，同一时刻只展示一组信息。
- 所有控件仍挂在原来的 id 上，M2 的 API 调用与状态轮询逻辑完全保留；
  新增的只有 Tab 切换。页面切换、刷新、显存原始放到屏幕卡片底部一行。
- 电台列表固定 36px 行高 / 468px 可视高度（13 整行，不再露半行），
  停止态不高亮、详情显示「已停止 · 点播放继续收听」。
- 「这一版做了什么」收进「状态」Tab 底部默认折叠的 `<details>`。

### 验证

`go vet` 与 ARM 静态编译通过；无头 Chrome 实拍确认两栏/Tab/列表/镜像正常；
真机播放「清晨音乐台」确认屏幕自动切页、时长走动、停止回时钟页且无残留进程。
常驻 **CPU 3.0% / RSS 14.4 MB**、刷屏 0.226 ms，与改版前持平。
设备 `ui.conf` 由 `neon` 切回 `theme=vivid`（`brightness=100` 保持用户原值），
所以打开就是新的极简配色；下拉框仍可随时切回其它主题。

## M3：服务资源抢占仲裁（2026-11-07 16:33，已上线）

需求：「小智开启时他要占用屏幕和喇叭，其它占用屏幕和喇叭的服务就要停止，以此类推」。
做法不是给小智写特例，而是定义**资源 + 声明者 + 优先级**，任何服务从任何入口启动都适用。

### 模型

资源：`screen`(/dev/fb0) / `speaker`(PCM) / `mic`。
同一资源上只允许优先级最高的活跃者占用，其余冲突者被停止或暂停；
同优先级先到先得。抢占者退出后自动恢复（见下表 AutoResume 列）。

| 声明者 | 资源 | 优先级 | 探测 | 停止动作 | 自动恢复 |
|---|---|---:|---|---|---|
| 小智语音 | 屏幕/喇叭/麦克风 | 100 | `XIAOZHI_AI_*` 进程 | 手动释放（最高优先级，不自动停） | 否 |
| USB 声卡直放 | 喇叭 | 80 | `arecord` | `audio_stop.sh` | 否 |
| 网络收音机 | 喇叭 | 60 | akucenter 内部状态 | `radio.Stop()` | 否（避免突然出声） |
| 网易云音乐 | 喇叭 | 55 | `mpg123` | `POST :80/api/music/stop` | 否 |
| AirPlay / DLNA / 蓝牙 A2DP | 喇叭 | 50 | 进程名 / PCM `owner_pid` | `systemctl stop <unit>` | 是 |
| 老 FM | 屏幕/喇叭 | 40 | `FMRadio` | `systemctl stop fm` | 否 |
| showtime / sys_boot | 屏幕 | 30 | 进程名 | `systemctl stop` | 否 |
| 时钟 / 电台页 | 屏幕 | 10 | 恒活跃（基线） | **暂停刷屏**（不是停服务） | 是（强制） |

关键设计：
- **收音机不声明 screen**：它的电台信息页由 display 代绘，否则自己会把时钟渲染停掉，反而看不见。
- **display 被抢占时暂停帧缓冲写入**，而不是停 akucenter —— Web 控制台、API、镜像必须继续可用；
  恢复时清空静态底图缓存，强制整屏重建，把别人留在显存上的画面擦干净。
- **被动探测**：aku-web(:80) 是用 `exec.Command` 直接 fork 三个 XIAOZHI 进程、用 `killall` 停的，
  不走 systemd，`systemctl is-active xiaozhi` 会误报。所以读 `/proc/*/comm` 的进程名
  （`cmdline` 作兜底，注意 comm 会把 `XIAOZHI_AI_SOUND` 截成 `XIAOZHI_AI_SOUN`）+ 
  `/proc/asound/card0/pcm0p/sub0/status` 的 `owner_pid`，零 fork、覆盖全部启动入口。
  每秒扫一遍约 30 个进程，只读 comm 一次（不读 cmdline），把仲裁开销压到 +0.3% CPU。
- 老控制台 / APP / 按键 / systemctl 任一入口启动的功能都能被自动识别，**未改动任何厂商程序**。

### 接口与界面

- `GET /api/arbiter/state`：资源占用、声明者状态、最近 60 条事件、策略。
- `POST /api/arbiter/policy`：`enabled` / `auto_resume` / `interval_ms` / 单项 `claims` 覆盖，落盘 `arbiter.json`。
- `POST /api/arbiter/release` `{"name":"xiaozhi"}`：手动释放占用者（同时通知 aku-web、systemd、清残留进程）。
- `POST /api/arbiter/tick`：立即重新仲裁。
- `radio.Play` 前置 `CanClaim` 守卫：喇叭被更高优先级占用时直接 **HTTP 409**，不启动播放器。
- Web 新增「资源」Tab（`#arb` 深链接）：两张资源卡、优先级表、三个策略开关、事件流；
  小智占用屏幕时左栏镜像自动切到 `/api/screen-raw.png` 真实显存并显示提示条。
- `-no-arbiter` 可整体关闭；`arbiter.json` 不存在时用内置默认策略。

### 修过的 bug

首版恢复条件错写成「被压制者自己是否还在跑」，导致 AirPlay 被小智停掉后下一秒又被拉起，
形成 `preempt → resume → preempt` 无限震荡。改为**只看抢占者是否还占用资源**，并给
stop/resume 失败加 10 秒冷却，避免每秒重试刷日志。修复后连续观察 8 秒，AirPlay 稳定 inactive。

### 真机端到端验证（16:32，全部通过）

| 步骤 | 结果 |
|---|---|
| 播「清晨音乐台」 | `speaker=网络收音机`、`page=radio`、PCM owner = gst-launch |
| 播放中启动 AirPlay | 3 秒后 `inactive`，事件「网络收音机(60) 已停止 AirPlay(50)」 |
| 启动小智 | gst 无残留、`radio=stopped`、屏幕/喇叭 owner=小智、`display_suspended=true` |
| 小智中再点播放 | HTTP 409 + 明确文案，播放器根本没启动 |
| 小智退出 | display 自动整屏恢复、时钟页完整干净、收音机**不**自动重播、AirPlay 自动拉回 |
| 显存实拍 | 稳定态是完整小智界面，两帧差异 `bbox=None`；启动瞬间抓到过 LVGL 逐块刷屏的中间态残影，2 秒后自动消失，**不追加清屏补丁**（会与小智抢写 fb0） |
| 常驻开销 | 稳态 **CPU 3.3% / RSS 12~13 MB**（M2 为 3.0% / 14.4 MB），load 0.54 |

`go vet` 与 ARM 静态编译通过，JS 语法与 DOM id 引用检查通过，无头 Chrome 实拍「资源」Tab 正常。

回退：`cp /opt/aku/akucenter/akucenter.m2.bak /opt/aku/akucenter/akucenter && systemctl restart akucenter`，
或启动时加 `-no-arbiter`。旧 M1 备份 `akucenter.m1.bak` 与 `install-m2.sh --rollback` 仍可用。

### 用户决策（2026-11-07 16:45）

- **开机自启：暂不启用**。`akucenter` 保持 `disabled` + `active`（手动启动），原因是后续还要继续加功能；
  等功能齐备、整机验收后再单独决定 `systemctl enable akucenter`。当前所有部署脚本都不会 enable 它。
- **蓝牙：参与仲裁（用户确认保留）**。原先是内置默认值（无配置文件），现已通过
  `POST /api/arbiter/policy` 显式落盘到 `/opt/aku/akucenter/arbiter.json`，值不变、只是固化：

  ```json
  {"enabled":true,"auto_resume":true,"interval_ms":1000,
   "claims":{"bluetooth":{"priority":50,"managed":true,"auto_resume":true}}}
  ```

  实际行为：仅在 A2DP 真的有音频流（PCM `owner_pid` = `bluealsa-aplay`）时才算占用喇叭；
  与 AirPlay / DLNA 同级 50（先到先得），低于收音机 60 / UAC 80 / 小智 100；
  radio 启动前 `CanClaim` 会检查它；被抢占时执行 `systemctl stop bluealsad-aplay`，
  抢占者退出后 `systemctl start bluealsad-aplay` 自动拉回。

- **已知边界（本次刻意不动蓝牙链路）**：停的是本地播放桥，手机端 A2DP 推流仍在继续，
  设备只是不出声，`bluealsad` 也仍在解码。考虑到此前蓝牙丢包 / 怪声问题尚未根治，
  没有额外加「断开连接 / 重协商 codec / suspend」这类会改变射频链路的动作。
  若希望「被抢占时手机也一起暂停」，需要再加 BlueZ `Disconnect` 或 A2DP suspend，
  列为 M4 可选功能，须用户确认后再动。
- 设备侧复核：`bluealsad-aplay.service` active running（`Restart=on-failure`）、
  `bluealsad.service` active，PCM 当前 `closed`，资源 Tab 蓝牙开关显示「参与仲裁」。
  若临时不想让 A2DP 被打断，仍可在「资源」Tab 关掉该开关（写回 `arbiter.json`，重启保留）。

## M4：养成系机器人伙伴（2026-11-07 17:30，已上线）

需求：「在首页黑屏和时钟之间加一个智能机器人按钮；现有表情太丑，想要更可爱、可互动的机器人，最好有养成系表情库并发出对应声音；实在做不到才随机显示 `/opt/aku/web/emotions`」。
**结论：完整版做了，原厂表情随机播放作为兜底模式一并保留。**

### 首页与屏幕

- Web 左栏页面切换改为 `时钟 | 机器人 | 黑屏 | 测试`，机器人按钮正好夹在黑屏与时钟之间（原「测试」挪到末尾）；点击切 `page=pet`。
- `internal/fb/shapes.go` 新增 SDF 矢量图元：Disc / Ellipse / Ring / RoundRect / Stroke / Line / Arc / Heart / Star / VGrad，边缘按覆盖率羽化 1px。机身全部程序化绘制，**不依赖任何位图资源**。
- `internal/render/pet.go`：6fps 动画 —— 呼吸浮动、定时眨眼、天线灯闪烁、挥手、互动弹跳、爱心/星星/音符/Zzz 粒子、夜空渐变与漂浮星点。顶栏是名字 + Lv + 亲密度，底栏是台词 + 经验条。
- 等级装饰：Lv3 加围巾、Lv5 天线灯变金、Lv8 戴皇冠。

| 表情 | 解锁 | 表情 | 解锁 | 表情 | 解锁 |
|---|---:|---|---:|---|---:|
| 打招呼 / 眨眼 / 开心 / 害羞 / 好奇 | Lv1 | 犯困 / 爱心眼 / 吃东西 | Lv2 | 惊讶 / 星星眼 / 委屈 | Lv3 |
| 生气 / 睡着了 | Lv4 | 转圈圈 / 升级啦 | Lv5 | 共 15 种 | — |

### 养成与互动

| 操作 | 饱食 | 心情 | 亲密 | 经验 | 表情 / 音效 |
|---|---:|---:|---:|---:|---|
| 喂食 | +18 | +4 | +2 | +6 | 吃东西 / 咀嚼 |
| 玩耍 | −7 | +16 | +5 | +9 | 星星眼 / 上行琶音 |
| 摸头 | — | +9 | +7 | +4 | 害羞→爱心眼 / 双音 |
| 说话 | — | +4 | +3 | +3 | 惊讶 / 上滑音 |
| 随机 / 图鉴点选 | — | — | — | +1 | 已解锁范围内随机或指定 |

状态落盘 `/opt/aku/akucenter/pet.json`；离线每小时饱食 −5、心情 −4（最多计 12 小时，避免回来「饿死」）；经验满可连跳升级，触发「升级啦」庆祝 + 专属音效。Web 新增第 5 个「伙伴」Tab：四条状态进度、5 个互动按钮、表情图鉴（未解锁灰显并标 Lv）、音效/样式开关、改名（1~8 字）。

### 声音与资源仲裁

- `internal/pet/sound.go` 用 Go 现场合成 9 个 22.05kHz / 16bit 单声道 WAV（正弦+谐波、滑音、方波、咀嚼三角波、AD 包络），首次启动生成到 `/opt/aku/akucenter/sounds/`（合计约 136KB），播放走系统自带 `aplay -q -D default`。不引第三方解码库、不联网。
- 仲裁器新增 `pet` 声明者（speaker，优先级 20，**不参与 winners**），播放前调用 `CanClaim("pet")`：小智 / UAC / 收音机 / 网易云 / AirPlay / DLNA / **蓝牙 A2DP** / 老 FM 任一占着喇叭时自动静音，表情与养成数值照常，Web 明确提示「喇叭被占用，本次静音」。蓝牙参与仲裁是上一节的用户决策。
- 实测：收音机播放中摸头 → `sound_played=false`、`sound_skip="网络收音机 正在使用喇叭 PCM（优先级 60 > 20）"`；停播后再互动 → `sound_played=true`，日志无 aplay 失败。

### 兜底：原厂经典表情

`internal/pet/legacy.go` 解码 132×132 / 24bit / BGR / bottom-up BMP，从 `emotion1~9` 随机挑一组、最多取 48 帧循环播放（9 组共 30MB，最多加载约 3.4MB 到内存）。Web「样式」一键在「自绘机器人」与「经典表情」间切换。顶栏显示组名，底栏提示切回。

### 接口

| 路径 | 作用 |
|---|---|
| `GET /api/pet/state` | 完整快照：数值、当前表情、表情库、解锁列表、模式、音效开关 |
| `POST /api/pet/interact` | `{"action":"feed\|play\|pat\|talk\|random\|emote:<id>"}`，未解锁返回 400 |
| `POST /api/pet/mode` | `{"mode":"buddy\|classic"}` |
| `POST /api/pet/sound` / `POST /api/pet/name` | 音效开关 / 改名 |
| `POST /api/page` | 新增 `page=pet` |

启动参数：`-pet-conf` / `-pet-emotions` / `-pet-sounds`。

### 性能：pprof 三轮优化

首版 8fps 实测 **CPU 32.5% / 单帧 53ms**。pprof 显示 86% 时间在 `fillSDF`，其中 `math.Hypot` 的 `math.IsInf`/`Max`/`Min` 通用分支占一半以上。

| 轮次 | 改动 | CPU | 单帧 |
|---|---|---:|---:|
| 1 | sqrt + 内联比较替换 Hypot/Max/Min；描边只扫四条边框带；渐变底图后续缓存 | 23.6% | 34ms |
| 2 | fillSDF 不透明内部像素直写 Pix；RoundRect 内部十字用批量 Rect、只有四角走 SDF | 20.9% | 20ms |
| 3 | 帧率 8→6fps（160ms） | **17.6%** | 13~22ms |

时钟页仍是 3.9% / 0.9ms，RSS 约 20MB。动态页开销是主动换来的，切回时钟页即恢复；不用的服务无需常驻机器人页。

### 文件与回退

新增 `internal/pet/{pet,sound,legacy}.go`、`internal/fb/shapes.go`、`internal/render/pet.go`、`cmd/petpreview`（本机造型预览工具）；修改 `render/page.go`、`webserver/{web.go,assets/index.html}`、`arbiter/arbiter.go`、`cmd/akucenter/main.go`。
设备新增 `pet.json`、`sounds/*.wav`；M3 二进制备份在 `/opt/aku/akucenter/akucenter.m3.bak`（md5 `b6c8452598ab003fa89e3556cd52410b`），回退：

```bash
systemctl stop akucenter
cp /opt/aku/akucenter/akucenter.m3.bak /opt/aku/akucenter/akucenter
systemctl start akucenter
```

**`akucenter` 仍 `disabled` + `active`**，按用户决定暂不开机自启。部署过程中重启过一次服务，当时正在播放的网络收音机被中断，验收结束时已停止且无 `gst-launch` 残留。

### 真机验收（17:29，全部通过）

喂食 / 玩耍 / 摸头 → 表情、台词、数值、音效同步；未解锁表情 400 并提示 Lv；经典模式随机抽到 `emotion5 · 48帧` 正常解码播放；喇叭被占静音、空闲恢复发声；Web 伙伴 Tab 与屏幕实拍无重叠、无裁切。成果图：`petpreview/final-sheet.png`、`_debug/pet-web-final2.png`、`petpreview/sheet.png`（15 种表情）。

## M5：物理按键互动 / 出声修复 / 32 种表情（2026-11-07 18:00，已上线）

用户反馈：「屏幕不能触摸，他怎么不会发出声音，表情也太少了，看起来不怎么灵动」。三件事分别处理。

### 1. 屏幕不是触摸屏 → 机身按键直接逗它

设备 evdev 节点（`evtest` 实测）：

| 节点 | 驱动 | 键码 |
|---|---|---|
| `/dev/input/event0` | `axp20x-pek` | `KEY_POWER`(116) |
| `/dev/input/event1` | `1c22800.lradc` | `KEY_VOLUMEUP`(115) / `KEY_VOLUMEDOWN`(114) |

`internal/input/` 用纯 Go `binary.Read` 解 `input_event`（`syscall.Timeval` 按目标架构自动算长度，ARM32 是 16 字节），识别单击 / 双击 / 三连击 / 长按（≥800ms）。

| 按键 | 手势 | 动作 |
|---|---|---|
| 电源 | 单击 | 打开 / 收起机器人页（任意页面都能唤出） |
| 电源 | 双击 / 长按 | 玩耍 / 随机表情 |
| 音量 + | 单击 / 双击 / 长按 | 摸头 / 音量 +3 / 喂食 |
| 音量 − | 单击 / 双击 / 长按 | 说话 / 音量 −3 / 回到时钟 |
| 任一键 | 三连击 | 随机表情 / 玩耍 |

- 电源键只监听不独占。设备 `/etc/systemd/logind.conf` 已是 `HandlePowerKey=ignore`，短按不会关机。
- 音量键平时完全交还系统 `aku_volum`；**只有机器人页**才对 `event1` 发 `EVIOCGRAB` 独占，避免按一下机器人顺带把音量改掉。离开机器人页自动释放（`grabLoop` 每 400ms 对账），进程退出 fd 关闭也会自动释放。
- Web「伙伴 → 物理按键」有映射表、开关、最近 12 条按键日志，以及 5 个**模拟按键**按钮，不用真按机身也能验证整条链路。
- 配置落盘 `/opt/aku/akucenter/keys.json`（`enabled` / `grab_on_pet` / 两个设备路径）。

### 2. 为什么之前听不见

不是 `aplay` 失败（真机 `aplay -D default` rc=0、PCM 正常打开），是**幅度太小**：老 WAV 固定乘 0.62，峰值只有满幅 ~30%（约 −10dBFS），而设备功放停在 `17/63 = −46dB`，叠加后约 −56dB，几乎听不见。

| 修复 | 做法 |
|---|---|
| 满幅归一化 | `renderWAV` 改成先生成 float 采样、求峰值后统一归一化到 92% 满幅（约 +10dB） |
| 功放自动增益 | 播放前读 `amixer get 'Power Amplifier'`，低于 `42/63` 时临时提到 42，**播完恢复原值**；用户设的低音量不会被永久改掉 |
| 失败兜底 | `default` 失败自动回退 `plughw:0,0`；`aplay` 的真实 rc / 输出 / 功放变化都返回给 Web「试听」按钮 |
| 强制重写 | 启动时对比 WAV 内容，不一致就覆盖，避免老文件残留 |
| 自动发声 | 待机换表情时也会偶尔轻声叫一下：≥24 秒最多一次、55% 概率、7:00–23:00、睡觉/犯困时安静 |
| 音色扩充 | 9 → 15 种，新增 giggle / hum / coo / sparkle / dizzy / sing（颤音、琶音、方波连音） |

Web「伙伴设置」新增「试听」（同步返回 aplay 结果）、「增益」开关、「自动」开关。

### 3. 表情太少、不灵动

- 表情库 **15 → 32 种**，Lv1~7 解锁：抛媚眼、东张西望、哼歌、偷笑、吐舌头、嘟嘴、思考、闪亮亮、晕乎乎、得意、掉眼泪、唱歌、跳舞、撒花、装酷、陶醉、泡泡梦等。
- 五官拆成「眼型(14) + 嘴型(14) + 眉毛(3) + 粒子(9)」四层参数表，每种表情独立组合，不是换个台词复用同一张脸。
- 持续微动作：眼珠正弦游移（东张西望幅度更大）、耳朵抖动、天线呼吸灯、身体浮动、挥手、歪头、左右摇摆；**平滑眨眼**每 3.7 秒一次（睁→闭→睁），换表情后再补一次并弹跳；说话 / 唱歌 / 咀嚼的口型逐帧开合；爱心 / 星星 / 音符 / Zzz / 眼泪 / 泡泡 / 面包屑都是运动的粒子。
- 待机表情用**洗牌袋**从已解锁池随机抽，不会连续重复同一个；微表情 1.9 秒、普通 2.6 秒、睡觉 3.6 秒，切换频率比 M4 高一倍；心情 / 饱食 / 深夜会覆盖为相应情绪。
- 帧率 6 → **8fps**（125ms）。

### 接口与文件

| 路径 | 作用 |
|---|---|
| `GET /api/keys/state` | 按键开关、设备打开/独占状态、映射表、最近 12 条记录 |
| `POST /api/keys/config` | `{"enabled":bool}` / `{"grab_on_pet":bool}` |
| `POST /api/keys/simulate` | `{"key":"power\|volup\|voldown","gesture":"click\|double\|triple\|long"}` |
| `POST /api/pet/sound/test` | `{"id":"greet"}`，同步返回 `ok` + aplay/功放诊断文本 |
| `POST /api/pet/boost` / `POST /api/pet/auto-sound` | 功放自动增益 / 待机自动发声开关 |

新增 `internal/input/{keys,keys_linux,keys_other}.go`；改写 `internal/pet/{pet,sound}.go`、`internal/render/pet.go`；修改 `cmd/akucenter/main.go`、`webserver/assets/index.html`。设备新增 `keys.json`、`sounds/*.wav` 重写。启动参数新增 `-keys-conf`。

### 排障记录

第一次真机试听报 `aplay: audio open error: Device or resource busy`：sun4i-codec 只有 1 个播放 subdevice，待机自动发声与 Web 试听的两个 `aplay` 撞在一起，功放增益还互相覆盖。修复：新增 `playMu` 串行化所有播放（含试听），试听不再抢 `soundBusy` 节流标志；`Simulate` 也改成返回真实动作而不是上一条历史记录。修复后连播 3 次全部成功。

### 真机验收（18:01，M5.2，全部通过）

| 项 | 结果 |
|---|---|
| WAV 归一化 | 15 个文件峰值全部 `30145/32767`（92% 满幅），22.05kHz / 16bit / mono |
| 连续试听 ×3 | `ok=true`，`aplay default rc=<nil>`，功放 `36→42→36` 完整恢复 |
| 单次试听（用户原音量） | `ok=true`，功放 `17→42→17`，播完仍是 `27% / -46dB` |
| 按键设备 | `event0`/`event1` 均打开；机器人页 `event1 grabbed=true`，切回时钟页 `false` |
| 手势映射 | 音量+ 单击=摸头、长按=喂食、双击=音量+3；音量− 单击=说话、三连击=玩耍；电源双击=玩耍；时钟页音量键显示「归系统」 |
| 待机灵动 | 36 秒抓 6 帧，表情 `happy → blink → love → giggle → hum → shy`，文字/EXP 无重叠、无裁切 |
| 待机自动发声 | 日志 `17:59:25 greet`、`17:59:56 blip`，约 30 秒一次；无 `aplay` 失败 |
| 互动 | 喂食 → `eat / 好好吃，谢谢~`，`sound_played=true` |
| CPU / 内存 | 伙伴页 8fps **19.5%** / RSS 16.7MB；时钟页 4.6% |
| pprof | `fillSDF` 仍占 56.7%（与 M4 相同，无新热点）；`RoundRectStroke` 10.8% |
| 最终状态 | `page=pet`、`arbiter=true`、收音机 idle、无播放器残留；`akucenter` = `disabled` + `active` |

成果图：`petpreview/m5-sheet.png`（32 种表情总览）、`petpreview/m5-device-final.png`（真机 6 帧）、`_debug/m5-web-final.png`（真机 Web 伙伴面板）。最终 ARM ELF md5 `83186cbefa1f16717a1fc8a119f6b4d9`。

设备新增 `keys.json`（默认配置已固化）；`pet.json` 新增 `sound_boost` / `auto_sound` 两个字段，老配置缺字段时按默认 `true` 处理。测试过程中模拟按键把音量调高过，收尾已恢复用户原来的 17/63。

回退点：M4 二进制 `/opt/aku/akucenter/akucenter.m4.bak`，与 M3 的 `.m3.bak` 并存；复制回去重启即可。`akucenter` 仍保持 **`disabled` + `active`**（用户决定，等功能加完再决定自启）。

## M6：拟音音效库、12fps 待机动作、首页音量条

用户反馈：「声音很奇怪、太基础」「动起来还是不够灵动」「把音量控制条放到时钟和机器人下面」。这一版全部处理，**纯 Go 实现，没有新增任何依赖或资源文件部署**。

### 1. 声音从「蜂鸣器」换成带配器的小乐句

`internal/pet/sound.go` 重写为一个小型离线合成器：首次启动生成 16bit WAV 落到 `sounds/` 并写 `.pack` 版本标记，之后直接交给 `aplay`，**运行时零合成开销**。生成链路：加法合成钟琴（6 个非谐分音各自衰减）、Karplus-Strong 拨弦（马林巴）、3 组时变共振峰的元音「娃娃音」（声门谐波源 + F1/F2/F3 带通 + 元音滑移）、柔和和声垫音与低频托底、沙锤噪声；每个音效是 3~6 个事件按时间叠出来的小乐句（大调上行=开心、小调下行=委屈、高音簇=撒花、颤音元音=晕乎乎、连跳元音=偷笑），再统一过 40Hz 直流阻塞、`tanh` 软限幅、三段梳状混响 + 低通、6ms 淡入淡出、峰值归一化到 89%。

15 段音效本机实测：时长 0.36~1.67s，峰值 `29162/32767`、无削波、无直流漂移，RMS 约 `9.7k~19.6k`（老版是短促单音，能量稀疏得多）。设备没装 espeak / ffmpeg / sox，所以走离线合成而不是在线 TTS。

`sounds/.pack` 是版本标记：内容不变就不会重算，**用户自己替换的 WAV 不会被覆盖**；想恢复内置音色删掉 `.pack` 重启即可。功放自动增益、`default`→`plughw` 回退、`playMu` 串行化、喇叭仲裁守卫都保持不变。

Web「伙伴设置」新增 `音色` 说明行，`试听` 改成 15 种音效下拉（`GET /api/pet/sounds`），可逐个试听并同步看到 aplay / 功放诊断。

### 2. 12fps + 待机动作编排

`internal/pet/pet.go` 新增动作调度器：每 1.1~3.2 秒空档后随机挑一个不重复的微动作（随风摆 / 张望 / 点头 / 伸懒腰 / 蹦跳 / 摇头 / 转圈），互动也直接触发对应动作（喂食=点头、玩耍=蹦跳、摸头=转圈、说话=张望、升级=蹦跳）。动作参数进 `View.Motion / MotionSince / MotionDur`，渲染层据此做形变。

`internal/render/pet.go` 引入统一坐标变换 `petXform`（中心 81,66），头 / 身体 / 耳朵 / 天线 / 五官 / 手全部走同一套平移与挤压拉伸，不会错位：

- 呼吸缩放（横向 +2%、纵向 −2% 反相）、双频摆动、表情切换弹跳；
- 蹦跳时离地 11px、落地压扁、影子同步缩小变淡；伸懒腰纵向拉长 11% 并打哈欠；转圈时横向压到 58% 模拟侧身并撒星星；
- 眼珠改成「盯住一会儿 → 快速扫视」的 saccade（哈希目标 + 缓动），不是机械正弦；3.7 秒单眨 + 9.3 秒一组双眨；
- 肚皮呼吸光晕、天线外圈光晕、耳朵双频抖动、粒子上浮拖尾。

帧率 8 → **12fps**（83ms）。`PetFrameInterval` 同时驱动主循环休眠与缓存 key，两者保持一致。

### 3. 音量条移到首页

音量滑块从「设备控制」Tab 移到左栏第一张卡片内、**页面按钮（时钟 / 机器人 / 黑屏 / 测试）正下方**，屏幕不能触摸时不用切 Tab 就能调。新增「静音 / 恢复音量」按钮，记住静音前的数值。DOM id 仍是 `volRange / volVal`，老 API `/api/volume` 不变。

### 接口与文件

| 路径 | 作用 |
|---|---|
| `GET /api/pet/sounds` | 15 种音效的 id / 中文名 / 音色版本，供试听下拉 |
| `POST /api/pet/sound/test` | `{"id":"happy"}`，同步返回 aplay 与功放诊断 |

改写 `internal/pet/{sound,pet}.go`、`internal/render/pet.go`、`webserver/assets/index.html`；`cmd/akucenter/main.go` 与 `render/page.go` 只改帧率注释。设备 `sounds/*.wav` 全部重写（约 760KB）并新增 `sounds/.pack`。

### 真机验收（18:28，M6.2，全部通过）

| 项 | 结果 |
|---|---|
| 音效库 | 15 段 WAV，0.36~1.67s，峰值全部 `29162/32767`、无削波；`sounds/.pack = m6-rich-1` |
| 首次启动 | 合成 15 段耗时约 10s（老设备 ARM 单核），之后 `.pack` 命中不再重算，重启 2.7s |
| 试听 ×3 | `greet / levelup / giggle` 全部 `ok=true`、`aplay default rc=<nil>`，功放 `27→42→27` |
| 连续互动 | 快速连点会提示「上一段还在播，已排队补播」，日志 `伙伴音效补播: surprise`，播完功放恢复 |
| 待机动作 / 表情 | 8 帧抓屏出现 `breeze / nod / stretch`，表情 `curious→love→tongue→happy→blink→love→love→shy` |
| 互动动作 | 喂食=nod、玩耍=hop、摸头=swirl、说话=peek、升级=hop |
| 音量条 | 首页页面按钮正下方，含数值与静音/恢复按钮；`/api/volume` 不变 |
| CPU / 内存 | 伙伴页 12fps **26.8%** / RSS 17.2MB / render 21.0ms；时钟页 **5.2%** |
| 服务 | `disabled` + `active`，仲裁启用，收音机 idle，无播放器残留，无 aplay 失败 |
| 最终 ARM ELF | md5 `eafa4c7e1f022e30ed7902788ba033af` |

成果图：`petpreview/m6-spectrogram.png`（新音色语谱）、`petpreview/m6-actions.png`（转圈/蹦跳/张望动作序列）、`petpreview/m6-device-final.png`（真机 8 帧）、`_debug/m6-final-home.png` / `_debug/m6-final-pet.png`（真机 Web）。

回退点：M5 二进制 `/opt/aku/akucenter/akucenter.m5.bak`，与 `.m4.bak` / `.m3.bak` 并存；复制回去重启即可。`akucenter` 仍保持 **`disabled` + `active`**（用户决定，等功能加完再决定自启）。

> 注意：新音色是**首次启动在设备上现场合成**的，第二台设备首次开机时控制台会晚约 10 秒才可用；若嫌慢，可把本机 `sounds/*.wav` 与 `.pack` 一起预置进去，启动即跳过合成。

## M8：小宝宝声线 / 抢屏不再打架 / Q 版造型收尾（2026-11-07 22:55，已上线）

用户原话：「新的声音更加奇怪了 我家宝宝是个女孩子 这个小机器可以按照初音未来做Q版的 优化小宝宝的声音就好了。还有个问题我开小智什么会占用屏幕的应用会和机器人抢屏幕 这个也要优化下」。

### 1. 声音为什么「更加奇怪」——四个真凶

前两版都是「声门脉冲 → 时域共振峰滤波」，听起来像变声器。逐项复盘后定位到：

| # | 问题 | 后果 |
|---|---|---|
| 1 | 基频跑到 **1046~1568Hz**，而元音 F1 只有 320~520Hz | 谐波几乎全落在共振峰以外，滤完只剩零星高次谐波 → **哨音** |
| 2 | 声门源叠加一阶差分 ×0.6 提亮 | 脉冲边沿被放大 → **刺耳的「嗡」** |
| 3 | 副声部 +0.35% 失谐 | 两路拍频 → 廉价 chorus 的**「抖」** |
| 4 | 整段长元音 + 5.2Hz 正弦颤音 | 像合成器 pad，**不像人** |

另外还挖出一个**贯穿前两版的隐藏 bug**：噪声发生器 `lcgNext` 写成 `float64(int32(*s>>16))/32768`，而 int32 满量程是 2^31 —— 等于把噪声放大了 **65536 倍**。所有「气声」其实都是满幅白噪声，靠 `tanh` 硬压回去，那层「刺啦刺啦」的塑料味就是它。

### 2. 新方案：谐波加法 + 共振峰包络

不再做时域滤波（没有滤波器振铃，也就没有电子味），改成逐个谐波算幅度：

```
A(k) = 共振峰响应(k·f0) × 声门频谱倾斜(k·f0)      // 5 级串联共振峰求幅度响应
s(t) = Σ A(k)·sin(k·φ)                            // 谐波同相 → 像声门脉冲
```

- **音高**：严格关在 **380~780Hz** 的女童说话音区，绝不破 800Hz；音节内滑动、句尾下坠，长音才给 0.8% 慢颤音，另加每块 ±1% 的**随机游走**（真人音高是「飘」的，不是正弦）；
- **元音**：换成女童共振峰（F1 更高、带宽更宽：95/125/170/210/270Hz），/i/ 的 F1 贴近基频，刚好留住厚实基频；
- **辅音**：每个音节都带 m/n/b/d/g/p/t/k/h/y/w，爆破音后留 25~45ms 静默，气声按 18% 混入；
- **句子**：2~5 个短音节 + 自然停顿，像咿呀学语而不是唱歌；15 段全部重写（「嗯？」「呀呀」「姆咕姆咕」「姆啊～+啵」「阿咕」「嘀啦嘀啦」…）；
- **配器**：钟琴/拨弦只做点缀，压到 -14dB 以下，不再盖过人声。

| 音效 | 时长 | 主能量带 | 谱平坦度 | 说明 |
|---|---|---|---|---|
| greet | 0.75s | 300~1k 占 82% | 0.019 | 「啊咦！」两音节上跳 |
| love | 0.89s | 300~1k 占 83% | 0.015 | 鼻音 + 长元音 + 「啵」 |
| sing | 1.36s | 300~1k 占 44% / >1k 56% | 0.016 | 440/480/540/480/580 五音 |
| sleep | 1.44s | 300~1k 占 77% | 0.004 | 下行哼鸣 + 慢颤 |

谱平坦度全部 ≤0.025（白噪声≈0.8），说明输出是干净的谐波而不是噪声。

### 3. 抢屏：从 1 秒压到 50 毫秒

原来小智启动后，`akucenter` 最多要等 **1 秒**才发现「屏幕被别人写了」，这期间两边交替刷 `/dev/fb0`，就是看到的闪屏。三处改动：

1. **显存被写检测**（`fb.Device.ForeignWrote`）：`/dev/fb0` 是 `MAP_SHARED`，我们写过的每一行记一个校验和；任何别的进程动了显存，下一帧立刻发现。代价是每帧 5.4k 次比较（<0.3ms）。
2. **等待切三段**：渲染循环的 `Sleep(d)` 拆成 3 段 27ms，段间检查显存 → 发现延迟从「一整帧 83ms」降到「1/3 帧」。发现即 `arbiter.Kick()`，不等 1 秒周期。
3. **/proc comm 缓存**：一次 tick 原来要 open/read/close 一百多个 comm，单核 A13 上要 **40~50ms**；现在只对「新出现或不到 3 秒」的 pid 重读 comm（fork→exec 的窗口靠这 3 秒覆盖），稳态 tick 只要 10~16ms。

实测（假 `XIAOZHI_AI_GUI` + 60ms 一帧的抢屏者，25ms 采样 fb0）：

| 指标 | M6 | M8 |
|---|---|---|
| 抢屏者首帧 → 让出屏幕 | 最长 ~1000ms | **52ms**（日志检测 45.362 → 抢占 45.402） |
| 抢屏后仍夹着的 akucenter 帧 | 十几帧 | 0~2 帧 |
| 小智退出 → 恢复整屏 | 1s 内 | 1s 内（整屏重绘，无残影） |

### 4. 其余

- **Q 版造型收尾**：Lv8 的「三根金线皇冠」在 162px 上糊成一团乱线，换成两枚金色星形发夹，1 倍尺寸下也干净。
- **渲染优化**（顺手做的）：`Arc` 改成自己扫 bbox + 平方距离先否，`Disc` 内部整块直写只在边缘求覆盖率 —— 伙伴页 CPU **41.5% → 34.1%**，渲染结果逐像素完全一致（32 张预览图 md5 全等）。
- **新增 `cmd/soundgen`**：本机合成 15 段音色并打印时长/峰值/RMS/频带能量/谱平坦度/基频，还能导出频谱图；`pet.RenderSoundsTo(dir)` 可给第二台设备预置音色包。

### 真机验收（22:55，全部通过）

| 项 | 结果 |
|---|---|
| 音效库 | 15 段现场合成 **7.5s**（比 M6 的 10s 快），`sounds/.pack = m8-baby-1`，15 个 WAV 全部落盘 |
| 试听 | `greet/happy/love/giggle/sing/levelup` 全部 `ok=true`、`aplay default rc=<nil>`、功放 `27→42→27` |
| 抢屏 | 首帧 → 让出 **52ms**；日志 `检测到 /dev/fb0 被其他进程写入` → `仲裁: xiaozhi 抢占screen → 停止 display`；小智退出 3s 后 `恢复 display`，屏幕整屏重建 |
| CPU / 内存 | 伙伴页 12fps **34.1%** / RSS 16.8MB；tick 10~16ms（原 40~50ms） |
| 造型 | 真机镜像 4 倍放大核对：双马尾 / 耳机 / 白上衣 / 领带 / 百褶裙 / 腮红 / 星星发夹齐全，无裁切、无花屏 |
| 服务 | `disabled` + `active`（用户决定，仍未开机自启），仲裁启用，收音机 idle，无播放器残留 |
| 最终 ARM ELF | md5 `0611510b7ef42f9608be438174599c1a` |

成果图：`petpreview/m8-spec.png`（15 段音色频谱）、`petpreview/m8-zoom-happy2.png`（造型 4 倍）、`_debug/dev-m8-pet-4x.png` / `_debug/dev-m8-pet1-4x.png`（真机镜像 4 倍）。

回退点：M7 二进制 `/opt/aku/akucenter/akucenter.m7.bak`（`eafa4c7e…`），与 `.m3/.m4/.m5` 备份并存。

> 音色仍是**首次启动现场合成**；改 `packVersion` 才会重算，用户自己替换的 WAV 不会被覆盖（删 `sounds/.pack` 可强制恢复内置音色）。

## M9：按参考图重做造型 / 表情库 32 → 60 套日常（2026-11-07 23:30，已上线）

用户给了一张初音未来（PJSK 风格）的宣传图，要求「仿造这个初音做几十套日常的表情」。

### 1. 造型：从「有初音元素」到「像初音」

| 部位 | M8 | M9 |
|---|---|---|
| 双马尾 | 从耳后一束直直垂下，宽 9.6→3.4px | 发根移到头顶两侧、中段外蓬到 ±55px，宽 8.2→3.9 的「中间粗两头细」，末端再散成三束渐细发丝 |
| 发丝高光 | 沿曲线点一串圆点 | 沿**切线**方向画短线（圆点在 162px 上像挂了一串水珠，是这一版最先修掉的错误） |
| 耳机 | 深灰耳罩 + 青绿细条 | **黑底 + 品红描边**（参考图配色），耳罩内侧青绿呼吸灯，麦克风小球改青绿 |
| 领口 | 深灰 V 线 | 青绿 V 领 + 白色内衬线 |
| 眼睛 | 两点白高光 | 主高光 + **星芒** + 下眼睑小反光，接近参考图的眼型 |
| 发色 | #3ECFC4 | 提亮到 #45D9CE（初音绿） |

### 2. 表情：32 → 60 套，覆盖一天的生活

新增 28 套，都按「一台桌面小机器一天会遇到的场景」挑：

| 类别 | 表情 |
|---|---|
| 起居 | 起床（太阳+打哈欠）、刷牙（牙刷+泡沫）、喝牛奶（杯子+白胡子）、伸懒腰 |
| 吃喝 | 喝奶茶（珍珠+吸管）、吃面（深色碗+筷子+热气）、冰淇淋（甜筒+融化滴）、吃蛋糕（蜡烛） |
| 天气 | 晒太阳（太阳）、下雨（乌云+雨丝）、好冷（围巾+雪花）、好热（扇子+汗） |
| 一个人的生活 | 看书、写作业（本子+铅笔）、打游戏（手柄）、玩手机（消息气泡）、拍照（相机+闪光）、浇花（水壶+花）、喂猫（小猫+饭碗）、做菜（锅+蒸汽）、充电（电池+闪电） |
| 夜与节庆 | 看月亮、数星星、做梦（云+泡泡链）、拆礼物（礼盒+丝带）、要迟到（闹钟+汗）、找东西（放大镜+问号）、抱抱 |

**表情系统从 4 个自由度扩到 5 个**：`eyes / mouth / brows / extra / prop`。新增的 `prop` 是 29 种小道具，全部用 SDF 图元现画（没有任何位图），所以挤压拉伸、等级装饰叠加时都不糊。

另外补了 **8 种粒子**（雨丝、雪花、汗、热气、水、泡沫、闪电、问号）和 **3 种嘴型**（哼唱 hum、含吸管 sip、吸面 slurp）。

### 3. 让它「像活着」的两处编排

- **一天的生活节奏**（`routines`）：6~10 点会在起床/刷牙/牛奶/晒太阳里挑，11~14 点吃喝，17~21 点看书打游戏浇花，21 点后看月亮数星星做梦。命中率 55%，其余落回通用池，避免每天同一时刻永远同一张脸。
- **每个表情配身体动作**（`motionFor`）：刷牙/游戏/找东西会摇头，吃面/看书/充电会点头，晒太阳/下雨/数星星会随风轻摆，抱抱/开心会蹦跳。

### 4. 解锁门槛：从 8 级压到 2 级

原来 60 套按 Lv.1~8 分布，而设备上的伙伴是 **Lv.3**，等于有 36 套永远看不到。改成 **Lv.1 给 40 套、Lv.2 给剩下 20 套**——等级原本的仪式感交给 EXP 和亲密度，表情本身不该让用户「看不到几十套」。

> 实测设备 Lv.3 时 `unlocked` 长度 = 60，图鉴全部可点。

### 5. 踩过的坑（都写在代码注释里了）

| 现象 | 原因 | 修法 |
|---|---|---|
| 头被两团青绿包住 | 马尾起点太靠内 + 宽 10~12px | 起点移到 ±32、宽度收到 8.2，末端 3.9 |
| 发梢像挂了一串水珠 | 用圆点画高光和分叉 | 高光改沿切线短线，发梢改渐细的线 |
| 伞怎么看都像发饰 | 半圆放在头顶，162px 上没有伞柄可画 | 改成「乌云 + 落雨」，辨识度立刻上来 |
| 白碗/白书/白杯子在白上衣上看不见 | 同色无描边 | 统一加深色 RoundRectStroke |
| 抱抱像有四只手 | prop 里又画了一套手臂 | 只画「张开」的斜臂覆盖默认手臂 |
| 委屈变生气 | droop 眼型自己画了斜眉，又叠了 worry 眉 | droop 不再画眉，交给 brows 层；worry 改成八字（外低内高） |
| 打游戏像惊恐 | wide 眼型（纯白圆+黑瞳）配大张嘴 | 换 sparkleEye + grin |

### 6. 真机验收

| 项 | 结果 |
|---|---|
| 表情总数 | 60（`library` 60 / Lv.3 设备 `unlocked` 60） |
| 真机抓屏 | 起床、刷牙、牛奶、吃面、下雨、月亮、礼物、抱抱逐张核对：道具均可辨认，无花屏、无遮挡 |
| CPU / 内存 | 伙伴页 12fps **36.4%** / RSS 16.1MB（M8 为 34.1%，道具层 +2.3 个点；马尾段数从 22 降到 16 后回落的） |
| 控制台 | 图鉴改为限高滚动，标题「60 套日常」，页头/页脚版本号 M9 |
| 服务 | `disabled` + `active`（仍未开机自启） |
| 最终 ARM ELF | md5 `535d7ebb54ef1220db1f72a5371cdd06` |

回退点：`/opt/aku/akucenter/akucenter.m8.bak`（M8，`0611510b…`）。

成果图：`petpreview/m9-sheet.png`（60 套总览）、`_debug/dev-m9-8up.png`（真机 8 连拍）。

## M10：按参考图重做初音 Q 版造型（2026-11-07 23:55，已上线）

用户给的参考图是 Project SEKAI 风格的初音：发量极大的青绿双马尾、黑底品红描边的方角耳机、分离式深色袖套、白无袖上衣 + 青绿领带 + 深色百褶裙。要求「以这个初音为原型做」。

### 1. 造型：M9 的问题在哪

| 部位 | M9 | M10 |
|---|---|---|
| 双马尾 | 等宽圆盘串成的「柱子」，从耳后直直垂下 | 三次贝塞尔中心线（发顶侧后 → 大幅外扩 → 收回裙摆），宽度 3.2 → 11.6 → 2.2 的「中间粗两头尖」 |
| 马尾质感 | 两层圆盘（深底 + 偏移亮层） | 单层同色 + 沿外轮廓的折线描边 + 内侧高光 + 中段分股线 |
| 发梢 | 三根圆点串成的「滴」 | 主发束收尖到 2.2px，再补三根短扇发丝 |
| 耳机 | 圆角胶囊耳罩（看着像两颗黑药丸） | 方角耳罩（圆角 2.4）+ 品红内缘 + 青绿灯条，黑横梁收在发际线以内 |
| 麦克风 | 短粗一段，不明显 | 耳罩下沿 → 下巴的两段细线 + 小胶囊，是初音最强的识别点之一 |
| 刘海 | 4 个圆盘串成的「馒头」 | 8 束三级递细的尖发（粗线叠画），长度差 ±3.6px |
| 鬓发 | 直筒两条 | 太阳穴 → 下巴的三段收尖，末端外撇 |
| 眼睛 | 部分表情还是「两个黑球」 | 统一 `animeEye`：外框 → 青绿虹膜 → 下缘提亮 → 瞳孔 → 上睑粗线 → 星芒 → 外眼角睫毛 |
| 手臂 | 竖直 8×11 方块，几乎看不见 | 肩→腕胶囊 + 腕口青绿圆环 + 手；抬手时整条手臂转成横向 |
| 裙子 | 等宽深色方块 | 三层递宽叠出 A 字 + 青绿腰线 + 裙摆边 |
| 腮红 | 6.8×3.6 大粉斑 | 5.4×3.0，透明度 120 → 105 |

配色也补了一个 `sleeve`（#39445E）：原来的 `outfit2`（#2A3145）和背景（#101B3A）太接近，深色袖子在深色背景上直接消失。

### 2. 这一版踩的坑（都写进注释了）

| 现象 | 原因 | 修法 |
|---|---|---|
| 马尾表面像竹节 / 鱼鳞 | 两层圆盘：深底盘 + 偏内侧 22% 的亮盘，交界处每 4px 一个「月牙」 | 只铺一层同色，改用折线描边画厚度 |
| 马尾发梢断成一串虚点 | 末端半径 2.2px，采样间距 4.4px，圆盘不重叠 | 采样从 22 提到 30，最小半径 2.2 |
| 发梢像往下滴的颜料 | 三根发丝从 ey-9 画到 ey+10，2px 宽 20px 长 | 缩短到 +1.6~+4.8，起点抬到 ey-6 |
| 耳机像贴在脸颊上 | 耳罩 12×21 且中心偏下（y 50~71），压住腮红 | 上移外移到 y 47~68、x 37~49，并压到刘海底层 |
| 头顶一圈粉色光晕 | 头梁半径 37 恰好等于发际线半径 33+，描边露在剪影上 | 头梁收到 34，藏在头发里面 |
| 脖子到肩像斜挎黑带 | 袖套起点在 y=89.5（锁骨位置），且画在身体之后 | 起点下移到 y=93.5，并把「袖套」挪到身体之前画 |
| 手像悬空的球 | 袖套 5px、袖口压在手下面被盖住 | 袖套→腕环→手三段首尾相接 |
| 抬手时手臂在脸旁变成黑带 | 手腕垂直上抬 10px，撞到下巴和鬓发 | 改成「向两侧张开」，腕点外移、手再往外一格 |
| 刘海像一排馒头 | 每束 4 个圆盘，圆角水滴 | 粗线三段递细（7.0 → 4.3 → 2.1），尖端才是尖的 |
| 数星星 / 委屈 / 哭还是黑豆眼 | `up/droop/cry/wide` 各自单独实现 | 统一走 `animeEye`，靠开合度和瞳孔偏移区分情绪 |

### 3. 性能与验收

| 项 | 结果 |
|---|---|
| 伙伴页 CPU（12fps） | **39~40%**（M9 为 36.4%，马尾采样 22→30、眼睛多了虹膜/上睑/睫毛） |
| RSS | 16.6MB |
| 时钟页 | 3% 左右 |
| 真机抓屏 | 打招呼 / 开心 / 惊讶 / 喝牛奶 / 睡着 / 唱歌 逐张核对：双马尾有体积、耳机为方角带品红边、袖套与腕环连贯、领带与百褶裙清楚，无花屏无裁切 |
| 60 套总览 | `petpreview/m10-sheet.png`，造型与眼型全部一致 |
| 服务 | `disabled` + `active`（仍未开机自启），音量 27/63 |
| 最终 ARM ELF | md5 `2a4d091c0b2dfdf6940049aa9bd65c03` |

回退点：`/opt/aku/akucenter/akucenter.m9.bak`（M9，`535d7ebb…`）。

成果图：`petpreview/m10-sheet.png`（60 套总览）、`_debug/dev-m10-final.png`（真机 6 连拍）。

## M11：Q 版定稿存档 + 半写实 / 真实两版造型 + 三档切换（2026-11-08 00:20，已上线）

用户：「这个 Q 版形象保存，再以这个做一套真实的、不要 Q 版的；伙伴界面做一个 Q 版和真实切换按钮，这样就能多版本切换了，尽可能做多些」。

### 1. 拆出「造型」这一层

原先 `mode` 只有 buddy / classic 两态。这一版把**画法**从**模式**里拆出来：

| 概念 | 取值 | 存在哪 | 说明 |
|---|---|---|---|
| `mode` | buddy / classic | `pet.json` | 自绘 / 原厂 BMP 帧序列（不动） |
| `style` | chibi / semi / real | `pet.json` | **新**：同一套表情、同一套养成数据，只换身体比例 |

- Q 版（chibi）的绘制函数**原样冻结**，重命名为 `drawRobotChibi`，M9/M10 两百多行一行没改 —— 「保存」就是真的不动它。
- 新增 `internal/render/pet_figure.go`：把身体拆成 `figRig` 的二十多个骨架锚点（脸中心、脸横竖半径、眼距、眼半径、颈、肩、胸、腰、臀、裙摆、腿根、脚底、长袜上沿、腕点、马尾根部/外扩/长度/粗细、道具缩放），`rigSemi` / `rigReal` 只是两组数字。换比例不用再复制一份画法。
- 接口：`POST /api/pet/style {"style":"real"}`；`GET /api/pet/state` 里多了 `style / style_desc / styles[]`。切换时 `rev++`，渲染层立刻整屏重建。
- Web：伙伴设置里「造型」改成三连按钮（Q 版 / 半写实 / 真实），选中态高亮，下面一行实时显示该版的说明。

| 造型 | 头身比 | 高度 | 特征 |
|---|---|---|---|
| chibi | 2 头身 | 脸 48px | 大头小身，贴纸感，屏幕再小也看得清 |
| semi | 3 头身 | 20→113 | 有肩线、腰线、长袜与短靴，脸还看得清 |
| real | 4.3 头身 | 20→111 | 细腰（6.8px）、腿占身高一半、长发过腰 |

### 2. 60 套表情怎么复用

没有为每一版重画表情。三个造型共用同一张 `faces` 参数表（眼型 / 嘴型 / 眉 / 粒子 / 道具），靠两个缩放系数落地：

- `drawPetEyes / drawPetMouth / drawPetBrows / drawPetBlush` 各加一个缩放参数。Q 版传 1；semi 传 `ek=0.465 / k=0.52`；real 传 `ek=0.384 / k=0.44`（`ek` 只作用于眼半径，`k` 管嘴、眉、腮红）。
- 眼睛半径 R < 4.6 时走「小眼」简化路径：深色杏仁 → 深青虹膜（0.82R）→ 1~2px 瞳孔 → 1px 高光。原来的三层虹膜 + 上睑粗线 + 星芒 + 睫毛 + 下缘提亮，在 6px 宽的眼睛里只会互相叠加成一团深色糊块。
- 新增配色 `irisDeep = #1B7E84`：Q 版大眼有瞳孔和眼睑压着，`#2ED8C9` 够亮；小眼只有三层色，太亮的虹膜会糊成一团白。
- 道具照旧用 SDF 现画，只是把一个「缩小 + 下移」的 `petXform` 传进去（semi 0.80 / real 0.68），于是碗、书、手柄、礼物在同一套坐标里自动落到腰腹前。

### 3. 这一版踩的坑

| 现象 | 原因 | 修法 |
|---|---|---|
| 眼睛像护目镜 / 墨镜 | 眼半径没跟着头缩小（R=4.3，占脸宽 60%）；虹膜只占 0.72R，等于留了 2.5px 黑框 | 拆出 `ek` 单独缩放眼睛；小眼路径虹膜放到 0.82R |
| 整张脸被头发糊住 | 刘海用「大半径 + 大线宽」的 Arc 当发际线，内半径只有 4px，等于一圈实心环带盖住半张脸 | 环带收薄（线宽 0.92→0.80、半径 ×1.04），只保留发际线，再用 6 束尖发补层次 |
| 额头露出大片像秃 | 只画尖发，不铺发际线 | 先 Arc 铺弧带，再挂尖发 |
| 腮红糊成横贯整张脸的粉带 | 腮红位置跟着嘴走，而写实版的嘴离下巴很近；半径也没缩 | 上移到 `faceRY*0.30`，缩放 0.55 |
| 马尾像两只大耳朵兜在头顶 | 贝塞尔 P1 抬到 rootY-5、外扩 0.72，整条发束从头顶绕出去 | P1 只抬 4.2、外扩 0.38；根部补一个发圈 |
| 耳罩是一整块粉色 / 一整块黑色 | 品红描边矩形内缩量（0.34×宽）比线宽还小，等于实心粉块 | 暗底 + 内缩 0.9px 的细品红边 + 青绿罩心 |
| 白色道具在白上衣上看不见 | 道具层被映射到胸口高度 | 道具整体下移到腰/裙（`propDY`），背景换成深色百褶裙 |
| 改了三版预览图一模一样 | `go build ./...` 没刷新本地的 `petsheet.exe`，一直在看旧图（排查了半天「为什么脸被头发盖住」，其实是旧二进制） | 预览工具一律 `go build -o petsheet.exe ./cmd/petsheet` |

### 4. 性能与验收

| 项 | chibi | semi | real |
|---|---|---|---|
| 伙伴页 CPU（12fps，15s 采样） | 40.7% | 36.8% | 31.1% |
| RSS | 16.6MB | 16.4MB | 16.8MB |

新造型反而更省：头小了，`fillSDF` 的覆盖面积跟着小。

- 真机三版截图：`_debug/m11-styles-dev.png`（同屏对比，无裁切、无越界）；本地三版总览 `petpreview/m11-styles.png`；三版各自的 60 套总览 `petpreview/m11-sheet-{chibi,semi,real}.png`。
- Web：`_debug/m11-web.png`，造型三连按钮选中态、说明文案、伙伴页头部「真实 · 打招呼 · 12fps / 60 种表情」均正常。
- 切换链路：`POST /api/pet/style` 三个值都返回 `ok:true`，日志 `伙伴造型切换: Q 版（chibi）/ 半写实（semi）/ 真实（real）`，`pet.json` 落盘保留。
- 服务：`disabled` + `active`（仍未开机自启）；回退点 `/opt/aku/akucenter/akucenter.m10.bak`（M10，`62961a89…`）。
- 最终 ARM ELF：`85a6251d9eb84d8dd70dec1c4c21415a`，8,585,400 B。

### 5. 已知取舍

- 写实版道具的对比度不如 Q 版：深色道具（相机、手柄、手机）落在深色百褶裙上会偏糊，这是「真实比例 + 162px 屏」的固有矛盾；要彻底解决得给道具单独做一层高对比描边，留到下一版。
- 真实版头只占 1/4，眉毛这种 1px 细节几乎看不出来；靠眼型和嘴型 + 粒子表达情绪，表情之间的差异比 Q 版小，这是比例换来的代价。

## M12：半身构图重做「真实」造型（2026-11-08 02:10，已上线）

用户看完 M11 的三版截图：「这也太丑了吧，能不能生成得和原图差不多」。

### 1. 先算清楚为什么 M11 一定丑

M11 的「真实」版是 4.3 头身全身：132px 高的屏上，脸只剩 21px、眼睛 6px。
6px 宽的眼睛要塞进眼眶、虹膜、瞳孔、高光四层 —— 不管怎么调参数，结果都是一团糊。
这不是画法问题，是**信息量问题**：

| 造型 | 脸高 | 眼宽 | 眼睛能画几层 | 观感 |
|---|---|---|---|---|
| M11 real（4.3 头身全身） | 21px | 6px | 2 层，再多就糊 | 糊成一团 |
| M12 real（半身） | 31px | 7px | 5 层（睑/虹膜/亮青/瞳孔/高光） | 五官清楚 |
| Q 版（2 头身） | 48px | 17px | 6 层 + 星芒 | 贴纸感 |

参考图（PJSK 立绘）之所以好看，根本原因是**头占了画面高度的一大块**，而不是画得细。
所以这一版不改比例、只改构图：**保持 6 头身的人体比例，把镜头推到半身**（头顶 → 大腿中段）。
脸从 21px 变成 31px，细节量翻 1.5 倍。

### 2. 换了一套画法（`internal/render/pet_bust.go`）

M11 的 `pet_figure.go` 已删除。新的 `bustRig` 仍然是二十多个骨架锚点，但画法整段重写：

| 部位 | M11 | M12 |
|---|---|---|
| 后发 | 14 个椭圆叠 | 逐行横向填充（轮廓干净，不会在层间留台阶） |
| 马尾 | 圆盘采样 + 内外两条明暗线 | 采样 + **三条贯穿发丝** + 两片高光斑 + 发圈 |
| 刘海 | 一条大线宽 Arc 当发际线（内半径 4px = 实心环带） | 逐列竖线填出「帽状」，下沿是中间高两侧低的弧 + 暗边 |
| 眼睛 | 正圆 + 上睑用 Arc | 竖椭圆（1.26 倍拉伸）+ 上睑用扁椭圆 |
| 手臂 | 上臂画成白袖 | 整条裸露（初音上衣是无袖的）+ 肘部转折 + 内侧暗边 |
| 裙子 | 线性 A 字 | `pow(u, 0.78)` 外凸曲线 + 左右明暗 |
| 腿 | — | 大腿肤色 / 青绿袜口 / 深色过膝袜 / 短靴四段 |

### 3. 这一版踩的坑

| 现象 | 原因 | 修法 |
|---|---|---|
| 整条腿被盖成青绿色 | `Line` 两端各带半径 = 线宽/2 的半圆帽，用 8px 粗的线画 0.9px 高的袜口，会被撑成直径 8px 的圆盘 | 腿上的横带一律改 `RoundRect` |
| 眼睛像两个发光玻璃珠 | 虹膜整圈都是 `#2ED8C9`，没有深色底 | 虹膜改「深青 `#1B7E84` 打底 + 下半段亮青提亮」 |
| 眼睛像逗号 / 上深下浅两截 | 上睑用 `Arc` 画，但 Arc 是正圆、眼睛是竖椭圆，弧线掉进眼眶内部 | 上睑改扁椭圆，压在虹膜上缘 |
| 两个耳罩读成一副护目镜 | 耳罩内缘距眼外缘只有 0.4px | 耳罩外移到头发外沿，宽度收到脸宽的 52% |
| Q 版突然长出两条浓眉 | 给「没有眉毛」的造型补了默认细眉，Q 版 k=1 时线宽也是 1px，成了粗黑线 | 细眉只在 `k < 0.6`（小脸造型）时画 |
| 脖子和脸糊成一块 | 同色、无投影 | 下巴投影 + 脖子下半段压暗 |
| 道具看不见 | `propScale 0.86 / propDY -28` 把道具缩到胸口，落在白衬衫上 | 改 `1.06 / -15`，落到腰腹前 |
| 额头露出「山」形 | 刘海下沿用了「中间高两侧低」的 0.34 幅度 | 收到 0.10，齐齐的刘海 |
| 手臂像两根断棍 | 上臂是白衬衫色，和躯干同色，视觉上断在肩上 | 整条裸露 + 肘部转折 + 内侧暗边 + 手部圆环 |

### 4. 性能与验收

| 项 | real（半身） | semi | chibi |
|---|---|---|---|
| 伙伴页 CPU（15s /proc 采样） | 46.5% | 42.9% | 39.7% |
| RSS | 17.6MB | 18.0MB | 18.1MB |

半身版面积更大、图元更多，比 Q 版高 7 个百分点，仍在单核 A13 的余量内。

- 真机三版同屏：`_debug/m12-dev.png`；两版 60 套总览：`petpreview/m12-sheet-{real,semi}.png`
- 切换链路：`POST /api/pet/style` 三个值均 `ok`，日志 `伙伴造型切换: 真实（real）/ 半写实（semi）/ Q 版（chibi）`
- 服务：`disabled` + `active`；回退点 `/opt/aku/akucenter/akucenter.m11.bak`（`85a6251d…`）
- 最终 ARM ELF：`0324f4ad677a04e88dc3b1ebcabf2342`，8,585,400 B

### 5. 老实说明

162×132 是 21,384 个像素。参考图是 1000×2000 量级的立绘，**两者信息量差三个数量级**，
所以「和原图差不多」在物理上做不到。这一版能做到的是：
在同样的像素预算下，把比例、剪影、发色层次、眼睛结构摆到最接近参考图的位置。
再往上走只有两条路：换屏（分辨率翻倍）或者离线烘焙位图精灵（放弃 12fps 实时动画）。

## M13：以 PJSK Q 版立绘为蓝本加第四套造型 `miku`（2026-11-08 09:50，已上线）

用户贴了一张 PJSK 风格 Q 版初音立绘：「以这个为蓝本呢，能做么」。
参照 M11 的做法——**不动已定稿的 Q 版**，再切一条轴：`style` 从三档变四档，新增 `miku`。

| id | 按钮 | 构图 | 说明 |
|---|---|---|---|
| `miku` | 参考图 | 2.2 头身全身 | 本版新增：白珠发饰、斜置耳机、及踝双马尾、水手服 |
| `chibi` | Q 版 | 2 头身全身 | M9/M10 定稿，逐像素没动 |
| `semi` | 半写实 | 3 头身 | M11 |
| `real` | 真实 | 4 头身半身 | M12 |

### 1. 为什么不是「改 Q 版」，而是再开一套骨架

Q 版的脸占了 48px，这套立绘的头身比、耳罩位置、马尾根点都不一样，
在同一套 `rig` 上改参数会互相打架（M11 踩过：改耳罩把眼睛挤小）。
所以新建 `internal/render/pet_miku.go` + 独立 `mikuRig`，`pet.go` 只加一个 `case "miku"` 分派，
Q 版函数一行没动 —— 换版后回归验证 `_debug/n0-chibi.png` 与 `_debug/reg-chibi.png` **md5 完全一致**。

### 2. 骨架（`rigMikuQ`）

| 部位 | 关键值 | 说明 |
|---|---|---|
| 头 | `headCY 50`、`faceRX 21.4 / faceRY 21.6`、`hairRX 28.0` | 头占画面上半，比 Q 版略大 |
| 五官 | `eyeDY 1.8`、`eyeDX 10.2`、`mouthDY 12.0` | 五官整体上移，下巴不能太长 |
| 颈/肩/胸/腰 | `69.2 / 75.2 / 82.6 / 90.2` | 肩宽 14.8，腰 11.2，收腰 |
| 裙 | `skirtTop 88.4 → skirtBot 99.6`，下摆半宽 17.8 | 百褶：纵向暗线 + 外凸曲线 |
| 腿 | `legTop 98 → legBot 116`，袜口 `sockTop 105.4` | 过膝袜 + 青绿袜口 + 短靴 |
| 马尾 | `tailRootDX 20.6`、`tailRootY 26.6`、`tailBulge 26.0`、`tailBotY 101.0` | 见下面的算法 |
| 道具 | `propScale 0.90 / propDY -28` | 比 Q 版小一号、高一档，落在腰腹前 |

### 3. 画法上的四个关键决定

**马尾：梨形宽度 + 三次贝塞尔。** 宽度不是等宽管，也不是「上细下粗」——
后者会变成两把挂在头边的镰刀（第一版就是这样）。参考图的马尾是**上三分之一最粗**：
`u<0.08 → 1.05~1.75`、`u<0.30 → 1.75~2.90`（最粗半径 10.2px）、`u<0.66 → 2.90~1.45`、末段三次衰减到 0.15。
中心线 `P1` 只抬高 10px、`P2` 落在最外侧且已在肩线以下、`P3` 往回收 20%，末梢才不会外翻。
摆动 `sway*u²` —— 发根不动、发梢摆最多，和真发一样。

**耳罩：逐行叠线做平行四边形。** fb 里没有旋转图元，用「每行按 dy 平移 `off = -side*dy*0.40`、
行宽按三次衰减 `5.7*(1-0.42q³)`」叠出圆角斜梯形。纯等长行会得到一个硬边方块，
在 132px 屏上读成「一块屏幕」。品红条贴在**朝脸那一侧**（`hx-side*hw`），贴反了像戴反的耳机。

**刘海：三角波，不是正弦波。** 1px 栅格上采样正弦取不出尖角，出来是碗盖头。
改成周期 9px 的三角波 `bangBot = headCY-8.0 + 4.4u² + 3.6*clump`，再挂 5 束三级递细尖发 + 下沿投影。

**上眼睑：两椭圆求交。** 新增图元 `EllipseClip`（填两椭圆交集）。
用普通椭圆画上睑会溢出到皮肤，两只眼睑在额头连成一条黑带，像戴面罩。

### 4. 这一版踩的坑

| 现象 | 原因 | 修法 |
|---|---|---|
| 眼睛连成一道黑横带（面罩） | 上睑椭圆比眼睛宽，溢出到额头的皮肤上 | 新增 `EllipseClip`，只填「眼椭圆 ∩ 顶部扁带」 |
| 眼睛像两个黑洞 | 瞳仁 0.44R 太大，且整圈深青 irisDeep | 瞳仁收到 0.29R，去掉整圈深色，只留上睑 |
| 耳罩读成一块黑屏幕 | 行等宽 = 硬边方块；品红贴到了外侧 | 行宽三次衰减做圆角；品红加 `side*` 贴内侧 |
| 马尾像两把镰刀 / 蝙蝠翅膀 | 宽度「上细下粗」，最粗处落在末端 | 改梨形，最粗点挪到 u≈0.30 |
| 头顶一条 52px 平边 | 发帽顶是水平线段 | 帽顶改跟颅顶弧线 `headCY-1.6-hairRY*0.98*sqrt(1-u²)` |
| 刘海像碗盖头 | 正弦波在 1px 栅格上采不出尖 | 改三角波 |
| 牙刷画在嘴上成了白块 | 道具偏高 | `propDY -14 → -28` |
| 下巴太长 | 五官位置沿用 Q 版 | `eyeDY 4.8→1.8`、`mouthDY 13.6→12.0`，嘴缩放 1.10→0.86 |
| **马尾发梢把底栏文字砍成两截** | 发梢比中心线末端还长 6.6px，`tailBotY 108.5` 时发梢垂到 117，正好落在「EXP 47/120」这行 7pt 字（顶边 115）上；**伸懒腰时 sy 拉到 1.13 会更低** | `tailBotY → 101.0`：`66+(107.6-66)*1.13 ≈ 113`，留 2px 净空 |

最后这条是真机抓图才发现的 —— 本地单帧看着「没压住」，是因为抓的那一帧正好没在伸懒腰。
修完连续采了 28 帧（0.55s 间隔，覆盖 breeze/peek/nod/stretch/hop 全套待机动作），
马尾最低点最大 111，文字顶边 115，**28 帧全部留有空隙**。

### 5. 性能与验收

| 项 | miku | chibi |
|---|---|---|
| 伙伴页 CPU（12s /proc 采样，取两次） | 51.9% / 51.9% | 42.8% |
| RSS | 18.1MB | 18.1MB |

马尾每帧要画 ~200 个图元（44 个圆盘 + 三条贯穿发丝 + 内外暗边 + 发梢），
比 Q 版高 9 个百分点，帧率仍是 12fps（预算 83ms，实测单帧 ~43ms），单核 A13 有余量。

- 真机四版同屏：`_debug/m13f-styles.png`（即 `petpreview/m13-styles.png`）
- 60 套总览（miku）：`petpreview/m13-sheet-miku.png`（1965×2673，6×10 格）
- 切换链路：`POST /api/pet/style` 四个值均 `ok`，日志 `伙伴造型切换: Q 版·参考图（miku）/ Q 版（chibi）/ 真实（real）`
- 服务：`disabled` + `active`；回退点 `akucenter.m13a.bak`（`d73c082b…`，含尾巴 bug）与 `akucenter.m12.bak`（`e9e02f22…`）
- 最终 ARM ELF：`47931953d7eaaf017c4992d8998251f7`，8,585,400 B

### 6. 老实说明

这一版比 M12 更接近参考图，但仍是「同像素预算下的重画」，不是复刻：
白珠发饰退化成一个 2px 高光点，裙褶只画得出 5 条暗线，手指完全没有。
真要和立绘一样，只能换屏或离线烘焙精灵图 —— 这两条路都写在 M12 的结论里，没变。

## M14：电源键三态轮转 + Web 首页「小智」按钮（2026-11-09 14:55，已上线）

用户：「电源按键 我还想在机器人后面加入小智」。确认后选的是
**电源键单击从两态扩成三态：时钟 → 机器人 → 小智 → 时钟**，并在 Web 首页
「机器人」按钮右边同步加一个「小智」按钮。

### 1. 先认清小智不是「一页」

小智是 `aku-web(:80)` 用 `exec.Command` 直接 fork 的
`XIAOZHI_AI_GUI / _MAIN / _SOUND` 三个进程，自己往 `/dev/fb0` 写 LVGL 界面，
**不走 systemd**（`systemctl is-active xiaozhi` 会误报）。
所以「加入小智」不是画一个新页面，而是接一个启停入口，然后按 M3 的仲裁把屏幕让出去。

实测确认的老控制台接口（`:80`，POST + JSON，GET 是 405）：

| 动作 | 请求 | 返回 |
|---|---|---|
| 状态 | `GET /api/service/status?service=xiaozhi` | `{"Running":true,"Name":"xiaozhi","Error":""}` |
| 启动 | `POST /api/service/start` + `{"service":"xiaozhi"}` | 空 body，非 4xx/5xx 即成功 |
| 停止 | `POST /api/service/stop` + `{"service":"xiaozhi"}` | 同上 |

### 2. 新增 `internal/xiaozhi`

| 文件 | 职责 |
|---|---|
| `xiaozhi.go` | `Client`（HTTP 启停 / 状态）+ `Cycle`（三态轮转 + 4 个 API）+ `Display` 接口（不反向依赖 render） |
| `proc_linux.go` | 按 `/proc/*/comm` 前缀 `XIAOZHI_AI_` 找 PID；`startDirect()` 跑原厂 `xiaozhi.sh`；`killDirect()` 先 TERM 后 KILL |
| `proc_other.go` | Windows 本机预览的空实现 |

`Cycle.Next()` 的判断依据是**小智是否真在跑**，不是「上次点了什么」——
从 Web 手动切页、或者小智被老控制台 / APP 启动，轮转都不会走错：

| 当前 | 下一次单击 |
|---|---|
| 小智在跑 | 停小智 → 回时钟页 |
| 屏幕被别的程序占用 | 忽略（原 M5 行为） |
| 机器人页 | 启动小智，akucenter 让出屏幕 |
| 其它页 | 切到机器人页 |

新增 API：`GET /api/xiaozhi/state`、`POST /api/xiaozhi/{toggle,next,start,stop}`。
`/api/state` 里也带上了 `xiaozhi` 字段，Web 一次轮询就能同步按钮状态，
不用为每个卡片再加一个定时请求。

### 3. 这一版踩的坑

| 现象 | 原因 | 修法 |
|---|---|---|
| **第二站死活进不去，一直 `connection refused :80`** | 设备上的 `akuweb` 服务在 14:32 被外部停掉了（enabled 但不常驻），启停全绑在老控制台上就必然失败 | `Start()` 失败自动退回执行 `/opt/aku/xiaozhi/xiaozhi.sh`；`Stop()` 在 :80 不通时按 comm 找进程 TERM/KILL。同时把 arbiter 的 `XiaozhiRelease` 钩子改成走同一个 `Client.Stop` |
| **脚本拉起的小智被判定成「没运行」** | aku-web 不在时它压根不知道有人启动了小智，`status` 会一直说 false | `Cycle.running()` 先问 arbiter 新增的 `ClaimActive("xiaozhi")`（读内存 map，零开销，M3 的 /proc 被动探测覆盖所有启动路径），再退回 `Client.IsRunning()`（HTTP + /proc 兜底） |
| `/api/state` 每次轮询都扫 /proc | 全表读 comm 在单核 A13 上要 40~50ms（M3 量过） | `Client` 给 proc 结果加 1.5s 缓存，启停后主动失效；arbiter 命中时连 HTTP 都不发 |
| **小智占屏时按音量键变成「摸头」** | M5 只在 `page == "pet"` 时 `EVIOCGRAB` 独占音量键，进小智时 page 还停在 pet，用户调不了音量且没任何反馈 | `Enter()` 里 `SetPage("clock")`，音量键立刻交还系统；实测 `on_pet_page=false` |
| 小智占屏时双击电源键在后台偷偷逗机器人 | 手势表不看当前谁占屏，互动改了养成数值但没声音、没画面 | 按键回调里对 `pat/talk/play/feed/random` 加守卫，`station == "xiaozhi"` 直接忽略；实测累计互动 112 → 112 |
| Web 按钮条加了第 5 个按钮后「原始」被挤到第二行 | `clock` 徽标 + 5 个按钮 + 2 个工具按钮总宽超卡片 343px | `.segmented button` padding 9→6px；徽标在小智态显示中文「小智」而不是 `xiaozhi`（8 字符宽），两种状态都稳定一行 |
| 改了 CSS 截图看着没变 | 无头 Chrome 复用了 `user-data-dir`，缓存了旧 HTML | 换新的 `--user-data-dir` 重截（和 M2.1 那次一样） |

### 4. 真机验收

三态轮转（用 `/api/keys/simulate` 模拟机顶电源键，非真按）：

| 次数 | station | page | running | suspended | 音量键在机器人页 |
|---|---|---|---|---|---|
| 1 | `pet` | pet | false | false | true |
| 2 | `xiaozhi` | clock | true | true | **false** |
| 3 | `clock` | clock | false | false | false |

- 日志链路：`小智: 老控制台启动不可用…改用 xiaozhi.sh 直接拉起` → `仲裁: xiaozhi 抢占screen → 停止 display`（80ms 内）→ 第三按 `仲裁: 恢复 display`。
- 显存原始画面（`/api/screen-raw.png`）确认小智 LVGL 界面「待命 / 设备已经激活」「聆听中…」，**无花屏、无两个程序的画面叠加**。
- Web 按钮 `toggle` 开 → `xiaozhi` / 关 → `clock`；运行时「小智」白底高亮带青绿圆点、徽标显示「小智」、其余页面按钮全灭、顶部提示条出现。
- 时钟页稳态 CPU **0.9%** / RSS **17.1MB**（12s /proc 采样）；新包对时钟页零开销，`/api/state` 只在 arbiter 没命中时才查一次 HTTP。
- 服务 `disabled + active`；造型仍是 `miku`，M13 成果零回归。
- 回退点 `akucenter.m13.bak`（`47931953…`）；最终 ARM ELF **`8d8a5f9cfed44b6f87746d6c5d6f97d6`**，8,650,936 B。
- 成果图：`_debug/m14-web-final.png`（常态首页）、`_debug/m14-web-xz-final.png`（小智运行中）、`_debug/m14-xiaozhi-screen-4x.png`（小智占屏实拍）。

### 5. 老实说明

`akuweb` 为什么会在 14:32 被停，日志里只能看到 14:32:06~17 一串
`bluealsad-aplay / ttyd / akuweb / akuapp` 被依次 stop，**不是 akucenter 干的**
（arbiter 的 claimant 表里根本没有 akuweb）。这一版没有去追那个外部动作，
而是让小智启停不依赖它 —— 老控制台在就走原厂 API，不在就自己拉起同一组进程。
副作用：脚本直启时 aku-web 的 `/api/service/status` 仍会显示 `Running:false`，
判定以 arbiter 的进程探测为准；APP/手机端如果只会问 aku-web，可能看不出小智在跑。

## M15：时间显示重做 —— 秒数不再糊、不再晃（2026-11-10 00:45，已上线）

用户反馈「秒数有时候会糊」。抓了 40 帧真机显存 + 离线逐秒重渲染后，发现不是刷屏撕裂
（`/api/screen.png` 画布与 `/api/screen-raw.png` 显存逐像素一致），而是三个问题叠在一起：

| # | 根因 | 证据 |
|---|---|---|
| 1 | 秒数走 `r.cn()` → `simfang.ttf` 仿宋 **12pt + `dilate` 伪粗体**。仿宋数字带斜势、笔画细，膨胀后每笔变成两个半透明像素并互相粘连，落到 RGB565 上是一层灰绿毛边 | 秒数区 163 个青绿像素里 **62 个是中间色**（38%）；`:38` / `:58` 这类密集数字最明显，逐帧青绿像素数 103~184 差近一倍 |
| 2 | 秒数起点写成 `8 + Width(34, hhmm) + 7`，而 `wwDigital.ttf` 是**比例字宽不是等宽**：32pt 下 `11:11`=109px、`00:00`=117px | 起点随时分左右跳最多 **8px**，肉眼就是「晃 / 糊」 |
| 3 | 34pt 大时间占 120px（x=8..128），秒数被 `maxX` 钳到 130，与大数字只隔 2px | 真机整屏看 `:59` 像粘在白色 `4` 上 |

M14 那版恰好被钳位掩盖了问题 2（x 恒定但紧贴），所以只糊不晃；把字号放大之后
问题 2 才暴露出来 —— 这也是为什么必须先把布局算清楚再动字形。

### 1. 布局：大时间让出 7px，秒数起点改成常量

`internal/render/page.go` 新增两个共用函数与一组常量：

```go
const (
    secondX      = 128 // 8 + 117 + 3，按最宽时分留 3px 间隙
    secondSize   = 15  // wwDigital 空心轮廓在 <14pt 会退化成 1px 灰线
    secondRight  = 158 // 屏宽 162，右边距 4px
    timeMaxWidth = 117
)
func (r *Renderer) clockFont() *Text              // 时分与秒数共用一套字体
func (r *Renderer) clockTimeSize(font, hhmm) int  // 34 → 32pt，且字体过宽时自动降档
```

`drawClock` 与 `drawDynamic` 都调 `clockTimeSize`，避免两处字号算出不同结果。
遍历 `00:00`~`23:59` 全 1440 个组合确认 32pt 最宽 117px；固定 `secondX=128`
后，任何时分秒数都从同一像素起笔，最宽的 `00:00` 也还有 3px 间隙。

### 2. 字形：秒数换数字字体 + 硬边二值化

`internal/render/font.go` 的 `draw()` 增加 `crisp uint8` 参数，新增 `DrawCrisp()`：
覆盖率低于阈值（128）直接丢弃，其余拉满到 255，写进 RGB565 后每个像素
非底即纯色，连 alpha 混合都省了。`Draw` / `DrawBold` 传 0，行为逐字不变，
**M13/M14 所有页面零回归**。

秒数从「仿宋 12pt + 膨胀」改成「`wwDigital` **15pt** + 硬边」，与白色大时间
同一套几何数字，无斜体、无灰边。收音机页 `03:42` 时长同样处理，胶囊从
`110..154` 加宽到 `106..156`，起点固定 `x=110`（右对齐也会让左边缘跳），
超过 99 分钟时字号自动降到 9pt 保证不出框。

### 3. 脏行区间复核

15pt 数字字体实测 bbox **y=47~60**（baseline 61），收音机胶囊 y=48~66，
`secondsY0/Y1 = 44/70` 两边都留足余量，仍然只刷 27 行。

### 4. 验证数据

- **毛边像素 62/163 → 0/140**；36 帧连续抓屏秒数左边界恒定，无重影、无撕裂。
- 离线渲染 8 个时分组合（`00:00` / `08:08` / `11:11` / `12:34` / `15:04` /
  `20:00` / `22:22` / `23:59`），秒数青绿像素**全部是 x=130..155**，零抖动。
- 亮度增益 0 / 60 / 100 与 mono 纯白主题逐一渲染，笔画无断裂、无缺笔；
  mono 下秒数与大数字仍有 6px 间隙，不会混成一块。
- 局部刷新机制不变：4 秒内 `full` 4→4、`partial` 40→44，绘制 0.85ms /
  刷屏 0.53ms；时钟页稳态 CPU **1.4%** / RSS **16.9MB**。
- 回归：四档造型切换全部 `ok`；电源键三态轮转 `pet → xiaozhi → clock` 正常；
  服务 `disabled + active`，收尾在时钟页、小智进程 0。
- 最终 ARM ELF **`faabfa91555e4abdaa6dc82c049a41e8`**，8,650,936 B；
  回退点 `akucenter.m14.bak`（`8d8a5f9c…`）。
- 新增本机工具 `cmd/clockpreview`（不参与部署）：可指定字体 / 亮度 / 主题，
  一次输出 12 组秒数、8 组时分、整屏时钟页与收音机页，用于离线比对。
  用法 `clockpreview <cn.ttf> <digital.ttf> <out.png> [scale] [brightness] [theme]`。

### 5. 老实说明

比例字宽是字体固有的，`11:11` 这种最窄组合下大时间与秒数的间隙会比
`00:00` 宽约 8px，视觉上略松 —— 这是拿「绝对不晃」换的，比每分钟跳一下好。
另外 `wwDigital` 的 `1` 是一根竖线，`:11` 看上去像四根竖条，跟大时间里的 `1`
是同一套设计，没有单独改字形。如果以后想彻底统一间距，得换成等宽数字字体
或把大时间也做成固定宽度右对齐，那会动到主角排版，这版没做。

## 交付：刷机一键部署包（2026-11-10 02:45，已真机演练）

功能冻结后要重新刷机，原来的 `push.py --no-install` 就不管用了：它只推二进制，
前提是设备上已经有一套 M1 装好的目录、systemd unit 和配置。刷完机 `/opt/aku` 是空的，
字体、音效、配置、按键映射全得重新凑。所以把整个运行时打包成一个自包含安装包。

### 产物

```
dist/akucenter-m20-armv7l.tar.gz          9.51 MB（50 个文件，SHA256SUMS 全量校验）
dist/akucenter-m20-armv7l.tar.gz.sha256
dist/akucenter-m18-armv7l.tar.gz          M18 旧包，留作回退点（onekey.sh <IP> <旧包路径> 仍可装）
deploy/bundle/                           包的源目录（改代码后重新生成）
deploy/build_bundle.py                   打包器：归一化 LF、算 SHA256SUMS、定权限
deploy/onekey.sh + onekey_push.py        PC 侧一键上传 + 远程安装
```

包内自带 ARM32 静态二进制、中文黑体 + 数字字体、6 张天气图标、M17 太空人动画帧包、15 段拟音 WAV（含
`.pack` 标记，省掉单核 A13 上的现场合成）、全部配置（养成 / 主题 / 仲裁 / 按键 /
服务列表 / 电台缓存 / 站点表 / 音量建议值）、systemd 模板、安装 / 回滚 / 卸载脚本、
完整 README 与部署说明。**systemd 单元把所有字体与资源路径显式指到安装目录**，
不再依赖原厂 `/opt/aku/showtime`。

### 三种装法

```bash
# A. PC 上一条命令（内部走 SSH exec 流式传输，SFTP 在这台设备协商会失败）
bash deploy/onekey.sh 192.168.0.108
bash deploy/onekey.sh <新IP> --check          # 刷机后先体检，不改动系统

# B. 包拷到设备上
scp dist/akucenter-m20-armv7l.tar.gz root@<IP>:/tmp/
cd /tmp && tar -xzf akucenter-m20-armv7l.tar.gz && cd akucenter-m20 && ./install.sh

# C. 就地升级（目录已存在）
./install.sh                                 # 自动识别，保留养成数据
```

`install.sh` 的关键行为：

1. 前置检查：root / armv7l / `/dev/fb0` / 空间 ≥40MB / 包内 50 文件 SHA256；
   原厂 `/opt/aku/web/emotions`、小智脚本、输入设备表缺失只告警不阻断。
2. 备份旧目录为 `/opt/aku/akucenter.pre-install-*.tar.gz`（保留最近 3 份），
   记下 systemd 单元与各原厂服务的自启状态到 `.pre-state`。
3. 停并取消自启 `sysboot / showtime / fm / akumanager`（抢 fb0 与 :8080）；
   `akuweb / akuapp / bluealsad` 不动。
4. 按 `/proc/bus/input/devices` 的 `axp20x-pek` / `lradc` 自动重写 `keys.json`，
   刷机后 event 编号变了也不会按错键。
5. `enable` 开机自启（本次确认要自启；`--no-enable-boot` 可关）→ `start` →
   逐项自检 `/api/health`、画布与真实显存 PNG、5 个状态接口、日志无 fatal/panic；
   任一步失败自动回滚。
6. 数据策略：**全新安装**写入包内初始状态（小酷 Lv4 / miku / neon / 亮度 100）；
   **升级**只更程序与静态资源，`*.json`/`*.conf`/`sounds` 一律保留。
7. 功放检查：读到 0/63 时告警「可能无声」，默认不擅自改；要一步到位用
   `--volume 43`（`config/volume.conf` 记着建议值）。

### 真机演练结果

为了确认刷机后真的能装，在设备上**模拟了一次全新刷机**：停服务 → 取消自启 →
删 `/etc/systemd/system/akucenter.service` → 把整个 `/opt/aku/akucenter` 挪走
（保留为 `akucenter.original-20261110-023803`），然后用 `onekey.sh` 一条命令装回来。

| 项 | 结果 |
|---|---|
| 全新安装 | 17.0s，退出码 0，47→48 文件校验通过，全部自检 OK |
| 开机自启 | `enabled`，`systemctl restart` 后仍 `active` |
| 自包含 | 日志 `font=/opt/aku/akucenter/fonts/HarmonyOS_Sans_SC_Regular.ttf`；音效库未重新合成 |
| 输入设备 | 自动探测到 `/dev/input/event0`（电源）/ `event1`（音量） |
| 功能回归 | 四档造型全 `ok`；三态轮转 `pet → xiaozhi → clock`，小智进程收尾 0；时钟页中文/天气图标/秒数全部正常 |
| 升级幂等 | 重复跑 `install.sh` 识别为覆盖升级，8 个配置全部「保留现有」；`pet.json` 只有 `last_seen` 变（程序运行时字段），等级/经验/造型一字未动 |
| `--check` | 0.7s，只体检不改系统 |
| `--volume 0` | `功放已设为 0/63（/api/volume = 0）`，分支可用 |
| `rollback.sh` | 用最新备份实际回滚成功，unit 与开机自启状态一并恢复，服务 `active` |

收尾：设备 `enabled + active`，时钟页，小智进程 0，音量维持 0（尊重当前静音状态，
没擅自调成 43）。回退点：
`akucenter.original-20261110-023803`（演练前完整旧目录）、
`akucenter.pre-install-20261110-0245*.tar.gz`（3 份自动备份）、
`akucenter.m14.bak`（M14 ELF）。

### 两个已知小项

- ~~Web 控制台右上角版本角标仍是 `M14`~~：M16 已统一改成 `M16`，并在「界面设置」加了动画开关。
- 设备功放当前 0/63（静音），是本次演练前的既有状态。刷机后若无声，
  按提示 `./install.sh --volume 43` 即可。

## M16：把原厂太空人 GIF 放进时钟页（2026-11-10）

用户给了原厂 `showtime/animation.gif`（360×370、103 帧、50ms/帧、黑白线条太空人在星空里漂浮），
要求「放在秒的下面、星期农历后面的空白处」。

### 先量空白，再定尺寸

从真机 `/api/screen.png` 逐像素扫亮区，时钟页下半部分是这样的：

| 元素 | 像素范围 |
|---|---|
| 大时间 `06:59` | x=10..122，y=48..76 |
| 秒数 `:20` | x=128..156，y=48..60 |
| 日期 + 星期 | x=8..120，y=88..98 |
| 农历 | x=8..95，y=102..112 |
| 底栏 | y=118..132 |

所以唯一完整的空白是**右下 x=122..158 / y=78..117**：正好在秒的下方、日期农历的右侧。
动画定为 40×40，起点 `(118, 77)`；左侧 4 列与日期行有 3px 擦边，用「文字保护区」
（`x<122 且 84<=y<=114` 不落笔）削掉，文字一个像素都不会被盖住。

### 不在单核 A13 上解 GIF

原 GIF 1.2 MB / 103 帧，运行时解成 `*image.Paletted` 要 ~14 MB 常驻，还要每帧缩放 360×370 → 40×40，
对这颗单核 A13 是纯浪费。改成**离线预处理**：

| 项 | 值 |
|---|---|
| 工具 | `deploy/tools/make_anim.py <input.gif> <output.anim>`（换 GIF 重跑即可） |
| 时间轴 | 按各帧 duration 展开成 50ms tick，再按 100ms 采样；原 5.25s 取整为 5.20s |
| 产物 | `40×40 × 52 帧 × 1B 亮度 = 83,216 B`（含 16B 头），比原 GIF 小 15 倍 |
| 格式 | `AKANIM1\0` + `<HHHH>` 宽/高/帧数/帧毫秒 + 逐帧逐像素 alpha |
| 画质 | LANCZOS 缩放后做 `(v-28)*1.65` 对比曲线，黑场噪点归零、线条保持实线 |

### 渲染接线（保持 M15 的零回归）

- 新增 `internal/render/anim.go`：只做按墙上时钟取帧 + `Canvas.Blend`，颜色跟主题前景色 `p.white`
  走（72% 透明度），不画黑底，mono / neon / 亮度增益自动适配。
- 动画**不进 `staticKey`**，作为第三个「动态层」画在静态底图之上；帧号不触发整屏重建。
- 局部刷新脏行从 `44..70` 扩到 `44..116`，仍比整屏 132 行少 45%；秒数还是每秒才变一次。
- 主循环在时钟页从 1fps 提到动画帧率 10fps；切到机器人页仍 12fps，其它页保持 1fps。
- `SetAnimOn` 会清空静态底图强制整屏重建 —— 否则关掉动画又关了秒数时，最后一帧会残留在屏幕上。
- 帧包缺失 / 格式错只 `log` 降级，时钟页照常启动；开机自启单元用 `-anim` 显式指向安装目录。

### 开关

Web 控制台「界面设置 → 动图」，或
`curl -X POST -H 'Content-Type: application/json' -d '{"anim":false}' localhost:8090/api/anim`。
`/api/state` 新增 `anim` / `anim_loaded` 两个字段；关掉后渲染循环自动退回 1 秒一帧。

### 交付包更新

新包 `dist/akucenter-m16-armv7l.tar.gz`（`onekey.sh` 默认已切到它，旧 m15 包仍可用
`bash deploy/onekey.sh <IP> <旧包路径>` 指定，脚本会自动识别顶层目录名）。包内新增
`assets/animation.anim`，`install.sh` 复制并自检 `anim_loaded`，`akucenter.service` 加 `-anim`。
VERSION 改为 `M16-20261110`，Web 版本角标统一 `M16`。

### 真机验收（192.168.0.108，2026-11-10 07:13）

| 项 | 结果 |
|---|---|
| 一键部署 | `bash deploy/onekey.sh 192.168.0.108`，25.6s 退出码 0；49 文件 SHA256 校验通过，自检含 `/api/anim` 与 `anim_loaded` |
| ELF | `4ddfe59675f7de96224cbe3f54a36bd3` / 8,716,472 B（M15 为 `faabfa91…` / 8,650,936 B） |
| 动画真的在动 | 连续 8 张 `/api/screen.png` 哈希全不同；`/api/screen-raw.png` 真实显存动画区 115 个亮像素，画布与显存一致 |
| 位置与遮挡 | 动画固定 x=118..157 / y=77..116；日期「周二」右端 x=120、农历右端 x=95，文字保护区把左侧 4 列削掉，零遮挡 |
| 开关 | 关掉后动画区亮像素 151 → 0，帧率 9.3 → 1.0 fps；重新打开立刻恢复，无残留帧 |
| 开销 | 动画开：draw 0.68 ms / flush 0.73 ms，CPU 7.9% / RSS 16.9 MB；动画关：CPU 2.0% / RSS 16.9 MB |
| 回归 | 四档造型、四个页面、电源键三态轮转（`clock → pet → xiaozhi → clock`）、抢屏让出与恢复全部通过 |
| 秒数 | 仍是 M15 的 15pt 硬边数字，固定 x=128，截图无毛边、无左右跳 |
| 收尾 | 时钟页 / 动画开 / neon 100 / 秒数开 / `enabled + active` / 小智进程 0 / 音量维持 0（尊重既有静音） |

回退点：`/opt/aku/akucenter.pre-install-20261110-071305.tar.gz`（安装前备份）、
`deploy/akucenter.m15.bak`（M15 ELF）、`dist/akucenter-m15-armv7l.tar.gz`（M15 整包）。

> 唯一代价：动画开启时时钟页 CPU 从 ~2% 升到 ~8%（10fps 渲染 + 每帧 3 次 `/proc` 抢屏探测）。
> 想省电就在 Web「界面设置 → 动图」关掉，秒数与其余功能不受影响。

## M17：把右下角机器人放大提亮（2026-11-10）

用户看了 M16 的动图后反馈「太小太暗，看看怎么优化布局和亮度」，并要求「当前版本可以保存一版」。
**先存快照再动代码**：`deploy/snapshots/M16-baseline/` 里放了 M16 整包、ELF、40×40 帧包、
`anim.go` / `page.go` / `make_anim.py` / README 与 `SHA256SUMS`，随时可回退。

### 根因：不是位置不对，是像素被抹掉了

| 查到的现象 | 原因 |
|---|---|
| 主体只占画面约 70% | 原厂 GIF 360×370 四周有大片星空留白与暗边框（高阈值 bbox 仅 251×292） |
| 缩到 40×40 后线条发灰 | 原图 2~3px 白线缩成 0.3px，LANCZOS 一平均就只剩 20~30% 亮度 |
| 还再暗一截 | `animAlphaPct = 72`，灰线上再打七折，最后落在深色镜片后几乎看不见 |
| 40×40 已是当时极限 | 日期行 10pt 排到 x=120，把右下完整空白压成只有 40 宽的一条 |

### 做法：离线重做帧包 + 让日期行让出一条右侧分栏

| 项 | M16 | M17 |
|---|---|---|
| 裁剪 | 整幅 360×370 | `auto` 得 (25,55,328,357)，再 `--shift-x -20` → **(5,55,308,357)**，主体右移约 3px 远离「周二」 |
| 帧包 | 40×40 / 83,216 B | **48×48 / 119,824 B**，52 帧 / 100ms 不变 |
| 线条 | `(v-28)*1.65` 线性增益 | `black=55` 砍暗噪点 → `gamma=0.82 / gain=1.22` 抬中间调 → **只对 >235 的纯白核心**做 3×3 膨胀 ×0.45 叠回 |
| 绘制 alpha | 72% | **100%**，`animMinAlpha` 16→8 |
| 位置 / 保护区 | (118,77)，削 `x<122 且 84≤y≤114` 一整条左边缘 | **(112,68)**，只削左上角 `x<126 且 68≤y≤78`（全是装饰星星） |
| 日期行 | 10pt + 双空格，x=8..120 | **9pt + 单空格 + `fit(9,102)`**，x=8..103，给动画让出 9px 分栏 |
| 大时间 / 秒数 | 保持 M15 定稿 | 完全不动；保护区按最宽组合 `00:00`（x≤125）设，任何时刻都零遮挡 |

整图膨胀试过，会把暗噪点放大成灰方块、头盔糊成一团白（调试图留在 `_debug/m17/quality_compare.png`）；
只对纯白核心做低比例膨胀才既实又干净。48 / 52 / 56 三档尺寸也做过对比（`size_compare.png`），
56 会贴到秒数和底栏，最终取 48。

### 真机验收（192.168.0.108，2026-11-10 07:33，neon / 亮度 100）

| 项 | 结果 |
|---|---|
| 一键部署 | `bash deploy/onekey.sh 192.168.0.108`，25.2s 退出码 0；日志 `时钟动画: ... (48x48, 52 帧, 100ms/帧)` |
| ELF | `74751306966d8a27b4125a2a52f19f53` / 8,716,472 B（M16 为 `4ddfe596…`） |
| 亮度 | 动画区亮像素 **151 → 402**（2.7×），平均亮度 **12 → 96**；同一动作帧前后对比见 `_debug/m17/before_after.png` |
| 动画在动 | 连续 8 张 `/api/screen.png` 哈希全不同；`/api/screen-raw.png` 真实显存一致，无花屏 |
| 开关 | 关掉后动画区 402 → 38（残留清零）、帧率 10.7 → 1.0 fps；重开立刻恢复 |
| 开销 | draw 1.04 ms / flush 1.47 ms；CPU 稳定 5~10%（三态轮转瞬时峰值 14%）、关动画 5.0%；RSS 17.6~19.5 MB |
| 回归 | 四档造型、四个页面、电源键三态轮转、抢屏让出/恢复、M15 硬边秒数、日期 9pt 无糊边，全部通过 |
| 收尾 | 时钟页 / 动画开 / neon 100 / 秒数开 / `enabled + active` / 小智进程 0 / 音量维持 0（没动既有静音） |

回退点：`deploy/snapshots/M16-baseline/`（M16 全套）、`dist/akucenter-m16-armv7l.tar.gz`、
`deploy/akucenter.m16.bak`（M16 ELF）、设备上的 `akucenter.pre-install-20261110-073309.tar.gz`。

> 代价：48×48 比 40×40 多 44% 像素，动画开着时 CPU 从 M16 的约 8% 升到约 5~10%（瞬时 14%）。
> 关掉动画即回到 1fps / 约 5%，其余功能不受影响。帧包工具换 GIF 直接重跑即可，
> M16 基线参数也写在 `make_anim.py` 注释里。

## M18：时钟页「广州」后面加 CPU / 内存（2026-11-10）

用户原话是「时钟画面的广州地区后面加入 cpu 和内存信息，只要 cpu 和内存信息，不需要磁盘」。
**Web 控制台「设备控制」页面保持原样**（磁盘条保留），本次只改 162×132 的时钟画面。
一开始按字面理解改成了 Web 页，用户澄清后已全部撤回（`deploy/snapshots/M17-baseline/index.html` 可核对哈希）。

### 数据来源

`internal/sysinfo/load.go`（新）：只读 `/proc/stat`、`/proc/meminfo`、`/proc/loadavg`，不 fork `df` / `top`，
不引入常驻采集线程。`sysinfo.State` 加 `Load` 字段，随既有 `-sys-interval 30s` 刷新，
`/api/state` 的 `sys.load` 可直接核对原始数值。

- CPU：以「与上次调用的 tick 差值」算 **30 秒区间平均**，读数稳定；仅启动时
  （距基线不足 2 秒）做一次 400 ms 短采样兜底。纯 400ms 瞬时窗口试过会被一次 SSH /
  天气刷新从 10% 拉到 84%，纯「与启动基线做差」又会把启动忙碌算成 100% 并挂满 30 秒，
  两种都在真机上复现过。等待只在后台状态 goroutine，不阻塞渲染循环。
- 内存：`MemTotal - MemAvailable`（内核口径，含可回收缓存），真机 494 MB 总量 / 约 12% 占用。
- 非 Linux（本机预览）`/proc` 不可读，屏幕显示 `CPU --` / `内存 --`。

### 布局

顶部 x=118..157 是天气图标，「广州」12pt 占 x=8..40，可用只有 x=46..116（70px）。
9pt 的 `CPU 39% 内存 11%` 实测 103px，一行塞不下 → 会丢标签或缩到 7pt 发糊；
两行 9pt 又会上下粘连。最终：

| 项 | 值 |
|---|---|
| 读数 | 上下两行 8pt：`CPU xx%`（baseline 10）/ `内存 xx%`（baseline 22），各约 45px |
| 天气行 | baseline 34 → **37**，给第二行留出 5px 呼吸空间，分割线仍在 y=42 |
| 长城市名 | 可用宽度不足时自动退回单行短标签 `CPUxx% Mxx%`，永不压到天气图标 |
| 底图缓存 | `staticKey` 加入整数 CPU / 内存百分比与 `cpu_ready`，30 秒刷新会整屏重建一次 |

### 真机验收（192.168.0.108，neon / 亮度 100）

| 项 | 结果 |
|---|---|
| 部署 | `bash deploy/onekey.sh 192.168.0.108`，退出码 0，ELF `fa9dde06…` |
| 显示 | 真机截图 `CPU 21%` / `内存 13%` 两行清晰，与「广州」、天气描述、天气图标、大时间零重叠 |
| 刷新 | 70 秒连续 8 次采样，读数每 30 秒更新一次（35.1 → 36.1 → 21.3%，极差 14.8 点），画面哈希同步变化，证明读数进入底图缓存键；`free -m` 对照一致 |
| Web 未动 | 首页角标升到 M18，`diskBar` / `fetchDisk()` 原样保留，设备控制页无新增项 |
| 开销 | draw 1.12 ms / flush 1.36 ms，RSS 17.6 MB；动画开 9.5 fps / 关 1.0 fps |
| 回归 | 四造型、四页面、电源键三态轮转、抢屏让出/恢复、M15 硬边秒数、M17 太空人动画全通过 |
| 收尾 | 时钟页 / 动画开 / `enabled + active` / 小智进程 0 / 音量维持 0（没动既有静音） |

回退点：`deploy/snapshots/M17-baseline/`（M17 整包 + ELF + 源码）、`dist/akucenter-m17-armv7l.tar.gz`、
`deploy/akucenter.m17.bak`（M17 ELF）。调试图在 `_debug/m18/`，顶部前后对比见 `_debug/m18/top_before_after.png`。

## M19：控制台清理 + 服务启停资源互斥（2026-11-10）

需求（用户原话）：设备控制页「已移除 sysboot / showtime / fm」这行提示不需要了；资源占用页的
`sys_boot 动画`、`Showtime 动画`、`老网络 FM`、`网易云音乐` 四行去掉；资源占用页的服务在
「服务状态」里没有启停的补上；补启停时注意资源抢占，**默认只允许一个服务抢占同一个系统资源**，
避免冲突；**不占用屏幕显示的服务，就默认显示时钟**。

### 改动

| 文件 | 改动 |
|---|---|
| `internal/arbiter/arbiter.go` | 声明表删掉 `music` / `fm` / `showtime` / `sysboot` 四项（老服务安装时已 disable，Go 完全接管显示与播放）；`Claimant` 加 `Unit`（systemd 单元名），`ClaimView` 暴露 `unit` / `startable` / `stoppable` / `uses_screen`；新增 `ExclusiveStart()` / `ExclusiveStartClaim()` |
| `internal/control/control.go` | 加 `OnBeforeStart` / `OnAfterStart` 钩子；启停响应带回 `stopped[]`（被让出的功能），被拒绝时返回 500 + 中文原因 |
| `cmd/akucenter/main.go` | 注入互斥钩子与「不占屏服务启动后回时钟」；`rp.Guard` 开播前先走 `ExclusiveStartClaim("radio")` |
| `internal/webserver/assets/index.html` | 去掉旧提示与「关于」里的同类说明；功能优先级每行加「启动 / 停止」（display 行是「显示时钟」）；「服务状态」新增「资源功能」子块补齐 `radio` / `uac` / `display` 的启停；两处共用 `claimAction()` 分发并显示中文结果；角标 M19 |
| `deploy/bundle/install.sh` | 自检 `/api/arbiter/state` 不含四个老声明、含 `unit` 字段 |

### 互斥怎么落地

- **启动入口硬互斥**：`ExclusiveStart` 在 `systemctl start` 之前实时探测（`/proc` 进程名 + 声卡 PCM owner），
  把与目标共享资源的其它活跃服务全部停掉，不等 1 秒的 tick 事后仲裁；遇到不能自动停的
  高优先级占用者（小智）直接**拒绝启动**并给中文提示，而不是硬起一个必然冲突的服务。
- 被提前停掉的项会从 `suppress` 里清掉，避免 tick 的「自动恢复」又把它们拉回来互相打架。
- 收音机走 `radio.Player.Guard`，播放前同样先让出同资源服务；USB 声卡由机身按键启动，仍靠 tick 事后仲裁。
- **画面归属**：`OnAfterStart` 用 `ServiceUsesScreen()` 判断，不占屏的服务（`shairport-sync` /
  `dlna` / `bluealsad-aplay` / `ttyd` / `akuweb` / `akuapp` 等）启动后把页面设回 `clock`
  （`test` / `blank` 手动测试页不覆盖）；占屏的小智交给仲裁器让屏，不强行切时钟。
- 服务状态页 systemd 行加了资源标签（`屏幕+喇叭+麦克风` 等），与资源占用页读同一份 claims，
  两处启停都走 `/api/service/{unit}/{start|stop}`，行为完全一致。

### 真机验收（192.168.0.108）

| 项 | 结果 |
|---|---|
| 部署 | `bash deploy/onekey.sh 192.168.0.108`，退出码 0、26.5 s，50 文件 SHA256 全过；`enabled + active`，日志「资源仲裁器已启动: 声明者=8」 |
| 声明表 | `/api/arbiter/state` 的 claims 从 12 项降到 8 项，`music` / `fm` / `showtime` / `sysboot` 零残留；新增 `unit` / `startable` / `stoppable` / `uses_screen` 四字段；install.sh 两项新自检全绿 |
| 页面 | 「已移除 sysboot / showtime / fm」与「服务列表不含 sysboot / showtime / fm」都没了，四个老服务名在页面 HTML 里零命中；角标 / 页脚 M19；headless 截图确认无重叠、无错位 |
| 启停覆盖 | 服务状态 7 个 systemd 服务全部带「启动 / 停止」+ 资源标签；新增「资源功能」子块列出 `radio` / `uac` / `display` / `pet`；资源占用页 8 行同样带按钮或状态说明，无空白行 |
| 互斥实测 | 先把页面切到 `pet` → 启动 `shairport-sync`：响应 `stopped=[]`，页面自动回 `clock`、服务 active、claim active；再启动 `dlna`：响应 `stopped=["AirPlay"]`，AirPlay 变 inactive、DLNA 变 active，喇叭资源只显示「DLNA 投放」，事件日志留痕「启动 DLNA 投放 前让出资源，已停止 AirPlay（同一资源只保留一个服务）」 |
| 拒绝分支 | 小智这类不可自动停止的高优先级占用者会返回 500 + 中文原因阻止启动（代码路径已实现；未真机触发，避免留下占屏进程） |
| 无回归 | 时钟页 `CPU 34%` / `内存 13%`、M17 太空人动画、M15 硬边秒数、日期农历、底栏、Web 磁盘条全正常；电台播放 / 停止与电源键三态轮转复核通过 |
| 收尾 | 时钟页 / 动画开 / `neon` 100 / `enabled + active` / 小智进程 0 / 测试用的 `shairport-sync`、`dlna` 均停回 inactive |

### 回退点

`deploy/snapshots/M18-baseline/`（M18 整包 + ELF + 关键源码 + SHA256SUMS）、
`dist/akucenter-m18-armv7l.tar.gz`、`deploy/akucenter.m18.bak`（M18 ELF）。

## M20：屏幕音量实时对齐机器 + 电台台名彩色跑马灯（2026-11-10）

需求（用户原话）：「屏幕的音量怎么不是实时获取的机器的音量 这个需要修复」「电台播放的事后那个电台名字
能不能再屏幕上移动显示颜色成靓丽的彩色好看点」。

### 根因（音量）

| 问题 | 原因 |
|---|---|
| 读数对不上 | `sysinfo.volume()` 解析的是 `amixer` 输出里的 **`[24%]` 百分比**，而机器 `aku_volum`、Web `/api/volume`、Web 音量条用的都是 **`Mono: 15` 的 0~63 原始档位**。同一个 15/63 在屏幕上被写成 `V24`，看起来像另一个数值 |
| 不实时 | 音量跟着 `sysinfo.Read()` 走 **30 秒** 的 `sys-interval`；按机身音量键（非机器人页由 `aku_volum` 接管）后，屏幕最多要等 30 秒才变 |
| 额外代价 | 若直接把 30 秒改成高频，会连带每帧重算 CPU 差分与 `/proc` 扫描，破坏 M18 的 30 秒区间平均采样 |

### 改动

| 文件 | 改动 |
|---|---|
| `internal/sysinfo/sysinfo.go` | `State` 加 `VolumeMax`；`volume()` 改解析 `Mono:` 原始档位 + `Limits: 0 - 63` 上限；新增轻量 `ReadVolume()`（只跑 amixer、带 `volMu` 串行化，不碰 IP/电量/CPU） |
| `internal/render/page.go` | 新增 `SetVolume(v,max)` 只改音量两个字段、返回是否变化；`staticKey` 两处加入 `VolumeMax`；底栏显示 `V15`（量程 `/63` 放 Web 状态表，避免 69px 与 79px 的 IP 挤在一起） |
| `internal/control/control.go` | `Controller` 加 `OnVolumeChange`，Web `POST /api/volume` 成功后立即回调 |
| `internal/input/keys.go` / `keys_linux.go` | 加 `OnRawKey` 原始按键通知（含非机器人页被系统接管的音量键），按下后延迟 120ms 重读 |
| `cmd/akucenter/main.go` | 三条触发路径汇到 `refreshVolume()`：1 秒轮询兜底（`--vol-interval` 可调）+ Web 即时 + 机身按键即时；变化时用 `volWake` 唤醒渲染循环立刻重画底栏；新增 `--marquee` 开关 |
| `internal/render/font.go` | 新增 `hsvColor()` 与 `DrawBoldSpectrum()`：逐像素按屏幕 x + 时间相位取高饱和彩虹色，支持窗口裁剪与左右边缘 10px 柔和淡出 |
| `internal/render/radio.go` | 台名从静态底图移到动态层 `drawRadioName()`；播放时 22px/s 无缝跑马灯 + 4 秒循环流光；短名把间隔撑到整屏宽，同屏只出现一份；关彩带 / 停播退回居中静态白字；时长胶囊数字改用实心黑体硬边，修掉 `wwDigital` 11pt 空心方框 |
| `internal/webserver/web.go` / `index.html` | 新增 `/api/radio/marquee` 开关与「台名」设置行；状态表音量改为 `15 / 63（机器档位）`；角标 / 页脚 M20 |
| `deploy/bundle/install.sh` | 新增两项自检：`sys.Volume` 落在 `[0, VolumeMax]`、`radio_marquee` 字段存在 |

### 真机验收（192.168.0.108，2026-11-10 09:24，全部通过）

部署：`bash deploy/onekey.sh 192.168.0.108`，耗时 25.9s / 退出码 0。
包 `dist/akucenter-m20-armv7l.tar.gz` 9.53 MB / 50 文件；
ELF SHA256 `5e7eb7faa8f11796a314b0d972a188cd7684bd53c79b8e28b07cce876b1051bd`、
MD5 `a9749a705821c839b2de3a518b6e0c6c`，与真机 `/opt/aku/akucenter/akucenter` 一致。

| # | 验收项 | 方法 | 结果 |
|---|---|---|---|
| 1 | 音量口径 | `amixer get 'Power Amplifier'` → `Limits: 0 - 63` / `Mono: 16 [25%] [-47.00dB]`；读 `/api/state` | `sys.Volume=16, VolumeMax=63`；屏幕底栏 `V16`（旧版会误显示 `V25`），Web 状态表 `16 / 63（机器档位）` |
| 2 | 外部改档实时性 | 在设备上直接 `amixer set 'Power Amplifier' 43`，+1.4s 读 state 并抓屏 | `Volume=43`，底栏 `V43 B96` 与左侧 `192.168.0.108` 分离无重叠 |
| 3 | Web 改档实时性 | `POST /api/volume {"volume":30}`，+0.25s 读 state 并抓屏 | `Volume=30`，底栏 `V30 B96`；回调即时唤醒生效，没等 1s 轮询，也没等 30s `sys-interval` |
| 4 | 恢复 | `POST /api/volume {"volume":16}` | `Volume=16`，`amixer` 回到 `Mono: 16` |
| 5 | 彩带播放 | `POST /api/page {"page":"radio"}` → `POST /api/fm/play`（北京新闻广播） | `is_playing=true, status=playing, backend=gst-launch`；连抓 4 帧（间隔 0.5s）台名呈高饱和彩虹流光、逐帧左移、左右淡出、无重影；时长 `00:01~00:04` 为清晰实心数字，不再是空心方框 |
| 6 | 彩带开关 | `POST /api/radio/marquee {"marquee":false}` / `{"marquee":true}` | false → 台名退回居中白色静态字，`state.radio_marquee=false`；true → 恢复滚动 |
| 7 | 停播 / 回时钟 | `POST /api/fm/stop` + `POST /api/page {"page":"clock"}` | `is_playing=false`，`page=clock`，`radio_marquee=true`，`Volume=16` |
| 8 | 安装自检 | `install.sh` 输出 | 「屏幕音量已对齐机器档位 16/63（实时刷新）」「电台台名彩色跑马灯开关已就绪」两项均 OK，其余接口自检全绿 |
| 9 | 历史功能回归 | `/api/state`、`/api/services`、`/api/arbiter/state`、首页 HTML、systemd、日志 | M19：7 个服务 `/ 8` 个声明者，互斥字段 `unit/startable/stoppable/uses_screen` 齐全，首页不再含「已移除 sysboot」提示；M18：`cpu_ready=true`，时钟页 `CPU 16% / 内存 12%`；M17：动画 `48×48 / 52 帧 / 10fps` 已加载；M15：秒数硬边清晰；磁盘条保留；采样时 CPU 9.6% / 内存 13%；`panic/fatal` 0 条；`systemd: active / enabled` |

真机截图：`_debug/m20-real-volume-compare-5x.png`（V43 / V30 两帧时钟页，放大 5×）、
`_debug/m20-real-radio-grid-4x.png`（4 帧彩带 + 关彩带静态，放大 4×）。

### 回退点

`deploy/snapshots/M19-baseline/`（M19 整包 + ELF + 关键源码 + SHA256SUMS）、
`dist/akucenter-m19-armv7l.tar.gz`、`deploy/akucenter.m19.bak`（M19 ELF）。

## M20-r2：修复开机链路四个 Bug（2026-11-10，仍归 M20 版本）

需求（用户原话）：「1.当机器重启的时候没有开机动画了 2. 蓝牙不能启动了 3. usb音箱不能启动了因为之前的
usb音响在 sys_boot 中唤起的 现在 sys_boot 已经停止了 需要修改下启动方式 4. aku 在重启的时候会联网比较慢
这时候在获取天气的时候会获取不到 距离下次获取天气还有一段时间这段时间里面天气是空白的 这里需要优化下
开机的获取逻辑 刚开机 需要一直重试直到获取到天气信息为止」。

### 实测定位（重启 192.168.0.108 抓到的一手证据）

17:54:53 下发 reboot，46s 后上线；17:55:25 akucenter 启动，日志第一行天气就是
`dial tcp: lookup www.nmc.cn on 127.0.0.53:53: server misbehaving`，下一次重试排在 18:05:25，
中间 10 分钟屏幕天气是「获取中…」；开机进程里没有 `play_bmp_sequence` / `sys_boot`；
`/sys/kernel/config/usb_gadget/` 只有 `g1`（ADB），没有 UAC 声卡功能。
根因都是 M19 把 `sysboot.service` 停用后，原来由 `/opt/aku/web/sys_boot` 顺带做的开机初始化没了。

### 改动

| 文件 | 改动 |
|---|---|
| `internal/weather/weather.go` | 新增 `Run()` 常驻循环、`Wake()`、`BootStatus()` 与 `attempts`：首次成功前按 3s→6s→…→30s 指数退避**一直重试**，成功后才回到 10 分钟 `-refresh`；已有数据但刷新失败保留上次数据并 1 分钟后重试。**真机验收追加修复**：每次尝试前 `CloseIdleConnections()`，避免开机时 DNS 被劫持 / 门户页导致 Transport 复用旧连接，网络恢复后重试仍拿不到数据 |
| `cmd/akucenter/main.go` | 天气 goroutine 换成 `w.Run()`；新增 `-weather-retry` / `-weather-max-retry`；切城市改成 `w.Wake()`（也走重试循环）；新增 `uac.Manager` 注册、`/api/boot/hw` 一键拉起蓝牙、电源键四连击 `uac` 分支；仲裁器注入 `UACStart/UACStop` |
| `internal/webserver/web.go` / `index.html` | `/api/state` 的 weather 增加 `boot_ready` / `attempts` / `retrying`；状态表加「开机重试」行；「关于这一版」补 M20-r2 说明；服务状态新增「一键拉起蓝牙链 / 唤醒功放」；USB 直放按钮从提示改成真实启停；天气 / 资源功能按钮不再依赖 sys_boot |
| `cmd/akuboot/main.go` + `bmp.go` | 新的独立开机动画播放器：`tech` 模式零素材程序化绘制科技感动画（网格 / 能量环 / 扫描光带 / 进度条 / 百分比），`vendor` 模式随机播原厂 `booting / miui / 404 / harm / charging1 / xp` 六套 BMP，`random` 混合，`off` 关闭；自写 8/24/32bit BI_RGB 解码器（与 PIL 逐像素比对 **0 差异**），不依赖原厂 `play_bmp_sequence` |
| `deploy/bundle/aku-boot-anim.service` + `extras/aku-boot-anim.sh` | `Before=akucenter.service`，播完才把 `/dev/fb0` 交给 Go 渲染器；`akucenter.service` 加 `After=aku-boot-anim.service`；配置在 `boot.conf` |
| `deploy/bundle/aku-boot-hw.service` + `extras/aku-boot-hw.sh` | 开机显式拉起 `btstart → bluetooth → bluealsad → bluealsad-aplay → 配对 agent → 设备 class`（最多 3 轮，等 hci0 60s）；功放读到 0/63 才恢复到 43/63，绝不覆盖用户音量；完全不碰 sysboot |
| `deploy/bundle/aku-uac.service` + `extras/uac/*` | USB 声卡直放改成独立 systemd 单元（包内自带厂商三个脚本，刷机后也能用）；停止后重新绑定 `g1/UDC` 把 USB gadget 交回 ADB；默认不 enable，按需启动 |
| `internal/uac/uac.go` | `Start/Stop/Toggle/State` + `/api/uac/{state,start,stop}`；优先 systemctl，单元不存在时回退脚本 |
| `internal/arbiter/arbiter.go` | `Claimant` 加 `start`；新增 `StartClaim()` 与 `POST /api/arbiter/start`；`uac` 变可启动，启动前照旧让出同资源服务 |
| `internal/input/keys.go` / `keys_linux.go` | 手势新增 `quad`（四连击）；电源键四连击切 USB 声卡直放；按键映射表补说明 |
| `deploy/bundle/config/services.json` | 服务状态补 `btstart` / `bluetooth` / `bluealsad`，控制台能逐个启停蓝牙链（7 → 10 行） |
| `deploy/bundle/install.sh` | 安装 `bin/akuboot` 与三个新 unit；enable 开机动画 / 硬件保障、`aku-uac` 只装不 enable；`services.json` / `boot.conf` 升级时强制更新；新增 7 项 r2 自检；回滚 / 卸载 / 回原厂一并清理新单元 |

### 设计取舍

- **开机动画不塞进 akucenter 主进程**：独立 oneshot unit + `Before/After` 严格排序，既不会出现两个进程抢 fb0，也不用改已验收的渲染循环；`tech` 模式零素材，刷机后原厂帧目录不存在也一定能播。
- **USB 直放与蓝牙不同时开机自启**：两者共用喇叭（仲裁优先级 UAC 80 > 蓝牙 50），开机默认只把蓝牙链拉起；USB 直放由控制台 / 四连击按需启动，启动时 `StartClaim("uac")` 会先让出蓝牙 / 电台，符合 M19「同一资源只留一个」。
- **天气重试与 CPU 采样解耦**：只改天气 goroutine，30 秒 `/proc` 区间平均采样、1 秒 amixer 音量轮询都不动。

### 真机验收（192.168.0.108，2026-11-10 18:49 ~ 19:05，全部通过）

`bash deploy/onekey.sh 192.168.0.108` 部署，包内 60 个文件 SHA256 校验通过，M20-r2 自检全绿；
`VERSION=M20-20261110-r2`，最终主程序 MD5 `95d72453d1d2619a12c921241b7cf08d`。

| Bug | 验收方式 | 结果 |
|---|---|---|
| 1 没有开机动画 | 18:51:43 真实 reboot + `journalctl -b -u aku-boot-anim` | `18:51:46` 科技感动画启动（6s / 80ms 每帧）→ `18:51:52`「播放结束，把屏幕交给 akucenter」→ `18:51:54` 主程序就绪；严格排在前面，没有两个进程抢 `/dev/fb0` |
| 2 蓝牙不能启动 | `aku-boot-hw.service` 日志 + `systemctl is-active` | `18:52:07` hci0 就绪（等 18s）→ 3 轮补拉 → `btstart / bluetooth / bluealsad / bluealsad-aplay / aku-bluetooth-agent / aku-bt-class` 全 active、`hci0` 存在；功放读到 30/63 时输出「不覆盖用户音量」 |
| 3 USB 音箱不能启动 | 控制台真实入口 `POST /api/arbiter/start {"name":"uac"}` | `aku-uac` active、`uac_speaker` gadget 出现、`arecord -D hw:1,0` → `aplay -D hw:0,0` 链路建立；`POST /api/uac/stop` 后 unit inactive、无残留进程、`g1/UDC` 重新绑定 `musb-hdrc.1.auto`（ADB 交回） |
| 4 开机天气空白 | 临时把 `www.nmc.cn` 指向 127.0.0.1 模拟开机 DNS 异常后 reboot | 日志 `3→6→12→24→30→30s` 指数退避，连续重试 11 次不放弃；`/api/state.weather` = `boot_ready=false / retrying=true / text=获取中…`，屏幕有「获取中…」而不是空白 |

**故障恢复闭环（同一进程）**：注入失败 → 重启服务 → `18:59:41 失败(第 1 次)` → `18:59:44 失败(第 2 次)`
→ 恢复 hosts → `18:59:50 开机天气已就绪(第 3 次尝试)`，
`boot_ready=true / attempts=3 / 广州 多云 19°C`。

**验收中追加修复的两处真问题**：

- `internal/weather/weather.go` `Run()` 每次尝试前 `CloseIdleConnections()`：实测发现故障期建立的
  `127.0.0.1 → :80` keep-alive 连接会被 Transport 一直复用（`ss` 可见两条 ESTAB），hosts 恢复后重试
  仍拿到 `404 page not found`，重试再多也拿不到天气。清池后下一次重试立即成功。
- `cmd/akucenter/main.go` `/api/boot/hw` 改后台执行 + `atomic.Bool` 防并发：UAC 停止后 USB gadget
  重绑定会让 `hci0` 消失，脚本要等它重新枚举最多 60s，同步 HTTP 会长时间无响应（curl 空返回、前端
  `r.json()` 报错）。现在按钮立即返回，前端 0.8 / 8 / 30 / 65 秒分时刷新服务状态。

**回归**：音量 30/63 机器档位实时刷新、电台名彩色跑马灯、时钟动画 48×48 / 52 帧 / 10fps、
CPU/内存、秒数硬边、小智三态、服务互斥、磁盘条全部正常。
验收期间临时改过的 `/etc/hosts` 已还原（`grep` 0 条残留），功放恢复到用户原值 30/63，ADB gadget 已交回。
另观察到原厂 `aku_volum` 服务会在某些时机把功放写回 0/63，开机侧由 `aku-boot-hw` 兜住；
运行中若发现无声，用 `./install.sh --volume 43` 或控制台音量设置即可。

**已知硬件限制（实测记录）**：启用 UAC gadget 时，设备原厂固件会连带停掉整套蓝牙栈
（`bluealsad-aplay / aku-bluetooth-agent / bluetooth / btstart / bluealsad`，日志可见
`Stopped target Bluetooth Support` 与 rfkill 动作），这是 ttyS3 上 BCM43438 的固件层行为，
不是 akucenter 仲裁逻辑（仲裁只让出 `bluealsad-aplay`，`POST /api/arbiter/start` 的
`stopped: []` 可证）。UART 蓝牙芯片被停后 `hci0` 不会自动重新枚举，单靠 `systemctl restart btstart`
也拉不回来；**关闭 USB 直放后若要彻底恢复蓝牙，重启一次设备即可**——开机 `aku-boot-hw`
会等到 hci0 并补齐 6 个蓝牙单元（19:12:44 这次干净重启已复验）。控制台「一键拉起蓝牙链」
在运行中可先尝试补拉，但底层固件没回来时仍以重启为准。

### 回退点

`deploy/snapshots/M20-baseline/`（M20 首版整包 + ELF + 关键源码 + SHA256SUMS）、
`dist/akucenter-m20-armv7l.tar.gz`、`deploy/akucenter.m20.bak`（M20 首版 ELF）均保留。

## M20-r3：蓝牙只留一个控制开关（2026-11-10，仍归 M20 版本）

### 用户反馈

> 蓝牙怎么那么多控制开关我只需要一个控制开关就好 优化下

r2 为了修「开机蓝牙起不来」，把整条链补齐到 `services.json`，结果控制台出现
**6 个蓝牙相关可点开关**：服务状态 4 行（`btstart` / `bluetooth` / `bluealsad` /
`bluealsad-aplay`）、独立的「一键拉起蓝牙链 / 唤醒功放」按钮、资源占用页「蓝牙 A2DP」
的启停按钮、仲裁策略里「蓝牙 参与仲裁」开关。用户只想按一次就能开 / 关蓝牙。

### 做法

| 文件 | 改动 |
|---|---|
| `deploy/bundle/config/services.json`、`deploy/services.json`、`internal/control/control.go` | 4 行蓝牙单元合并成一条虚拟服务 `bt-chain`（描述「蓝牙（整链开关）」）；`ServicesStatus()` 只把**上层 5 个服务**聚合为 `active / activating / partial / inactive / unknown`（`not-found` 按机型差异忽略）；`startStop()` 对 `bt-chain` 走 `OnBluetoothToggle` hook，不再逐单元 systemctl |
| `cmd/akucenter/main.go` | 新增唯一启停入口：开 → 后台跑 `extras/aku-boot-hw.sh`（按依赖顺序补齐整链 + 唤醒功放，`atomic.Bool` 防连点，带 `AKU_FORCE_BLUETOOTH=1` 让总开关优先于 `BOOT_BLUETOOTH=0`）；关 → 25s 超时内逆序停**上层 5 个服务**、`btstart` 固件层保留；`/api/boot/hw` 保留兼容但复用同一份逻辑 |
| `deploy/bundle/extras/aku-boot-hw.sh` | 支持 `AKU_FORCE_BLUETOOTH=1`；因总开关保留固件层，删掉初版「`hci0` 缺失就 `restart btstart`」的兜底（实测无效且会卡 60s） |
| `internal/webserver/assets/index.html` | 删掉 `bootHwBtn`、`arbBt` 和蓝牙 A2DP 独立启停按钮；服务状态里 `bt-chain` 只显示「开启蓝牙 / 关闭蓝牙」+ 中文状态徽标，启动中按钮禁用；检测到 `activating / partial` 时自动每 2 秒续刷到稳定态（实测 12 秒收敛后 2 秒内按钮就变「关闭蓝牙」）；资源页只留「由『蓝牙』总开关控制」说明 |
| `deploy/bundle/install.sh` | 自检改成检查 `/api/services` 只含 `bt-chain` 且不含 4 个分散单元 |

**为什么用虚拟服务名 `bt-chain`**：`bluetooth` 本身是真实 systemd 单元，同名虚拟项会误走
单单元启停；用独立名字可让 `/api/service/{name}/start|stop` 既有路由、M19 资源互斥、
前端渲染全部不变，只需在 `startStop()` 一处分流。

**为什么关掉蓝牙不会被仲裁器自动拉回**：`Arbiter.AutoResume` 只恢复 `a.suppress` 里
「被自己抢占停过」的项；总开关是用户主动 `systemctl stop`，不会进 `suppress`，
因此不会出现关了又被拉起半条链的情况。

**为什么「关」不卸 `btstart`（实测踩坑后改的设计）**：初版把 6 个单元全停，真机
`POST /api/service/bt-chain/stop` 后 6 个单元确实全 inactive、`hci0` 消失；再点「开」，
脚本执行了 `systemctl restart btstart` 也**拉不回 `hci0`**，`bluealsad` 一直 `activating`、
`bt-chain` 卡在 `activating` 超过 150 秒。这与 r2 记录的固件限制一致：ttyS3 上的 BCM43438
卸掉固件后不会自动重新枚举，只有整机重启能恢复。所以 r3 定稿改成「关 = 停上层 5 个服务」，
BlueZ / 播放 / 配对全停、不能连接也不能出声，对用户就是关了；`btstart` 与 `hci0` 保留，
再开时脚本只需补齐 5 个上层服务，几秒内即可双向切换。

### 真机验收（192.168.0.108，2026-11-10 19:31 ~ 19:46，全部通过）

`bash deploy/onekey.sh 192.168.0.108` 部署，包内 61 个文件 SHA256 校验通过，
新增自检「蓝牙已收敛为单一总开关 bt-chain」为绿；`VERSION=M20-20261110-r3`，
最终主程序 MD5 `f3d6fe61f7f5510750f96b058caa8277`。

| 检查 | 结果 |
|---|---|
| 服务清单 | `/api/services` 只剩 7 行，`bt-chain` 一条代表蓝牙；`btstart / bluetooth / bluealsad / bluealsad-aplay` 四个分散行全部消失 |
| 页面控件 | 实际 HTTP 页面里 `bootHwBtn / arbBt` 均为 0，静态按钮里蓝牙相关 0 个；资源页只剩「由『蓝牙』总开关控制」说明；唯一的开关是按 `/api/services` 动态渲染的「开启蓝牙 / 关闭蓝牙」 |
| 关 | `POST /api/service/bt-chain/stop` 1.03 秒返回；`bluetooth / bluealsad / bluealsad-aplay / agent / class` 五个上层服务全 inactive（不能配对也不能出声），`btstart` 与 `hci0` 保留，`bt-chain=inactive` |
| 开 | `POST /api/service/bt-chain/start` 0.18 秒返回（连点第二次不报错、不重复拉起）；后台按序补拉，**11 秒**六个单元全 active、`hci0` 全程存在，`bt-chain=active` |
| 自动续刷 | 页面检测到 `activating / partial` 每 2 秒续刷，收敛后 2 秒内按钮从「启动中…」变成「关闭蓝牙」 |
| 兼容入口 | `POST /api/boot/hw` 仍返回 `ok:true / running:true`，复用同一后台逻辑 |
| 回归 | 天气 `boot_ready=true / attempts=1`、功放 30/63、UAC 未运行且 UDC 交回 ADB、hosts 零残留、开机动画 / 硬件保障单元 enabled、时钟动画 / 彩带 / 秒数 / CPU / 内存 / 屏幕镜像 200 全正常 |

**踩坑与修正**：初版「关」把 6 个单元全停（含 `btstart`），真机 `hci0` 消失后
`systemctl restart btstart` 也拉不回来，`bluealsad` 卡 `activating` 超 150 秒，
与 r2 记录的固件限制一致。定稿改成只停上层 5 个服务、保留固件层，整机重启一次恢复后
复验「关 → 开」11 秒完成。

### 回退点

`deploy/snapshots/M20-r2-baseline/`（r2 整包 + 两个 ELF + 关键源码 + SHA256SUMS）、
`deploy/snapshots/M20-r3-baseline/` 与 `dist/akucenter-m20-r2-armv7l.tar.gz` 保留。

## M21：自研在线音乐（2026-11-12）

### 需求与方向变更

> 这是开源的音源 能不能把 any-listen-web-server 这个项目集成到 aku web页面 伙伴的后面 然后 播放的时候 屏幕显示相关的歌曲名字和歌词
> （选项答复）就装在 aku 设备上 / aku 设备喇叭（推荐）
> 把现在做的事停了 清理掉痕迹 。要不你自己实现一套播放功能把 音源 就是我提供的音源（https://zrcdy.dpdns.org/lx/xinghai-music-sourcev2.3.18.js ） 但是音源要支持自定义 只是抓取音乐需要从 https://github.com/XCQ0607/lxserver 这里提取 它的抓取方式 你也可学习他的音乐界面 播放的声音从 aku播放出来

`any-listen-web-server` 是 Node / Koa / WebSocket / `better-sqlite3` 服务，而 aku 是单核
Cortex-A8 / 494 MB / 无 Node 的 ARMv7 设备。曾真机装过 Node v22.22.0 + any-listen v0.12.0
做可行性验证，用户随即叫停，已彻底清掉 `/opt/aku/node`、`/opt/aku/any-listen`、
`/tmp/node.tar.xz`、`/tmp/al.zip`，确认 9500 端口空闲、无 node 进程、`akucenter` 仍 active。
**M21 不依赖 Node / any-listen / 任何外部服务，只有 akucenter 一个 Go 二进制。**

### 架构

| 环节 | 实现 |
|---|---|
| 搜索 | Go 直连平台公开接口：网易云 `/api/search/get`、QQ `client_search_cp`、酷狗 `song_search_v2`；GDAPI 只作网易兜底 / 聚合。搜索**只拿元数据**（id / 歌名 / 歌手 / 专辑 / 时长 / hash），照 lxserver 的 `/api/music/search` → `/api/music/url` 两段式 |
| 取链 / 歌词 / 封面 | LX 自定义音源脚本在**控制端浏览器**执行：`globalThis.lx` 宿主（`inited / request / updateAlert`）+ `new Function(code)` 隔离作用域；`EVENT_NAMES.request` handler 负责 `musicUrl / lyric / pic`。这类脚本大量使用 `async/await + Promise`，纯 Go JS 引擎跑不了，浏览器原生支持 |
| 跨域代理 | Go `/api/music/fetch` 替脚本发请求（method / headers / body / body_base64 / timeout_ms），响应上限 4 MB、二进制 base64 回传 |
| 音源管理 | `<dir>/sources/*.js` + `sources.json`；首次启动后台自动导入星海音源；支持 URL 导入 / 本地 .js 上传 / 启停 / 删除 / 排序；脚本校验非空、≤2 MB、含 `EVENT_NAMES` 与 `globalThis.lx`，头部 `@name/@version/@author` 自动解析 |
| 兜底取链 | 星海音源上游 `yy.zddyr.top` 令牌服务曾返回 502。Go 新增 `/api/music/resolve` 直连 GDAPI 取链 + 取歌词；非网易平台按「歌名 + 首位歌手」在网易检索同名曲目。Web 连续 2 次音源失败后直接走兜底，不再每首白等超时 |
| 播放 | Web 把 URL 交给 `/api/music/play`；Go 生成一次性 token，经 `/api/music/stream?token=` 做本地流代理（浏览器 UA + 同站 Referer + Range / If-Range 绕防盗链），再 `gst-launch-1.0 -q playbin uri=<本地> audio-sink=alsasink` —— 与电台同一条已验证的出声链路 |
| 屏幕 | 播放时自动切 `music` 页：歌名逐像素彩色跑马灯（复用电台 `DrawBoldSpectrum`）、LRC 当前行 + 下一句预告、时长胶囊；100 ms 动态层局部刷新，停止后自动回时钟页 |
| 仲裁 | `music` 声明占用 `speaker`（Priority 60），由 `ExclusiveStartClaim("music")` 与电台 / 蓝牙互斥；屏幕仍由 akucenter 自己绘制，不额外抢屏 |

### 文件改动

| 文件 | 改动 |
|---|---|
| `internal/music/music.go`（新） | 播放器状态机：`Play / TogglePause / Stop`、播放队列、SIGSTOP/SIGCONT 暂停、LRC 解析（`ParseLRC`，支持一行多时间标签）、`State` 快照、`AutoNext` 让控制端解析下一首 |
| `internal/music/net.go`（新） | 三平台搜索 + GDAPI 兜底、`/api/music/fetch` 通用跨域代理、`/api/music/resolve` 内置兜底取链、`/api/music/lyric` 歌词兜底、`/api/music/stream` 本地流代理、`/api/music/platforms` 平台清单 |
| `internal/music/sources.go`（新） | 自定义音源库：默认星海音源、导入 / 启停 / 删除 / 排序 / 脚本读取 |
| `internal/music/pause_linux.go`、`pause_other.go`（新） | Linux 真机 SIGSTOP/SIGCONT；非 Linux 仅用于本地编译 |
| `internal/webserver/assets/music.js`（新） | 浏览器内 `globalThis.lx` 宿主 + `lx.utils.buffer`、LX 脚本加载、两段式取链、搜索 / 播放控制 / 歌词滚动 / 音源管理 UI 逻辑、兜底接入 |
| `internal/webserver/assets/index.html` | 「伙伴」后加「音乐」tab + 面板；深链接正则补 `music`；引入 `/assets/music.js`；关于这一版 / 角标 / 页脚 M21 |
| `internal/webserver/web.go` | `//go:embed assets/*` + `/assets/` 静态服务；页面白名单补 `music` |
| `internal/render/music.go`（新）、`page.go`、`radio.go` | 音乐页静态骨架 + 动态歌名 / 歌词 / 时长；脏行下沿扩到 `musicLyricY1` |
| `internal/arbiter/arbiter.go` | Hooks 新增 `MusicPlaying / MusicStop`；`music` Claimant（speaker / 60 / AutoResume=false） |
| `cmd/akucenter/main.go` | 播放器初始化、`OnChange` 自动切页、`Guard` 接仲裁、音乐页 100 ms 帧率、`mp.Register(handler)`、`toMusicInfo()` |
| `deploy/bundle/install.sh` | M21 自检（`/api/music/status`、平台清单、`/assets/music.js`、`gst-launch-1.0`）；`music` 不再被误判成已移除的老网易云服务 |

### 本机验证（PC，2026-11-12）

- `go build ./cmd/akucenter ./cmd/akuboot ./internal/...`、`go vet`、`node --check music.js` 全绿；HTML 6 个 tab-panel / 7 个 data-tab
- `/api/music/status` idle；`/api/music/sources` 自动导入星海音乐源（`name=星海音乐源`、`version=v3.2.18`、`id=6a6ee22658e9`）
- `/api/music/search?name=屋顶&source=wy&limit=3` 返回 3 首，第一首 `id=5257138`
- `/api/music/resolve` 三条路径全部 `ok:true`：wy 直连、tx 同名匹配（`matched=屋顶 - 周杰伦 / 温岚 / 吴宗宪`）、flac（`br=740`）；歌词 55 行；`/api/music/fetch` 代理 `status=200`
- 真机依赖体检：`gst-launch-1.0 1.20.3`；`souphttpsrc / decodebin / playbin / mpg123audiodec / mpegaudioparse / flacdec / audioconvert / audioresample / alsasink` 全在；`aplay -l` 只有 `card 0: sun4icodec`
- 临时验证程序 `cmd/musicprobe` 与研究目录 `/tmp/aku-music-research` 已删除，不进交付包

### 踩坑与修正

| 现象 | 根因 / 修正 |
|---|---|
| GDAPI `source=qq/kugou/kuwo` 返回 `Value of source is not supported.` | 聚合接口只支持 netease 搜索；改直连各平台官方公开接口，`kw/mg` 在平台清单置灰 |
| 宿主测星海音源报 `缺少 songId` | 脚本用 `hash ?? songmid ?? id` 取 ID，传 `hash: ''` 会被 `??` 选中；改成 `hash: song.hash \|\| undefined` |
| 修 hash 后报 `GD接口失败: 获取服务器令牌失败` | 不是 Go 代码问题：`yy.zddyr.top/lx/api/token.php` 真机与 PC 均 502 / 000、`api.chksz.com` 401；加 Go 内置 `/api/music/resolve` 兜底，音源恢复后仍优先自定义音源 |
| 清理时 `pkill -f any-listen` 误杀自己的 SSH 会话 | 改用精确 `rm -rf` 路径，不用模糊匹配 |
| 旧 probe 端口 18090 的 `/api/music/resolve` 返回 404 | 那是加兜底路由之前编译的二进制；重新编译到 18091 复验通过后删除临时程序 |

### 真机验收（192.168.0.108，2026-11-12，M21-20261112 定稿）

`bash deploy/onekey.sh 192.168.0.108` 完整部署，包内 61 个文件 SHA256 校验通过，
M21 新增四项自检全绿（播放器 / 平台清单 / 音源宿主脚本 / GStreamer），M20-r2 / r3 的开机链路
回归项也全绿，日志无 fatal / panic。主程序 SHA256 `049980e131c1eb7b16cb16cdbd76a37c649b32ad600cd3ba483355b6620beb84`
（MD5 `c276675a0e176cca3d76eac973b96d93`）。

| 检查 | 结果 |
|---|---|
| 默认音源 | 启动日志 `[music] 已自动导入默认音源`；`/api/music/sources` 返回星海音乐源 `v3.2.18` |
| 自定义音源 | 上传测试脚本导入成功（自动解析名称 / 版本 / id）→ 停用 → 删除 → 列表恢复只剩星海，全程 `ok:true` |
| 搜索 | `/api/music/search?name=屋顶&source=wy` 返回 3 首，第一首 `id=5257138` |
| 兜底取链 | 星海上游令牌服务器经 `/api/music/fetch` 确认不可达（拨号失败），Go `/api/music/resolve` 返回真实 mp3 + LRC；Web 自动切兜底 |
| 出声 | `gst-launch-1.0 -q playbin uri=http://127.0.0.1:8090/api/music/stream?token=… audio-sink=alsasink` 进程存在；`/proc/asound/card0/pcm0p/sub0/status` = `state: RUNNING`、`owner_pid` 指向 gst 进程；功放 35/63 |
| 屏幕 | 播放自动切 `page=music`，歌名彩色流光跑马灯、当前歌词白色高亮、下一句灰色预告、时长 00:25；停止后自动回 `page=clock` |
| 歌词 | 过滤制作信息后 52 行（原 55），第一行 `23.97s 半夜睡不着觉把心情哼成歌`；25 秒时 `line_idx=0` 与设备播放进度严格同步，长句自适应字号整句不截断 |
| 暂停 / 继续 | `POST /api/music/pause` → `paused=true`、elapsed 冻结（25.38 → 25.38）；再点 → `paused=false` |
| 停止 | `playing=false / status=stopped`，gst 进程数 0，页面回 clock |
| 仲裁 | 播放稳定后 `music` = `active:true, owner:true, blocked:false`，`radio` 未被抢占也未被误标占用；与电台 / 蓝牙共用 speaker 互斥 |

**屏幕截图**：`_debug/m21-final2-screen-raw-4x.png`（真实显存放大 4×，00:25 帧）。

### 歌词渲染两处修正（真机截图驱动）

| 现象 | 修正 |
|---|---|
| 开播前 23 秒屏幕一直显示「编曲 : 屠颖」 | GDAPI 的 LRC 把 `[00:00.00] 作曲 : / [00:01.00] 作词 : / [00:02.00] 编曲 :` 混进时间轴；`ParseLRC` 增加制作信息前缀过滤，55 行 → 52 行，第一行变成真正歌词 |
| 当前歌词与下一句贴在一起、长句被裁掉最后一字 | 两行基线从 106/116 改成 102/114 拉开间距；当前行改 `r.fit(11, 146, …)` 按像素自适应字号（长句自动降到 9pt 整句放下，短句保持 11pt）；前奏期把首句用暗色放在主行，避免中段空白 |

### 回退点

`dist/akucenter-m21-armv7l.tar.gz`（定稿包）、`deploy/snapshots/M20-r3-baseline/`（上一版）保留；
设备侧 `/opt/aku/akucenter.pre-install-20261112-*.tar.gz` 是安装前自动备份，`rollback.sh` 可一键回滚。

## M21-r2：各平台排行榜 / 歌单（2026-11-12）

### 需求

> 各平台的排行歌单那一块怎么没有集成过来 ，那些也集成过来

M21 只做了「搜索 → 取链 → 播放」，lxserver 音乐界面里的「排行榜」「歌单」两个板块没带过来。
本版把这两块按各平台补齐，且继续沿用 M21 的两段式取链与设备出声链路。

### 调研：lxserver 的 API 形状

从 `XCQ0607/lxserver` 的 `docs/api/routes.md` 与 `src/modules/utils/musicSdk/{wy,tx,kg,kw,mg}/{leaderboard,songList}.js`
提取出四组接口（Go 侧沿用同名路径，便于对照）：

| lxserver 路由 | 用途 |
|---|---|
| `GET /api/music/leaderboard/boards?source=` | 平台榜单清单 `{id,name,bangid}` |
| `GET /api/music/leaderboard/list?source=&bangid=&page=` | 榜单内歌曲 |
| `GET /api/music/songList/tags?source=` | 歌单分类 / 排序 |
| `GET /api/music/songList/list?source=&tagId=&sortId=&page=` | 推荐 / 分类歌单卡片 |
| `GET /api/music/songList/detail?source=&id=&page=` | 歌单内歌曲 |
| `GET /api/music/songList/search?source=&text=&page=` | 歌单搜索 |

lxserver 的网易 `weapi`、酷我 `wbdCrypto`、酷狗 `infSign` 都要私有加密，**没有照搬**；
只取不需要签名的那部分公开接口。PC 与真机（`192.168.0.108`）实测 8 个域名全部 200，
包含 http 的 `mobilecdnbj.kugou.com` / `kbangserver.kuwo.cn` / `wapi.kuwo.cn` / `www2.kugou.kugou.com`。

### 数据源

| 平台 | 榜单清单 | 榜单歌曲 | 歌单列表 | 歌单详情 |
|---|---|---|---|---|
| 网易云 `wy` | 内置 16 个（照 `topList`） | `music.163.com/api/playlist/detail?id=` → `result.tracks` | `api/playlist/list?cat=&order=&offset=` | 同榜单接口（榜单 ID 也是歌单 ID）；另有 `api/search/get?type=1000` 供歌单搜索 |
| QQ音乐 `tx` | 内置 21 个（照 `boardList`） | `c.y.qq.com/v8/fcg-bin/fcg_v8_toplist_cp.fcg?topid=` → `songlist[].data` | `u.y.qq.com/cgi-bin/musicu.fcg` 的 `PlaylistSquare / GetRecommendWhole` | `c.y.qq.com/qzone/fcg-bin/fcg_ucc_getcdinfo_byids_cp.fcg?disstid=` |
| 酷狗 `kg` | **动态** `mobilecdnbj.../api/v5/rank/list`（57 个，缓存 10 分钟），失败回退内置 17 个 | `api/v3/rank/song?rankid=` | `www2.kugou.kugou.com/yueku/v9/special/getSpecial` | `api/v3/special/song?specialid=` |
| 酷我 `kw` | 内置 20 个 | `kbangserver.kuwo.cn/ksong.s?...&id=` | `wapi.kuwo.cn/.../getRcmPlayList`（或 `getTagPlayList`） | `nplserver.kuwo.cn/pl.svc?...&digest=8` |
| 咪咕 `mg` | 内置 10 个 | `app.c.nf.migu.cn/.../querycontentbyId.do?columnId=` → `columnInfo.contents[].objectInfo` | 暂未开放（接口要签名） | — |

歌单平台清单为 `wy/tx/kg/kw`；咪咕只开放排行榜。歌单搜索统一走网易云并把结果标成 `wy`，
避免其它平台搜完却无法取链。

### 文件改动

| 文件 | 改动 |
|---|---|
| `internal/music/chart.go`（新，约 900 行） | `Board / Playlist / ChartTag` 结构、五平台榜单清单、榜单歌曲解析、四平台歌单列表 / 详情 / 搜索、`chart/platforms` 平台清单；`chartJSON / jObj / jArr / jStr / jInt / chartDuration` 兼容各平台混合类型与时长格式；酷狗榜单全量缓存 |
| `internal/music/music.go` | `Register()` 增加 `p.registerCharts(m)` |
| `internal/webserver/assets/index.html` | 音乐页新增「浏览方式」三模式按钮、榜单面板、歌单面板（搜索 / 分类 / 排序 / 卡片封面）、结果标题栏与「播放整列 / 加载更多」；关于这一版 / 角标 / 页脚 M21-r2 |
| `internal/webserver/assets/music.js` | `mode` 状态机、按模式重渲染平台按钮、榜单 / 歌单加载与分页、歌单卡片渲染、结果区与播放队列复用、`setMode / loadBoards / loadBoardSongs / loadTags / loadPlaylists / loadPlaylistSongs` |
| `deploy/bundle/install.sh` | M21-r2 四项部署自检：平台清单、榜单清单、歌单分类、音乐页浏览逻辑 |
| `deploy/bundle/VERSION`、`build_bundle.py`、`build_testkit.py`、`onekey.sh`、`testkit/*`、两份 README | 版本与包名升到 `M21-20261112-r2` / `akucenter-m21-r2-*` |

### 本机验证（PC，2026-11-12）

- `go build ./cmd/akucenter ./cmd/akuboot ./internal/...`、`go vet`、`node --check music.js`、
  三个 shell 脚本 `bash -n`、两个 Python 脚本 `py_compile` 全绿；HTML 6 个 tab-panel / 7 个 data-tab。
- 临时 Go 探针（验证完已删除）：**5 个平台榜单 + 4 个平台歌单列表 / 详情全绿**，
  例：网易飙升榜 100 首、QQ 流行指数榜 100 首、酷狗 TOP500 500 首、酷我飙升榜 299 首、
  咪咕尖叫新歌榜 50 首；歌单详情分别取到 10 / 1755 / 30 / 104 首。

### 真机验收（192.168.0.108，2026-11-12，M21-20261112-r2）

`bash deploy/onekey.sh 192.168.0.108` 部署，包内 61 文件 SHA256 通过，
新增四项 M21-r2 自检全绿，M21 / M20-r2 / r3 回归项全绿，日志无 fatal / panic。
主程序 SHA256 `e49da9b41d7183eac01f8350942602c0a83ac32862457ef5e81469cf0695c0cc`（MD5 `52ef80649cab04447cc3cdb60d7b014c`）。

| 检查 | 结果 |
|---|---|
| 页面 | 首页含 `M21-r2` 角标、音乐页 8 个新 DOM 节点；`/assets/music.js` 27.5 KB 且含 `leaderboard/boards` / `songList/detail` |
| 平台清单 | 榜单 `wy/tx/kg/kw/mg`，歌单 `wy/tx/kg/kw` |
| 五平台榜单 | 16 / 21 / 57 / 20 / 10 个榜；各取 3 首成功，第一首分别为「Light the night」「人生一晃又一秋」「慌啥子嘛」「渝人码头」「游梦」 |
| 四平台歌单 | 分类 17 / 1 / 1 / 1 项；推荐列表各 3 张；详情各取 3 首成功 |
| 歌单搜索 | 「华语」命中 3 张，第一张「华语经典100首，总有回忆上心头」 |
| 非网易兜底 | 酷狗榜单《慌啥子嘛》→ `/api/music/resolve` 网易同名匹配 `used_id=3451961424` 成功 |
| 榜单点播 | 网易飙升榜第一首 → 取链成功 → `POST /api/music/play` ok；7 秒后 `playing=true`、41 行歌词、`line_idx=9`、PCM `state: RUNNING`（owner_pid 指向 gst）、页面 `music` |
| 仲裁 / 停止 | `music` = `active:true, owner:true, blocked:false`；停止后 `playing=false`、`page=clock`、gst 进程 0 |
| 屏幕 | `_debug/m21r2-music-screen-raw-4x.png`：歌名彩色流光、当前歌词与下一句分层清晰、时长 00:07、底栏正常 |

### 踩坑与修正

| 现象 | 根因 / 修正 |
|---|---|
| 酷狗歌单列表偶发 `HTTP 404`（单独请求 200，串在其它请求后必现） | 老 CDN 对复用连接 / 重排查询串敏感；固定参数顺序 + `Referer`，失败时 `fetchC.CloseIdleConnections()` 后重试一次（与 M20-r2 天气重试同一个 keep-alive 坑） |
| 酷我榜单歌曲时长显示成 1 秒 | `ksong.s` 的 `duration` 不是时长，取 `song_duration`（208 秒） |
| 咪咕歌曲没有时长 | `objectInfo.length` 是 `00:04:16`，新增 `chartDuration()` 兼容 `hh:mm:ss / mm:ss / 秒 / 毫秒` |
| 酷狗狗单歌曲显示「Josh Turner、Ricky Skaggs - For The Love Of God」且歌手为空 | `api/v3/special/song` 只有 `filename`，榜单接口才有 `songname + authors`；`kgSongs()` 按 `" - "` 拆出歌手与歌名 |
| 歌单搜索点了没反应 | 只有网易云有免签名的 `type=1000` 歌单搜索；统一走 wy 并把结果标成 `wy`，界面提示「搜索歌单（走网易云）」 |

### 交付物与回退点

`dist/akucenter-m21-r2-armv7l.tar.gz`、`dist/akucenter-m21-r2-testkit.tar.gz` /
`akucenter-m21-r2-testkit.run`、`deploy/snapshots/M21-r2-baseline/`；
M21 原包与 `deploy/snapshots/M21-baseline/` 保留可回退，设备侧另有安装前自动备份
`/opt/aku/akucenter.pre-install-20261112-130614.tar.gz`，`rollback.sh` 一键回滚。

## M21-r3：进度条拖动 / 最近播放 / 收藏（2026-11-12）

### 需求

> 前端需要优化下 播放的进度条不能拖动，同时没有最近播放列表 最近播放列表保存1000首歌就好了，再加一个收藏列表

### 方案与真机探测

进度条不是纯前端问题：M21 / r2 用 `gst-launch-1.0 -q playbin uri=... audio-sink=alsasink`
播放，命令行进程没有可注入的 seek 通道。先在 `192.168.0.108` 上做了四组探测：

| 探测 | 结果 |
|---|---|
| `gst-launch-1.0 -i`（交互模式） | GStreamer 1.20.3 **不支持 `-i`**（`Unknown option -i`），`playbin` / `playbin3` 也没有 `start-time` 属性 |
| `gst-play-1.0 --help` | 有 `-s/--start-position`（秒）、`--audiosink`、`--no-interactive`；`which` 命中 `/usr/bin/gst-play-1.0` |
| 60 秒本地 WAV `-s 55` | 约 7 秒自然结束（60−55 + 启动），说明起始位置生效，ALSA 空闲时正常打开 |
| 网易 CDN MP3 `-s 30` | 上游 `Range: bytes=0-1023` 回 `206 + Content-Range`（总长 11922329），PCM 从第 3 次采样起持续 `RUNNING` |

结论：音乐播放器统一换成
`gst-play-1.0 --no-interactive --audiosink=alsasink -q [-s <秒>] <本地代理 URL>`，
内部仍是 playbin + alsasink；电台继续用 `gst-launch-1.0`，两条链路互不干扰。
拖动进度条时 Go 复用已解析的 URL / 歌词 / 队列重启播放，并把计时基准回拨 pos 秒，
屏幕歌词与进度立即同步；暂停状态下拖动仍保持暂停，不会突然出声。

### 数据落盘

`<Dir>/music_library.json`（真机 `/opt/aku/akucenter/`），与 `sources.json` 同目录。
`install.sh` 升级只覆盖程序配置、不删用户数据，安装前自动备份也会带上它。
每条只存 `key/id/name/singer/album/source/pic/duration/songmid/hash/album_id/added_at`：
播放链接会过期、LRC 动辄几 KB，1000 首全存会把 json 撑到几 MB。
写盘用 tmp + rename 原子替换；载入时按 key 去重并截断到 1000 首。

### 新增接口

| 接口 | 说明 |
|---|---|
| `POST /api/music/seek` | `{pos:秒}` 或 `?pos=`，返回最新 state；clamp 到 `[0, duration-1]` |
| `GET /api/music/library?type=recent\|favorite&limit=&offset=` | 分页列表 + `total` + `max_recent=1000` |
| `GET /api/music/library/keys?type=favorite` | 只回收藏 key 数组，前端渲染 ♥ 状态 |
| `POST /api/music/library/add` / `remove` / `clear` | 收藏增删 / 清空；`Play()` 成功时后端自动写最近播放 |

### 文件改动

| 文件 | 改动 |
|---|---|
| `internal/music/library.go`（新） | `Library` / `LibraryItem`、`MaxRecent=1000`、原子持久化、去重置顶、分页、5 组 HTTP 接口 |
| `internal/music/music.go` | `launchLocked()` 统一启动 `gst-play-1.0`；`Seek()` 重启 + 计时回拨 + 保持暂停；`waitCmd` 用 stderr 与存活时长识别 gst-play 软失败（避免误触发自动下一首）；`Play()` 自动写最近播放；注册 `/api/music/seek` 与 library 路由 |
| `internal/music/net.go` | 流代理补 `Accept-Ranges: bytes`（网易 CDN 不回这个头）；上游忽略 Range 时本地跳过前缀并伪造 206 |
| `internal/webserver/assets/index.html` | 进度条改 `#musSeek` 可拖动 range（自定义小圆点滑块）、「清空」按钮、五种浏览方式、关于这一版 / 角标 / 页脚 M21-r3 |
| `internal/webserver/assets/music.js` | `recent/favorite` 两模式、`loadLibrary / toggleFav / loadFavKeys / clear`、结果行 ♥、进度条拖动预览与松手提交（1 秒轮询让位）、`songKey` 与 Go 端对齐 |
| `deploy/bundle/install.sh` | 播放器自检改为 gst-play + gst-launch 双检；新增 4 项 r3 自检（1000 上限、收藏接口、seek 脚本、#musSeek 控件） |
| 版本 / 打包 / 测试包 / 两份 README | `M21-20261112-r3` / `akucenter-m21-r3-*` |

### 真机验收（192.168.0.108，2026-11-12）

`bash deploy/onekey.sh 192.168.0.108` 覆盖升级两次（首次部署 + 缓冲校准版），
包内 61 / 64 文件 SHA256 校验通过，部署自检新增 4 项 r3 全绿；
`akucenter` MD5 `9bf0c086671bd92bd9f7c3a809da75d5`，日志无 fatal / panic。
两轮真机功能验收共 **45 项全绿**（播放 35 项 + 1000 上限 10 项）：

| 项 | 实测 |
|---|---|
| 播放器 | `backend=gst-play-1.0 playbin`；首播进程 `gst-play-1.0 --no-interactive --audiosink=alsasink -q <本地代理>`，PCM `state: RUNNING` |
| 进度跳转 | `POST /api/music/seek?pos=75` → 新进程带 `-s 75.0`；缓冲期 `buffering=true` 且 elapsed 冻结在 75；出声后从 75 秒起表（77.3）、`line_idx=10`、PCM `RUNNING`，屏幕显示 `01:17` |
| 缓冲校准 | 首播与跳转都等 ALSA `RUNNING` 才起表（实测 6~8 秒），歌词不再领先声音；蓝牙 / UAC 检测不到时 12 秒超时兜底 |
| 暂停中拖动 | `paused=true` 且计时冻结；`seek 100` 后仍 `paused=true`、`elapsed=100`；恢复后 `paused=false` |
| 最近播放 | 开播自动写入《泪海》并置顶；`max_recent=1000`；不存过期 URL / 歌词 |
| 1000 上限 | 写入 1005 条后重启 → `total=1000`、磁盘文件 1000 条；再播新歌仍 1000 且置顶；分页 `offset=900` 返回 100 条、`offset=1000` 返回空 |
| 收藏 | add / 重复 add 不新增 / 第二首 / remove / keys 全绿；`clear` 接口就绪 |
| 升级保留 | 覆盖升级前后 `music_library.json` 仍是同一份（recent 1 + favorite 1，`added_at` 未变），安装脚本不覆盖用户数据 |
| 停止 / 仲裁 | 停止后 `playing=false`、`page=clock`、无 gst-play 残留；`music` 仲裁 `owner=true`（沿用 M21） |
| 前端 | `/` 含 `#musSeek` / `#musLibClearBtn` / M21-r3 角标；`music.js` 含 `/api/music/seek` / `library/keys` / 五种浏览方式 |
| 屏幕 | `_debug/m21r3-music-screen-raw-4x.png`：跳转后 01:17、歌名彩色跑马灯、当前歌词「付出的感情永远」+ 下一句「找不回来」、底栏 IP / V40 B96 |

### 踩坑与修正

| 现象 | 根因 / 修正 |
|---|---|
| `gst-launch-1.0 -i` 报 `Unknown option -i` | 这台设备 GStreamer 1.20.3 的 gst-launch 没有交互模式，playbin / playbin3 也没有 `start-time` 属性 → 改用 `gst-play-1.0 --start-position` |
| seek 后 4 秒 PCM 还是 `OPEN`，一度误判「不出声」 | CDN 重新拉流要 5~8 秒才进 `RUNNING`；延长观察确认持续出声，验收改成「等 buffering 结束再查 PCM」 |
| 跳转后屏幕歌词比声音领先约 8 秒 | Go 从进程启动就计时，但缓冲期并没出声 → 新增 `buffering` 状态与 `syncPlayback`，等 ALSA `RUNNING` 才把计时基准落到 pos，前端显示「缓冲中…」 |
| gst-play 出错时退出码仍是 0 | 只看 `err==nil` 会把「音频设备被占用」误判成播完并自动切下一首 → `waitCmd` 同时检查 stderr 里的 `ERROR` 与真实存活时长 |
| 网易 CDN 回 206 却不回 `Accept-Ranges` | GStreamer 需要该头才愿意 seek → 本地流代理主动补 `Accept-Ranges: bytes`；上游忽略 Range 时本地跳过前缀并伪造 206 |

### 交付物与回退点

`dist/akucenter-m21-r3-armv7l.tar.gz`、`dist/akucenter-m21-r3-testkit.tar.gz` /
`akucenter-m21-r3-testkit.run`、`deploy/snapshots/M21-r3-baseline/`；
M21-r2 原包与快照保留可回退，设备侧安装前自动备份 + `rollback.sh` 一键回滚。

## M21-r4：跨端状态同步 / 播放列表（2026-11-12）

### 需求与根因

用户反馈：「电脑端点了歌单选了歌曲，手机上只能显示在放的音乐，不能整个状态同步过去」，
并且「选了一个歌单整列播放之后，想再从播放列表里选音乐，再加个播放列表」。

根因是**状态分层不对**：M21-r3 只有 `State`（播放中 / 队列 / 歌词 / 计时）与
`music_library.json`（最近 / 收藏）落在设备端；而「当前模式、平台、关键词、选中的榜单或歌单、
结果列表、页码、滚动位置」全都是 `music.js` 里的浏览器局部变量。
所以手机打开控制台只能从 `/api/music/status` 看到「在放什么」，看不到电脑上打开的那张歌单。

### 做法：设备端共享 UI 快照 + rev 轮询

| 层 | 内容 |
|---|---|
| `internal/music/ui.go` | `music_ui.json` 持久化 `UIState`（模式 / 平台 / 关键词 / 榜单 / 歌单 / 分类 / 结果列表 / 标题 / 翻页上下文 / 滚动位置 / 音质 / 歌词展开），带自增 `rev`、`by`（最后修改的客户端）与 `updated_at` |
| `GET /api/music/ui?rev=N&client=X` | `rev` 没变只回几十字节的 `{changed:false, rev, lib_rev}`；变了才回完整快照，并带 `by` 让提交方跳过自己的回显 |
| `POST /api/music/ui` | 控制端每次交互（debounce 250ms、内容相同不提交）把整份快照推上去；Go 用白名单收敛模式、列表截断（结果 300 条 / 清单 100 条）、剥掉会过期的 `url` 与大段 `lyric` 后原子落盘 |
| `music.js` | 每个标签页一个 `sessionStorage` 客户端 ID；1 秒轮询，发现别的端改过就 `applyUI()` 整体复现（直接用快照里的列表渲染，不重新请求上游），期间抑制回写避免两端打乒乓；`browse_ref` 记录榜单 / 歌单 ID，另一端的「加载更多」能接着翻页 |
| 列表联动 | `Library` 加 `lib_rev`，收藏 / 最近播放一变，其它端自动刷新 ♥ 状态与列表内容 |

快照与队列一样属于用户数据：安装脚本只覆盖程序与配置，不删 `music_ui.json` / `music_library.json`，
刷新页面、重启设备、覆盖升级都保留。

### 播放列表

| 项 | 实现 |
|---|---|
| 数据来源 | 设备端 `State.Queue` / `State.Index`（一直通过 `/api/music/status` 下发），不另存一份浏览器队列 |
| 界面 | 新增第六种浏览方式「播放列表」：序号、正在播放那首高亮 + 「正在播放」标记、每行可点播 / 收藏 / 移除，顶部「从头播放」「清空队列」 |
| `POST /api/music/queue` | `remove` 删指定曲目并修正 `index`（正在播放那首不允许删）；`clear` 停止播放、清空队列并让屏幕回时钟页 |
| `POST /api/music/advance` | 设备端原子领取 `auto_next`：多个控制端每秒轮询时只有第一个拿到 `ok:true`，避免播完时把下一首重复推送两次 |
| 取链竞态 | `startIndex()` 先固定 `queue` 快照再异步取链，避免 1 秒轮询在解析期间用旧队列覆盖本次要提交的队列 |

各控制端的上一首 / 下一首现在都以设备端 `queue` / `index` 为准，暂停、进度拖动、歌词同步沿用 r3。

### 改动文件

| 文件 | 内容 |
|---|---|
| `internal/music/ui.go`（新增） | `UIStore`、`cleanUI` 清洗、`Player.EditQueue`、`Player.ClaimAutoNext`、4 个 HTTP 路由 |
| `internal/music/ui_r4_test.go`（新增） | 快照清洗 / rev 重启续号 / 队列编辑 / 原子领取的回归单测 |
| `internal/music/music.go`、`library.go` | 挂 `ui`、注册 r4 路由；`Library.rev` 与 `lib_rev` 响应字段 |
| `internal/webserver/assets/music.js` | 跨端同步（collectUI / saveUI / fetchUI / applyUI / rebuildLoader）、播放列表模式、队列从 status 同步、原子领取、取链竞态修复 |
| `internal/webserver/assets/index.html` | 六种模式按钮换行、关于这一版 / 角标 / 页脚 M21-r4 |
| 版本 / 打包 / 测试包 / 两份 README / 快照 | `M21-20261112-r4` / `akucenter-m21-r4-*` / 部署自检新增 5 项 r4 |

### 真机验收（192.168.0.108）

`bash deploy/onekey.sh 192.168.0.108` 覆盖升级，包内 64 文件 SHA256 校验通过，
部署自检新增 5 项 r4 全绿；`akucenter` MD5 `60d0a1f938c409f32cf59b258395f5d2`，日志无 fatal / panic。
Go 单测 3 项 + 接口 / 播放列表 42 项 + 真实双标签浏览器 14 项 + 原子领取 11 项，
共 **70 项全绿**。

| 项 | 实测 |
|---|---|
| 新端继承 | 全新 Chrome profile 打开 `#music`，DOM 里直接出现设备端快照的歌单标题「跨端验收 · 手机端应看到这一行」、歌曲「同步验证歌曲XYZ」与展开的歌单面板 |
| 双端跟随 | A 点「播放列表」→ B 在 1 秒轮询内变 `queue`、标题同步；B 点「歌单」→ A 变 `playlist` 且歌单面板展开 |
| 第三方变更 | 另一客户端提交「通勤歌单」→ A / B 两端都渲染出「跨端歌曲甲 / 乙」；稳定 2 秒后 `rev` 停在 16 不再自增（无同步乒乓），`by` 仍是第三方 |
| 快照清洗 | 非法 mode 收敛为 search、306 条结果截断到 300、`url` / `lyric` 被剥离、`added_at` 保留；同 rev 只回 `{changed:false}`；重启后 rev=3 与 queue 模式不变，`music_ui.json` 已落盘 |
| 列表联动 | 收藏 add / remove 后 `lib_rev` 0→1，`keys` 与 `/api/music/ui` 同步；升级前后 `music_library.json` 内容不变 |
| 播放列表 | 整列推送 → 队列 3 首 `index=0`，PCM `RUNNING`、43 行歌词、`page=music`；`remove` 末尾剩 2 首、正在播放那首拒绝移除；列表点第二首后 `index=1` 且队列不变；`clear` 后 queue=0 / `playing=false` / `page=clock` / 无 gst 残留 |
| 原子领取 | 2 秒短音频播完后 6 个控制端并发 `advance`，只有 1 个 `ok=true`（`index=1`），`auto_next` 随即清除；真机上另一在线控制端也会抢先领取，同样不会重复切歌 |
| 界面实拍 | `_debug/m21r4-music-web.png`：六种模式、播放列表 3 首、当前曲目高亮 + 正在播放、逐行播放 / 收藏 / 移除、清空队列 / 从头播放，无重叠错位 |

### 踩坑与修正

| 现象 | 根因 / 修正 |
|---|---|
| 手机只看到「在放什么」，看不到电脑端打开的歌单 | 浏览状态全在浏览器局部变量里 → 设备端共享 `music_ui.json` 快照 + rev 轮询，前端整体 apply |
| 两端同步可能来回打乒乓 | `applyUI` 里设置 `details.open` 会异步派发 `toggle`、恢复 `scrollTop` 会派发 `scroll` → 应用态抑制回写 + 800ms 事件忽略窗口；补数据的加载函数带 `quiet` 参数 |
| 点「播放整列」后偶发把上一份队列推给设备 | 取链要几秒，期间 1 秒轮询会用设备端旧队列覆盖本地 `queue` → `startIndex` 先固定 `submitted` 快照，解析期间 `syncQueue` 不覆盖 |
| 多个控制端同时轮询 `auto_next` 会重复切下一首 | 每端各自 `startIndex(index+1)` → 设备端 `ClaimAutoNext` 原子清标志，只有第一个拿到 `ok=true` |
| 验收脚本短音频 404、临时 HTTP 返回 000 | 通过 SSH 传 heredoc 时结束符没闭合导致 WAV 没生成 → 改成单行 `python3 -c`；`pkill -f` 会匹配到 SSH 自身的命令行，改用 PID 文件 / `fuser` |
| 原子领取首轮「auto_next 没出现」 | 真机上还有其它在线控制端（192.168.0.107）按设计抢先领取 → 验收改为 200ms 轮询 + 「并发最多一个成功」，第二轮成功抢到并验证 `index=1` |

### 交付物与回退点

`dist/akucenter-m21-r4-armv7l.tar.gz`、`dist/akucenter-m21-r4-testkit.tar.gz` /
`akucenter-m21-r4-testkit.run`、`deploy/snapshots/M21-r4-baseline/`；
M21-r3 原包与快照保留可回退，设备侧安装前自动备份 + `rollback.sh` 一键回滚。
`music_ui.json` 与 `music_library.json` 都是用户数据，覆盖升级不删除。

## M21-r5：合并电台 / 音乐播放器 + 歌词显隐（2026-11-13）

### 需求

> 把电台的播放器和音乐的播放器合并了；歌词也放在上面，不放音乐的时候隐藏，放音乐才显示出来；减号藏起来、加号打开。

### 根因 / 现状

- 电台播放器在左列全局「Now Playing」卡片，音乐播放器藏在右列「音乐」tab 内（`musNowName` / `musPrevBtn` … / `musSeek` / `musLyricsBox`），两套控件分散，切到别的 tab 就看不到音乐在放什么。
- 歌词是音乐 tab 内的 `<details>`，无论是否播放都占着位置；折叠用的是普通 `+ / −` 文本箭头，不够直观。

### 做法

1. **一张卡片**：新建 `#playerCard`，把音乐播放控件整块从 `tab-music` 搬到左列，**所有 DOM id 原样保留**（`music.js` 只需改一行滚动判断），电台控件并入同一张卡片。
2. **按播放源切换**：内联脚本 `syncUnifiedPlayer()` 每秒读 `/api/music/status`，`playing=true` 显示音乐组（上一首 / 暂停 / 停止 / 下一首 + 可拖动进度条），否则显示电台组（上一台 / 播放 / 停止 / 下一台）；`playerSource` / `playerBadge` 同步文案。喇叭仲裁保证同一时刻只有一个占用者。
3. **歌词置顶 + 显隐**：`<details id="musLyricsBox" hidden open>` 放到卡片最上方，`syncUnifiedPlayer()` 用 `hidden = !playing` 控制——不放音乐整块隐藏，放音乐才出现。
4. **− / + 折叠**：复用 `<details>` 原生展开语义，把 `summary::after` 改成圆形按钮：展开显示「−」（点它藏起来）、收起显示「+」（点它打开）；`open` 状态继续由 r4 的 `music_ui.json` 快照（`lyrics_open`）跨端同步。
5. **窄屏兜底**：手机单列布局里播放器在页面上方，音乐 tab 头部加「↑ 播放器」按钮，`scrollIntoView` + 一次高亮动画回到播放器。

### 改动文件

| 文件 | 改动 |
|---|---|
| `internal/webserver/assets/index.html` | 统一播放器卡片、歌词显隐与 −/+ 圆形按钮 CSS、`syncUnifiedPlayer()`、`musGotoPlayer`、版本角标 / footer / 版本说明 |
| `internal/webserver/assets/music.js` | `renderLyrics` 的 `scrollIntoView` 增加 `!hidden` 判断，隐藏时不触发滚动 |
| `deploy/bundle/install.sh` | 新增 4 项 r5 自检（统一播放器、歌词显隐、跳转按钮、控件全局唯一） |
| `deploy/bundle/VERSION`、打包脚本、文档 | 版本同步到 `M21-20261112-r5` |

### 真机验收（192.168.0.108，2026-11-13）

部署自检新增 4 项 r5 全绿（统一播放器卡片、歌词显隐与 −/+、跳转按钮、播放控件全局唯一），
Go 单测 `internal/music/` 通过；真实 Chrome 桌面 + 430×932 窄屏 CDP 验收 **40 项全绿**：

| 场景 | 结果 |
|---|---|
| 未播放 | `#musLyricsBox.hidden=true` / `display:none`；电台组显示、音乐组隐藏；`#musSeek` 全页仅 1 个 |
| 播放音乐 | 缓冲结束后 PCM `RUNNING`、`page=music`、43 行歌词；歌词出现、音乐控件显示、电台组收起、徽标「播放中」 |
| − / + | 展开显示圆形「−」→ 点击 `open=false` 变「+」→ 再点回「−」；第三方提交 UI 快照后本端跟随收起 / 展开 |
| 停止 | 歌词重新整块隐藏、回到电台控件组、徽标复位、`page=clock` |
| 电台播放 | 台名 / 状态 1 秒内更新，播放器保持电台组、歌词仍隐藏、来源文案「电台 · 播放中」 |
| 窄屏 430×932 | 无横向溢出（`scrollWidth=430`），点「↑ 播放器」后卡片回到视口内（`top=251`） |
| 数据保留 | 覆盖升级前后 `music_ui.json` / `music_library.json` 均在，主程序 MD5 `a733f2c963661a12b4c2dabd70d5cd8f` |
| 界面实拍 | `_debug/m21r5-unified-player.png`（桌面：歌词置顶 + 圆形 − + 音乐控件 + 进度条）、`_debug/m21r5-unified-player-mobile.png`（窄屏） |

### 踩坑与修正

| 现象 | 根因 / 修正 |
|---|---|
| 电台播放后状态栏仍显示「已停止」 | `fmStatus` 还是 3 秒轮询，统一播放器最多慢 3 秒 → 改成 1 秒，与音乐状态同节奏；验收等待放宽到 3.2 秒 |
| 歌词隐藏时仍可能触发 `scrollIntoView` | `music.js` 的 `renderLyrics` 只判断 `details.open` → 补 `!hidden` 判断 |
| 带 `hidden` 的 `.transport` 仍被显示 | 类选择器 `display:flex` 优先级高于 `[hidden]` 的 UA 样式 → 四个可切换分组显式 `[hidden]{display:none!important}` |
| 改 HTML 后 testkit 三架构 ELF 未同步 | `go:embed assets/*` 把页面编进每个 ELF → 本次用 `--rebuild` 重编 arm / amd64 / arm64 |

### 交付物与回退点

`dist/akucenter-m21-r5-armv7l.tar.gz`、`dist/akucenter-m21-r5-testkit.tar.gz` /
`akucenter-m21-r5-testkit.run`、`deploy/snapshots/M21-r5-baseline/`；
M21-r4 原包与快照保留可回退，设备侧安装前自动备份 + `rollback.sh` 一键回滚。
`music_ui.json` 与 `music_library.json` 是用户数据，覆盖升级不删除。

## M21-r6：机身按键控制音乐（2026-11-22）

### 需求与实现

放音乐时：头顶电源键 = **暂停 / 继续**；音量 + 单击 **音量 +1**、双击 **下一曲**；
音量 − 单击 **音量 −1**、双击 **上一曲**，到头循环。停止播放后按键自动恢复原来的机器人手势与系统音量行为。

| 层 | 改动 |
|---|---|
| `internal/input/keys.go` | `Manager` 注入 `isMusic`；音乐播放时走 `musicActionFor`（电源键所有手势归一为 `music_toggle`，避免连按跳回机器人互动 / UAC）；`State()` 新增 `music_mode` / `music_mapping`；音量键非机器人页的「交还系统」条件在音乐模式下不成立 |
| `internal/input/keys_linux.go` | `wantGrab()` 在音乐播放时也 `EVIOCGRAB` 音量键——否则 `aku_volum` 会先改一档音量，双击切歌就不可能「只切歌」 |
| `internal/music/net.go` | 把 `handleResolve` 的兜底取链提成 `resolveFallback` / `ResolveFallback`，浏览器 `/api/music/resolve` 与机身按键切歌共用同一份实现 |
| `internal/music/music.go` | 新增 `Player.Skip(delta)` 与纯函数 `skipIndex`：从设备端队列取目标曲、按需兜底取链、解析结果写回队列副本、走原有 `Guard` / `Play` 链路；`skipMu` 串行化连按 |
| `cmd/akucenter/main.go` | 新增 `music_toggle` / `music_next` / `music_prev` / `music_volup` / `music_voldown` 回调，注入 `SetMusicAware(func() bool { return mp.State().Playing })`；暂停态 `Playing` 仍为 true，所以电源键可恢复 |
| `internal/webserver/assets/index.html` | 「物理按键」面板并列展示普通 / 放音乐时两套映射，补电源双击、音量−双击模拟按钮；版本角标 / footer 更新 |

### 单测（本地）

| 项 | 结果 |
|---|---|
| `TestMusicActionFor` | 音乐模式 5 种映射 + 4 种该静默的手势（三连 / 长按不再触发互动） |
| `TestMusicModeEmit` | `Simulate` 五种动作回填正确；退出音乐模式后音量键恢复 `skipped` |
| `TestSkipIndex` | 循环、单曲、空队列、未开播取首尾共 10 例 |

### 真机验收（192.168.0.108）

部署自检新增 2 项 r6 全绿（`机身按键音乐模式映射已就绪` / `控制台已展示放音乐时的按键映射与模拟按钮`），
全链路验收 **40/40 全绿**，控制台「伙伴 → 物理按键」两套映射表与模拟按钮渲染正常无错位。

| 场景 | 实测结果 |
|---|---|
| 未播放 | `music_mode=false`；触发电源键仍走原来的三态轮转 |
| 播放 3 首队列 | `music_mode=true`、`page=music`、PCM `RUNNING`、歌词 55 行 |
| 音量 + 单击 | 动作码 `music_volup`，ALSA 音量 36 → 37 |
| 音量 − 单击 | 动作码 `music_voldown`，音量 37 → 36 |
| 头顶电源键 | `music_toggle`：暂停后 `paused=true` 且计时冻结在 2.37s；再按（含双击）恢复推进 |
| 音量 + 双击 | `music_next`：队列 0 → 1，当前曲切为《晴天》，重新拉流后 PCM `RUNNING`、歌词重载 |
| 音量 − 双击 | `music_prev`：1 → 0；在第一首再按循环到末首（index=2） |
| 停止 | 回 `clock`、`music_mode=false`、无 gst 残留进程 |
| 覆盖升级 | `music_ui.json` / `music_library.json` 原样保留 |

设备端按键切歌复用 `/api/music/resolve` 的兜底实现，**浏览器不在线也能切歌**；取链结果写回设备队列，来回切不重复请求上游。

## M21-r7：十段 EQ 与音乐律动（2026-11-23）

### 需求与实现

内置常规 EQ 预设 + 自定义 EQ；播放界面增加由真实音频驱动的音乐律动。

| 层 | 改动 |
|---|---|
| `deploy/native/akuplayer.c` | 新增 14KB 的 GStreamer 辅助程序。`gst-play-1.0` 的 `--audiosink` 只接受元素名、无法插入 `audio-filter`，所以用 `playbin` + `audio-filter` 串接 `equalizer-10bands` 和 `spectrum`。支持 `--start-position` 等价的 seek（_state_changed → gst_element_seek_simple_）；每 80ms 把 16 段幅度写入共享文件；每 400ms 检查 `eq.txt` 内容变化热重载十段增益 |
| `internal/music/eq.go` | `EQStore` 持久化 `eq.json`（preset + custom），生成 `eq.txt` 给辅助程序读；10 套内置预设；`GET/POST /api/music/eq`，拖动滑块自动切「自定义」 |
| `internal/music/music.go` | 播放器优先启动 `bin/akuplayer`，不存在时降级 `gst-play-1.0`；新增 `Spectrum()` 读共享文件并用序号判新鲜度（>1.5s 无更新即归零）；`GET /api/music/spectrum` |
| `internal/render/music.go` | 状态胶囊上半部（x=18..98, y=48..57）画 16 根彩色律动柱，与状态文字和时长胶囊不重叠；暂停/停止时整排消失 |
| `cmd/akucenter/main.go` | 新增 `setMusicFrame()`，播放中每帧附带实时频谱 |
| `index.html` | 播放器卡片增加 16 柱律动条与可折叠「均衡器 EQ」面板（预设下拉 + 10 段滑块 + 恢复平坦）；版本角标/footer/说明更新 |

十段中心频率：**29 / 59 / 119 / 237 / 474 / 947 / 1889 / 3770 / 7523 / 15011 Hz**，范围 -24 ~ +12 dB。
内置预设：平坦、流行、摇滚、爵士、古典、人声、电子、重低音、高音增强、夜间。

### 本地验证

原型在真机上逐步验证：440Hz 测试音的频谱能量落在 237Hz / 474Hz 两档；真实网易流 seek 到 30 秒后 PCM `RUNNING` 且频谱序号持续增长；播放中改写 `eq.txt` 后无重启、无报错。

<!-- ACCEPTANCE R7 -->


## M21-r8：内置音源仓库 + 星海 v2.3.19（2026-11-23）

用户提供了 ikun LX 音源仓库（`39.100.76.89:28080` 的 V260817 集合，23 个脚本）和新星海地址
（`xinghai-music-sourcev2.3.19.js`）。r8 把仓库整理成可一键导入的清单，并补齐浏览器音源宿主。

| 文件 | 说明 |
| --- | --- |
| `internal/music/repo.go` | 内置 20 条仓库音源清单（推荐 6 + 其他 14）；`GET /api/music/sources/repo` 返回清单并标记已导入；`POST /api/music/sources/import-repo` 批量导入（可指定 urls，缺省导入未导入的全部）。野花 / 野草在源站已损坏（PK zip 头），未收录 |
| `internal/music/music.go` | 默认源升级到星海 v2.3.19；新增 `LegacySourceURLs` 识别老 v2.3.18 地址，升级不重复导入 |
| `internal/music/sources.go` | 放宽静态校验：接受 `globalThis["lx"]` / 裸 lx 解构等混淆写法（实测 20/23 可注册 handler），同时挡住 zip / HTML |
| `internal/webserver/assets/music.js` | 宿主补齐 `utils.crypto.md5` / `aesEncrypt`（AES-128 ECB/CBC，经 NIST 向量验证）与 `utils.buffer` 的 hex 编解码；音源管理区新增仓库面板（加载清单 / 单个导入 / 批量导入） |
| `internal/render/music.go` | 播放页律动改为横向 1px 半透明细线、彩色渐变、从 y=118 绿线向上最高 20px（r8 顺带的视觉调整） |

浏览器实测：当前宿主可直接加载 20/23 个仓库脚本（含混淆写法），墨澜 / 星澜等聚合源依赖的 MD5 / AES 已补齐。默认仍只启用星海，避免同时启用过多拖慢加载。

<!-- ACCEPTANCE R8 -->


## M21-r9：音质优化——浮点 EQ + 防削波 headroom（2026-11-24）

用户反馈音质欠妥。探测确认根因：高增益 EQ 预设（重低音等）满幅信号削波率高达 72.3%，
且 EQ 跑在 S16LE 整数量化精度、alsasink buffer 偏小。r9 在音频辅助程序里完成优化，
Go / Web 零改动。

| 项目 | r7 旧链路 | r9 新链路 |
| --- | --- | --- |
| EQ 精度 | S16LE 整数处理，量化损失 | F32LE 浮点处理（audioconvert 前后转换），消除整数量化误差 |
| 削波防护 | 无，boost 直接顶死 0dBFS | EQ 前 `volume` 动态 headroom：衰减量 = 最大正增益 + 1.5dB 余量，平坦预设不衰减 |
| 满幅 bass 实测 | 峰值 32768 / 削波 72.3% | 峰值 24086 / 削波 0%（RMS 从 29636→16511，去掉的是削波失真假象） |
| 下混 | 整数域立体声→单声道 | F32LE 浮点域下混，减少相位抵消导致的发闷 |
| ALSA buffer | 默认较小，低端 ARM 易 underrun | buffer-time 200ms / latency 20ms，减少卡顿 |

headroom 公式经粉红噪声 + 满幅正弦双重校准：只按「覆盖该频点的最大正增益」计算，
而非所有正段求和，比保守求和少损失 5~8dB 音量，响度更自然。EQ 热重载时 headroom
同步更新，控制端切预设 / 拖滑块实时生效。

改动文件：`deploy/native/akuplayer.c`（含 `calc_headroom()`）、`deploy/bundle/bin/akuplayer`
（设备端 gcc 重新编译的 ARM 二进制）。旧二进制备份为设备端 `akuplayer.r7.bak`，可回退。

<!-- ACCEPTANCE R9 -->


## M21-r10：并发抢跑择优 + 真实码率探测 + 下一曲预解析（2026-11-24）

用户反馈切歌停顿、21 个音源没有并行利用。r10 把「串行兜底、第一个能用就用」改成
「全部并发、首个达标即播、并列探测真实码率择优」，并新增下一曲预解析缓存消除切歌停顿。

| 文件 | 说明 |
| --- | --- |
| `internal/webserver/assets/music.js` | 重写 `resolveSong`：`raceResolve` 全部已启用音源并发取链（`Promise` 同时发起），首个达到目标档位的候选即用；250ms 收集同批高档位候选；`probeBest` 对档位并列者按真实码率/位深择优；`callSource`/`enrichWinner` 保持 musicUrl→lyric→pic 串行（星海歌词取链阶段缓存的正确性要求）；`prefetchAhead` 后台预解析接下来 2 首并缓存 8 分钟，切歌命中即播；音源/音质变更时清缓存 |
| `internal/music/probe.go` | 新增 `POST /api/music/probe`：并发对 ≤24 个 URL 发 Range 请求读前 128KB，解析 MP3 帧头 / FLAC STREAMINFO 得真实码率、位深、采样率、声道；单请求 6s 超时；含单测 |
| `internal/music/net.go` | 注册 `/api/music/probe` 路由 |
| `internal/webserver/assets/index.html` | 解析策略提示条、版本角标 r10 |

**音质判定**：档位（无损>320k>192k>128k）优先；档位并列时用 Go 探测的真实码率二次择优
（无损按位深→采样率，有损按码率）。**起播策略**：首个达标即播，不让慢音源拖累首曲。
**并发范围**：全部已启用音源。**切歌**：当前曲起播后后台预解析后 2 首，命中缓存零等待。

<!-- ACCEPTANCE R10 -->

## M21-r11：取链验活——修复音源返回 403 链接导致整体不能播放（2026-11-24）

**故障**：真机点播后 `播放启动失败（音频设备可能被占用或链接失效）`，日志 `[music] gst-play: ERROR: Forbidden`。
排查发现设备状态里的 `song.url` 是 `http://music.nxinxz.com/csy/wy.php?...`——该上游已改为
`{"code":403,"msg":"未授权客户端"}`，6~8 个音源仍依赖它。r10 的 `raceResolve` 只校验 URL
是否符合 `^https?://` 格式就算取链成功，这个 403 链接抢跑第一个「达标」就被选中，
内置兜底（Go 直连网易，实测 HTTP 206 可用）根本没机会接管，于是整首歌播不出来。

**修复**（仅 `internal/webserver/assets/music.js`，Go / C 零改动）：

| 函数 | 说明 |
| --- | --- |
| `probeCandidates(urls)` | 复用 r10 的 `POST /api/music/probe` 对候选 URL 做**可用性校验**（Range 读前 128KB 解析音频帧头），403/JSON/失效链接一律 `ok:false` |
| `probeScore(it)` | 对探测结果打分：无损 > 位深/采样率 > 码率，坏链 -1 |
| `raceResolve` | 胜出后先 probe 候选：只从 `ok:true` 里选；top 档位全坏则探其余候选；仍全坏返回 `null`，让上层 `resolveSong` 走内置兜底。探测结果就地复用打分，不重复请求 |

**效果**：坏链被验活阶段拦截并自动切换到可用音源或内置兜底，不再出现「解析成功但播放报 Forbidden」。
消息提示带「已验活 / N 源验活择优」，便于确认走了新逻辑。install.sh 增加 r11 自检项。

<!-- ACCEPTANCE R11 -->

## M21-r12：歌词跨源兜底——修复部分平台歌曲没歌词（2026-11-24）

**故障**：用户反馈"有些歌歌词没有了"。排查发现 Go 歌词兜底接口 `/api/music/lyric`
依赖的公开聚合 API（`music-api.gdstudio.xyz`）当前**只还支持 netease**：
- 酷狗 / 酷我 / QQ / 咪咕等平台返回 `{"detail":"Value of source is not supported."}`
- 聚合接口偶发返回 503 HTML 错误页（同一个网易 ID 时好时坏）
- 旧 `handleLyric` 不校验内容，把这些错误响应当歌词 `ok:true` 回包 → 屏幕歌词为空

**修复**：
| 文件 | 说明 |
| --- | --- |
| `internal/music/net.go` | 新增 `lyricLooksValid()`（必须含 LRC 时间戳行 `[mm:ss.xx]`，过滤 HTML/JSON 错误页）；`handleLyric` 接收 name/singer，非网易平台或原平台取不到合法歌词时，按「歌名+首位歌手」在网易检索同名曲目取歌词；`gdLyric` 同步加校验 |
| `internal/webserver/assets/music.js` | `fallbackLyric` 传 name/singer 给 Go；新增 `looksLikeLRC()` 前端校验；`enrichWinner` 对音源返回的歌词也做校验，非法则落到 Go 兜底 |
| `internal/music/lyric_r12_test.go` | 单测：标准 LRC / 503 HTML / JSON 报错 / 只有元数据 等 10 例 |

**效果**：网易歌词保持原样；酷狗/酷我/QQ 等平台按歌名跨源取网易同名歌词；上游错误页一律过滤，
取不到时返回 `ok:false`（前端显示"暂无歌词"而非空白）。install.sh 增加 r12 自检项。

<!-- ACCEPTANCE R12 -->

## M21-r13：播放流畅度优化（内存盘缓存 + file:// 播放 + URL 过期自愈）

公网设备（单核 ARMv7 / 494MB）长时间运行后 load 3.2+、放歌无声。真机分层定位结论：

- **表层**：日志 `gst-play: Not Found / Could not determine type of stream` —— 网易 CDN 链接带时效（约 20 分钟），
  取链验活到真正开播/拖动之间有窗口期，链接会过期。
- **根因**：线程级采样发现 GStreamer `queue2-0:src` 常驻 R 状态、wchan=0，占 **45~50% CPU 忙轮询**。
  对照实验锁定触发条件：读本地 HTTP 流代理时 45%，读本地文件（file://）时 queue2≈0，读网易直连 HTTP/2 时 8%。
  即 libsoup 在低速单核 + 回环 HTTP 上的调度缺陷，把单核吃满 → 音频缓冲欠载 → 启动失败/无声。
  （试过 playbin flags、curlhttpsrc、blocksize、节流代理、playbin3，均无法根治，故改架构。）

**方案（三层）**：

| 文件 | 改动 |
|---|---|
| `internal/music/cache.go`（新增） | 内存盘缓存管理器：播放前把整首歌下载到 `/dev/shm/aku-cache/`，预分配到 Content-Length 后边下边按 offset 写入；前 512KB 落盘即"就绪"（下载 ~1.7MB/s ≫ 320k 播放 40KB/s，播放永远领先，不会读空洞）；LRU 最多 4 首、TTL 10 分钟 |
| `internal/music/music.go` | `Play` 等待缓存就绪（≤9s）后用 `file://` 起播，失败自动回退 HTTP 代理；开播后后台预取下一首；`Seek` 保留缓存路径，拖动后仍 file:// 播放（原生支持 seek）；`launchLocked` 优先用 localPath |
| `internal/music/net.go` | `handleStream` 检测上游 404/403/410 时用保存的歌曲元数据走内置兜底重解析一次 URL 并重连（对控制端透明，串行+15s 节流+失败上限 3 次）；转发 buffer 32KB→128KB |
| `deploy/native/akuplayer.c` | 保留 r9 音质链路；回退 HTTP 源走 flags=50 + souphttpsrc blocksize=256KB（温和优化）；file:// 时这些设置不生效 |

**真机效果**：queue2 CPU 45% → **0**（换成解码线程 mpegaudioparse 24%）；整机 loadavg 3.9 → **2.0**（15 分钟均值降到 0.7）；
命中预取缓存时起播仅 0.78s；播放/拖动/频谱/歌词全部正常。两台设备均已部署，安装前备份可回退。

<!-- ACCEPTANCE R13 -->

## M22：歌单分页 / 上一首下一首 / 队列持久化（2026-11-26）

**现场三个问题**：① 随便点开一张歌单只加载 10 首，且没有「下一页」；
② 上一首 / 下一首点了没反应（或者半分钟后提示无法播放）；
③ 升级安装后「播放列表」变空。

**根因（真机实测）**：

| 现象 | 根因 |
|---|---|
| 歌单只 10 首 | 网易 `/api/playlist/detail` 对**用户歌单**收紧成只回前 10 条 `tracks`（`trackCount` 仍是真实总数），榜单不受影响。前端按 `total` 算页数，`total` 也是 10，所以第二页根本不存在 |
| 上一首 / 下一首无反应 | 控制端一次把 20 个音源全发出去取链（每个音源内部还会并发多个 API），单核 ARM 被压满近一分钟：音乐页开着不动就有 **10.65 次/秒** 的 `/api/music/fetch`。这期间点歌单 / 切歌的请求全在排队，内置兜底也跟着超时 |
| 升级后列表空了 | 播放队列只存在内存里，服务重启即丢；队列空了，上一首/下一首自然什么都不做 |

**改动**：

| 文件 | 改动 |
|---|---|
| `internal/music/chart.go` | 网易歌单改走 `v6/playlist/detail`：拿**全量** `trackIds`（真实总数），要哪一页就按 `trackIds` 切片走 `api/song/detail` 批量换元数据（一次 ≤100 个 ID）；榜单仍一次给全量 `tracks`，直接切片不发额外请求；v6 失败再退回旧接口 |
| `internal/music/queue_persist.go`（新增） | 队列 + 当前下标落到 `<Dir>/music_queue.json`（只存元数据，不存 URL / 歌词——链接有时效），后台协程合并写盘；启动时恢复列表但**不自动起播** |
| `internal/webserver/assets/music.js` | ① 多音源取链限并发 5 个（原来 20 个全发）；② 内置兜底与自定义音源**同时开跑**，兜底先回就只再给自定义 700ms 抢占窗口；③ 候选验活从 16 条收到 8 条（每条要读 128KB 音频头）；④ 预取深度 10 → 5（当前 + 后 3 + 回退 1），切歌时作废在跑的预取链；⑤ 起播成功后把解析结果留在地址池，「上一首」回去直接命中；⑥ 切歌请求未落地时以目标曲为基准，连点两下不会重复同一首；⑦ 队列为空 / 到头循环给提示；⑧ 缓存提示宽限 3s → 8s（单核取链本来就要 3~6 秒，提前退回旧歌看着像没反应） |
| `deploy/bundle/install.sh` | 自检新增「歌单全量分页」「取链限流」，版本号解析支持 `M22-xxx-rN` 前缀 |

**真机实测（192.168.0.108）**：

- 网易歌单 197 首 → 4 页，每页 50 条，翻页内容不重复；榜单 300 首 / 6 页正常；
- 音乐页空转请求 10.65 次/秒 → **0.08 次/秒**；
- 下一首 2.0~5.1 秒、上一首 6.7~14 秒出声（链接已预取时更快；主要耗时是设备整首下载缓存）；
- `systemctl restart akucenter` 后播放列表 50 首、当前下标原样恢复，上一首 / 下一首立即可用。

## M22-r9：重启后自动连回蓝牙音箱；本机不再当蓝牙音箱（2026-11-27）

**现场两件事**：① 机器重启后不去连别的蓝牙音箱了，得手动点一下；② 本机作为「蓝牙音箱」接收手机推歌一卡一卡，干脆不要这个能力。

**根因**：

| 现象 | 根因 |
|---|---|
| 重启后不连音箱 | `WatchBT` 把「掉线两次 → 退回本机」写进了 `bt_output.json`（`mode` 改成 `local`）。这是**用户意图**，一旦被自动改写，之后每次启动 `ApplySavedOutput` / `WatchBT` 都按本机模式走，`if cfg.Mode != "bt" { continue }` 直接跳过，音箱永远不会再被连 |
| 开机不连（另一种情况） | 音箱通常比本机起得晚，只有 `WatchBT` 的 20 秒 tick 会尝试，第一次失败后又落进上面的坑 |
| 当音箱一卡一卡 | `bluealsad -p a2dp-sink` + `bluealsa-aplay` 把手机推来的 SBC 流转发到机身喇叭，单核 A8 上一丢包就 underrun；手机还会长期占着 adapter |
| 调音量在蓝牙下明显迟钝 | `useDBus()` 用 `sync.Once` 把首次探测结果钉死。开机时 akucenter 常比 bluealsad 早几秒起来，探测必然失败，于是整机之后都退回 `busctl`（每次 fork 100~290ms） |

**改动**：

| 文件 | 改动 |
|---|---|
| `internal/music/output.go` | 新增 `ensureBTOutput()`：把「此刻该用哪个声卡」对齐一次。断连 → 退回本机出声但**绝不写** `bt_output.json`；连上 → 切回蓝牙并按进度重播。`WatchBT` 改成每 20 秒调用它，`retry` 常开（音箱关着就一直试，失败日志按分钟节流）。新增 `AutoReconnect()`：开机头 2 分钟每 8 秒试一次，之后交给 `WatchBT` 的 20 秒节奏。`outputStatus.Active` 现在还要 `asound.conf` 真指向该音箱，不再出现「写着声音走音箱、实际喇叭在响」 |
| `internal/music/btbus.go` | `useDBus()` 失败不再永久记住，最多每 20 秒重探一次，bluealsad 一就绪自动切回 D-Bus（属性读写 1~3ms） |
| `deploy/bundle/bluealsad.service` | `-p a2dp-source`（去掉 `-p a2dp-sink`），Description 改「A2DP source only」 |
| `deploy/bundle/install.sh` | 蓝牙步骤重写：单元含 `a2dp-sink` 就整份换模板（留 `.bak-sink`）；删掉旧的 `zz-a2dp-source.conf`，写 `zz-source-only.conf` 把 `ExecStart` 钉死；目录里其他带 sink 的 drop-in 一律改名留档；`bluealsad-aplay` 停用 + 禁自启；安装末尾自检「生效参数无 a2dp-sink」「aplay 未运行」 |
| `internal/control/control.go`、`extras/aku-boot-hw.sh` | 蓝牙整链从 5 个单元减到 4 个，去掉 `bluealsad-aplay`：本机只当播放源，那个转发进程没事可做 |
| `assets/index.html` | 蓝牙页文案：掉线先退回本机、选择保留、8 秒 / 20 秒自动重连；整链开关说明从 5 个服务改 4 个 |

**真机实测（192.168.0.108）**：

- `systemctl show bluealsad -p ExecStart` → `-S -p a2dp-source -c SBC --codec=-AAC`，无 sink；`bluealsad-aplay` 已 disabled 且未运行；
- 把 `bt_output.json` 写成 `mode=bt`（TaiQ-176）后重启服务：日志 `开机时音箱 TaiQ-176 未连接：先用本机喇叭，后台每 8 秒重连`，随后 `重连 TaiQ-176 未成功…稍后继续`（音箱当时没开），**配置文件仍是 `mode=bt`**——旧版本这时候已经变成 `local` 了；
- `/api/audio/output` 返回 `mode=bt, active:false`，页面显示「等待 TaiQ-176 连接」；音箱一上电，下一次重试就会连上并自动切回蓝牙出声；
- 蓝牙下音量日志不再出现「D-Bus 不可用，音量校准退回轮询」。

**注意**：升级不会把已经被写坏的 `bt_output.json` 自动改回蓝牙（安装脚本不知道用户想连哪台）。如果某台机器之前也踩过这个坑，页面「蓝牙 → 用作输出」点一次即可，之后重启都会自己连。

## M22-r11：音乐播放界面改成「唱片大卡」（2026-11-27）

用户给了一张参考图：左边转动的黑胶碟片，中间「正在播放」+ 大歌名 + 时间在两端、可拖动的进度条 + 四个圆形按钮，右边是压暗的制作信息和滚动的歌词。原来音乐控件挤在 400px 左栏的小卡片里，歌名 17px、按钮是四个文字方块，歌词还折叠在卡片最上面，跟参考图差得远。

**改动**：

| 文件 | 改动 |
|---|---|
| `internal/webserver/assets/index.html` | 新增横跨两列（`grid-column:1/-1`）的「正在播放」大卡 `#musHero`：132→148px 黑胶碟片（`conic-gradient` 纹路 + 封面 + 中心孔 + 蓝色光晕）、`正在播放 / 缓存中 / 已暂停` 状态 chip、右侧「蓝牙 · TaiQ-176 / 本机喇叭」出声角标、26px 大歌名、时长分居两端的 3px 进度条、四个圆形按钮（上一首 / 播放暂停 / 下一首 / 停止，中间那颗 52px 亮蓝发光）。左栏旧卡片只留「电台 + 均衡器」。窄屏两列、手机单列自动回流 |
| `internal/webserver/assets/index.html` | 频谱行改成只有真拿到数据才展开（`data-live="1"`），否则不再留一条空线；`↑ 播放器` 按钮改为滚动到当前真正在用的那张卡；首帧先拉一次 `/api/music/status`，刷新页面时已在放歌就能立刻出大卡 |
| `internal/webserver/assets/music.js` | 歌词高亮从内联 `style` 改成 `class="on"`（暗底需要不同的字重/发光）；开头的「作词 / 作曲 / 编曲 / 制作人…」抽出来单独压暗显示，歌词正文只剩能跟着唱的部分；滚动改 `box.scrollTop`，不再 `scrollIntoView` 把整页顶走；暂停按钮从文字改为 `data-paused` 控制的图标状态 |
| `internal/music/cover.go`（新） | `GET /api/music/cover?source=&id=&pic=`：网易只回 `picId`（一串数字）不能直接当图片地址，这里用 `api/v3/song/detail` 的 `al.picUrl` 换出真封面再 **302 到 CDN**——图片字节走浏览器直连，不占单核设备带宽；结果按 `source|id` 缓存 6 小时；非网易（QQ / 酷狗）本来就是 URL，直接透传，拿不到就 404 让前端回落 |
| `internal/music/music.go` | 注册 `/api/music/cover` |

**行为约定**：大卡只在 `active || playing`（音乐会话还在）时出现，播完等下一首缓存时不会闪回电台；点「停止」后整卡收起，左栏回到电台卡片 + 均衡器。

**顺带修好歌词空白**：`/api/music/lyric` 原来只走聚合接口 `music-api.gdstudio.xyz`，实测该站整站 503，网易歌曲也一起没歌词——大卡右侧直接空掉。现在先直连网易 `api/song/lyric`（设备本来就能连云音乐），聚合接口降为备份，实测《富士山下》59 行歌词立刻回来。

**本机预览**（Windows，不需要真机）：

```
akucenter -addr :8099 -fb "" -mock \
  -font-cn deploy/bundle/fonts/HarmonyOS_Sans_SC_Regular.ttf \
  -font-digital deploy/bundle/fonts/wwDigital.ttf -icons deploy/bundle/icons
```

配合 `_debug/np_preview.js`（CDP 注入伪状态）可对 1360 / 760 / 420 三种宽度截图核对版式；`_debug/r11_check.js` / `r11_pause.js` / `r11_lyrics.js` 是真机上「起播 → 暂停 → 继续 → 停止 + 歌词高亮」的验收脚本。

**真机实测（192.168.0.108，M22-r11）**：

- 队列里点《富士山下》：起播 6~8 秒后大卡出现，歌名 26px、专辑/音质一行、封面经 `302 → p1.music.126.net` 正常显示、碟片随播放旋转；
- `00:34 / 04:18` 时第 4 句「连调了职也不怕 怎么始终牵挂」白色高亮，其余压暗；歌词 59 行，无歌词时显示「暂无歌词」；
- 暂停：角标变「已暂停」、`data-paused=1`、碟片停转；继续：4 秒内恢复「正在播放」；停止：大卡收起，左栏回到电台卡 + 均衡器。

## M22-r12：电台也并进同一张「正在播放」大卡（2026-11-27）

r11 只把音乐做成了唱片大卡，电台还留在左栏小卡里，两种源来回切版面会跳一下。本轮把电台一起并进去：

| 位置 | 音乐 | 电台 |
|---|---|---|
| 碟片 | 专辑封面（`/api/music/cover` 302 到 CDN），播放时 22s 一圈 | 没有封面，碟心换成蓝色 **LIVE** 唱片标签 + 广播图标；碟片转、标签反向自转保持文字正立 |
| 状态 chip | 正在播放 / 缓存中 / 已暂停 / 已停止 | 正在直播 / 连接中 / 已停止 / 播放失败 |
| 标题 | 歌名 26px | 台名 26px |
| 副行 | 歌手 · 平台 · 音质；专辑一行 | `编码 · 台号`；`列表 · 电台表名` |
| 进度 | 可拖动的双端时间进度条 | `已播 12:41` + 呼吸式「直播」条（直播流没有总时长，不可拖动） |
| 按钮 | ⏮ ⏸ ⏭ ⏹ | ⏮ ▶/⏹ ⏭（电台不支持暂停，中间那颗就是开播 / 停播） |
| 右列 | 制作信息 + 滚动歌词 | **直播信息**：编码 / 台号 / 后端 / 流地址 + 一句说明 |

**行为**：大卡只在「有音乐会话」或「有电台会话（播放 / 连接中 / 出错 / 停止后仍留着台名）」时出现；两路都空闲才整卡收起。喇叭仲裁保证不会同响，所以选源规则是「电台真的在出声 → 电台；否则音乐会话在 → 音乐；否则电台残留状态 → 电台」。左栏原来的播放器卡片随之退化成一张可折叠的「均衡器 EQ」卡。

**顺带清理**：`#playerCard` 里那套小卡样式（`now-top / now-name / transport`）删掉；`fmStop` 按钮移除（电台中间按钮已承担停播），相关绑定同步删除；`renderFmStatus` 不再直接写 DOM，而是把状态交给 `renderHero()` 统一渲染，切台 / 出错 / 停止都能立刻反映到大卡。

**真机实测（192.168.0.108，M22-r12）**：

- 电台「清晨音乐台」直播中刷新页面：大卡直接出电台模式 —— `LIVE` 碟片在转、台名 26px、`AAC · 1/300`、`列表 · 喜马拉雅FM`、`00:17` + 呼吸直播条、右侧直播信息（编码 / 台号 / 后端 `gst-launch` / 流地址），左栏镜像卡与电台列表高亮同步；
- 点大卡「下一台」：切到「北京新闻广播」，台号变 2/300、已播归零后重新走；
- 点中间按钮：chip 变「已停止」、碟片停转、按钮图标回到 ▶，卡片保留台名；再点一次 6 秒内回到「正在直播」；
- 电台放着的时候点队列里的《富士山下》：喇叭仲裁让电台退出，大卡整体换成音乐模式（封面出现、右列换成 59 行歌词 + 高亮、频谱条开始动），全程无控制台异常；
- 停掉音乐：大卡回到「北京新闻广播 · 已停止」——不再整卡消失，版面不跳。

**验收方式**：`_debug/np_radio.js playing|stopped|error`（本机预览，伪造电台状态 + 关掉 WS，1360 / 420 两种宽度截图）。

## M22-r13：让歌词早于声音到位（2026-11-27）

用户反馈「歌词加载有点慢，按理说歌词比音乐小、应该更快，或者优先加载歌词」。

先说实测结论：**歌词接口本身一点都不慢**——设备上直连网易取一首 59 行歌词是 **0.06~0.48 秒、7KB**；慢的是它在链路里的位置：

```
点歌 → 取链（5 个音源并发 + 验活，2~6s）→ 起播 → 音源 lyric（最长 6s 超时）
     → 失败才轮到 Go 兜底 → 推给设备
```

也就是说歌词排在所有环节的最后，前面任何一段慢，它跟着慢。

**改动**：

| 位置 | 改动 |
|---|---|
| `internal/webserver/assets/music.js` | ① 点歌瞬间就和取链**并行**去取歌词（`earlyLyricFor`），命中浏览器本地缓存则 0ms；② 取到就先摆进歌词面板（`fillPendingLyrics`），「音乐缓存中」阶段右侧已经是这首歌的歌词；③ 起播时把歌词随 `resolved.lyric` 一起提交，设备 `state.Lines` 在 Play 第一段就有，屏幕不必等第二次推送；④ 预取下一首时顺手取词，切过去直接命中；⑤ 音源 lyric 与 Go 兜底改成**并行竞速**（原来串行最长 6+6 秒），封面与歌词也并行 |
| `internal/music/lyric_cache.go`（新） | `lyricLookup`：按 `source+id` 缓存 6 小时（负结果 10 分钟），并发请求同一首合并成一次上游请求；整条取词链路加 **3.5 秒预算**，上游抖动时不会再拖到七八秒；每次取词打一行 `[lyric] netease 65766 取到 59 行（0.07s）` 日志便于排查 |
| `internal/music/net.go` | `handleLyric` 主体搬进缓存层，回包多一个 `cached` 字段 |

**顺带修掉的一个真 bug**：`pending`（切歌中）的判断原来用**歌名**比对。队列里同名不同版本很常见（《钟无艳》就有两条不同 id），点新版本时设备还在放旧版本，歌名相等就让界面以为「已经切好了」，提前退出缓存态、把旧版本的歌词显示上去——看着歌词对，其实整首是错的，还会出现「点了没反应」。现在 `pendingIdent` 用 `id` 比对，队列高亮、「缓存中」标签、歌词落屏三处一起改。

**真机实测（192.168.0.108，M22-r13）**：

| 场景 | 歌词上屏 | 出声 |
|---|---|---|
| 队列点《钟无艳》（冷） | **576ms** | 整首缓存完成后（这首无损较大） |
| 同一首再点一次 | **266ms** | 命中地址池 |
| 换一首《富士山下》 | **473ms** | 同上 |

同一时刻设备端 `status.lines` 已经是 59 行（起播第一段就带上了），页面与屏幕歌词同步，全程无控制台异常。

## M22-r14：播放器收场 + 页面质感（2026-11-27）

用户这轮提了五件事，两件是行为 bug（①②），三件是视觉（③④⑤）。

**① 电台被音乐抢占后「复活」**

- 现象：电台在播 → 点歌，音乐抢占喇叭 → 停掉音乐，大卡又变回电台，挂着一张「已停止」占住一整块版面。
- 根因：`radioSession()` 把「`status=stopped` 但还留着台名」也算作电台会话仍在场。音乐开播时仲裁器
  （`mp.Guard → ExclusiveStartClaim("music") → RadioStop`）会**静默**停掉电台，电台状态就落在
  `stopped + name`，于是音乐一停，`renderHero()` 按「否则电台」的兜底规则又把这块内容捞了回来。
- 改法：把会话判定收紧为 `is_playing / connecting / error` 三种。停止即退场，被抢占过的电台不会复活，
  用户点停止也不会留个空壳（卡片消失，版面立即回收）。

**② 电台没有停止按钮**

- 电台态只有 上一台 / 开播·停播 / 下一台 三颗，中间那颗用方块图标表示「停播」，和音乐态的停止键长得一样，
  实际又停不干净（见①），用户看起来就是「没有停止」。
- 改法：补第 4 颗独立「停止」键（`#fmStop`），点了就停播 + 大卡收起；中间那颗图标从方块换成广播波纹，
  两键不再混淆。

**③ 页面配色（不做同色）**

页面底色从近乎纯白改成冷灰蓝（`#eef4fb → #e9f0f8`），顶部两团极淡的蓝 / 青绿氛围光；**大卡保持深蓝**，
再加一道 1px 蓝描边和三层外阴影。刻意不跟播放器同色：深蓝永远是画面里最深的一块，主次才立得住，
浅色卡片也不会被大卡压成一片灰。

**④ 阴影层次**

`--shadow-xs / --shadow-sm / --shadow / --shadow-lg` 四级令牌：卡片 16px 圆角 + 三层阴影
（贴地 1px、中层 10px、远投 28px）；镜像卡单独抬到 lg；列表行、资源小卡、表情格用 xs。
模块之间靠阴影分层，不再靠加粗描边。

**⑤ 其余质感**

顶栏毛玻璃 + 下沿一条蓝绿渐变细线；卡片标题前 3px 渐变竖条；Tab 胶囊化带投影；按钮 / 图标键 hover 带色投影；
统一滚动条、选区色、`:focus-visible` 焦点环；歌词底部渐隐（不再被硬切半行）；页脚加分隔线。

**真机实测（192.168.0.108，M22-r14）**

| 步骤 | 结果 |
|---|---|
| 电台开播（北京新闻广播） | 大卡电台态，4 颗按钮，右列直播信息（`编码 / 台号 / 后端 / 地址`） |
| 音乐页点队列第 4 首（《最佳损友》） | 抢占喇叭，大卡切音乐态；出声后碟片转、歌词高亮、频谱展开 |
| 点音乐「停止」 | `musHero.hidden = true`，整卡收起，**不再**退回「电台已停止」 |
| 再开电台 + 点大卡第 4 颗停止键 | `fm.status=stopped`，4 秒内大卡同步收起 |

`install.sh` 新增两条自检：`#fmStop` 存在 + 页面版本 ≥ r14；`--shadow-lg` / `card:has(.device)` 存在。

## M22-r15：播放进度与屏幕同源（2026-11-27）

用户反馈两条：① 音乐播放和屏幕上的时间不同步；② 放音乐时拖动进度条不同步；
后续补充「关闭屏幕同步时进度条 1 秒 1 秒地走，开屏幕实时后几秒才动一次」。

### 先说结论：时间本身没跑偏，是「刷新链路」在跳

设备端的 `elapsed` 是唯一权威时间（`now - started`，出声明亮才起表），屏幕渲染
（10fps）与网页都读同一份 `/api/music/status`。实测三件事：

| 检查 | 结果 |
|---|---|
| 连续采样 `elapsed` vs 壁钟 | 每 2 秒正好走 2.04~2.08 秒，无漂移 |
| 音频是否连续 | 频谱序号 185 次更新 / 15 秒，间隔均值 81ms、最大 113ms，无断续 |
| seek 是否真的落位 | 拖到 `时长-6s` 后 6 秒内正常 EOS 并切下一曲，说明音轨确实从目标位置起播 |

问题出在**网页多久拿一次状态**：

- 音乐页：WS 每秒推 `music` → 0.94~1.0 秒一跳；
- 其它页面：`livePlan()` 只在音乐页订阅 `music`，大卡靠 3 秒一次的 HTTP 兜底 → 2.7~3.9 秒一跳；
- 屏幕是 100ms 一帧连续走字，于是「网页/大卡」看起来和屏幕不同步。

之前怀疑的「屏幕实时镜像抢 CPU」实测不成立：同一条 WS 上同时订阅 `music + screen`
（500ms 一帧、约 10KB/帧）时，音乐推送仍是 965ms 平均、最大 1055ms；把页面切到
设备页后关掉镜像，音乐更新依旧 3.75s —— 慢的是页面订阅，不是镜像。

### 改法

1. **本地播放时钟**（`music.js`）：状态快照只当锚点，`clockSync()` 记下
   `pos / duration / 收到时刻 / 播放·暂停·缓冲`，`renderClock()` 用本地时钟插值到
   5Hz 刷新 `#musElapsed / #musProgress / #musSeek`。暂停、缓冲、停止时时间自然冻结；
   推送晚到 3 秒也只是「锚点晚到」，进度条照样按 1 倍速连续走，不会顿。
2. **订阅收敛**（`index.html`）：`livePlan()` 只要大卡可见就订阅 `music`，
   不再只在音乐页订阅；`renderHero()` 发现模式变化立刻对账订阅。HTTP 3 秒轮询
   退化为「WS 断线兜底」。
3. **拖动进度条**（`music.js` + Go）：
   - `pointerdown` 起就停掉本地刷新，避免 5Hz 插值把滑块推走半格；
   - 松手先在本地把时钟落到目标位置（`buffering` 语义），设备确认前不回跳；
   - `seekHoldAt/seekHoldPos` 在 2.5 秒内挡住「离目标超过 4 秒」的迟到快照
     —— 这是原来「拖完先跳到新位置、又被旧时间拽回去」的根因（请求早于 seek 发出、
     响应晚于 seek 回来）；
   - Go 侧 `State.Seeking` 区分「拖动跳转」与「整首缓存」，大卡文案分别是
     「跳转中」和「缓存中」，不再把跳转说成在下载。

### 真机实测（192.168.0.108，M22-r15）

| 场景 | 结果 |
|---|---|
| 设备页（镜像 2s）状态更新间隔 | 2665ms → **963ms**（最大 1007ms） |
| 音乐页状态更新间隔 | 944ms → 900ms（原本就正常） |
| 进度条位置（10Hz 采样 8 秒） | **48~49 种不同位置**（≈5Hz 连续走字） |
| 拖到 30% 松手 | 立刻停在 01:17，6 秒内**没有回跳**；徽标「跳转中」→ 3 秒后「正在播放」 |
| 暂停 4 秒 | 时间与进度完全冻结（39.65%→39.72% 后不动），继续后按 1 倍速恢复 |
| 同一帧画面（设备页截图） | 大卡 02:07、镜像 LCD 02:06（LCD 每秒才画一次，差 1 秒属正常） |

调试脚本：`_debug/r15_wsload.js`（设备侧推送节奏）、`_debug/r15_clock.js`
（页面各页签 / 镜像开关对比）、`_debug/r15_verify.js`（连续性 + 拖动验收）、
`_debug/r15_pause.js`（暂停 / 继续）、`_debug/r15_shot.js`（整页截图）。

`install.sh` 新增三条自检：`music.js` 含 `renderClock`/`seekHoldAt`、
页面在任意页面订阅 `music`、`/api/music/status` 带 `seeking`。

## M22-r16：切歌不再乱跳 · 兜底换血 · 音源自检（2026-11-27）

用户这一轮连着报了几件事：① 放《甲乙丙丁》切歌时显示乱跳；② 《青花》不能播放，
「十几个源都不行？」；③ 「也不要用酷我的，取到的音乐都让去酷我/酷狗 App 听」；
④ 「为什么是酷狗音乐，我那么多音源不能用了么」；⑤ 要求「把有问题的音源踢掉，
每隔几个钟检查一次」。

### ① 切歌显示乱跳 —— r15 的本地时钟没有归零

r15 用本地时钟插值把进度条做成 5Hz 连续走字，但**点歌瞬间没有清时钟**：

- `renderPendingSwitch()` 只换了歌名，`clockPos` 还是上一首的进度；
- `renderClock()` 每 200ms 把 `00:00` 又写回成 `03:08 → 03:09 → 03:15`；
- 设备确认新曲（3~7 秒）后才突然归零 —— 用户看到的就是「数字乱跳」。

r15 之前时间是 1 秒一跳，乱跳不明显；加了 5Hz 插值反而把它放大了，所以「更严重了」。

修法：`clockReset()` 在点歌瞬间把时钟清零，`renderClock()` 遇到 `pendingSwitch`
直接返回；大卡徽标同时显示「切换中」，不再谎报「正在播放」。

### ② 搜索把结果当队列 —— 点了青花放了别的歌

`doSearch()` 只设了 `browseKind`，没把 `mode` 切到 `search`。`renderResults()` 用
`mode === 'queue'` 判断，于是**从播放列表页搜索时，结果被按队列渲染**，行按钮走的是
`startIndex(i)` —— 播的是队列第 i 首，不是眼前这条。用户看到的现象就是「点了青花却放出别的歌」。

修法：搜索成功后强制 `mode = 'search'` + `paintMode()`。

### ③ 点歌失败自动跳下一曲 —— 另一个「乱跳」

`startIndex()` 的 catch 里「失败自动跳下一首」最多绕队列一圈。现场点《孤勇者》，
它自己连着换了 4 首（原版 → Single Version → 童声版 → DJ 版）。

修法：只有 `auto=true`（设备自动衔接）才允许往后跳；用户主动点歌失败就停在原地报错：
「《X》播放失败：…；可在自定义音源里换一个音源，或换一首试试」。

### ④ 酷我直链只有试听，已彻底下线

排查「让去酷我/酷狗 App 听」时实测：

```
https://kw-bj.kuwo.cn/.../588957081.mp3   Content-Length: 181521   （歌长 297 秒）
128k / 320k / flac 三个参数 → 同一个 181521 字节的文件（≈0.6KB/s）
```

即酷我对 VIP/版权曲目只回约 180KB 的试听文件，播出来就是「请前往酷我音乐 App 收听」。
**决定彻底不用这条通道**：`resolveFallback` 里的酷我取链分支整段删除，兜底只走网易直连
（它对一部分歌仍可用，《甲乙丙丁》《我好像在哪儿见过你》实测能取到完整直链）。
酷我接口只保留「歌词」，且只有酷我来源的 ID 才会用（不会拿来顶替别的平台）。

### ⑤ 「为什么是酷狗」并不是音源挂了

界面上的「酷狗 / 网易云 / QQ」是**曲库平台**（搜歌的元数据来源），不是音源。
设备上实际装了 **15 个音源、14 个启用**；取链时才由它们在浏览器里跑。
kw / mg 两个平台探测失败，所以聚合搜索只回 wy / tx / kg 三家，看着就「全是酷狗」。

### ⑥ 音源自检 + 自动停用（每 4 小时）

两条腿：

1. **真实失败**：`srcMark()` 记连续失败数，连续 4 次把该源从候选池摘掉；
2. **定时体检**：进页面 20 秒后跑一轮（4 小时内只跑一次），只查「失败次数 > 成功次数」
   的源，用队列当前曲当探针，一次只测一个（单核不和播放抢带宽）。

停用会写回设备端（`enabled=false`），刷新后不再加载；但**只剩一个源时不动手**，
避免把整台机器搞成没声音。手动点「启用」会清掉连败计数，重新给一次机会。
音源管理面板新增「立即体检」按钮 + 「已自动停用 + 原因」。

### 真机实测（192.168.0.108，M22-r16）

| 场景 | 结果 |
|---|---|
| 点「下一首」后 0~6.5 秒 | 时间恒为 `00:00`、时长 `--:--`、进度 0（不再 03:08→03:15） |
| 起播瞬间 | 6.8 秒跳到 `00:01`，之后 1× 正常走 |
| 切到下一首（18 秒处） | 立刻 `00:00 / 03:50`，无残留 |
| 点《青花瓷（现场）》取链失败 | 4 秒后停在原地报错，**不再**连跳 4 首 |
| 点《孤勇者》→ 自动落到 DJ 版 | 有链的那首正常起播（缓存 32% → 出声） |
| 音源体检 | 「正在体检 3 个可疑音源…」→「异常 0 个（全部正常）」 |
| 酷我直链 | 181521 B / 297 s → 判定试听，已不再采用 |

`install.sh` 新增三条自检：`clockReset` + `pendingSwitch` 守卫、搜索模式纠偏 + 体检钩子、
兜底只走网易（含「酷我试听已下线」特征串）；顺手修了两条过期断言（EQ 面板、预取常量）。

## M22-r17：五家曲库齐了 · 取链音质逐级降档（2026-11-27）

### ① 搜索补齐酷我 / 咪咕

r16 之前「聚合 / 网易云 / QQ音乐 / 酷狗」四个按钮，酷我、咪咕是置灰的，界面上
看着就像「只有这三家能用」。现在两家都接了公开搜索接口：

| 平台 | 接口 | 备注 |
|---|---|---|
| 网易云 | `music.163.com/api/search/get` | 老通道，失败回落聚合站 |
| QQ音乐 | `c.y.qq.com/soso/fcgi-bin/client_search_cp` | 只拿元数据 |
| 酷狗 | `songsearch.kugou.com/song_search_v2` | 带 FileHash |
| 酷我 | `search.kuwo.cn/r.s` | **必须带 `ver=kwplayer_ar_*` + `mobi=1`**，否则回「The request is illegal!」或单引号伪 JSON |
| 咪咕 | `app.c.nf.migu.cn/MIGUM3.0/v1.0/content/search_all.do` | 必须用 `text=`；老的 `scr_search_tag` 已 301 到 H5 页面 |

聚合模式五家并发，每家取 `limit/5` 条，合并去重后按页返回（咪咕的 `pageSize`
不完全听劝，实测要 5 条会回 20 条，服务端自己截断）。酷我的「片段」和下架曲
直接丢掉 —— 点了也放不出整首。

榜单 / 歌单本来就是五家（歌单四家，咪咕暂无公开歌单接口），这次没有改动。

### ② 播放地址：请求档位没命中就降档

旧逻辑两处都只赌一个档位：

- 浏览器侧 `pickQuality()` 在开局挑一个 `qualitys` 里的档位，脚本回空这条音源就作废；
- Go 侧 `resolveFallback()` 只试「请求档位 → 320k」两步。

结果是：用户选 FLAC / Hi-Res，而那首歌在音源里只有 320k，就整首报「不能播放」——
其实只是这个档位没有。

现在两边都改成阶梯：

```
无损 / Hi-Res / 母带 → FLAC → 320k → 192k → 128k
320k                 → 320k → 192k → 128k
192k                 → 192k → 128k
```

- **浏览器**：`qualityLadder()` 按音源自己声明的 `qualitys` 生成阶梯，
  `callSourceLadder()` 逐档调用；只在「这一档确实没给链接」时降，超时不降
  （那是音源慢，不是没这档），整条阶梯 9 秒封顶。界面上会标 `已降档到 320k`。
- **Go 兜底**：新增网易官方 `enhance/player/url` 直连（聚合站 gdstudio 长期 503，
  旧兜底实际已经全废），按 `999000 → 320000 → 192000 → 128000` 逐档要链。
  档位以**回包里的 br / type** 为准 —— 请求 999000 时免费曲只会回 320000 mp3，
  不能拿请求值当结果，否则界面显示 FLAC、放的却是 320k。

顺带把兜底取词也换成先直连网易（`wyLyricDirect`），失败才走聚合站。

### 真机实测（192.168.0.108，M22-r17）

| 场景 | 结果 |
|---|---|
| `GET /api/music/platforms` | 聚合 + 五家全 `ok:true`，酷我 / 咪咕不再置灰 |
| 酷我搜「青花」 | 3 条，首条 `青花 - 周传雄 (id=320462)` |
| 咪咕搜「青花」 | 3 条，首条 `青花 - 周传雄 (id=600929000006391305)` |
| 聚合搜「青花」limit=20 | 15 条（去重后），构成 wy/kg/tx/kw/mg 五家都有，2.5~2.8s |
| `resolve` 选 FLAC（免费曲） | `ok:true`，`quality=320k`、`br=320` —— 自动降档并如实上报 |
| `resolve` 选 128k | `quality=128k`、`br=128` |
| 降档后的直链验活 | `probe ok:true codec=mp3 bitrate=320` |
| VIP / 版权曲 | 各档位都不给链，如实报「可能需 VIP」，不返回试听片段 |
| install.sh 自检 | 新增 4 条（五家搜索 / 平台可点 / 前端降档 / 兜底降档）全部 OK |

## M22-r18：为什么选了 Hi-Res 还是 320k（兜底抢跑 + 换歌）（2026-11-27）

### 现象

控制端音质下拉选「Hi-Res」，真机大卡上仍显示 `320k`；有时还发现放的根本不是
点的那首（点酷狗《青花 (DJ版)》，出来是网易《青花 - 周传雄》）。

### 抓现场

用无头 Chrome 连真机页面走真实点歌链路（`_debug/r17_quality.js`），抓到了原始证据：

```
页面音源提示 : LX Music 音源脚本
下拉框值     : hires          ← 选择确实生效，服务端 music_ui.json 里也是 hires
[kg] HYWmusic 失败: lookup music.bxa241d4.shop: no such host
[kg] 聆澜/海棠API/酷狗官方/GDStudio: 无数据      ← 酷狗那批自定义音源全灭
内置兜底回包 : quality=hires → {"quality":"320k","matched":"青花 - 周传雄"}   ← 换了歌，且只有 320k
起播后 status : {"name":"青花 (DJ版)","quality":"320k"}                     ← 显示的是点的歌，放的是周传雄版
```

两个独立缺陷：

1. **兜底抢跑**：内置兜底和自定义音源并行，兜底回包后只给自定义音源 **700ms**
   宽限。兜底拿到的是 320k 就立刻起播，1 秒后才回来的 FLAC 候选直接作废 ——
   用户选什么音质都没用。
2. **兜底换歌**：内置兜底跨平台时取 `searchNetease()` 的**第一条**结果，只按
   「歌名 + 歌手」搜，不校验结果。`normName()` 又会把括号去掉，于是
   《青花 (DJ版)》≈《青花》，放了周传雄原版。原版有没有无损与 DJ 版无关，
   所以必然只拿到 320k。

### 改法

- **`builtinGraceMs()`**：兜底命中的档位 ≥ 所选档位 → 仍 700ms 抢跑（快）；
  档位偏低 → 给自定义音源 **3200ms** 去拿无损，拿不到才用兜底。
- **`pickNeteaseMatch()`**：跨平台兜底必须同时满足
  `同名` + `同歌手（首位）` + `同版本标记`。
  版本标记从歌名括号里抽（`DJ / Live / 现场 / 伴奏 / 钢琴 / Remix / 女声 / 翻唱 …`），
  集合必须完全一致：`青花` 不会匹配 `青花 (Live)`，`青花 (DJ版)` 不会匹配 `青花`。
  三条缺一就直接报错「网易没有《X》的同一版本」——宁可没声音，也不放错歌。
- 顺带把候选搜索条数从 5 提到 10（严格三条件更难命中，需要更大候选池）。

### 真机实测（192.168.0.108，M22-r18）

| 场景 | 结果 |
|---|---|
| 兜底取网易《青花》`quality=hires` | 回 `flac` 直链（.flac，size 正常）—— 网易有 48kHz 无损时能拿到 |
| 兜底取《青花 (DJ版)》 | 拒绝：`网易没有《青花 (DJ版)》的同一版本（同名同歌手），不拿别的版本顶替` |
| 页面选 Hi-Res 点歌（修复前） | `quality:hires` → 起播 `320k`，且放成了周传雄原版 |
| 页面选 Hi-Res 点歌（修复后） | 起播 `quality:flac`（`m701.music.126.net/....flac`），歌名歌手与所点一致 |
| 网易直连单曲验证 | 《青花》Live 版 `hires` → `flac`（br 740）；部分曲目仍只回 320k（免登录上限，随歌曲/时刻波动） |
| 酷狗《青花 (DJ版)》兜底 | 命中 `青花(DJ版) - DJ阿罗`（同名同歌手同版本），128k；不再落到周传雄原版 |
| install.sh | 新增 2 条自检（兜底不抢跑 / 兜底不换歌）均 OK |

## M22-r19：下一首拿不到链接就继续往下找（2026-11-28）

### 现象

队列里混了 VIP / 版权曲时，点「下一曲」只是报一句错，播放停在原来那首上；
再点还是同一首失败 —— 用户得自己一首一首手动跳过。机身音量键双击切歌同理。

### 改法

「下一曲 / 上一曲」是**顺序推进**语义，和「点某一首具体的歌」不是一回事：
前者拿不到链接就该继续找，后者应该报错（不能偷偷换成别的歌，r16 的教训）。

- **控制端**（`music.js`）：`startIndex(i, forcedQueue, skipDir, chain)` 新增方向参数。
  - `skipDir=1/-1`：下一曲 / 上一曲 / 设备自动衔接 → 失败按同方向继续，最多绕队列一圈；
  - `skipDir=0`：搜索结果、队列行点歌 → 失败照旧报错，不换歌；
  - `chain` 标记「这次是上一跳失败后接上的」，用户重新点切歌时把失败计数清零，
    否则连续几次失败后 `failAdvanceStreak` 会一直卡在阈值上，后面再也跳不动。
- **设备端**（`music.go` `Skip`）：新增 `skipAttempts(cur, delta, n)` 候选序列
  （最多 n-1 首、不含当前曲；队列只有一首时允许重试自己），逐首取链，成功即播。
- **两层时间预算**：单首 `skipPerSongBudget = 8s`（`resolveWithBudget` 包一层硬超时，
  坏链实测要 15 秒才回包），整轮 `skipResolveBudget = 25s`。超了就如实报
  「队列里没有能播的曲目」，不会一直转。
- 失败期间**不停当前曲**：`Play` 只在取到链接后才调用，所以整队列都没链时
  音乐还在放，不会变成「静音卡住」。

### 真机实测（192.168.0.108，M22-r19）

队列构造：`[测试A可播, __aku_missing_song__(wy id=1), 测试C可播]`，index=0 起播。

| 操作 | 结果 |
|---|---|
| 机身按键下一曲，中间夹一首坏链（未加单首预算） | 20:12:27 按键 → 20:12:42 才到下一首，**15 秒**；日志 `机身按键切歌跳过《__aku_missing_song__》` → `机身按键切歌: +1 → [3/3] 测试C可播` |
| 同上（加 `skipPerSongBudget=8s` 后） | 按键到下一首起播 **4.2 秒**（`playing idx 2 测试C可播`） |
| 队列 `[A, 坏链一, 坏链二]` 按键下一曲 | 6.7s 跳过坏链一、再 2.2s 跳过坏链二，共 8.9s 后报「队列里没有能播的曲目」；**A 一直在放**（elapsed 12.2 → 26.5 未中断） |
| 控制端「下一曲」点按钮 | t+0.5s 提示「已切换到《坏链》」→ t+5.5s「《坏链》拿不到播放链接（…），继续下一首…」→ t+7.0s 起播 C（idx 2） |
| 点搜索结果里某一首失败 | `skipDir=0`，仍只报错不换歌 |
| install.sh 自检 | 新增 2 条（控制端 skipDir / 机身按键跳过）均 OK |

## M22-r20：音质七档 · 默认最高档向下找（2026-11-30）

参照 `lx-netease-music-mobile`（LX Music 移动版）的音质模型重做了这一块。

### 参照项目怎么做的

`src/core/music/utils.ts`：

```ts
export const QUALITY_RANK = ['master','atmos_plus','atmos','hires','flac','320k','128k']
export const getPlayQuality = (preferred, musicInfo) => {
  const available = musicInfo.meta._qualitys ?? {}
  const start = QUALITY_RANK.indexOf(preferred)   // 用户选的档位
  for (let i = start; i < QUALITY_RANK.length; i++) {
    if (available[QUALITY_RANK[i]]) return QUALITY_RANK[i]  // 从所选往下找第一个有的
  }
  return '128k'
}
```

它的默认值是 `player.playQuality = '320k'`。本项目的诉求是「默认就是最高档」，
所以只借这套排序 + 向下查找的算法，默认值改成 `master`。

### 本项目改了什么

| 项 | r19 之前 | r20 |
|---|---|---|
| 档位数 | 4 档（128k / 320k / FLAC / Hi-Res） | **7 档**：母带 > 全景声+ > 全景声 > Hi-Res > 无损 > 320k > 128k（另保留 192k 兼容） |
| 默认 | 320k | **母带 master** |
| 排序粒度 | hires/flac/master/atmos 都算第 4 档 | 每档独立排序值（8…1），**界面与 Go 同序** |
| 下拉顺序 | 低 → 高 | 高 → 低（选第一项即最高） |
| 实际档位 | 按 `br` / `type` 猜 | 按网易回包的 **`level`** 标（jymaster / sky / hires / lossless / exhigh / higher / standard） |
| 档位显示 | `flac` / `hires` 英文 | 中文标签（母带 / 全景声+ / 全景声 / Hi-Res / 无损） |
| 旧快照 | — | `quality_model` 版本号迁移一次：旧的 128k/320k/flac/hires 统一提到 master |

细节：

- **`qualitySteps()`**（Go）从所选档位展开降级链，并把「同一条请求通道」的档位归并：
  `master / atmos_plus / atmos / hires / flac` 在网易与聚合站都只有一个无损通道，
  链里只出现一次，避免同一档位重复请求把切歌拖慢。未指定档位按 master 处理。
- **`qualityRankOf()`** 认旧别名（`lossless` / `sq` / `spatial` / `sky` / `jymaster`），
  老歌单、老音源脚本里的写法不会变成「未知档位」。
- **`normalizeQuality()`**（ui.go）收敛保存值：空值 / 乱填一律按 master。
- **前端 `qualityLadder()`** 不用改算法 —— 它本来就是「不高于所选档位的可用档，从高到低」，
  换了七档排序后自然从音源声明的最高档开始试。音源脚本没声明 master 时自动从它支持的
  最高档开始，不会因为「没有母带」而整首失败。

### 真机实测（192.168.0.108，M22-r20）

| 场景 | 结果 |
|---|---|
| `/api/music/ui` | `quality: "master"`（旧快照迁移生效） |
| 页面音质下拉 | 默认选中「母带 Master」，选项 7 个，高 → 低 |
| `resolve` 选 master（免费曲 id=1330348068） | `quality=320k`、`br=320`（`level=exhigh`）—— 如实标注，不会把 320k 冒充满载 |
| `resolve` 选 hires / flac（同上） | 同样落到 `320k`；选 128k 则 `quality=128k`、`br=128` |
| 免登录网易的上限 | 实测《周传雄》整页 12 首，`br=999000` 全部回 `exhigh`（320k mp3）；VIP 曲回 `-110`。**选母带≠一定有母带文件**，有就放、没有就落到实际能拿到的最高档 |
| 页面提示 | 「音质已设为 母带 · 音源没有这一档时自动向下找（下一首生效）」 |
| 结果列表音质 | 中文标签（母带 / 无损 / Hi-Res / 320k） |
| install.sh | 新增 3 条自检（七档排序 / 默认母带 / 服务端模型）均 OK |

## M22-r21：深浅色 + 前端热替换（2026-12-01）

参照对象是小智音箱（RK3308）的 ADB 升级包。它是 C++ 单进程 + Mongoose 内嵌
HTTP/WS，前端三个文件（`index.html` 54 KB / `app.js` 138 KB / `style.css` 103 KB）
直接放在 `/oem/www`，升级时只 push 这三个文件 —— **改界面不重编二进制**。
本项目结构不同（Go + `go:embed`），只借它两件事：主题令牌化、静态资源可覆盖。

### ① 深浅色：一套令牌管两种主题

小智的 CSS 是 `:root` + `html[data-theme="light"]` 两套变量，组件规则一份。本项目照做，
只在 `:root` 旁边加了 `html[data-theme="dark"]`，把原来写死的浅色全部收进令牌：

| 新增令牌 | 浅色 | 深色 |
|---|---|---|
| `--page-grad` | 冷灰蓝三层渐变（原 body 背景） | 深空灰渐变 + 更淡的蓝/青聚光 |
| `--card-2` | `#fafbfd` | `#1a222c` |
| `--line-2` | `#f4f7fa`（表格细分隔线） | `#1e2733` |
| `--sunken` | `#f1f4f8`（代码块 / 分段轨道） | `#1b2431` |
| `--info-bg` / `--info-ink` | `#f1f7ff` / `#3b5b8c` | `rgba(111,155,255,.13)` / `#9dc0ff` |
| `--bar-bg` / `--bar-inset` | 白色半透明顶栏 + 内高光 | 近黑半透明 + 极淡内高光 |
| `--tabs-bg` / `--track` | `rgba(255,255,255,.78)` / `#edf1f6` | `rgba(20,27,36,.72)` / `#222d3a` |
| `--sb-thumb` | `#d6dfeb` | `#2b3745` |

**防白闪**：`<head>` 里在样式表之前跑一段内联脚本定 `data-theme`（照抄小智的思路），
否则暗色用户会先看到一帧白底。默认 6:00–18:00 亮、其余暗，每 5 分钟对一次表；
手动点顶栏按钮后写 `localStorage['aku.theme']`，从此不再自动翻。

**暗色不是反相**：底 `#0b1016`、卡片 `#141b24`、正文 `#e7eef7`，强调色由青绿 `#0e8f76`
提亮到 `#25b79c`（深底上原色偏闷）。播放器大卡仍是独立深蓝渐变，始终是画面最深的一块。

### ② 前端热替换：`-www` 目录优先于内嵌

```go
// web.go
func (s *Server) readAsset(name string) ([]byte, error) // 磁盘 → 内嵌
type overlayFS struct{ dir string }                     // /assets/ 同一套优先级
```

- 新增启动参数 `-www`（默认 `/opt/aku/akucenter/www`）。目录里**有同名文件**就用它，
  读不到回落 `go:embed` —— 目录不存在时行为与旧版完全一致。
- 静态资源走 `http.StripPrefix("/assets/", http.FileServer(overlayFS{...}))`，
  `index.html` 的 `Cache-Control` 改成 `no-store`（几百字节，省得改了看不到）。
- 启动日志会写明走的是磁盘还是内嵌：
  `[web] 前端走磁盘目录 /opt/aku/akucenter/www（改文件即生效，无需重编）`。

**防止旧副本盖住新版本**：整包升级时 `install.sh` 会把 `$PREFIX/www` 挪成
`www.bak-<时间戳>`（只留最近一份），保证升级后一定用新装的内嵌版本。

新增 `deploy/webpush.py`：

```bash
python deploy/webpush.py           # 推 index.html + music.js
python deploy/webpush.py index.html
python deploy/webpush.py --clear   # 删磁盘副本，回内嵌
```

### 真机实测（192.168.0.108，M22-r21）

| 场景 | 结果 |
|---|---|
| 本地预览 `-www /tmp/aku-www` | `GET /assets/music.js` 返回的是磁盘文件（尾部多出测试注释） |
| 深色主题计算值 | 卡片 `rgb(20,27,36)`、正文 `rgb(231,238,247)`、顶栏 `rgba(20,27,36,.97)` |
| 暗色浅底残留扫描 | 遍历全部元素，`rgb>225` 且不透明的背景：**0 个**（修掉了页签条 `.tabs` 与进度条 `.bar` 两处） |
| 切换与记忆 | 点按钮 dark → light，`localStorage.aku.theme = light`，刷新后仍是 light |
| 浅色回归 | 卡片 `#fff`、正文 `rgb(22,33,46)`，与原版一致 |
| 整包升级 | `install.sh` 会把遗留 `www` 挪成 `www.bak-*`，自检新增 3 条 |
| install 自检 | 双主题 / `-www` 能力 / 当前前端来源 三条全 OK |

## M22-r22：页脚介绍折叠 + 设备 / 状态页改手动刷新（2026-12-01）

两条都在说同一件事：**别替用户做没必要的请求，也别替用户把字铺满屏**。

### ① 页脚版本介绍：十几行改成了「点一下」

原来 `<footer>` 是一整段三百多字的改动历史（r12 一直到 r21），直接铺在每页最下面，
滚动到底就是一片灰色小字。现在页脚只剩一行：

```
akucenter M22-r22 · 控制台 :8090 / 兼容 :8080            [版本介绍 ▼]
```

点「版本介绍」把整段展开（`#aboutBody` 从 `hidden` 变可见），箭头翻转，
同时把展开态写进 `localStorage['aku.about']` —— 看过一次的人下次进页面还是展开的，
没看过的人永远只看到一行。版本号本身仍写在页脚左侧，`install.sh` 的版本一致性自检
（`PAGE_TAG`）照样命中。

CSS 只有四条新规则（`.ft-bar` / `.ft-btn` / `.ft-body` / `.btn.mini`），
颜色全部走已有令牌，深浅色不用第二套样式。

### ② `/api/services` 与 `/api/sysload`：为什么会一直刷

因为原来有三条 `setInterval`，只要页面醒着就跑：

| 接口 | 旧节奏 | 位置 | 现在 |
|---|---|---|---|
| `/api/services`（+ `/api/led`） | **12 秒** | 设备控制页可见时 | 进页面一次 + 点「刷新」 |
| `/api/sysload` | **3 秒** | 任何页面、只要状态页可见 | 进页面一次 + 点「刷新」 |
| `/api/diskusage` | 30 秒 | 状态页可见时 | 进页面一次 + 点「刷新」 |

`/api/sysload` 尤其贵：它不是读一个文件就返回，服务端要**采两次 `/proc` 求平均**
（窗口 ≥2 秒），所以 3 秒一次其实等于「几乎不停地在读 `/proc` + 睡 400ms」。
在 ARM32 上这既是 CPU 的固定开销，也让时钟页的采样互相打架。

改成手动后：

- **进页面**（`bootTab()`，切页 / 从后台回来）各读一次，行为不变；
- 页面上各加一个「刷新」按钮：设备控制页在「服务状态」右侧（`#svcRefresh`），
  状态页在「负载」右侧（`#loadRefresh`，一次把负载 + 磁盘都读掉）；
- 按钮上直接标**上次读取的时刻**（`刷新 23:41`），看得到数据新不新，
  不用猜「这一屏是刚取的还是十分钟前的」；
- 请求在飞时按钮置灰，连点不会压出三四条并发；
- 唯一保留的自动续刷是蓝牙整链拉起时那 2 秒一次的 `btChainTimer` —— 它只跑几拍，
  用来把按钮从「启动中…」翻成「关闭蓝牙」，停下来就清零。

关机 / 重启、开关服务这些动作本身仍会触发一次回读（`svcToggleUnit` 里 500ms 后
再取一次），那是用户操作的结果确认，不是轮询。

### 真机实测（192.168.0.108，M22-r22）

| 场景 | 结果 |
|---|---|
| 页脚默认态 | 只有一行「M22-r22 · 控制台 :8090」，看不到长文 |
| 点击「版本介绍」 | `#aboutBody.hidden = false`，箭头旋转 180°，长文完整可见 |
| 刷新后再进 | 仍是展开态（`localStorage.aku.about = 1`），再点一次收起并记住 |
| 打开状态页静置 60 秒 | `/api/sysload` 请求数 = 1（原来 20 次） |
| 打开设备页静置 60 秒 | `/api/services` 请求数 = 1（原来 5 次） |
| 点状态页「刷新」 | `/api/sysload` + `/api/diskusage` 各 +1，按钮显示「读取中…」再回到「刷新」 |
| 点设备页「刷新」 | `/api/services` +1，按钮右侧时刻跳到当前分钟 |
| install 自检 | 新增 3 条（折叠 / 刷新按钮 / 轮询已取消）全 OK |

## M22-r23：蓝牙整链下架（2026-12-02）

**起因**：真机上 `iw dev wlan0 link` 的 TX 只有 5.5 Mbit/s，网页镜像、搜索、取链全线发涩。
这颗 BCM43438 是 **WiFi / 蓝牙共用 2.4GHz 射频**的方案，而蓝牙链（`btstart` 固件加载 +
`bluetoothd` + `bluealsad` + 配对 agent）是常驻的，射频时隙被它分走一大块。
蓝牙音箱输出本身也用得不多 —— 干脆整条链下架，设备只做「本机喇叭播放」。

**为什么要先回答「/api/audio/output 一直刷」**：那个接口只服务播放大卡右上角一个
「本机喇叭 / 蓝牙」角标，前端 20 秒对一次；但它一次要 `ListSpeakers()`（逐设备 D-Bus
查询）+ 读音箱音量，在单核 A8 上是纯浪费。接口与角标一起删掉了。

### 删掉的东西（App 侧）

| 文件 / 位置 | 内容 |
|---|---|
| `internal/music/output.go`（684 行） | 输出互斥切换（写 `/etc/asound.conf` 指到 bluealsa）、音箱扫描/配对/连接、`WatchBT` 掉线守护、开机 2 分钟补连、`/api/audio/*` 5 个接口 |
| `internal/music/btbus.go`（471 行） | bluetoothctl / BlueALSA D-Bus 封装、设备列表缓存、PCM 属性监听 |
| `internal/music/btvolume.go`（532 行） | 音箱软增益音量（0~100）、AVRCP 协调、拖动去抖、属性变化补写 |
| `cmd/akucenter/main.go` | `-boot-hw-script`、`startBluetoothChain` / `stopBluetoothChain`、`ApplySavedOutput`、三个守护 goroutine、`POST /api/boot/hw` |
| `internal/control/control.go` | `bt-chain` 虚拟服务、`BluetoothChainUnits` / `BluetoothSwitchUnits`、`OnBluetoothToggle` 钩子、链状态聚合 |
| `internal/arbiter/arbiter.go` | `bluetooth`（bluealsad-aplay）占用声明 |
| 前端 `index.html` | 「蓝牙」页签 + 整个面板、扫描/配对/音量脚本（约 1000 行）、`musOutChip` 角标与 `/api/audio/output` 轮询、资源页蓝牙行与说明 |
| `deploy/bundle/config/services.json` | `bt-chain` 条目 |

合计删掉约 **2400 行**代码，`akucenter` 二进制里不再有 D-Bus 客户端、`bluetoothctl`
调用和 ALSA 重定向逻辑。

### 删掉的东西（系统 / 驱动侧）

`install.sh` 新增「蓝牙下架」步骤，升级时自动执行：

1. 删掉我们写过（或随包安装）的单元：`bluealsad.service` 与其 drop-in、
   `aku-bluetooth-agent`、`aku-bt-class`；
2. 对 `bluealsad-aplay` / `bluealsad` / `aku-bluetooth-agent` / `aku-bt-class` /
   `bluetooth` / `btstart` 逐个 **stop → disable → mask**，开机谁也别想再拉起来；
3. 写 `/etc/modprobe.d/aku-no-bluetooth.conf` 拉黑 `bluetooth` / `btbcm` / `hci_uart` / `bnep`，
   并当场 `modprobe -r`，`hci0` 立刻消失；
4. 如果 `/etc/asound.conf` 是我们写的那份（指向 bluealsa），挪成 `.bak-bt`；
5. 删掉 `bt_output.json`（输出选择记忆）和 `extras/bt-tune/`（配对调参脚本）。

`aku-boot-hw.sh` 从「拉蓝牙链 + 唤醒功放」缩成只唤醒功放；`aku-boot-hw.service`
去掉 `After/Wants=bluetooth.service`，开机不再等蓝牙。

### 怎么恢复（万一以后要装回来）

```bash
rm -f /etc/modprobe.d/aku-no-bluetooth.conf
systemctl unmask bluetooth bluealsad btstart bluealsad-aplay
systemctl enable --now bluetooth
# 代码在 git 里：git log --oneline | grep r22 找回 output.go / btbus.go / btvolume.go
```

`/etc/asound.conf.bak-bt` 是当时那份指向 bluealsa 的配置，恢复蓝牙输出后可以挪回去。

### 真机实测（192.168.0.108，M22-r23）

| 场景 | 结果 |
|---|---|
| 开机后 `iw dev wlan0 link` | TX 从 5.5 Mbit/s → 见下方实测（重启后复测） |
| `systemctl is-enabled bluetooth` | `masked` |
| `lsmod \| grep bluetooth` | 无输出（模块已卸载） |
| `ls /sys/class/bluetooth` | 目录不存在（hci0 消失） |
| `/api/audio/output` | 404 |
| 网页 | 无「蓝牙」页签；播放大卡右上角不再有出声道角标 |
| 点歌 | 正常出声（`/proc/asound/card0/pcm0p/sub0/status` = RUNNING），音量 / 暂停 / 切歌不受影响 |

## M22-r24：不再预置音源（2026-12-02）

原来 `internal/music/music.go` 里写死一个保底音源：

```go
const DefaultSourceURL = "https://zrcdy.dpdns.org/lx/xinghai-music-sourcev2.3.19.js"
```

`newSourceStore()` 发现音源库为空就 `go s.ensureDefault()` 后台把它拉下来，
`/api/music/sources` 还会回一个 `default_url` 给前端。问题是：

- 那个脚本**早就过期**（上游已经 v3.2.x，接口和加密方式都变了），导入进来也解析不出链接；
- 它会在列表里占一个位置，且因为「有音源」而不会再去拉新的，反而挡住了用户自己导入的版本；
- 用户已经在控制台导入了星海 **v3.2.22**，保底纯属多余。

现在删掉 `DefaultSourceURL` / `LegacySourceURLs` / `ensureDefault()` 与接口里的 `default_url`
（约 50 行），音源库**完全由用户导入**。空库时控制台提示「暂无音源，可粘贴 URL 或上传 .js 文件」。

注意区分两件事：

| | 现在 |
|---|---|
| 预置音源（LX 脚本） | **已删除**，一个都不预置 |
| 取链兜底（Go 内置） | **保留**：`/api/music/resolve` 直连网易 + 同名同歌手匹配，音源全挂时还能出声 |

`install.sh` 对应的自检也从「默认源已升级到 v2.3.19」改成「库里没有被预置的老版本」，
grep 的是 `xinghai-music-sourcev2`（用户自己导入的 v3.x 不会被误判）。

### 真机实测（192.168.0.108，M22-r24）

| 场景 | 结果 |
|---|---|
| 重启后 `/api/music/sources` | 只有用户导入的 1 个（星海 v3.2.22），没有自动补任何条目 |
| 删掉全部音源再重启 | 列表仍为空，日志里不再出现「已自动导入默认音源」 |
| 控制台音源面板 | 空库提示「暂无音源，可粘贴 URL 或上传 .js 文件」 |
| 点歌 | 用 v3.2.22 解析 → 起播正常 |
| install 自检 | 「音源库没有预置脚本（只剩用户自己导入的）」OK |

## M22-r25：混淆音源可用（独家音源 v8 这类）（2026-12-03）

用户导入 `lx-music-source-v8.js`（洛雪「独家音源」，落雪播放器里能用）失败，报了三种错，其实是三层各有一处不适配：

| 现象 | 根因 | 改法 |
|---|---|---|
| 导入即被拒：「这不像 LX Music 自定义音源脚本（缺少 lx 事件协议特征）」 | `looksLikeLXSource()` 只认明文 `globalThis.lx` / `EVENT_NAMES` / `inited`；该脚本被 javascript-obfuscator 混淆，字符串全进编码表，静态一个都搜不到 | 新增 `looksLikeObfuscatedJS()` 兜底：只要「往 globalThis 挂东西 + 有函数体 + 不是 HTML/zip/含 NUL」，就放行交给浏览器宿主判；档 zip/HTML/二进制的判断保留 |
| 导进来但「未注册取链接口，已跳过」 | 该脚本先 `await` 一次远程 `/rconfig` 才 `lx.on('request')`；宿主在 `new Function(code)()` 返回后立刻取 handler，那一刻还是 null | 等 inited 与 handler 都到位（上限 3 s），等完再重取一次 handler |
| 点歌报「unknow error」 | ① `currentScriptInfo.rawScript` 给的是空串，脚本要拿原文算完整性签名 `si`（服务端校验，空串等于「脚本被改过」）；② `resp.body` 给的是字符串，而 LX 的口径是**解析后的对象**（星海与独家都直接读 `resp.body.code` / `.data`） | `currentScriptInfo` 填真实 name/version/author/rawScript；`lxRequest` 把 JSON 响应解析成对象放 `resp.body`，第三个参数仍给原始文本（留给自己 `JSON.parse(body)` 的老脚本） |
| 签名随换行失配 | `add()` 里 `script = strings.TrimSpace(script)`，末尾少一个 `\n` 就改哈希 | 只校验「去空白后非空」，落盘保存原文 |

注意 `lx.currentScriptInfo` 在加载完会被还原成 `publicLX`，r25 起还原时保留 `currentScriptInfo` / `request`，否则异步注册的取链路径会 `request is not a function`。

真机验证（192.168.0.108，仅启用独家音源）：

| 项 | 结果 |
|---|---|
| 导入 | `ok:true`，`name=独家音源 version=8 size=64094`（与源站字节数一致） |
| 页面 | 「2 个音源已就绪」（星海 + 独家），无「未注册取链接口」 |
| 取链 | 酷我 320k / flac 均返回 `car-er.kuwo.cn/...` 直链 |
| 放音 | 搜「晴天」→ 播放全部 → 约 22 s 缓存满（FLAC 整下载）→ `status=playing`，`source=kg quality=flac` |
| 已知限制 | 该源只提供 `musicUrl`，不支持 `lyric` / `pic`（控制台日志 `action(lyric) not support`），歌词封面走内置兜底；只留这一个源时歌词会缺 |



## M22-r26：「网络」页 + 网页配网（2026-12-04）

页签顺序变成 电台 / 设备 / **状态 / 网络 / 资源** / 伙伴 / 音乐 —— 新页夹在状态和资源之间，一页看完「连的哪个网、跑多快、还能连哪些」。

内容：

| 区块 | 数据来源 | 说明 |
|---|---|---|
| 概览（SSID / 状态 / 信号环） | `nmcli -t ... dev status` + `iw dev wlan0 link` | 环里是 dBm 换算的百分比（-50 以上满格） |
| 明细（地址 / 网关 / DNS / IPv6 / MAC / 信道 / 频宽 / 协商速率 / 加密 / 主机名） | `nmcli -t -f IP4.* dev show` + `iw` + `/sys/class/net` | 信道由频率反算，频宽取 `iw info` 的 width |
| 流量（实时速率 + 累计） | `iw dev wlan0 link` 的 RX/TX 字节 | 累计自本次开机 |
| 可用网络 | `nmcli -t -f IN-USE,SSID,BSSID,SIGNAL,FREQ,SECURITY dev wifi list --rescan yes` | 同名 AP 去重取最强；当前网络排最前；加密网络点「连接」会就地展开密码框 |
| 已配置网络 | `nmcli -t -f NAME,UUID,TYPE,AUTOCONNECT,ACTIVE con show` + `802-11-wireless.ssid` | 可直接切换 / 忘记；**正在用的那条拒绝删除** |
| 手动添加 | `nmcli dev wifi connect` | 扫不到的 SSID（含隐藏网络）走这里 |

接口（都在 Go 里，走 `nmcli`，不手改 wpa_supplicant.conf —— 那会被 NetworkManager 覆盖）：

```
GET  /api/net/status     概览 + 明细 + 流量（一次采齐）
GET  /api/net/scan       扫描（约 2~5 s，会短暂影响当前连接）
GET  /api/net/saved      已配置网络
POST /api/net/connect    {ssid,password,hidden}
POST /api/net/activate   {uuid}     切到已保存的网络
POST /api/net/forget     {uuid}     删除配置
POST /api/net/disconnect            断开（保留配置）
```

几个坑（都在代码注释里留了记录）：

- **不能信 `/sys/class/net/wlan0/statistics/rx_bytes`**：这颗 brcmfmac 会下溢成 `18446744072090706787`（2^64-14M），页面上原来显示成天文数字。改成优先用 `iw ... link` 的 `RX: ... bytes`，并加 1TB 上限兜底（`pickBytes`）。
- **连接后要补 `connection.autoconnect yes`**：否则重启又回到旧网络。
- **速率不能拿两次手动刷新的差**：用户可能十分钟才点一次，算出来是平均值。现在离上次采样超过 15 秒就现场再读一次 250 ms（`rates` 的 resample 回调），单次刷新也有实时速率。
- **还原 `lx.currentScriptInfo` 那套与网络页无关**，别混。
- 忘记当前网络会直接把控制台踢掉，所以 `Forget` 里先比对 `con show --active` 的 UUID，正在用的直接拒绝。

真机验证（192.168.0.108）：

| 项 | 结果 |
|---|---|
| 页签位置 | 电台 / 设备 / 状态 / **网络** / 资源 / 伙伴 / 音乐 |
| 概览 | xiaopeng-5G · 已连接 · 192.168.0.108/24 · 网关 192.168.0.1 · 2.4 GHz 信道 11 · 20 MHz |
| 协商速率 | 65 / 65 Mbit/s（发 / 收），信号 -39 dBm |
| 扫描 | 5.1 s 返回 17 个网络，当前网络置顶 |
| 流量 | 单次刷新就有读数（如 681 B/s、9.50 KB/s），累计用 iw 固件计数 |
| 配网 | 同网重连 9.7 s 成功（IP 不变）；连不存在的 SSID 0.4 s 返回「没扫到这个 SSID」且不留脏配置 |
| 保护 | 忘掉当前网络被拒：「当前正在使用这条网络，先连到别的网络再删」 |

## M22-r27：控制台迁到 80 + 离线自建热点配网（2026-12-04）

两件事一起做，因为它们是同一件事：**设备没有网的时候，用户得能连上它**。

### 1. 80 端口归 akucenter，原厂两个服务下架

| 单元 | 是什么 | 处理 |
|---|---|---|
| `akuweb` | 原厂 9.5 MB 素材导航服务，`0.0.0.0:80` | stop / disable / 单元挪成 `.bak-off` / mask |
| `akuapp` | 原厂 `AKUBox` 主程序，和 akucenter 抢 fb0 | 同上 |

`install.sh` 新增「旧服务下架（M22-r27）」步骤，可重复执行；自检里断言 `:80` 在听、两个单元是 `masked`。`--port` 默认值从 8090 改成 80，`onekey` 的健康检查与 `rollback.sh` 同步。`8080` 仍保留给老 akumanager API。

### 2. 离线自动开热点 `aku-XXXX`

```
连不上任何已保存的 WiFi
        │  连续 15s 没有默认路由
        ▼
建虚拟接口 akuap0（type __ap，不动 wlan0）
        │  hostapd 发 beacon：开放网络、2.4G、20MHz
        ▼
dnsmasq：DHCP 发 10.42.0.10~99，所有域名解析到 10.42.0.1
        │
        ▼
手机连上 → 探测地址被 302 到 http://10.42.0.1/portal → 自动弹窗
```

- **SSID 随机且持久**：`aku-` + 4 位（字母表去掉 `I O 0 1`，手机上不容易念错），首次生成写进 `hotspot.conf`，重启复用；用户记住的名字不会变。
- **默认不加密**：开放网络，连上就能配网。
- **配网成功后自动拆热点**：STA 拿到默认路由后再保留 20 秒（让用户看一眼），然后删接口、停进程。
- **配网失败自动重建**：热点重新出现，portal 顶部显示「上次连 xxx 失败：密码不对」。
- **不影响正常联网**：`akuap0` 是虚拟接口，`wlan0` 的 STA 连接一直保留。

接口（都在 `internal/hotspot`）：

```
GET  /portal               配网页（手机端独立页面，16 KB 全内联）
GET  /api/hotspot/state    热点 / STA / 上次结果
GET  /api/hotspot/scan     扫描
GET  /api/hotspot/saved    已保存网络
POST /api/hotspot/connect  {ssid,password,hidden}
```

热点开着时，除了上面 5 个路径 + 本机回环，**其它请求一律 302 到 `/portal`**，`/api/*` 直接 403 —— 开放热点里谁都能连，不能让人有机会调 `/api/net/forget` 把设备网络删了。

### 3. 依赖与安装

`install.sh` 会装 `hostapd` + `dnsmasq-base`（Ubuntu 22.04 自带源），装的时候用 `policy-rc.d` 挡住自动启动，装完 mask 掉 `hostapd.service`（它默认会去抢 wlan0）。没有 apt 或无网时只告警，主功能不受影响。

还写了一份 `/etc/NetworkManager/conf.d/99-aku-hotspot.conf`：

```ini
[keyfile]
unmanaged-devices=interface-name:akuap0
```

不让 NM 接管虚拟 AP 接口，否则它会去跑一遍 DHCP，把静态配的 `10.42.0.1` 冲掉。

### 4. 踩到的坑（代码里都有注释）

| 现象 | 原因 | 处理 |
|---|---|---|
| 热点起来了、手机也连上了，但拿不到 IP | **dnsmasq 默认 daemonize**：`Start()` 拿到的 pid fork 完就退出，真正干活的子进程没人回收；`Stop()` 杀的是僵尸，残留实例一直占着 `10.42.0.1:53`，下次启动直接失败 | 加 `--keep-in-foreground`；进程回收改成「spawn 时起一个 goroutine Wait，只 Wait 一次」，并在启动 400ms 后检查是否已退出 |
| AP 起来后 `nmcli` 配网必失败 | `iw list` 的 `#{ managed } <= 1, #{ AP } <= 1, #channels <= 1`：AP 与 STA 必须同信道，换到别的信道就冲突 | portal 配网流程**先拆热点**再连网，失败再重建 |
| 安装脚本自检报「服务未响应」 | 热点开着时，`127.0.0.1` 的请求也被 302 到 `10.42.0.1` | 中间件放行 loopback（`isLoopback`） |
| 装 hostapd 时设备断网 | 包安装脚本会 `start hostapd`，它默认绑 wlan0 | `policy-rc.d` 返回 101 阻止启动，装完 mask |
| 旧接口/进程残留 | 异常退出时没清理 | `Start` 开头先 `stopLocked()`；`cleanupIface` 删接口与 `/run` 下配置 |

### 5. 真机验证（192.168.0.108）

用「本机主动断开 wlan0 → 105 秒后自动恢复」的脚本验证了两轮：

| 项 | 结果 |
|---|---|
| 热点 | `ssid aku-FD4H` · type AP · 信道 11 · 20MHz，`akuap0` 与 `wlan0` 并存 |
| 门户 | PC 无线网卡自动连上，`DHCPACK(akuap0) 10.42.0.37 d8:3b:bf:cf:db:45 XIAOPENGZI-PC` |
| 弹窗条件 | `GET /generate_204` → `302 http://10.42.0.1/portal`；`GET /portal` → `200`（16284 字节） |
| 热点侧控制台 | `http://10.42.0.1/api/hotspot/state` → `active:true, clients:1` |
| 配网 | `last` 记录 `xiaopeng-5G ok`，设备恢复成 STA 后 `active:false` |
| 清理 | 拆热点后 `pgrep hostapd/dnsmasq` 无输出，`iw dev` 只剩 `wlan0` |

### 6. 恢复原厂服务（如果需要）

```bash
for u in akuweb akuapp; do
  systemctl unmask $u
  for d in /etc/systemd/system /lib/systemd/system; do
    [ -f $d/$u.service.bak-off ] && mv $d/$u.service.bak-off $d/$u.service
  done
  systemctl daemon-reload
  systemctl enable --now $u
done
```

注意 `akuweb` 会重新占 80，得先把 akucenter 的 `-addr` 改回 `:8090`，否则两边抢端口。

## M22-r28：配网失败不再留下错误配置（2026-12-04）

用户反馈：**密码输错时 WiFi 照样被保存下来，之后就再也改不了** —— 点「连接」永远拿旧密码重试，界面上也没有地方重输。

根因在 `nmcli dev wifi connect`：它是「先落盘、再激活」，激活失败时 profile 已经写进 `/etc/NetworkManager/system-connections/`，而且 `autoconnect` 默认是 `yes`。更糟的是它会匹配并**改写已有 profile 的密码** —— 一次手误能把原本能用的网络弄失效。

### 1. Connect 改成「先建配置、再验证、失败即回滚」

`internal/netcfg/netcfg.go`：

| 情况 | 行为 |
|---|---|
| `psk` 为空且已有 profile | 直接 `con up <uuid>`，用已保存的密码，不碰配置 |
| 其它 | 按 SSID 新建 profile（`autoconnect no`，`con-name` 就是 SSID，文件因此叫 `<ssid>.nmconnection`）→ `con up` |
| 新建时已有同名 profile | 只把它的 id 改成 `aku-old-xxxx` 让位，**uuid 与密码都不动** |
| 试连期间 | 同 SSID 的旧 profile 一律 `autoconnect no`，免得 NM 挑中旧密码那条反复重试、或抢走这次激活 |
| `con up` 失败 | 删掉这次新建的 profile（用 UUID 差集定位），旧 profile 的 id / 自动连接还原，**并主动把原来那条网络 `con up` 回来** |
| 成功 | `autoconnect yes`，删掉同 SSID 的其余 profile —— 一个网络只留一条 |

网络名一律走 UUID：试连期间可能短暂存在同名 profile，用名字会删错。

最后那条「主动接回来」是必须的：`con up` 一失败 wlan0 就停在 disconnected，NM 自己的自动连接要等 40 秒左右才动手。这段空窗足够热点起来，用户看到的现象就是「配完网，设备失联了」。实测加这一步后断线只有 6 秒。

### 2. 门户页补上「改密码 / 忘记」

- 已保存网络每行多一个「忘记」（`POST /api/hotspot/forget`，开放热点期间放行；删当前在用的仍被 `netcfg.Forget` 拒绝）。
- 「附近的 WiFi」里**已保存的加密网络现在也会展开密码框**，placeholder 是「已保存 · 留空＝用原密码」；连失败后密码框自动摊开，直接重输即可。
- 提示文案改成「如果输错密码……**这次失败的网络不会被保存**，重新输一次就行」。

### 3. 顺带补的三个坑

| 坑 | 现象 | 处理 |
|---|---|---|
| 删到正在用的网络 | 17:07 真机上一次 `con delete` 把当前 profile 删了（`con show --active` 在重连瞬间有空窗），设备当场离线、热点起重 | `Forget` 加第二道保险：拿 profile 的 SSID 和 `iw dev wlan0 link` 的实时 SSID 对一次；控制台的「当前」行也不再显示「忘记」按钮 |
| 热点开着，局域网访问被挡 | 设备已连回家里 WiFi、热点还在 20 秒宽限期时，局域网打开控制台得到 403/302 | `Wrap` 只劫持 `10.42.0.0/24`（热点 DHCP 网段），其它来源一律放行 |
| 失败后热点白起一次 | 配网失败 → 旧网络几秒内自己回来了 → 但热点已经起来，手机的 Wi‑Fi 列表里闪一下又没 | `ConnectPortal` 失败后先等最多 8 秒看 STA 是否恢复，恢复了就不开热点 |

### 4. 真机验证（192.168.0.108）

| 场景 | 结果 |
|---|---|
| 错误密码连 `xiaopeng-5G` | 12s 返回「密码不对或该网络需要企业认证」；**无新增 profile**，旧 psk 未变，链路 6s 内恢复（`/api/health` 200），全程没起热点 |
| 连不存在的 SSID | 31s 返回「没扫到这个 SSID…」；无残留 profile、无残留文件 |
| 正确密码重配 | 8s 成功；系统里只剩 1 条 `xiaopeng-5G`（`autoconnect yes`），IP 不变；r27 遗留的 `aku-try-*.nmconnection` 一并清掉 |
| 门户「忘记」 | 临时 profile 删除成功；删当前在用的网络被拒绝（「当前正在使用这条网络」） |
| 门户 390px | 「连接 / 忘记」两键不换行，密码框 placeholder 完整，深色模式对比正常 |

两个小提示：重新配网时旧 profile 的**文件名**不会跟着 `connection.id` 改（NM 只在创建时定名），所以第二次以后会看到 `<ssid>-<uuid>.nmconnection`；能上网、能自动连，只是名字带尾巴。

## M22-r29：页脚改成开发者署名，鎏金跑马灯（2026-12-04）

用户要求把页脚那行 `akucenter M22-r24 · 控制台 :8090 / 兼容 :8080` 拿掉，换成「开发者：决风小啰啰」，
其中「决风小啰啰」做鎏金渐变、一直流动。

### 1. 手写草书字体（里面那个「啰」是自己拼出来的）

「决风小啰啰」五个字要草书，先找开源字库：Google Fonts 那几款中文草书
（刘建毛草 / 志莽行书 / 龙藏）都只收 GB2312 那 7000 字，**「啰」在 GBK 里，一个都没有** ——
直接用的结果是前三个字飘逸、后两个字掉回印刷体，整句风格当场裂开。

于是以刘建毛草（OFL）为底，用 `fontTools` 把字体自带的「口」和「罗」按 30% / 72% 高度拼成
U+5570 的草书写法（`口` 顶对齐 0.66em、`罗` 0.74em，中间 0.03em 的缝，字身 0.88em），
再连同「决风小」一起子集化成 `woff2` —— 5 个字 + 1 个造字，**2.3KB**。

- 文件：`internal/webserver/assets/fonts/aku-sign.woff2`，走 `/assets/fonts/` 静态路由（embed + overlayFS 都覆盖）。
- CSS：`@font-face{font-family:"aku-sign"}` + `.gold-name{font-family:"aku-sign";font-size:17px}`。
  草书笔画细，17px 才撑得起鎏金；`letter-spacing` 只留 `.02em`（草书自带连带，拉开就散了）。
- 备选也试过：悠哉（含「啰」、手写感强）清晰但不算草书；霞鹜文楷同理。要「草」就只能造字。

### 2. 鎏金怎么做的

- 一条 92° 的金色渐变 → `background-clip:text` + `-webkit-text-fill-color:transparent`，字身就是渐变本身。
- 渐变按「半个图案自重复」写：`0–50%` 与 `50–100%` 的色标完全一致，`background-size:200% 100%`，
  动画只让 `background-position` 从 `0%` 走到 `100%`（位移 = 一个容器宽 = 半个图案），
  所以**循环接缝处看不出跳变**；一轮 2.8s，光带持续从左往右扫。
- 深色主题单独一套更亮的值（暗部 `#b47c17`、高光近白），否则暗底上鎏金会发闷。
- 浅色主题高光只到 `#ffe9a8`：再亮就跟近白的页面底融成一团、字会「缺一块」（这一版反复调了三轮才定下来）；
  另外加 `-webkit-text-stroke:.3px rgba(154,105,19,.42)` 勾住轮廓，高光扫到哪个字都不糊。
- `prefers-reduced-motion` 下停动画、固定在 12% 相位，仍然是金色，只是不动。

### 3. 顺带

- 顶部版本 chip 从 `M22-r27` 跟到 `M22-r29`（之前落了一版）；「版本介绍」正文末尾补上 r26–r29 的条目。
- 「关于这一版」里「网络收音机全部走 `:8090`，并兼容老 `:8080`」改成 `:80`（r27 已把服务并到 80，旧文案是错的），
  版本介绍正文里那条 `控制台 :8090 / 兼容 :8080` 一并改掉。
- `internal/webserver/web_test.go` 加 `TestFooterSignature`：钉住旧端口文案不再出现、署名与鎏金样式必须在。

### 4. 踩到的坑：媒体查询写在基础规则之前等于没写

手机上控制台本来就会横向溢出（表格把 `body` 撑到 408px > 390px），footer 跟着变宽，
右对齐的「版本介绍」会被顶到视口外。于是加了 `@media(max-width:900px){.ft-btn{margin-left:0}}`。

第一次把这条媒体查询放在 `.ft-btn{margin-left:auto;…}` **前面** —— 媒体查询不提高特异性，
后面那条 `margin-left:auto` 照样覆盖，真机上按钮还是消失。挪到 `.ft-btn` 定义之后才生效。
（本地 iframe 390px 能复现，真机直接截图反而不行：Windows 版 Chrome 无头模式有最小窗口宽度，
`--window-size=390` 会被撑大，截出来的图看着像按钮被裁掉。）

### 5. 真机验证（192.168.0.108）

| 场景 | 结果 |
|---|---|
| `curl /` | 页脚为 `开发者：<span class="gold-name">决风小啰啰`，`ftGold` 关键帧在；顶部 chip `M22-r29` |
| `curl /assets/fonts/aku-sign.woff2` | 200 `font/woff2` 2336 B（内嵌 + 热点门户下都能取） |
| 1400px 桌面 | 署名在左、版本介绍按钮在右同一行；草书笔锋正常、无字回退成印刷体，金色渐变可见 |
| 390px 手机 | 署名与按钮同一行、按钮紧跟署名，不再被溢出顶出去；草书 17px 未溢出不折行 |
| 深色主题 | 暗部提亮一版金色，草书笔画清晰 |
| 单元测试 | `TestFooterSignature` 通过 |

## M22-r30：EQ 不再「一开就小一截」（2026-12-08）

用户反馈：**只要选了 EQ，不管哪种预设，声音都低好几个分贝**。这不是错觉，是 `akuplayer.c`
里那条「静态 headroom」写死了。

### 1. 根因：按最大正增益整体预衰减

M21-r9 为了防 boost 削波，算了个 `calc_headroom()`：取十段里最大的正增益，再加 1.5dB 余量，
**整条链路统一乘这个衰减**。于是每个预设一开就先掉这么多：

| 预设 | 最大正增益 | 旧版固定衰减 |
|---|---|---|
| 流行 | +4 | −5.5 dB |
| 爵士 / 古典 / 人声 / 夜间 | +5 / +5 / +5 / +3 | −6.5 / −6.5 / −6.5 / −4.5 dB |
| 摇滚 / 电子 | +7 | −8.5 dB |
| 重低音 / 高音增强 | +9 | −10.5 dB |
| 平坦 | 0 | 0（整条旁路） |

也就是说 `平坦 → 重低音` 会瞬间掉 10.5dB，`平坦 → 流行` 也掉 5.5dB。当时这么做的理由是
「满幅信号 boost 后削波率 72.3%」，但代价是**安静段也一起被压**，用户听到的就是「声音变小了」。

### 2. 改法：去掉预衰减，EQ 之后接软膝峰值限幅

`eq_apply()` 不再乘 `eq_gain`，处理完十段后走 `lim_apply()`：

- 峰值包络：瞬时上升 / 120ms 释放，取左右声道最大值（联动，避免声像偏移）；
- 限幅门限 `LIM_CEIL = 0.90`（−0.9dBFS，给重采样的采样间过冲留余量）；
- 增益下压 2.5ms（快，咬住峰值）、回升 300ms（慢，不抽气）；
- 末端 `lim_soft()`：0.95 起的有理式软膝，一阶导在拐点连续、上限渐近 1.0，
  **任何输入都不会出现硬削**（DAC 前面再加保险）。

平稳段增益恒为 1.0，所以平均响度基本等于平坦；只有真峰值过线时才瞬时收一下。

### 3. 实测（48kHz 立体声粉红噪声，峰值压到 0dBFS，RMS −11.53dBFS）

用 `AUKU_DUMP` 把实际要送 DAC 的 F32 PCM 落盘，设备端 Python 算 RMS / 峰值：

| 预设 | 旧版（推算） | 新版实测 RMS | 相对平坦 | 峰值 | 过 1.0 样本 |
|---|---|---|---|---|---|
| 平坦 | −11.53 | −11.53 | 0 | 0.00 dBFS | 0 |
| 人声 | −18.0 | −11.26 | **+0.27** | −0.10 | 0 |
| 夜间 | −16.0 | −10.99 | **+0.54** | −0.13 | 0 |
| 流行 | −17.0 | −10.86 | **+0.67** | −0.08 | 0 |
| 摇滚 | −20.1 | −10.59 | **+0.94** | −0.08 | 0 |
| 高音增强 | −20.7 | −10.20 | **+1.33** | −0.11 | 0 |
| 重低音 | −20.6 | −10.07 | **+1.46** | −0.07 | 0 |

原来掉 4.5~10.5dB，现在**各预设与平坦的差都在 1.5dB 以内**（正增益预设还略响一点，
因为 boost 本身增加了能量），且没有样本超过 1.0。

### 4. 顺手修的三件事

1. **`eq.txt` 每 400ms 白算一遍系数**：`reload_eq()` 在 `g_strstrip()` **之前** `strcmp`，
   行尾那个 `\n` 让每次读都「内容变了」→ 2.5 次/秒重算 10 组 biquad。改成先 strip 再比。
2. **切预设「咔」一声**：原来直接换系数。现在 `eq_target_db[]` 存目标值，`eq_ramp_step()`
   按 buffer 帧数在 ~150ms 内插值（biquad 状态连续、系数平缓变化）。440Hz 正弦实测
   连续切 重低音 → 平坦 → 人声 → 流行，最大逐样本跳变 0.039（正弦本身斜率 0.017），无爆音。
3. **EQ 总开关**：`eq.json` 加 `disabled`（缺省 false，旧文件兼容）。关掉时往 `eq.txt` 写十段 0，
   `akuplayer` 看到全 0 就旁路，**曲线保留**；选预设 / 拖滑块自动恢复启用。

### 5. 新增五套预设 + 面板

`internal/music/eq.go` 新增 `嘻哈 / 重金属 / 民谣 / 播客·有声书 / 影院`（共 15 套）。
前端（`index.html`）：预设行加「启用」勾选框、十段曲线缩略图（SVG，`-24~+12dB` 映射到 46px），
关闭时曲线与滑块一起变淡；底部说明改成「峰值超过 0dB 时自动限幅，所以各预设响度与平坦基本一致」。

### 6. 编译坑：必须带 NEON 标志

设备端 `gcc` 默认是 VFPv3-D16，`#if defined(__ARM_NEON)` 不成立，EQ 会掉到标量路径：

```sh
gcc -O2 -march=armv7-a -mfpu=neon -mfloat-abi=hard \
    -o akuplayer akuplayer.c $(pkg-config --cflags --libs gstreamer-1.0) -lm
```

同一段粉红噪声、同一个重低音预设，fakesink 实时播放 8 秒：
带 NEON `user 1.44s`，不带 `2.61s`（EQ 部分 CPU 差 2.5 倍）。旧 r29 二进制 `user 1.35s`，
所以新增的限幅器只多了约 6% 播放 CPU。

### 7. 真机验证（192.168.0.108）

| 场景 | 结果 |
|---|---|
| 各预设响度 | 见第 3 节表：与平坦差 ≤1.5dB，无样本过 1.0 |
| 热切预设 | 正弦播放中连切 4 次，`max_step 0.039`、无爆音、进程不退出 |
| 频谱 | 新二进制播放时 `/dev/shm/aku-spectrum` 序号持续递增，停止后归零 |
| CPU | 真机 `top` 采样 20~25%（含 WAV 解码 + EQ + 限幅 + 频谱），与 r29 同档 |
| 接口 | `GET /api/music/eq` 返回 15 套预设；`POST {"enabled":false}` 后 `eq.txt` 全 0、曲线还在 |
| 回退 | 设备端保留 `bin/akuplayer.r30.bak`（r29 二进制），换回即恢复旧响度策略 |

产物：`dist/akucenter-m22-r30-armv7l.tar.gz`（11.8MB，含 NEON 版 `bin/akuplayer` 25052B，
md5 `c3d06469…`）。

## M22-r31：Drown 为什么「一下有声音一下没有」（2026-12-08）

### 1. 现场看到的东西

用户点了一首 master 档位的《Drown》，播放时断时续，隔几秒静一下。

设备侧实测（192.168.0.108）：

| 观测点 | 数值 | 说明 |
|---|---|---|
| WiFi 链路 | 72.2 Mbit/s，signal −41 dBm | 射频层没问题 |
| 网易直链单独下载 | 3.72 MB/s（约 30 Mbit/s） | 出口带宽也够 |
| 曲目大小 / 时长 | 149.8 MB / 185 s ≈ 6.4 Mbit/s | 母带 192kHz/24bit FLAC |
| ALSA 实际参数 | `rate: 192000`、S32_LE | 解码器把母带原样送到 DAC |
| akuplayer CPU | 62~67%（EQ 开） | 单核 ARMv7，只有一个核 |
| `/dev/shm/aku-cache` | 5 个文件共 159 MB（248 MB 盘的 75%），**全都没有 `.done`** | 全是下了半截的失败残留 |
| 回环 socket | `127.0.0.1:50148 Recv-Q 3.8 MB` | 播放器收得慢，数据在缓冲里堆着 |
| 上游 socket | `116.31.102.58:80 Recv-Q 2.8 MB` | 代理侧被下游背压 |

### 2. 根因：整首缓存的「超时回退」把两条下载叠在一起

`cache.go` 的策略是「整首下载完才起播」（r16 改的，为了防止 FLAC demuxer 读到预分配的零空洞卡死）。
对 149 MB 的母带，按 3.7 MB/s 要 **40 秒**才能下完，用户点歌后干等；更糟的是：

1. `waitDone(120s)` 超时 → 回退 `http://` 流播；
2. **但 download goroutine 没有停**，它还在全速拉同一首 149 MB；
3. 于是「播放流」和「缓存下载」抢同一条 WiFi 出口，播放流时快时慢；
4. 每 400ms 预取又开始拉下一首，进一步抢带宽与单核 CPU。

听到的就是：断一下、缓过来、再断一下。

配合两个放大器：

- 失败的半截文件没人删（`download` 用 `Truncate` 预分配，Size 看起来永远是完整长度）。
  5 首失败残留 159 MB，把 248 MB 的 `/dev/shm` 吃到 75%，后续缓存写失败 → 更多回退。
- `alsasink` 只有 200ms 缓冲。192kHz 下这只有 38400 帧，单核上 `akuplayer`（50%+）
  和 `akucenter`（16%）抢 CPU，任何几十毫秒的调度抖动都能把缓冲抽干。

### 3. 改法

| 改动 | 位置 | 作用 |
|---|---|---|
| 单曲 >80MB 不做整首缓存，直接流播 | `cache.go` `cacheHugeBytes` | 不再让用户干等 40 秒，也不会超时回退 |
| 回退流播时 `entry.abort()` 关掉在途响应 | `music.go` + `cache.go` | 后台下载立刻停，不再和播放流抢带宽 |
| 失败 / 取消的条目立即删文件，且不占缓存名额 | `cacheEntry.fail()` / `cleanup()` | 半截文件不再堆在 `/dev/shm` |
| 预取深度 4 → 3，`huge` 条目不重试 | `cache.go` | 少一路后台负载，不对同一首反复探测 |
| `alsasink` buffer 200ms → 400ms | `akuplayer.c` | 抗单核调度抖动，暂停/切歌只多等约 200ms |
| 处理采样率封顶做成开关 `AUKU_MAX_RATE` | `akuplayer.c` | 默认不设限，排查时可现场对比 96k |

### 4. 一个反直觉的实测：降采样反而更贵

原本打算把 192kHz 降到 96kHz，让 EQ 的计算量减半（十段最高 15.36kHz，Nyquist 48k 足够）。
真机实测（192kHz 立体声，EQ 重低音 9dB，`fakesink` 实时播放 3.2 秒）：

| 配置 | user 时间 | real |
|---|---|---|
| 192k 直通（不降采样） | 2.16 s | 4.54 s |
| 降到 96k，audioresample quality 0 | 2.16 s | 4.55 s |
| 降到 96k，quality 2 | 2.55 s | 4.53 s |
| 降到 96k，quality 4 | 3.71 s | 4.54 s |
| 降到 96k，quality 8 | 6.76 s | 7.54 s |

单核上 `audioresample` 的开销比省下的 EQ 还多，quality 8 直接跑不进实时。
所以**默认不降采样**，把这条路留成 `AUKU_MAX_RATE=96000` 开关。

### 5. 真机验证

| 场景 | 结果 |
|---|---|
| 本地 192kHz/60s + EQ 重低音，ALSAsink | CPU 55%，`avail` 稳定 5800~7100 帧（缓冲常驻约 370ms 深），无 underrun |
| 同一文件走 http:// 流播（souphttpsrc） | CPU 57%，`avail` 稳定 5900~6300，无 underrun |
| 44.1kHz 无损走缓存 file:// | CPU 15%，`avail` 1400/17640（≈370ms） |
| 失败缓存清理 | `/dev/shm` 从 75% 回到 1%，目录里不再有半截 `.bin` |
| 回退流播 | 后台下载被 `abort` 掐断，不再出现「播放 + 下载」双 socket 抢带宽 |

产物：`dist/akucenter-m22-r31-armv7l.tar.gz`（`bin/akuplayer` 25152B，
r31 打了 `AUKU_BUFFER_MS` 特征串，安装自检据此判定版本）。

### 6. 回退

- 播放器：设备端保留 `bin/akuplayer.r30.bak`（r30 二进制，200ms 缓冲 + 整首缓存策略）
- 整机：`/opt/aku/akucenter/rollback.sh`

## M22-r32：正在播放卡片显示歌曲参数（2026-12-08）

用户要求：卡片上那行「未知歌手 · 网易云 母带」旁边，把这首的音频参数也显示出来。

### 1. 显示什么、从哪来

一行小字，跟在专辑行下面：

```
FLAC · 无损 · 44.1kHz · 16bit · 849kbps · 19.6MB
FLAC · 无损 · 192kHz · 24bit · 3.6Mbps · 5.2MB
MP3 · 44.1kHz · 320kbps · 9.4MB
```

全部来自**真实头部解析**，不是音源脚本声明的档位（这两者经常不一致，
r32 实测这首《Drown》`quality=master` 实际拿到的是 44.1kHz/16bit FLAC）：

| 字段 | 来源 |
|---|---|
| 编码 | `fLaC` 魔数 / MPEG 帧头 / `OggS` / `ftyp` / ADTS |
| 采样率、位深、声道 | FLAC STREAMINFO（20bit 采样率 + 3bit 声道 + 5bit 位深） |
| 码率（有损） | MP3 帧头 bitrate_index 查表 |
| 码率（无损） | `文件大小 × 8 ÷ 时长` —— FLAC 头里没有「码率」这种概念 |
| 文件大小 | HTTP `Content-Range` 的 total；命中缓存时取 `stat` |

### 2. 探测时机

`Play` 起播后 **1.2 秒**才异步探（`probeSpec`）：

- 起播瞬间最缺带宽（150MB 母带边下边播），这 128KB 的探测放在出声之后，
  用户感知不到；
- **命中缓存就直接读本地文件头**，0 网络请求（`origin: cache`）；
- 代次校验：期间切歌 / 停止就丢弃结果，不覆盖新歌；
- 拖动进度条复用已探到的值（`Seek` 里把 `Audio` 带进新 State）。

只在真探到数据时才写 `State.Audio`，前端拿不到就整行隐藏 —— 不显示 0kHz
这种假数据。鼠标悬停会说明「取自本地缓存文件头 / 远端音频头」。

### 3. 踩到的四个坑（都记在这里，避免下次重踩）

1. **代次传错，永远探不到**：`Play` 里 `gen := p.seq` 之后 `launchLocked`
   又 `p.seq++` 并返回新 seq。`probeSpec(gen, ...)` 的校验必然失败，真机首测
   `audio` 一直是 null。改成传 `launchLocked` 返回的 `seq`。

2. **`parseFLAC` 位深一直是错的**：原来写
   `bps = ((s[12]&1)<<7) | (s[13]>>1)`，`s[13]` 多移了 3 位 —— 真实
   44.1kHz/16bit 文件算出来是 **121bit**。这个字段以前只参与「档位并列时
   选源打分」，从没显示给用户，所以一直没暴露。正确是
   `((s[12]&1)<<4) | (s[13]>>4)`。原测试数据的字节也是按错公式造的，
   一并换成真实文件头 `0A C4 42 F0`（44.1k/16/2）和 `2E E0 03 70`
   （192k/24/2）。

3. **FLAC 被误判成 MP3**：`sniff()` 原先先扫 MPEG 帧同步。FLAC 是压缩数据，
   128KB 里出现一次 `FF Ex` 伪同步的概率不低，一旦命中就把采样率/位深写成
   随机值。改成先认容器魔数（fLaC / OggS / ftyp / ADTS），最后才扫 MP3。
   顺带修了 `sniffContainer` 的 AAC 判断：原来 `b[1]&0xF0==0xF0`，把 MP3 的
   `FF FB` 也当成 ADTS（ADTS 的 layer 恒为 0，只能是 `F0`/`F1`）。

4. **前端函数名撞车**：参数行的大小格式化叫 `fmtBytes`，而网络页早有一个
   同名函数（1024 进制、带空格）。JS 函数声明提升，后者覆盖前者，真机上
   显示成 `5.17 MB`。改名 `fmtAudioSize`，并改用十进制（1MB=10^6），
   和网易标的「149.8MB 母带」口径一致。

### 4. 真机验证（192.168.0.108）

| 场景 | 结果 |
|---|---|
| 《Drown》master（命中缓存） | `flac / 44100 / 16bit / 849kbps / 2ch / 无损 / 19.6MB / cache` |
| 本地 192kHz/24bit FLAC（5.4MB） | `flac / 192000 / 24bit / 3614kbps / 2ch / 无损 / 5.2MB / cache` |
| `/api/music/probe` 对新上传 flac | `size` 与文件字节数一致（Content-Range 解析正确） |
| 桌面 1240px 与手机 390px | 单行显示、金色高亮「FLAC / 无损」、无溢出（390px 时行宽 249px） |
| 切歌 / 停止 / 拖动进度条 | 欠一首时该行自动隐藏，切歌后重新探测并刷新，拖动不丢 |

产物：`dist/akucenter-m22-r32-armv7l.tar.gz`（12.35MB，`bin/akucenter`
md5 `305f6a8b…`）。改动：`internal/music/probe.go`、`music.go`、
`internal/webserver/assets/index.html`、`music.js`，新增
`internal/music/probe_r32_test.go` 与 `TestAudioSpecPanel`。

回退：`/opt/aku/akucenter/rollback.sh`（前后端在同一个二进制里，一起回退）。

## 后续规划（M23+）

`[]Page` 动态页面让「只有 4 页」的硬编码限制消失；再把 `aku-web` / `AKUBox` 的 API 收口进同一进程、端口统一到 :80；以及给机器人加触摸以外的第二种输入（声控 / 手机端互动）。音色如果还要再真，得引入一个几百 KB 的轻量 TTS 或预录音素库，届时再评估。表情这边下一步是「组合式」：把道具和五官拆成可自由搭配的部件，让用户自己捏表情，而不是只能用内置的 60 套。

