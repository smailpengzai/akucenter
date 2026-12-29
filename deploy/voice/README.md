# akuzhi —— 用 Go 重写的小智语音助手

替代 `/opt/aku/xiaozhi/` 下的三个闭源进程（`XIAOZHI_AI_MAIN/_GUI/_SOUND`）。
目标只有一句话：**用嘴把 akucenter 现有的功能都使唤一遍**，一问一答。

原厂那套还留在原地没动，随时能回退。

## 一、为什么重写

现场取证（2026-12-09，`/opt/aku/xiaozhi/log`）：

| 现象 | 原厂 | 现在 |
|---|---|---|
| 播放 | `XIAOZHI_AI_SOUND` 满屏 `Playback error: Broken pipe`，声卡被 GStreamer 占了就再也不出声 | 与音乐共用一张卡，靠「TTS 前先让音乐闭嘴」解决 |
| 屏幕 | GUI 直接写 `/dev/fb0`，akucenter 必须整个让出屏幕 | 不画屏，页面照常轮转 |
| 服务端 | `wss://api.tenclass.net/xiaozhi/v1/`，`Bearer test-token`（实测**能识别能合成**，日志里 320 条 tts） | 同一套官方接口，OTA 会自己取 token |
| 能力 | 只上报 `Speaker/Backlight/Battery` 三个 IoT 描述 | 六个能力组，官方云真的会下发 `Music.Play` 这类命令 |

## 二、结构

```
              ┌──────────── 官方云 api.tenclass.net ────────────┐
              │  ASR  →  LLM(+工具调用)  →  TTS(24k opus)        │
              └───────▲──────────────────────────┬──────────────┘
                opus 16k│                        │opus 24k
              ┌────────┴────────────────────────▼──────────┐
              │ cmd/akuzhi          （Go，~7MB，零 CGO）    │
              │   ├ internal/voice/client.go  WS/状态机     │
              │   ├ internal/voice/tools.go   文本→意图      │
              │   ├ internal/voice/api.go     调本机 /api/*  │
              │   └ voice.Audio ──stdin/stdout 帧协议──┐     │
              └───────────────────────────────────────┼─────┘
                                                      ▼
                              bin/akuzhi-audio （C，15KB）
                              ALSA hw:0,0 + libopus
                              录音 16k/60ms ↑   TTS 24k ↓
```

要点：

- **音频不用 GStreamer**。真机微基准（单核 Cortex-A7 1.008GHz）：

  | 链路 | 单核占用 |
  |---|---|
  | GStreamer `alsasrc ! opusenc` 16k | 65% |
  | GStreamer 同上 24k | 72% |
  | 本方案 libopus 全带 | 26% |
  | 本方案 libopus **中带**（默认） | **24%** |
  | 本方案 libopus 窄带 | 15% |

  编码复杂度（0~9）在这颗 CPU 上几乎不影响耗时，**带宽**才是杠杆：
  全带 15.6ms/帧 → 中带 11.3ms → 窄带 8.3ms（60ms 一帧）。

- **不引入 CGO**。Go 侧交叉编译保持 `CGO_ENABLED=0`，二进制 7MB；
  音频桥是独立 C 进程，设备端 `gcc` 原生编译（依赖现成的 `libasound` `libopus`）。

- **半双工**。`sun4i-codec` 只有一张卡、playback 独占，所以：
  触发时先暂停音乐 → 开麦 → TTS 播完 → 再执行「点歌/电台」这类出声动作 → 需要的话恢复音乐。
  TTS 一开始还会立刻关麦（喇叭贴在麦克风上，不关就会把自己的回答再识别一遍）。

- **两条执行路径，服务端优先**。
  实测官方云会按我们上报的 descriptors 下发 iot 命令，比如「下一首」→ `Music.Next`。
  本地关键词路由（`tools.go`）是兜底：给服务端 1.5 秒，它动手了本地就不重复执行。

## 三、能做什么（L3）

| 说法 | 谁执行 | 实测 |
|---|---|---|
| 下一首 / 上一首 / 换一首 | 服务端 `Music.Next` | ✅ 通过 |
| 暂停 / 停止播放 | `Music.Pause/Stop` + 本地 | ✅ 通过 |
| 音量调到 30 / 大一点 / 静音 | `Speaker.SetVolume` | ✅ 30 → 18/63（百分比换算） |
| 屏幕亮一点 / 调到 80 | `Backlight.SetBrightness` | 逻辑已接 |
| 回到时钟 / 黑屏 / 宠物页 | `Screen.SetPage` | ✅ 通过 |
| 播放周杰伦的晴天 | `Music.Play` → 本地 search+resolve 兜底 | ✅ 通过（会挑有源的同名版本） |
| 打开电台 / 听广播 | `Radio.Open` | 逻辑已接 |
| 摸摸它 / 喂它 | `Pet.Interact` | 逻辑已接 |
| 磁盘还剩多少 / 现在什么状态 | **本地**（服务端不认识这类查询） | ✅ 执行，屏外日志可见 |
| 今天天气 | 本地读天气缓存 | 逻辑已接 |

已知短板：

1. **查询类回答会不准**。服务端不知道我们查到了什么，它会说「我这边查不了磁盘」。
   设备端动作是真的执行了（`journalctl -u akuzhi` 能看到完整状态行），只是嘴对不上。
   要根治只能自建服务端（MCP 里带返回值），那是下一步。
2. **没有唤醒词**。sherpa-onnx 没有 armv7 预编译库，KWS 常驻这一颗核又太贵。
   入口是电源键第三次单击（`/api/xiaozhi/next`）。
3. **环境噪声会被误识别**。Mic1 Boost 现在是 35dB，静音段 rms 约 −22dBFS，
   服务端偶尔把噪声断成「关闭一」这种。要稳可以把增益降到 0 档或软件衰减 0.3。
4. **官方云 `test-token`** 是弱校验，随时可能改规则。失败时会回落默认地址，不会崩。

## 四、装 / 卸

```bash
# 装（二进制要已在 /opt/aku/akucenter/bin/）
bash /opt/aku/voice/install-voice.sh

# 看状态
bash /opt/aku/voice/install-voice.sh --status

# 卸（原厂小智不受影响）
bash /opt/aku/voice/install-voice.sh --remove
```

装完后：

- `systemctl status akuzhi` —— 常驻，断线自动重连
- `curl -X POST 127.0.0.1:8099/ask?async=1` —— 触发一次问答（按键走的就是这条）
- `curl 127.0.0.1:8099/state` —— 连接/忙碌/上次识别/上次回答

回退原厂：`install-voice.sh --remove`，然后 akucenter 启动参数加 `-voice-url ""`，
电源键第三站就回到原来的「拉起 `/opt/aku/xiaozhi/xiaozhi.sh`」。

## 五、调试

远程验收最省事的办法是**假麦克风**：往 `/opt/aku/akucenter/akuzhi.env` 写一行

```
AKUZHI_FAKE_MIC=/tmp/v/say_next.wav
```

再 `systemctl restart akuzhi`。之后每次触发都会把这段 16k/单声道/S16 的语音
从头播一遍当输入，不用对着设备喊。

音频桥单独调试：

```bash
# 录 5 秒上行 opus，打印帧数/码率/进程 CPU
python3 /tmp/akuzhi_test.py 5
```

生成测试语音（家里有网就行，微软在线引擎，免费）：

```python
python -m pip install edge-tts
python -c "import asyncio,edge_tts as e; asyncio.run(e.Communicate('下一首','zh-CN-XiaoxiaoNeural').save('say_next.mp3'))"
gst-launch-1.0 -q filesrc location=say_next.mp3 ! decodebin ! audioconvert \
  ! audioresample ! audio/x-raw,format=S16LE,rate=16000,channels=1 \
  ! wavenc ! filesink location=say_next.wav
```

## 六、改音频参数

`akuzhi.service` 的 `-bw` 参数：

| 值 | 带宽 | 单核 | 适用 |
|---|---|---|---|
| `nb` | 4 kHz（电话音） | 15% | 只求省 CPU |
| `mb` | 8 kHz（默认） | 24% | 语音识别够用 |
| `wb` | 16 kHz | ~30% | 音质更好，代价明显 |
| `full` | 全带 | 26%+ | 不建议，单核吃不消 |

编码复杂度固定 3（在 A7 上没有可见收益差异），码率 16 kbps。

## 七、文件和版本

| 路径 | 说明 |
|---|---|
| `internal/voice/` | Go 侧：协议、WS、意图、API |
| `cmd/akuzhi/` | 入口，交叉编译 `GOOS=linux GOARCH=arm GOARM=7 CGO_ENABLED=0` |
| `deploy/native/akuzhi-audio.c` | 音频桥，设备端 `gcc -march=armv7-a -mfpu=neon -mfloat-abi=hard` |
| `deploy/voice/akuzhi.service` | systemd 单元 |
| `deploy/voice/install-voice.sh` | 安装 / 卸载 / 状态 |

音频桥**必须带 NEON 标志**编译，否则 `__ARM_NEON` 分支不成立、走标量路径
（和 akuplayer 的 EQ 是同一个坑）。

## 八、免按键：开口即应（r34）

不按键也能唤醒。音频桥待机时常驻做能量 VAD：

| 参数 | 值 | 依据 |
|---|---|---|
| 门限 | 帧 RMS > 底噪×2.2（下限 600 / 上限 6000） | r35 改自适应：真机人声只有 1100~1400，写死 4500 永远过不去 |
| 确认 | 连续 4 帧（240ms） | 电气脉冲多为单帧（峰值可到 16000），连续 4 帧能过滤 |
| 冷却 | 4 秒 | 一次问答结束后不会立刻重复触发 |
| 预缓冲 | 前 600ms 补发 | 确认要 240ms，不补的话「下一首」这种短指令开头会被切掉 |

三个必须知道的约束：

1. **音乐播放中 VAD 自动关闭**。喇叭和麦克风在同一个盒子里，放歌时麦克风
   收到的是音乐本身，开着 VAD 会「一放歌就自己问一句」。`watchVAD` 每 3 秒
   查一次 `/api/music/status`，一响就关、停了再开。
2. **TTS 播放期间也不会触发**。C 侧每收到一个 `P`（TTS）帧就刷新
   `last_play_ms`，900ms 内不判 VAD —— 否则会把自己的回答再识别一遍。
3. **门限是自适应的**。噪声底「快降慢升」跟踪，门限 = 底噪×2.2，夹在
   600~6000 之间。安静房间底噪实测 ≈210，门限落在 600；开着空调风扇的
   房间底噪抬到 500 时门限自动到 1100，不会一直自己触发。硬件增益调不动
   （Mic1/Mic2 Boost 从 1 拉到 3，即 0→41dB，录音电平一点没变），所以灵敏度
   只能在软件这边给；还不够就抬 `AKUZHI_UP_GAIN`（上行软件增益）。

四个麦克风的真相：这颗 `sun4i-codec` 只有**一路 ADC**，采集通道上限是 2（
`arecord --dump-hw-params` 显示 `CHANNELS: [1 2]`），但左右声道相关系数
**0.9938** —— 说明 4 个麦克风在硬件上是模拟并联/求和，驱动看不到 4 路独立
信号，软件层面无法做波束成形或分路降噪。要真正利用 4 麦，得改硬件（换带
多路 ADC 或 I2S 数字麦克风的方案），不是软件能补的。

## 九、「喊了没反应」的三个真因（r34 已修）

| 现象 | 根因 | 修法 |
|---|---|---|
| 喊「小智小智」没反应 | 从来没有唤醒词实现，只支持按键 | 加能量 VAD，开口即应 |
| 按键了也没反应 | 系统音量 2/63（−61dB），等于静音 | 恢复到 45 |
| 偶尔按了没反应 | 官方云每 60 秒掐一次连接，重连要 1 秒 | 重连 300ms；触发时若没连上先等 4 秒 |
| 识别不出来 | `onVoice` 在读循环里同步跑 `Ask`，把读循环卡死 18 秒 | 改异步 `go c.Ask()` |

## 十、r35：r34 的「开口即应」其实一直在空转

r34 交付后真机复现「喊小智完全没反应」。逐层测下来是三个叠在一起的问题：

| 现象 | 根因 | 修法 |
|---|---|---|
| 聊过一次之后再也喊不动 | `ttsOn` 只在收到 `tts/start` 时置 true，`finishAsk()` 从没复位 | `finishAsk()` 里一并清 `ttsOn` / `lastA`；断线重连时也清 `busy` / `ttsOn`（云侧 60s 必断，不清就永久卡死） |
| 从第一次就喊不动 | 门限写死 4500，真机人声 60ms 帧 RMS 只有 1100~1400 | 改自适应噪声底（底噪×2.2，600~6000） |
| 开机/重连时自己问一句 | ALSA 刚 open 有一下满量程爆音（单帧 RMS 16016） | 采集线程启动后 1.5 秒内不判 VAD |
| 答完一秒钟又被自己的喇叭唤醒 | `last_play_ms` 在「出队」时就刷新，不反映真正出声时刻 | 改成写进声卡之后再刷新，保护窗口 900ms → 1200ms |

实测数据（音量 45，环境底噪 205~220）：

| 来源 | 60ms 帧 RMS |
|---|---|
| 环境底噪 | p50 210 / 峰值 340~480 |
| 用户正常说话（1~2 米） | 1100~1400 |
| 本机喇叭放语音（10cm） | 中位数 2100 / 峰值 16000 |
| 旧门限 4500 | 人声一帧都过不去 |
| 新门限（自适应） | 600（底噪 210×2.2=462 → 夹到下限） |

两个环境变量（写在 `/opt/aku/akucenter/akuzhi.env`，改完
`systemctl restart akuzhi` 生效）：

| 变量 | 作用 |
|---|---|
| `AKUZHI_VADDBG=1` | 每 5 秒把「底噪 / 门限 / 5s 峰值」打进 journal，按现场调门限用 |
| `AKUZHI_UP_GAIN=2` | 上行 PCM 软件增益（硬限幅），远场声音小、识别不准时往上加，1 为关闭 |

排查口径：`journalctl -u akuzhi -f | grep vad`。看到 `[vad] 底噪=x 门限=y
5s峰值=z` 就说明 VAD 在跑；人说话时 `z` 明显大于 `y` 却不出 `命中`，是确认
帧数/冷却的问题；`z` 本身就低于 `y`，就抬 `AKUZHI_UP_GAIN` 或等门限降下来。

## 十一、r36：点歌的两套曲库 + 抢喇叭

### 为什么「页面都提示音乐了，小智却说没有这首歌」
云端（官方 xiaozhi 服务）自带一套音乐搜索，库很小、匹配也差：
搜「晴天」能给出《好天气》，搜「屠洪刚」「林子祥」直接回「没有这首歌」，
而且会把 `% search_music...` 这种工具名当句子念出来。本地五家曲库（网易 /
QQ / 酷狗 / 酷我 / 咪咕）反而点得中 —— 于是屏幕在放，嘴里在否认。

v1 协议没有「工具结果回传」的通道，云端不知道本地已经点上了。所以点歌
改成本地接管：

| 环节 | 行为 |
|---|---|
| 识别文本命中点歌 | `Outcome.LocalOnly = true` |
| 立即 | 设 `muteUntil`（4 秒内 TTS 帧一律丢弃）+ 发 `{"type":"abort"}` + `finishAsk()` 本地收尾 |
| 然后 | 直接跑本地 `PlayByName`，不再等云端回答 |

