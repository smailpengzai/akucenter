# AKU Center M21-r7 · 另一台机器功能测试包

这个包用来把**当前 M21-r7 的全部功能**搬到另一台机器上试，不需要那边有 SSH、不需要编译环境、也不需要原厂屏幕。
M21 相对 M20 新增：控制台「伙伴」后面多了「音乐」页——按平台搜索（网易云 / QQ音乐 / 酷狗 / 聚合）、
LX 自定义音源导入（默认星海音源，支持粘贴 URL / 上传 .js）、播放链接解析、设备喇叭出声、
屏幕同步显示歌名与滚动歌词；音源上游失效时自动切到 Go 内置公开接口兜底取链。
虚拟画布测试机上能完整试 Web 音乐页与全部 API（`/api/music/search`、`/api/music/sources`、
`/api/music/resolve`、`/api/music/status`），但**不会真的出声**（测试机没有 sun4i-codec 功放，
也没有 `/dev/fb0`）；真机模式才有声音和屏幕歌词。
开机动画（独立 `akuboot`，虚拟画布模式自动跳过）、开机天气持续重试、蓝牙链 / 功放开机保障、
USB 声卡直放（`aku-uac` + 控制台按钮 / 电源键四连击）是**真机硬件功能**，
虚拟画布测试机上只能看到状态接口（`/api/uac/state`、`/api/boot/hw`）与控制台按钮，不会真的操作声卡或 systemd 单元。
和正式部署包 `akucenter-m21-r7-armv7l.tar.gz` 的区别只有一处：多带了三个架构的二进制和一个会自动判断环境的 `deploy.sh`。

## 一、只传一个文件就行

把 `akucenter-m21-r7-testkit.run` 拷到另一台机器（U 盘、scp、网盘都行），然后：

```bash
bash akucenter-m21-r7-testkit.run --help          # 先看用法
bash akucenter-m21-r7-testkit.run                 # 自动判断环境并部署
bash akucenter-m21-r7-testkit.run --mode test     # 强制「临时测试」，不动系统
```

也可以用传统压缩包，解压后跑：

```bash
tar -xzf akucenter-m21-r7-testkit.tar.gz
bash akucenter-m21-r7-testkit/deploy.sh --mode test
```

`.run` 是自解压脚本：运行时把包解到临时目录，`deploy.sh` 再把资源复制进持久目录
（默认 `~/akucenter-m21-r7-test`），所以临时目录被清掉也不影响已经跑起来的实例。

## 二、两种模式怎么选

| 条件 | 自动模式的结果 |
|---|---|
| root + `armv7l` + `/dev/fb0` + systemd | **真机完整安装**：调用包内 `install.sh`，装到 `/opt/aku/akucenter`、systemd 托管、开机自启、画面直接上屏 |
| 其它任何 Linux（x86_64 / arm64 / 无 fb0 / 非 root / 无 systemd） | **测试模式**：免 root、不碰系统目录、`-fb ""` 虚拟画布，只开 Web 控制台 |

想强制指定：`--mode real` 或 `--mode test`。
**只想临时试、不想动那台机器的系统，一律加 `--mode test`。**

架构自动匹配：

| `uname -m` | 用的二进制 |
|---|---|
| `armv7l` / `armv6l` | `bin/akucenter`（AKU 原机，ARM32） |
| `aarch64` / `arm64` | `bin/akucenter.arm64` |
| `x86_64` / `amd64` | `bin/akucenter.amd64` |

## 三、测试模式常用命令

```bash
bash deploy.sh --mode test                    # 安装并启动，默认 :8090
bash deploy.sh --mode test --port 8091        # 换端口（端口被占时必用）
bash deploy.sh --mode test --prefix /tmp/aku  # 换安装目录
bash deploy.sh --mode test --safe             # 关资源仲裁 + 物理按键，可与正式实例并存
bash deploy.sh --mode test --offline          # 固定天气数据，不联网
bash deploy.sh --check                        # 只体检环境，不改系统

bash ~/akucenter-m21-r7-test/deploy.sh status    # 看进程 / 控制台 / state
bash ~/akucenter-m21-r7-test/deploy.sh stop | start | restart
bash ~/akucenter-m21-r7-test/deploy.sh uninstall # 只删测试目录，系统目录与正式安装不动
```

> 从 `.run` 运行时，包是解到临时目录里的；`deploy.sh` 会把自己复制一份到安装目录，
> 所以后续管理命令要用 **安装目录里的那份**（上例即 `~/akucenter-m21-r7-test/deploy.sh`）。
> 从 `.tar.gz` 解压运行时，直接用解压目录里的 `deploy.sh` 也可以。

