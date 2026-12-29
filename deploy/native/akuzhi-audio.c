/*
 * akuzhi-audio —— 小智语音的音频桥（M23）。
 *
 * 为什么不用 GStreamer：真机实测（单核 Cortex-A7 1.008GHz）
 *   alsasrc + opusenc 16k 占 65% 单核，24k 占 72%，
 *   而 akucenter 自己要 8~12%、音乐播放要 10~15% —— 一开口就把核吃光。
 *   直接 ALSA + libopus 可以把同一件事压到 15~20%。
 *
 * 与 Go 的协议（stdin / stdout，均小端）：
 *   帧头 3 字节：[type u8][len u16]
 *     'A' uplink   —— C→Go，opu s 编码后的 16k 单声道 60ms 帧
 *     'P' downlink —— Go→C，服务端 TTS 的 opus 帧（采样率由 argv 给定）
 *     'C' control  —— Go→C，payload 1 字节：
 *                    1 = 开始录音（listen start）
 *                    2 = 停止录音（listen stop）
 *                    3 = 清空播放缓冲（准备下一句）
 *                    4 = 退出
 *   日志一律走 stderr，绝不污染 stdout 的二进制流。
 *
 * 编译（设备端原生，必须带 NEON 标志，否则 CELT 走标量路径慢一倍）：
 *   gcc -O2 -march=armv7-a -mfpu=neon -mfloat-abi=hard \
 *       -o akuzhi-audio akuzhi-audio.c -lasound -lopus -lpthread -lm
 *
 * 声卡：sun4i-codec 只有一张卡（hw:0,0），playback 与 capture 是两个
 * substream，实测可同时打开；但 playback 是独占的，所以 TTS 播放期间
 * 必须先把音乐停掉（上层 voice 模块负责）。
 */

#include <stdio.h>
#include <stdlib.h>
#include <string.h>
#include <stdint.h>
#include <unistd.h>
#include <errno.h>
#include <pthread.h>
#include <poll.h>
#include <sys/eventfd.h>
#include <time.h>
#include <math.h>

#include <alsa/asoundlib.h>
#include <opus/opus.h>

#define CAP_RATE     16000
#define CAP_CH       1
#define CAP_FRAME_MS 60
#define CAP_FRAMES   (CAP_RATE * CAP_FRAME_MS / 1000)   /* 960 */
#define OPUS_MAX     1500

#define QCAP 200   /* 播放队列上限：60ms × 200 = 12 秒，够覆盖一句话 */

typedef struct frm {
    struct frm *next;
    int len;
    uint8_t data[OPUS_MAX];
} frm;

static snd_pcm_t *pcm_cap;
static snd_pcm_t *pcm_play;
static OpusEncoder *enc;
static OpusDecoder *dec;

static int out_rate = 24000;    /* 服务端 hello 给的 TTS 采样率 */
static int play_inited = 0;
static unsigned play_rate = 0;  /* r65：当前打开的播放采样率（TTS=out_rate，复读鸭=16k） */

static volatile int capturing = 0;
static volatile int running = 1;

/* ---- r65：复读鸭（定义见下方复读鸭小节）---- */
static volatile int duck_active = 0;
static volatile int duck_play_pending = 0;
static int duck_prev_vad = 1;   /* 进入复读鸭前的 VAD 开关，退出时原样还回去 */

/* ---- VAD：待机时听人声，命中就发 'V'，由 Go 自动开始一次问答 ----
 *
 * 没有唤醒词库（sherpa-onnx 没有 armv7 预编译、常驻又吃 15~30% 单核），
 * 所以用能量门限做「开口即应」：不认具体词，但只要开口说话就开始听。
 *
 * r34 用固定门限 4500，真机上人说话根本过不去：本机喇叭贴到 10cm 放音，
 * 60ms 帧 RMS 中位数才 2100（环境底噪 255），人站在 1~2 米外只会更低，
 * 结果是「喊小智完全没反应」。r35 改成自适应噪声底：
 *     门限 = clamp(噪声底 × VAD_FACTOR, VAD_MIN, VAD_MAX)
 * 噪声底「快降慢升」：安静帧快速拉低（灵敏度立刻回来），持续噪声缓慢抬高
 * （空调/风扇大的房间自动抬门限，不会一直自己触发）。
 * 硬件增益是死的：Mic1/Mic2 Boost 从 1 拉到 3（41dB），录音电平一点没变，
 * 所以灵敏度只能靠软件这边给。
 */
#define VAD_FACTOR      2.2
#define VAD_MIN         600
#define VAD_MAX         6000
#define VAD_TRIGGER     4
#define VAD_COOLDOWN_MS 4000
static volatile int vad_enabled = 1;
static int vad_hit = 0;
static double noise_floor = 250.0;   /* 自适应底噪估计（静音房间实测 ≈225） */

/* 调试：AKUZHI_VADDBG=1 时每 5 秒往 stderr 打印一次底噪/门限/峰值，
 * 用来判断「唤不动」是电平太低还是门限太高（journalctl -u akuzhi 可见）。 */
static int vaddbg = 0;
static double dbg_peak = 0;
static long long dbg_last_ms = 0;

/* 预缓冲：VAD 要连续 4 帧才敢确认，开口那 240ms 已经过去了。
 * 所以待机时把 PCM 也存一份，触发后先补发这 600ms，服务端才听得到
 * 完整的一句（短指令「下一首」「回时钟」本来就只有 1 秒左右）。 */
#define PREBUFSZ 10
static int16_t prebuf[PREBUFSZ][CAP_FRAMES];
static int prebuf_idx = 0;
static int prebuf_n = 0;
static int prebuf_pending = 0;
static int prebuf_start = 0;
/* 触发后到 Go 真正发 capture on 之间还有上百毫秒，这期间必须冻住
 * 预缓冲，否则要补发的开头会被新数据覆盖掉。 */
static volatile int prebuf_freeze = 0;

/* 调试：AKUZHI_DUMP_UP=/tmp/up.raw 时把上行 PCM 原样落盘，
 * 用来判断「识别不出来」是采集的问题还是服务端的问题（16k/S16/单声道裸流）。 */
static FILE *dump_fp = NULL;
static volatile long long last_play_ms = 0;   /* 最近一次收到 TTS 帧 */
/* ps_playing：喇叭里此刻有没有我们的声音。Go 侧靠它区分「回答完了」和
 * 「云端发完了但声卡里还躺着几秒」，屏幕才不会在小智还在说话时显示
 * 「在听，请说」。状态码 0x20=开始出声、0x21=真的安静了。 */
static volatile int ps_playing = 0;
static long long last_vad_ms = 0;
static long long cap_start_ms = 0;   /* 采集线程启动时刻，VAD 热身用 */

