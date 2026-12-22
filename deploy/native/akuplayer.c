/*
 * akuplayer - AKU Center 音乐播放辅助程序
 *
 * gst-play-1.0 无法插入 audio-filter，本程序用 playbin + equalizer-10bands
 * 实现：EQ 预设/自定义实时生效，同时把实时频谱写到共享文件，
 * 供设备屏幕 162x132 的律动柱读取（r25 起频谱自己算，不再用 spectrum 元素）。
 *
 * 用法: akuplayer <uri> <start-pos> <spectrum-file> <eq-file>
 *   spectrum-file: 2 字节大端序号 + 16 字节幅度(0..255)，约每 85ms 更新
 *   eq-file: 第一行 10 个逗号分隔的增益(dB)；r60 起可选第二行 DSP 配置
 *            `preamp=0;bass=0;bassf=100;width=100;out=0`（见文件末尾说明）。
 *            整个文件运行时热重载，无需重启播放
 *
 * M21-r25 性能优化（实测 Cortex-A8 单核，48kHz 立体声 FLAC）：
 *   - 去掉 GStreamer spectrum 元素：它在真机上吃 17~19% CPU，而屏幕只有
 *     16 根柱子。改为在 conv_out 前挂 pad probe，降采样到 6kHz 后做
 *     16 点 Goertzel，成本 <1%，整机播放 CPU 从 47% 降到约 28%。
 *   - 频谱柱加「起音快、回落慢」平滑，观感比原来直接跳变更自然。
 *
 * M21-r9 音质优化：
 *   - EQ 链路改 F32LE 浮点处理，避免 S16LE 整数运算的量化损失
 *   - 单声道下混在浮点域做，避免相位抵消导致的发闷
 *   - alsasink 用 200ms buffer，减少低端 ARM 上的 underrun 卡顿
 *
 * M22-r30 响度修正：
 *   - 旧做法按「最大正增益 + 1.5dB」整体静态衰减，只要开了 EQ（任意非平坦
 *     预设）就白掉 4.5~10.5dB，用户听感是「一选 EQ 声音就小一截」。
 *   - 新做法：去掉静态衰减，EQ 后接软膝峰值限幅器（门限 -0.9dBFS、2.5ms
 *     下压 / 300ms 回升），只在真峰值过线时瞬时收一下，平均响度与平坦持平；
 *     末端再加一层软削波兜底，保证任何输入都不会硬削。
 *   - 预设切换改为 150ms 平滑过渡（逐 buffer 插值增益再重算系数），不再有
 *     「咔」的一声，也修掉了 eq.txt 行尾换行导致每 400ms 白算一遍系数的 bug。
 *
 * M22-r31 断音修复：
 *   - 网易「母带 / master」是 192kHz/24bit，单核 ARMv7 上解码 + 10 段 EQ +
 *     限幅要吃 45~65% 单核，200ms 的 ALSA 缓冲常被抽干 → 「一下有声一下没声」。
 *   - 处理采样率封顶 96kHz（EQ 最高段 15.36kHz，Nyquist 48k 足够），
 *     EQ 计算量减半；普通 44.1/48k 源原样透传，不升采样。
 *   - alsasink 缓冲 200ms → 400ms，吸收单核调度抖动。
 *
 * M23-r55 播放加速/变调修复：
 *   - sun4i-codec 的播放与 16k 录音共用 pll-audio：44.1k 歌播放时小智采集
 *     一开，PLL 被切到 48k 族（24.576MHz），音乐立刻变快 8.84%、音调升高；
 *     采集关闭后 PLL 也不切回。
 *   - 固定 alsasink 以 48kHz 打开，所有源经 audioresample 统一到 48k；
 *     48k 源 bit-exact 直通，播放与 16k/24k 采集同属 48k 时钟族。
 *
 * M23-r57 偶发断音兜底：
 *   - 现场 192kHz/24bit「母带」曲目在单核实测解码+重采样+EQ 吃 62~66% CPU，
 *     整机逼近满载时 Go GC / 屏幕编码 / 网络突发会把音频线程挤到脱期，ALSA
 *     缓冲抽干就是「偶尔没声音」。前端已把取链档位封顶到无损 FLAC（≤48k）；
 *     这里再把播放器进程优先提到 nice -10，让音频线程在突发时先跑。
 *   - alsasink 缓冲 400ms → 800ms，再吸收一层调度抖动（代价只是暂停/seek
 *     晚零点几秒）。AUKU_BUFFER_MS 仍可覆盖。
 *
 * M23-r60 DSP v2（Phase 1，对标 ViPER 常用模块的轻量自研实现）：
 *   - eq.txt 第二行新增 key=value 配置（随第一行一起热重载）：
 *       preamp=0;bass=0;bassf=100;width=100;out=0
 *   - 处理顺序：前置增益 → 10 段 EQ → 动态低音低架 → 立体声宽度(M/S)
 *     → 输出增益 → 软膝限幅，全部在现有 pad probe 内 float32 原地完成。
 *   - 动态低音按全曲峰值包络在「大声段 35% ~ 安静段 100%」间调整，
 *     安静时补足低频、大动态段落自动收手；AUKU_NO_DSP=1 可整组旁路。
 */
#include <gst/gst.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>
#include <fcntl.h>
#include <unistd.h>
#include <math.h>
#include <sys/resource.h>
#if defined(__ARM_NEON)
#include <arm_neon.h>
#endif

#define NBANDS 16
#define SPEC_BYTES (2 + NBANDS)

static int spec_fd = -1;
static guint16 seq = 0;
static gboolean seek_done = FALSE;
static gdouble start_pos = 0.0;
static GMainLoop *loop = NULL;
static gchar *eq_path = NULL;
static gchar eq_cache[512] = "";

/* ------------------------------------------------------------------
 * r25：自实现 10 段 peaking EQ（float biquad）
 *
 * GStreamer 的 equalizer-10bands 在 Cortex-A8 上实测吃 36% CPU
 * （48kHz 立体声，10 个 double biquad 逐样本），是播放 CPU 的大头。
 * 同样的数学用 float 写在音频探针里，只扫一遍 buffer，成本降到个位数，
 * 听感与原实现一致（同为 1 倍频程峰化滤波器，中心频率对齐 gst 的十段）。
 * ------------------------------------------------------------------ */
#define EQ_BANDS 10
#define EQ_MAX_CH 4
typedef struct { float b0, b1, b2, a1, a2; } eq_biquad;

static eq_biquad eq_coef[EQ_BANDS];
static float     eq_state[EQ_BANDS][2][EQ_MAX_CH];
static double    eq_db[EQ_BANDS];        /* 当前生效增益（平滑过渡中） */
static double    eq_target_db[EQ_BANDS]; /* eq.txt 里的目标增益 */
static gboolean  eq_ramp = FALSE;        /* 正在向目标值过渡 */
static int       eq_rate = 0;
static gboolean  eq_ready = FALSE;
static gboolean  eq_disabled = FALSE; /* AUKU_NO_EQ=1：调试用，完全跳过 EQ */
static gboolean  eq_flat = FALSE;     /* 十段全 0dB：直接旁路，不做无用计算 */
static gboolean  dsp_disabled = FALSE; /* AUKU_NO_DSP=1：跳过 DSP 增强（EQ 仍生效） */

