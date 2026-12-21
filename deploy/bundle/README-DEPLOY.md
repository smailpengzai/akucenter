# AKU Center M21-r39 · 一键部署包（刷机后重装用）

> **M22-r23 重要变更（2026-12-02）：蓝牙整链已下架。**
> WiFi 与蓝牙共用这颗 BCM43438 的 2.4GHz 射频，蓝牙链路常驻会把上行压到 5 Mbit/s 级别。
> 现在 `install.sh` 会自动 `stop + disable + mask` 掉
> `bluetooth / bluealsad / bluealsad-aplay / aku-bluetooth-agent / aku-bt-class / btstart`
> 六个单元，写 `/etc/modprobe.d/aku-no-bluetooth.conf` 拉黑 `bluetooth / btbcm / hci_uart / bnep`
> 并当场卸载模块，删掉 `/etc/asound.conf`（如果它指向 bluealsa）与 `bt_output.json`。
> **本文中所有提到「蓝牙链 / 蓝牙音箱输出 / bt-chain / bluealsad」的段落都属于历史记录**，
> 描述的是 r22 及更早的行为；恢复办法见 README.md 的「M22-r23：蓝牙整链下架 → 怎么恢复」。

这份包是**自包含**的：程序、字体、天气图标、音效、配置、systemd 单元、安装/回滚/卸载脚本全在里面。
除了下面「原厂固件必须提供」的四样东西，不需要再从旧机器里抠文件，也不需要编译环境。

- 版本：`M21-20261112-r31`（M21 修订版：控制台断电/重启 + 负载读数 + 歌词滚动 + 多音源择优）
- 目标机型：sun5i-R8 / ARM32（armv7l），屏幕 162×132 RGB565，Ubuntu 22.04 根文件系统
- **M21-r31：控制台加关机 / 重启，负载读数集中到「运行状态」页**——
  1) **设备控制页**删掉磁盘条，新增「电源」区：`重启` / `关机`（红边区分）。
     点击弹确认（关机额外提示「需要手动拔电再上电」），提交后按钮置灰
     ——因为服务端是「先回 200、延迟 800ms 再执行」，不置灰的话连点会排队两条指令。
     关机前先 `Stop()` 播放：systemd 下电时若 akuplayer 还占着 ALSA，
     单元要等到超时才强杀，表现为「点了关机，画面又亮了几秒」。
     后端 `POST /api/power {action}` 严格只认 `reboot` / `poweroff`（大小写与空格归一化），
     其余一律 400 —— 拼错一个字母就下电，事后排查太痛苦。命令优先 `systemctl reboot/poweroff`，
     不可用时退回裸 `reboot` / `poweroff`。
  2) **运行状态页**新增「负载」区（放在最上面 —— 原来接在十几行的状态表后面，
     打开「状态」页第一屏根本看不到，等于没加），CPU / 内存 / 磁盘三条同宽横排：
     CPU 显示占用 + 1 分钟 load，内存显示 `已用 / 总量 MB (百分比)`，磁盘从设备控制页移来。
     任一条 ≥85% 变橙色。读数复用屏幕时钟页同一份 `sysinfo.ReadLoad()`（只读 `/proc`，
     不 fork 命令），所以屏幕和控制台不会各说各话。
  3) 前端只在「运行状态」页可见时每 3 秒拉一次 `/api/sysload`
     ——`ReadLoad` 的采样窗口要求间隔 ≥2 秒，拉得太密会退化成「每次 sleep 400ms 重采」，
     又慢又只剩瞬时值。
- **M21-r29：缓存条目不再指向已删除的文件（「显示正在播放、其实没声」的隐形杀手）**——
  `prepare()` 命中 `items` 就直接返回旧条目，哪怕那个 `.bin` 已经被外部删掉了
  （手动清 `/dev/shm`、系统清理、tmpfs 回收）。此时 `waitDone` 立即返回「完成」，
  GStreamer 去打开一个不存在的路径：**界面/屏幕显示「正在播放」，设备一点声音没有**，
  日志里连一条下载记录都没有 —— 比直接报错难查得多。
  现在完成态命中会复核文件仍在且大小对得上，对不上就丢条目重新下载。
  回归测试 `TestPrepareRejectsGhostEntry` 钉住。
  另外把「缓存中 100%」也带上数字了：下载完到首帧出声还有 1~3 秒，
  这几秒只显示「缓存中」会让人以为卡死（真机抓帧：21% → 97% → 100% → 正在播放）。
- **M21-r28：重启后缓存目录不再只涨不消**——
  `newCacheManager` 原来不扫描 `/dev/shm/aku-cache`，只有 `prepare()` 才看目录。
  后果：进程重启后磁盘上的旧 `.bin` 既不进 `items`（不参与 `cacheMaxFiles=5` 淘汰、
  也不参与 176MB 字节预算），又不会被复用（`prepare` 命中后才登记）——
  现场见过 6 首残留文件常驻内存盘。现在启动即 `scanExisting()`：
  完整的旧缓存登记成「已完成」条目（可秒命中，也计入淘汰名额），
  过期或 `.done` 与字节数对不上的半截文件直接删（半截文件复用会让 GStreamer
  读到 `Truncate` 预分配的零空洞、卡死无声），没有 `.bin` 的孤儿 `.done` 一并清掉。
  回归测试 `cache_r27_test.go` 钉住这四种情况。