代价：本地也搜不到时不会有人说话，只有页面卡片报错。这是有意的取舍 ——
宁可安静，也不要听见一句和屏幕相反的结论。

### 为什么经常「页面显示在播，其实没声音」
`akuplayer` 起播失败时退出码 5，对应 `gst_element_set_state(PLAYING)`
返回 FAILURE —— 声卡 playback 是独占的，而语音桥把 `hw:0,0` 一直占着：

```
$ aplay -D hw:0,0 x.wav
aplay: audio open error: Device or resource busy
```

修法两条（互相兜底）：
1. 播放线程 `queue_pop_wait(800)`，800ms 没新帧就 `drain + close`，自动让出；
2. Go 侧开音乐前发控制码 7（`Audio.Release()`），C 侧 `queue_flush()` +
   立刻 `release_playback()`，`after()` / `finishAsk()` 的待执行动作前都会调。
   本地点歌正好发生在 TTS 刚结束时，光靠 800ms 超时来不及。

### 附带的歌名清理
- `songName()` 循环剥掉「播放 / 来一首 / 一首 / 首」和「的歌 / 歌曲」，
  ASR 重复动词（「播放播放周杰伦的晴天」）也能剥干净
- `rankCandidates()` 按「查询词里提到的歌手」重排，标题带「原唱 / 翻唱 /
  cover」的降 3 分 —— 点周杰伦的晴天不会再先试 RyaVocal 的翻唱

## 十二、r37：聊天页 —— 连续对话 + 歌放完接着说

r36 之后又收回了「自动唤醒」（噪声误触发不值得），小智回到电源键那一站。
但「按一下问一句」不像聊天机器人，于是这一站改成**聊天页**：

```
时钟 ──电源键──> 机器人 ──电源键──> 聊天页 ──电源键──> 时钟
                                      │
                                      ├─ 静默 60 秒自动退出
                                      └─ 云端断链（>20 秒）自动退出
```

### 屏幕（162×132）

| 位置 | 内容 |
|---|---|
| 左上 | 小智头像，表情跟阶段走：在听=睁眼笑 / 思考=眯眼 / 说话=张嘴 / 音乐=闭眼 / 重连=横线眼 |
| 头像右 | 阶段（在听，请说 / 正在想… / 在回答… / 音乐播放中 / 重连中…）+ 「第 N 轮 · 静默 Ns」 |
| 中上 | 「你」这一句（ASR） |
| 中下 | 「智」这一句（TTS 文本） |
| 会话结束时 | 阶段位置显示结束原因（静默超时 / 云端连接断开 / 用户结束），1.5 秒后回时钟 |

短句一行；一行装不下就折两行（12→11→10pt 逐级降，仍装不下才省略号）。
聊天中不画「电源键退出」提示，那一行留给第二行字幕。

### 会话生命周期（`internal/voice/session.go`）

一次会话 = 反复 `Ask()`，轮间不重连，所以「说完→回答→再说话」只隔几百毫秒。

| 事件 | 行为 |
|---|---|
| 进聊天页 | `StartSession()`，静默计时从此刻起 |
| 每轮结束 | 有新识别就刷新静默计时；`now-lastSTMAt >= 60s` 就退出 |
| 单轮倾听上限 | 12 秒（比按键的 18 秒短，静默判定才够细） |
| 云端断链 | 60 秒一次的常规断连不算（300ms 就接回）；连续 20 秒连不上才退出 |
| 音乐在播 | 阶段切 `music`，不采集、不计静默；暂停超过 5 分钟算用户走了，退出 |
| 歌放完 | 自动回 `listening`，屏幕由 akucenter 切回聊天页 |

静默时长可用环境变量调（`/opt/aku/akucenter/akuzhi.env`）：

```
AKUZHI_SESSION_IDLE=90   # 秒，默认 60
```

### 「歌放完回聊天」是怎么接起来的

这条跨了两个进程，所以分三处：

1. `api.OnPlay`（akuzhi）：确认起播的瞬间，如果会话在跑，**立刻 `finishAsk()`**
   把正在听的那一轮收尾 —— 否则这一轮结束时 `Ask()` 会发现「音乐在播」
   再 `MusicPause()` 一次，刚起播的歌被按掉，页面在聊天页和音乐页之间来回跳。
2. `mp.OnChange`（akucenter）：`Playing` 变 true 就切音乐页；变 false 且当前是
   音乐页，看 `chatOn` —— 会话还在就回 `chat`，否则回 `clock`。
3. 会话轮询（akucenter，800ms 一次）：页面在 `chat`，或者「在 `music` 且会话还活着」
   时都继续拉 `/session`；后者保证 `chatOn` 不会停在旧值。

### 验过的路径（真机）

| 场景 | 结果 |
|---|---|
| 电源键两下进聊天页 | `station=chat`，会话自动开始，屏幕出头像 + 字幕 |
| 连续说话 | 每轮都识别、字幕实时更新，`rounds` 递增 |
| 静默（`AKUZHI_SESSION_IDLE=15` 验证） | 第 2 轮结束（24 秒）后关闭，`reason=静默超时` |
| 再按一次电源键 | 立刻 `page=clock`、`active=false`、`reason=用户结束` |
| 会话中点歌 | 阶段切 `music`、屏幕切音乐页、静默计时冻结 |
| 停歌 | 阶段回 `listening`、屏幕自动回聊天页接着聊 |
| akuzhi 不在 | 轮询 4 次失败（约 3 秒）后回时钟，不会把屏卡在聊天页 |


## 十三、r39：屏幕和会话「同一拍」出现、退出

r37 的聊天页和语音会话是两条独立的线：屏幕由电源键切页，会话由 akuzhi 自己
跑，中间只靠 800ms 轮询对齐。实测有三处不同步，最刺眼的一处是**退出后小智
还在说**：

```
12:01:55 [session] 会话结束：用户结束     ← 屏幕已经回时钟
12:01:57 [voice] 回答: 那你是打算玩法师还是刺客呀？
12:03:09 [voice] 回答: 拜拜啦～            ← 又说了 74 秒
```

### 四处改动

| 问题 | 根因 | 改法 |
|---|---|---|
| 退出后喇叭继续说话 | 下行链路只在「本地接管」时静音，会话结束后云端晚到的半句 / 告别语照样往声卡里灌 | readLoop 加闸门：**没有进行中的问答、也不在会话里 → 一帧都不播** |
| 会话结束那一拍还在响 | 队列里排着的 TTS 没人清 | `closeSession` 里 `abort` + `Flush`（C 侧 `snd_pcm_drop`，不是 drain） |
| 页面比会话晚 0.8~2.3 秒走 | 800ms 轮询 + 故意留 1.5 秒让人看退出原因 | 会话结束由 akuzhi **主动推** `POST /api/chat/closed`（带 seq），屏幕当拍切走；轮询降到 500ms 继续兜底 |
| 页面能脱离会话单独存在 | 页面不在 chat 时直接跳过轮询，会话能在时钟页自己聊到静默超时 | 轮询改成**始终跑**，两个方向都收敛：会话没了 → 页面走；页面走了 → 会话停 |

进页面这一侧也反过来做了：`Start` 先拿到真实状态（`phase=connecting`）再
`SetPage("chat")`，所以屏幕出现的那一刻麦克风已经开了；连不上就**不切页**，
不再出现「页面假装在听、其实 akuzhi 没起来」。

### 真机时间戳（akuzhi 日志已带毫秒）

| 方向 | akuzhi | akucenter | 差 |
|---|---|---|---|
| 静默超时退出 | `12:13:35.701182 会话结束` | `12:13:35.709028 推送回时钟` | **7.8ms** |
| 电源键退出 | `12:14:25.132778 会话结束` | `12:14:25.137081 推送回时钟` | **4.3ms** |
| 进聊天页 | `12:14:22.852680 会话开始` | `12:14:22.867592 进入聊天页` | **15ms** |

### 顺手加的两道闸

- **seq 对号**：每开一场会话 `seq+1`，akuzhi 推来的结束通知必须和屏幕当前
  这一场的 seq 一致。上一场的迟到通知不会把刚重进的聊天页踢回时钟
  （`{"ok":false,"seq":1}` 就是被丢掉的那条）。
- **孤儿会话**：页面已经不在聊天站（时钟 / 机器人 / 电台 / Web 手动切页），
  会话还活着就直接 `Stop` —— 麦克风不会在没人看着的时候继续听。

## 十四、r40：别拿半句话当歌名

现场原话是「放一首**比较激情**的歌来庆祝一下」，结果屏幕真放了一首《比较》。
日志把三处问题一次照出来了：

```
12:18:47.718  识别: 还好还好，那么放一首比较。      ← 断在这儿
12:18:47.726  本地意图: 点歌：比较                  ← 拿"比较"去搜
12:18:53.352  识别: 还庆祝一下王者打胜利了。        ← 后半句 6 秒后才到
```

### 三层根因

| 层 | 问题 | 后果 |
|---|---|---|
| 音频桥 | 上行尾巴 `TX_TAIL_MS` 只有 900ms。说中文时"想一下歌名"这种停顿轻松超过 1 秒，尾巴一过期我们就停止送帧，服务端听不到声音就判句尾 | 一句话被切成两段，前段只剩「放一首比较」 |
| 音频桥 | 尾巴过期后 `prebuf_freeze` 还挂着，这段音频**既不上行、也不进缓冲** | 停顿之后那半句直接进黑洞（「激情的歌来」整段消失，所以拼也拼不回来） |
| 本地意图 | 拿到「比较」照单全收，直接当歌名去搜 | 真放了一首叫《比较》的歌 |

### 改法

1. **尾巴 900ms → 1800ms**（`AKUZHI_TX_TAIL_MS` 现场可调）。判断句尾这件事
   交给服务端的 VAD，我们不替它断句。
2. **尾巴过期就放开预缓冲冻结**：停顿期的帧重新进 prebuf，下一句的字头不会丢。
3. **`plausibleSong()` 歌名可信度校验**：整词命中虚词表（比较/那个/一下/的歌…）、
   含风格词（激情/欢快/摇滚…）、以「的/了/吗」收尾、长度不足 2 字 —— 一律不点播。
4. **断句续接**：不合格的片段存进 `pending`（8 秒窗口）。下一段到了：
   - 不带播放动词 → 补回「放一首」拼起来再抽一次歌名（`播放周杰伦的` + `晴天`）；
   - 自己带播放动词 → 说明是独立一句，用它自己的，不拼；
   - 只续接一次，不往回存，避免和后面每句话越拼越长。

### 一个坑：可疑歌名不能「交回云端」

第一版的做法是「不像歌名就返回 false，让云端正常回答」，实测立刻翻车：

```
12:24:58 识别: 播放周杰伦的。
12:24:58 歌名不像话 "周杰伦的"，留作续接片段
12:25:00 回答: % self.music.search...        ← 云端把工具名念出来了
12:25:02 回答: 找到这几首啦：1. 发如雪 2. …   ← 接着念歌单
```

云端有 music 工具定义（我们通过 MCP 暴露的），但语音走 tenclass、MCP 接入点
属 xiaozhi.me，两端不互通，它就只会念调用名。所以可疑时改成**本地掐掉这一轮**
（`LocalOnly` + 空 `After`），提示只写在聊天页字幕上（`Outcome.Hint`），
并立刻进入下一轮听 —— 后半句还能靠 pending 拼回来。

### 顺手修的日志刷屏

音乐占着 `hw:0,0` 时，`open_playback()` 被 play_thread 每个循环调到一次，
每次都打一行「打开播放设备失败」——实测每秒几十条，把 journal 冲爆，
真正的识别日志都翻不出来。改成失败退避 300ms + 只在状态翻转时打一行。

### 实测

| 场景 | 结果 |
|---|---|
| 完整句「播放周杰伦的晴天」 | 点歌「周杰伦的晴天」，真播《晴天 (原唱 周杰伦)》 |
| 半句「播放周杰伦的」 | 拦住、存续接片段、字幕提示「歌名没听全，再说一次？」，不再念工具名 |
| 循环音频里跟着的「放播放中」 | 拦住，无点歌 |
| `go test ./internal/voice` | 13 个用例全过（新增 6 个：虚词、尾词、续接、动词优先、补动词、风格提示） |

### 按风格点歌：说清楚比瞎放强

「放一首比较**激情**的歌来庆祝一下」这类是风格描述，不是歌名。实测让曲库硬搜
毫无意义 —— 搜「激情」返回一首就叫《激情》的歌，搜「欢快」返回《猪猪侠》
《红色高跟鞋》。所以这类一律拒绝，但提示语要和「没听全」区分开：

| 情况 | 屏幕字幕 |
|---|---|
| 句子被切断（「放一首比较」） | 歌名没听全，再说一次？ |
| 说的是风格（「比较激情的」） | 说个歌名或歌手吧 |

两者的处理也不同：前者存 `pending` 等下一段拼回来，后者直接丢掉（它不是断句）。

真人说话这一路要现场确认：以前「放一首…（停顿）…激情的歌」会被切断，
现在 1.8 秒内的停顿都算同一句。如果还是断，把 `AKUZHI_TX_TAIL_MS` 加到 2500
（`/opt/aku/akucenter/akuzhi.env`，不用重编）。

## 十五、r41：小智点歌只放一首

现场：「让小智放一首歌，放完一首还在一直放。」日志里最后播到的是
《第16章 超乎意外的全垒打》（喜马拉雅有声剧）—— 显然不是用户点的。

### 根因：搜索结果被当成了播放队列

`PlayByName` 为了「取链失败能换候选」，把**整个搜索结果**塞进队列：

```go
return a.PlayResolved(list[0], list, 0)   // queue = 20 首搜索结果
```

这是为网页端设计的（用户看得见播放列表，连播合理）。但语音点歌没有列表可看，
播完一首 `planExit` 看到 `hasNext=true` 就自动续播下一首，一路播下去 ——
于是「放首周杰伦的晴天」变成了「听晴天 + 一首有声剧 + 一首 DJ 版 + …」。

### 改法：给播放器加「单曲模式」

| 位置 | 改动 |
|---|---|
| `music.State` | 新增 `SingleShot`，随状态一起回传（`single_shot`） |
| `music.Player` | `Play` 不变；新增 `PlayOnce`，内部 `play(..., once=true)` |
| `planExit` | `SingleShot` 时 `hasNext=false`、`nextIdx=-1`，播完不续播 |
| `/api/music/play` | body 新增 `single` 字段，true 走 `PlayOnce` |
| `voice.API` | `PlaySong`/`PlayResolved` 加 `once`；点歌、「下一首」全部传 true |

队列**仍然保留**（用户接着说「下一首」还能切），只是播完不再自作主张连播。
网页端点歌不带 `single`，行为不变。

### 一个连带修复

以前队列非空时永远走 `auto_next` → `connecting`，状态**永远到不了 `stopped`**，
所以 r37 那个「歌播完自动回聊天页」其实从来没触发过（因为歌从来没"播完"，
它只是接了下一首）。现在单曲模式会真正停在 `stopped`，这条路径才第一次走通。

### 实测

| 步骤 | 结果 |
|---|---|
| 小智点「播放周杰伦的晴天」 | `single_shot: true`，队列 3 首，播《晴天》 |
| 拖到 264s（总长 270s）后等 14s | `status=stopped`、`playing=false`、`auto_next=false` |
| 当前曲目 | 仍是《晴天》，没有跳到队列第 3 首 |
| `go test ./internal/music` | 新增 `TestPlanExitSingleShot`，全过 |