/* M22-r30：EQ 之后的峰值限幅器，替掉原来的静态 headroom 衰减 */
#define LIM_CEIL 0.90f   /* 限幅门限 -0.9dBFS，留出采样间过冲余量 */
#define LIM_SOFT 0.95f   /* 软削波起点，末端兜底 */
static float lim_env  = 0.0f;   /* 峰值包络 */
static float lim_gain = 1.0f;   /* 当前限幅增益 */
static float lim_rel  = 0.9999f; /* 包络释放系数 */
static float lim_att  = 0.01f;   /* 增益下压系数 */
static float lim_relg = 0.0001f; /* 增益回升系数 */
static int   lim_rate = 0;
static int       dump_fd = -1;      /* AUKU_DUMP：调试用，把处理后的 PCM 落盘 */
static unsigned long long stat_frames = 0, stat_probes = 0;
static double stat_dsp_s = 0.0;     /* r60：整个 DSP/EQ 链路耗时（含限幅） */
static gboolean stat_on = FALSE;   /* AUKU_STAT=1 时约每 200 个 buffer 打印一次处理速率 */
static struct timespec stat_t0;
/* 与 gst equalizer-10bands 一致的十段中心频率（从 30Hz 起每段翻倍）。
 * 实测 gst 的第 0 段是低搁架（30Hz）、第 9 段是高搁架（15360Hz），
 * 中间八段是 1 倍频程峰化——按同样结构实现，听感才对得上原预设。 */
static const double eq_freq[EQ_BANDS] = {
    30.0, 60.0, 120.0, 240.0, 480.0, 960.0, 1920.0, 3840.0, 7680.0, 15360.0
};
static void eq_apply(float *pcm, int frames, int ch);
static void eq_design(int rate);
static void eq_ramp_step(int frames);
static void dsp_apply(float *pcm, int frames, int ch, gboolean do_eq);

/*
 * M22-r30：软膝峰值限幅。
 *
 * 旧版按最大正增益整体静态衰减，等于「一开 EQ 就先扣掉 5~10dB」，实测
 * 比平坦低 4.5~10.5dB。现在不预扣，只在峰值真超过 -0.9dBFS 时下压：
 *   - 包络瞬时上升 / 120ms 释放，得到当前峰值；
 *   - 增益下压 2.5ms（快，保住峰值）、回升 300ms（慢，避免抽气感）；
 *   - 残余过冲交给 0.95 起的软削波，输出永远 < 1.0，DAC 不会硬削。
 * 平稳段增益恒为 1.0，因此平均响度与平坦预设基本一致（差 <1dB）。
 */
static void lim_setup(int rate) {
    if (rate <= 0 || rate == lim_rate) return;
    lim_rate = rate;
    lim_rel  = (float)exp(-1.0 / (rate * 0.12));          /* 包络释放 120ms */
    lim_att  = (float)(1.0 - exp(-1.0 / (rate * 0.0025))); /* 下压 2.5ms */
    lim_relg = (float)(1.0 - exp(-1.0 / (rate * 0.30)));   /* 回升 300ms */
}

static inline float lim_soft(float x) {
    float a = fabsf(x);
    if (a <= LIM_SOFT) return x;
    float over = a - LIM_SOFT;
    /* 有理式软膝：一阶导在拐点连续，上限渐近 1.0，无硬削 */
    float y = LIM_SOFT + over / (1.0f + over / (1.0f - LIM_SOFT));
    return x < 0.0f ? -y : y;
}

/* 原地限幅（立体声联动，避免限幅导致声像偏移） */
static void lim_apply(float *pcm, int frames, int ch) {
    if (lim_rate <= 0) return;
    for (int i = 0; i < frames; i++) {
        float *f = pcm + (size_t)i * ch;
        float peak = fabsf(f[0]);
        for (int c = 1; c < ch; c++) {
            float a = fabsf(f[c]);
            if (a > peak) peak = a;
        }
        if (peak > lim_env) lim_env = peak;
        else lim_env *= lim_rel;
        float want = (lim_env > LIM_CEIL) ? LIM_CEIL / lim_env : 1.0f;
        if (want < lim_gain) lim_gain += (want - lim_gain) * lim_att;
        else                 lim_gain += (want - lim_gain) * lim_relg;
        for (int c = 0; c < ch; c++) f[c] = lim_soft(f[c] * lim_gain);
    }
}

/* ------------------------------------------------------------------
 * r60：DSP v2（Phase 1）—— 前置增益 / 动态低音 / 立体声宽度 / 输出增益
 *
 * 配置来自 eq.txt 第二行（key=value;...），与第一行十段增益一起热重载：
 *   preamp=+3;bass=6;bassf=110;width=130;out=0
 * 处理顺序：preamp → 10 段 EQ → 动态低音低架 → 立体声宽度(M/S) → out
 *          → 软膝限幅（lim_apply 统一兜底，所以任何增益组合都不会硬削）。
 *
 * 动态低音：低频低架增益由全曲峰值包络调制 —— 安静段给满（小音量下的
 * 等响补偿），大动态段落降到 35%（防浑浊、少占限幅余量）；包络和增益都在
 * buffer 粒度平滑，系数用 RBJ low-shelf（S=0.8）重算、biquad 状态连续。
 * 立体声宽度：M=(L+R)/2，S=(L-R)/2*width；width>100 拉宽、<100 收窄，
 * 单声道源（S=0）不受影响。所有参数约 60ms 平滑过渡，拖动不「咔」。
 * ------------------------------------------------------------------ */
typedef struct {
    double preamp;   /* dB, -12..+12 */
    double bass;     /* dB, 0..+12（动态低音最大增益） */
    double bassf;    /* Hz, 60..200 */
    double width;    /* %, 50..200 */
    double out;      /* dB, -12..+12 */
} dsp_cfg;

static dsp_cfg dsp_t = {0.0, 0.0, 100.0, 100.0, 0.0}; /* 目标值（配置文件） */
static dsp_cfg dsp_c = {0.0, 0.0, 100.0, 100.0, 0.0}; /* 当前平滑值 */
static float     dsp_bass_state[2][EQ_MAX_CH];
static eq_biquad dsp_bass_coef;
static double    dsp_bass_eff = 0.0;       /* 当前生效低架增益（含动态调制） */
static double    dsp_bass_designed = 1.0e9; /* 已算系数的增益（1e9=待重算） */
static double    dsp_bass_f_designed = -1.0;
static float     dsp_dyn_env = 0.0f;       /* 侧链峰值包络 */
static int       dsp_rate = 0;

static double dsp_clampd(double v, double lo, double hi) {
    return v < lo ? lo : (v > hi ? hi : v);
}