static long long now_ms(void) {
    struct timespec ts;
    clock_gettime(CLOCK_MONOTONIC, &ts);
    return (long long)ts.tv_sec * 1000 + ts.tv_nsec / 1000000;
}

/* ---- 播放队列 ---- */
static pthread_mutex_t qmu = PTHREAD_MUTEX_INITIALIZER;
static pthread_cond_t  qcv = PTHREAD_COND_INITIALIZER;
static frm *qhead, *qtail;
static int qlen = 0;
/* Go 侧要开音乐前会发控制码 7：立刻清掉未播的 TTS 尾音并交出设备。
 * 光靠「空闲 800ms 自动让出」不够 —— 本地点歌是在 TTS 刚结束时触发的，
 * 那时候我们还占着声卡，音乐播放器会直接 gst set_state 失败（退出码 5）。 */
static volatile int release_req = 0;

/* ---- stdout 写锁：capture 线程与控制应答都可能写 ---- */
static pthread_mutex_t wmu = PTHREAD_MUTEX_INITIALIZER;

static void die(const char *what) {
    fprintf(stderr, "[akuzhi-audio] %s: %s\n", what, strerror(errno));
    exit(2);
}

/* 完整写 stdout：短写就接着写，否则二进制帧会被 Go 切错 */
static void emit(uint8_t type, const uint8_t *data, int len) {
    uint8_t h[3];
    h[0] = type;
    h[1] = (uint8_t)(len & 0xff);
    h[2] = (uint8_t)((len >> 8) & 0xff);
    pthread_mutex_lock(&wmu);
    if (write(STDOUT_FILENO, h, 3) != 3 ||
        (len > 0 && write(STDOUT_FILENO, data, len) != len)) {
        /* stdout 断了说明 Go 侧没了，直接退出，别留个孤儿占着声卡 */
        running = 0;
    }
    pthread_mutex_unlock(&wmu);
}

/* ---- 播放队列操作 ---- */
static void queue_push(const uint8_t *d, int len) {
    if (len <= 0 || len > OPUS_MAX) return;
    frm *f = malloc(sizeof(frm));
    if (!f) return;
    f->next = NULL;
    f->len = len;
    memcpy(f->data, d, len);
    pthread_mutex_lock(&qmu);
    if (qlen >= QCAP) {           /* 溢出就丢最老的，宁可断一句也不要延迟累积 */
        frm *old = qhead;
        qhead = old->next;
        if (!qhead) qtail = NULL;
        qlen--;
        free(old);
    }
    if (qtail) qtail->next = f; else qhead = f;
    qtail = f;
    qlen++;
    pthread_cond_signal(&qcv);
    pthread_mutex_unlock(&qmu);
}

static void queue_flush(void) {
    pthread_mutex_lock(&qmu);
    while (qhead) {
        frm *n = qhead->next;
        free(qhead);
        qhead = n;
    }
    qtail = NULL;
    qlen = 0;
    pthread_mutex_unlock(&qmu);
}

static void request_release(void) {
    release_req = 1;
    queue_flush();
    pthread_mutex_lock(&qmu);
    pthread_cond_broadcast(&qcv);
    pthread_mutex_unlock(&qmu);
}

/* 等 ms 毫秒取一帧：超时返回 NULL（队列空），用来做「空闲就放手」。
 * 收尾（running=0）时也返回 NULL，调用方靠 running 区分。 */
static frm *queue_pop_wait(int ms) {
    struct timespec ts;
    clock_gettime(CLOCK_REALTIME, &ts);
    ts.tv_sec += ms / 1000;
    ts.tv_nsec += (long)(ms % 1000) * 1000000L;
    if (ts.tv_nsec >= 1000000000L) { ts.tv_sec++; ts.tv_nsec -= 1000000000L; }

    pthread_mutex_lock(&qmu);
    while (running && !qhead && !release_req && !(duck_active && duck_play_pending)) {
        if (pthread_cond_timedwait(&qcv, &qmu, &ts) == ETIMEDOUT) break;
    }
    if (!running) { pthread_mutex_unlock(&qmu); return NULL; }
    frm *f = qhead;
    if (!f) { pthread_mutex_unlock(&qmu); return NULL; }   /* 超时且队列空 */
    qhead = f->next;
    if (!qhead) qtail = NULL;
    qlen--;
    pthread_mutex_unlock(&qmu);
    return f;
}

/* ---- ALSA ---- */
static void open_capture(void) {
    int rc;
    if ((rc = snd_pcm_open(&pcm_cap, "hw:0,0", SND_PCM_STREAM_CAPTURE, 0)) < 0) {
        errno = -rc;
        die("打开录音设备失败");
    }
    snd_pcm_hw_params_t *hp;
    snd_pcm_hw_params_alloca(&hp);
    snd_pcm_hw_params_any(pcm_cap, hp);
    snd_pcm_hw_params_set_access(pcm_cap, hp, SND_PCM_ACCESS_RW_INTERLEAVED);
    snd_pcm_hw_params_set_format(pcm_cap, hp, SND_PCM_FORMAT_S16_LE);
    snd_pcm_hw_params_set_channels(pcm_cap, hp, CAP_CH);
    unsigned rate = CAP_RATE;
    snd_pcm_hw_params_set_rate_near(pcm_cap, hp, &rate, 0);
    snd_pcm_uframes_t per = CAP_FRAMES;
    snd_pcm_hw_params_set_period_size_near(pcm_cap, hp, &per, 0);
    snd_pcm_uframes_t buf = CAP_FRAMES * 4;
    snd_pcm_hw_params_set_buffer_size_near(pcm_cap, hp, &buf);
    if ((rc = snd_pcm_hw_params(pcm_cap, hp)) < 0) {
        errno = -rc;
        die("录音参数设置失败");
    }
    if (rate != CAP_RATE)
        fprintf(stderr, "[akuzhi-audio] 警告：录音采样率被改成 %u\n", rate);
    snd_pcm_prepare(pcm_cap);
}