- **M21-r27：超宽歌词改成滚动显示，简介与下一句保持静态**——
  音乐页原来对超宽文字的做法是 `fit()` 逐磅缩到 8pt 再 `truncate()` 裁尾。
  英文长句根本缩不下去：「Trying to forget but I won't let go」11pt 225px、
  缩到 8pt 还有 162px，可用宽度只有 146px，尾部直接被页面边缘切掉。
  现在按「谁需要读全」分配三种处理：
  1) **当前歌词（唯一滚动的一行）** 用「滚到位就停」：取这一句时长的 45%（夹 0.9~4.5s）
     把溢出部分滚完，剩下时间整句停在屏幕上读完，不会刚看全就从左边溜走；
     能 9pt 放下的短句仍然居中静态，一个像素都不动；放不下才用 11pt 滚（字号反而更大）。
  2) **简介（歌手 · 专辑）静态三级降级**：整行放得下用整行 → 放不下只留完整歌手名
     （专辑是次要信息）→ 连歌手名都放不下才 8pt 截断补省略号。
     所以「Michael Learns To Rock · Take Me to Your Heart」现在显示完整的
     「Michael Learns To Rock」，而不是像以前那样切在「…· T」。
  3) **下一句预告静态**：9pt，超宽截断补省略号。它是预告不是「正在唱」，
     跟当前行同速滚动只会让两行互相干扰。
  4) **短歌名居中静态**（颜色照样流光）——16pt 下「晴天」只有 32px，
     原来会横穿屏幕，滚动过程中有一半时间只露半个名字。
  5) 暂停时歌词继续滚（相位冻结在该句已播位置，恢复播放后接着走）：
     暂停正是用户想看全的时候，一停就定格在半句话上。
  6) 裁剪做法是「窗口截图 → 在截图上按偏移绘制 → 贴回」，两端 6px 淡出且只在
     确实被截断的一侧淡出，句首第一个字不会发虚。
  脏行区间仍是 44~117（简介回到静态底图，不必每帧重刷）。
- **M21-r26：所有音源同时检索并择优、缓存看得到进度、预取水位定死（缓存 5 首 / 解析 10 首）**——
  1) **全部音源并发取链 + 全部验活 + 打分排序**。旧策略是「首个达标候选抢跑 + 250ms 收尾」，
     慢一秒才回来的稳定音源根本没机会进池；抢跑赢的那个只要半路 403，整首就挂。
     现在：所有音源同时取链 → 首个达标后再收 700ms（总预算 5s，音源连续失败过则 2.5s）→
     全部候选并发验活（读真实音频头）→ 按「档位达标 → 真实码率/无损 → 音源历史信誉」排序，
     第一名起播。信誉分累计在浏览器 `localStorage`（贝叶斯平滑，新音源不会一次走运就压过老音源）。
     其余已验活候选作为**备选地址**随歌下发（`Song.Alts`）：主链接 403/过期时 Go 直接换备选，
     不用再按歌名去网易重搜同名曲。
  2) **缓存不再是一句干等的「缓存中」**：设备上报 `cache_pct`，屏幕胶囊显示「缓存中 62%」，
     网页状态行和队列徽标同步。屏幕底图按 10% 一档重建（每 1% 重建在单核 ARM 上是白烧 CPU）。
  3) **预取水位**：当前曲起播后立刻开始缓存下一曲，**缓存池 5 首**（含当前，`cacheMaxFiles=5`、
     `prefetchDepth=4`）；**解析地址池 10 个**（含当前，向后预解析 9 首），LRU 淘汰，
     解析结果回填设备队列，播完由 Go 直接接着播（零往返）。预取严格串行 + 300~400ms 错峰，
     不和解码线程抢单核。
  4) **为什么仍然是「整首缓存完再播」而不是边下边播**（三种方案的真机结论）：

     | 方案 | 起播 | 播放 CPU | 风险 |
     |---|---|---|---|
     | 本地 HTTP 流代理边下边播 | ~1s | **45~50%** | libsoup 在回环 HTTP 上 busy-loop，单核被吃满→欠载/无声（r13 已否掉） |
     | 直连上游 CDN 边下边播 | ~1s | ~8%（播放）+ 一份后台落盘 | 带宽翻倍、双 TLS、上游抖动就 underrun、没有本地缓存可复用 |
     | 整首缓存后播（现行） | 下载耗时 | **15%** | 首次听某首要等；但 5 首预取把「顺序听 / 点后面几首」全部变成命中缓存 |

     结论：整首缓存后播 + 5 首预取在这台单核设备上综合最优；首次起播的等待用百分比进度和预取覆盖掉。
- **M21-r25：播放 CPU 从 47% 降到 15%，并修掉「出声了屏幕还显示缓存中」**——
  真机逐段实测（Cortex-A8 单核，48kHz 立体声 FLAC）发现播放开销几乎全在两处：
  1) GStreamer `equalizer-10bands` 用 double 逐样本跑 10 个 biquad，占 **36%**；
  2) `spectrum` 元素每 80ms 做一次 FFT + 总线消息，占 **5~10%**。
  现在两件事都搬进 `akuplayer` 的音频探针，链路里只剩两个 audioconvert：
  - 十段 EQ 改成 float biquad，**立体声走 NEON**（左右声道合成一个 float2 一起算），
    实测 EQ 从 28% 降到 **6%**；首尾两段按 gst 实测响应拟合为搁架滤波
    （低架 30Hz/S=2.0、高架 15kHz/S=0.75），120Hz–18kHz 频响与原来偏差 ≤0.6dB、
    低频段 ≤1.9dB，预设听感不变；十段全 0dB 时直接旁路不计算。
  - 频谱改成「降采样到 6kHz + 16 点 Goertzel」，成本 <1%，柱子加了
    「起音快、回落慢」的平滑，比原来跳变更自然。
  - 整机实测：播放时 `akuplayer` 从 **47~52% 降到约 15%**，系统 load 明显下降。
  另外修掉屏幕状态：`musicKey()` 漏了 `Buffering` 字段，缓存结束转「正在播放」时
  静态底图不重建，胶囊会永远停在「缓存中」——已加入 key 并补了回归测试。
- **M21-r24 修复：放着放着没声音（播完等下一首时卡在「缓存中」不出来）**——
  现场：一首放完，控制端页面在后台 / 已关闭，或者音源取链失败。设备把 `auto_next` 置上后
  会被浏览器 `ClaimAutoNext` 领走（`AutoNext` 变 false）却没有链接推回来，旧逻辑
  「`!AutoNext` 就直接返回」放过了这种状态，于是永久停在 `connecting + buffering`：
  一点声音都没有，界面还显示播放中 / 缓存中，只有手动再点一首才恢复。现在：
  1) 超时判定改成看「还在等下一首 + 没有进度」，被控制端领走也照样收尾，20 秒必停
     （`Active` 保留，面板留在音乐页，点播放即可继续）；
  2) 5 秒没人送链接时设备自己用内置兜底取链接上，浏览器关着也能连播；
  3) 缓存淘汰同时保护「下一首」，不再出现播完那一刻重新下载、中间 5~10 秒静音；
  4) 音源脚本宿主不再在脚本执行完立刻把 `lx` 换回去，修掉
     `初始化失败: globalThis.lx.send is not a function`（异步发 `inited` 的音源会整个失效）。