## 十六、r42：一直放《晴天》是怎么回事

现场：「为什么一直播放周杰伦的晴天」。查到的是**我上一轮测试留下的假麦克风**，
不是程序自己在循环。

```
12:54:34 [akuzhi-audio] 假麦克风 /tmp/v/say_song.wav，36870 帧
12:54:48 识别: 播放周杰伦的晴天。 → 点歌
12:55:11 识别: 播放周杰伦的晴天。 → 又点一次（重头播）
12:55:30 识别: 播放周杰伦的晴天。 → 又点一次
```

`/tmp/v/say_song.wav` 的内容就是这句点歌。而连接每 70 秒被云端断一次
（静默期完全不上行，`close 1005`），每次重连都新建一个音频桥子进程，
把头播一遍。

### 为什么删了环境变量还在生效

`akuzhi.env` 是 systemd 的 `EnvironmentFile=`，**只在服务启动时读一次**。
上一轮测试的顺序是「先写 FAKE_MIC → restart → 测 → sed 删掉」，
删的时候没有重启，主进程环境里那份还在，之后每次重连的子进程都继承它。
`grep -c FAKE akuzhi.env` 返回 0 也不能说明没问题 —— 要看子进程日志里
有没有「假麦克风 xxx 帧」。

**以后凡是改 `akuzhi.env`，一律 `systemctl restart akuzhi` 并回查子进程日志。**

### 顺带修掉四处「本地接管形同虚设」

| 问题 | 证据 | 改法 |
|---|---|---|
| 打了「本地接管」还在说 | 12:58:18 打完日志，云端继续说了 8 秒「《RISE》已经开始放了」 | `muteAndAbort` 加 `audio.Flush()`（`snd_pcm_drop` 立刻哑），只 abort 不清队列等于没掐 |
| 云端编造已播放 | 12:57:18「比较有战斗气息的音乐」→ 念 `% self.music.search...` → 宣称找到《RISE》→ 用户说「就放那首歌」→「《RISE》已经开始放了」，本地一首没播 | `hitStyleTalk()`：提到歌/音乐 + 强风格词，本地接管，字幕提示「我按歌名或歌手找，说个歌名吧」 |
| 「那首歌」被当歌名 | 12:57:54「就放那首歌」→ 搜出一首真叫《那首歌》的歌 | `songPronoun` 指代表，命中提示「说个歌名或歌手吧」，不搜 |
| 动词残渣当歌名 / 污染续接 | 假麦克风循环识别出「放播放。」「播放。」→ 拿「播放」去搜；「来一首歌」存下「歌」，下一句拼成「歌听歌」 | `pureNoise` 不入续接缓冲；`isNoiseText` 挡单字幻觉与无宾动词；`songCheck` 拒含动词短语的拼接结果 |

风格词表也补全了：战斗 / 热血 / 燃 / 动感 / 史诗 / 游戏 / 电竞 /
纯音乐 / 轻音乐 / 电音 / 说唱 / 民谣 / 古风 / 粤语 / 国语 / 高燃…

### 实测（真机，假麦克风 + 静置两路）

| 场景 | 结果 |
|---|---|
| 点歌「播放周杰伦的晴天」 | 一次点歌，接管后**零**「回答」日志（之前会继续念 8 秒） |
| 假麦克风循环出的「播放周杰伦的」「播放。」 | 全部本地拦住，不再念 `% self.music.search...` |
| 删 FAKE + 重启后静置 40 秒 | 0 识别、0 回答、0「假麦克风」日志 |

### 还没解决的

云端在音乐话题上的**幻觉**只能靠本地拦截减少，不能根治：语音走
`api.tenclass.net`，MCP 接入点属 `api.xiaozhi.me` 的 `agent_359044`，
两边不互通，云端手里只有工具定义、没有真正的执行结果。要根治得让语音
会话连到 xiaozhi.me 那侧（需要该 agent 的 WS 地址 + Token）。

## 十七、r43：能播就播，播不了让云端说人话

现场两句抱怨连着来：「为什么小智自己退出了」「为什么不给小智说没有搜索到音乐」。
查下去是同一件事的两面。

### 退出：60 秒静默，但他在等一首根本不存在的歌

```
13:16:02 进聊天页
13:16:07 识别: 小志小志          → 正常回答
13:16:16 识别: 首打游戏听的音乐   → 本地只弹了字幕，一个音都没出
13:17:19 会话结束：静默超时       ← 他等了 63 秒
```

用户听到的是「它答应了，然后什么都没发生，过一会儿屏幕自己退出」。

### 为什么本地不能「说出来」

设备上没有本地 TTS（espeak / flite / pico2wave 全无），只有 `aplay`。
所以本地接管 = 静音 + 字幕。歌放不出来时接管，用户听到的就是死寂 ——
比说错话还难受。

### 四处改动

| 改动 | 为什么 |
|---|---|
| **点歌前先预检取链**（`playable`） | 搜到 ≠ 放得出。实录搜「孤勇者」得到《孤勇者 (DJ Bo版)》和《孤勇者-双城之战主题曲》，取链都报「网易没有同一版本」；而 13:02 能播的《晴天 (原唱 周杰伦)》其实是搜索结果第 3 个。现在按预算逐首试，**确认放得出来才接管** |
| **放不了就不接管**，交回云端 | 云端这时没有音乐工具可用，只会说人话（「我这边没法直接放」「没找到这首歌」）—— 正好是用户想听到的 |
| **不再上报 Music 能力**（`descriptors`） | 根因：语音走 tenclass、MCP 接入点属 xiaozhi.me，两端不互通。上报了它，云端就会念 `% self.music.search...` 并宣称「《RISE》已经开始放了」，本地一首没播 |
| **本地场景歌单**（`styleSets`） | 「打游戏听的音乐」「比较有战斗气息的」这类没有歌名。曲库按名字搜只会返回随机结果，所以每类预置 4~6 首，命中就逐首搜+预检，放得出就播 |

场景歌单覆盖：游戏/战斗/热血/高燃、激情/劲爆/动感、摇滚、抒情/伤感、
治愈/轻音乐/钢琴、欢快、古风/中国风、说唱、电音/DJ。闲聊里出现场景词
（「我今天打游戏好累」）不会触发，因为必须先提到歌/音乐。

### 时间预算（说话的人不能干等）

| 场景 | 上限 |
|---|---|
| 单首取链 | 6 秒（多源探测实测会跑满 20 秒） |
| 点歌整体 | 12 秒，最多试 6 个候选 |
| 场景歌单 | 10 秒，最多试 3 个名字 × 3 个候选 |

### 新增本机调试接口

```
GET /route?text=放一首打游戏的音乐&run=1
→ {"hit":true,"say":"按风格点歌：打游戏的音乐","local_only":true,"ran":true}
```

只监听 `127.0.0.1:8099`。`run=1` 会真的执行（播歌 / 切页），不带只回判定。
不用录测试音频就能核对「这句话会被怎么处理」。

### 实测

| 输入 | 结果 | 耗时 |
|---|---|---|
| 播放周杰伦的晴天 | 接管，取链通过 | 1.5s |
| 放一首打游戏的音乐 | 接管 → 真播《Legends Never Die》 | 5.0s |
| 播放孤勇者（只有 DJ 版版权） | 不接管，交回云端 | 2s |
| 就放那首歌 | 指代，不搜，提示 | 0.05s |

`go test ./internal/voice` 18 个用例全过（新增搜不到回退、场景闲聊不触发）。

## 十八、r44：歌词跟着声音走，也不唱别人的词

现场两句：「歌词和音乐不是同步的」「有些歌词还不是当前音乐」。查下来是两条
互不相干的链路问题。

### 一、时间轴为什么不准

先按「减去声卡缓冲」的思路改了一版，实测反而落后 0.45 秒，才发现有两个误差：

```
elapsed=15.25s  hw_ptr=16.06s  delay=0.37s  → 耳朵在 15.69s，进度落后 0.44s
```

1. Go 的 `elapsed` 是「从声卡进入 RUNNING 起算的墙钟」，可那一刻 alsasink 的
   400ms 缓冲已经是满的，解码位置领先出声一个缓冲深度（歌词抢半拍）；
2. 但起表时机是 `syncPlayback` 每 200ms 轮询 `audible()` 才定的，实测比真正的
   第一帧晚 0.4~0.5 秒（歌词又拖半拍）。

两个误差都在「猜」，改一个另一个就露头 —— 这解释了为什么现场感受是「有时准、
有时不准」。所以不再猜：**ALSA 的 `hw_ptr` 就是 DMA 已经播出去的帧数**，
除以 `hw_params` 的采样率就是「耳朵正在听的位置」，与起表时机、缓冲深度都无关：

```
elapsed = basePos(seek 目标) + hw_ptr / rate
```

只在 `state=RUNNING`、`owner_pid` 与当前播放进程一致时才采用；xrun 或重开声卡
会让 `hw_ptr` 归零，那种「位置大幅倒退」的异常值丢掉、退回墙钟（`acceptHeardLocked`）。
读不到 procfs 的环境（PC 开发 / USB 声卡 / fakesink）同样退回墙钟，行为与旧版一致。

同时补上 `[offset:±N]` 标签（旧版只是跳过，带非 0 offset 的歌词整首偏移），
并留 `AKU_LYRIC_OFFSET_MS` 现场微调（不同版本伴奏前奏长度不同，这种没法自动算）。

### 二、为什么会唱别人的词

```
13:21:53 已切换目标曲: 你的承诺 (Remix女版)
13:21:59 [lyric] kugou 542197788 取到 38 行（琵琶曲 - 凌芮花）
13:22:08 [lyric] kugou 1108558256 取到 34 行（曾经心痛(DJ版) - DJ凌禄）
```

跨源取词只看歌名，而 `normName` 比对时又会**抹掉括号里的版本标记**，
于是「晴天」和「晴天 (Live)」算同一首、「你的承诺」能被搜出来的随便哪首
顶替；最后还有一段聚合接口兜底**完全不校验**候选是谁。

**改法**：跨源候选必须过 `lyricTrust` 四道关 —— 同名、版本标记一致
（Live / DJ / 伴奏 / 翻唱 / 钢琴版）、歌手能对上（对不上则要求曲长差 ≤3s）、
曲长差 >8s 直接拒绝。任何一关不过就继续找，找不着显示「暂无歌词」——
宁可没词，也不给错词。界面在歌词行数旁标出「来自 xxx」，一眼能看出
这份词不是这一版音频的。

### 三、设备自己取词

以前取词只发生在浏览器里（页面拿 `/api/music/lyric`，再 POST 回
`/api/music/meta`）。于是**语音点歌**和**网页没开时的自动续播**，屏幕
歌词永远是空的。现在起播后 Go 自己取一次（6 小时缓存，重播几乎零成本），
代次不匹配就丢弃，不会把上一首的词盖到新歌上。

取词预算 3.5s → 6s：真机日志里成片的「取词超过 3.5s」，因为网易/酷我以外的
歌要走「聚合 → 酷我同名 → 网易同名」三段，单段实测就要 1.9s。起播关键路径
本来就只做后台补齐，放宽不影响出声。

### 改动清单

| 文件 | 改动 |
|---|---|
| `internal/music/audioclock.go` | 新增：读 ALSA `hw_ptr` / `rate` 还原耳朵位置（250ms 缓存、owner_pid 校验、倒退丢弃） |
| `internal/music/music.go` | `elapsed` 改用 `hw_ptr`；新增 `LyricAt`；`[offset:]` 生效；起播后异步取词；文件头/乐手署名过滤 |
| `internal/music/lyric_cache.go` | 新增 `lyricTrust` 四道关；预算 3.5s→6s；`fillLyric`；`AKU_LYRIC_OFFSET_MS` |
| `internal/music/net.go` | `/api/music/lyric` 接受 `duration`，传给跨源校验 |
| `internal/render/music.go` | 滚动相位用 `LyricAt`，时长胶囊仍用真实进度 |
| `internal/webserver/assets/music.js` | 传 `duration`、记住并显示跨源来源、前端超时 4.2s→6.5s |

### 实测

| 项 | 结果 |
|---|---|
| 时间轴 | `elapsed` 对齐 `hw_ptr - delay`，三次采样偏差 −0.24 ~ −0.01s（旧版 +0.37 / −0.45） |
| `[offset:500]` | 时间轴整体前移 0.5s |
| 跨源错配 | 「你的承诺 (Remix女版)」不再取到「琵琶曲」的词 |
| 语音点歌 | 屏幕歌词由设备自己补齐，不用开网页 |
| 屏幕歌词 | 不打开网页，语音点歌后屏幕直接出词并按句推进（截图：晴天 · 随记忆一直晃到现在） |
| `go test ./internal/music` | 全过（新增 6 个用例：lyricTrust / offset / hw_ptr 解析 / snapshot 采用 / 署名过滤 / 聚合熔断） |

## 十九、r45：聊天为什么会被云端「切页」切死

现场：「小智聊天过程中死了」。翻日志能看到一条完整的因果链：

```
20:11:18 小智轮转: 进入聊天页
20:11:40 [voice] 识别: 小板讲个睡前故事。
20:11:41 [voice] 回答: 好呀，
20:11:45 [voice] 收到 iot 命令 1 条
20:11:45 [voice] 命令 Screen.SetPage 完成
20:11:46 页面已离开聊天页，结束残留会话
```

屏幕随后全黑，再喊也没有任何反应 —— 因为会话已经被我们自己收掉了，
而黑屏页不是聊天页，没有人重新开一场。

### 根因：两条规则闭环相撞

r39 定的规矩是「页面是会话的从属」：页面不在 chat、会话还活着 = 孤儿，
立刻收掉。这条规矩本意是防止「屏幕回时钟了，麦克风还开着自己聊」。

但屏幕的另一个主人是云端：`Screen.SetPage` 是我们自己上报的能力
（clock / radio / pet / music / blank）。云端讲睡前故事时顺手把屏幕切到
blank（助眠场景很合理），于是「程序切页」被当成了「用户走了」。

**谁切页无法区分，就一定会误杀。** 这次只是恰好切到 blank，切 pet / radio
一样会死。

### 修法：把「离开」的定义收窄到用户动作

1. `cmd/akucenter/main.go` 新增 `userLeftChat`，只在两个地方置位：
   电源键轮转离开（`VoiceExit`）和返回键（back）。
2. 轮询遇到「会话活着、页面不在 chat」时：
   - `userLeftChat` 置位 → 正常结束会话（人真的走了）；
   - 否则是程序切页 → **把页面拉回 chat**，会话保持。日志记一行
     `聊天中被切到 xxx 页，拉回聊天页（会话保持）`。
3. `internal/voice/client.go`：会话进行中，云端 `Screen.SetPage` 只放行
   chat / music（点歌要露封面），其余明确拒绝并回错误 —— 从源头就
   不让一条切页命令有杀死一场对话的权力。没有会话时不拦（用户说
   「关屏」照常关）。
4. 命令日志补上参数：以后能看到 `命令 Screen.SetPage{page:blank} 完成`，
   不用再靠屏幕颜色猜云端干了什么。

### 实测

| 项 | 结果 |
|---|---|
| 会话中程序切 blank | 0.5 秒内被拉回聊天页，会话 `active` |
| 切页后继续说话 | ASR「给我小板讲个长篇睡眠故事」、rounds 6 正常 |
| 会话期间断链 | 81 秒零断开（会话内有 listen/音频，云端不会踢） |
| 用户主动退出 | `POST /api/xiaozhi/stop` → 会话结束、回时钟，行为不变 |
| `go test ./internal/...` | 全过（新增 `screenPageAllowed` 用例） |