/* 播放设备按需打开：没有 TTS 的时候别白占一个 substream */
static long long play_open_next_ms = 0;
static int play_open_warned = 0;
static void open_playback_at(unsigned want) {
    if (want < 8000 || want > 48000) want = 24000;
    if (play_inited && pcm_play && play_rate == want) return;
    if (pcm_play) {
        /* 采样率变了（TTS 24k ↔ 复读鸭 16k）：先放完再按新参数重开，
         * 否则 16k 的录音会被 24k 设备放成 1.5 倍速的小鸭音。 */
        snd_pcm_drain(pcm_play);
        snd_pcm_close(pcm_play);
        pcm_play = NULL;
        play_inited = 0;
        play_rate = 0;
    }
    /* 音乐占着喇叭时（akuplayer 独占 hw:0,0），这里会被 play_thread
     * 每个循环调到一次 —— 之前每次失败都打一行日志，实测每秒刷几十条，
     * 把 journal 冲爆、也看不清真正的识别日志。退避 300ms，日志只在
     * 状态翻转时打。 */
    long long now = now_ms();
    if (now < play_open_next_ms) return;
    int rc;
    if ((rc = snd_pcm_open(&pcm_play, "hw:0,0", SND_PCM_STREAM_PLAYBACK, 0)) < 0) {
        pcm_play = NULL;
        errno = -rc;
        play_open_next_ms = now + 300;
        if (!play_open_warned) {
            fprintf(stderr, "[akuzhi-audio] 打开播放设备失败（音乐可能占着喇叭），稍后重试\n");
            play_open_warned = 1;
        }
        return;
    }
    play_open_warned = 0;
    snd_pcm_hw_params_t *hp;
    snd_pcm_hw_params_alloca(&hp);
    snd_pcm_hw_params_any(pcm_play, hp);
    snd_pcm_hw_params_set_access(pcm_play, hp, SND_PCM_ACCESS_RW_INTERLEAVED);
    snd_pcm_hw_params_set_format(pcm_play, hp, SND_PCM_FORMAT_S16_LE);
    snd_pcm_hw_params_set_channels(pcm_play, hp, 1);
    unsigned rate = want;
    snd_pcm_hw_params_set_rate_near(pcm_play, hp, &rate, 0);
    snd_pcm_uframes_t per = rate * 60 / 1000;
    snd_pcm_hw_params_set_period_size_near(pcm_play, hp, &per, 0);
    snd_pcm_uframes_t buf = per * 4;
    snd_pcm_hw_params_set_buffer_size_near(pcm_play, hp, &buf);
    if ((rc = snd_pcm_hw_params(pcm_play, hp)) < 0) {
        errno = -rc;
        fprintf(stderr, "[akuzhi-audio] 播放参数设置失败\n");
        snd_pcm_close(pcm_play);
        pcm_play = NULL;
        return;
    }
    snd_pcm_prepare(pcm_play);
    play_inited = 1;
    play_rate = rate;
    fprintf(stderr, "[akuzhi-audio] 播放就绪 %u Hz\n", rate);
}

static void open_playback(void) { open_playback_at((unsigned)out_rate); }

/* ---- r65：复读鸭 ---------------------------------------------------------
 * 宝宝对着设备说话 → 录下这一句；宝宝停嘴 650ms 后，把录音按小鸭音调
 * 复读出来，同时给 Go 发状态帧 'D'，屏幕上的鸭子跟着跳舞。
 *
 * 状态帧 'D'（payload 1 字节）：
 *   0x40 等待宝宝说话（待机）  0x41 听到宝宝在说（录音中）
 *   0x42 开始复读（喇叭出声+跳舞）  0x43 复读结束
 *
 * 控制码（沿用 'C' 帧）：8 = 进入复读鸭模式，9 = 退出。
 *
 * 完全离线：不经过云端，也不走 opus 编解码，16k 单声道 PCM 录到内存。
 * ------------------------------------------------------------------------ */
#define DUCK_MAX_SEC     8
#define DUCK_MAX_SAMPLES (CAP_RATE * DUCK_MAX_SEC)
#define DUCK_PRE_FRAMES  5      /* 开口前 300ms 预录，别吃字头 */
#define DUCK_TAIL_MS     650    /* 宝宝停嘴多久算一句说完 */
#define DUCK_MIN_THR     420.0  /* 宝宝声音小，比小智 VAD 更灵敏 */
#define DUCK_ECHO_MS     450    /* 复读刚结束这段时间不录，别把自己录进去 */

static int16_t *duck_rec = NULL;
static int16_t *duck_play_buf = NULL;
static pthread_mutex_t duck_mu = PTHREAD_MUTEX_INITIALIZER;
static volatile int duck_playing = 0;
static int duck_play_len = 0;
static double duck_pitch = 1.0;     /* 1 = 宝宝原声（默认）；>1 更高更像小鸭（AKU_DUCK_PITCH 可调） */
static double duck_min_thr = DUCK_MIN_THR;
static double duck_noise = 250.0;
static int duck_recording = 0;
static int duck_rec_len = 0;
static long long duck_last_loud_ms = 0;
static long duck_loud_off = 0;
static int duck_loud_run = 0;
static int duck_pre_idx = 0, duck_pre_n = 0;
static int16_t duck_pre[DUCK_PRE_FRAMES][CAP_FRAMES];

static double frame_rms(const int16_t *pcm, int n);

static void duck_emit(int code) {
    uint8_t b = (uint8_t)code;
    emit('D', &b, 1);
}

static void duck_drop_rec(void) {
    duck_recording = 0;
    duck_rec_len = 0;
    duck_loud_run = 0;
    duck_loud_off = 0;
    duck_last_loud_ms = 0;
}

static void duck_append(const int16_t *pcm, int n) {
    if (!duck_rec || n <= 0) return;
    if (duck_rec_len + n > DUCK_MAX_SAMPLES) n = DUCK_MAX_SAMPLES - duck_rec_len;
    if (n <= 0) return;
    memcpy(duck_rec + duck_rec_len, pcm, sizeof(int16_t) * (size_t)n);
    duck_rec_len += n;
}

static double duck_thr_now(void) {
    double thr = duck_noise * 2.0;
    if (thr < duck_min_thr) thr = duck_min_thr;
    if (thr > 6000.0) thr = 6000.0;
    return thr;
}

static void duck_start_rec(const int16_t *first, int n) {
    duck_drop_rec();
    duck_recording = 1;
    /* 先把开口前的预录补进录音（含触发前的第一帧），再补触发帧 */
    for (int k = 0; k < duck_pre_n; k++) {
        int idx = (duck_pre_idx - duck_pre_n + k + DUCK_PRE_FRAMES * 2) % DUCK_PRE_FRAMES;
        duck_append(duck_pre[idx], CAP_FRAMES);
    }
    duck_pre_n = 0;
    duck_pre_idx = 0;
    duck_append(first, n);
    duck_loud_off = duck_rec_len;
    duck_last_loud_ms = now_ms();
    duck_emit(0x41);
    fprintf(stderr, "[duck] 听到宝宝说话，开始录音\n");
}