- **M21-r23 修复：安装自检「/api/services 无响应 → 自动回滚」的误判**——
  `/api/services` 原来逐项 fork `systemctl`（11 个单元约 0.87 秒），安装过程中 systemd 正忙着
  停 4 个老服务、起 akucenter，这串调用能被拖到 5 秒以上，自检 `curl --max-time 5` 超时就
  判定失败并回滚，其实文件已经装好、服务也正常。现在：
  1) 一条 `systemctl is-active -- u1 u2 …` 批量取状态（蓝牙链 enabled / active 各一条），
     进程数从 17 个降到 3 个，实测 0.87s → 0.16s；
  2) 服务状态加 3 秒缓存 + 启动预热 + 单飞刷新，`/api/services` 常驻毫秒级返回；
  3) 启停服务后立刻失效缓存，页面不会看到旧状态；
  4) 自检接口改 3 次重试 × 10 秒，并支持 `AKU_SKIP_API_CHECK=1 ./install.sh` 跳过接口自检。
- **M21-r22 新增：流畅度 / 衔接 / 状态 / 分页 / 播放列表**——
  1) **衔接**：控制端预解析到下一首后把链接回填进设备队列，当前曲播完 Go 直接接着播，
     不再等浏览器 1 秒轮询 `auto_next` 再取一次链；下一首没有链接时才回落到原路径
     （20 秒没人领取会自动停，不会永远卡在「缓存下一首」）。
  2) **状态不跳电台**：新增 `State.active`（音乐会话），一首歌播完、下一首还在缓存时
     播放器面板继续停在音乐，只有点「停止」或电台抢占才切回电台；暂停也不切。
  3) **更快显示「正在播放」**：起播解锁除 ALSA `RUNNING` 外，还看 `akuplayer` 写出的
     频谱序号是否在推进——听到前奏时界面就已经是「正在播放」，蓝牙 / USB 输出同样有效。
  4) **分页**：搜索 / 榜单 / 歌单统一单页 50 条，列表下方「上一页 / 下一页」翻页，
     不再把几百首一次性塞进列表（单核设备滚动更顺）。
  5) **播放列表**：每行「＋」把单曲加入播放列表，「加入播放列表」把整列入队，
     只入队不打断当前播放；设备空闲时自动从新加入的第一首开始播。
  6) **资源**：顶部播放器复用音乐页的状态轮询（不再重复请求）、频谱轮询在后台标签页暂停、
     看门狗 goroutine 正常播完即退出、预取由 5 首收到 3 首并留 400ms 间歇。
- **M21-r17 修复（r22 保留）：点下一曲立即切歌、缓存期间时间冻结**——点击下一曲后设备状态马上切到目标曲，
  界面显示「音乐缓存中 · 时间暂停，就绪后出声」；Go 先切状态再去下载整首音频，
  下载完等旧进程真正释放 ALSA、且新进程以同一 PID 进入 RUNNING 才起表。
- **M21-r21 修复（r22 保留）：设备已在播放却一直显示「缓存中」**——切歌提示原来只靠「歌名严格相等」退出，
  搜索结果与设备端歌名有细微差异（或切歌由别的控制端发起）时永不命中，现场设备 `buffering=false`、
  进度正常在走，界面却永久停在缓存提示。现在改为任一条件即交回真实状态：歌名匹配 / 过 3 秒宽限期且设备已解冻 /
  45 秒绝对超时 / 设备已停止或出错。
- **M21-r20 修复：播完卡死不再无声**——公网机现场：216 秒的歌播到 493 秒仍显示「正在播放/播放中」，
  ALSA 一直 RUNNING 但早已没有音频数据，`mpegaudioparse0` 线程空转拉高 CPU。
  新增播放看门狗：进度超过曲长 + 8 秒即判定卡在 EOS，主动结束进程并按「正常播完」触发下一曲
  （不误报失败、不累加失败计数）。Play 与 Seek 两条起播路径都覆盖。
- **M21-r19 修复：缓存期间状态统一显示「缓存中」**——设备屏幕状态栏原来只要 `playing=true`
  就显示「正在播放」，整首下载期间明明没出声却写着正在播放；现在 `render.MusicInfo`
  增加 `Buffering` 并由 `toMusicInfo` 从播放器状态透传，屏幕改显「缓存中」。
  播放器徽标「缓冲中」→「缓存中」，队列当前曲标签在缓存期间也从「正在播放」→「缓存中」。
- **M21-r18 修复：控制台版本号同步**——`index.html` 里写死的角标 / 页脚从 r13 更新到 r18
  （r14~r17 只改了 `VERSION`，界面一直显示旧号）；安装自检新增「页面版本号已同步」检查，
  防止以后再漏。
- **M21-r7 新增：十段 EQ + 音乐律动**——`bin/akuplayer` 是一个 14KB 的 GStreamer 辅助程序，
  用 `playbin` 的 `audio-filter` 串接 `equalizer-10bands` + `spectrum`（`gst-play` 无法插滤镜）。
  十段中心频率 29Hz ~ 15kHz，内置平坦 / 流行 / 摇滚 / 爵士 / 古典 / 人声 / 电子 / 重低音 /
  高音增强 / 夜间共 10 套预设，也可逐段拖成自定义；配置写 `eq.json`，生效值写 `eq.txt`，
  `akuplayer` 每 400ms 检查内容变化热重载，**切换与拖动都不中断播放**。
  频谱每 80ms 通过 GStreamer 总线写出 16 段幅度，设备屏幕状态区与控制端播放器各画一排彩色律动柱，
  是真实音频驱动而非随机动画；停止播放后超过 1.5 秒无新数据自动落下。
  没有辅助程序时自动降级为原来的 `gst-play-1.0`（无 EQ / 律动），老设备仍可播放。