启动成功后会打印三个地址：

- `http://<IP>:8090/` — Web 控制台（所有页面和按钮都能点）
- `http://<IP>:8090/api/screen.png` — **162×132 实时屏幕画面**（虚拟画布下看画面就靠它，控制台里也有内嵌预览）
- `http://<IP>:8090/api/state` — 完整状态 JSON

## 四、能测什么 / 什么会降级

| 功能 | 测试模式 | 说明 |
|---|---|---|
| 时钟页：秒数硬边、日期农历、广州天气、CPU/内存、太空人动画 | ✅ 全部 | CPU/内存直接读 `/proc`，任何 Linux 都有 |
| 屏幕底栏音量 `V16`、电量、IP | ⚠️ 部分 | 没有 `amixer` 时音量显示 `V--`、电量 `B--`；IP 正常 |
| 机器人伙伴：60 套自绘表情、四造型切换、互动养成、EXP | ✅ 全部 | 经典 BMP 兜底表情需要原厂 `/opt/aku/web/emotions`，缺了不影响自绘表情 |
| 表情音效 / 拟真宝宝音 | ⚠️ 看声卡 | 那台机器有可用声卡就有声；无声卡时功能不报错但听不到 |
| 电台播放、台名彩色跑马灯、彩带开关、时长胶囊 | ✅ 全部 | 播放需要联网；台名彩带在 `/api/screen.png` 里看得最清楚 |
| 主题 / 亮度 / 秒数 / 动画开关、四页面切换、小智三态按钮 | ✅ 全部 | 物理按键没有时用 Web 按钮 |
| 资源占用页、服务状态、服务启停互斥 | ⚠️ 看 systemd | 那台机器没有 `xiaozhi/dlna/akuweb` 等服务时，界面能看、启停会返回失败；`--safe` 会关闭仲裁器 |
| 开机自启、写物理屏幕、音量键三态轮转 | ❌ 不适用 | 这些是真机模式能力；测试模式刻意不碰 |
| 天气 / 电台表 | ✅ / ⚠️ | 天气断网时用 `--offline`；电台表断网时用包内 300 频道缓存 |

**要在另一台上看真实上屏效果**，那台得是 AKU 同款（ARM32 + `/dev/fb0`），直接 `bash deploy.sh`（自动走真机完整安装）即可，和已验收的 M20 正式包是同一套 `install.sh`。

## 五、建议的测试顺序

1. `bash deploy.sh --mode test --port 8091 --safe`，等健康检查通过。
2. 浏览器开 `:8091`，再开 `/api/screen.png` 看时钟页：`CPU / 内存`、秒数、右下动画、底栏 IP 与音量。
3. 控制台「设备控制」里切主题/亮度/秒数/动画，确认 `/api/screen.png` 跟着变。
4. 切到「伙伴」页，试四造型、互动按钮、表情库。
5. 「网络收音机」里播放一个频道 → 屏幕自动切到电台页，看彩色跑马灯；设置里关「台名」看静态白字；再停播。
6. 「资源占用 / 服务状态」看声明表与启停按钮的中文提示（无 systemd 服务的机器预期是失败提示）。
7. `bash ~/akucenter-m21-r7-test/deploy.sh status` 看 `virtual:true`，再 `... uninstall` 清理。

## 六、校验与排错

```bash
sha256sum -c akucenter-m21-r7-testkit.tar.gz.sha256   # 传输完整性
tail -50 ~/akucenter-m21-r7-test/akucenter.log        # 起不来看日志
bash ~/akucenter-m21-r7-test/deploy.sh --check        # 环境体检
```

| 现象 | 处理 |
|---|---|
| 端口被占 | `--port 8091`（或别的），`--legacy-port` 在测试模式已自动关掉 |
| 起不来、日志报字体 | 确认包完整：`sha256sum -c`；测试目录 `fonts/` 里应有 2 个 ttf |
| 没有 `curl` | 部署仍可启动，只是跳过健康检查，直接访问 `http://127.0.0.1:8090/` |
| 天气一直不刷新 | 加 `--offline` 用固定天气，或确认那台机器能联网 |
| 音量显示 `V--` | 正常，那台机器没有 `Power Amplifier` 混音控制 |
| 想彻底清掉 | `bash ~/akucenter-m21-r7-test/deploy.sh uninstall`（只删带 `.akucenter-testkit` 标记的测试目录） |