static void duck_finish_rec(void) {
    if (!duck_rec) {
        duck_drop_rec();
        duck_emit(0x40);
        return;
    }
    /* 尾巴按「最后一次有声」截到 +180ms，少带空白 */
    long maxlen = duck_loud_off + CAP_RATE * 180 / 1000;
    if (maxlen < duck_rec_len) duck_rec_len = (int)maxlen;
    if (duck_rec_len < CAP_RATE / 5) { /* 不到 200ms 当杂音丢掉 */
        duck_drop_rec();
        duck_emit(0x40);
        return;
    }
    int ms = duck_rec_len * 1000 / CAP_RATE;
    pthread_mutex_lock(&duck_mu);
    if (duck_play_buf) {
        memcpy(duck_play_buf, duck_rec, sizeof(int16_t) * (size_t)duck_rec_len);
        duck_play_len = duck_rec_len;
        duck_play_pending = 1;
    }
    pthread_mutex_unlock(&duck_mu);
    duck_drop_rec();
    pthread_mutex_lock(&qmu);
    pthread_cond_broadcast(&qcv);
    pthread_mutex_unlock(&qmu);
    fprintf(stderr, "[duck] 宝宝说完，准备复读 %d ms\n", ms);
}

/* 喂一帧给复读鸭：只在 duck_active 时由采集线程调用。 */
static void duck_feed(const int16_t *pcm, int n) {
    if (!duck_active || n <= 0) return;
    long long now = now_ms();
    /* 自己在复读（以及刚播完的回声尾巴）期间不录 */
    if (duck_playing || (last_play_ms && now - last_play_ms <= DUCK_ECHO_MS)) {
        duck_pre_n = 0;
        duck_pre_idx = 0;
        duck_loud_run = 0;
        if (duck_recording) duck_drop_rec();
        return;
    }
    double rms = frame_rms(pcm, n);
    if (!duck_recording) {
        /* 待机：自适应底噪（快降慢升），并攒 300ms 预录 */
        if (rms < duck_noise) duck_noise += (rms - duck_noise) * 0.15;
        else if (rms < duck_noise * 3.0) duck_noise += (rms - duck_noise) * 0.004;
        if (duck_noise < 60.0) duck_noise = 60.0;
        double thr = duck_thr_now();
        if (rms > thr) {
            if (++duck_loud_run >= 2) {
                duck_start_rec(pcm, n);
                return;
            }
        } else {
            duck_loud_run = 0;
        }
        int cn = n > CAP_FRAMES ? CAP_FRAMES : n;
        memset(duck_pre[duck_pre_idx], 0, sizeof(int16_t) * CAP_FRAMES);
        memcpy(duck_pre[duck_pre_idx], pcm, sizeof(int16_t) * (size_t)cn);
        duck_pre_idx = (duck_pre_idx + 1) % DUCK_PRE_FRAMES;
        if (duck_pre_n < DUCK_PRE_FRAMES) duck_pre_n++;
        return;
    }
    /* 录音中 */
    duck_append(pcm, n);
    if (rms > duck_thr_now()) {
        duck_loud_off = duck_rec_len;
        duck_last_loud_ms = now;
    }
    if (now - duck_last_loud_ms >= DUCK_TAIL_MS || duck_rec_len >= DUCK_MAX_SAMPLES) {
        duck_finish_rec();
    }
}

/* 播完一次复读（由播放线程调用，阻塞到放完或退出复读鸭模式）。 */
static void duck_play_now(void) {
    int len;
    pthread_mutex_lock(&duck_mu);
    len = duck_play_len;
    duck_play_len = 0;
    duck_play_pending = 0;
    /* 先占住 playing 标志，避免采集线程在这个窗口里再把 duck_play_buf 覆盖掉 */
    if (len > 0) duck_playing = 1;
    pthread_mutex_unlock(&duck_mu);
    if (len <= 0) { duck_playing = 0; return; }
    /* 复读按录音的 16k 打开；音乐刚停时驱动可能还要几百毫秒才放手，稍等重试 */
    for (int attempt = 0; !pcm_play && attempt < 12 && running && duck_active; attempt++) {
        open_playback_at(CAP_RATE);
        if (!pcm_play) usleep(100000);
    }
    if (!pcm_play) {
        /* 喇叭被占着（比如音乐）：这次放弃，回到待机 */
        duck_playing = 0;
        duck_emit(0x43);
        duck_emit(0x40);
        fprintf(stderr, "[duck] 喇叭打不开，跳过这次复读\n");
        return;
    }
    double step = duck_pitch;
    if (step < 0.6 || step > 1.8) step = 1.0;
    /* 宝宝说话距离不固定，录音电平常常只有 800~1500（满量程 32767），
     * 原样放出去会显得又轻又闷。按整段 RMS 补一个温和的增益（最多 3.5 倍），
     * 让复读出来的原声清楚、和宝宝刚才的音量接近，同时不削波。 */
    double acc = 0;
    for (int i = 0; i < len; i++) {
        double x = (double)duck_play_buf[i];
        acc += x * x;
    }
    double duck_gain = 1.0;
    double rms = sqrt(acc / (double)len);
    if (rms > 1.0 && rms < 3500.0) {
        duck_gain = 3500.0 / rms;
        if (duck_gain > 3.5) duck_gain = 3.5;
    }
    duck_emit(0x42);
    if (step > 0.99 && step < 1.01)
        fprintf(stderr, "[duck] 开始复读 %d ms（原声）\n", len * 1000 / CAP_RATE);
    else
        fprintf(stderr, "[duck] 开始复读 %d ms（音调 %.2fx）\n",
                len * 1000 / CAP_RATE, step);
    fprintf(stderr, "[duck] 复读增益 %.2fx（原声 RMS %.0f）\n", duck_gain, rms);
    int16_t chunk[CAP_FRAMES];
    double pos = 0.0;
    while (running && duck_active && pos < (double)len) {
        int cn = 0;
        while (cn < CAP_FRAMES && pos < (double)len) {
            int i0 = (int)pos;
            int i1 = i0 + 1 < len ? i0 + 1 : i0;
            double f = pos - (double)i0;
            double v = ((double)duck_play_buf[i0] * (1.0 - f) + (double)duck_play_buf[i1] * f) * duck_gain;
            if (v > 32767.0) v = 32767.0;
            if (v < -32768.0) v = -32768.0;
            chunk[cn++] = (int16_t)v;
            pos += step;
        }
        if (cn <= 0) break;
        int off = 0;
        while (off < cn && running && duck_active) {
            snd_pcm_sframes_t w = snd_pcm_writei(pcm_play, chunk + off, cn - off);
            if (w < 0) {
                if (w == -EPIPE) { snd_pcm_prepare(pcm_play); continue; }
                if (w == -EAGAIN) { usleep(2000); continue; }
                fprintf(stderr, "[duck] 复读写声卡失败 %ld\n", (long)w);
                duck_active = 0; /* 写失败就不循环了，交给上层重新进入 */
                break;
            }
            off += (int)w;
        }
        last_play_ms = now_ms();
    }
    duck_playing = 0;
    last_play_ms = now_ms();
    duck_pre_n = 0;
    duck_pre_idx = 0;
    duck_loud_run = 0;
    if (duck_active) {
        duck_emit(0x43);
        duck_emit(0x40);
        fprintf(stderr, "[duck] 复读结束，继续听宝宝说话\n");
    }
}