static gboolean dsp_is_active(void) {
    return dsp_t.preamp != 0.0 || dsp_t.out != 0.0 ||
           dsp_t.bass > 0.0 || dsp_t.width != 100.0;
}

/* RBJ low-shelf（与 EQ 第 0 段同族公式，S=0.8） */
static void dsp_design_bass(double gain_db, double freq) {
    if (dsp_rate <= 0) return;
    double f = dsp_clampd(freq, 60.0, 200.0);
    if (f > dsp_rate * 0.45) f = dsp_rate * 0.45;
    double A = pow(10.0, gain_db / 40.0);
    double w0 = 2.0 * M_PI * f / (double)dsp_rate;
    double cw = cos(w0), sw = sin(w0);
    double S = 0.8;
    double alpha = sw / 2.0 * sqrt((A + 1.0 / A) * (1.0 / S - 1.0) + 2.0);
    double sa = 2.0 * sqrt(A) * alpha;
    double b0 = A * ((A + 1.0) - (A - 1.0) * cw + sa);
    double b1 = 2.0 * A * ((A - 1.0) - (A + 1.0) * cw);
    double b2 = A * ((A + 1.0) - (A - 1.0) * cw - sa);
    double a0 = (A + 1.0) + (A - 1.0) * cw + sa;
    double a1 = -2.0 * ((A - 1.0) + (A + 1.0) * cw);
    double a2 = (A + 1.0) + (A - 1.0) * cw - sa;
    dsp_bass_coef.b0 = (float)(b0 / a0);
    dsp_bass_coef.b1 = (float)(b1 / a0);
    dsp_bass_coef.b2 = (float)(b2 / a0);
    dsp_bass_coef.a1 = (float)(a1 / a0);
    dsp_bass_coef.a2 = (float)(a2 / a0);
    dsp_bass_designed = gain_db;
    dsp_bass_f_designed = f;
}

/* 单段 biquad（与 eq_apply 同一套 NEON 双通道 / 标量实现） */
static void biquad_apply(float *pcm, int frames, int ch, const eq_biquad *k,
                         float st[2][EQ_MAX_CH]) {
    if (frames <= 0) return;
#if defined(__ARM_NEON)
    if (ch == 2) {
        float32x2_t b0 = vdup_n_f32(k->b0), b1 = vdup_n_f32(k->b1), b2 = vdup_n_f32(k->b2);
        float32x2_t a1 = vdup_n_f32(k->a1), a2 = vdup_n_f32(k->a2);
        float32x2_t z1 = vld1_f32(st[0]), z2 = vld1_f32(st[1]);
        float *x = pcm;
        for (int i = 0; i < frames; i++, x += 2) {
            float32x2_t in = vld1_f32(x);
            float32x2_t out = vmla_f32(z1, b0, in);
            z1 = vadd_f32(vsub_f32(vmul_f32(b1, in), vmul_f32(a1, out)), z2);
            z2 = vsub_f32(vmul_f32(b2, in), vmul_f32(a2, out));
            vst1_f32(x, out);
        }
        vst1_f32(st[0], z1);
        vst1_f32(st[1], z2);
        return;
    }
#endif
    int nc = ch > EQ_MAX_CH ? EQ_MAX_CH : ch;
    for (int c = 0; c < nc; c++) {
        float z1 = st[0][c], z2 = st[1][c];
        float *x = pcm + c;
        for (int i = 0; i < frames; i++, x += ch) {
            float in = *x;
            float out = k->b0 * in + z1;
            z1 = k->b1 * in - k->a1 * out + z2;
            z2 = k->b2 * in - k->a2 * out;
            *x = out;
        }
        st[0][c] = z1;
        st[1][c] = z2;
    }
}

static void dsp_apply(float *pcm, int frames, int ch, gboolean do_eq) {
    if (frames <= 0 || ch < 1) return;
    if (dsp_rate <= 0) dsp_rate = 48000;

    /* 参数平滑：约 60ms 滑到目标值，拖动滑杆不「咔」 */
    double k = (double)frames / ((double)dsp_rate * 0.06);
    if (k > 1.0) k = 1.0;
    double d;
    d = dsp_t.preamp - dsp_c.preamp;
    if (fabs(d) < 0.01) dsp_c.preamp = dsp_t.preamp; else dsp_c.preamp += d * k;
    d = dsp_t.out - dsp_c.out;
    if (fabs(d) < 0.01) dsp_c.out = dsp_t.out; else dsp_c.out += d * k;
    d = dsp_t.width - dsp_c.width;
    if (fabs(d) < 0.01) dsp_c.width = dsp_t.width; else dsp_c.width += d * k;
    d = dsp_t.bass - dsp_c.bass;
    if (fabs(d) < 0.01) dsp_c.bass = dsp_t.bass; else dsp_c.bass += d * k;

    /* 1) 前置增益 + 峰值测量（动态低音侧链） */
    float peak = 0.0f;
    int total = frames * ch;
    if (fabs(dsp_c.preamp) > 0.005) {
        float g = (float)pow(10.0, dsp_c.preamp / 20.0);
        for (int i = 0; i < total; i++) {
            float v = pcm[i] * g;
            pcm[i] = v;
            float a = fabsf(v);
            if (a > peak) peak = a;
        }
    } else if (dsp_c.bass > 0.02) {
        for (int i = 0; i < total; i++) {
            float a = fabsf(pcm[i]);
            if (a > peak) peak = a;
        }
    }

    /* 2) 十段 EQ（原有实现） */
    if (do_eq) eq_apply(pcm, frames, ch);

    /* 3) 动态低音（低架 + 包络调制） */
    if (dsp_c.bass > 0.02) {
        float decay = (float)exp(-(double)frames / ((double)dsp_rate * 0.35));
        if (peak > dsp_dyn_env) dsp_dyn_env = peak;
        else dsp_dyn_env *= decay;
        double t = ((double)dsp_dyn_env - 0.125) / (0.5 - 0.125);
        if (t < 0.0) t = 0.0; else if (t > 1.0) t = 1.0;
        double want = dsp_c.bass * (1.0 - 0.65 * t);
        double bk = 1.0 - exp(-(double)frames / ((double)dsp_rate * 0.10));
        dsp_bass_eff += (want - dsp_bass_eff) * bk;
        if (fabs(dsp_bass_eff - dsp_bass_designed) > 0.03 ||
            fabs(dsp_clampd(dsp_t.bassf, 60.0, 200.0) - dsp_bass_f_designed) > 0.5) {
            dsp_design_bass(dsp_bass_eff, dsp_t.bassf);
        }
        if (dsp_bass_eff > 0.02)
            biquad_apply(pcm, frames, ch, &dsp_bass_coef, dsp_bass_state);
    } else {
        dsp_bass_eff = 0.0;
        dsp_dyn_env = 0.0f;
        if (dsp_bass_designed < 1.0e8) {
            memset(dsp_bass_state, 0, sizeof(dsp_bass_state));
            dsp_bass_designed = 0.0;
        }
    }

    /* 4) 立体声宽度（M/S，单声道源不受影响） */
    if (ch == 2 && fabs(dsp_c.width - 100.0) > 0.05) {
        float w = (float)(dsp_c.width / 100.0);
        for (int i = 0; i < frames; i++) {
            float *f = pcm + (size_t)i * 2;
            float m = 0.5f * (f[0] + f[1]);
            float s = 0.5f * (f[0] - f[1]) * w;
            f[0] = m + s;
            f[1] = m - s;
        }
    }

    /* 5) 输出增益 */
    if (fabs(dsp_c.out) > 0.005) {
        float g = (float)pow(10.0, dsp_c.out / 20.0);
        for (int i = 0; i < total; i++) pcm[i] *= g;
    }
}