- **M21-r6 新增：机身按键直接控制音乐**——放音乐时头顶电源键变成「暂停 / 继续」
  （连按、长按也只当一次，不会跳回机器人互动或 UAC 切换）；音量 + 单击 **音量 +1**、双击 **下一曲**，
  音量 − 单击 **音量 −1**、双击 **上一曲**，到头循环。此时音量键由 akucenter 本机
  `EVIOCGRAB` 独占，步长 1 写 `amixer`，双击只切歌不额外改音量。切歌在设备端完成：
  队列里没有播放链接时走 Go 内置兜底取链（复用 `/api/music/resolve` 的同一份实现），
  **控制端浏览器不在线也能按机身键切歌**，解析结果回写队列避免重复请求上游。
  停止播放后按键自动恢复原来的机器人手势与系统音量行为；控制台「物理按键」面板
  同时展示普通 / 放音乐时两套映射，并提供电源双击、音量−双击等模拟按钮。
- **M21-r5 新增：统一播放器 + 歌词面板**——原来左列只有电台控件、音乐控件藏在右列「音乐」tab 里，
  现在合并成左列同一张「正在播放」卡片，控制台每秒读 `/api/music/status` 按当前播放源切换：
  放音乐显示「上一首 / 暂停 / 停止 / 下一首 + 可拖动进度条」，否则显示「上一台 / 播放 / 停止 / 下一台」，
  切到任意 tab 都能随时控制。歌词移到播放器**最上方**：不放音乐时整块隐藏，放音乐才出现；
  标题右侧圆形「−」收起、「+」展开，折叠状态沿用 r4 的 UI 快照跨端同步。
  音乐页只保留浏览列表与音源设置，并加「↑ 播放器」按钮方便窄屏 / 手机一键回到播放器。
- **M21-r4 起：多端状态同步、播放列表**——音乐页的浏览方式、平台、关键词、
  选中的榜单 / 歌单、结果列表、页码、滚动位置、音质与歌词展开状态，
  都会作为一份快照写到设备端 `music_ui.json`（带自增 `rev` 与最后修改的客户端标识）。
  各控制端每秒轮询 `GET /api/music/ui?rev=N`，`rev` 变了且不是自己改的就整体套用，
  所以电脑上打开一张歌单，手机打开控制台就是同一张歌单；刷新页面、重启或覆盖升级都不丢。
  收藏 / 最近播放的变动带 `lib_rev`，其它端会自动刷新 ♥ 状态与列表。
  新增「播放列表」模式：直接读设备端当前队列（`/api/music/status` 的 `queue` / `index`），
  正在播放的那首高亮，可在列表里任意点歌切播、移除单曲或清空队列；
  队列编辑（`POST /api/music/queue`）与「播完自动下一首」（`POST /api/music/advance`）
  都在设备端完成，多端同时在线也不会把下一首重复推送两次。
- **M21-r3 起：进度条可拖动、最近播放、收藏**——音乐页进度条改成可拖动滑块，
  松手后设备用 `gst-play-1.0 --start-position` 从新位置重新拉流，Go 侧把计时基准回拨，
  歌词与屏幕进度一起跳到新位置（暂停时拖动仍保持暂停）。新增「最近播放」列表
  （设备端 `music_library.json`，上限 **1000 首**，去重置顶、升级不丢）与「收藏」列表
  （增删查、一键清空、任意结果行点 ♥ 收藏），两个列表都能整列播放、分页加载。
  列表只存元数据不存过期链接与歌词，播放时重新取链。播放器改用 `gst-play-1.0`，
  内部仍是 `playbin → alsasink`；电台继续用 `gst-launch-1.0`，两条链路互不干扰。
- **M21-r2 起：各平台排行榜 / 歌单**——音乐页顶部有「搜索 / 排行榜 / 歌单」三种浏览方式。
  排行榜支持**网易云 / QQ音乐 / 酷狗 / 酷我 / 咪咕**五个平台（酷狗动态拉全量 57 个榜，
  其余照 lxserver 的榜单清单内置），歌单支持**网易云 / QQ音乐 / 酷狗 / 酷我**四个平台的
  推荐、分类标签、最热 / 最新排序和歌单搜索（搜索统一走网易云）。
  榜单 / 歌单里的歌曲与搜索结果共用同一条播放队列，支持单曲点播、「播放整列」、
  「加载更多」翻页；取链照旧优先自定义音源、上游不可用时落 Go 内置兜底，
  声音仍从机身喇叭出来、屏幕仍显示歌名与 LRC 歌词。
  抓法照 lxserver 的 `leaderboard/boards|list` 与 `songList/tags|list|detail|search`：
  Go 直连平台公开接口，只拿元数据，不实现 weapi / wbdCrypto / infSign 这类私有签名，
  也不引入 Node 或任何外部服务。
- **M21 新增：在线音乐（控制台「伙伴」后面）**——控制台多一个「音乐」页，可按平台搜索
  （网易云 / QQ音乐 / 酷狗 / 聚合），结果一键推送到设备；声音走 GStreamer `playbin → alsasink`
  从机身喇叭出来，屏幕自动切到音乐页，歌名彩色跑马灯 + LRC 当前行 / 下一句同步显示，停止后回时钟页。
  抓取方式照 lxserver 的两段式：**搜索只拿元数据，播放链接 / 歌词 / 封面由 LX 自定义音源解析**；
  默认自动导入开源星海音乐源，支持粘贴 URL 或上传 `.js` 文件自定义导入，以及启停 / 删除 / 排序。
  音源脚本用控制端浏览器执行（`globalThis.lx` 宿主 + Go `/api/music/fetch` 跨域代理），
  上游令牌服务临时不可用时自动切到 Go 内置公开接口 `/api/music/resolve` 兜底取链，不会整页失效。
  播放链接经 `/api/music/stream` 本地代理（带 UA / Referer / Range）绕防盗链，
  音乐与电台 / 蓝牙共用喇叭仲裁，同一时间只让一个占用者出声。
  **不需要 Node.js、不需要 any-listen、不需要任何外部服务**，全靠 akucenter 一个 Go 二进制。