/* ---- 采集线程：始终 readi，只有 capturing 时才编码上行 ---- */
static int16_t *fake_pcm = NULL;
static long fake_n = 0, fake_pos = 0;

/* 调试用：AKUZHI_FAKE_MIC=xxx.wav 时用文件当麦克风。
 * 场外没法对着设备说话，靠它把同一段测试语音反复注入，验证到
 * 服务端的整条链路（也方便以后做回归）。文件必须是 16k/单声道/S16。 */
static void load_fake_mic(void) {
    const char *p = getenv("AKUZHI_FAKE_MIC");
    if (!p || !*p) return;
    FILE *f = fopen(p, "rb");
    if (!f) { fprintf(stderr, "[akuzhi-audio] 假麦克风打不开 %s\n", p); return; }
    unsigned char hdr[44];
    if (fread(hdr, 1, 44, f) != 44) { fclose(f); return; }
    long sz = 0;
    fseek(f, 0, SEEK_END);
    sz = ftell(f) - 44;
    fseek(f, 44, SEEK_SET);
    if (sz <= 0) { fclose(f); return; }
    fake_pcm = malloc(sz);
    if (!fake_pcm) { fclose(f); return; }
    fake_n = (long)fread(fake_pcm, 1, sz, f) / 2;
    fclose(f);
    fprintf(stderr, "[akuzhi-audio] 假麦克风 %s，%ld 帧\n", p, fake_n);
}

/* 待机时把一帧存进预缓冲（冻结期间不写，免得覆盖要补发的开头） */
static void prebuf_push(const int16_t *pcm, int n) {
    if (prebuf_freeze) return;
    for (int i = 0; i < CAP_FRAMES; i++)
        prebuf[prebuf_idx][i] = i < n ? pcm[i] : 0;
    prebuf_idx = (prebuf_idx + 1) % PREBUFSZ;
    if (prebuf_n < PREBUFSZ) prebuf_n++;
}

/* 喂一帧给 VAD。返回 1 表示这一帧让 VAD 命中（预缓冲已就位）。 */
static int vad_feed(const int16_t *pcm, int n) {
    if (!vad_enabled || n <= 0) return 0;
    /* 开声卡/重连后的头 1.5 秒不判：ALSA 刚 open 时有一下满量程爆音
     * （实测单帧 RMS 16000），不挡住就会一开机自己问一句。 */
    if (now_ms() - cap_start_ms < 1500) return 0;
    /* TTS 期间和尾巴不算。这个时间戳在「真正写进声卡」之后才更新，
     * 早 900ms 判会漏掉排队尾音 —— 实测答完一秒钟后喇叭余音还能到 rms 7000，
     * 会把机器自己的话当成新问题再问一次。 */
    if (now_ms() - last_play_ms <= 1200) return 0;
    double sum = 0;
    for (int i = 0; i < n; i++) sum += (double)pcm[i] * pcm[i];
    double rms = sqrt(sum / (double)n);

    /* 自适应底噪：安静帧快速跟下去，疑似噪声缓慢抬上来，人声不参与 */
    if (rms < noise_floor) noise_floor += (rms - noise_floor) * 0.15;
    else if (rms < noise_floor * 3.0) noise_floor += (rms - noise_floor) * 0.004;
    if (noise_floor < 60.0) noise_floor = 60.0;
    double thr = noise_floor * VAD_FACTOR;
    if (thr < VAD_MIN) thr = VAD_MIN;
    if (thr > VAD_MAX) thr = VAD_MAX;

    if (vaddbg) {
        long long t = now_ms();
        if (rms > dbg_peak) dbg_peak = rms;
        if (dbg_last_ms == 0) dbg_last_ms = t;
        if (t - dbg_last_ms >= 5000) {
            fprintf(stderr, "[vad] 底噪=%.0f 门限=%.0f 5s峰值=%.0f%s\n",
                    noise_floor, thr, dbg_peak, vad_enabled ? "" : " (已关)");
            dbg_peak = 0;
            dbg_last_ms = t;
        }
    }

    if (rms <= thr) { vad_hit = 0; return 0; }
    if (++vad_hit < VAD_TRIGGER) return 0;
    vad_hit = 0;
    long long t = now_ms();
    if (t - last_vad_ms <= VAD_COOLDOWN_MS) return 0;
    last_vad_ms = t;
    fprintf(stderr, "[vad] 命中 rms=%.0f 门限=%.0f 底噪=%.0f\n", rms, thr, noise_floor);
    /* 只补到「确认点」之前：最后 VAD_TRIGGER 帧就是实时音频即将接上的
     * 位置，补多了会把同一句话送两遍，ASR 会识别成「时钟页面时钟页面」。 */
    prebuf_pending = prebuf_n > VAD_TRIGGER ? prebuf_n - VAD_TRIGGER : 0;
    prebuf_start = (prebuf_idx - prebuf_n + PREBUFSZ * 2) % PREBUFSZ;
    prebuf_freeze = 1;
    return 1;
}

/* ---- 上行门控：没人说话就一帧都不发 ----
 * 官方云对「持续音频流」是无条件跑 ASR 的：送上去的哪怕是数字静音，
 * 它也会隔十几秒吐出「我。」「没。」这种单字，屏幕上看就是小智在
 * 自言自语（实测把噪声门抬到 900 也挡不住 —— 零帧同样会被识别）。
 * 所以只在人声附近上行：过门限开始发，人声停下后再留 900ms 尾巴。 */
/* 上行尾巴：跨过能量门限后继续送多久的帧。
 *
 * 这个值不能太小。它不是"静音要去掉多少"，而是"服务端多久听不到声音
 * 就判句尾"。原来是 900ms，实测一句话里稍作思考就断：
 *   说「放一首比较…（想歌名 1.5 秒）…激情的歌来庆祝一下」
 *   → 只识别出「放一首比较」，后半句被当成新一轮甚至整段丢掉。
 * 拉到 1.8s 之后由服务端的 VAD 自己判句尾，我们不替它断句。
 * 现场用 AKUZHI_TX_TAIL_MS 调（小声说话/环境吵时可再放宽）。 */
static int tx_tail_ms = 1800;
static double tx_thr = 520.0;   /* 现场可用 AKUZHI_TX_THR 调，轻声环境往下压 */
static volatile long long tx_until_ms = 0;

static double frame_rms(const int16_t *pcm, int n) {
    if (n <= 0) return 0;
    double sum = 0;
    for (int i = 0; i < n; i++) sum += (double)pcm[i] * pcm[i];
    return sqrt(sum / (double)n);
}