回退：`/opt/aku/akucenter/akucenter.r44.bak`、`/opt/aku/akucenter/bin/akuzhi.r44.bak`。

## 二十、r46：讲长篇故事不会被「静默超时」踢出去

现场：「为什么小智聊天中退出了，还没聊完天」。日志对得很清楚：

```
21:00:01 小智轮转: 进入聊天页
21:01:26 [voice] 回答: 用她那如银铃般清脆悦耳的歌声唤醒小月。
21:01:26 [session] 会话结束：静默超时
```

小智正讲着长篇睡前故事，用户只是听、一句都没说 —— 静默计时却只认
「识别到人声」，60 秒一到就把会话关了。

### 改法

1. **静默计时把「小智出声」算成活跃**：新增 `lastBotAt`，TTS 的
   `start` / `sentence_start` 与每一帧下行音频都会刷新它；判定取
   `max(lastSTMAt, lastBotAt)`。小智还在讲，就永远不算静默。
2. **兜底从 60 秒放到 30 分钟**（`SessionIdle`），并且它在语义上是
   「人和小智都长时间没动静」，不是「用户没说话」。
3. **退出只认两种**：用户主动（电源键 / 返回键 / 网页），或云端连接
   连续断开满 60 秒（`SessionLinkLost`）。待机时那种每 60~70 秒一次、
   300ms 就重连回来的抖动一律不算 —— 用户明确要求「小智自己退出才回时钟」。
4. 静默日志降噪：前 3 轮 + 每 25 轮（约 5 分钟）一条，能看到还在待命，
   又不会把 journal 刷满。

### 实测

| 项 | 结果 |
|---|---|
| 会话内连续静默 2 分钟 | 仍 `active`，旧版 60 秒就已退出 |
| 会话中切 blank 页（r45） | 仍会拉回聊天页，会话保持 |
| 用户 stop | 正常结束回时钟 |
| `go test ./internal/voice` | 全过（新增 `TestSessionIdleCountsBotSpeech` 等 2 例） |

回退：`/opt/aku/akucenter/akucenter.r45.bak`、`/opt/aku/akucenter/bin/akuzhi.r45.bak`。

## 二十一、r47：「在听，请说」只该在你该说话的时候出现

现场截图：小智正讲着故事，屏幕上却是「在听，请说 / 第 16 轮」。

### 一、相位为什么提前变成「在听」

`askWith(SessionRound)` 的超时是**从这一轮开始起算的 12 秒**，不管云端在干什么。
小智开始回答后音频帧会连续来，一段睡前故事讲几分钟很正常 —— 12 秒一到，
`finishAsk()` 把相位改回 `listening`：

```
[voice] 本次问答超时            ← 小智还在说话
[voice] 回答: 用她那如银铃般的歌声…
```

屏幕于是显示「在听，请说」，同时 `Capture(true)` 被提前调用 —— 一人一句的
规矩也跟着破了。

### 二、tts stop 也不等于「说完了」

即使没有超时，`tts stop` 只说明**云端发完了**。音频桥的播放队列上限是
200 帧 × 60ms = 12 秒，声卡缓冲还有几百毫秒；这段时间喇叭仍在响。
旧版 `finishAsk` 立刻把相位改成 listening，屏幕与声音就不一致。

### 三、改法

1. **音频桥报告播放状态**（`deploy/native/akuzhi-audio.c`）：
   - 播放线程真正写进声卡时发 `S 0x20`（开始出声）；
   - `snd_pcm_drain` + `close` 之后发 `S 0x21`（真的安静了）；
   - 控制码 3（flush / `snd_pcm_drop`）也直接发 `0x21`。
   Go 侧 `Audio.onPlayback` 把它换算成 `audioUntil`（兜底 13 秒，桥没报也会
   自己过期，屏幕不会卡在「在回答…」）。
2. **`Session()` 视视听一致**：只要 `ttsOn` 或喇叭还在响，相位一律报
   `speaking`（`music` / `connecting` 除外）。屏幕上的「在听，请说」于是
   只在真安静的时候出现。
3. **单轮超时按阶段分开**（`answerStreaming`）：
   - 等你说（listening）：仍是 `SessionRound` 12 秒；
   - 正在回答（thinking / speaking / 有声）：不计轮次时长，只防「彻底没数据」
     —— 25 秒没有任何消息才收尾。
4. **TTS 停顿窗口 1.5s → 6s**（`ttsStall`）：云端换段、句间换气常有两三秒，
   旧版会把一场长回答截成两半。改看「任何消息」而不是「最后一帧音频」。
5. 聊天页副行的「第 N 轮」在说话时不再显示（那时它没有意义）。

### 实测

| 项 | 结果 |
|---|---|
| 音频桥独立验证（libopus 编 4 帧静音喂进去） | 收到 `S 0x20`，drain 后收到 `S 0x21`，rc=0 |
| 空闲会话 | `phase=listening`，不会被卡成 speaking |
| `go test ./internal/...` | 全过（新增 `answerStreaming` / `Session` 覆盖 / 状态帧解析 4 例） |

### 一个已知边界

「安静」的判定来自音频桥，只能覆盖 TTS 音频。若云端只发了文本还没发音频
（LLM 正在生成），屏幕会停在「正在想…」，这是准确的。

回退：`/opt/aku/akucenter/bin/akuzhi.r46.bak`、`bin/akuzhi-audio.r46.bak`、
`/opt/aku/akucenter/akucenter.r46.bak`。

## 二十二、r48：「我最终确定听三国恋」，确认了却没播放

现场日志（21:31~21:32，一句不漏）：

```
21:31:55 识别: 小志，帮我找一首歌，当国念。
21:32:03 [mcp] 搜索 "当国念"，返回 4 条        ← 云端 MCP 搜错了歌名
21:32:06 回答: 没有找到叫《当国念》的歌呢。
21:32:19 识别: 搜一下三国恋。
21:32:21 [mcp] 搜索 "三国恋"，返回 3 条
21:32:30 回答: 你想听哪一首呀？
21:32:45 本次问答超时（等你说 12s）            ← 真人想了 15 秒
21:32:45 识别: 我想听原版的。
21:32:46 歌名不像话 "原版的"，留作续接片段
21:32:46 本地接管，掐掉云端回答                ← 掐完什么都没干
（此后 80 秒只有 12s 轮询超时，播放器一直 idle）
```

### 根因

`songCheck("原版的")` 因为「以虚词收尾」判成 `half`（半句），
`Exec` 于是返回 `Outcome{Hint:"歌名没听全", LocalOnly:true, After:空函数}`。
`runTools` 看到 `LocalOnly` 就 `muteAndAbort()` —— **云端那一轮被掐死，
本地只往聊天页写了一行字幕，既不放歌也不出声**。

而这一步其实完全有解：云端 `self.music.search` 早就调用过
`API.RememberSearch(list)`，三首候选（原版 / DJ版 / 2022版）就在内存里，
`PlayByIndex` 也是现成的，只是**没有任何代码把「确认语」映射到候选下标**。

次因：单轮倾听 `SessionRound=12s`。小智问完「你想听哪一首」，真人想了
15 秒，这一轮已经被 `finishAsk` 收尾；确认语进了新一轮，云端也丢了
「刚报过歌单」的上下文。

### 改法

| 文件 | 改动 |
|---|---|
| `internal/voice/api.go` | `lastSear` 补 `lastSearAt` 时间戳；新增 `RecentSearch()` 返回候选副本 |
| `internal/voice/tools.go` | 新增 `matchRecentPick`（版本 / 序号 / 歌手 / 指代确认）、`pickRecent`（先预检取链再播）、`playableFrom`（从指定下标开始试） |
| `internal/voice/session.go` | `SessionRound` 12s → 20s |
| `internal/music/net.go` | `resolveFallback` 恢复 kw 源酷我直链（试听片段仍被 `linkLooksComplete` 拒绝） |
| `internal/voice/tools.go` | `playableRetry`：首批整批失败时用「歌名 + 歌手短别名」扩搜，只预检新增候选 |

确认语支持：

| 说法 | 落到 |
|---|---|
| 原版 / 原唱 | 名字带「原版」的；没有就挑不带任何版本标记（Live/DJ/伴奏/翻唱/年份）的那首 |
| DJ版 / Live / 伴奏 / 翻唱 / 钢琴版 / 女版 | 对应版本标记 |
| 第一首 / 第二首 / 最后一首 | 候选序号（越界不响应） |
| 就这个 / 就这首 / 这个吧 | 第一首 |
| 我想听 Tank 的 | 首位歌手（含英文名前缀别名） |

三道防误伤：
- 候选 10 分钟后失效（`recentPickTTL`），半小时前搜的歌不会被「就这个」翻出来；
- 剥掉动词与选择词后若还剩一个**新歌名**（「播放周杰伦的晴天」），
  直接拒绝候选选择，走正常点歌；
- 选中那首取不到链时沿候选表回退，但会打一行「点名的 X 放不了，改播 Y」。

另外，本地仍然「什么都做不了」的半句拦截，字幕从「歌名没听全」
改成「刚才那几首，说『第一首』『原版』或直接说歌名就行」——
用户至少知道下一步怎么说。

### 四、还有一层：确认语修好了，《三国恋》却仍然取不到链

部署第一版后真机复现，日志变成：

```
[voice] 候选选择 "原版" 命中第 1 条，但整批都取不到链
[voice] 候选 "三国恋" 取不到链: 网易没有《三国恋》的同一版本（同名同歌手）
[voice] 候选 "三国恋2022" 取不到链: 网易与聚合接口各档位都未返回播放链接（歌曲可能需 VIP）
```

查下来是两条历史决策叠出来的：

1. **r16 把酷我兜底整条下线**（VIP 曲只回 180KB 试听片段），于是
   `resolveFallback` 对任何非网易源都只走网易同名匹配。可网易上 Tank 的
   《三国恋》原版**已下架**，只剩 VIP 的《三国恋2022》和翻唱，同名匹配
   必然为空 —— 酷我候选明明自带 ID 却不试自己的直链。
   实际上 `linkLooksComplete` 早就按「字节/秒」把 180KB 试听挡掉了：

   | 酷我 ID | 大小 | 判定 |
   |---|---|---|
   | 126336（只搜歌名得到的那条） | 181521 B / 246s ≈ 0.7KB/s | 试听，拒绝 |
   | 556385645（加歌手后才出现） | 4476937 B / 279s ≈ 16KB/s | **完整音频** |

   所以恢复 kw 源直链是安全的：试听片段照样被拒，免费曲能正常出声。
2. **只搜「三国恋」只返回 3 条**（kw 试听 / kg / wy VIP），而搜
   **「三国恋 tank」** 会多出 3 条，其中就有上面那条 4.47MB 的完整版。

**改法**：`resolveFallback` 开头对 `kw` 源先试 `kuwoURL`（带完整性校验，
失败继续走原网易兜底）；`Tools.playableRetry` 在首批候选整批失败时用
「最干净的歌名 + 最短歌手别名」再搜一轮，只预检新增候选，成功后把合并
队列写回候选缓存（后续「第二首」仍对得上号）。

顺带把 GD 聚合站的现状记下来：`types=url` 现在返回 `error code: 521`，
`types=lyric` 是 429（r44 已加熔断），「网易 + 聚合」这条兜底实际只剩网易。

### 实测

| 项 | 结果 |
|---|---|
| `go test ./internal/...` | 全过（新增 4 例：映射 15 种说法 / 确认语真发 `/api/music/play` / 新歌名不被顶替 / 候选过期） |
| `TestPickRecentPlays` | 确认语发出 `single=true`、`song.name=三国恋` 的播放请求 |
| 闲聊「最后」「跟我讲个故事吧」 | 不命中候选选择 |
| 真机 `我想听三国恋` | 首批 3 条全失败 → 扩搜「三国恋 tank」新增 3 条 → 取链通过，`playing=True 三国恋 - Tank dur=279` |
| 真机 `我想听原版的` | `候选选择 "原版" → "三国恋"（第 5 条，取链通过）`，`playing=True`，歌词 48 行 |

回退：`/opt/aku/akucenter/bin/akuzhi.r47.bak`、`/opt/aku/akucenter/akucenter.r47.bak`。

## 二十三、r49：播放了，却一点声音都没有（功放被误静音）

用户报「小智播放了但是一点声音都没有」。**播放器没坏** —— 现场取证：

| 检查项 | 值 | 结论 |
|---|---|---|
| `/api/music/status` | `playing=True`、`cache_pct=100` | 状态正常 |
| `/proc/asound/card0/pcm0p/sub0/status` | `RUNNING`、`hw_ptr` 持续推进 | 数据真的写进声卡 |
| `amixer -c 0 cget numid=1` | `values=0`（`Mono: 0 [0%] [-99999.99dB]`） | **功放被静音** |

`journalctl -u aku-volume` 给出根因：厂商 `/usr/bin/aku_volum` 把**电源键短按当成静音切换**，
而一次按键会被重复上报十几次 —— 23:49:55 一秒内 `40 → 0 → 40 → 0 …` 交替十几次，
最后停在 0 档。用户按电源键切页 / 暂停音乐时，设备就悄悄哑了；`aku-audio-init.service`
只在开机恢复音量，服务重启后 0 档会一直留着。

**四处守卫**（`internal/control/volume_guard.go`、`internal/voice/volume_guard.go`）：

| 时机 | 位置 | 行为 |
|---|---|---|
| akucenter 启动 | `main.go` | 0 档自愈，不依赖开机脚本 |
| 每次开播 / 切歌 | `mp.Guard` | 点歌就是「要听」，先顶回可听档位 |
| 会话开始（TTS 前） | `sessionLoop` | 唤醒小智就是「要听她说话」 |
| 播放中每秒轮询 | 音量刷新 goroutine | 播放时按电源键被误静音也能自愈 |

- 恢复档位：优先用最近一次非 0 档；低于 `MinAudibleVolume=20` 或等于 0 时退回默认 40 档
  （r34 现场 2/63 ≈ -61dB 就等于听不见）。可用 `AKU_PLAY_MIN_VOLUME` 改默认档，
  `AKU_PLAY_VOLUME_GUARD=0` / `AKU_VOICE_VOLUME_GUARD=0` 关闭。
- **尊重用户主动静音**：只有经 `POST /api/volume {"volume":0}` 设的 0 档会被标记
  （`Controller.UserMuted`），播放中守卫不顶回；厂商直接写 amixer 不经过 API，照常自愈。
  音量被外部调回非 0 时标记自动清除。
- 读 amixer 失败只记日志、不阻断播放。

**真机实测**

| 场景 | 结果 |
|---|---|
| 0 档 → 重启 akucenter | 启动日志「功放是 0 档，自动恢复到 40 档」 |
| 0 档 → `POST /session/start` | 0 → 42，`[volume] 会话开始…自动恢复到 42/63` |
| 0 档 → 点歌 | 0 → 40，`playing=True`、PCM `RUNNING`、`hw_ptr` 推进 |
| 播放中直接 `amixer cset 0` | 2 秒内自愈，日志「播放中功放掉到 0 档」 |
| 播放中 `POST /api/volume {"volume":0}` | 保持 0，用户静音不被顶回 |