- **M20-r3 新增：蓝牙只有一个开关**——服务状态里的「蓝牙（整链开关）」一条覆盖
  `bluetooth → bluealsad → bluealsad-aplay → 配对 agent → 设备 class` 五个上层服务：
  开启后台按序补齐并唤醒功放，关闭逆序停这五个；`btstart` 固件层常驻（实测卸掉后
  `hci0` 不会自动重新枚举，会导致开关再也开不回来），因此「关 → 开」几秒即可完成。
  原先 4 行蓝牙服务、「一键拉起蓝牙链」按钮、资源页蓝牙启停与「参与仲裁」开关全部移除
- 主程序 `bin/akucenter` SHA256：`e49da9b41d7183eac01f8350942602c0a83ac32862457ef5e81469cf0695c0cc`（MD5 `52ef80649cab04447cc3cdb60d7b014c`）
- 开机动画 `bin/akuboot` SHA256：`130f2dab48c798d09f73e6ffe712c15310218ed8ea98c7de76db0ebc5d7a8864`
  两者都是静态链接 ARMv7 ELF（`CGO_ENABLED=0`，不依赖 glibc 版本）
- **M20-r2 新增：开机动画回来了**——独立 `bin/akuboot` 在 `akucenter` 接管 `/dev/fb0` **之前**播放，
  自带科技感程序化动画（零素材、刷机后也一定能播），也可在 `boot.conf` 里切成
  `vendor`（随机播原厂 `booting / miui / 404 / harm / charging1 / xp` 六套 BMP）、`random` 或 `off`；
  自写 8/24bit BMP 解码，不依赖原厂 `play_bmp_sequence`
- **M20-r2 新增：蓝牙与功放开机保障**——`aku-boot-hw.service` 显式按序拉起
  `btstart → bluetooth → bluealsad → bluealsad-aplay → 配对 agent → 设备 class`，
  功放停在 0/63 时唤醒到 43/63（不覆盖用户音量），完全不依赖 `sysboot`；r3 起由控制台唯一的「蓝牙」总开关复用同一脚本
- **M20-r2 新增：USB 声卡直换启动方式**——原来靠 `sys_boot` 的 GAudio 按键页，
  现在改成独立 `aku-uac.service`（包内自带脚本），控制台「资源功能」按钮 / 电源键四连击 /
  `POST /api/uac/start` 都能启停；停止后把 USB gadget 交回 ADB；与蓝牙按同一资源互斥
- **M20-r2 新增：开机天气一直重试**——首次成功前按 3s→30s 退避持续重试，拿到数据才进入
  10 分钟刷新周期，不再空等 10 分钟；切城市也立即重拉；`/api/state` 暴露 `boot_ready / attempts / retrying`
- M20 新增：**屏幕音量对齐机器真实档位并实时刷新**——旧版把 `amixer get "Power Amplifier"`
  里的 `[24%]` 误当音量，实际机器档位是 `Mono: 15`（量程 0~63，来自 `Limits:`）。
  本版改读原始档位，屏幕底栏显示 `V15`，Web 状态表显示 `15 / 63（机器档位）`；
  音量单独走 1 秒轮询（`-vol-interval`，只跑 `amixer`、不重算 CPU），Web 改音量、
  机身音量键按下、外部 `amixer` 改动都会立刻唤醒渲染重画底栏，不再等 30 秒的 `sys-interval`
- M20 新增：**电台播放时台名彩色跑马灯**——台名从静态底图移到动态层，10fps 无缝左移
  （22px/s），按逐像素屏幕 x + 时间相位取高饱和彩虹色，4 秒一轮流光，左右 10px 淡出，
  短名自动撑满窗口避免同屏重复；停播或关彩带退回居中静态白字。控制台「设置」里可开关，
  也可用 `-marquee=false` 启动关闭。顺带修掉电台页时长胶囊 `00:00` 的空心方框数字
- M17 优化：时钟页右下角太空人动画比 M16 **放大 44%、亮度翻倍**——帧包改成
  `assets/animation.anim`（48×48 / 52 帧 / 10fps，117 KB），离线裁掉原图四周留白、
  线条补 gamma 提亮与纯白核心膨胀，绘制 alpha 72%→100%；日期行压到 9pt 给右侧让出分栏。
  由原厂 `animation.gif` 离线压缩而来，设备端**不需要**原厂 GIF，也不需要 GIF 解码库
- M18 新增：时钟页天气城市（如「广州」）右侧上下两行显示 CPU 与内存百分比，数据来自
  `/proc/stat` / `/proc/meminfo`，30 秒刷新一次；不 fork 外部命令、不增加常驻采集线程，
  当时控制台「设备控制」页面未动（磁盘条保留）
- M19 新增：控制台去掉「已移除 sysboot / showtime / fm」提示，资源占用页不再列出
  `sys_boot 动画 / Showtime 动画 / 老网络 FM / 网易云音乐` 四行；服务状态与功能优先级
  两处都补齐启停，**启动前先把同一资源上的其它服务让出去**（同一资源只保留一个占用者），
  不占屏幕的服务启动后画面默认回到时钟页；磁盘条、时钟画面 CPU/内存读数保持不变
- 默认安装目录 `/opt/aku/akucenter`，控制台 `:8090`（兼容 `:8080`）

---

## 一、刷机后先确认这四样（原厂固件自带，缺了会降级但不影响主体）