/* 上行软件增益：硬件 PGA（Mic1/Mic2 Boost）实测调不动，远场人声偏小时
 * 只能在这边补。AKUZHI_UP_GAIN=3 即放大 3 倍（硬限幅，不会溢出成杂音）。 */
static double up_gain = 1.0;
/* 噪声门：低于这个 RMS 的帧填 0 再上行。
 * 实测静置底噪峰值 300~480，乘 2 倍增益后云端 ASR 会把它「听」成
 * 「我。」「嗯。」这种单字 —— 屏幕上就成了小智在自言自语。
 * 真人远场说话 rms 1100~1500，350 的门限不会削掉字头。 */
static double up_gate = 350.0;
static int16_t gbuf[CAP_FRAMES];

static const int16_t *gain_in(const int16_t *pcm, int n) {
    if (n > CAP_FRAMES) n = CAP_FRAMES;
    if (up_gate > 0 && n > 0) {
        double sum = 0;
        for (int i = 0; i < n; i++) sum += (double)pcm[i] * pcm[i];
        if (sqrt(sum / (double)n) < up_gate) {
            memset(gbuf, 0, sizeof(int16_t) * (size_t)n);
            return gbuf;
        }
    }
    if (up_gain <= 1.001) return pcm;
    for (int i = 0; i < n; i++) {
        double v = (double)pcm[i] * up_gain;
        if (v > 32767.0) v = 32767.0;
        if (v < -32768.0) v = -32768.0;
        gbuf[i] = (int16_t)v;
    }
    return gbuf;
}

/* 编码一帧上行；若有待补发，先把触发前那 600ms 补上 */
static void send_pcm(const int16_t *pcm, int n, uint8_t *opus) {
    if (prebuf_pending > 0) {
        int cnt = prebuf_pending;
        prebuf_pending = 0;
        for (int k = 0; k < cnt; k++) {
            int l2 = opus_encode(enc, gain_in(prebuf[(prebuf_start + k) % PREBUFSZ], CAP_FRAMES),
                                 CAP_FRAMES, opus, OPUS_MAX);
            if (l2 > 0) emit('A', opus, l2);
        }
        prebuf_freeze = 0;
        prebuf_n = 0;   /* 补完重新积累，否则下一句会带上一句的尾巴 */
    }
    const int16_t *u = gain_in(pcm, n);
    if (dump_fp) { fwrite(u, 2, (size_t)n, dump_fp); fflush(dump_fp); }
    int len = opus_encode(enc, u, n, opus, OPUS_MAX);
    if (len > 0) emit('A', opus, len);
}

static void *cap_thread(void *arg) {
    (void)arg;
    int16_t pcm[CAP_FRAMES];
    uint8_t opus[OPUS_MAX];
    cap_start_ms = now_ms();
    while (running) {
        if (fake_pcm) {
            /* 假麦克风也走完整的「待机 VAD → 触发 → 补发」流程：
             * 否则远程只能验证一半链路，验证不了「开口即应」。 */
            for (int i = 0; i < CAP_FRAMES; i++, fake_pos++)
                pcm[i] = fake_pos < fake_n ? fake_pcm[fake_pos] : 0;
            usleep(CAP_FRAME_MS * 1000);
            if (duck_active) { duck_feed(pcm, CAP_FRAMES); continue; }
            if (!capturing) {
                if (fake_pos >= fake_n) { fake_pos = 0; vad_hit = 0; }   /* 循环播 */
                prebuf_push(pcm, CAP_FRAMES);
                if (vad_feed(pcm, CAP_FRAMES)) emit('V', NULL, 0);
                continue;
            }
            send_pcm(pcm, CAP_FRAMES, opus);
            continue;
        }
        snd_pcm_sframes_t n = snd_pcm_readi(pcm_cap, pcm, CAP_FRAMES);
        if (n < 0) {
            if (n == -EPIPE) { snd_pcm_prepare(pcm_cap); continue; }
            if (n == -ESTRPIPE || n == -EAGAIN) { usleep(2000); continue; }
            fprintf(stderr, "[akuzhi-audio] 录音读失败 %ld\n", (long)n);
            usleep(5000);
            continue;
        }
        if (duck_active) { duck_feed(pcm, (int)n); continue; }
        if (!capturing) {
            /* 关麦多半是因为 TTS 正在播。这段时间的录音不能进预缓冲：
             * VAD 下一次命中时会把「开口前 600ms」补发上行，如果那 600ms
             * 装的是喇叭里自己的声音，ASR 就会识别出「我我是」这种半句，
             * 用户听到的就是小智把自己的话又答了一遍。 */
            if (now_ms() - last_play_ms <= 1500) {
                prebuf_n = 0;
                prebuf_idx = 0;
                prebuf_freeze = 0;
                vad_hit = 0;
            } else {
                /* 冻太久说明 Go 侧没接（忙碌或没连上），别再冻着 */
                if (prebuf_freeze && now_ms() - last_vad_ms > 3000) {
                    prebuf_freeze = 0;
                    prebuf_n = 0;
                }
                prebuf_push(pcm, (int)n);
                if (vad_feed(pcm, (int)n)) emit('V', NULL, 0);
            }
            continue;
        }
        {
            /* 严格半双工：喇叭在响（含 drain 出来的尾音）就绝不上行。
             * 会话是「一人一句」，用户明确不需要打断能力 —— 小智说话时
             * 麦克风等于物理关闭，它就不可能把自己的话再听回去。
             * 这道闸必须放在能量门控之前：尾音 rms 轻松过 520，
             * 只靠 TX_THR 是挡不住的（这才是「还是听回去」的根因）。 */
            if (now_ms() - last_play_ms <= 1500) {
                prebuf_n = 0;
                prebuf_idx = 0;
                prebuf_freeze = 0;
                tx_until_ms = 0;
                continue;
            }
            /* 采集开着但没人说话：只养预缓冲，不上行（见 tx_thr 的注释） */
            long long now = now_ms();
            double rms = frame_rms(pcm, (int)n);
            if (rms > tx_thr) {
                if (now >= tx_until_ms && !prebuf_freeze) {
                    /* 刚跨过门限：把开口前那几百毫秒补上，别吃字头 */
                    prebuf_pending = prebuf_n > VAD_TRIGGER ? prebuf_n - VAD_TRIGGER : 0;
                    prebuf_start = (prebuf_idx - prebuf_n + PREBUFSZ * 2) % PREBUFSZ;
                    prebuf_freeze = 1;
                }
                tx_until_ms = now + tx_tail_ms;
            }
            if (now < tx_until_ms) {
                send_pcm(pcm, (int)n, opus);
            } else {
                /* 停顿已超过尾巴：必须放开预缓冲冻结再收帧。
                 * 之前这里是 `else if (!prebuf_freeze)`，冻结标志一直挂着，
                 * 结果就是「既不上行、也不进缓冲」—— 停顿之后那半句被
                 * 整段丢进黑洞（ASR 侧表现为漏字，比如「激情的歌来」消失）。 */
                if (prebuf_freeze) {
                    prebuf_freeze = 0;
                    prebuf_n = 0;
                }
                prebuf_push(pcm, (int)n);
            }
            continue;
        }
    }
    return NULL;
}