/* 十段是否全 0dB（全 0 时整条 EQ 旁路，省 CPU 也保证比特级一致） */
static void eq_update_flat(void) {
    eq_flat = TRUE;
    for (gint i = 0; i < EQ_BANDS; i++) {
        if (fabs(eq_db[i]) > 0.05) { eq_flat = FALSE; break; }
    }
}

/* ------------------------------------------------------------------
 * r25：内置频谱分析（替换 GStreamer spectrum 元素）
 *
 * 为什么换：spectrum 在 Cortex-A8 上实测吃 17~19% CPU（占整机近半），
 * 而屏幕只有 146px 宽、16 根柱子。这里改成在音频链路上挂 pad probe，
 * 自己做「等间隔抽取降采样 + Goertzel」：
 *   48kHz/立体声 → 每 8 个采样取 1 个（6kHz 分析域）→ 512 点窗口
 *   16 个对数频点各算一次 Goertzel（16×512 次乘加 ≈ 8k MAC/80ms）
 * 实测成本 <1%，频谱反应速度与原来一致（约 12 次/秒）。
 * ------------------------------------------------------------------ */
#define ANA_RATE   6000.0   /* 降采样后的分析域采样率 */
#define ANA_N      512      /* Goertzel 窗口点数（6kHz 下约 85ms） */
#define ANA_FMIN   45.0     /* 最低频点 */
#define ANA_FMAX   2800.0   /* 最高频点（分析域奈奎斯特 3kHz 以内） */

static float    ana_buf[ANA_N];
static float    ana_win[ANA_N];
static float    ana_coef[NBANDS];
static guint8   ana_prev[NBANDS];
static int      ana_pos = 0;
static int      ana_skip_n = 0;
static gboolean ana_skip = FALSE;  /* AUKU_NO_SPEC=1 时只做 EQ 不算频谱 */
static int      ana_decim = 8;
static int      ana_rate = 0, ana_ch = 2;
static gboolean ana_ready = FALSE;

static void ana_setup(int rate, int ch) {
    if (ana_ready && rate == ana_rate && ch == ana_ch) return;
    ana_rate = rate;
    ana_ch = ch;
    ana_decim = (int)(rate / ANA_RATE + 0.5);
    if (ana_decim < 1) ana_decim = 1;
    double fs = (double)rate / ana_decim;
    for (int i = 0; i < NBANDS; i++) {
        double f = ANA_FMIN * pow(ANA_FMAX / ANA_FMIN, (double)i / (NBANDS - 1));
        /* r61：Goertzel 系数与递推全部降到单精度 float。Cortex-A8 的 VFP 是
         * 单精度流水线，double 递推（16 频点 × 512 点）实测占 5~8% CPU；输出只有
         * 屏幕 16 根 8bit 柱子，float 尾数 24bit 精度完全够用（A/B 对比差值≤1 级）。 */
        ana_coef[i] = (float)(2.0 * cos(2.0 * M_PI * f / fs));
    }
    for (int i = 0; i < ANA_N; i++)
        ana_win[i] = 0.5f - 0.5f * cosf(2.0f * (float)M_PI * i / (ANA_N - 1));
    memset(ana_prev, 0, sizeof(ana_prev));
    ana_pos = 0;
    ana_ready = TRUE;
}

/* 写一次频谱：2 字节大端序号 + 16 字节幅度 */
static void ana_write(const guint8 *buf) {
    guint8 hdr[2] = { (guint8)(seq >> 8), (guint8)(seq & 0xff) };
    seq++;
    if (spec_fd >= 0) {
        pwrite(spec_fd, hdr, 2, 0);
        pwrite(spec_fd, buf, NBANDS, 2);
    }
}

static void ana_process(void) {
    guint8 out[NBANDS];
    for (int b = 0; b < NBANDS; b++) {
        float coef = ana_coef[b], s1 = 0.0f, s2 = 0.0f;
        for (int i = 0; i < ANA_N; i++) {
            float s0 = ana_buf[i] * ana_win[i] + coef * s1 - s2;
            s2 = s1;
            s1 = s0;
        }
        /* Hann 窗相干增益 0.5，幅度换算回时域幅值 */
        float amp = 4.0f * sqrtf(s1 * s1 + s2 * s2 - coef * s1 * s2) / (float)ANA_N;
        float db = 20.0f * log10f(amp + 1e-7f);
        int val = (int)((db + 60.0f) * 255.0f / 60.0f);
        if (val < 0) val = 0;
        if (val > 255) val = 255;
        /* 起音快、回落慢：柱子不抖，看起来更像真表 */
        int prev = ana_prev[b];
        int sm = (val > prev) ? val : (prev * 7 + val * 3) / 10;
        ana_prev[b] = (guint8)sm;
        out[b] = (guint8)sm;
    }
    ana_write(out);
}