回退：`akucenter.r48.bak`、`bin/akuzhi.r48.bak`。

## 二十四、r50：小智激活绑定 + 《晴天》不再赖着不走

### 1. 激活绑定

官方 OTA（`POST https://api.tenclass.net/xiaozhi/ota/`）其实一直返回：

```json
"activation":{"code":"676221","message":"xiaozhi.me\n676221","challenge":"…"}
```

旧版 `OTA()` 只看 `websocket`，`connect()` 拿到 `test-token` 就直接连测试服务，
验证码被当成错误信息吞掉 —— 能聊天，但设备**永远没绑定到用户的 xiaozhi.me 账号**。

| 改动 | 位置 |
|---|---|
| `OTAFull()` 保留完整响应（ws / token / activation） | `internal/voice/ota.go` |
| `ActivationManager`：状态、验证码、凭证、缺码计数 | `internal/voice/activation.go` |
| 每次重连顺手刷新 + 90 秒定时刷新 | `client.go connect/Run/watchActivation` |
| `GET /activation`、`POST /activation/refresh`（akuzhi 8099） | `cmd/akuzhi/main.go` |
| `GET/POST /api/activation`（akucenter :80 代理） | `cmd/akucenter/main.go` + `chatclient` |
| 「设备」页绑定卡片：状态 / 6 位验证码 / 设备号 / 绑定入口 / 刷新 | `assets/index.html` |
| 小屏聊天页空闲时显示「绑定 到 xiaozhi.me 输入 XXXXXX」 | `render/chat.go` |

判定要点：官方会**间歇性只回 websocket、不给 activation**（真机连采 5 次全无 code，
同时云端还在用英文 TTS 播报同一个验证码）。所以一次空码绝不能当成已绑定 ——
连续 `activationMissingLimit=3` 次都没有才翻转，期间保留最后一次有效验证码；
已绑定设备重启后第一次 OTA 就没 activation，一次即显示「已绑定」。

**真机实测**：部署后 `/api/activation` 返回 `code=676221, required=true`，
`/session` 带 `activation_code`；用户在 xiaozhi.me 完成绑定后，OTA 响应不再含
`activation`，`POST /api/activation` 立刻变成 `bound:true`，
日志 `[activation] 设备已绑定（OTA 未下发验证码）`。

> 注意：官方 v1 绑定后 OTA 仍返回 `wss://api.tenclass.net/xiaozhi/v1/` +
> `test-token` 公共测试服务，绑定只是把设备归属到账号；要用自己的智能体 / 音色，
> 还得配 `AKUZHI_MCP`（设备已配）或改用私有服务地址。

### 2. 《晴天》是哪来的

代码里**没有内置《晴天》默认歌**（只有 `cmd/musicpreview` 的预览示例，已换成通用占位）。
现场是测试反复点歌留下的残留：

| 位置 | 内容 | 处理 |
|---|---|---|
| `music_queue.json` | `晴天 / 晴天 / 晴天 (原唱 周杰伦)`，`index=2` | 清空为 `{"queue":[],"index":0}` |
| `music_library.json` 的 `recent` | 9 条晴天相关 | 删除（`favorites` 无晴天，未动） |
| `/dev/shm/aku-cache/*.bin` | 10.8MB 的《晴天》缓存 | 删除 |

根因是 `API.PlaySong` 把整批搜索结果塞进播放队列（r41 只加了 `SingleShot` 挡连播，
队列仍落盘），同名候选就堆成三首晴天，按「下一首」还是它。
现在 `once=true` 时 `compactVoiceQueue()` 按去版本标记的歌名压掉同名副本，
`index` 始终指回真正要播的那首；不同歌名的候选照旧保留。
单测 `queue_r50_test.go` 钉住「3 首晴天 → 1 首」「当前曲不在队列时补到队首」。

版本 `M23-20261210-r50`，包 `dist/akucenter-m23-r50-armv7l.tar.gz`。
回退：`akucenter.r49.bak`、`bin/akuzhi.r49.bak`（更早还有 r48 / r47 / r46…）。

## 二十五、r51：MCP 接入点能在网页改，小智状态也能看见

用户诉求：「将小智的 mcp 接入地址放到前端可配置；你再看看小智有没有什么信息可以放到前端展示的」。

### 1. 原来为什么不能改

MCP 地址只从 `AKUZHI_MCP` 环境变量读（`akuzhi.env`），改一次要 ssh 上去
编辑文件、再 `systemctl restart akuzhi`；手机浏览器上根本没有入口。
而且 `[mcp] 断开: …` 这类日志里带着整条 `wss://…?token=<JWT>`，
截图发出去就等于把凭证给出去了。

### 2. 改法

| 改动 | 位置 |
|---|---|
| 配置持久化到 `<安装目录>/mcp.json`（原子写） | `internal/voice/mcpconfig.go` |
| `MCP.SetURL()` 热更新：关旧连接、唤醒重连循环 | `internal/voice/mcp.go` |
| 地址为空时不再直接退出，`Run()` 每 5 秒看一眼或被唤醒 | 同上 |
| 状态扩展：configured / connected / calls / last / last_error / tools | `MCP.State()` |
| `GET /mcp`、`POST /mcp`（保存并热重连） | `cmd/akuzhi/main.go` |
| `GET /status` 聚合：连接 / 会话 / 绑定 / MCP / 版本 / 运行时长 | 同上 |
| `GET /api/xiaozhi`、`GET/POST /api/mcp` 代理 | `cmd/akucenter/main.go` + `chatclient` |
| 「设备」页两张卡片：小智接入 + MCP 接入点 | `assets/index.html` |
| 单测：脱敏 / 校验 / 往返读写 / 状态跟随 / 唤醒 | `mcp_r51_test.go` |

**取值优先级**：显式 `-mcp` 参数（临时覆盖，不落盘） &gt; `mcp.json`（网页保存的）
&gt; `AKUZHI_MCP`。首次启动若只有 env，会把它导入 `mcp.json`（`source:"env"`）——
否则用户改完网页、一重启又被旧 env 顶回去。真机实测重启日志是
`[mcp] 接入点(config)`，即走了文件。

### 3. 前端展示什么

「设备」页 → 小智接入：

| 行 | 内容 |
|---|---|
| 云端 | 已连接 / 未连接 · 重连中 · OTA 最近刷新时刻（+ 激活错误） |
| 会话 | 空闲，或「在听 / 在想 / 在回答 / 音乐中 · 第 N 轮 · 静默 Ns」 |
| 问答 | 累计问答次数 · 是否正在回答 · akuzhi 已运行多少分钟 |
| 最近 | 最近一轮的识别文本 / 回答文本 / 错误 |

「小智 MCP 接入点」：状态（已连接 + 连接时刻 / 未配置）、调用次数、工具个数、
最近一次工具名、最近错误；下面就是可编辑的地址输入框 + 「显示 / 保存」。

### 4. 凭证不落到页面

- 聚合接口 `GET /status` **删掉了 `url` 字段**，只给 `masked`
  （`wss://api.xiaozhi.me/mcp/?token=eyJh…sEaw`，前后四位）。
- 输入框默认 `type=password`，占位符就是脱敏地址；只有点「显示」才按需
  `GET /mcp` 拉一次完整值填进去。保存成功后输入框立刻清空，页面不残留明文。
- 服务端日志、错误信息全部走 `MaskMCP()`。

### 5. 真机实测

```
# 换成不可达地址
POST /api/mcp {"url":"ws://127.0.0.1:9/mcp"}
→ connected:false, last_error:"dial tcp 127.0.0.1:9: connect: connection refused"

# 换回原地址
POST /api/mcp {"url":"wss://api.xiaozhi.me/mcp/?token=…"}
→ 1 秒内 connected:true, last_error 清空, connected_at 更新

# 重启验证
[activation] 设备已绑定（OTA 未下发验证码，设备号 44:2c:05:f9:26:64）
[mcp] 接入点(config) wss://api.xiaozhi.me/mcp/?token=eyJh…sEaw
[mcp] 已连接小智接入点 … / 握手完成 / 平台拉取工具清单：2 个
```

界面实测（无头 Chrome 点进「设备」页）：云端 `已连接 ✓ · OTA 13:30:04`、
会话 `空闲`、问答 `0 次 · 已运行 2 分钟`、MCP `已连接 ✓ · 13:27:45`、
`0 次 · 工具 2 个`，输入框占位 `当前 wss://api.xiaozhi.me/mcp/?token=eyJh…sEaw`。

版本 `M23-20261210-r51`，包 `dist/akucenter-m23-r51-armv7l.tar.gz`。
回退：`akucenter.r50.bak`、`bin/akuzhi.r50.bak`。

## 二十六、r52：GPU 用不上，但空闲 CPU 砍掉三到四成

### 问题

「CPU 使用还不少，机器 GPU 是不是能用起来分担一点？」先摸硬件，结论和预期不一样。

### 硬件真相：GPU 在，驱动不在

| 层次 | 实测 |
|---|---|
| SoC | Allwinner sun5i（Cortex-A8，**单核** 1GHz，NEON + VFPv3，494MB 内存） |
| 设备树 | `soc/gpu@1c40000`，`compatible = allwinner,sun4i-a10-mali / arm,mali-400` —— 硬件节点确实在 |
| 内核 | 6.1.9，**没有** `lima` / `mali` 模块，`/lib/modules/6.1.9/kernel/drivers/gpu/drm/` 整个目录不存在，无 `/dev/dri/*`、无 `/dev/mali*`、无 devfreq、`/sys/class/drm/` 空 |
| 用户态 | `libEGL/libGLESv2` 指向 `libEGL_mesa` = **Mesa 软件光栅（llvmpipe）**，在 CPU 上跑；`libOpenCL.so.1` 只有 39KB 是 Khronos **loader**，`/etc/OpenCL/vendors/` 不存在 → 没有任何 OpenCL 后端 |

即使补 `CONFIG_DRM_LIMA` 重编内核，Mali-400 是 Utgard **固定管线**，只有 GLES 2.0，
没有 compute shader / OpenCL / Vulkan，做不了通用计算。

**NEON 也不行**：`go env GOROOT` 下的 `cmd/internal/obj/arm/anames.go` 里
`"V..."` 系列助记符数量为 **0** —— Go 的 arm32 汇编器根本不支持 VFP/NEON；
本机也没有 `arm-linux-gnueabihf-gcc`，项目从未用过 cgo，引 cgo 会破坏
`CGO_ENABLED=0` 的纯静态 25MB 部署。所以「用 NEON 向量化」这条路在这套构建链上不成立。

### 真正的问题在渲染链路，不在算力

30 秒空闲 profile（`/debug/pprof/profile`，时钟页 9~9.5fps）：

```
Total samples = 2980ms (9.93%)     ← 单核占用约 10%
  main.main.func28 (渲染循环)   41.95%
  FlushRows                     16.78%
  rowSum                        14.77%
  ForeignWrote                  12.42%
  liveHub.screenLoop            11.07%
  SnapshotPNG                    7.38%
  Render.Draw                    8.72%
```

七成花在「画一帧 → 算校验和 → 刷显存 → 编码给网页」这条链上，全是像素搬运与
校验，不是浮点。GPU 按定义帮不上 —— 42KB 一帧搬进去再搬出来，开销已经超过收益。

### 三处改动

**1）抢屏自检从「每帧 3 次全屏扫描」改成「每帧 1 次、1/4 抽样、起点轮转」**

`ForeignWrote()` 原来每帧被调 3 次（`main.go` 的 `for i := 0; i < 3; i++`），
每次扫全部 132 行、每行 81 个采样点 —— 10fps 下每秒约 30 万次乘加，只为确认
「屏幕还是我的」。

- `ForeignWrote` 改成每 4 行看 1 行（33 行），`probe` 原子计数逐帧轮转起点，
  4 帧内覆盖全部 132 行；
- 渲染循环的检查次数按帧率分档：`d < 300ms`（10fps 动态页）查 1 次，
  `d >= 300ms`（1fps 静态页）仍查 3 次，抢屏延迟分别约 100ms / 333ms。

真机基准（`github.com/.../internal/fb` 测试二进制，A8 上跑）：

```
BenchmarkForeignWroteFullScreen   65629 ns/op   ← 旧：132 行
BenchmarkForeignWroteSampled      18042 ns/op   ← 新：33 行 + 轮转
```

**2）`rowSum` 拆成 4 路独立累加，采样步长 4 → 16 字节**

原实现 `s = s*31 + v` 是单条依赖链，每次迭代都要等上一次乘法结果，
A8 没有乱序执行，流水线半空。改成 4 路 `s0..s3` 并行累加，最后用常数混合；
采样点从 81 个降到 21 个（每 8 像素 1 个）。

```
BenchmarkRowSumOld   689.4 ns/op
BenchmarkRowSumNew   417.5 ns/op   （约 1.65 倍）
```

校验和只用于「和自己上次写的这一行比」，不落盘、不对外传，所以算法可以换。

**3）网页镜像按需：编码上限 150ms → 260ms，后台标签页不请求**

- `pngMinInterval` 150ms → 260ms（编码次数再降约 40%）；
- 前端 `mirrorLoop` 加 `document.hidden` 判断：后台标签页不再按 0.5~2 秒去要画面，
  降到 3 秒一次的保活探测，切回前台立刻补帧。

### 试过但回退的改动

「刷显存时一次 32 位读代替 3 次字节读 + 三索引切片消边界检查」——真机基准
**4948ns → 6223ns，反而慢 26%**，因为多出来的 uint32 掩码链和 slice header
比省下的两条 LDRB 更贵。已回退，代码里留了注释说明。

### 真机实测

同样跑时钟页、同样 9fps，30 秒窗口：

| 版本 | `/proc/<pid>/stat` 10 秒增量 | pprof Total samples |
|---|---|---|
| r51 | 13.6% | 2980ms / 9.93% |
| r52 | **7.3%** | **2000ms / 6.67%** |

热点榜变化（占进程 CPU 比例）：

| 项 | r51 | r52 |
|---|---|---|
| `ForeignWrote` | 12.42% | **未进榜**（< 1%） |
| `rowSum` | 14.77% | **< 1%** |
| `screenLoop` / PNG 编码 | 11.07% | **约 2%** |
| `FlushRows` | 16.78% | 17.00%（内部 rowSum 已降） |
| `memmove` + `syscall` | — | 24.5%（写 mmap 的物理成本，去不掉） |

剩下的 6~7% 基本是「132 行 × 324 字节 × 9fps 写进 mmap」这件事本身的代价。
`frames` 9fps、`flush_ms` 0.61ms（r51 是 0.695ms），画面节奏没有变化。

### 打包与回退

版本 `M23-20261210-r52`，包 `dist/akucenter-m23-r52-armv7l.tar.gz`。
回退：`akucenter.r51.bak`（以及更早 r50/r49/r48…）。akuzhi 本轮未改动。

## 二十七、r55：播放中突发加速变调 —— 共享 PLL 被 16k 采集带跑

**现象**：放几首歌之后偶尔整首（或正放着的歌）突然快约 8.84%、音调升约 1.5 个半音，
采集关掉后也不恢复。

**根因**：`sun4i-codec` 的播放与录音共用一颗 `pll-audio`。真机矩阵实测：
- 44.1k 单独播：`pll-audio=22579200`，`S32_LE / 44100`，`hw_ptr` 44094 帧/s，正常；
- 44.1k 播放中打开 16k 采集（小智 VAD/唤醒）：PLL 立刻切到 `24576000`（48k 族），
  同一 ALSA 流仍标 44100，但 `hw_ptr` 跳到 47992 帧/s（+8.84%），采集结束后 PLL 不切回；