/* 空闲时把喇叭让出去。
 * 这张声卡的 playback 是独占的，我们不放手，音乐播放器起播就会
 * gst set_state 失败（akuplayer 退出码 5，页面卡片停在「出错了」）。
 * drain 是必须的：缓冲里还有最多 400ms 的尾音，直接 close 会「咔」一下。 */
static void release_playback(void) {
    if (!pcm_play) return;
    snd_pcm_drain(pcm_play);
    snd_pcm_close(pcm_play);
    pcm_play = NULL;
    play_inited = 0;
    play_rate = 0;
    /* drain 会把缓冲里剩下的几百毫秒放完，这段时间喇叭还在响，但队列
     * 早就空了 —— 回声保护必须从「真正安静」这一刻起算。否则最后一句
     * 的尾音正好掉在 1.2 秒窗口之外，关麦重开时被当成用户开口。 */
    last_play_ms = now_ms();
    if (ps_playing) {
        ps_playing = 0;
        emit('S', (uint8_t[]){ 0x21 }, 1);   /* 喇叭真的安静了 */
    }
    fprintf(stderr, "[akuzhi-audio] 播放空闲，让出喇叭\n");
}

/* ---- 播放线程 ---- */
static void *play_thread(void *arg) {
    (void)arg;
    /* 服务端可能给 60ms 帧（24k → 1440 samples），留到 120ms 也不越界 */
    int16_t pcm[8192];
    while (running) {
        if (duck_active && duck_play_pending) {
            duck_play_now();
            continue;
        }
        frm *f = queue_pop_wait(800);
        if (!running) break;
        if (duck_active && duck_play_pending) { free(f); continue; } /* 被复读请求唤醒 */
        if (release_req) {
            /* Go 要开音乐了：丢干净的尾巴，把设备交出去 */
            release_req = 0;
            queue_flush();
            release_playback();
            continue;
        }
        if (!f) {
            /* 800ms 没新帧 = 这一句说完了，把声卡交还给音乐播放器。
             * 只放「已写进缓冲」的尾音，不会再占着设备。 */
            if (duck_play_pending) continue;
            release_playback();
            continue;
        }
        last_play_ms = now_ms();
        if (!pcm_play) open_playback();
        if (pcm_play) {
            int n = opus_decode(dec, f->data, f->len, pcm,
                                (int)(sizeof(pcm) / sizeof(pcm[0])), 0);
            if (n > 0) {
                int off = 0;
                while (off < n && running) {
                    snd_pcm_sframes_t w = snd_pcm_writei(pcm_play, pcm + off, n - off);
                    if (w < 0) {
                        if (w == -EPIPE) { snd_pcm_prepare(pcm_play); continue; }
                        if (w == -EAGAIN) { usleep(2000); continue; }
                        fprintf(stderr, "[akuzhi-audio] 播放写失败 %ld\n", (long)w);
                        break;
                    }
                    off += (int)w;
                }
                last_play_ms = now_ms();   /* 以真正写进声卡为准，回声保护才准 */
                if (!ps_playing) {
                    ps_playing = 1;
                    emit('S', (uint8_t[]){ 0x20 }, 1);   /* 喇叭开始出声 */
                }
            }
        }
        free(f);
    }
    return NULL;
}

static void read_exact(uint8_t *buf, int len) {
    int off = 0;
    while (off < len) {
        ssize_t n = read(STDIN_FILENO, buf + off, len - off);
        if (n <= 0) { running = 0; return; }
        off += (int)n;
    }
}