static GstPadProbeReturn on_audio(GstPad *pad, GstPadProbeInfo *info, gpointer data) {
    (void)data;
    GstBuffer *buf = GST_PAD_PROBE_INFO_BUFFER(info);
    if (!buf) return GST_PAD_PROBE_OK;
    GstCaps *caps = gst_pad_get_current_caps(pad);
    if (!caps) return GST_PAD_PROBE_OK;
    GstStructure *st = gst_caps_get_structure(caps, 0);
    int rate = 48000, ch = 2;
    gst_structure_get_int(st, "rate", &rate);
    gst_structure_get_int(st, "channels", &ch);
    const gchar *fmt = gst_structure_get_string(st, "format");
    gboolean is_f32 = fmt && g_str_has_prefix(fmt, "F32");
    gst_caps_unref(caps);
    if (!is_f32 || ch < 1 || rate < 8000) return GST_PAD_PROBE_OK;

    /* 采样率变了（换歌 / 不同码率）要重算系数并清滤波器状态 */
    if (rate != eq_rate) {
        memset(eq_state, 0, sizeof(eq_state));
        eq_design(rate);
    }
    if (rate != dsp_rate) {
        dsp_rate = rate;
        memset(dsp_bass_state, 0, sizeof(dsp_bass_state));
        dsp_bass_designed = 1.0e9;
        dsp_bass_f_designed = -1.0;
        dsp_dyn_env = 0.0f;
    }
    lim_setup(rate);
    int nframes = (int)(gst_buffer_get_size(buf) / (sizeof(float) * (size_t)ch));
    if (eq_ramp) eq_ramp_step(nframes); /* 预设切换 150ms 平滑过渡 */

    float *pcm = NULL;
    GstMapInfo m;
    gboolean do_eq = eq_ready && !eq_disabled && !eq_flat;
    gboolean do_dsp = !eq_disabled && !dsp_disabled && dsp_is_active();
    gboolean do_proc = do_eq || do_dsp;
    struct timespec proc_t0, proc_t1;
    if (stat_on) clock_gettime(CLOCK_MONOTONIC, &proc_t0);
    if (do_proc) {
        GstBuffer *w = gst_buffer_make_writable(buf);
        if (w != buf) {
            GST_PAD_PROBE_INFO_DATA(info) = w;
            buf = w;
        }
        if (!gst_buffer_map(buf, &m, GST_MAP_READWRITE)) return GST_PAD_PROBE_OK;
        pcm = (float *)m.data;
        /* r60：EQ 与新 DSP 模块统一在 dsp_apply 里按固定顺序处理，限幅最后兜底 */
        if (do_dsp) dsp_apply(pcm, nframes, ch, do_eq);
        else eq_apply(pcm, nframes, ch);
        lim_apply(pcm, nframes, ch);
    } else {
        lim_env = 0.0f;   /* 旁路期间复位限幅器，避免下次开 EQ 从旧的压缩状态起步 */
        lim_gain = 1.0f;
        dsp_bass_eff = 0.0;
        dsp_dyn_env = 0.0f;
        if (dsp_bass_designed < 1.0e8) {
            memset(dsp_bass_state, 0, sizeof(dsp_bass_state));
            dsp_bass_designed = 1.0e9;
        }
        if (!gst_buffer_map(buf, &m, GST_MAP_READ)) return GST_PAD_PROBE_OK;
        pcm = (float *)m.data;
    }
    if (stat_on) {
        clock_gettime(CLOCK_MONOTONIC, &proc_t1);
        stat_dsp_s += (proc_t1.tv_sec - proc_t0.tv_sec) + (proc_t1.tv_nsec - proc_t0.tv_nsec) / 1e9;
    }

    stat_frames += (unsigned long long)(m.size / (sizeof(float) * (size_t)ch));
    stat_probes++;
    if (stat_on) {
        static int tick = 0;
        if (++tick % 20 == 0) {
            struct timespec now; clock_gettime(CLOCK_MONOTONIC, &now);
            double dt = (now.tv_sec - stat_t0.tv_sec) + (now.tv_nsec - stat_t0.tv_nsec) / 1e9;
            if (dt > 0.9) {
                fprintf(stderr, "[stat] %.1fs: probes=%llu frames/s=%.0f dsp=%.0f%%\n",
                        dt, stat_probes, stat_frames / dt, stat_dsp_s / dt * 100.0);
                stat_frames = 0; stat_probes = 0; stat_dsp_s = 0.0;
                stat_t0 = now;
            }
        }
    }

    if (!ana_skip) {
        ana_setup(rate, ch);
        int frames = (int)(m.size / (sizeof(float) * (size_t)ch));
        for (int i = 0; i < frames; i++) {
            if (ana_skip_n++ % ana_decim) continue;
            float v = 0.0f;
            for (int c = 0; c < ch; c++) v += pcm[i * ch + c];
            ana_buf[ana_pos++] = v / (float)ch;
            if (ana_pos >= ANA_N) {
                ana_pos = 0;
                ana_process();
            }
        }
    }
    /* AUKU_DUMP：调试用，把「实际送去 DAC」的 PCM 原样落盘，
     * 方便在电脑上量各预设的 RMS / 峰值 / 削波率 */
    if (dump_fd >= 0) {
        const char *p = (const char *)pcm;
        size_t off = 0;
        while (off < m.size) {
            ssize_t n = write(dump_fd, p + off, m.size - off);
            if (n <= 0) break;
            off += (size_t)n;
        }
    }
    gst_buffer_unmap(buf, &m);
    return GST_PAD_PROBE_OK;
}


/* ARM VFP 默认不 flush-to-zero：IIR 递归里出现极小的非规格化数会走软件
 * 陷阱，实测能把 10 段 EQ 从几 % 拖到 20%+。开启 FZ 位后回到正常水平。 */
static void enable_ftz(void) {
#if defined(__arm__)
    unsigned int fpscr;
    __asm__ volatile("vmrs %0, fpscr" : "=r"(fpscr));
    fpscr |= (1u << 24); /* FZ: flush-to-zero */
    __asm__ volatile("vmsr fpscr, %0" :: "r"(fpscr));
#endif
}

/* 按当前 eq_db 与采样率重算 10 组 biquad 系数。
 * 第 0 段低搁架 / 第 9 段高搁架 / 其余为 1 倍频程峰化（RBJ 公式，S=1）。 */
static void eq_design(int rate) {
    if (rate <= 0) return;
    const double q = 1.4142135623730951; /* 1 倍频程带宽对应的 Q */
    for (int b = 0; b < EQ_BANDS; b++) {
        double f = eq_freq[b];
        if (b == EQ_BANDS - 1) f = 15000.0; /* 高架拐点，按实测拟合 */
        if (f > rate * 0.45) f = rate * 0.45;
        double A = pow(10.0, eq_db[b] / 40.0);
        double w0 = 2.0 * M_PI * f / (double)rate;
        double cw = cos(w0), sw = sin(w0);
        double b0, b1, b2, a0, a1, a2;
        if (b == 0 || b == EQ_BANDS - 1) {
            /* 斜率参数按 gst 实测响应拟合：低架 30Hz/S=2.0、高架 15kHz/S=0.75
             * （单频正弦逐点测 gst 的增益后拟合，误差在 1dB 内） */
            double S = (b == 0) ? 2.0 : 0.75;
            double alpha = sw / 2.0 * sqrt((A + 1.0 / A) * (1.0 / S - 1.0) + 2.0);
            double sa = 2.0 * sqrt(A) * alpha;
            if (b == 0) {
                b0 = A * ((A + 1.0) - (A - 1.0) * cw + sa);
                b1 = 2.0 * A * ((A - 1.0) - (A + 1.0) * cw);
                b2 = A * ((A + 1.0) - (A - 1.0) * cw - sa);
                a0 = (A + 1.0) + (A - 1.0) * cw + sa;
                a1 = -2.0 * ((A - 1.0) + (A + 1.0) * cw);
                a2 = (A + 1.0) + (A - 1.0) * cw - sa;
            } else {
                b0 = A * ((A + 1.0) + (A - 1.0) * cw + sa);
                b1 = -2.0 * A * ((A - 1.0) + (A + 1.0) * cw);
                b2 = A * ((A + 1.0) + (A - 1.0) * cw - sa);
                a0 = (A + 1.0) - (A - 1.0) * cw + sa;
                a1 = 2.0 * ((A - 1.0) - (A + 1.0) * cw);
                a2 = (A + 1.0) - (A - 1.0) * cw - sa;
            }
        } else {
            double alpha = sw / (2.0 * q);
            b0 = 1.0 + alpha * A;
            b1 = -2.0 * cw;
            b2 = 1.0 - alpha * A;
            a0 = 1.0 + alpha / A;
            a1 = -2.0 * cw;
            a2 = 1.0 - alpha / A;
        }
        eq_coef[b].b0 = (float)(b0 / a0);
        eq_coef[b].b1 = (float)(b1 / a0);
        eq_coef[b].b2 = (float)(b2 / a0);
        eq_coef[b].a1 = (float)(a1 / a0);
        eq_coef[b].a2 = (float)(a2 / a0);
    }
    eq_rate = rate;
    eq_ready = TRUE;
}