| 依赖 | 用途 | 缺失后果 |
|---|---|---|
| `/dev/fb0` | 屏幕 | **装不了**，脚本直接报错 |
| `/dev/input/event0` / `event1`（axp20x-pek 电源键、lradc 音量键） | 物理按键 | 按键失效；脚本会自动按设备名重新探测并改写 `keys.json` |
| `/opt/aku/web/emotions` | 经典 BMP 表情兜底 | 只影响兜底，60 套自绘表情照常 |
| `/opt/aku/xiaozhi/xiaozhi.sh` + `akuweb(:80)` | 电源键第三站「小智」 | 小智起不来，时钟/机器人两态仍正常 |
| `/opt/aku/web/{booting,miui,404,harm,charging1,xp}` 的 BMP 帧 | 仅 `boot.conf` 里 `BOOT_ANIM=vendor / random` 时用 | 默认 `tech` 科技感动画是程序化绘制，**零素材也能播** |
| `/sys/kernel/config` 的 configfs + `/sys/class/udc` | 仅 USB 声卡直放用 | 直放起不来，蓝牙 / 电台 / 时钟不受影响（脚本已随包自带，无需原厂二进制） |

天气要联网；包的 `config/fm.json` 是电台表缓存，断网也能听已缓存频道。
**字体不再依赖原厂**：`fonts/HarmonyOS_Sans_SC_Regular.ttf` + `fonts/wwDigital.ttf` 已随包安装，systemd 单元里显式指过去。

---

## 二、三种装法，任选一种

### 方式 A：在电脑上一条命令（推荐）

在项目根目录（`deploy/` 的上一级）：

```bash
bash deploy/onekey.sh 192.168.0.108
```

脚本会用 SSH 把 `dist/akucenter-m21-r31-armv7l.tar.gz` 传到设备 `/tmp`，解包后执行包内 `install.sh`，最后再查一次健康接口。
刷机后 IP 变了就把 IP 换成新的；密码默认 `123456`，可用 `AKU_PASS=xxxx bash deploy/onekey.sh <IP>` 覆盖。
这个入口依赖本机 Python + paramiko（项目里 `deploy/push.py` 用的同一条链路，因为这台设备的 SFTP 协商会失败）。

### 方式 B：把包拷到设备上装

```bash
scp dist/akucenter-m21-r31-armv7l.tar.gz root@192.168.0.108:/tmp/
ssh root@192.168.0.108
cd /tmp && tar -xzf akucenter-m21-r31-armv7l.tar.gz
cd akucenter-m21-r31 && ./install.sh
```

也可以把包放进 U 盘挂到设备上，同样解包执行 `./install.sh`。

### 方式 C：只推二进制升级（不重装）

日常改代码后仍用原来的 `python deploy/push.py --no-install` + 手动替换二进制；
重装/刷机才用本包。升级时 `install.sh` 会识别为「覆盖升级」，**保留**现有 `pet.json`、`ui.conf`、`keys.json` 等数据。

---

## 三、install.sh 做什么

1. 前置检查：root、armv7l、`/dev/fb0`、分区余量 ≥40MB、包内全部文件 SHA256 校验、功放值与外部依赖告警。
2. 备份：目录已存在时打成 `/opt/aku/akucenter.pre-install-<时间戳>.tar.gz`（排除历史 `.bak` 和日志），只留最近 3 份；同时记下 systemd 单元与各原厂服务的自启状态到 `.pre-state`。
3. 让出资源：停 `sysboot / sys_boot / showtime / fm / akumanager` 并取消它们的开机自启（否则会抢 `/dev/fb0` 和 `:8080`），清掉残留绘制进程。`akuweb / akuapp / bluealsad` 不动，仲裁器和小智要用。
4. 安装：二进制（`bin/akucenter` + `bin/akuboot`）、`fonts/`、`icons/`、`sounds/`、`assets/`、配置、脚本、文档，生成 4 个 systemd 单元（`akucenter` / `aku-boot-anim` / `aku-boot-hw` / `aku-uac`）。开机动画与硬件保障单元**只 enable、不当场启动**，下一次 reboot 才按 `Before/After` 顺序播；`aku-uac` 只装不 enable。
5. 按 `/proc/bus/input/devices` 里的 `axp20x-pek` / `lradc` 自动重写 `keys.json`，刷机后 event 编号变了也不会按错键。
6. `daemon-reload` → `enable`（开机自启）→ `start`。
7. 自检：`/api/health`、画布与真实显存两张 PNG、`/api/state` `/api/pet/state` `/api/keys/state` `/api/xiaozhi/state` `/api/services` `/api/uac/state`，外加 M20 / M20-r2 / M20-r3 / M21 / M21-r2 / M21-r3 / M21-r4 / M21-r5 / M21-r6 / M21-r7 的字段与单元自检（M20-r3 确认 `/api/services` 只有 `bt-chain` 一个蓝牙开关；M21 确认播放器 / 平台清单 / 音源宿主脚本 / GStreamer；M21-r2 确认榜单与歌单平台清单、榜单清单、歌单分类、音乐页浏览逻辑；M21-r3 确认最近播放 1000 首上限、收藏接口、进度拖动脚本与页面控件、gst-play-1.0 存在；M21-r4 确认跨端 UI 快照接口、同步脚本、播放列表模式、队列编辑 / 原子领取下一首与队列接口可用性；M21-r5 确认统一播放器卡片、歌词按播放状态显隐与 −/+ 折叠、播放器跳转按钮、播放控件全局唯一；M21-r6 确认 `/api/keys/state` 的 `music_mode` / `music_mapping`、设备端切歌映射与页面模拟按钮；M21-r7 确认 `bin/akuplayer` 可执行、`/api/music/eq` 预设与自定义接口、`/api/music/spectrum` 频谱接口及页面 EQ 面板 / 律动条）；日志里不得出现 fatal/panic。任一步失败自动回滚到安装前状态。

### 参数

| 参数 | 说明 |
|---|---|
| 无参数 | 全新安装或升级，装完启动 + 开机自启 |
| `--check` | 只体检，不改系统（刷机后建议先跑一次） |
| `--no-enable-boot` | 装完启动但不开机自启（回到 M1~M14 的老行为） |
| `--reset-data` | 升级时也用包内初始数据覆盖养成状态 |
| `--volume N` | 装完把功放设成 N/63（默认**不改音量**）；刷机后无声时用 `--volume 43` |
| `--prefix DIR` | 改安装目录，默认 `/opt/aku/akucenter` |
| `--port N` | 改控制台端口，默认 8090 |
| `--force` | 跳过架构检查（只在 x86 上排错用） |