int main(int argc, char **argv) {
    /* argv[1] = TTS 采样率（来自服务端 hello），argv[2] 可选 = 编码码率 */
    if (argc > 1) out_rate = atoi(argv[1]);
    if (out_rate < 8000 || out_rate > 48000) out_rate = 24000;
    int bitrate = argc > 2 ? atoi(argv[2]) : 16000;
    if (bitrate < 6000) bitrate = 16000;

    int err = 0;
    enc = opus_encoder_create(CAP_RATE, CAP_CH, OPUS_APPLICATION_VOIP, &err);
    if (err != OPUS_OK || !enc) {
        fprintf(stderr, "[akuzhi-audio] 编码器创建失败 %d\n", err);
        return 2;
    }
    /* 复杂度是单核算力最大的杠杆：libopus 默认 9（最高质量），
     * 在 Cortex-A7 上 60ms 一帧要吃掉半个核。语音对话 3 档已经够清晰。 */
    int complexity = argc > 3 ? atoi(argv[3]) : 3;
    if (complexity < 0 || complexity > 10) complexity = 3;
    opus_encoder_ctl(enc, OPUS_SET_COMPLEXITY(complexity));
    /* 带宽是第二个大杠杆（真机微基准，16k / 60ms 帧）：
     *   全带 15.6ms(26% 单核) → 中带 11.3ms(19%) → 窄带 8.3ms(14%)
     * 语音识别用中带已经足够（0~8kHz），窄带是「电话音」，留给省电模式。 */
    int bw = OPUS_BANDWIDTH_MEDIUMBAND;
    if (argc > 4) {
        if (!strcmp(argv[4], "nb")) bw = OPUS_BANDWIDTH_NARROWBAND;
        else if (!strcmp(argv[4], "wb")) bw = OPUS_BANDWIDTH_WIDEBAND;
        else if (!strcmp(argv[4], "full")) bw = OPUS_BANDWIDTH_FULLBAND;
    }
    opus_encoder_ctl(enc, OPUS_SET_MAX_BANDWIDTH(bw));
    fprintf(stderr, "[akuzhi-audio] 编码带宽 %s\n",
            bw == OPUS_BANDWIDTH_NARROWBAND ? "narrowband" :
            bw == OPUS_BANDWIDTH_MEDIUMBAND ? "mediumband" :
            bw == OPUS_BANDWIDTH_WIDEBAND ? "wideband" : "fullband");
    opus_encoder_ctl(enc, OPUS_SET_INBAND_FEC(1));
    opus_encoder_ctl(enc, OPUS_SET_PACKET_LOSS_PERC(10));
    opus_encoder_ctl(enc, OPUS_SET_SIGNAL(OPUS_SIGNAL_VOICE));

    dec = opus_decoder_create(out_rate, 1, &err);
    if (err != OPUS_OK || !dec) {
        fprintf(stderr, "[akuzhi-audio] 解码器创建失败 %d\n", err);
        return 2;
    }

    load_fake_mic();
    if (!fake_pcm) open_capture();
    {
        const char *dp = getenv("AKUZHI_DUMP_UP");
        if (dp && *dp) {
            dump_fp = fopen(dp, "wb");
            if (dump_fp) fprintf(stderr, "[akuzhi-audio] 上行落盘 %s\n", dp);
        }
        const char *gv = getenv("AKUZHI_UP_GAIN");
        if (gv && *gv) {
            double g = atof(gv);
            if (g >= 1.0 && g <= 16.0) up_gain = g;
            fprintf(stderr, "[akuzhi-audio] 上行增益 %.2fx\n", up_gain);
        }
        const char *gg = getenv("AKUZHI_UP_GATE");
        if (gg && *gg) {
            double g = atof(gg);
            if (g >= 0.0 && g <= 5000.0) up_gate = g;
            fprintf(stderr, "[akuzhi-audio] 噪声门 rms=%.0f%s\n", up_gate, up_gate > 0 ? "" : " (关闭)");
        }
        const char *tv = getenv("AKUZHI_TX_THR");
        if (tv && *tv) {
            double v = atof(tv);
            if (v >= 50.0 && v <= 8000.0) tx_thr = v;
            fprintf(stderr, "[akuzhi-audio] 上行门限 rms=%.0f\n", tx_thr);
        }
        const char *tl = getenv("AKUZHI_TX_TAIL_MS");
        if (tl && *tl) {
            int v = atoi(tl);
            if (v >= 300 && v <= 5000) tx_tail_ms = v;
            fprintf(stderr, "[akuzhi-audio] 上行尾巴 %dms\n", tx_tail_ms);
        }
        const char *dv = getenv("AKUZHI_VADDBG");
        if (dv && *dv && strcmp(dv, "0")) vaddbg = 1;
        /* r65：复读鸭音调 / 触发门限（不设就走默认：小鸭音 1.2x、门限 420） */
        const char *dkp = getenv("AKU_DUCK_PITCH");
        if (dkp && *dkp) {
            double v = atof(dkp);
            if (v >= 0.6 && v <= 1.8) duck_pitch = v;
            fprintf(stderr, "[duck] 复读音调 %.2fx\n", duck_pitch);
        }
        const char *dkm = getenv("AKU_DUCK_MIN_THR");
        if (dkm && *dkm) {
            double v = atof(dkm);
            if (v >= 150.0 && v <= 3000.0) duck_min_thr = v;
            fprintf(stderr, "[duck] 说话门限下限 rms=%.0f\n", duck_min_thr);
        }
    }

    pthread_t tc, tp;
    pthread_create(&tc, NULL, cap_thread, NULL);
    pthread_create(&tp, NULL, play_thread, NULL);

    fprintf(stderr, "[akuzhi-audio] 就绪 cap=%dHz play=%dHz br=%d\n",
            CAP_RATE, out_rate, bitrate);

    uint8_t hdr[3];
    while (running) {
        read_exact(hdr, 3);
        if (!running) break;
        uint8_t type = hdr[0];
        int len = hdr[1] | (hdr[2] << 8);
        if (len < 0 || len > 4096) {
            fprintf(stderr, "[akuzhi-audio] 帧长度异常 %d\n", len);
            break;
        }
        uint8_t buf[4096];
        if (len > 0) read_exact(buf, len);
        if (!running) break;

        if (type == 'P') {
            queue_push(buf, len);
        } else if (type == 'C') {
            int c = len > 0 ? buf[0] : 0;
            if (c == 1) { capturing = 1; fake_pos = 0; tx_until_ms = 0; vad_hit = 0; }
            else if (c == 2) { capturing = 0; }
            else if (c == 3) { queue_flush(); if (pcm_play) snd_pcm_drop(pcm_play), snd_pcm_prepare(pcm_play);
                               if (ps_playing) { ps_playing = 0; emit('S', (uint8_t[]){ 0x21 }, 1); } }
            else if (c == 4) { running = 0; }
            else if (c == 5) { vad_enabled = 0; vad_hit = 0; }   /* 音乐播放中关掉，免得被音乐声触发 */
            else if (c == 6) { vad_enabled = 1; vad_hit = 0; }
            else if (c == 7) { request_release(); }             /* 让出喇叭，音乐要起播 */
            else if (c == 8) {                                  /* r65：进入复读鸭模式 */
                if (!duck_rec || !duck_play_buf) {
                    duck_rec = (int16_t *)malloc(sizeof(int16_t) * DUCK_MAX_SAMPLES);
                    duck_play_buf = (int16_t *)malloc(sizeof(int16_t) * DUCK_MAX_SAMPLES);
                }
                if (duck_rec && duck_play_buf) {
                    capturing = 0;
                    duck_playing = 0;
                    duck_play_pending = 0;
                    duck_play_len = 0;
                    duck_drop_rec();
                    duck_pre_n = 0;
                    duck_pre_idx = 0;
                    duck_noise = 250.0;
                    duck_prev_vad = vad_enabled;
                    vad_enabled = 0;
                    vad_hit = 0;
                    duck_active = 1;
                    queue_flush();
                    if (duck_pitch > 0.99 && duck_pitch < 1.01)
                        fprintf(stderr, "[duck] 进入复读鸭模式（原声复读）\n");
                    else
                        fprintf(stderr, "[duck] 进入复读鸭模式（音调 %.2fx）\n", duck_pitch);
                    duck_emit(0x40);
                } else {
                    fprintf(stderr, "[duck] 内存不足，无法进入复读鸭模式\n");
                }
            }
            else if (c == 9) {                                  /* r65：退出复读鸭模式 */
                duck_active = 0;
                duck_playing = 0;
                duck_play_pending = 0;
                duck_play_len = 0;
                duck_drop_rec();
                duck_pre_n = 0;
                duck_pre_idx = 0;
                vad_enabled = duck_prev_vad;
                vad_hit = 0;
                last_play_ms = now_ms();
                fprintf(stderr, "[duck] 退出复读鸭模式\n");
            }
            emit('S', (uint8_t[]){ (uint8_t)c }, 1);
        }
    }

    /* 收尾：先让线程醒来再 join，避免卡在 cond_wait */
    pthread_mutex_lock(&qmu);
    pthread_cond_broadcast(&qcv);
    pthread_mutex_unlock(&qmu);
    pthread_join(tc, NULL);
    pthread_join(tp, NULL);

    if (pcm_cap) snd_pcm_close(pcm_cap);
    if (pcm_play) snd_pcm_close(pcm_play);
    opus_encoder_destroy(enc);
    opus_decoder_destroy(dec);
    return 0;
}