/* r30：预设切换把十段增益在约 150ms 内插值到目标值，逐 buffer 重算系数。
 * biquad 状态连续、系数变化平缓，所以既不会「咔」一声也不会破音。 */
static void eq_ramp_step(int frames) {
    if (!eq_ramp || eq_rate <= 0 || frames <= 0) return;
    double k = (double)frames / ((double)eq_rate * 0.15);
    if (k > 1.0) k = 1.0;
    gboolean moving = FALSE;
    for (gint i = 0; i < EQ_BANDS; i++) {
        double d = eq_target_db[i] - eq_db[i];
        if (fabs(d) < 0.01) { eq_db[i] = eq_target_db[i]; continue; }
        eq_db[i] += d * k;
        if (fabs(eq_target_db[i] - eq_db[i]) < 0.01) eq_db[i] = eq_target_db[i];
        else moving = TRUE;
    }
    eq_design(eq_rate);
    if (!moving) eq_ramp = FALSE;
    eq_update_flat();
}

static gboolean reload_eq(gpointer data) {
    (void)data;
    if (!eq_path) return TRUE;
    FILE *f = fopen(eq_path, "r");
    if (!f) return TRUE;
    gchar content[512] = {0};
    size_t got = fread(content, 1, sizeof(content) - 1, f);
    fclose(f);
    if (got == 0) return TRUE;
    g_strstrip(content);
    /* 整份内容（第一行十段 CSV + 可选第二行 DSP 配置）做缓存比较：
     * 旧版在 strip 之前 strcmp，"\n" 让它每 400ms 都白重算一遍系数。 */
    if (strcmp(content, eq_cache) == 0) return TRUE;
    g_strlcpy(eq_cache, content, sizeof(eq_cache));

    /* 第一行：十段增益 CSV */
    gchar *nl = strchr(content, '\n');
    if (nl) *nl = '\0';
    gchar **parts = g_strsplit(content, ",", -1);
    for (gint i = 0; i < EQ_BANDS; i++)
        eq_target_db[i] = parts[i] ? atof(parts[i]) : 0.0;
    g_strfreev(parts);

    /* r60 第二行（可选）：preamp=0;bass=0;bassf=100;width=100;out=0
     * 缺省或旧版只有一行的文件 → 全部 DSP 模块旁路（与 r59 行为一致）。 */
    dsp_cfg nt = {0.0, 0.0, 100.0, 100.0, 0.0};
    if (nl) {
        gchar *p = nl + 1;
        while (*p) {
            while (*p == ';' || *p == ' ' || *p == '\t' || *p == '\r' || *p == '\n') p++;
            if (!*p) break;
            gchar *tok = p;
            while (*p && *p != ';' && *p != '\r' && *p != '\n') p++;
            gboolean end = (*p == '\0');
            if (!end) *p++ = '\0';
            gchar *eqs = strchr(tok, '=');
            if (eqs) {
                *eqs = '\0';
                double v = atof(eqs + 1);
                if (strcmp(tok, "preamp") == 0) nt.preamp = dsp_clampd(v, -12.0, 12.0);
                else if (strcmp(tok, "bass") == 0) nt.bass = dsp_clampd(v, 0.0, 12.0);
                else if (strcmp(tok, "bassf") == 0) nt.bassf = dsp_clampd(v, 60.0, 200.0);
                else if (strcmp(tok, "width") == 0) nt.width = dsp_clampd(v, 50.0, 200.0);
                else if (strcmp(tok, "out") == 0) nt.out = dsp_clampd(v, -12.0, 12.0);
            }
            if (end) break;
        }
    }
    dsp_t = nt;
    if (eq_rate <= 0) {
        /* 还没拿到采样率：直接套用，等首个 buffer 再设计系数 */
        memcpy(eq_db, eq_target_db, sizeof(eq_db));
        eq_ramp = FALSE;
        eq_update_flat();
    } else {
        eq_ramp = TRUE; /* 交给 eq_ramp_step 平滑过渡 */
    }
    eq_design(eq_rate);
    return TRUE;
}

/* 原地做十段 EQ（r30 起不再自带静态衰减，削波交给 lim_apply）。
 * 立体声（ch==2）用 NEON 把左右声道当一个 float2 一起算，同一条指令干两份活；
 * 其它声道数走标量路径。 */
static void eq_apply(float *pcm, int frames, int ch) {
    if (!eq_ready) return;
#if defined(__ARM_NEON)
    if (ch == 2) {
        for (int b = 0; b < EQ_BANDS; b++) {
            eq_biquad *k = &eq_coef[b];
            float32x2_t b0 = vdup_n_f32(k->b0), b1 = vdup_n_f32(k->b1), b2 = vdup_n_f32(k->b2);
            float32x2_t a1 = vdup_n_f32(k->a1), a2 = vdup_n_f32(k->a2);
            float32x2_t z1 = vld1_f32(eq_state[b][0]);
            float32x2_t z2 = vld1_f32(eq_state[b][1]);
            float *x = pcm;
            for (int i = 0; i < frames; i++, x += 2) {
                float32x2_t in = vld1_f32(x);
                float32x2_t out = vmla_f32(z1, b0, in);
                z1 = vadd_f32(vsub_f32(vmul_f32(b1, in), vmul_f32(a1, out)), z2);
                z2 = vsub_f32(vmul_f32(b2, in), vmul_f32(a2, out));
                vst1_f32(x, out);
            }
            vst1_f32(eq_state[b][0], z1);
            vst1_f32(eq_state[b][1], z2);
        }
        return;
    }
#endif
    int nc = ch > EQ_MAX_CH ? EQ_MAX_CH : ch;
    for (int c = 0; c < nc; c++) {
        for (int b = 0; b < EQ_BANDS; b++) {
            eq_biquad *k = &eq_coef[b];
            float z1 = eq_state[b][0][c], z2 = eq_state[b][1][c];
            float *x = pcm + c;
            for (int i = 0; i < frames; i++, x += ch) {
                float in = *x;
                float out = k->b0 * in + z1;
                z1 = k->b1 * in - k->a1 * out + z2;
                z2 = k->b2 * in - k->a2 * out;
                *x = out;
            }
            eq_state[b][0][c] = z1;
            eq_state[b][1][c] = z2;
        }
    }
}