- 48k 源与 16k/24k 采集同属 48k 时钟族：PLL 始终 24576000，`hw_ptr` 48000，互不影响。

**修复**（`deploy/native/akuplayer.c`）：alsasink 固定以 48kHz 打开，`capsfilter` 固定
`F32LE / 48000`，所有源经已有的 `audioresample` 转成 48k（48k 源 bit-exact 直通）。
默认 `AUKU_RESAMPLE_Q=2`：44.1k→48k 实测 18kHz 内衰减 <0.3dB、镜像 ≤-75dBc（q4 为
-1.2dB@20k / -89dBc，q8 为 -132dBc）；单核 A8 上 44.1k FLAC 播放 CPU q2≈33%、
q4≈45%、q8≈55%，48k 直通≈22%，故取 q2。`AUKU_OUT_RATE=44100` 可回退旧行为。

**真机验证**（小智 active：`akuzhi-audio` 16k 采集与播放并存）：44.1k《黄昏》
输出 `hw_params=48000`、PLL=24576000、`hw_ptr≈48045` 帧/s；14 秒与 24 秒窗口
`elapsed/墙钟 = 0.9992 / 1.0006`（修复前为 1.064~1.088）；EQ 自定义曲线照常生效。
备份 `/opt/aku/akucenter/bin/akuplayer.r54.bak`（md5 `06e61feb…`），
新二进制 `d07e84dc23b2fde5d7372514d7e95ac9`，`deploy/bundle/bin/akuplayer` 已同步。

## 二十八、r56：切歌时网页「正在播放」大卡不再上下抖、队列不跳顶

**现象**：点「下一首 / 上一首 / 点歌」后的过渡阶段（取链 → 缓存 → 出声），网页音乐页的
「正在播放」大卡每秒上下跳一次，下面整个 tab 跟着一起抖；播放列表里滚动到中间再切歌会被
拉回顶部；碟片在缓存时回弹到 0°，标题 / 歌词 / 封面都是硬切。

**根因**（真机无头浏览器逐帧采样，修复前 12 秒窗口）：
1. **规格行动画式闪烁**：`music.js applyStatus` 在 `pendingSwitch` 时调 `__akuAudioSpec(null)`
   隐藏规格行，但 `index.html` 的 `syncUnifiedPlayer()` 每秒把旧状态交给 `renderHeroMusic()`
   又把同一行显示出来。`display:none ↔ flex` 每秒来回切，大卡高度 302px ↔ 279px（±23px）。
2. **频谱行折叠**：`data-live` 一摘就从 `flex` 变 `none`，大卡再 ±26px（302→279→253 三档）。
3. **其它高度变化**：专辑行有文字时行高 17px、空时 15px（±2px）；制作信息块 54px ↔ 0
   与歌词区随内容 22px ↔ 118px 让歌词列整块重排；解析提示文案 3 行 ↔ 1 行让下面的
   tab 高度 ±17~34px。
4. **队列整表重建**：queue 模式下缓存进度每 10%、pending/buffering 每次变化都会
   `innerHTML` 重建 21 行，除了闪一下，滚动条也被重置到顶部。
5. **硬切**：碟片 `spin` class 一摘动画从头算（缓存时弹回 0°）；歌词 / 封面 / 歌名瞬间替换。

**改动**
- `internal/webserver/assets/index.html`
  - 规格行隐藏时改 `visibility:hidden` 且保留 `min-height:1.7em`；频谱行始终
    `display:flex`、无数据只 `visibility:hidden`（占位 26px）；专辑行固定 `17px/17px`；
    `.np-credit` 固定 54px（设计上限 3 行）；`#musLyrics` 固定 118px；解析提示固定单行省略
    （`title` 悬停看全文）。所有切歌时的高度写入都只改内容，不再改变大卡总高。
  - `renderHeroMusic()` 尊重 `window.__akuPendingSwitch`（过渡中不显示旧歌规格）；
    `renderAudioSpec()` 增加内容签名缓存，同一份规格不再每秒重建 12 个子节点；
    `renderHero()` 的 `hidden` 写入改为值变了才写；碟片用 `.hold` 暂停旋转而不是移除
    动画；封面 / 歌名 / 歌词淡入（`np-fade` / `np-swap`，`prefers-reduced-motion` 自动关）。
- `internal/webserver/assets/music.js`
  - 歌词 DOM key 统一为 `songIdent|行数`，pending 阶段与设备确认后不再重复重建；缓存阶段
    若本地已有该曲歌词直接上屏，不闪「音乐缓存中…」；高亮 / 滚动目标没变就不写 DOM。
  - `renderResults(keepScroll)` 重建时保留队列滚动位置；新增 `paintQueueNow()` 原地更新
    当前行高亮、序号、状态标签（缓存中 xx% / 正在播放）和「移除」按钮，切歌与缓存进度
    变化不再重建列表；`renderPendingSwitch` 文本只在变化时写入并淡入。
  - 版本标识 / 文档同步到 `M23-20261219-r56`，`deploy/bundle/VERSION`、`deploy/build_bundle.py`
    一并更新；前端既随 `akucenter` 二进制内嵌，也支持 `-www` 磁盘覆盖目录热更新。

**真机验证**（1280×900 无头 Edge，真机页面队列模式滚到 `scrollTop=320` 后点下一首，
连续采样 12 秒）：
- 大卡高度全程 302px（修复前 302 ↔ 279 ↔ 253 反复跳），`body` 高度全程 1187px
  （修复前 1202 ↔ 1179 ↔ 1162），tab 与列表位置无位移；
- `#musResults.scrollTop` 切歌前后均保持 320（修复前每次重建回到 0）；
- 规格行仅在探测完成时由隐藏转为显示一次，频谱行全程占位，无 JS 异常；
- 碟片在缓存 / 暂停时停在当前角度，恢复播放继续转，不再回弹。

版本 `M23-20261219-r56`，包 `dist/akucenter-m23-r56-armv7l.tar.gz`；回退：`akucenter.r52.bak`
（或删除 `/opt/aku/akucenter/www/` 覆盖层即可回到内嵌旧前端）。

## 二十九、r57：母带 192k 偶发断音修复（取链封顶无损 + 音频调度优先级/缓冲兜底）

**现象**：播放队列里某些歌「偶尔没声音 / 断一下」，同一首时好时坏；小屏与网页状态
一切正常（playing=true，时间照走，功放音量 30 档未掉），无报错日志。

**定位**（真机测量 07:34~07:48）：
1. 当晚队列里大量是网易「母带 master」= **192kHz/24bit FLAC**，单曲 81~159MB。
   `akuplayer` 实测 CPU 56.8%~66.5%（单核 Cortex-A8），加上 akucenter 12%、
   akuzhi 与内核开销整机接近满载；播放器固定输出 48kHz（r55），192k 源还要先
   做 4:1 `audioresample`，解码成本纯属白耗（DAC 最终只有 48k）。
2. 152MB 的单曲超过 `/dev/shm` 单曲缓存上限 80MB，回退本地 HTTP 流代理
   （souphttpsrc 无下载缓冲）；单核满载时 Go GC / 屏幕 PNG 编码 / 歌词请求
   任意一次卡顿超过 ALSA 缓冲（r55 时 400ms）即欠载，网络抖动同样直接断音。
3. 48kHz/44.1kHz 普通无损曲目同机实测仅 24~28% CPU，全程无停顿；问题只在
   高采样率母带（以及超大文件流播）上出现，所以表现为「偶尔」。
4. 另排查：功放 `Power Amplifier` 当前 30 档、无 `[volume]` 误静音记录；
   小智 cloud 每约 60s 断线重连会让 `akuzhi-audio` 重启（仅重开 16k 采集，
   与播放同属 48k 时钟族），监测其重连窗口 pcm0p 状态/hw_ptr/delay/PLL 均无异常，
   不是断音来源。

**改动**
- `internal/webserver/assets/music.js`
  - 新增 `DEVICE_MAX_QUALITY='flac'` / `capQuality()`：`resolveSong` 内部把
    master / 全景声 / Hi-Res 请求封顶为 `flac`（网易「无损」实际落到
    48kHz/16bit FLAC，单曲约 23~40MB，可整首缓存）；预取缓存仍按界面所选
    原档位做 key，不影响命中逻辑。命中/兜底结果会追加提示
    「本机 48k 输出上限，按无损取链」。
  - 素材仍兼容：源只有 320k/128k 时 `qualityLadder` 照旧逐级降档。
- `internal/webserver/assets/index.html`
  - 解析策略提示文案更新为「本机固定 48kHz 输出，母带 / 全景声 / Hi-Res 自动按
    无损 FLAC 取链（避免 192k 实时解码卡顿和超大文件流播抖动）→ 320k → 128k」；
    版本角标 `M23-r57`。
- `deploy/native/akuplayer.c`
  - `main` 开头 `setpriority(PRIO_PROCESS, 0, -10)`（root 下生效，失败静默降级），
    GStreamer 后续创建的音频/解码线程继承；突发时音频线程先跑。
  - alsasink `buffer-time` 400ms → **800ms**（`AUKU_BUFFER_MS` 仍可覆盖），
    多吸收一层调度抖动；实测 ALSA delay 约 37896 帧（≈790ms）。
- `deploy/bundle/VERSION`、`deploy/build_bundle.py` 更新到 `M23-20261220-r57`。

**真机验证**
- 播放原 192kHz/132MB 的《DDD（With沙一汀EL）》：重新解析后 `quality=flac`，
  实际音频头 **48kHz/16bit/977kbps FLAC、23.1MB、本地缓存播放**；`akuplayer`
  nice=-10、CPU 约 **18.6%~24%**（修复前 56.8%~66.5%），ALSA 800ms 缓冲正常。
- 页面预取队列后续曲目也已按新策略回填（flac / 320k，不再出现 192k master）。
- 回退：`/opt/aku/akucenter/akucenter.r56.bak`、`/opt/aku/akucenter/bin/akuplayer.r55.bak`。

## 三十、r58：恢复全音质取链（取消 r57 的档位封顶）

**背景**：r57 为压住 192kHz 母带的偶发断音，在前端把取链档位封顶到无损 FLAC；
用户明确不接受降音质，要求母带 / 全景声 / Hi-Res 都按原音质播放。

**改动**
- `internal/webserver/assets/music.js`
  - 删除 `DEVICE_MAX_QUALITY` / `capQuality()`；`resolveSong` 直接按用户所选档位
    `want` 取链，预解析缓存 key 也用 `want`，不再追加「本机 48k 输出上限，按无损取链」
    的提示。
  - `qualityLadder` 不变：只有音源本身没有所选档位时，才逐级自然降档到
    无损 / 320k / 128k，界面照旧标「已降档到 X」。
- `internal/webserver/assets/index.html`
  - 解析策略提示恢复为「按所选档位原样取链，母带 / 全景声 / Hi-Res 保持原音质播放
    → 音源没有该档位时自动降级到无损 / 320k / 128k」；版本角标 `M23-r58`。
- 保留 r57 的播放器侧稳定性修复（本次未改 `akuplayer`）：48kHz 固定输出、
  `setpriority(-10)`、alsasink 800ms 缓冲。
- `deploy/bundle/VERSION`、`deploy/build_bundle.py` 更新到 `M23-20261220-r58`。

**真机验证**
- 选「母带」搜索并点播《Take Me To Your Heart》（网易云）：解析 `quality=master`，
  音频头 **FLAC 192kHz/24bit / 5276kbps / 156.9MB**，超过 80MB 缓存阈值按流式播放；
  `akuplayer` nice=-10、CPU 约 **57%**、整机 busy 约 **78%**；20 秒采样
  `hw_ptr` 48095 帧/秒（ratio 1.002）、ALSA delay 37400~38864 帧（约 780~810ms）、
  无 stall，页面与屏幕均显示「母带」。
- 选「母带」搜索《code : DDD》（酷我仅有无损）：自然降档为 `flac`，界面正常提示
  「已降档到 无损」，无封顶逻辑介入。
- 回退：`/opt/aku/akucenter/akucenter.r57.bak`（r57 版 `akuplayer` 保持不变）。

## 三十一、r59：过期链接重解析保持原档位（母带不再被降成 320k）

**背景**：r58 恢复全音质取链后，队列里预解析回填的链接（网易 CDN 约 16 分钟过期）
在自动续播 / 拖动进度条时会被 Go 侧重解析。旧兜底走不带登录态的网易公开接口，
最高只回 320k，于是「母带」曲目（如《我本将心向明月》138MB FLAC）会被悄悄换成
320k，界面却还显示母带。用户明确要求全音质优先。

**改动（`internal/music/`）**
- 队列链接时效（r59）：
  - `Song` 新增 `resolved_at`（Unix 秒）；`EditQueueSongs update` 回填新 URL 时由
    设备端盖章（不依赖浏览器时钟），同时写入 `Alts` 备选地址；`/api/music/play`
    给本次点播的 `song` 盖章；`resolveFallback` / 重解析也会更新。
  - `planExit` 只对「8 分钟内的新鲜链接」（`queueURLFresh`，`queueURLMaxAge=8min`）
    走 Go 直连衔接；没有时间戳或已过期时改回 `auto_next`，交给浏览器用当前全部
    已启用自定义音源（星海 / 独家等）重新并发取链，从源头保持母带档位。
  - 机身按键 `Skip` 遇到过期 / 无时间戳链接先清掉再按原档位解析，不硬播旧链。
- Go 侧兜底提档（高音质后端）：
  - 新增 `hqResolveURL`：无损及以上（master / atmos / hires / flac）先按原档位请求
    与星海音源相同的多档位取链后端 `https://yy.kxwa.top/lx/api/`
    （`AKU_HQ_API` 可覆盖域名），按回包 `quality` 如实标注实际档位；失败才逐级降到
    原网易直连 / 聚合链。覆盖 wy / tx / kg / kw / mg / qs。
  - 酷我直链分支不再盖掉高音质后端拿到的无损 / 母带链接。
  - 高音质条目过期时先按原档位重解析，不再先切可能只有 320k 的 `Alts`；仅在重解析
    失败时才退回备选，且备选必须实测无损（hires+ 还要求 ≥96kHz/24bit）。
- 热更新同步（`refreshStreamURL`）：
  - 重解析成功后同步更新 `p.stream.url/song`、`state.Song`（URL / Quality /
    ResolvedAt / 歌词）以及 `state.Queue[index]` 对应项，并通知前端 / 落盘；
    之后 seek 或续播不再拿旧链接，界面档位与实际流一致（若确实只能降档，界面如实显示）。
- 单测：`internal/music/resolve_hq_r59_test.go`（高音质后端参数映射、重解析保母带、
  酷我分支、低档回包不虚标、队列回填盖章 / Alts、8 分钟时效边界）；同步更新
  `switch_r22_test.go` 的 `planExit`（新增 now 参数与过期链接用例）。
- 版本：`deploy/bundle/VERSION`、`deploy/build_bundle.py`、`index.html` 版本角标 `M23-r59`。

**真机验证（192.168.0.108，ARMv7l）**
- 部署后调用 `/api/music/resolve?source=wy&quality=master`：
  - 《我本将心向明月》返回 `quality=master`，音频头 `fLaC`，Content-Range 总长
    138,170,661 字节；《琵琶曲》同样 `master` + `fLaC`（154,404,364 字节）。