脚本会读 `amixer get 'Power Amplifier'` 并报告当前功放值；**为 0 时只告警不擅自改**，因为静音可能是你有意设的。
`config/volume.conf` 里记着之前常用的 43/63，只是建议值。

### 数据策略（重要）

- **全新安装**：写入包内初始状态 —— 小酷 Lv4 / 造型 `miku` / `neon` 主题 / 亮度 100 / 15 段拟音音效。
- **覆盖升级**：只更新程序与静态资源，现有 `*.json` `*.conf` `sounds/` 一律保留；仅当某个配置文件缺失时才补齐。
  例外：`services.json`（服务清单）与 `boot.conf`（开机行为）属于程序配置、**升级时强制跟着包更新**，否则新单元不会出现在控制台。
- 想回到出厂养成状态：加 `--reset-data`，或删掉 `pet.json` 后重跑。

### 开机行为 `boot.conf`（装完在 `/opt/aku/akucenter/boot.conf`）

```ini
BOOT_ANIM=tech        # tech / vendor / random / off
BOOT_ANIM_MS=80       # 每帧延时
BOOT_ANIM_MAX=6       # 动画最长秒数（防卡开机）
BOOT_ANIM_VENDOR_DIR=/opt/aku/web
BOOT_BLUETOOTH=1      # 开机显式拉起蓝牙链
BOOT_AMP_RESTORE=1    # 功放为 0/63 才唤醒
BOOT_VOLUME=43
```

改完下次重启生效；`bash /opt/aku/akucenter/extras/aku-boot-hw.sh` 可随时手动重跑硬件保障。
想看原厂六套 BMP 动画就设 `BOOT_ANIM=vendor`（随机一套）或 `random`（含科技感混抽）；
默认 `tech` 是零素材的程序化动画，刷机后原厂帧目录不在也能播。
手动重播：`/opt/aku/akucenter/bin/akuboot -mode tech -max 6`。

---

## 四、装完怎么验收

```bash
systemctl is-enabled akucenter     # enabled
systemctl is-active akucenter      # active
curl -s localhost:8090/api/state   # page / theme / brightness / xiaozhi
curl -s localhost:8090/api/screen-raw.png -o /tmp/s.png   # 真实显存
```

浏览器打开 `http://<设备IP>:8090`：

- 时钟页：白色大时间 + 青色硬边秒数（M15 修掉的糊边/抖动）+ 右下角 10fps 太空人动画（M16 加入 / M17 放大提亮）
- 顶部「广州」后面上下两行：`CPU xx%` / `内存 xx%`（M18，30 秒刷新；天气行下移 3px 让出空间，`/api/state` 的 `sys.load` 可核对原始数值）
- 动画开关：控制台「界面设置 → 动图」；也可 `curl -X POST -d '{"anim":false}' localhost:8090/api/anim`
- 伙伴页：造型四档 `参考图 / Q 版 / 半写实 / 真实`，60 套表情可用
- 页面按钮条：`时钟 / 机器人 / 小智 / 黑屏 / 测试`
- 电源键单击三态轮转：`时钟 → 机器人 → 小智 → 时钟`

---

## 五、出问题时

| 命令 | 作用 |
|---|---|
| `./rollback.sh --list` | 列出可回滚备份 |
| `./rollback.sh` | 回到安装前版本（含旧 systemd 单元与自启状态） |
| `./uninstall.sh` | 停服务、取消自启、删 unit，**保留**数据与备份 |
| `./uninstall.sh --purge` | 连 `/opt/aku/akucenter` 一起删 |
| `./extras/restore-sysboot.sh` | 恢复原厂开机动画与按键 |
| `./extras/bt-tune/check.sh` | 蓝牙 A2DP 调优自检（可选，不装也能用主体功能） |

排障顺序：`tail -50 /opt/aku/akucenter/akucenter.log` → `systemctl status akucenter` → `curl localhost:8090/api/health`。

常见情况：

- **屏幕被原厂动画覆盖**：`sysboot / showtime` 没停干净，`install.sh` 已处理；手动 `systemctl stop sysboot showtime` 再 `systemctl restart akucenter`。
- **字体缺失导致中文变方框**：检查 `fonts/HarmonyOS_Sans_SC_Regular.ttf` 是否被删；程序单元里 `-font-cn` 显式指向它。
- **按键没反应**：`cat /proc/bus/input/devices` 看设备名；`keys.json` 里两个 `/dev/input/eventX` 是否与实际一致。
- **右下角动画没出现**：`ls -l /opt/aku/akucenter/assets/animation.anim`（应有 119,824 字节），
  `grep -o '\"anim\":[a-z]*' <(curl -s localhost:8090/api/state)` 应为 `true`；
  再看日志有没有 `时钟动画: ... (48x48, 52 帧, 100ms/帧)`。帧包缺失只降级，时钟页照常工作。