static gboolean bus_call(GstBus *bus, GstMessage *msg, gpointer data) {
    (void)bus; (void)data;
    switch (GST_MESSAGE_TYPE(msg)) {
    case GST_MESSAGE_EOS:
        g_main_loop_quit(loop);
        break;
    case GST_MESSAGE_ERROR: {
        GError *err = NULL;
        gst_message_parse_error(msg, &err, NULL);
        g_printerr("ERROR: %s\n", err ? err->message : "unknown");
        if (err) g_error_free(err);
        g_main_loop_quit(loop);
        break;
    }
    case GST_MESSAGE_STATE_CHANGED: {
        GstState oldst, newst, pend;
        gst_message_parse_state_changed(msg, &oldst, &newst, &pend);
        if (!seek_done && start_pos > 0.05 && newst == GST_STATE_PAUSED &&
            GST_MESSAGE_SRC(msg) != NULL &&
            strstr(GST_OBJECT_NAME(GST_MESSAGE_SRC(msg)), "playbin") != NULL) {
            GstElement *pb = GST_ELEMENT(GST_MESSAGE_SRC(msg));
            if (gst_element_seek_simple(pb, GST_FORMAT_TIME,
                    GST_SEEK_FLAG_FLUSH | GST_SEEK_FLAG_KEY_UNIT,
                    (GstClockTime)(start_pos * GST_SECOND))) {
                seek_done = TRUE;
            }
        }
        break;
    }
    case GST_MESSAGE_ELEMENT: {
        /* r25：频谱改由 pad probe 自己算，不再有 spectrum 元素消息 */
        break;
    }
    default:
        break;
    }
    return TRUE;
}