- 模拟过期链接：`/api/music/play` 传入失效 URL（`.../expired-r59-test.flac`，
  quality=master）。日志：
  `[music] 上游链接过期，已自动重解析: 我本将心向明月 · master -> master (按原档位重取)`；
  随后状态 `playing`、`song.quality=master`、新 URL 为高音质后端返回的 192k 母带
  直链，20 秒后 elapsed 正常前进，无降档。
- 部署：`akucenter` md5 `25a8a2a216f2628f2156f209d6b390e7`，备份
  `/opt/aku/akucenter/akucenter.r58.bak`；`akuplayer` 保持 r57，未改动。
- 注意：验证时 `/api/music/play` 传了单曲队列，设备端 `music_queue.json` 被写成
  这一首测试曲（原 50 首队列丢失），需重新添加。

## 三十二、r60：DSP 增强 v2（Phase 1）—— 前置增益 / 动态低音 / 立体声宽度 / 输出增益

**背景**：与 ViPER4Android 对照后确认：V4A 是 Android AudioFlinger 的闭源插件，本机（Linux/ALSA/GStreamer、单核 Cortex-A8）无法直接集成；但把常用核心模块按同架构自研进 `akuplayer` 的音频探针完全可行。r60 先落地 Phase 1 四个低成本模块，全部 float32 原地处理，不增加拷贝、不换链路。

**配置与协议**
- `eq.txt` 由一行变两行（`akuplayer` 每 400ms 热重载整份内容，行为不变）：
  第一行仍是 10 段增益 CSV；第二行 `preamp=..;bass=..;bassf=..;width=..;out=..`，缺省/旧文件 = 全部旁路。
- 参数范围：`preamp` -12~+12 dB、`bass` 0~+12 dB、`bassf` 60~200 Hz、`width` 50~200 %、`out` -12~+12 dB，越界直接拒绝不静默截断。
- `eq.json` 增加 `dsp` 对象（旧版无该字段时自动补默认：宽 100%、低音分频 100Hz）；`GET/POST /api/music/eq` 支持部分提交 `{"dsp":{...}}`。
- 关 EQ（`enabled=false`）只把 `eq.txt` 第一行写全 0，第二行 DSP 参数保留，两者独立。

**信号链（`deploy/native/akuplayer.c` 的 on_audio 探针内）**
`前置增益 → 10 段 EQ → 动态低音低架 → 立体声宽度(M/S) → 输出增益 → 软膝限幅`
- 动态低音：RBJ low-shelf（S=0.8），增益由全曲峰值包络调制——安静段（≤-18dBFS）给满，大动态（≥-6dBFS）降到 35%，包络 350ms 释放、增益 100ms 平滑，避免小喇叭在吵闹段发浑、也少占限幅余量。
- 立体声宽度：`M=(L+R)/2, S=(L-R)/2*width`，单声道源（S=0）不受影响；>100 拉宽声场、<100 收窄。
- 所有增益/宽度参数约 60ms 指数平滑；低架 biquad 用 NEON 双通道，系数按 buffer 重算、状态连续不「咔」；旁路期间复位限幅与滤波器状态。
- 调试开关：`AUKU_NO_EQ=1` 整条 EQ/DSP 旁路；`AUKU_NO_DSP=1` 只旁路 r60 新模块（EQ 照旧）；`AUKU_STAT=1` 的统计行由 `eq=` 改为 `dsp=`（整条链路耗时占比，含限幅），每 20 个 buffer 检查一次。

**前端**：控制台均衡器卡片新增「DSP 增强」区（前级增益 / 动态低音 / 低音分频 / 声场宽度 / 输出增益 5 个滑杆 + 归零 + 生效摘要），拖动即 POST 热生效；关于文案与版本角标 `M23-r60` 同步更新。

**真机验证（192.168.0.108，离线 fakesink 录实际输出 PCM 分析）**
测试信号 48kHz 立体声 8s：80Hz 低音 0.06 + 1kHz 0.06（左右相差 90°）+ 8kHz。

| 配置 | 80Hz 幅度 | 1kHz 中置 | 1kHz 侧向 | 侧/中比 |
|---|---|---|---|---|
| 基线（全旁路） | 0.0600 | 0.0424 | 0.0424 | 0.611 |
| bass=9 | **0.1178（+5.9dB@80Hz）** | 0.0424（不变） | 0.0425 | 0.360 |
| width=150 | 0.0600（不变） | 0.0424（不变） | **0.0636（×1.5）** | 0.916 |
| 前级+6 / 输出-3 | 总 RMS ×**1.413（+3.0dB）**，波形形状不变 | | | |

- 热重载：播放中 2.2s 把文件从「bass=9, width=100」改为「bass=0, width=160」，后段 80Hz 幅度回到 0.0600、侧向 1k 变为 0.0679（×1.6），全程无重启、无异常。
- CPU（`AUKU_STAT`，48kHz 立体声）：旁路 `dsp=0%`；动态低音 9 + 声场 140 + 前级 3 `dsp=4%`；仅十段 EQ `dsp=8%`；十段 EQ + DSP `dsp=9%`；整进程 CPU（WAV 回放）旁路 0.5% → DSP 全开 2.4%。
- 真机 alsasink 实播：`state: RUNNING`、`delay ≈ 37660` 帧（约 785ms），无报错。

**部署**
- `akucenter` md5 `cfcc763667d4c8f4fa88b64c2690b0d5`（备份 `/opt/aku/akucenter/akucenter.r59.bak`）。
- `akuplayer` md5 `66826fad2aafe6e4c81f452c8a0b4a17`（备份 `/opt/aku/akucenter/bin/akuplayer.r57.bak`）。
- 版本：`M23-20261220-r60`；包 `akucenter-m23-r60-armv7l.tar.gz`。
- 单测：`internal/music/eq_r60_test.go`（CSV 两行 / 旧版迁移 / 范围校验 / 部分更新 / 关 EQ 保留 DSP / 重载持久化）、同步更新 `eq_r7_test.go`。

**后续（Phase 2 候选，尚未实现）**：谐波激励（对标 Clarity / Spectrum Extension）、分频低音管理（小喇叭保护）、箱体校正短 FIR（对标 DDC）；每项都需先在真机做 CPU 预算与 dumped PCM 对比。

## 三十三、r61：大曲母带本地渐进缓存（>80MB 落根分区磁盘池）

**背景**：r31 对超过 80MB 的网易母带（100~200MB）直接放弃整首缓存，播放器只能走 `/api/music/stream` 的 HTTP 流式代理。单核 A8 上 GStreamer 的 `souphttpsrc/queue2` 拉流线程实测占单核 37%（`akuplayer` 整进程约 58%），用户反馈「akuplayer 把 CPU 打满」。r61 把大曲从 HTTP 流式改为「本地磁盘渐进缓存」：点歌立即可播，下载继续写盘，下完后自动切 `file://` 续播，下次点歌直接命中磁盘缓存。

**设计**
- 小曲池保持原样：`/dev/shm/aku-cache`，≤80MB 曲目，176MB 预算 / 最多 5 首 / TTL 10 分钟。
- 新增大曲磁盘池：`<安装目录>/cache-big`（真机 `/opt/aku/akucenter/cache-big`，`AKU_BIG_CACHE_DIR` 可覆盖），预算 512MB / 最多 2 首 / TTL 60 分钟；新建下载前检查 `statfs` 磁盘余量，至少保留 64MB 才落大曲。
- 渐进缓存：`prepare` 后 `waitTotal` 等响应头拿到 `Content-Length`；>80MB 不等整首下载，立即启动播放器走本地 HTTP `/api/music/stream`；`handleStream` 命中 `cacheManager.entryFor` 后由 `serveEntry` 从正在写的缓存文件按 Range/offset 读取（支持 `200`、单段 `206`、开区间/后缀 Range、越界 `416`、`HEAD`；未写入区域 25ms 轮询等待）。
- 下载完成写 `.done`（记录真实字节数）；`watchLocalReady` 自动 `Seek(当前位置)` 切到 `file://` 续播（只断约 1 秒，且重启前等旧进程释放 ALSA）。
- 切歌 / 停止时 `abortSong` 中止上一首未完成下载并删除半截预分配文件；`prefetchQueue` 探测到 >80MB 立即中止移出，不整首预取大曲。
- `cleanup` 分池统计与淘汰：总文件数 ≤5，小曲池 ≤176MB，大曲池 ≤512MB 且 ≤2 首。
- 进度与拖动修正（真机验证中发现并修复）：
  - `trackCacheProgress` 改为按 `songKey` 判定当前曲（原按 `seq`，大曲在 `launchLocked` 之后 seq 已自增，进度条会永远停在 0%）；渐进下载期间 `cache_pct` 正常从 0 走到 100。
  - `Seek` 后完整本地缓存保持 `cache_pct=100`；渐进下载中 seek 会重新挂上 `watchLocalReady`，下载完成后仍能自动切本地续播。
- 频谱探针降 CPU：Goertzel 递推从 double 改为 float（8bit 输出精度足够），192k 母带整进程 CPU 从约 73% 降到约 67%（单独该项省 5~6 个百分点）。

**真机验证（192.168.0.108）**
- 目标曲《我的美丽 (Live)》母带 192kHz/24bit FLAC，174.4MB：
  - 点歌后日志 `大曲渐进缓存（174MB 落本地磁盘）`，立即出声并持续播放；
  - CDN 单连接约 1.5MB/s，119 秒下完后自动 `切换本地 file:// 续播 @113.9s`；
  - 下载期间把进度拖到 60s 后，下载完成依然正确切到本地并续播；
  - 再点同一首：0.5 秒内 `file://` 起播、`cache_pct=100`，零等待。
- 切歌中止：《踏花红 (DJAh Remix)》103MB 渐进中（17%）切回《我的美丽》，半截 `.bin` 自动删除，只留已完成的大曲缓存。
- 分项 CPU（同曲 192k，6 秒稳态）：完整链 73.3%（探针优化前）→ 67.5%（优化后）；关闭 EQ/DSP/频谱只剩解码+重采样 57%（fakesink 无 ALSA）；其中重采样 q2→q0 占 17 个百分点，192k/24bit FLAC 实时软解 + 48k 重采样是保音质的固有成本；本次已把网络流 / queue2 移出播放进程。
- 设备状态：播放结束已停止、`/dev/shm` 4KB、根分区余量 1.5GB、`cache-big` 留 1 首已完成大曲。

**部署**
- `akucenter` md5 `530fe941e8edaa18bb2873928e404143`（备份 `/opt/aku/akucenter/akucenter.r61b.bak`，另有 `.r61a.bak`）。
- `akuplayer` md5 `3307d6aaebd66a1eabae13114913dfcf`（旧版备份 `/opt/aku/akucenter/bin/akuplayer.r60.bak`）。
- 版本：`M23-20261222-r61`；包 `akucenter-m23-r61-armv7l.tar.gz`。
- 单测：`internal/music/cache_r61_test.go`（磁盘大曲池、无磁盘池退化 huge、serveEntry Range 与等待写入、分池清理、Range 解析）。

## 三十四、r62：连播不再中途停（过期链接兜底接管 + 已缓存下一首直连 + 兜底取链延时不误停）

**现场**：一台设备（`39.100.76.89:28022`，`M23-20261222-r61`）播放时「放着放着就停了」。只读排查排除 OOM（`/proc/vmstat oom_kill=0`、`dmesg` 无 OOM 记录、`akucenter` 17 小时 `NRestarts=0` 内存仅 23MB），两次停止都精确发生在歌播完 20 秒：
- `10:19:52 等待下一首超时（控制端未送链接），停止播放`（《此生不换》播完）
- `10:32:30 等待下一首超时（控制端未送链接），停止播放`（《牵丝戏》播完）

**根因（三个条件叠加）**
1. 控制端（浏览器页面）在锁屏 / 切后台 / 远程断开时不会轮询 `auto_next` 并推送下一首链接。
2. 队列预解析链接 8 分钟后视为过期（`queueURLFresh`），歌播完时若下一首过期，Go 不直连而置 `auto_next` 等浏览器重解析。
3. 5 秒后设备兜底 `fallbackResolveNext` 启动，但旧条件只看 `URL == ""` —— 过期链接 URL 非空，兜底直接 `return`；20 秒后 `expireAutoNext` 到点停播。10:32 那次下一首《Siute Pinch(PHONK)》其实已完整缓存进 `cache-big`（83MB + `.done`），却仍被流程放过。

**改动**
- `needFallbackResolve(s, now)`：URL 为空、缺失 `resolved_at` 或已过期，兜底都接管；`fallbackResolveNext` 同步改用该条件，并跳过「已完整缓存」的下一首直接本地起播。
- `cacheManager.completeEntryFor(s)`：只查已完整落盘（含 r28 文件存在与大小复核）的缓存条目不触发下载；`planExitCached` 在 `nextCached` 时直接 `DirectNext`；`Player.Play` 允许 URL 为空/过期的歌只要完整缓存命中就 `file://` 起播（`Seek` 同步允许无 URL 的本地缓存曲）；`Skip` 机身按键切歌也优先复用完整缓存。
- 兜底取链延时不误停：`fallbackResolveNext` 解析期间置 `fallbackBusy` + 代次；`expireAutoNext` 检测到兜底进行中时每次延长 25 秒、最多 2 次（`fallbackExtendWait` / `fallbackMaxExtend` / `shouldExtendNextWait`）；兜底成功后同步 `playQueuedNext` 立即推进代次，堵住到点竞争。
- 单测 `internal/music/next_cached_r62_test.go`：过期/空链接兜底判定、缓存下一首直连计划、超时延长判定、完整缓存条目命中与文件被删复核。

**真机验证（192.168.0.108 同构机 39.100.76.89，音量未动、始终 17 档）**
- 场景一：当前《牵丝戏》（完整缓存）播到 235s 结束，下一首《Siute Pinch(PHONK)》完整缓存但链接置为过期（`resolved_at` 1 小时前）：0 秒等待直接 `下一首已有链接，直接衔接播放` + `file://.../77b32f7e….bin` 起播，`cache_pct=100`。
- 场景二：下一首《壁上观》母带链接过期且未缓存：播完 5 秒后日志 `控制端未送链接，内置兜底接上下一首: 壁上观`，重新取链成功并继续播放，不再 20 秒停播。
- 设备当前缓存保留《牵丝戏》161MB 与《Siute Pinch(PHONK)》83MB 两首大曲；`/dev/shm` 空；50 首原播放队列与 index=5 已恢复，服务 idle。

**部署**
- `akucenter` md5 `9df7fbcadc1cd95bae29dd2f9c21590d`，目标设备备份 `/opt/aku/akucenter/akucenter.r61.bak`。
- 版本：`M23-20261223-r62`；包 `akucenter-m23-r62-armv7l.tar.gz`。
- 测试通过：`go build ./cmd/... ./internal/...`、`go vet ./internal/music/`、`go test ./internal/music/ ./internal/webserver/`。

## 三十五、r63：大曲改回内存盘缓存 + 下载断流 Range 续传（修大曲「没声音」）

**现场**：`39.100.76.89:28022`（`M23-20261223-r62`）用户反馈「还是使用内存缓存的方式吧，现在这首歌又没声音了」「还有音乐信息不显示了」。全程未动音量（功放 `Power Amplifier` 保持 V30；`Mute Switch=on` 与 `asound.state` 缺省一致）。