- **装完没声音**：`amixer get 'Power Amplifier'` 看 `Mono` 行，量程 0~63；为 0 就是静音。重跑 `./install.sh --volume 43`，或在控制台拖音量条。刷机后原厂服务可能没初始化功放，脚本会在 0 值时给出告警。
- **播了很久突然没声音，但进度还在走**（M21-r20 已修）：`curl -s localhost:8090/api/music/status | grep -o '"elapsed":[0-9.]*\|"duration":[0-9.]*'`，若 elapsed 超过 duration 很多、且 `cat /proc/asound/card0/pcm0p/sub0/status` 仍是 RUNNING，就是 GStreamer 卡在 EOS。升级到 r22 后看门狗会在曲长 + 8 秒时强制切下一曲；临时处理可在控制台点「下一曲」或 `kill $(pgrep -f 'bin/akuplayer' | head -1)`。
- **音乐明明在播，界面却一直显示「缓存中」**（M21-r21 已修，r22 保留）：`curl -s localhost:8090/api/music/status | grep -o '"buffering":[a-z]*\|"elapsed":[0-9.]*'`，若 `buffering=false` 且 elapsed 在增长，说明设备端正常、只是浏览器切歌提示没退出。刷新页面可立即恢复；r22 起会按设备状态与超时自动兜底退出。
- **安装打印 `[X] /api/services 无响应` 然后自动回滚**（M21-r23 已修）：文件其实已经装好了，
  回滚是自检超时触发的误判，不是安装失败。在设备上确认：
  `systemctl is-active akucenter`、`curl -s -o /dev/null -w '%{http_code} %{time_total}\n' localhost:8090/api/services`。
  r23 之前这个接口要 fork 17 次 `systemctl`（约 0.87 秒），安装时 systemd 忙，容易冲过 5 秒超时。
  临时绕过：`AKU_SKIP_API_CHECK=1 ./install.sh`（跳过接口自检，其余仍会校验）；r23 起接口走缓存，
  常驻毫秒级，自检也改成 3 次重试 × 10 秒。
- **公网机负载高 / SSH 连不上（握手超时）**：单核机器上几十个 `sshd: unknown [priv]` 进程通常是 SSH 端口暴露公网被暴力破解，不是播放器的问题。在**设备本地终端**（或云控制台 VNC）执行：
  ```bash
  # 看攻击来源
  netstat -tn 2>/dev/null | grep ':22 ' | awk '{print $5}' | cut -d: -f1 | sort | uniq -c | sort -rn | head

  # 每个来源 IP 60 秒最多 3 次新连接（设备本地 SSH 端口是 22，公网 28022 是 NAT 映射）
  iptables -C INPUT -p tcp --dport 22 -m state --state NEW -m recent --set --name SSHLIMIT 2>/dev/null || \
  iptables -A INPUT -p tcp --dport 22 -m state --state NEW -m recent --set --name SSHLIMIT
  iptables -C INPUT -p tcp --dport 22 -m state --state NEW -m recent --update --seconds 60 --hitcount 4 --name SSHLIMIT -j DROP 2>/dev/null || \
  iptables -A INPUT -p tcp --dport 22 -m state --state NEW -m recent --update --seconds 60 --hitcount 4 --name SSHLIMIT -j DROP

  # 清掉堆积的未完成认证连接（已建立的会话一般不断；执行后等一分钟再连）
  systemctl restart ssh
  ```
  更稳妥的长期做法：在云安全组只放行自己常用的公网 IP，或改密钥登录并禁用密码登录。规则重启后失效的话，把 iptables 两行写进 `/etc/rc.local` 或做成 systemd 单元。
- **小智不启动**：`akuweb` 是 enabled 但可能被外部停掉，M14 起已做进程兜底（直接执行 `xiaozhi.sh`）；确认 `/opt/aku/xiaozhi/` 目录存在。
- **:8090 被占**：`ss -ltnp | grep 8090`，停掉占用进程或用 `--port` 换端口。

---

## 六、包内结构

```
akucenter-m21-r39/
├── install.sh / uninstall.sh / rollback.sh   # 一键部署 / 卸载 / 回滚
├── akucenter.service                        # systemd 模板（__PREFIX__/__PORT__ 占位）
├── bluealsad.service                        # 蓝牙音箱输出（A2DP sink + source / SBC）
├── VERSION / SHA256SUMS / README-DEPLOY.md
├── README.md                                # 完整项目文档（M1~M21）
├── bin/akucenter                            # ARM32 静态二进制
├── fonts/                                   # 中文黑体 + 数字字体
├── icons/                                   # 6 张天气图标
├── assets/animation.anim                    # M17 太空人动画帧包（119,824 B）
├── sounds/                                  # 15 段拟音 WAV + .pack 标记
├── config/                                  # 养成/主题/仲裁/按键/服务/电台/站点表/音量建议值
└── extras/                                  # 蓝牙调优、恢复原厂脚本
```

`SHA256SUMS` 只用于**解包后、安装前**校验包内文件；装到 `/opt/aku/akucenter` 后目录结构会变平，那份清单不再适用。

### 蓝牙音箱输出（r32~r39）

控制台「蓝牙」页要把**设备自己**的声音推到蓝牙音箱（本机喇叭同时静音），
依赖三样东西，`install.sh` 会自动处理前两项：

| 依赖 | 来源 | 缺失时的表现 |
|---|---|---|
| `/usr/bin/bluealsad` | 厂家固件自带（bluez-alsa 定制版） | 蓝牙页能看状态，但不能切「用作输出」 |
| `/etc/systemd/system/bluealsad.service` | 本包 `bluealsad.service` 模板 | 没有 A2DP endpoint，音箱不出声 |
| `-p a2dp-source` | 模板自带；老机器用 drop-in 补 | 只能手机推歌进来，设备自己的歌出不去 |

脚本的处理顺序：二进制缺失 → 尝试用包内 `bluealsa/bluealsad`（打包时放进去才有）；
单元缺失 → 装模板；单元在但只有 `a2dp-sink` → 补
`/etc/systemd/system/bluealsad.service.d/zz-a2dp-source.conf`（要回退删掉该文件并
`systemctl daemon-reload` 即可）；最后 `systemctl enable bluetooth bluealsad`。

`/etc/asound.conf` 由程序在「切换输出」时自己写（指向 `bluealsa` 的 PCM），
切回本机喇叭会把该文件删掉，不需要手工维护。

动态库缺了（纯净系统常见 `libfdk-aac.so.2`、`libsbc.so.1`）：
`apt-get install -y libsbc1 libfdk-aac2 libbluetooth3`。

### 实时通道（r39）

页面不再用一堆 HTTP 轮询：`/api/ws` 一条 WebSocket 承载音量、频谱、界面版本、
系统状态、电台状态、音乐状态和屏幕镜像。切页 / 切后台立即退订，服务端对没人订阅的
topic 一次计算都不做。所有 HTTP 接口原样保留——WS 连不上（旧浏览器、代理不放行）时
页面会自动退回轮询，功能不变。