int main(int argc, char **argv) {
    if (argc < 5) {
        fprintf(stderr, "usage: %s <uri> <start-pos> <spectrum-file> <eq-file>\n", argv[0]);
        return 2;
    }
    const char *uri = argv[1];
    start_pos = atof(argv[2]);
    eq_path = g_strdup(argv[4]);
    /* r57：在 gst_init 之前调低 nice，GStreamer 后续创建的音频/解码线程全部继承。
     * 以 root 运行才能设负值；设置失败（非 root）不影响播放。 */
    if (setpriority(PRIO_PROCESS, 0, -10) != 0) {
        /* 静默降级：没有权限就算了，不能因为优先级失败阻塞播放 */
    }
    enable_ftz();
    clock_gettime(CLOCK_MONOTONIC, &stat_t0);
    gst_init(&argc, &argv);
    loop = g_main_loop_new(NULL, FALSE);

    spec_fd = open(argv[3], O_WRONLY | O_CREAT, 0644);
    if (spec_fd >= 0) ftruncate(spec_fd, SPEC_BYTES);
    const gchar *dump = getenv("AUKU_DUMP");
    if (dump && *dump)
        dump_fd = open(dump, O_WRONLY | O_CREAT | O_TRUNC, 0644);

    GstElement *pipeline = gst_element_factory_make("playbin", "playbin");
    GstElement *filter = gst_bin_new("akufilter");
    /* M21-r9 音质链路（r25 去掉 spectrum 元素，频谱改由探针自算）：
     *   conv_in(S16LE->F32LE) -> headroom(volume) -> eq(F32LE)
     *   -> capfilt(F32LE) -> conv_out(F32LE->S32LE)
     * 浮点域做 EQ 与下混，避免整数量化损失；headroom 防止 boost 削波。 */
    GstElement *conv_in  = gst_element_factory_make("audioconvert", "convin");
    GstElement *conv_out = gst_element_factory_make("audioconvert", "convout");
    if (!pipeline || !filter || !conv_in || !conv_out) {
        g_printerr("ERROR: cannot create GStreamer elements\n");
        return 3;
    }
    /* 强制 EQ 段走 F32LE 浮点，消除 S16LE 整数处理损失。
     * M22-r31：曾尝试把采样率封顶 96kHz，但实测 audioresample 重采样开销
     * 比省下的 EQ 还多（192k 直通 user 2.16s，降到 96k 后 quality 2/4/8
     * 分别 2.55/3.71/6.76s），之后一直 8000..384000 直通。
     *
     * M23-r55：改为固定输出 48kHz（音频时钟修复）。
     * sun4i-codec 的播放与录音共用一颗 pll-audio：
     *   - 单独放 44.1k：PLL=22.5792MHz，播放正确；此时开 16k 采集，
     *     采集会把 PLL 切到 48k 族 24.576MHz，正在放的歌立刻跟着跑到 48k
     *     （实测 hw_ptr 44094→47992 帧/秒，快 8.84%、音调升约 1.5 个半音），
     *     而且采集关掉后 PLL 仍停在 24.576MHz，整首一直变调。
     *   - 小智采集固定 16k/24k（48k 族）；48k 的歌本来就同族，不受影响。
     * 所以这里让 alsasink 永远以 48kHz 打开：44.1k/96k/192k 等源由
     * audioresample 转换到 48k，48k 源 bit-exact 直通；播放和采集
     * 始终处于同一时钟族，PLL 不再被来回切换。
     * 质量选 2：实测 44.1k→48k 在 18kHz 内衰减 <0.3dB、镜像 ≤-75dBc
     * （q4 为 -1.2dB@20k / -89dBc，q8 为 -132dBc），但单核 A8 上
     * 44.1k FLAC 整机播放 CPU q2=33% / q4=45% / q8=55%，48k 直通 22%，
     * 取 q2 保平滑播放；AUKU_RESAMPLE_Q 0~10 可现场调。
     * AUKU_OUT_RATE=44100 仅作回退/对比（恢复原来的可切换行为）。 */
    gint out_rate = 48000;
    const gchar *orr = getenv("AUKU_OUT_RATE");
    if (orr && *orr) {
        gint v = atoi(orr);
        if (v == 44100 || v == 48000) out_rate = v;
    }
    GstCaps *f32caps = gst_caps_new_simple("audio/x-raw",
        "format", G_TYPE_STRING, "F32LE",
        "rate", G_TYPE_INT, out_rate, NULL);
    GstElement *capfilt = gst_element_factory_make("capsfilter", "f32filter");
    GstElement *resamp  = gst_element_factory_make("audioresample", "akuresamp");
    if (!capfilt || !resamp) { g_printerr("ERROR: cannot create capsfilter/audioresample\n"); return 3; }
    g_object_set(capfilt, "caps", f32caps, NULL);
    gint resq = 2;
    const gchar *rq = getenv("AUKU_RESAMPLE_Q");
    if (rq && *rq) {
        gint v = atoi(rq);
        if (v >= 0 && v <= 10) resq = v;
    }
    g_object_set(resamp, "quality", resq, NULL);
    gst_caps_unref(f32caps);
    reload_eq(NULL); /* 读取初始 EQ 值；系数等首个 buffer 拿到采样率再算 */

    /* r25：AUKU_SINK_FMT=S32LE 时在末尾补一级 capsfilter，让 audioconvert
     * 负责 F32->S32（EQ 仍在浮点域），用来对比 ALSA plug 层的开销。 */
    const gchar *envfmt = getenv("AUKU_SINK_FMT");
    GstElement *sinkcap = NULL;
    if (envfmt && *envfmt && g_strcmp0(envfmt, "F32LE") != 0) {
        GstCaps *sc = gst_caps_new_simple("audio/x-raw", "format", G_TYPE_STRING, envfmt, NULL);
        sinkcap = gst_element_factory_make("capsfilter", "sinkfilter");
        if (sinkcap) {
            g_object_set(sinkcap, "caps", sc, NULL);
            gst_bin_add(GST_BIN(filter), sinkcap);
        }
        gst_caps_unref(sc);
    }

    /* r25：EQ 与频谱都在探针里做，链路上只剩 audioconvert / audioresample */
    gst_bin_add_many(GST_BIN(filter), conv_in, resamp, capfilt, conv_out, NULL);
    if (!gst_element_link_many(conv_in, resamp, capfilt, conv_out, NULL)) {
        g_printerr("ERROR: cannot link audio filter chain\n");
        return 4;
    }
    if (sinkcap && !gst_element_link(conv_out, sinkcap)) {
        g_printerr("ERROR: cannot link sink capsfilter\n");
        return 4;
    }
    /* r25：在 conv_out 的 sink pad 上取已经 EQ 过的 F32LE 数据，自己算频谱。
     * 位置放在 EQ 之后，屏幕律动跟着实际听到的声音走（EQ 调低低频柱子也变低）。 */
    const gchar *nospec = getenv("AUKU_NO_SPEC");
    const gchar *noeq = getenv("AUKU_NO_EQ");
    ana_skip = (nospec && *nospec && strcmp(nospec, "0") != 0);
    if (noeq && *noeq && strcmp(noeq, "0") != 0) eq_disabled = TRUE; /* 调试：整条 DSP/EQ 跳过 */
    const gchar *nodsp = getenv("AUKU_NO_DSP");
    if (nodsp && *nodsp && strcmp(nodsp, "0") != 0) dsp_disabled = TRUE; /* 只跳过 r60 新模块 */
    const gchar *st = getenv("AUKU_STAT");
    if (st && *st && strcmp(st, "0") != 0) stat_on = TRUE;
    {
        GstPad *ana_pad = gst_element_get_static_pad(conv_out, "sink");
        if (ana_pad) {
            gst_pad_add_probe(ana_pad, GST_PAD_PROBE_TYPE_BUFFER, on_audio, NULL, NULL);
            gst_object_unref(ana_pad);
        }
    }
    GstPad *sp = gst_element_get_static_pad(conv_in, "sink");
    GstPad *pp = gst_element_get_static_pad(sinkcap ? sinkcap : conv_out, "src");
    gst_element_add_pad(filter, gst_ghost_pad_new("sink", sp));
    gst_element_add_pad(filter, gst_ghost_pad_new("src", pp));
    gst_object_unref(sp);
    gst_object_unref(pp);

    /* M21-r13 性能优化分两层：
     *   主方案（Go 层）：把音频预下载到 /dev/shm，本程序收到的是 file:// URI，
     *     libsoup/queue2 完全不参与。真机实测 queue2 CPU 从 45% 降到 0，整机
     *     load 从 3.9 降到 2.0，且下一首预取命中后切歌零等待。
     *   回退方案（本段，仅当 Go 缓存失败、传入 http:// 本地代理时生效）：
     *     - 关闭 playbin 的 DOWNLOAD/BUFFERING flag，只留音频解码相关位
     *       （gst_util_set_object_arg 用字符串解析 GstPlayFlags 才可靠；
     *        g_object_set 传整数对该枚举属性无效）；
     *     - 预置 souphttpsrc 并把 blocksize 从默认 4KB 调到 256KB，减少
     *       本地回环 HTTP 上的调度唤醒次数。
     *   file:// 播放时本段设置不起作用（无 HTTP source），保持默认行为。
     *   flags 必须在设置 uri 之前设，否则内部链路已按默认 flags 建好。 */
    gst_util_set_object_arg(G_OBJECT(pipeline), "flags", "50");
    GstElement *source = gst_element_factory_make("souphttpsrc", "akusource");
    if (source) {
        g_object_set(source, "blocksize", (guint)262144, NULL);
        g_object_set(pipeline, "source", source, NULL);
        gst_object_unref(source);
    }
    g_object_set(pipeline, "uri", uri, "audio-filter", filter, NULL);
    const gchar *sk = getenv("AUKU_SINK");
    GstElement *sink = (sk && strcmp(sk, "fakesink") == 0)
        ? gst_element_factory_make("fakesink", "fakesink")
        : gst_element_factory_make("alsasink", "alsasink");
    if (sk && strcmp(sk, "fakesink") == 0 && sink)
        g_object_set(sink, "sync", TRUE, NULL);
    if (sink) {
        /* M21-r9：200ms buffer 减少低端 ARM 上的音频 underrun 卡顿。
         * M22-r31：加到 400ms —— 单核上解码线程偶尔被 akucenter / GC 抢走
         * 几十毫秒，200ms 的缓冲余量不够，听到的就是周期性「断一下」。
         * M23-r57：400ms → 800ms，192k 母带停播后仍在的后台突发（Go GC、
         * 屏幕 PNG、歌词/取链网络）也需要余量；音频线程同时提到 nice -10。
         * AUKU_BUFFER_MS（单位 ms，80~2000）可覆盖。 */
        guint64 buf_us = 800000;
        const gchar *bms = getenv("AUKU_BUFFER_MS");
        if (bms && *bms) {
            gint v = atoi(bms);
            if (v >= 80 && v <= 2000) buf_us = (guint64)v * 1000;
        }
        g_object_set(sink,
            "buffer-time", buf_us,
            "latency-time", (guint64)30000,
            NULL);
        /* r25：允许指定 ALSA 设备（USB 声卡直放 / 调试用）。
         * AUKU_ALSA_DEV=hw:0,0 可绕开 default 的 plug 层。 */
        const gchar *dev = getenv("AUKU_ALSA_DEV");
        if (dev && *dev) g_object_set(sink, "device", dev, NULL);
        g_object_set(pipeline, "audio-sink", sink, NULL);
    }

    GstBus *bus = gst_element_get_bus(pipeline);
    gst_bus_add_watch(bus, bus_call, NULL);
    gst_object_unref(bus);
    g_timeout_add(400, reload_eq, NULL);

    if (gst_element_set_state(pipeline, GST_STATE_PLAYING) == GST_STATE_CHANGE_FAILURE)
        return 5;
    g_main_loop_run(loop);
    gst_element_set_state(pipeline, GST_STATE_NULL);
    gst_object_unref(pipeline);
    g_main_loop_unref(loop);
    if (spec_fd >= 0) close(spec_fd);
    if (dump_fd >= 0) close(dump_fd);
    g_free(eq_path);
    return 0;
}