**排查结论**
- 不是 OOM：本次播放期间 `dmesg` 无新 OOM（12-25 11:53 有一次旧 OOM kill 了 sshd，与本次无关）；`akucenter` 进程 1 天 22 小时未重启。
- 大曲《酒千盅 憾无穷》（kw master，130398152B / 124.4MB / 199s）走 r61 磁盘渐进缓存，15:20:05 起播后约 10MB 就中断：`stream error: stream ID 5; INTERNAL_ERROR; received from peer`——`yy.kxwa.top` 中继走 HTTP/2 时每 15~20 秒被对端 RST_STREAM 一次，原 r61 `download` 读到错误直接 `e.fail()` 并删除半截文件。
- 条目失败被清理后 `entryFor` 返回 nil，`handleStream` 回退上游代理流；GStreamer 读不到后续数据（被截断的本地流 / 代理供不上），单核上 `akuplayer` 55% CPU、ALSA state=RUNNING，但用户听不到声音；进度按墙钟走到 199s+，208s 被看门狗判「播放卡死」切下一首。
- 叠加竞态：`prefetchQueue` 探测到大曲（>80MB）时无条件 `abort()` + 删除条目，若用户刚点了那首（它已变成当前播放曲），刚起播几秒文件就被预取线程删掉，同样只剩空流。
- 「音乐信息不显示了」：设备本机 `:80` / `:8080` 页面与 `/api/*` 均正常（200，217KB 首页），抓帧 `162×132` 显示曲名 / 歌词 / 正在播放 / V30 正常；但从外网访问 `39.100.76.89:28090` TCP 建连后立即 EOF（无 HTTP 响应），而 `:28022` SSH 正常 —— 是 29080→设备 的端口映射/中转问题，不是音乐服务本身。

**改动**
- 大曲改回内存优先：`download` 对 `total > cacheHugeBytes` 的文件，若 `total ≤ cacheShmBigMax(176MB)` 且 `reserveShm` 腾出空间后 `statfs` 余量够（`total + 16MB`）就留在 `/dev/shm/aku-cache`；同步淘汰非保护条目腾地方；内存盘放不下才落 `cache-big` 磁盘池。新增 `diskBig` 字段：磁盘大曲池 512MB / 最多 2 首 / 60 分钟；内存大曲计入 176MB 总预算、10 分钟 TTL（避免 120MB+ 长期占 RAM）。
- `download` 断流续传：连接中途 EOF / 读错误时按已写字节 `Range: bytes=N-` 续传，最多 24 次（`cacheDownloadRetries`，退避 0.7s×次数 封顶 2.1s）；首次请求 3 次重试；服务端若忽略 Range 回 200 则清空重下；`416` 视为上游长度虚高，按实收字节收尾（`Truncate` 到真实大小并写 `.done`）。
- 缓存下载专用客户端改 HTTP/1.1（`ForceAttemptHTTP2=false`、`ResponseHeaderTimeout=30s`、`DisableCompression=true`），避开中继对 HTTP/2 流的周期性重置。
- `play()` 先 `setProtected` 再 `prepare`；`prefetchQueue` 探测到大曲时若 `protectKey == key` 不中止、不删除；大曲渐进下载期间不并发预取后面的小曲（等 `doneCh` 后再预取，切歌则放弃）。
- `watchLocalReady`：渐进下载失败不再静默，打印 `[cache] 大曲渐进下载失败: <err>` 并按当前位置重启一次播放器兜底恢复声音。

**真机验证（39.100.76.89，音量未动）**
- 15:20:05 起播《酒千盅 憾无穷》：`大曲渐进缓存（124MB 落内存盘）`，文件落在 `/dev/shm/aku-cache/7861c261….bin`；日志连续出现 `下载中断于 9.9/27.8/47.1/66.0MB…` 的中继 `INTERNAL_ERROR`，r63 续传逐段推进；15:27:18 下载完成（124.4MB），`.done` 落盘。
- 15:27:39 与 15:27:53 两次再点同一首：`使用本地缓存播放: 7861c261….bin`，`cache_pct=100`，秒命中内存盘。
- 说明：该曲 124MB/199s 需 ~0.65MB/s 实时码率，而中继实测 0.38~0.46MB/s（波动）；首播时若下载追不上播放，进度到曲尾会被看门狗在 208s 切歌，首播建议等缓存完后二点（秒播）。r63 最终版已加入「大曲渐进期间暂停预取 + 缓存下载强制 HTTP/1.1」以尽量把带宽让给当前大曲。
- 单测：`cache_r63_test.go`（大曲内存池命中、断流 Range 续传内容一致）；r31/r61/r62 测试全部通过。

**部署**
- `akucenter` 目标机备份 `/opt/aku/akucenter/akucenter.r62.bak`；`VERSION=M23-20261226-r63`；包 `akucenter-m23-r63-armv7l.tar.gz`。


## 三十六、r64：兜底取链失败后沿队列逐首找下一首可播（修「放着放着停掉」）

**现场（2026-12-26 16:31，39.100.76.89）**
- 16:27:25 起播《讓我喜歡讓我憂》（缓存命中，299 秒）→ 16:31:06 播完。
- 16:31:11 `内置兜底取链失败（小小的太陽）: 网易与聚合接口在 master / 320k / 192k / 128k 各档位都未返回播放链接（歌曲可能需 VIP）`。
- 16:31:21 `等待下一首超时（控制端未送链接），停止播放` —— 播放列表还有 79 首没放。
- 队列快照：86 首全部 `source=wy`，下标 7 之后 `url` 全部为空、`resolved_at` 为空（控制端浏览器 16:27 后不在线，没有预解析）；16:46:14 用户重新打开页面才又出现「已切换目标曲」。

**根因**
- 网易 VIP 曲只有控制端（浏览器里的自定义音源）能取链；设备内置兜底只走网易直连 + 聚合接口，取不到。
- r62 兜底失败后的「跳过无链接曲目」只找**已经带 URL 或已完整缓存**的候选（且只看后面 5 首），剩下的歌全都没链接 → 找不到目标，20 秒超时到点停播。
- 设备侧抽样实测：下标 7~36 共 30 首里 26 首用兜底能正常取到母带链（《飄洋過海來看你》《趁早》《十年》…），只有《小小的太陽》《離別的秋天》《黄玫瑰》《再度重相逢》4 首 VIP 取不到 —— 只要肯往后找就能接着放。

**改动（`internal/music/music.go`）**
- `fallbackResolveNext` 失败分支改为调用 `fallbackResolveAhead(gen, idx)`。
- `fallbackResolveAhead`：从 `idx+1` 沿队列往后找：
  - 每轮先核对代次与播放状态，用户点歌/切歌立即退出；
  - 已完整缓存或链接仍新鲜（`queueURLFresh`）→ 零网络直接 `playQueuedNext`；
  - 否则 `resolveWithBudget` 逐首走兜底（同名同歌手同版本校验不变，仍按原档位取链，不降档），单首 8 秒、总计 25 秒预算；失败的记 `兜底跳过无链接曲目（名）: 原因` 继续下一首；成功则写回该位置并接上，日志 `兜底跳过 N 首无链接曲目，接上: 曲名`。
- `expireAutoNext`：兜底每试一首候选就 `fallbackStep++`，超时续期计数清零（`renewedExtendState`），同一首卡住仍受「最多两次 ×25 秒」约束，不会无限等。
- 单测：`internal/music/next_r64_test.go`（续期计数重置规则、代次不匹配/队列到底立即退出）；`go test ./internal/music` 全绿。

**部署**
- 目标机备份 `/opt/aku/akucenter/akucenter.r63.bak`；`VERSION=M23-20261226-r64`；包 `akucenter-m23-r64-armv7l.tar.gz`。
- 真机实测（音量未动）：队列下标 7~36 的 30 首里，设备兜底可直接取到母带链的有 26 首（《飄洋過海來看你》《趁早》《十年》…），仅 4 首 VIP 失败 —— 《小小的太陽》《離別的秋天》《黄玫瑰》《再度重相逢》，正是 r64 要自动跳过的曲目。
- 部署后从第 12 首《飄洋過海來看你》恢复播放：命中本地缓存 `b07d00f2e8f975674db0b59b6870f830.bin`（`cache_pct=100`），歌词 63 行上屏；`akucenter` md5 `ce66cec3f57de7ea7c13d532beaedf4b`，`VERSION=M23-20261226-r64`，备份 `akucenter.r63.bak`。


## 三十七、r65：复读鸭替换黑屏（宝宝陪伴页）

**需求**
- 新增「复读鸭」功能陪伴宝宝：功能开启时屏幕出现一只鸭子，宝宝不说话后复读鸭说话，并伴随鸭子舞动。
- 黑屏（blank）功能不要了，直接替换为复读鸭；功能键（Web 页面按钮 + 电源键轮转）放在「小智」后面。

**方案（全程离线，不经过云端、不耗流量）**
- 音频桥 `deploy/native/akuzhi-audio.c` 新增复读鸭模式：
  - 控制码 `8` 进入 / `9` 退出；状态帧 `'D'`（1 字节）：`0x40` 待机、`0x41` 听到宝宝说话、`0x42` 开始复读、`0x43` 复读结束。
  - 采集线程在 `duck_active` 时不再走 VAD / opus 上行，把 16k 单声道 PCM 写进内存（上限 8 秒）；待机时维护 5 帧（300ms）预录，开门前的声音不会丢字头；2 帧连续超自适应门限（`AKU_DUCK_MIN_THR`，默认 420）开始录音，宝宝停嘴 `DUCK_TAIL_MS=650ms` 收尾，按最后一次有声截到 +180ms，不到 200ms 当杂音丢掉。
  - 播放线程在 `duck_play_pending` 时直接打开声卡播放录音：**默认 1.0x 原声**（`AKU_DUCK_PITCH` 可调 0.6~1.8），按整段 RMS 补 ≤3.5 倍温和增益，避免宝宝离得远时复读声太小；播放按 **16k** 单独打开声卡（`open_playback_at`），修掉 TTS 24k 采样率把 16k 录音放成 1.5 倍速变调的问题；复读中与结束后 `DUCK_ECHO_MS=450ms` 不录自己的回声。
  - 进入时保存原 VAD 开关、退出时还原；`queue_pop_wait` / `play_thread` 被复读请求及时唤醒并优先播放，丢帧补 `free(f)` 避免泄漏。
- Go 侧：
  - `internal/voice/audio.go`：`frameDuck` / `ctrlDuckOn=8` / `ctrlDuckOff=9`、`SetOnDuck`、`Running()`、`DuckStart()` / `DuckStop()`。
  - `internal/voice/client.go` 新增 `duck` 状态；云端每 60 秒强制重连时，复读鸭开着就**不重启音频桥**；`watchVAD` 在复读鸭期间不打开自动唤醒；`StopDuck` 退出后把 VAD 对齐到配置，避免默认关唤醒的设备又被 VAD 触发。
  - `internal/voice/duck.go`：`StartDuck`（先占位防止重连打断 → 收尾会话 → 必要时单拉音频桥 → `DuckStart`；失败回滚并记 `error`）、`StopDuck`、`DuckState`（listening / hearing / talking / offline + 计数）、`onDuckFrame`。
  - `cmd/akuzhi/main.go`：`POST /duck/start`、`POST /duck/stop`、`GET /duck/status`；`internal/chatclient/chatclient.go`：`DuckStart` / `DuckStop` / `DuckPoll`。
  - `cmd/akucenter/main.go`：`Renderer.SetOnPage` 钩子统一接管进/出 duck 页（进页停音乐/电台、收尾聊天会话、让 akuzhi 进复读模式；离页退出复读并清状态）；400ms 轮询 `/duck/status` 刷新屏幕与日志（听到宝宝 / 开始复读 + 跳舞 / 待机）；如果 akuzhi 重启或页面刚切来还没进模式，每 2 秒自动补一次 `DuckStart` 自愈；复读鸭页渲染间隔 100ms（10fps）。
  - `internal/render/duck.go` + `page.go`：新增小黄鸭页 —— 顶栏标题与状态、水洼地面、小黄鸭（身体/翅膀/腮红/嘴开合/眨眼/呆毛）、听到宝宝的三道声波、右侧气泡两行字（「宝宝说句话 / 我来复读」「在听宝宝 / 说话…」「嘎嘎复读! / 第 N 次」）、复读时 8 拍蹦跳 + 左右脚交替 + 翅膀扇动 + 飘音符；`staticKey` 进 tick 让 10fps 生效，删除 `blank` 渲染分支。
  - `internal/xiaozhi/xiaozhi.go`：电源键轮转四态 `时钟 → 机器人 → 小智 → 复读鸭 → 时钟`，`State().power_click_cycle = ["clock","pet","chat","duck"]`；`Next()` 从小智(chat)进入时先 `Leave()` 收尾会话再 `DuckEnter`。
  - 黑屏下架：`internal/webserver/web.go` `/api/page` 白名单去掉 `blank` 加 `duck`；`internal/voice/tools.go` `pageOf` 将「黑屏/关屏/息屏」改为「复读鸭/鸭鸭/鸭子」→ `duck`；`client.go` 能力描述改为 `duck 复读鸭`；`internal/webserver/assets/index.html` 页面按钮改为「时钟 / 机器人 / 小智 / 复读鸭 / 测试」，角标 `M23-r65`，状态栏与关于文案同步。
- 单测：`internal/voice/duck_test.go`（`'D'` 帧状态机与计数、复读鸭语音路由、黑屏不再命中）、`internal/xiaozhi/xiaozhi_test.go`（四态轮转顺序与 `/api/state` 字段）、`internal/voice/tools_test.go` 更新；`go vet` 与 `go test ./internal/voice ./internal/xiaozhi ./internal/render ./internal/webserver ./internal/music` 全绿。

**真机验证（2026-12-29，本地设备 192.168.0.108，音量未动）**
- 部署：备份 `/opt/aku/akucenter/akucenter.r64.bak`、`bin/akuzhi.r64.bak`、`bin/akuzhi-audio.r64.bak`；`VERSION=M23-20261229-r65`；`akucenter` md5 `daed3f3a956453e7f69833ded6a56ac7`，`akuzhi` md5 `2c651061c1fe517c48c257017ebf6568`，设备端重编 `akuzhi-audio` md5 `3cfed38e95249eae226577b63a776c77`。
- `GET /api/state`：`page=clock`，`xiaozhi.power_click_cycle=["clock","pet","chat","duck"]`；首页按钮顺序 `时钟 / 机器人 / 小智 / 复读鸭 / 测试`，不再有黑屏按钮。
- `POST /api/page {"page":"duck"}` → akucenter 日志 `[duck] 进入复读鸭页（本地复读，不占云端流量）`；akuzhi 日志 `[duck] 进入复读鸭模式（原声复读）`、`[duck] 听到宝宝说话，开始录音`、`[duck] 宝宝说完，准备复读 … ms`、`[akuzhi-audio] 播放就绪 16000 Hz`、`[duck] 开始复读 … ms（原声）`、`[duck] 复读增益 2.59x（原声 RMS 1351）`；`/duck/status` 状态按 `hearing → talking → listening` 切换，`count` 递增；离页日志 `[duck] 离开复读鸭页`。
- 说明：第一版默认 1.2x 变调，用户反馈「似乎不是原声音复读」，已改默认 1.0x 原声回放并加温和增益（`AKU_DUCK_PITCH` 仍可调）；同时修掉播放侧用 TTS 24k 采样率导致的 1.5 倍速变调。
