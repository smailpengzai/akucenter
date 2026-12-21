/* M21-r4 音乐页：浏览器内 LX Music 自定义音源宿主 + 设备端播放控制。
 * r2：排行榜 / 歌单；r3：可拖动进度条、设备端最近播放（1000 首）与收藏。
 * r4：跨控制端界面状态同步（设备端共享 UI 快照 + rev 轮询）、「播放列表」模式。
 * r11：取链胜出后用 /api/music/probe 验活，过滤 403/失效音频链接，全坏则走内置兜底。
 * r12：歌词兜底传歌名+歌手跨源搜网易，LRC 时间戳校验过滤 503 HTML / JSON 错误页。
 * r13：性能修复——Go 流代理大块转发 + akuplayer 关闭冗余缓冲；URL 过期自动重解析。
 * r14：容错——一首歌解析/推送失败时自动跳下一曲（带队列上限防死循环），不让播放停住。
 * r15：起播提速——URL 到手立即推设备开播，歌词/封面改后台并行补齐（/api/music/meta）；
 *      抢跑窗口 8s→4s、验活 6.5s→4s；Go 缓存就绪阈值 512KB→128KB。
 * r16：缓冲期间时间冻结——整首缓存下载完成才起播（读零空洞会卡死无声），缓冲中文案明确；预取最多5首。
 * r17：点下一曲立即切到目标曲并显示「音乐缓存中」、时间停在 0；设备端先切状态再缓存，
 *      等旧进程释放声卡且新进程真正 RUNNING 才起表，杜绝"无声却在走时间"。
 * r19：缓存期间状态统一显示「缓存中」——设备屏幕、播放器徽标、队列当前曲标签
 *      都不再显示「正在播放 / 缓冲中」，避免误以为已经在出声。
 * r20：播完卡死看门狗——GStreamer 卡在 EOS 时进程不退出、ALSA 仍 RUNNING 却没声音，
 *      进度会远超曲长；Go 检测超时后强制结束并按正常播完切下一曲。
 * r21：切歌提示兜底退出——设备已在正常播放却因歌名比对不一致永久显示「缓存中」，
 *      改为歌名匹配 / 设备已解冻 / 45 秒超时 / 已停止任一条件满足即交回真实状态。
 * r22：流畅度与使用体验——
 *      1) 衔接：控制端预解析到下一首后把 URL 回填进设备队列，Go 播完直接接着播
 *         （不再等浏览器轮询 auto_next 再取链）；下一首没链时才回落到 auto_next。
 *      2) 状态：设备用 State.active 表达"音乐会话还在"，一首歌播完缓存下一首时
 *         面板停在音乐、不闪回电台；只有点「停止」或电台抢占才切走。
 *      3) 出声判定：除了 ALSA RUNNING，还看 akuplayer 写出的频谱序号是否在推进，
 *         起播后 1 秒内就能从「缓存中」变成「正在播放」（USB 声卡输出同样适用）。
 *      4) 分页：搜索 / 榜单 / 歌单统一单页 50 条，列表下方翻页，不再无限累加行。
 *      5) 播放列表：行内「＋」与整列「加入播放列表」，只入队不打断当前播放。
 *      6) 资源：状态轮询结果共享给顶部播放器（不再重复拉取），频谱轮询在后台页暂停；
 *         看门狗 goroutine 正常播完即退出，预取从 5 首收到 3 首并留 400ms 间歇。
 * r44：歌词同步与取词正确性——
 *      1) 设备端 elapsed 扣掉 ALSA 缓冲里还没放出来的那一段，歌词不再抢半拍；
 *      2) 跨源取词加「同名 + 同版本 + 歌手 + 曲长」四道校验，不再配错整首词；
 *      3) 前端把曲长一起传给 /api/music/lyric，并在歌词行数旁标出跨源来源；
 *      4) 设备起播后自己取词（语音点歌也有歌词），前端超时对齐到 6.5s。
 *
 * 为什么音源脚本跑在浏览器：星海音源等 LX 自定义源大量使用 async/await、
 * Promise 与 globalThis.lx 事件协议，纯 Go 的 JS 引擎跑不了；浏览器原生支持。
 * Go 侧只提供 /api/music/fetch 代理替脚本发跨域请求，并把解析出的 URL
 * 用本地流代理交给 GStreamer 播放（声音从 aku 设备喇叭出来）。
 *
 * 每个音源脚本用 new Function 执行，顶层 const 被包进函数作用域，
 * 多个音源之间不会互相污染；脚本运行时访问的 globalThis.lx.utils 是公共实现。
 *
 * r4 同步模型：当前模式 / 平台 / 关键词 / 选中的榜单或歌单 / 结果列表 / 页码 /
 * 滚动位置 / 音质 / 歌词展开状态，全部打包成一份快照 POST 到 /api/music/ui；
 * 设备端存 music_ui.json 并给 rev+1。所有控制端每秒轮询，rev 变了且不是
 * 自己改的就整体 apply（直接用快照里的列表渲染，不重复请求上游），
 * 于是电脑上打开的歌单，手机打开控制台就是同一张歌单。
 * 播放队列与播放状态本来就在设备端（/api/music/status），跨端天然一致。
 */
(function () {
  'use strict';
  const $ = id => document.getElementById(id);
  const esc = s => String(s == null ? '' : s).replace(/[&<>"]/g, c =>
    ({ '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;' }[c]));
  const PLAT = { all: '聚合', wy: '网易云', tx: 'QQ音乐', kg: '酷狗', kw: '酷我', mg: '咪咕', qs: '汽水' };
  // r22：搜索 / 榜单 / 歌单统一一页 50 条，列表下方用翻页代替"加载更多"，
  // 避免歌单几百首时一次渲染太多行（设备浏览器是单核 ARM，行数直接影响滚动流畅度）。
  const PAGE_SIZE = 50;

  let sources = [];
  let loaded = [];
  let results = [];
  let queue = [];
  let curIndex = -1;
  let curPlatform = 'all';
  let autoNextSeen = -1;
  let lastLyricKey = '';
  // r56：当前高亮的签名（歌 + 行号），同一句不重复写 class / 滚动，切歌首帧更稳。
  let lastHiKey = '';
  // 自定义音源上游连续失败时短路，避免每首歌都白等一轮网络超时。
  let sourceFailStreak = 0;
  // M21-r2：搜索 / 排行榜 / 歌单三种浏览方式共用同一个结果区与播放队列。
  let mode = 'search';
  let chartPlatforms = { board: [], playlist: [] };
  let boards = [], playlists = [], tags = [], platformDefs = [];
  let boardSource = 'wy', playlistSource = 'wy';
  let activeBoard = -1, activePlaylist = -1;
  let plTag = '', plSort = 'hot';
  let browsePage = 1, browseTotal = 0, browseLoader = null, moreBusy = false;
  // r22：搜索接口没有总数，用后端给的 has_more 决定「下一页」是否可点。
  let browseHasMore = false;
  let browseKind = 'none', browseRef = null; // r4：记录「加载更多」所需的上文，供其它端重建
  // M21-r3：收藏 key 集合、进度条拖动状态、列表总数。
  let favKeys = new Set();
  let libraryTotal = 0;
  let curDuration = 0, seeking = false, seekBusy = false;
  // M21-r4：设备端播放队列（来自 status，所有控制端看到的是同一份）与跨端同步状态。
  let playQueue = [], playIndex = -1, starting = false;
  // r17：点下一曲后本地先占住显示，避免解析/缓存期间还在显示上一首的时间。
  // 只有设备状态真的变成目标曲且 buffering=true 时才把显示权交回轮询。
  let pendingSwitch = false, pendingName = '', pendingSince = 0;
  // r56：正在切换的目标曲对象，用于缓存阶段优先复用已有歌词，避免面板先闪一下「音乐缓存中…」。
  let pendingSong = null;
  function lyricDomKey(song, count) { return songIdent(song || {}) + '|' + count; }
  function replaySwap(el) { if (!el) return; el.classList.remove('np-swap'); void el.offsetWidth; el.classList.add('np-swap'); }
  function replayLyricFade(el) { if (!el) return; el.classList.remove('np-fade'); void el.offsetWidth; el.classList.add('np-fade'); }
  function setTextSwap(el, text) {
    if (!el || el.textContent === text) return;
    el.textContent = text;
    replaySwap(el);
  }
  // r16：把「正在切歌」暴露给页面顶部的大卡（index.html）：设备还没切过去时，
  // 大卡不能继续标「正在播放」（喇叭里其实还是上一首）。
  function setPending(v) {
    pendingSwitch = !!v;
    window.__akuPendingSwitch = pendingSwitch;
    if (!pendingSwitch) pendingSong = null;
  }
  // M22-r13：队列里同名不同版本的歌很常见（《钟无艳》就有两条不同 id）。
  // 判断「设备是不是已经切到目标曲」必须看 id —— 只看歌名会让界面以为已经切好，
  // 提前退出「缓存中」，把上一版同名歌的歌词显示上去（看着歌词对，其实整首是错的）。
  let pendingIdent = '';
  function songIdent(s) {
    if (!s) return '';
    return s.id ? ('id:' + s.id) : ('nm:' + (s.name || ''));
  }
  // r19：设备真实缓存状态；队列里当前曲在缓存期间显示「缓存中」而不是「正在播放」。
  let statusBuffering = false;
  // r26：设备上报的缓存下载百分比（0~100，0 表示进度未知）。
  let statusCachePct = 0;
  // r22：设备当前是否真的在播。停止后「暂停/继续」按钮要变成"从头重播"。
  let statusPlaying = false;
  // r40：停止闸门。点停止时自增 stopEpoch，并记下时刻；
  // 所有「取链 → 推播放」的异步流程在 await 之后都要比对它。
  // 否则：点下一首/自动续播正在取链（1~3 秒），期间用户点了停止，
  // 取链完成仍会把歌推回设备——现场表现就是"停了又自己响"。
  let stopEpoch = 0, lastStopAt = 0;
  // r22：上一次轮询看到的队列下标，用来发现"设备端自己衔接了下一首"。
  let lastAutoIndex = -1;
  const CLIENT = (function () {
    let id = '';
    try { id = sessionStorage.getItem('akuMusicClient') || ''; } catch (e) { }
    if (!id) {
      id = 'c' + Date.now().toString(36) + Math.random().toString(36).slice(2, 8);
      try { sessionStorage.setItem('akuMusicClient', id); } catch (e) { }
    }
    return id;
  })();
  let uiRev = 0, libRev = -1, applying = false, saveTimer = null, saveSeq = 0;
  // r38：音乐页没打开时不轮询、也不下载音源脚本（首屏能省下 20 个脚本请求）。
  let musicLoaded = false, musicActive = false, lastBgSync = 0;
  const musicTabOn = () => { const p = document.getElementById('tab-music'); return !!p && p.classList.contains('on'); };
  let lastSaved = '', ignoreScrollUntil = 0;

  function resultTitle(t) { const el = $('musResultTitle'); if (el) el.textContent = t; }
  function moreVisible(on) { const el = $('musMoreBtn'); if (el) el.style.display = on ? '' : 'none'; }
  // r22：结果区分页控件。榜单 / 歌单有 total 直接算页数；搜索接口没有总数，
  // 用"这一页是否满 50 条"判断还有没有下一页。
  function pagerVisibleKind() {
    return browseKind === 'search' || browseKind === 'board' || browseKind === 'playlist';
  }
  function pagerTotalPages() {
    if (!browseTotal || browseTotal <= 0) return 0;
    return Math.max(1, Math.ceil(browseTotal / PAGE_SIZE));
  }
  function pagerHasNext() {
    const tp = pagerTotalPages();
    if (tp) return browsePage < tp;
    if (browseKind === 'search') return browseHasMore;
    return results.length >= PAGE_SIZE;
  }
  function renderPager() {
    const box = $('musPager');
    if (!box) return;
    // 旧页面（浏览器缓存）可能没有翻页控件：直接跳过，避免抛错打断渲染。
    if (!$('musPageInfo') || !$('musPagePrev') || !$('musPageNext')) return;
    const show = pagerVisibleKind();
    box.style.display = show ? 'flex' : 'none';
    if (!show) return;
    const tp = pagerTotalPages();
    $('musPageInfo').textContent = tp
      ? ('第 ' + browsePage + ' / ' + tp + ' 页 · 共 ' + browseTotal + ' 首')
      : ('第 ' + browsePage + ' 页');
    $('musPagePrev').disabled = browsePage <= 1 || moreBusy;
    $('musPageNext').disabled = !pagerHasNext() || moreBusy;
  }
  // 翻页是"替换当前页"而不是追加：歌单几百首时列表始终只有 50 行。
  async function goPage(delta) {
    if (!browseLoader || moreBusy) return;
    const want = browsePage + delta;
    if (want < 1) return;
    moreBusy = true;
    renderPager();
    try {
      await browseLoader(want);
      const box = $('musResults');
      if (box) box.scrollTop = 0;
    } finally { moreBusy = false; renderPager(); }
  }
  function currentList() { return mode === 'queue' ? playQueue : results; }
  // 与 Go 端 itemKey 保持一致：平台 + 歌曲 ID（无 ID 时用歌名|歌手兜底）。
  function songKey(s) {
    const src = String(s.source || 'unknown').toLowerCase().trim();
    const id = String(s.id || '').trim() ||
      (String(s.name || '').trim() + '|' + String(s.singer || '').trim());
    return src + ':' + id;
  }

  function msg(t) { const el = $('musMsg'); if (el) el.textContent = t || ''; }
  function mmss(s) {
    s = Math.max(0, Math.floor(s || 0));
    return String(Math.floor(s / 60)).padStart(2, '0') + ':' + String(s % 60).padStart(2, '0');
  }
  /* ---------------- M22-r15：本地播放时钟 ----------------
     设备端 /api/music/status 的 elapsed 是唯一权威时间（屏幕渲染也用同一份）。
     但一条状态最多 1 秒一条（WS）或 3 秒一条（HTTP 兜底），直接照着画进度条就是
     「一秒一跳 / 三秒一跳」，和屏幕上 10fps 走字的时间看着不同步。
     这里把每份快照当锚点，用本地单调时钟插值成 5Hz 连续进度；seek 后先在本地
     落位，并在 2.5 秒内挡住「跳转前」的迟到快照，避免滑块被旧时间拽回去。 */
  let clockPos = 0, clockDur = 0, clockAt = 0;
  let clockPlaying = false, clockPaused = false, clockBuffering = false;
  let seekHoldAt = 0, seekHoldPos = 0;
  let seekDragging = false;

  // r16：点歌瞬间必须把本地时钟清干净。否则「歌名已经换成新歌、时间还按上一首
  // 往前插值」——用户看到的就是切歌时数字乱跳（03:08 → 03:15 再突然归零）。
  function clockReset() {
    clockPos = 0; clockDur = 0; clockAt = Date.now();
    clockPlaying = false; clockPaused = false; clockBuffering = false;
  }

  function clockSync(s) {
    clockPos = Number(s.elapsed) || 0;
    clockDur = Number(s.duration) || 0;
    clockAt = Date.now();
    clockPlaying = !!s.playing;
    clockPaused = !!s.paused;
    clockBuffering = !!s.buffering;
  }
  // 暂停 / 缓冲 / 停止时时间冻结；播放中按本地时钟往前插值，封顶曲长。
  function clockNow() {
    if (!clockPlaying || clockPaused || clockBuffering) return clockPos;
    const d = clockPos + (Date.now() - clockAt) / 1000;
    return clockDur > 0 ? Math.min(d, clockDur) : d;
  }
  function renderClock() {
    // r16：切歌请求已发出、设备还没确认（pendingSwitch）时一律不刷时间。
    // 这段时间显示的是 renderPendingSwitch 摆好的 00:00 / --:--，任何插值都会
    // 把上一首的时间继续往外推，看起来就是「切歌时进度乱跳」。
    if (seeking || seekDragging || pendingSwitch) return;
    const dur = curDuration || clockDur;
    const pos = clockNow();
    $('musElapsed').textContent = mmss(pos);
    if (!dur) return;
    const ratio = Math.max(0, Math.min(1, pos / dur));
    $('musProgress').style.width = (ratio * 100).toFixed(2) + '%';
    const v = String(Math.min(1000, Math.round(ratio * 1000)));
    if ($('musSeek').value !== v) $('musSeek').value = v;
  }

  async function api(path, body) {
    const opt = body === undefined ? {} : {
      method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify(body)
    };
    const r = await fetch(path, opt);
    if (!r.ok) throw new Error('HTTP ' + r.status);
    return r.json();
  }
  function withTimeout(p, ms, label) {
    return Promise.race([
      Promise.resolve(p),
      new Promise((_, rej) => setTimeout(() => rej(new Error(label + '超时')), ms))
    ]);
  }

  /* ---------------- globalThis.lx 宿主 ---------------- */
  const EVENT_NAMES = { inited: 'inited', request: 'request', updateAlert: 'updateAlert' };
  const textEnc = new TextEncoder(), textDec = new TextDecoder('utf-8');
  const HEX = '0123456789abcdef';
  const bytesToHex = u => { let s = ''; for (let i = 0; i < u.length; i++) s += HEX[u[i] >> 4] + HEX[u[i] & 15]; return s; };
  const hexToBytes = s => { s = String(s); const u = new Uint8Array(Math.ceil(s.length / 2)); for (let i = 0; i < u.length; i++) u[i] = parseInt(s.substr(i * 2, 2), 16) || 0; return u; };
  const bufferUtils = {
    from(str, encoding) {
      if (encoding === 'hex') return hexToBytes(str);
      if (encoding === 'base64') {
        const bin = atob(String(str)), u = new Uint8Array(bin.length);
        for (let i = 0; i < bin.length; i++) u[i] = bin.charCodeAt(i);
        return u;
      }
      return textEnc.encode(String(str));
    },
    bufToString(buf, encoding) {
      let u = buf;
      if (!(u instanceof Uint8Array)) u = new Uint8Array(buf || []);
      if (encoding === 'hex') return bytesToHex(u);
      if (encoding === 'base64') {
        let s = '';
        for (let i = 0; i < u.length; i++) s += String.fromCharCode(u[i]);
        return btoa(s);
      }
      return textDec.decode(u);
    }
  };

  /* ---- 精简加密：MD5 + AES-ECB/CBC，供墨澜/星澜等音源做 EAPI 签名 ---- */
  // 纯同步实现（Web Crypto 是异步的，LX 音源按同步调用），无外部依赖。
  function md5Hex(msg) {
    const utf8 = textEnc.encode(String(msg));
    const ml = utf8.length * 8;
    const withPad = new Uint8Array((((ml + 64) >>> 9) + 1) * 16 * 4);
    withPad.set(utf8);
    withPad[utf8.length] = 0x80;
    const dv = new DataView(withPad.buffer);
    dv.setUint32(withPad.length - 8, ml >>> 0, true);
    dv.setUint32(withPad.length - 4, Math.floor(ml / 0x100000000), true);
    let a0 = 0x67452301, b0 = 0xefcdab89, c0 = 0x98badcfe, d0 = 0x10325476;
    const S = [7,12,17,22, 7,12,17,22, 7,12,17,22, 7,12,17,22,
               5,9,14,20, 5,9,14,20, 5,9,14,20, 5,9,14,20,
               4,11,16,23, 4,11,16,23, 4,11,16,23, 4,11,16,23,
               6,10,15,21, 6,10,15,21, 6,10,15,21, 6,10,15,21];
    const K = new Uint32Array(64);
    for (let i = 0; i < 64; i++) K[i] = Math.floor(Math.abs(Math.sin(i + 1)) * 4294967296) >>> 0;
    const rotl = (x, n) => (x << n) | (x >>> (32 - n));
    for (let off = 0; off < withPad.length; off += 64) {
      const M = new Uint32Array(16);
      for (let i = 0; i < 16; i++) M[i] = dv.getUint32(off + i * 4, true);
      let A = a0, B = b0, C = c0, D = d0;
      for (let i = 0; i < 64; i++) {
        let F, g;
        if (i < 16) { F = (B & C) | (~B & D); g = i; }
        else if (i < 32) { F = (D & B) | (~D & C); g = (5 * i + 1) % 16; }
        else if (i < 48) { F = B ^ C ^ D; g = (3 * i + 5) % 16; }
        else { F = C ^ (B | ~D); g = (7 * i) % 16; }
        F = (F + A + K[i] + M[g]) >>> 0;
        A = D; D = C; C = B; B = (B + rotl(F, S[i])) >>> 0;
      }
      a0 = (a0 + A) >>> 0; b0 = (b0 + B) >>> 0; c0 = (c0 + C) >>> 0; d0 = (d0 + D) >>> 0;
    }
    const out = new Uint8Array(16), odv = new DataView(out.buffer);
    odv.setUint32(0, a0, true); odv.setUint32(4, b0, true);
    odv.setUint32(8, c0, true); odv.setUint32(12, d0, true);
    return bytesToHex(out);
  }

  const AES_S = (() => {
    const s = [
      0x63,0x7c,0x77,0x7b,0xf2,0x6b,0x6f,0xc5,0x30,0x01,0x67,0x2b,0xfe,0xd7,0xab,0x76,
      0xca,0x82,0xc9,0x7d,0xfa,0x59,0x47,0xf0,0xad,0xd4,0xa2,0xaf,0x9c,0xa4,0x72,0xc0,
      0xb7,0xfd,0x93,0x26,0x36,0x3f,0xf7,0xcc,0x34,0xa5,0xe5,0xf1,0x71,0xd8,0x31,0x15,
      0x04,0xc7,0x23,0xc3,0x18,0x96,0x05,0x9a,0x07,0x12,0x80,0xe2,0xeb,0x27,0xb2,0x75,
      0x09,0x83,0x2c,0x1a,0x1b,0x6e,0x5a,0xa0,0x52,0x3b,0xd6,0xb3,0x29,0xe3,0x2f,0x84,
      0x53,0xd1,0x00,0xed,0x20,0xfc,0xb1,0x5b,0x6a,0xcb,0xbe,0x39,0x4a,0x4c,0x58,0xcf,
      0xd0,0xef,0xaa,0xfb,0x43,0x4d,0x33,0x85,0x45,0xf9,0x02,0x7f,0x50,0x3c,0x9f,0xa8,
      0x51,0xa3,0x40,0x8f,0x92,0x9d,0x38,0xf5,0xbc,0xb6,0xda,0x21,0x10,0xff,0xf3,0xd2,
      0xcd,0x0c,0x13,0xec,0x5f,0x97,0x44,0x17,0xc4,0xa7,0x7e,0x3d,0x64,0x5d,0x19,0x73,
      0x60,0x81,0x4f,0xdc,0x22,0x2a,0x90,0x88,0x46,0xee,0xb8,0x14,0xde,0x5e,0x0b,0xdb,
      0xe0,0x32,0x3a,0x0a,0x49,0x06,0x24,0x5c,0xc2,0xd3,0xac,0x62,0x91,0x95,0xe4,0x79,
      0xe7,0xc8,0x37,0x6d,0x8d,0xd5,0x4e,0xa9,0x6c,0x56,0xf4,0xea,0x65,0x7a,0xae,0x08,
      0xba,0x78,0x25,0x2e,0x1c,0xa6,0xb4,0xc6,0xe8,0xdd,0x74,0x1f,0x4b,0xbd,0x8b,0x8a,
      0x70,0x3e,0xb5,0x66,0x48,0x03,0xf6,0x0e,0x61,0x35,0x57,0xb9,0x86,0xc1,0x1d,0x9e,
      0xe1,0xf8,0x98,0x11,0x69,0xd9,0x8e,0x94,0x9b,0x1e,0x87,0xe9,0xce,0x55,0x28,0xdf,
      0x8c,0xa1,0x89,0x0d,0xbf,0xe6,0x42,0x68,0x41,0x99,0x2d,0x0f,0xb0,0x54,0xbb,0x16];
    return new Uint8Array(s);
  })();
  function aesEncrypt(data, mode, key, iv) {
    // mode: 'aes-128-ecb' / 'aes-128-cbc'（也兼容传 'ecb'/'cbc'）
    const m = String(mode || 'aes-128-cbc').toLowerCase();
    const cbc = m.indexOf('cbc') >= 0;
    const keyBytes = typeof key === 'string' ? (m.indexOf('128') >= 0 ? textEnc.encode(key).slice(0, 16) : hexToBytes(key)) : new Uint8Array(key);
    let ivBytes;
    if (cbc) ivBytes = typeof iv === 'string' ? (iv ? textEnc.encode(iv).slice(0, 16) : new Uint8Array(16)) : new Uint8Array(iv || 16);
    const Nk = keyBytes.length / 4, Nr = Nk + 6;
    // 密钥扩展
    const rcon = [0x01,0x02,0x04,0x08,0x10,0x20,0x40,0x80,0x1b,0x36,0x6c,0xd8,0xab,0x4d];
    const w = [];
    for (let i = 0; i < Nk; i++) w.push([keyBytes[4*i],keyBytes[4*i+1],keyBytes[4*i+2],keyBytes[4*i+3]]);
    for (let i = Nk; i < 4*(Nr+1); i++) {
      let t = w[i-1].slice();
      if (i % Nk === 0) {
        t = [AES_S[t[1]],AES_S[t[2]],AES_S[t[3]],AES_S[t[0]]];
        t[0] ^= rcon[i/Nk-1];
      } else if (Nk > 6 && i % Nk === 4) t = t.map(x => AES_S[x]);
      w.push(w[i-Nk].map((x,j) => x ^ t[j]));
    }
    const roundKeys = [];
    for (let r = 0; r <= Nr; r++) { const rk = new Uint8Array(16); for (let c = 0; c < 4; c++) for (let b = 0; b < 4; b++) rk[4*c+b] = w[4*r+c][b]; roundKeys.push(rk); }
    const xtime = x => ((x << 1) ^ ((x & 0x80) ? 0x1b : 0)) & 0xff;
    const mul = (a,b) => { let r=0; while(b){ if(b&1) r^=a; a=xtime(a); b>>=1; } return r; };
    const encryptBlock = block => {
      let s = block.slice();
      const addRK = rk => { for (let i=0;i<16;i++) s[i]^=rk[i]; };
      addRK(roundKeys[0]);
      for (let r=1;r<=Nr;r++){
        for (let i=0;i<16;i++) s[i]=AES_S[s[i]];
        const t=s.slice();
        for (let row=0;row<4;row++) for (let col=0;col<4;col++) s[4*col+row]=t[4*((col+row)%4)+row];
        if (r<Nr) for (let col=0;col<4;col++){
          const a=[s[4*col],s[4*col+1],s[4*col+2],s[4*col+3]];
          const x=a[0]^a[1]^a[2]^a[3];
          s[4*col]  = a[0]^x^xtime(a[0]^a[1]);
          s[4*col+1]= a[1]^x^xtime(a[1]^a[2]);
          s[4*col+2]= a[2]^x^xtime(a[2]^a[3]);
          s[4*col+3]= a[3]^x^xtime(a[3]^a[0]);
        }
        addRK(roundKeys[r]);
      }
      return s;
    };
    const input = typeof data === 'string' ? textEnc.encode(data) : new Uint8Array(data);
    const out = new Uint8Array(Math.ceil(input.length/16)*16);
    let prev = ivBytes ? ivBytes.slice() : new Uint8Array(16);
    for (let off=0; off<input.length; off+=16){
      const blk=new Uint8Array(16); blk.set(input.slice(off,off+16));
      if (cbc) for(let i=0;i<16;i++) blk[i]^=prev[i];
      const enc=encryptBlock(blk);
      out.set(enc,off);
      if (cbc) prev=enc;
    }
    return out.buffer;
  }
  const cryptoUtils = { md5: md5Hex, aesEncrypt, md5Hex };

  const publicLX = {
    EVENT_NAMES, version: '2.7.0', env: 'web',
    utils: { buffer: bufferUtils, crypto: cryptoUtils }
  };
  globalThis.lx = publicLX;

  // 音源脚本的 request 走 Go 代理：解决跨域，也统一超时与响应大小限制。
  function lxRequest(url, options, cb) {
    const o = options || {};
    const payload = { url: String(url), method: o.method || 'GET', headers: o.headers || {} };
    if (o.timeout) payload.timeout_ms = o.timeout;
    if (o.body != null) {
      if (typeof o.body === 'string') payload.body = o.body;
      else if (o.body instanceof ArrayBuffer || ArrayBuffer.isView(o.body)) {
        const u = o.body instanceof Uint8Array ? o.body : new Uint8Array(o.body.buffer || o.body);
        payload.body = bufferUtils.bufToString(u, 'base64');
        payload.body_base64 = true;
      } else payload.body = JSON.stringify(o.body);
    }
    fetch('/api/music/fetch', {
      method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify(payload)
    }).then(r => r.json()).then(d => {
      if (!d.ok) { cb(new Error(d.error || '代理请求失败'), null); return; }
      let body = d.body || '';
      if (d.body_base64) { try { body = bufferUtils.from(d.body, 'base64'); } catch (e) { } }
      // M22-r25：resp.body 要按 LX 的口径给「解析后的对象」——星海、独家音源 v8 都是
      // 直接读 resp.body.code / resp.body.data。之前一律给字符串，它们拿到 undefined
      // 就报「unknow error」（独家音源 v8 现场）；第三个参数仍给原始文本，留给
      // 自己 JSON.parse(body) 的老脚本。
      let respBody = body;
      if (!d.body_base64 && typeof body === 'string') {
        const t = body.trim();
        if (t && (t[0] === '{' || t[0] === '[')) { try { respBody = JSON.parse(t); } catch (e) { } }
      }
      const resp = { statusCode: d.status, headers: d.headers || {}, body: respBody };
      cb(null, resp, body);
    }).catch(e => cb(e, null));
    return function () { /* LX 协议要求返回 cancel 函数，代理暂不支持中途取消 */ };
  }

  function makeHost(entry, code) {
    let requestHandler = null;
    // M22-r25：currentScriptInfo 必须填真值。混淆过的音源（如独家音源 v8）会拿
    // rawScript 算完整性签名发给服务端，空串会被判成「脚本被改过」而拒绝出链；
    // version 也会被脚本直接读，缺失就是 TypeError。
    const info = {
      name: entry.name, version: entry.version || '', author: entry.author || '',
      homepage: entry.homepage || '', description: entry.description || '',
      rawScript: String(code || '')
    };
    const host = Object.assign({}, publicLX, {
      currentScriptInfo: info,
      on(evt, handler) { if (evt === EVENT_NAMES.request) requestHandler = handler; },
      send(evt, data) {
        if (evt === EVENT_NAMES.inited) entry.meta = data || {};
        else if (evt === EVENT_NAMES.updateAlert && data && data.log) {
          msg('音源提示：' + String(data.log).slice(0, 120));
        }
      },
      request: lxRequest
    });
    return { host, info, getHandler: () => requestHandler };
  }

  async function loadScripts(list) {
    loaded = [];
    for (const src of list) {
      if (!src.enabled) continue;
      const entry = {
        id: src.id, name: src.name, meta: null, handler: null,
        version: src.version, author: src.author, homepage: src.homepage, description: src.description
      };
      try {
        const resp = await fetch('/api/music/script?id=' + encodeURIComponent(src.id));
        if (!resp.ok) throw new Error('脚本下载失败 HTTP ' + resp.status);
        const code = await resp.text();
        const built = makeHost(entry, code);
        globalThis.lx = built.host;
        try {
          (new Function(code))();
          entry.handler = built.getHandler();
          // 部分音源在异步 IIFE / await 之后才调 lx.send(INITED)，宿主不能执行完就
          // 把 lx 换回 publicLX——那样脚本里拿到的 lx 没有 send/request，现场就是
          // 「初始化失败: globalThis.lx.send is not a function」，整个音源等于没加载。
          // 这里等它发 inited（最多 1.5 秒）再把全局宿主还原。
          // 等 inited 与取链接口都到位：有的音源先 await 远程配置再 lx.on(REQUEST)
          //（独家音源 v8），同步执行完那一刻 handler 还是 null，最多等 3 秒。
          for (let i = 0; i < 60 && !(entry.meta && built.getHandler()); i++) await new Promise(r => setTimeout(r, 50));
          // M22-r25：有的音源是先 await 一次远程配置、再 lx.on(REQUEST) 的（独家音源
          // v8 就是），同步执行完那一刻 handler 还是 null。等完 inited 必须重取一次，
          // 否则会被判成「未注册取链接口，已跳过」。
          entry.handler = built.getHandler() || entry.handler;
        } finally {
          // 还原时保留 currentScriptInfo / request：有的音源把 lx 挂在全局，
          // 取链阶段才去拿 lx.request，裸 publicLX 会让它「request is not a function」。
          globalThis.lx = Object.assign({}, publicLX, {
            currentScriptInfo: built.info, request: lxRequest, send: built.host.send
          });
        }
        // r41：没注册取链接口的脚本（初始化失败 / 只做歌词）不进候选池，
        // 否则每次取链都要先空跑一遍，白等预算。
        if (entry.handler) loaded.push(entry);
        else msg('音源「' + src.name + '」未注册取链接口，已跳过');
      } catch (e) {
        msg('音源「' + src.name + '」加载失败：' + e.message);
      }
    }
    const hint = $('musSourceHint');
    if (hint) hint.textContent = loaded.length ? (loaded.length + ' 个音源已就绪') : '未启用音源';
  }

  /* ---------------- 取链 / 歌词（M21-r10：并发抢跑 + 码率择优 + 预解析） ---------------- */
  function buildMusicInfo(song) {
    return {
      id: song.id || '', songmid: song.songmid || song.id || '',
      // 音源脚本用 hash ?? songmid ?? id 取 ID：hash 必须留 undefined，
      // 填 '' 会被 ?? 直接选中，导致「缺少 songId」。
      hash: song.hash || undefined, name: song.name || '', singer: song.singer || '',
      albumName: song.album || '', album: song.album || '',
      albumId: song.album_id || '', interval: song.duration || 0,
      source: song.source, _types: {}
    };
  }

  function pickQuality(entry, source, want) {
    const s = entry.meta && entry.meta.sources && entry.meta.sources[source];
    if (!s) return null;
    const qs = s.qualitys || ['128k', '320k'];
    if (qs.indexOf(want) >= 0) return want;
    for (const q of ['master', 'atmos_plus', 'atmos', 'hires', 'flac', '320k', '192k', '128k']) {
      if (qs.indexOf(q) >= 0) return q;
    }
    return qs[0] || '128k';
  }

  // r17：把「请求档位」展开成逐级下降的尝试链。
  // 现场问题：用户选 FLAC / Hi-Res，但某个音源里这首歌只有 320k —— 旧逻辑
  // pickQuality 只在开头挑一个档位，脚本回空就整条音源作废；十个音源里
  // 只要都没有无损，这首歌就「不能播放」。现在同一音源内按档位从高到低试，
  // 拿到哪档用哪档，绝不因为「没有更高音质」而放弃能放的那一档。
  function qualityLadder(entry, source, want) {
    const s = entry.meta && entry.meta.sources && entry.meta.sources[source];
    if (!s) return null;
    const qs = (s.qualitys && s.qualitys.length) ? s.qualitys.slice() : ['128k', '320k'];
    const wantRank = qualityRank(want);
    // 只要不高于请求档位的（= 降级），从高到低。
    const lower = qs.filter(q => qualityRank(q) <= wantRank)
      .sort((a, b) => qualityRank(b) - qualityRank(a));
    if (lower.length) return lower;
    // 整个源都没有更低档位（比如只给 FLAC）：退回最低的可用档，总比没声音强。
    return qs.sort((a, b) => qualityRank(a) - qualityRank(b));
  }

  // 档位排序（高 → 低），与 Go 的 qualityOrder / LX Music 的 QUALITY_RANK 同序。
  // 数值只用于比较大小，越大越高。
  const QUALITY_RANK = {
    master: 8, atmos_plus: 7, atmos: 6, hires: 5, flac: 4,
    spatial: 7, sky: 6, lossless: 4, sq: 4, dsd: 8,
    '320k': 3, '192k': 2, '128k': 1
  };
  const QUALITY_LABEL = {
    master: '母带', atmos_plus: '全景声+', atmos: '全景声', hires: 'Hi-Res',
    flac: '无损', '320k': '320k', '192k': '192k', '128k': '128k'
  };
  function qualityLabel(q) { return QUALITY_LABEL[q] || q || ''; }
  // r58：按用户所选档位原样取链，不封顶。母带（192kHz/24bit）/ 全景声 /
  // Hi-Res / 无损都按实际解析到的最高档播放；只有在音源本身没有该档位时
  // 才由 qualityLadder 逐级降档到 320k / 128k。高采样率母带的播放稳定性
  // 由播放器侧解决（akuplayer：48k 固定输出、nice -10、800ms ALSA 缓冲）。
  function qualityRank(q) {
    if (QUALITY_RANK[q] != null) return QUALITY_RANK[q];
    const s = String(q || '').toLowerCase();
    if (/master|jymaster|dsd/.test(s)) return 8;
    if (/atmos_?plus|spatial/.test(s)) return 7;
    if (/atmos|sky/.test(s)) return 6;
    if (/hires|hi-?res/.test(s)) return 5;
    if (/flac|lossless/.test(s)) return 4;
    if (/320/.test(s)) return 3;
    if (/192/.test(s)) return 2;
    if (/128/.test(s)) return 1;
    return 0;
  }

  // r12：Go 端歌词兜底会按歌名+歌手跨源搜网易同名（聚合接口只支持 netease），
  // 因此必须把 name/singer 一起传过去；并对返回内容做 LRC 时间戳校验，
  // 防止上游 503 HTML / "source not supported" JSON 被当成歌词显示。
  function looksLikeLRC(text) {
    return typeof text === 'string' && /\[\d{1,3}:\d{1,2}(?:[.:]\d{1,3})?\]/.test(text);
  }
  async function fallbackLyric(song) {
    try {
      const d = await api('/api/music/lyric?source=' + encodeURIComponent(song.source || '') +
        '&id=' + encodeURIComponent(song.id || '') +
        '&name=' + encodeURIComponent(song.name || '') +
        '&singer=' + encodeURIComponent(song.singer || '') +
        // r44：把曲长一起传过去，Go 端跨源找词时用它排除同名不同版本
        // （翻唱 / Live / DJ 版时间轴天然对不上），少一次「整首歌词张冠李戴」。
        '&duration=' + encodeURIComponent(song.duration || 0));
      if (!d.ok || !looksLikeLRC(d.lyric)) return { text: '', matched: '' };
      return { text: d.lyric, matched: d.matched || '' };
    } catch (e) { return { text: '', matched: '' }; }
  }

  /* ---- M22-r13：歌词提前取 + 本地缓存 ----
     现象：音乐已经出声了，右侧歌词还要再空一会儿。不是接口慢（设备上实测 60~400ms、
     7KB），而是它在链路里排最后：取链 → 验活 → 起播 → 音源 lyric（最长 6s 超时）→
     才轮到 Go 兜底。现在点歌的瞬间就和取链并行去问歌词（Go 侧另有 6 小时缓存，
     命中是毫秒级），拿到先存浏览器本地，起播一成功立刻推给设备；同一首歌再放
     （含上一首 / 下一首转回来）直接命中，不再花任何网络时间。 */
  const LYRIC_MEMO_KEY = 'aku.lyric.v1';
  const LYRIC_MEMO_MAX = 40;
  let lyricMemo = (() => {
    try { return JSON.parse(localStorage.getItem(LYRIC_MEMO_KEY) || '{}') || {}; } catch (e) { return {}; }
  })();
  let lyricMemoDirty = false, lyricMemoTimer = 0;
  function saveLyricMemo() {
    if (!lyricMemoDirty) return;
    lyricMemoDirty = false;
    try {
      // 只留最近 40 首：再多会让 localStorage 涨到几 MB，单核设备写一次就卡一下。
      const keys = Object.keys(lyricMemo);
      if (keys.length > LYRIC_MEMO_MAX) {
        keys.sort((a, b) => (lyricMemo[a].at || 0) - (lyricMemo[b].at || 0));
        keys.slice(0, keys.length - LYRIC_MEMO_MAX).forEach(k => { delete lyricMemo[k]; });
      }
      localStorage.setItem(LYRIC_MEMO_KEY, JSON.stringify(lyricMemo));
    } catch (e) { }
  }
  function lyricMemoKey(song) {
    return (song.source || '') + '|' + (song.id || song.songmid || song.name || '');
  }
  function lyricFromMemo(song) {
    const e = lyricMemo[lyricMemoKey(song)];
    return (e && looksLikeLRC(e.t)) ? e.t : '';
  }
  // r44：跨源匹配到的歌词会在 memo 里留一条来源歌名（「琵琶曲 - 凌芮花」）。
  // 界面上把它标出来——用户一眼就能看出「这词不是这首歌的」，不用再猜。
  function lyricSourceOf(song) {
    const e = lyricMemo[lyricMemoKey(song || {})];
    return (e && e.m) ? e.m : '';
  }
  function lyricToMemo(song, text, matched) {
    if (!looksLikeLRC(text)) return;
    const k = lyricMemoKey(song);
    const m = matched || '';
    if (lyricMemo[k] && lyricMemo[k].t === text && (lyricMemo[k].m || '') === m) return;
    lyricMemo[k] = { t: text, at: Date.now(), lines: null, m };
    lyricMemoDirty = true;
    clearTimeout(lyricMemoTimer);
    lyricMemoTimer = setTimeout(saveLyricMemo, 1200); // 合并写入，别在切歌瞬间卡一下
  }
  // 提前取词：本地有就直接用，否则问 Go（服务端也有缓存，自己还有 6s 预算）。
  // 前端再加一道 6.5s 超时：上游彻底卡住时不要让这条 Promise 挂着，否则后面的
  // 起播、meta 推送都要等它 —— 宁可这次当没歌词，也不要拖住播放。
  // r44：超时从 4.2s 放到 6.5s，和 Go 侧 6s 预算对齐，否则服务端还在跑
  // （跨源找词常常 3~5s），前端已经放弃，白丢一份正确的歌词。
  function earlyLyricFor(song) {
    const hit = lyricFromMemo(song);
    if (hit) return Promise.resolve(hit);
    const req = fallbackLyric(song).then(r => {
      if (r.text) lyricToMemo(song, r.text, r.matched);
      return r.text || '';
    }).catch(() => '');
    return Promise.race([req, new Promise(r => setTimeout(() => r(''), 6500))]);
  }
  // 把歌词推给设备：屏幕渲染循环下一帧就能高亮，本页歌词面板随即刷新。
  // 后端按 id+source 校验当前曲，切歌后迟到的推送会被安全丢弃。
  let pushedLyric = { key: '', text: '' };
  async function pushLyricToDevice(song, lyric) {
    if (!lyric || !looksLikeLRC(lyric)) return false;
    const key = lyricMemoKey(song);
    if (pushedLyric.key === key && pushedLyric.text === lyric) return false;
    try {
      const d = await api('/api/music/meta', { id: song.id || '', source: song.source || '', lyric, pic: '' });
      if (d && d.ok) {
        pushedLyric = { key, text: lyric };
        if (d.lines > 0) updatePrefetchHint('歌词已就位 · ' + d.lines + ' 行');
        return true;
      }
    } catch (e) { }
    return false;
  }

  // Go 内置兜底：自定义音源的令牌/上游服务挂掉时（星海音源曾出现 502），
  // 由 Go 直连公开聚合接口取链 + 取歌词，保证设备仍能出声。
  async function builtinResolve(song, want) {
    const q = new URLSearchParams({
      source: song.source || '', id: song.id || '', quality: want,
      name: song.name || '', singer: song.singer || '',
      // r16：带上时长，服务端才能识别「试听片段」（酷我 VIP 曲目只回 180KB）
      duration: String(song.duration || 0)
    });
    const d = await api('/api/music/resolve?' + q.toString());
    if (!d.ok || !/^https?:\/\//i.test(d.url || '')) {
      throw new Error(d.error || '内置兜底未返回播放链接');
    }
    const gotQ = d.quality || want;
    return Object.assign({}, song, {
      url: String(d.url).trim(), lyric: d.lyric || '', pic: song.pic || '',
      // r17：服务端也是逐级降档取链，用它实际命中的档位（可能低于所选）。
      quality: gotQ,
      fallback: (d.matched
        ? '内置兜底 · 网易同名《' + d.matched + '》'
        : '内置兜底 · 网易直连') + (gotQ !== want ? ' · 已降到 ' + qualityLabel(gotQ) : '')
    });
  }

  // r11 可用性校验：调 Go 探测候选 URL 的真实音频头（读前 128KB 解析帧头）。
  // 音源经常返回「格式合法但已失效」的链接（如 music.nxinxz.com 返回 403「未授权客户端」、
  // JSON 错误体），旧逻辑只验 ^https?:// 就抢跑成功，设备端直接 gst-play Forbidden，
  // 内置兜底根本没机会接管。probe 的 ok=false 天然过滤这类坏链，是防止整体不能播放的关键。
  async function probeCandidates(urls) {
    if (!urls || !urls.length) return [];
    try {
      // r15：6.5s→4s。探测是并发 Range 读前 128KB，正常 1-2s 返回；4s 已是宽松上限。
      const d = await withTimeout(api('/api/music/probe', { urls }), 4000, '码率探测');
      return (d && d.list) || [];
    } catch (e) { return []; } // 探测接口异常：保守起见不当作可用
  }

  // 单个探测结果的音质分：无损 > 位深/采样率 > 码率；坏链 -1。
  function probeScore(it) {
    if (!it || !it.ok) return -1;
    if (it.lossless) return 10000000 + (it.bits || 0) * 10000 + (it.sample_rate || 0) / 1000;
    if (it.bitrate > 0) return it.bitrate * 100 + (it.sample_rate || 0) / 1000;
    return 1000; // m4a/aac 能识别但拿不到码率
  }

  // 单音源取链：必须 musicUrl → lyric → pic 串行。
  // 星海音源把歌词/封面缓存在取链阶段，提前并行取会拿空 —— 并发抢跑已经覆盖速度，
  // 这里以正确性为先，只对胜出的音源补齐歌词/封面（见 raceResolve 的 finalize）。
  function callSource(entry, song, q, timeoutMs) {
    const info = buildMusicInfo(song);
    return withTimeout(
      Promise.resolve(entry.handler({ action: 'musicUrl', source: song.source, info: { type: q, musicInfo: info } })),
      timeoutMs || 12000, '取链').then(url => {
        if (typeof url !== 'string' || !/^https?:\/\//i.test(url.trim())) return null;
        return { url: url.trim(), entry, info, q, rank: qualityRank(q), name: entry.name };
      }).catch(() => null);
  }

  // r17：同一音源内按档位降级取链。
  // 只在「这一档确实没给链接」（回空 / 非 http）时才往下降；超时/异常直接收手 ——
  // 那是音源慢，不是没有这个档位，再降一档只会把切歌拖得更久。
  async function callSourceLadder(entry, song, want) {
    const steps = qualityLadder(entry, song.source, want);
    if (!steps || !steps.length) return null;
    const deadline = Date.now() + 9000;
    for (let i = 0; i < steps.length && i < 4; i++) {
      const left = deadline - Date.now();
      if (left < 1200) break;
      const r = await callSource(entry, song, steps[i], Math.min(12000, left));
      if (r) return r;
    }
    return null;
  }

  // M22-r13：给胜出候选补歌词 / 封面。
  // 原来两件事串行：歌词最长等 6s、失败再等 6s 封面，合计能拖到 12s；
  // 而且歌词是「音源先试 6s，才轮到 Go 兜底」。现在改成：
  //   · 歌词与封面各走各的，并行；
  //   · 歌词「音源 / Go 兜底」双路竞速，谁先给出合法 LRC 用谁 ——
  //     Go 直连网易通常几十~几百毫秒，实际几乎总是它先回来。
  function enrichParallel(winner, song) {
    const info = winner.info || buildMusicInfo(song);
    const lyricP = new Promise(resolve => {
      let settled = false, timer = 0;
      const finish = t => {
        if (settled) return;
        settled = true;
        clearTimeout(timer);
        resolve(t || '');
      };
      // 路一：音源自带的歌词（部分音源在取链阶段就把歌词缓存好了，能秒回）
      withTimeout(
        Promise.resolve(winner.entry.handler({ action: 'lyric', source: song.source, info: { musicInfo: info } })),
        6000, '歌词'
      ).then(lr => {
        const t = (lr && typeof lr === 'object') ? (lr.lyric || '') : (typeof lr === 'string' ? lr : '');
        if (looksLikeLRC(t)) finish(t); // 音源也可能回错误页，非法就继续等另一路
      }).catch(() => { });
      // 路二：Go 兜底（本地缓存命中 0ms / 直连网易 ~0.1s）
      earlyLyricFor(song).then(t => { if (t) finish(t); }).catch(() => { });
      // 两路都拿不到就放弃，别把 meta 推送无限期挂着
      timer = setTimeout(() => finish(''), 6500);
    });
    const picP = withTimeout(
      Promise.resolve(winner.entry.handler({ action: 'pic', source: song.source, info: { musicInfo: info } })),
      6000, '封面'
    ).then(pr => (typeof pr === 'string' && pr) ? pr : (winner.pic || '')).catch(() => (winner.pic || ''));
    return Promise.all([lyricP, picP]).then(([lyric, pic]) => ({ lyric, pic }));
  }

  // r15：胜出候选 → 后台补齐任务的关联（弱引用，out 被 GC 即自动清理）。
  // URL 到手立即返回给 startIndex 起播，歌词/封面随后在后台补完经 /api/music/meta 推设备。
  const metaTasks = new WeakMap();

  /* ---- r26：音源信誉（哪个音源历史上更靠谱）----
     以前只按「档位 + 真实码率」择优，两个音源同时给出 320k 就只能靠谁先返回。
     实际上有的音源经常给「格式合法但半路 403」的链接，有的长期稳定。这里把
     每个音源的取链/验活结果累计到 localStorage，作为同档位候选的第三个排序键。 */
  const SRCSTAT_KEY = 'aku.srcstat.v1';
  let srcStat = (() => {
    try { return JSON.parse(localStorage.getItem(SRCSTAT_KEY) || '{}') || {}; } catch (e) { return {}; }
  })();
  function saveSrcStat() {
    try { localStorage.setItem(SRCSTAT_KEY, JSON.stringify(srcStat)); } catch (e) { }
  }
  // 信誉分用贝叶斯平滑（先验 1 成 1 败）：只成功过一次的新音源
  // 不会直接压过长期稳定的老音源，也不会因为一次失败就被判死。
  function srcTrust(name) {
    const s = srcStat[name];
    if (!s) return 0.5;
    const ok = s.ok || 0, bad = s.fail || 0;
    return (ok + 1) / (ok + bad + 2);
  }
  function srcMark(name, good) {
    if (!name) return;
    const s = srcStat[name] || (srcStat[name] = { ok: 0, fail: 0, streak: 0 });
    if (good) { s.ok++; s.streak = 0; }
    else { s.fail++; s.streak = (s.streak || 0) + 1; }
    srcStat[name] = s;
    saveSrcStat();
    // r16：连败到阈值就把这个源摘掉（异步，不挡当前这次切歌）
    if (!good && s.streak >= AUTO_OFF_STREAK) {
      setTimeout(() => { autoDisableSource(name, '连续 ' + s.streak + ' 次取链失败'); }, 0);
    }
  }

  /* ---- r16：音源自动体检 / 自动停用 ----
     现场有十几个自定义音源，其中一部分早已失效：它们不报错，只是每次超时或回一个
     死链，把切歌拖到十几秒，最后还要靠内置兜底。这里按两条腿判定：
       1) 真实播放里的连续失败（srcMark）—— 用一次失败换一次判断，最快；
       2) 每 4 小时一轮冒烟体检 —— 只查「历史上失败多于成功」的源，全绿时零请求。
     连败到阈值就写回设备端（enabled=false），刷新后不再加载；但只剩一个源时不动手，
     否则整台机器会没声音。 */
  const AUTO_OFF_STREAK = 4;
  const AUDIT_KEY = 'aku.srcaudit.v1';
  const AUDIT_EVERY = 4 * 3600 * 1000;
  const autoOffBusy = {};

  function auditState() {
    try { return JSON.parse(localStorage.getItem(AUDIT_KEY) || '{}') || {}; } catch (e) { return {}; }
  }
  function saveAudit(o) {
    try { localStorage.setItem(AUDIT_KEY, JSON.stringify(o)); } catch (e) { }
  }

  async function autoDisableSource(name, why) {
    if (!name || autoOffBusy[name]) return;
    autoOffBusy[name] = true;
    try {
      if (loaded.length <= 1) return;                 // 最后一个源不动手
      const src = sources.find(x => x.name === name && x.enabled);
      if (!src) return;
      const d = await api('/api/music/sources/toggle', { id: src.id, enabled: false });
      if (d && d.ok === false) return;
      src.enabled = false;
      loaded = loaded.filter(e => e.name !== name);   // 立刻退出候选池
      srcStat[name] = Object.assign(srcStat[name] || {}, { disabled: why, disabledAt: Date.now() });
      saveSrcStat();
      renderSources();
      const hint = $('musSourceHint');
      if (hint) hint.textContent = loaded.length + ' 个音源已就绪';
      msg('音源「' + name + '」' + why + '，已自动停用；修好后可在音源管理里重新启用');
    } catch (e) {
      // 网络抖动 / 设备忙：这轮不算数，等下次体检
    } finally { autoOffBusy[name] = false; }
  }

  // 冒烟体检：用队列里当前这首当探针，逐个试取链（一次一个，别和播放抢带宽）。
  async function auditSources(force) {
    if (!loaded.length || loaded.length <= 1) return;
    const st = auditState();
    if (!force && Date.now() - (st.at || 0) < AUDIT_EVERY) return;
    if (document.hidden) return;   // 后台标签页不动手，等用户真的在看
    const probe = (queue && queue[0]) || (results && results[0]);
    if (!probe || !probe.name) return;
    st.at = Date.now();
    saveAudit(st);
    const suspects = loaded.filter(e => {
      const s = srcStat[e.name] || {};
      return (s.fail || 0) > (s.ok || 0);
    });
    if (!suspects.length) return;  // 全是干净记录，一个请求都不发
    msg('正在体检 ' + suspects.length + ' 个可疑音源…');
    let bad = 0;
    for (const e of suspects) {
      const q = pickQuality(e, probe.source, 'master');
      if (!q) continue;
      let good = false;
      try {
        const r = await withTimeout(callSource(e, probe, q), 8000, '体检');
        good = !!(r && /^https?:\/\//i.test(r.url || ''));
      } catch (err) { good = false; }
      srcMark(e.name, good);
      if (!good) bad++;
      await new Promise(r => setTimeout(r, 400));
    }
    msg('音源体检完成：' + suspects.length + ' 个，异常 ' + bad + ' 个' +
      (bad ? '（连续失败的已自动停用）' : '（全部正常）'));
  }

  // r16 诊断钩子：控制台执行 __akuAudit(true) 手动跑一轮体检，
  // __akuLoaded() 看当前真正进入候选池的音源（导入 ≠ 加载成功）。
  window.__akuAudit = auditSources;
  window.__akuLoaded = () => loaded.map(e => e.name);

  // r26：并发多音源「可靠性择优」。
  //
  // 旧策略是「首个达标候选抢跑 + 250ms 收尾」：起播快，但候选池太浅 ——
  // 慢一秒才回来的稳定音源根本没机会进池，抢跑赢的那个只要半路 403 整首就挂。
  // 新策略三步走：
  //   1) 所有音源同时取链（并发，不因为有人先成功就收工）；
  //   2) 首个达标后再收 700ms，全部返回或超预算（默认 5s）就结束；
  //   3) 候选全部并发验活（读真实音频头），按「档位达标 → 真实码率/无损 →
  //      音源信誉」打分，第一名起播，其余已验活的降序作为备选地址随歌下发。
  // 备选地址跟着 Song.Alts 存到设备端：主链接过期/403 时 Go 直接换备选，
  // 不用再按歌名去网易重搜同名曲。
  async function raceResolve(song, want, entries, budgetMs) {
    const wantRank = qualityRank(want);
    // r41：改成「最多 5 个音源并发、边跑边补」。
    // 之前 20 个音源一次性全发，每个音源又各自打 2~3 个外部接口，单核设备
    // 的连接池和 CPU 被瞬间打满，连带内置兜底请求也超时 —— 现象就是
    // 「点上一首 / 下一首没反应，半分钟后才提示无法播放」。
    const jobs = [];
    for (const e of entries) {
      // r17：档位在音源内部逐级降，而不是开局只猜一档。
      if (e.meta && e.handler && qualityLadder(e, song.source, want)) {
        jobs.push(() => callSourceLadder(e, song, want));
      }
    }
    if (!jobs.length) return null;

    // 阶段一：收集候选。首个达标不立即收工，再等 700ms 收同批；全到或超预算即止。
    const pool = [];
    const budget = budgetMs || 5000;
    const SRC_CONC = 5;
    await new Promise(res => {
      let next = 0, running = 0, grace = 0, hard = 0, finished = false;
      const finish = () => {
        if (finished) return;
        finished = true;
        if (grace) clearTimeout(grace);
        if (hard) clearTimeout(hard);
        res();
      };
      const pump = () => {
        if (finished) return;
        while (running < SRC_CONC && next < jobs.length) {
          const job = jobs[next++];
          running++;
          job().then(r => {
            if (r && /^https?:\/\//i.test(r.url)) {
              pool.push(r);
              if (!grace && r.rank >= wantRank) grace = setTimeout(finish, 700);
            }
          }).catch(() => null).finally(() => {
            running--;
            if (next >= jobs.length && running === 0) finish();
            else pump();
          });
        }
      };
      hard = setTimeout(finish, budget);
      pump();
    });
    if (!pool.length) return null;

    // 候选太多时先按档位砍到 8 条：单核设备上一次探十几条会把带宽和 CPU 打满，
    // 而排到后面的档位本来也不会被选中。r41 从 16 收到 8——验活要读真实音频头
    // （每条 Range 128KB），16 条就是 2MB 并发下载，切歌前几秒全耗在这上面。
    if (pool.length > 8) {
      pool.sort((a, b) => b.rank - a.rank);
      pool.length = 8;
    }

    // 阶段二：全部候选并发验活（Go 侧并发 Range 读前 128KB 解析真实音频头）。
    const probes = await probeCandidates(pool.map(c => c.url));
    // 探测接口自己挂了（不是候选链接坏）：保守交给内置兜底，也不扣任何音源信誉，
    // 否则一次网络抖动就会把所有音源的信誉分打下去。
    if (!probes.length) return null;
    const alive = [];
    probes.forEach((it, i) => {
      const c = pool[i];
      if (!c) return;
      if (!it || !it.ok) {
        if (it) srcMark(c.name, false); // 取到链但链接是死的（403/JSON 错误体）：扣信誉
        return;
      }
      // 档位达标优先（3），没达标的按实际档位排在后面 —— 总比没声音强。
      const tier = c.rank >= wantRank ? 3 : c.rank;
      alive.push({ cand: c, score: tier * 1e8 + probeScore(it) + srcTrust(c.name) * 1e5 });
    });
    if (!alive.length) return null; // 全部候选失效 → 交给内置兜底
    alive.sort((a, b) => b.score - a.score);

    const winner = alive[0].cand;
    srcMark(winner.name, true); // 真的挑出可用链接才加信誉
    sourceFailStreak = 0;
    const trust = srcTrust(winner.name);
    const alts = alive.slice(1)
      .map(x => x.cand.url)
      .filter(u => u && u !== winner.url)
      .slice(0, 2);
    // r15：URL 一验活就立即返回起播，歌词/封面由 finishMetaAsync 后台补齐。
    const out = Object.assign({}, song, {
      url: winner.url,
      alts: alts,
      lyric: looksLikeLRC(song.lyric) ? song.lyric : '',
      pic: song.pic || '',
      quality: winner.q,
      resolved: winner.name + ' · ' + alive.length + ' 源验活择优' +
        (wantRank > qualityRank(winner.q) ? ' · 已降档到 ' + qualityLabel(winner.q) : '') +
        (trust > 0.5 ? ' · 信誉 ' + Math.round(trust * 100) + '%' : '')
    });
    metaTasks.set(out, { winner, song });
    return out;
  }

  // r15：起播成功后再补歌词/封面。音源 lyric→pic 必须串行（星海在取链阶段缓存），
  // 但整段已移出关键路径，不挡出声。补完经 /api/music/meta 推设备更新 state.Lines，
  // 设备屏幕渲染循环每帧从 State() 读，下一帧即显示；id+source 校验防切歌串台。
  function finishMetaAsync(out) {
    const task = metaTasks.get(out);
    if (!task) return; // 内置兜底：歌词已在 /api/music/resolve 同步返回
    metaTasks.delete(out);
    (async () => {
      try {
        const { winner, song } = task;
        const extra = await enrichParallel(winner, song);
        let lyric = extra.lyric;
        if (lyric) lyricToMemo(song, lyric);
        // 歌词大概率已经由提前预取那条路推给设备了，这里别再重复推一次
        if (lyric && pushedLyric.key === lyricMemoKey(song) && pushedLyric.text === lyric) lyric = '';
        if (!lyric && !extra.pic) return;
        const d = await api('/api/music/meta', {
          id: song.id || '', source: song.source || '',
          lyric: lyric || '', pic: extra.pic || ''
        });
        if (d && d.ok && d.lines > 0) {
          updatePrefetchHint('歌词已同步 · ' + d.lines + ' 行');
          fetchStatus(); // 立即刷一次歌词面板（另有每秒轮询兜底）
        }
      } catch (e) { /* 后台补齐失败不影响播放 */ }
    })().catch(() => { });
  }

  /* ---- 下一曲预解析缓存：当前曲起播后后台解析下一首，切歌命中即播 ---- */
  const PREFETCH_TTL = 8 * 60 * 1000; // 8 分钟内有效，避免拿到过期 URL
  // r41：地址池 4 首（当前曲 + 向后 3 首）。
  // 以前是 10 首：装 20 个音源时，一次预取要打 180+ 个外部取链请求（每个音源
  // 内部还可能再并发几个 API），单核 ARM 会被压满近一分钟 —— 这段时间里点歌单、
  // 点上一首/下一首全都在排队等，表现为「反应慢 / 没反应」。
  // 设备端自己的音频预缓存（cache.go）也只缓存 4 首，10 个地址根本用不上。
  const PREFETCH_RESOLVE_MAX = 5;
  const PREFETCH_AHEAD = PREFETCH_RESOLVE_MAX - 1;
  const prefetchCache = new Map();    // key -> { song, resolved, want, at }
  const prefetching = new Set();      // 正在预解析的 key，避免重复
  let prefetchGen = 0;                // 只有最新一次预取请求有效（切歌即作废旧的）
  function songKey(song, want) {
    return (song.source || '') + '|' + (song.id || song.songmid || song.name || '') + '|' + want;
  }
  function updatePrefetchHint(text) {
    const el = $('musResolveHint');
    if (!el) return;
    if (el.textContent !== text) el.textContent = text;
    if (el.title !== text) el.title = text;   // r56：单行省略后悬停可看完整文案
  }
  // 地址池按 LRU 淘汰到上限：到期/切队列都不会让它无限膨胀。
  function trimPrefetch() {
    while (prefetchCache.size > PREFETCH_RESOLVE_MAX) {
      let oldestKey = null, oldest = Infinity;
      prefetchCache.forEach((v, k) => {
        if (v.at < oldest) { oldest = v.at; oldestKey = k; }
      });
      if (oldestKey === null) break;
      prefetchCache.delete(oldestKey);
    }
  }
  // 后台预解析队列里接下来 N 首（默认 9 首，含当前共 10 个地址），结果写缓存。
  // 串行 + 每首之间错峰 300ms：这台设备是单核 ARM，9 个并发解析会把带宽和
  // CPU 全占满，反而让正在播放的歌卡顿。
  function prefetchAhead(queue, fromIndex, want) {
    if (!queue || fromIndex < 0) return;
    const snapshot = queue.slice();
    const gen = ++prefetchGen;
    // 不排队等上一条链：切歌时旧链可能正卡在一次 25s 的解析里，等它跑完再开工
    // 会让新的预取推迟半分钟。旧链在下一个检查点会自己退出。
    (async () => {
      let done = 0;
      for (let k = 1; k <= PREFETCH_AHEAD; k++) {
        if (gen !== prefetchGen) return; // 切歌/换队列了，这条链作废
        if (!musicActive) return;        // r41：设备已停止，别再白跑取链
        const nx = snapshot[fromIndex + k];
        if (!nx) break;
        const key = songKey(nx, want);
        // r41：没有自定义音源时也可以用内置兜底预取（一次一两秒，切歌省一截）。
        if (prefetchCache.has(key) || prefetching.has(key)) continue;
        prefetching.add(key);
        try {
          const resolved = await withTimeout(resolveSong(nx, want), 25000, '预解析');
          if (!resolved || !resolved.url) continue;
          if (gen !== prefetchGen) return;
          prefetchCache.set(key, { resolved, want, at: Date.now() });
          trimPrefetch();
          // M22-r13：顺手把这歌的歌词也取回来（几 KB，Go 侧还会缓存），
          // 切过去时歌词直接命中，不会再出现「已经出声了歌词还没到」。
          earlyLyricFor(nx);
          done++;
          updatePrefetchHint('已预解析 ' + done + '/' + PREFETCH_AHEAD + ' 首 · 切歌命中即播');
          // r22：把预解析结果回填到设备队列。当前曲播完 Go 可以直接接着播下一首，
          // 不用再等浏览器轮询 auto_next、再取一次链——这就是"衔接最好"的快路径。
          // index 带歌名校验（见 EditQueueSongs update），队列被别的控制端改过也不会串歌。
          api('/api/music/queue', {
            action: 'update', index: fromIndex + k, song: resolved
          }).catch(() => { });
        } catch (e) { /* 预解析失败不影响当前播放 */ }
        finally { prefetching.delete(key); }
        // r41：600ms 错峰（原 300ms）。单核设备上预取和正在播放的解码抢 CPU，
        // 间隔太短会直接听出卡顿。
        await new Promise(r => setTimeout(r, 600));
      }
    })().catch(() => { });
  }
  function clearPrefetch() {
    prefetchGen++; // 让在跑的那条链立刻失效
    prefetchCache.clear();
    prefetching.clear();
  }

  // r18：内置兜底要等多久才允许抢跑。
  // 现场：用户选 Hi-Res，内置兜底（网易同名曲）只给 320k，却因为 700ms 宽限
  // 先起播 —— 自定义音源 1 秒后拿到的 FLAC 直接作废，用户就永远是 320k。
  // 所以：兜底命中档位达标 → 700ms 照旧抢跑；命中档位偏低 → 给自定义音源
  // 留足预算（不超过本轮预算），让「真正的无损」有机会赢。
  function builtinGraceMs(v, want) {
    const wantRank = qualityRank(want);
    if (wantRank <= 0) return 700;
    return qualityRank(v && v.quality) >= wantRank ? 700 : 3200;
  }

  // want 可显式传入（预解析用），否则读界面下拉框。
  // r58：取消 r57 的档位封顶，用户选什么档位就按什么档位取链。
  async function resolveSong(song, wantArg) {
    const want = wantArg || ($('musQuality') ? $('musQuality').value : 'master');

    // 预解析命中：缓存新鲜则直接用，切歌零等待。
    const ck = songKey(song, want);
    const hit = prefetchCache.get(ck);
    if (hit && Date.now() - hit.at < PREFETCH_TTL) {
      prefetchCache.delete(ck); // 一次性消费
      updatePrefetchHint('命中预解析 · 立即播放 · ' + (hit.resolved.resolved || '缓存'));
      return hit.resolved;
    }

    let tried = false;
    // r41：内置兜底不再「排在自定义音源后面等 5 秒预算」。
    // 自定义音源在单核设备上常要 6~15 秒才回，超时后兜底才开始，两段串起来
    // 就是 20 秒以上，用户看到的是「上一首/下一首点了没反应」。
    // 现在兜底与自定义音源同时开跑：兜底通常 1.5~4 秒给出可用链接，
    // 自定义音源若在 700ms 宽限内回更高档位，仍然优先用它。
    const builtinP = builtinResolve(song, want).then(
      v => ({ ok: true, v }), e => ({ ok: false, err: e }));
    let out = null;
    if (loaded.length) {
      tried = true;
      const budget = sourceFailStreak >= 1 ? 2500 : 4000;
      const customP = raceResolve(song, want, loaded, budget).catch(() => null);
      // 兜底先回：只再给自定义音源 700ms 抢占窗口（高音质优先）；
      // 兜底失败：一直等自定义音源，别提前放弃。
      const graceP = builtinP.then(b => (b.ok
        ? new Promise(r => setTimeout(() => r(null), builtinGraceMs(b.v, want)))
        : new Promise(() => { })));
      try { out = await Promise.race([customP, graceP]); } catch (e) { out = null; }
    }
    if (out) {
      sourceFailStreak = 0;
      return out;
    }
    const b = await builtinP;
    if (b.ok) {
      if (tried) sourceFailStreak++;
      return b.v;
    }
    if (tried) sourceFailStreak++;
    throw new Error((tried ? '自定义音源与' : '') + '内置兜底均失败：' +
      ((b.err && b.err.message) || String(b.err || '未返回播放链接')));
  }

  /* ---------------- 搜索 ---------------- */
  // r22：搜索也分页，一页 50 条，翻页按钮在结果列表下方。
  async function doSearch(page) {
    page = page || 1;
    const kw = $('musKeyword').value.trim();
    if (!kw) { msg('请输入搜索关键词'); return; }
    msg(page > 1 ? ('搜索第 ' + page + ' 页…') : '搜索中…');
    try {
      const d = await api('/api/music/search?name=' + encodeURIComponent(kw) +
        '&source=' + encodeURIComponent(curPlatform) + '&limit=' + PAGE_SIZE + '&page=' + page);
      if (!d.ok) throw new Error(d.error || '搜索失败');
      results = d.list || [];
      browseKind = 'search';
      // r16：从「播放列表 / 收藏」页直接搜歌时，mode 还停在旧值，renderResults
      // 会把这批搜索结果当成播放队列来渲染 —— 行按钮走的是 startIndex(i)，
      // 点「播放」播的是队列第 i 首，不是眼前这条搜索结果。现场「搜青花、点了
      // 却放出别的歌」就是这么来的。搜索成功后必须把 mode 归到 search。
      if (mode !== 'search') { mode = 'search'; paintMode(); }
      browseRef = { kw: kw, source: curPlatform };
      browsePage = page;
      // 搜索接口只回当前页条数，没有总数：用后端 has_more 判断还有没有下一页。
      browseTotal = 0;
      browseHasMore = !!d.has_more;
      browseLoader = pg => doSearch(pg);
      renderResults();
      renderPager();
      resultTitle('搜索结果 · ' + kw + ' · 第 ' + page + ' 页 · ' + results.length + ' 首');
      moreVisible(false);
      msg(results.length ? ('第 ' + page + ' 页 ' + results.length + ' 首') : '这一页没有结果');
      saveUI();
    } catch (e) { msg('搜索失败：' + e.message); }
  }

  function renderResults(keepScroll) {
    const box = $('musResults');
    const isQueue = mode === 'queue';
    const list = currentList();
    const oldSt = (keepScroll && box) ? box.scrollTop : 0;
    if (!list.length) {
      box.innerHTML = '<div style="padding:14px;color:var(--dim)">' +
        (isQueue ? '播放队列为空：先搜索 / 打开歌单，再点「播放整列」' :
          mode === 'recent' ? '还没有播放记录' :
            mode === 'favorite' ? '还没有收藏歌曲' : '没有结果') + '</div>';
      return;
    }
    const libMode = mode === 'recent' || mode === 'favorite';
    box.innerHTML = list.map((s, i) => {
      const fav = favKeys.has(songKey(s));
      // r19：切歌请求已发出但设备尚未确认时，目标曲先占住「当前曲」位置；
      // 缓存期间队列标签显示「缓存中」，不显示「正在播放」。
      const pendingHere = isQueue && pendingSwitch && songIdent(s) === pendingIdent;
      // r41：队列恢复后（重启 / 升级）下标还在，但设备并没在放；
      // 这时标「正在播放」会误导，只有真正在播（含缓存中）才高亮。
      const now = pendingHere ||
        (isQueue && i === playIndex && !pendingSwitch && (statusPlaying || pendingHere));
      let when = '';
      if (libMode && s.added_at) {
        const d = new Date(s.added_at * 1000);
        if (!isNaN(d.getTime())) {
          when = ' · ' + (d.getMonth() + 1) + '/' + d.getDate() + ' ' +
            String(d.getHours()).padStart(2, '0') + ':' + String(d.getMinutes()).padStart(2, '0');
        }
      }
      const stTxt = (pendingHere || statusBuffering)
        ? ('缓存中' + (statusCachePct >= 1 && statusCachePct <= 99 ? ' ' + statusCachePct + '%' : ''))
        : '正在播放';
      return '<div data-qrow="' + i + '"' + (now ? ' class="qnow"' : '') +
        ' style="display:flex;align-items:center;gap:8px;padding:8px 14px;border-bottom:1px solid #f2f5f9">' +
        (libMode || isQueue ? '<span class="hint qmk" style="flex:none;width:22px;text-align:right">' +
          (now ? '▶' : (i + 1)) + '</span>' : '') +
        '<div style="flex:1;min-width:0">' +
        '<div class="qtitle" style="white-space:nowrap;overflow:hidden;text-overflow:ellipsis">' +
        esc(s.name) + '</div>' +
        '<div style="font-size:11px;color:var(--dim);white-space:nowrap;overflow:hidden;text-overflow:ellipsis">' +
        esc(s.singer || '未知歌手') + ' · ' + esc(PLAT[s.source] || s.source) + esc(when) + '</div>' +
        '</div>' +
        (isQueue ? '<span class="hint qstat" style="flex:none' + (now ? '' : ';display:none') + '">' +
          stTxt + '</span>' : '') +
        '<button class="btn" data-musfav="' + i + '" title="' + (fav ? '取消收藏' : '加入收藏') +
        '" style="flex:none;padding:4px 9px;font-size:13px;line-height:1">' + (fav ? '♥' : '♡') + '</button>' +
        (!isQueue ? '<button class="btn" data-musadd="' + i +
          '" title="添加到播放列表（不打断当前播放）" style="flex:none;padding:4px 9px;font-size:13px;line-height:1">＋</button>' : '') +
        '<button class="btn" data-musplay="' + i + '" style="flex:none;padding:4px 10px">播放</button>' +
        (isQueue ? '<button class="btn qrm" data-musrm="' + i +
          '" title="从队列移除" style="flex:none;padding:4px 8px;font-size:11px' + (now ? ';display:none' : '') + '">移除</button>' : '') +
        '</div>';
    }).join('');
    box.querySelectorAll('[data-musplay]').forEach(b => {
      b.onclick = () => {
        const i = parseInt(b.dataset.musplay, 10);
        if (mode === 'queue') startIndex(i);   // 队列本来就是设备端那一份，不要重置
        else playAt(i);
      };
    });
    box.querySelectorAll('[data-musfav]').forEach(b => {
      b.onclick = () => toggleFav(parseInt(b.dataset.musfav, 10));
    });
    box.querySelectorAll('[data-musadd]').forEach(b => {
      b.onclick = () => addToQueueAt(parseInt(b.dataset.musadd, 10));
    });
    box.querySelectorAll('[data-musrm]').forEach(b => {
      b.onclick = () => removeQueueAt(parseInt(b.dataset.musrm, 10));
    });
    // r56：队列内容变化（预取回填 / 增删）重建时保留滚动位置，列表不再突然跳回顶部。
    if (keepScroll && oldSt) box.scrollTop = oldSt;
  }

  // r56：切歌 / 缓存进度变化时只原地更新队列行的高亮、序号、状态标签和「移除」按钮，
  // 不重建整个列表 —— 之前每 10% 缓存进度就 innerHTML 一次，会闪、也会把滚动条拉回顶部。
  // 返回 false 表示行数/结构对不上（列表内容变了），调用方回退到 renderResults(true)。
  function paintQueueNow() {
    const box = $('musResults');
    if (!box || mode !== 'queue') return false;
    const rows = box.querySelectorAll('[data-qrow]');
    if (rows.length !== playQueue.length) return false;
    for (let i = 0; i < rows.length; i++) {
      const row = rows[i];
      const s = playQueue[i] || {};
      const pendingHere = pendingSwitch && songIdent(s) === pendingIdent;
      const now = pendingHere || (i === playIndex && !pendingSwitch && statusPlaying);
      if (row.classList.contains('qnow') !== now) row.classList.toggle('qnow', now);
      const mk = row.querySelector('.qmk');
      if (mk) {
        const t = now ? '▶' : String(i + 1);
        if (mk.textContent !== t) mk.textContent = t;
      }
      const qs = row.querySelector('.qstat');
      if (qs) {
        const want = now ? '' : 'none';
        if ((qs.style.display || '') !== want) qs.style.display = want;
        if (now) {
          const txt = (pendingHere || statusBuffering)
            ? ('缓存中' + (statusCachePct >= 1 && statusCachePct <= 99 ? ' ' + statusCachePct + '%' : ''))
            : '正在播放';
          if (qs.textContent !== txt) qs.textContent = txt;
        }
      }
      const rm = row.querySelector('.qrm');
      if (rm) {
        const want = now ? 'none' : '';
        if ((rm.style.display || '') !== want) rm.style.display = want;
      }
    }
    return true;
  }

  /* ---------------- 播放控制 ---------------- */
  // r14：连续因「解析/推送失败」自动跳过的次数。正常起播会清零；
  // 达到队列长度后停止，避免整队列都拿不到链接时无限循环空转。
  let failAdvanceStreak = 0;

  // forcedQueue：失败自动跳过时带入的固定队列快照，避免被 status 轮询覆盖。
  // skipDir：取链失败后继续找的方向（1 往后 / -1 往前 / 0 不跳）。
  //   - 「下一曲 / 上一曲」「设备自动衔接」「设备机身按键」→ 有方向，失败就接着跳；
  //   - 用户点具体某一首（搜索结果 / 队列行）→ 0，失败就报错，不偷偷换成别的歌
  //     （现场「点《孤勇者》它自己连换好几首」就是这么来的）。
  // chain=true 表示这次调用本身就是「上一跳失败后自动接上的」，用来判断
  // 是否已经绕完一整圈，避免整队列坏链时无限空转。
  async function startIndex(i, forcedQueue, skipDir, chain) {
    const baseQueue = forcedQueue || queue;
    if (i < 0 || i >= baseQueue.length) return;
    // 用户重新发起切歌（不是在连跳过程里），失败计数重新开始。
    if (!chain) failAdvanceStreak = 0;
    // 取链要几秒，期间 1 秒轮询可能已经把 queue 换成设备端旧队列；
    // 先固定住本次要提交的队列，否则会把上一份队列当成新队列推给设备。
    const submitted = baseQueue.slice();
    const song = submitted[i];
    curIndex = i;
    starting = true;
    // r41：用户点了切歌，先把后台预取链作废。两者同时跑会在单核设备上互相抢
    // 取链带宽，现场出现过「点下一首 26 秒才出声」，比不做预取还慢。
    prefetchGen++;
    // r17：点下一曲的瞬间就切界面并冻结时间，解析/缓存期间明确提示用户。
    setPending(true);
    pendingName = song.name;
    pendingIdent = songIdent(song);
    pendingSong = song;
    pendingSince = Date.now(); // r21：兜底超时基准
    renderPendingSwitch(pendingName, song);
    // r19：队列标签立刻改为「缓存中」；r56 原地更新，不重建列表也不把滚动条拉回顶部
    if (mode === 'queue' && !paintQueueNow()) renderResults(true);
    msg('已切换到《' + song.name + '》· 音乐缓存中，缓存完成后播放');
    const ep = stopEpoch; // r40：记住本次起播属于哪一代，停止会让它作废
    // M22-r13：歌词只有几 KB，和取链并行去取（本地缓存命中则是 0ms）。
    // 起播一成功就推给设备，不再等音源那边的 lyric 动作（最长 6s）——
    // 「歌名先出来、右侧歌词慢半拍」就是被那个串行点拖出来的。
    const lyricTask = earlyLyricFor(song).then(t => {
      if (t) fillPendingLyrics(song, t);   // 缓存阶段就先让歌词上屏
      return t;
    });
    try {
      const resolved = await withTimeout(resolveSong(song), 45000, '解析');
      // M22-r13：本地已经取到的歌词随起播一起交给设备。Play 里 state.Lines 直接从
      // song.lyric 解析，设备屏幕 / 本页歌词面板在「缓存中」阶段就有词，不用等第二次推送。
      if (!looksLikeLRC(resolved.lyric)) {
        const memo = lyricFromMemo(song);
        if (memo) resolved.lyric = memo;
      }
      // r40：解析要 1~3 秒，这期间用户点了停止就不再推播放，
      // 否则取链完成会把歌重新推到设备，表现为"点了停止过几秒又响"。
      if (ep !== stopEpoch) {
        setPending(false);
        if (mode === 'queue' && !paintQueueNow()) renderResults(true);
        msg('已取消播放（用户已停止）');
        return;
      }
      const d = await api('/api/music/play', { song: resolved, queue: submitted, index: i });
      if (!d.ok) throw new Error(d.error || '播放失败');
      // M22-r13：起播成功立刻把（大概已经到手的）歌词推给设备。
      // 每次起播都重置去重标记 —— 设备 Play 会把 state.Lines 清成空，若因为
      // 「上次已经推过同一首」而跳过，重播这首歌时歌词就再也不会出现。
      pushedLyric = { key: '', text: '' };
      lyricTask.then(t => { if (t && ep === stopEpoch) pushLyricToDevice(song, t); }).catch(() => { });
      failAdvanceStreak = 0;   // 成功起播：失败跳过计数归零
      autoNextSeen = -1;
      const want = $('musQuality') ? $('musQuality').value : 'master';
      // r41：把这次解析结果留在地址池里。resolveSong 命中缓存时会一次性消费掉，
      // 所以「上一首」回到刚播过的歌会重新取链（10 秒起步）。这里补回去，
      // 往回切一首就直接命中。
      prefetchCache.set(songKey(song, want), { resolved, want, at: Date.now() });
      trimPrefetch();
      msg('《' + song.name + '》已切换到设备 · 音乐缓存中，缓存完成后播放' +
        (resolved.fallback ? '（' + resolved.fallback + '）' : '') +
        (resolved.resolved ? ' · ' + resolved.resolved : ''));
      // r15：歌词/封面后台补齐（不阻塞起播），补完经 /api/music/meta 推设备。
      finishMetaAsync(resolved);
      // 当前曲起播后，后台预解析接下来几首，切歌命中即播（want 在上面的缓存回填处已定义）。
      // r41：起播请求先落地，再开始预取（原来 300ms 太急，和起播的取链/缓存抢设备）。
      setTimeout(() => prefetchAhead(submitted, i, want), 1200);
      if (mode === 'recent') loadLibrary(1); // 设备端刚写入历史，列表顺手刷新
      fetchStatus();
    } catch (e) {
      const reason = (e && e.message) || String(e);
      // r19：手动切歌（下一曲 / 上一曲）和设备自动衔接一样，取链失败就继续按
      // 同方向找下一首，不停在原来那首上。用 submitted（本次固定队列）推进，
      // 最多绕队列一圈（total-1），避免整队列拿不到链接时无限空转。
      const total = submitted.length;
      const step = skipDir === -1 ? -1 : 1;
      if (skipDir && total > 1 && failAdvanceStreak < total - 1) {
        failAdvanceStreak++;
        const next = (i + step + total) % total;
        // 清掉失败曲目的预解析缓存，下一轮不要又命中同一条坏链。
        try {
          const want = $('musQuality') ? $('musQuality').value : 'master';
          prefetchCache.delete(songKey(song, want));
        } catch (_) { }
        msg('《' + song.name + '》拿不到播放链接（' + reason + '），继续' +
          (step > 0 ? '下一首' : '上一首') + '…');
        setTimeout(() => startIndex(next, submitted, skipDir, true), 250);
      } else {
        setPending(false); // 失败时把显示权交回真实设备状态
        if (mode === 'queue' && !paintQueueNow()) renderResults(true);
        // 主动点歌失败不再偷偷换歌，说清楚失败原因，让用户自己决定换源还是换歌。
        // 整队列都试过一遍也走这里，避免「一直跳、一直没声」。
        msg((skipDir ? '播放列表里 ' + total + ' 首都拿不到播放链接：' : '') +
          '《' + song.name + '》播放失败：' + reason +
          '；可在「自定义音源」里换一个音源，或换一首试试');
        fetchStatus();
      }
    } finally { starting = false; }
  }

  async function playAt(i) {
    if (i < 0 || i >= results.length) return;
    queue = results.slice();
    await startIndex(i);
  }

  /* r22：「添加到播放列表」——只入队，不打断当前播放。
     设备当前没在放音乐时，顺手从新加的第一首开始播，避免点了像没反应。 */
  async function addToQueueAt(i) {
    const s = currentList()[i];
    if (!s) return;
    await addSongsToQueue([s], s.name);
  }

  async function addListToQueue() {
    if (mode === 'queue') { msg('当前已经在播放列表里了'); return; }
    const list = currentList();
    if (!list.length) { msg('先搜索歌曲，或打开一个榜单 / 歌单'); return; }
    // 一次最多提交 300 首，避免单请求体过大拖慢单核设备。
    await addSongsToQueue(list.slice(0, 300), list.length + ' 首');
  }

  async function addSongsToQueue(songs, label) {
    try {
      const d = await api('/api/music/queue', { action: 'add', songs: songs });
      if (!d.ok) throw new Error(d.error || '添加失败');
      const total = (d.state && d.state.queue ? d.state.queue.length : 0);
      msg('已添加到播放列表：' + label + '（共 ' + total + ' 首）');
      // 设备空闲（没在放也没停着）时，直接播新加的第一首。
      const st = d.state || {};
      if (!st.playing && !st.active && typeof d.index === 'number' && d.index >= 0) {
        queue = (st.queue || []).slice();
        await startIndex(d.index);
      } else {
        fetchStatus();
      }
    } catch (e) { msg('添加失败：' + e.message); }
  }

  // r4：播放队列在设备端，任何控制端改队列，其它端靠 status 轮询立刻看到。
  async function removeQueueAt(i) {
    try {
      const d = await api('/api/music/queue', { action: 'remove', index: i });
      if (!d.ok) throw new Error(d.error || '移除失败');
      msg('已从播放队列移除第 ' + (i + 1) + ' 首');
      fetchStatus();
    } catch (e) { msg('移除失败：' + e.message); }
  }

  async function clearQueue() {
    if (!confirm('清空播放队列？当前播放也会停止。')) return;
    try {
      const d = await api('/api/music/queue', { action: 'clear' });
      if (!d.ok) throw new Error(d.error || '清空失败');
      msg('播放队列已清空');
      fetchStatus();
    } catch (e) { msg('清空失败：' + e.message); }
  }

  /* ---------------- 状态 / 歌词 ---------------- */
  // M22-r11：播放按钮变成唱片大卡里的圆形图标按钮，文案「暂停 / 继续」改成图标状态，
  // 语义仍然一样：data-paused=1 时显示 ▶（继续），否则显示 ⏸（暂停）。
  function setPauseBtn(playing) {
    const b = $('musPauseBtn');
    if (!b) return;
    b.dataset.paused = playing ? '0' : '1';
    b.title = playing ? '暂停' : '继续播放';
    b.setAttribute('aria-label', b.title);
  }

  // 开头几行的制作信息（作词 / 作曲 / 编曲 / 制作人…）在参考图里是单独压暗的一小段，
  // 和歌词正文分开：歌词列只留能跟着唱的部分，信息放上面。
  const CREDIT_RE = /^\s*(作词|作曲|编曲|制作人|监制|出品|发行|混音|母带|录音|配唱|和声|吉他|贝斯|鼓|键盘|弦乐|program|词|曲)\s*[:：]/i;

  // 按设备播放时间找当前行（设备端还没把 lyrics 送上来时，前端用本地这份自己算）
  function lineIndexAt(lines, t) {
    let idx = -1;
    for (let i = 0; i < lines.length; i++) {
      if (lines[i].time <= t) idx = i; else break;
    }
    return idx;
  }
  // 本地缓存里的歌词解析结果只算一次，之后每秒轮询直接复用（单核设备上别反复解析）。
  function memoLines(song) {
    const e = lyricMemo[lyricMemoKey(song)];
    if (!e || !looksLikeLRC(e.t)) return null;
    if (!e.lines) e.lines = parseLRCJs(e.t);
    return e.lines.length ? e.lines : null;
  }

  function renderLyrics(s) {
    const box = $('musLyrics');
    if (!box) return;
    const songObj = s.song || {};
    let lines = s.lines || [];
    let lineIdx = (typeof s.line_idx === 'number') ? s.line_idx : -1;
    if (!lines.length) {
      // M22-r13：设备端 lyrics 还没送到，但浏览器这边已经提前取到了 —— 先用本地
      // 这份渲染，并按设备时间自己算高亮，避免「暂无歌词」闪一下再变成歌词。
      const cached = memoLines(songObj);
      if (cached) { lines = cached; lineIdx = lineIndexAt(cached, s.elapsed || 0); }
    }
    const key = lyricDomKey(songObj, lines.length);
    if (!lines.length) {
      if (lastLyricKey !== key + '|empty') {
        box.innerHTML = '<div style="color:#7f93ad">暂无歌词</div>';
        if ($('musCredit')) $('musCredit').textContent = '';
        if ($('musLyricHint')) $('musLyricHint').textContent = '暂无歌词';
        lastLyricKey = key + '|empty';
        lastHiKey = '';
      }
      return;
    }
    // r44：跨源匹配出来的歌词把来源标在提示行上。同名不同版本（Live / DJ /
    // 翻唱）在这条链路上是「词对但时间轴对不上」的头号原因，写出来用户才知道
    // 不是播放器坏了，而是这份词本来就不是这一版音频的。
    const lyricFrom = lyricSourceOf(songObj);
    const hintEl = $('musLyricHint');
    if (hintEl) {
      const hint = lines.length + ' 行' + (lyricFrom ? ' · 来自 ' + lyricFrom : '');
      if (hintEl.textContent !== hint) hintEl.textContent = hint;
      const tip = lyricFrom ? ('歌词跨源匹配：' + lyricFrom) : '';
      if (hintEl.title !== tip) hintEl.title = tip;
    }
    if (lastLyricKey !== key) {
      const credits = [], body = [];
      lines.forEach((l, i) => {
        const t = String(l.text || '').trim();
        if (i <= 8 && t && CREDIT_RE.test(t)) credits.push(t);
        else body.push({ i, text: l.text || '' });
      });
      if ($('musCredit')) {
        $('musCredit').innerHTML = credits.map(t => '<div>' + esc(t) + '</div>').join('');
      }
      box.innerHTML = body.map(b =>
        '<div data-li="' + b.i + '">' + esc(b.text) + '</div>').join('');
      lastLyricKey = key;
      lastHiKey = '';
      // r56：新歌歌词整块换上来时淡入，避免硬闪；同一首内不再重复触发。
      replayLyricFade(box);
    }
    // r56：高亮只在行号 / 歌曲变化时改 DOM；以前每秒把 21 行 class 全写一遍。
    const hiSig = key + '@' + lineIdx;
    if (hiSig !== lastHiKey) {
      box.querySelectorAll('[data-li]').forEach(el => {
        el.classList.toggle('on', parseInt(el.dataset.li, 10) === lineIdx);
      });
      lastHiKey = hiSig;
    }
    // 只滚动歌词容器本身：用 scrollIntoView 会连带把整页顶走（大卡在页面顶部）。
    // r56：目标位置没变就不写 scrollTop，避免每秒打断用户的滚动 / 平滑动画。
    if (lineIdx >= 0) {
      const el = box.querySelector('[data-li="' + lineIdx + '"]');
      const openBox = $('musLyricsBox');
      if (el && openBox && openBox.open && !openBox.hidden) {
        const target = Math.max(0, el.offsetTop - box.clientHeight / 2 + el.offsetHeight / 2);
        if (Math.abs(box.scrollTop - target) > 2) box.scrollTop = target;
      }
    }
  }

  function syncQueue(s) {
    const q = s.queue || [];
    const queueChanged = JSON.stringify(q) !== JSON.stringify(playQueue);
    const changed = queueChanged || s.index !== playIndex;
    playQueue = q;
    playIndex = typeof s.index === 'number' ? s.index : -1;
    // 正在解析新歌时不要用旧队列覆盖本地提交中的队列（见 startIndex）。
    if (!starting) {
      queue = q.slice();                   // 上一首 / 下一首在任何控制端都基于设备队列
      curIndex = playIndex;
    }
    // r56：只是当前下标 / 播放状态变了就原地改高亮；队列内容真变了才重建（保留滚动位置）。
    if (mode === 'queue' && changed) {
      if (!queueChanged && paintQueueNow()) return;
      renderResults(true);
    }
  }

  // r17：点下一曲后立刻把界面切到目标曲并冻结时间，文案明确告诉用户在缓存。
  // r26：缓存提示带百分比 —— 有进度就报「音乐缓存中 62%」，没有就保持原样。
  // 之前只有一句「缓存中」，用户分不清是在下载还是已经卡死。
  function cachePctText(pct) {
    const n = parseInt(pct, 10);
    return (n >= 1 && n <= 99) ? ('音乐缓存中 ' + n + '%') : '音乐缓存中…';
  }

  function renderPendingSwitch(name, song) {
    clockReset();      // r16：清掉上一首的时钟，时间从此停住
    curDuration = 0;   // 新歌时长未知，进度条不要拿旧时长算比例
    // r56：歌名 / 说明只在内容变化时写入并做轻量淡入，避免每秒重写造成跳动。
    setTextSwap($('musNowName'), name || '正在切换…');
    const det = '音乐缓存中 · 就绪后自动播放';
    if ($('musNowDetail').textContent !== det) {
      $('musNowDetail').textContent = det;
      // 同时把旧的专辑 / 规格行收掉，但规格行保持占位不塌陷（CSS min-height）
      if (window.__akuAudioSpec) window.__akuAudioSpec(null);
    }
    $('musState').textContent = '音乐缓存中 · 时间暂停，就绪后出声';
    $('musDuration').textContent = '--:--';
    $('musElapsed').textContent = '00:00';
    $('musProgress').style.width = '0%';
    $('musSeek').value = '0';
    // M22-r13：歌词如果已经提前取到并摆上去了，这里就别每秒冲掉它。
    // r56：若本地已有这首歌的歌词，直接上屏（零等待），连「音乐缓存中…」都不闪。
    const box = $('musLyrics');
    if (!box) return;
    const ps = song || pendingSong;
    if (ps && songIdent(ps) === pendingIdent) {
      const memo = lyricFromMemo(ps);
      if (memo) {
        const lines = parseLRCJs(memo);
        if (lines.length) {
          if (lastLyricKey !== lyricDomKey(ps, lines.length)) fillPendingLyrics(ps, memo);
          return;
        }
      }
    }
    const phKey = 'pending|' + (pendingIdent || name || '');
    if (lastLyricKey !== phKey) {
      box.innerHTML = '<div style="color:#7f93ad">音乐缓存中…</div>';
      if ($('musCredit')) $('musCredit').textContent = '';
      if ($('musLyricHint')) { $('musLyricHint').textContent = '音乐缓存中…'; $('musLyricHint').title = ''; }
      lastLyricKey = phKey;
      lastHiKey = '';
    }
  }

  // M22-r13：把提前取到的歌词先摆进面板（解析几 KB 文本，开销远小于一次取链）。
  // 点歌后右侧立刻是这首歌的歌词，出声后由 renderLyrics 接手逐句高亮。
  function parseLRCJs(text) {
    const out = [];
    String(text || '').split('\n').forEach(raw => {
      const m = raw.match(/\[(\d{1,3}):(\d{1,2})(?:[.:](\d{1,3}))?\]/);
      if (!m) return;
      const frac = m[3] ? parseFloat('0.' + m[3]) : 0;
      const t = parseInt(m[1], 10) * 60 + parseInt(m[2], 10) + frac;
      const txt = raw.replace(/\[[^\]]*\]/g, '').trim();
      if (txt) out.push({ time: t, text: txt });
    });
    out.sort((a, b) => a.time - b.time);
    return out;
  }
  function fillPendingLyrics(song, lyric) {
    if (!lyric || !pendingSwitch || songIdent(song) !== pendingIdent) return;
    const lines = parseLRCJs(lyric);
    if (!lines.length) return;
    const box = $('musLyrics');
    if (!box) return;
    const key = lyricDomKey(song, lines.length);
    // 同一首歌的歌词已经上屏（例如 pending 期间每秒重入），不再整块重画。
    if (lastLyricKey === key) return;
    const credits = [], body = [];
    lines.forEach((l, i) => {
      const t = String(l.text || '').trim();
      if (i <= 8 && t && CREDIT_RE.test(t)) credits.push(t);
      else body.push({ i, text: l.text });
    });
    if ($('musCredit')) $('musCredit').innerHTML = credits.map(t => '<div>' + esc(t) + '</div>').join('');
    box.innerHTML = body.map(b => '<div data-li="' + b.i + '">' + esc(b.text) + '</div>').join('');
    if ($('musLyricHint')) $('musLyricHint').textContent = lines.length + ' 行';
    lastLyricKey = key;
    lastHiKey = '';
    replayLyricFade(box);
  }

  async function fetchStatus() {
    try {
      await applyStatus(await api('/api/music/status'));
    } catch (e) { /* 控制页没打开时静默 */ }
  }

  // r39：渲染与拉取拆开。WebSocket 推来的状态直接进 applyStatus，
  // 不再为同一份数据再发一次 HTTP；HTTP 轮询只在 WS 不可用时兜底。
  async function applyStatus(s) {
    if (!s) return;
    try {
      musicActive = !!(s.playing || s.active);
      // r22：把这次结果共享给页面顶部的统一播放器（index.html），它就不用每秒
      // 再单独拉一次同样的全量状态——单核设备上两个 1 秒轮询是纯浪费。
      window.__akuMusicStatus = { at: Date.now(), s: s };
      const prevCacheShown = statusBuffering || pendingSwitch;
      const prevPctBucket = Math.floor(statusCachePct / 10);
      const song = s.song;
      // r17：切歌请求已发出但设备还没确认时，继续显示"音乐缓存中 + 时间 0"，
      // 绝不让上一首（或目标曲未就绪）的时间在无声状态下往前走。
      let showPending = pendingSwitch;
      // 设备状态里已经是目标曲（无论正在缓存、已出声还是被停止），就把显示权
      // 交回真实状态；否则 Stop 在下载期间插入时会把界面永久卡在"缓存中"。
      if (showPending && song && pendingIdent && songIdent(song) === pendingIdent) {
        setPending(false);
        showPending = false;
      }
      // r21：只靠「歌名严格相等」退出不可靠——搜索结果与设备端歌名可能有细微差异，
      // 切歌也可能由别的控制端发起。现场出现「设备已在播放(buffering=false、进度在走)，
      // 界面却永久停在缓存中」。这里加三重兜底：
      //   1) 过 8 秒宽限期后设备已不在缓存 → 交回真实状态（解析阶段旧歌还在出声时显示旧歌是对的）；
      //      r41：3s 太短——单核设备取链常要 3~6 秒，界面提前退回旧歌，看着就像
      //      「点了上一首根本没反应」。放宽到 8s，起播后 buffering=true 会继续锁住。
      //   2) 45 秒绝对超时 → 防止任何异常把界面永久锁在缓存提示；
      //   3) 设备已停止 / 出错（且不是正在连接）→ 立即交回。
      if (showPending) {
        const age = Date.now() - pendingSince;
        if ((age > 8000 && !s.buffering) || age > 45000 ||
            (!s.playing && s.status !== 'connecting')) {
          setPending(false);
          showPending = false;
        }
      }
      if (showPending) {
        renderPendingSwitch(pendingName, pendingSong);
        if (window.__akuAudioSpec) window.__akuAudioSpec(null);
      } else {
        // r56：歌名 / 说明只有内容真变了才写，并带轻微淡入，避免每秒重设文本节点。
        setTextSwap($('musNowName'), song ? song.name : '未在播放');
        // M22-r32：规格行随状态一起刷（后端探测完成后 status 里才有 audio）。
        if (window.__akuAudioSpec) window.__akuAudioSpec(song ? s.audio : null);
        setTextSwap($('musNowDetail'), song
          ? ((song.singer || '未知歌手') + ' · ' + (PLAT[song.source] || song.source) + ' · ' + qualityLabel(song.quality))
          : '声音由 aku 设备喇叭输出，屏幕同步显示歌名与歌词');
        $('musState').textContent = s.playing
          ? (s.seeking ? ('跳转中 · 已定位到 ' + mmss(s.elapsed) + '，缓冲几秒后出声')
            : (s.buffering ? (cachePctText(s.cache_pct) + ' 时间暂停，就绪后出声')
              : (s.paused ? '已暂停' : '正在播放 · 设备喇叭')))
          : (s.active ? '播放结束 · 点「播放」继续' : '待机');
                setPauseBtn(!!(s.playing && !s.paused));
        curDuration = s.duration || 0;
        $('musDuration').textContent = curDuration ? mmss(curDuration) : '--:--';
        // r15：刚拖完进度条的两秒半内，可能还有「跳转前」发出的状态在回包
        // （请求早于 seek，响应晚于 seek）。这时不认离目标很远的时间，
        // 否则滑块先跳到新位置、又被旧时间拽回去，看着就是「拖了不同步」。
        const staleSeek = seekHoldAt && Date.now() - seekHoldAt < 2500 &&
          !s.buffering && !s.seeking &&
          Math.abs((Number(s.elapsed) || 0) - seekHoldPos) > 4;
        if (seeking) {
          // 拖动中：状态刷新不要抢滑块，只显示预览时间。
          $('musElapsed').textContent = mmss(curDuration * (parseInt($('musSeek').value, 10) / 1000));
        } else if (!staleSeek) {
          clockSync(s);
          renderClock();
        }
        if (song) renderLyrics(s);
      }
      statusBuffering = !!s.buffering;
      statusCachePct = s.cache_pct || 0;
      statusPlaying = !!s.playing;
      syncQueue(s);
      // r22：设备端自己衔接下一首时（Go 直连），控制端不经过 startIndex，
      // 这里补一次预解析，让下下首也有快路径。
      if (typeof s.index === 'number' && s.index !== lastAutoIndex) {
        lastAutoIndex = s.index;
        if (s.playing && playQueue.length) {
          setTimeout(() => prefetchAhead(playQueue.slice(), s.index,
            $('musQuality') ? $('musQuality').value : 'master'), 1500);
        }
      }
      // r19：缓存开始/结束时更新队列标签「缓存中 / 正在播放」；
      // r56：原地更新当前行，不再整表重建（保留列表滚动位置，也不闪）。
      if (mode === 'queue' && (prevCacheShown !== (statusBuffering || pendingSwitch) ||
          prevPctBucket !== Math.floor(statusCachePct / 10))) {
        if (!paintQueueNow()) renderResults(true);
      }
      // r4：多个控制端同时轮询 auto_next 时会重复推送下一首，改成设备端原子领取。
      // r40：刚点过停止的 2.5 秒内不接自动续播——WS 里可能还有停止前发出的
      // auto_next，领取 + 取链要几秒，正好造成"停了又自己响"。
      if (s.auto_next && Date.now() - lastStopAt > 2500) {
        const ep = stopEpoch;
        const got = await api('/api/music/advance', {});
        if (ep !== stopEpoch) return; // 领取期间用户点了停止，把这首丢掉
        if (got.ok && got.index >= 0) {
          queue = got.queue || queue;
          await startIndex(got.index, undefined, 1);
        }
      }
      if (s.error) msg('播放器：' + s.error);
    } catch (e) { /* 控制页没打开时静默 */ }
  }
  window.__akuMusicPush = applyStatus;
  // r41：诊断钩子。现场「上一首 / 下一首点了没反应」时，控制台执行
  // __akuMusicDebug() 就能看到下标、队列长度与切歌状态，不用猜。
  window.__akuMusicDebug = () => ({
    mode, queueLen: queue.length, first: queue[0] && queue[0].name,
    playIndex, curIndex, starting, pendingSwitch, pendingName,
    playQueueLen: playQueue.length, lastStopAt, stopEpoch,
    // M22-r13：歌词相关 —— 看「本地缓存了哪几首 / 当前曲有没有命中 / 上屏用的是哪份」
    lyricKeys: Object.keys(lyricMemo), lastLyricKey, pendingIdent,
    curSong: (queue[curIndex] || {}).name || '', pushedLyric,
  });

  /* ---------------- 音源管理 ---------------- */
  function renderSources() {
    const box = $('musSourceList');
    if (!sources.length) {
      box.innerHTML = '<div style="padding:8px 0;color:var(--dim)">暂无音源，可粘贴 URL 或上传 .js 文件</div>';
      return;
    }
    box.innerHTML = '<div style="display:flex;align-items:center;gap:8px;padding:2px 0 8px">' +
      '<span class="hint" style="flex:1">已就绪 ' + loaded.length + ' / 已安装 ' + sources.length +
      ' · 每 4 小时自动体检</span>' +
      '<button class="btn" data-musaudit="1" style="padding:3px 8px;font-size:11px">立即体检</button></div>' +
      sources.map(s => {
        const off = (srcStat[s.name] || {}).disabled;
        return '<div style="display:flex;align-items:center;gap:8px;padding:7px 0;border-bottom:1px solid #f2f5f9">' +
          '<div style="flex:1;min-width:0">' +
          '<div style="white-space:nowrap;overflow:hidden;text-overflow:ellipsis">' + esc(s.name) +
          (s.version ? ' <span class="hint">' + esc(s.version) + '</span>' : '') +
          (off && !s.enabled ? ' <span style="color:#c2740a;font-size:11px">已自动停用</span>' : '') + '</div>' +
          '<div class="hint" style="white-space:nowrap;overflow:hidden;text-overflow:ellipsis">' +
          esc((s.platforms || []).join(' / ')) + ' · ' + (s.size / 1024).toFixed(1) + ' KB' +
          (off && !s.enabled ? ' · ' + esc(off) : '') + '</div>' +
          '</div>' +
          '<button class="btn" data-mustoggle="' + esc(s.id) + '" style="padding:4px 8px">' +
          (s.enabled ? '停用' : '启用') + '</button>' +
          '<button class="btn" data-musdel="' + esc(s.id) + '" style="padding:4px 8px">删除</button>' +
          '</div>';
      }).join('');
    const auditBtn = box.querySelector('[data-musaudit]');
    if (auditBtn) auditBtn.onclick = () => { auditSources(true); };
    box.querySelectorAll('[data-mustoggle]').forEach(b => b.onclick = async () => {
      const s = sources.find(x => x.id === b.dataset.mustoggle);
      if (!s) return;
      // r16：手动「启用」时清掉自动停用记录与连败计数，重新给它一次机会
      if (!s.enabled) {
        if (srcStat[s.name]) { srcStat[s.name].streak = 0; srcStat[s.name].fail = 0; delete srcStat[s.name].disabled; saveSrcStat(); }
      }
      try { await api('/api/music/sources/toggle', { id: s.id, enabled: !s.enabled }); await loadSources(); }
      catch (e) { msg('操作失败：' + e.message); }
    });
    box.querySelectorAll('[data-musdel]').forEach(b => b.onclick = async () => {
      if (!confirm('删除这个音源？')) return;
      try { await api('/api/music/sources/delete', { id: b.dataset.musdel }); await loadSources(); }
      catch (e) { msg('删除失败：' + e.message); }
    });
  }

  async function loadSources() {
    try {
      const d = await api('/api/music/sources');
      sources = d.list || [];
      sourceFailStreak = 0; // 音源库变更后重新给自定义音源一次机会
      clearPrefetch(); // 音源变了，旧的择优结果失效
      renderSources();
      await loadScripts(sources);
      // r16：进页面 20 秒后做一轮音源体检（4 小时内只跑一次，且只查可疑源）。
      // 放在 20 秒后是为了避开首屏 + 正在进行的起播，别在用户刚点歌时抢带宽。
      setTimeout(() => { auditSources(false); }, 20000);
    } catch (e) { msg('音源列表加载失败：' + e.message); }
  }

  /* ---------------- 内置音源仓库（M21-r8） ---------------- */
  let repoList = [];
  function renderRepo() {
    const box = $('musRepoList');
    if (!box) return;
    if (!repoList.length) { box.innerHTML = '<div class="hint" style="padding:6px 0">点「加载仓库清单」查看</div>'; return; }
    let html = '', lastGroup = '';
    for (const it of repoList) {
      if (it.group !== lastGroup) {
        html += '<div style="padding:6px 0;color:var(--accent);font-weight:600">' + esc(it.group) + '</div>';
        lastGroup = it.group;
      }
      html += '<div style="display:flex;align-items:center;gap:8px;padding:5px 0;border-bottom:1px solid var(--line)">' +
        '<div style="flex:1;min-width:0;white-space:nowrap;overflow:hidden;text-overflow:ellipsis" title="' + esc(it.name) + '">' +
        esc(it.name) + (it.imported ? ' <span style="color:var(--accent)">✓已导入</span>' : '') + '</div>' +
        (it.imported ? '' : '<button class="btn" data-repo="'+esc(it.url)+'" style="padding:3px 8px;font-size:11px">导入</button>') +
        '</div>';
    }
    box.innerHTML = html;
    box.querySelectorAll('[data-repo]').forEach(b => b.onclick = async () => {
      b.disabled = true; b.textContent = '导入中…';
      msg('正在导入「' + (b.previousSibling ? b.previousSibling.textContent.trim() : '音源') + '」…');
      try {
        const d = await api('/api/music/sources/import-repo', { urls: [b.dataset.repo] });
        msg('导入完成：成功 ' + d.imported + '/' + d.total);
        await loadRepo(); await loadSources();
      } catch (e) { msg('导入失败：' + e.message); b.disabled = false; b.textContent = '导入'; }
    });
  }
  async function loadRepo() {
    try {
      const d = await api('/api/music/sources/repo');
      repoList = d.list || [];
      const done = repoList.filter(x => x.imported).length;
      const hint = $('musRepoHint');
      if (hint) hint.textContent = done + '/' + repoList.length + ' 已导入';
      renderRepo();
    } catch (e) { msg('仓库清单加载失败：' + e.message); }
  }

  /* ---------------- 浏览模式（r4 新增「播放列表」） ---------------- */
  const MODES = [['search', '搜索'], ['board', '排行榜'], ['playlist', '歌单'],
    ['queue', '播放列表'], ['recent', '最近'], ['favorite', '收藏']];
  function isLibraryMode() { return mode === 'recent' || mode === 'favorite'; }

  function renderModes() {
    const box = $('musModes');
    box.innerHTML = MODES.map(m =>
      '<button class="btn' + (m[0] === mode ? ' on' : '') + '" data-mode="' + m[0] +
      '" style="padding:4px 10px;font-size:11px">' + m[1] + '</button>').join('');
    box.querySelectorAll('[data-mode]').forEach(b => b.onclick = () => setMode(b.dataset.mode));
  }

  // paintMode 只画 DOM，不发请求、不回写快照；applyUI 用它复现别的控制端的界面。
  function paintMode() {
    renderModes();
    $('musSearchRow').style.display = mode === 'search' ? '' : 'none';
    $('musBoardPanel').style.display = mode === 'board' ? '' : 'none';
    $('musPlaylistPanel').style.display = mode === 'playlist' ? '' : 'none';
    $('musLibClearBtn').style.display = (isLibraryMode() || mode === 'queue') ? '' : 'none';
    $('musLibClearBtn').textContent = mode === 'queue' ? '清空队列' : '清空';
    $('musPlayAllBtn').textContent = mode === 'queue' ? '从头播放' : '播放整列';
    if (isLibraryMode() || mode === 'queue') $('musPlatforms').innerHTML = '';
  }

  function setMode(m) {
    mode = m;
    results = [];
    browseKind = 'none';
    browseRef = null;
    browsePage = 1; browseTotal = 0; browseLoader = null; browseHasMore = false;
    libraryTotal = 0;
    paintMode();
    renderResults();
    moreVisible(false);
    renderPager();
    if (m === 'search') { curPlatform = 'all'; resultTitle('歌曲列表'); }
    else if (m === 'board') resultTitle('选一个榜单');
    else if (m === 'playlist') resultTitle('选一张歌单');
    else if (m === 'queue') resultTitle('播放列表 · 设备端当前队列');
    else resultTitle(m === 'recent' ? '最近播放（最多 1000 首）' : '我的收藏');
    loadPlatforms();
    if (m === 'board') loadBoards();
    if (m === 'playlist') { loadTags(); loadPlaylists(); }
    if (isLibraryMode()) loadLibrary(1);
    if (m === 'queue') fetchStatus();
    saveUI();
  }

  function currentChartPlatform() {
    return mode === 'board' ? boardSource : playlistSource;
  }

  function paintPlatforms() {
    const want = mode === 'search' ? curPlatform : currentChartPlatform();
    const box = $('musPlatforms');
    box.innerHTML = platformDefs.map(p =>
      '<button class="btn' + (p.code === want ? ' on' : '') + '" data-musp="' + esc(p.code) +
      '"' + (p.ok === false ? ' disabled title="暂不可用"' : '') +
      ' style="padding:4px 9px;font-size:11px">' + esc(p.name) + '</button>').join('');
    box.querySelectorAll('[data-musp]').forEach(b => b.onclick = () => {
      const code = b.dataset.musp;
      if (mode === 'search') {
        curPlatform = code;
        paintPlatforms();
        if ($('musKeyword').value.trim()) doSearch();
        else saveUI();
      } else if (mode === 'board') {
        boardSource = code; activeBoard = -1;
        paintPlatforms(); loadBoards();
      } else {
        playlistSource = code; plTag = ''; activePlaylist = -1;
        paintPlatforms(); loadTags(); loadPlaylists();
      }
    });
  }

  async function loadPlatforms(quiet) {
    // 最近 / 收藏 / 播放列表是设备端本地列表，不需要平台筛选按钮。
    if (isLibraryMode() || mode === 'queue') {
      platformDefs = [];
      $('musPlatforms').innerHTML = '';
      if (!quiet) saveUI();
      return;
    }
    let defs = [];
    if (mode === 'search') {
      try { const d = await api('/api/music/platforms'); defs = d.list || []; }
      catch (e) { return; }
    } else {
      if (!chartPlatforms.board.length) {
        try {
          const d = await api('/api/music/chart/platforms');
          chartPlatforms = { board: d.board || [], playlist: d.playlist || [] };
        } catch (e) { return; }
      }
      const src = mode === 'board' ? chartPlatforms.board : chartPlatforms.playlist;
      defs = (src || []).map(p => ({ code: p.code, name: p.name, ok: true }));
    }
    platformDefs = defs.map(p => ({ code: p.code, name: p.name, ok: p.ok !== false }));
    paintPlatforms();
    if (!quiet) saveUI();
  }

  function paintBoards() {
    const box = $('musBoardList');
    box.innerHTML = boards.map((b, i) =>
      '<button class="btn' + (i === activeBoard ? ' on' : '') + '" data-board="' + i +
      '" style="padding:4px 9px;font-size:11px">' + esc(b.name) + '</button>').join('');
    box.querySelectorAll('[data-board]').forEach(el => el.onclick = () => {
      activeBoard = parseInt(el.dataset.board, 10);
      paintBoards();
      loadBoardSongs(boards[activeBoard]);
    });
  }

  async function loadBoards(quiet) {
    const box = $('musBoardList');
    box.innerHTML = '<span class="hint">榜单加载中…</span>';
    try {
      const d = await api('/api/music/leaderboard/boards?source=' + encodeURIComponent(boardSource));
      if (!d.ok) throw new Error(d.error);
      boards = d.list || [];
      activeBoard = -1;
      paintBoards();
      msg((PLAT[boardSource] || boardSource) + ' · ' + boards.length + ' 个榜单，点榜单名加载歌曲');
      if (!quiet) saveUI();
    } catch (e) {
      box.innerHTML = '<span class="hint">榜单加载失败：' + esc(e.message) + '</span>';
    }
  }

  // 榜单 / 歌单歌曲都塞进 results，直接复用搜索结果的播放队列逻辑。
  async function loadBoardSongs(b, page) {
    if (!b) return;
    page = page || 1;
    msg('正在加载《' + b.name + '》' + (page > 1 ? ' 第 ' + page + ' 页' : '') + '…');
    try {
      const d = await api('/api/music/leaderboard/list?source=' + encodeURIComponent(boardSource) +
        '&bangid=' + encodeURIComponent(b.bangid) + '&limit=' + PAGE_SIZE + '&page=' + page);
      if (!d.ok) throw new Error(d.error);
      const list = d.list || [];
      // r22：翻页模式——列表只保留当前页，不再累加。
      results = list;
      browseKind = 'board';
      browseRef = { bangid: b.bangid, name: b.name, source: boardSource };
      browsePage = page;
      browseTotal = d.total || results.length;
      browseLoader = pg => loadBoardSongs(b, pg);
      renderResults();
      const title = d.name || b.name;
      resultTitle('排行榜 · ' + (PLAT[boardSource] || boardSource) + ' · ' + title +
        ' · 第 ' + page + ' 页 / 共 ' + browseTotal + ' 首');
      moreVisible(false);
      renderPager();
      msg('《' + title + '》第 ' + page + ' 页 · ' + results.length + ' 首，点「播放」推送到设备');
      saveUI();
    } catch (e) { msg('榜单加载失败：' + e.message); }
  }

  function paintTags() {
    const box = $('musPlaylistTags');
    box.style.display = tags.length > 1 ? '' : 'none';
    box.innerHTML = tags.map(t =>
      '<button class="btn' + (String(t.id) === String(plTag) ? ' on' : '') + '" data-tag="' + esc(t.id) +
      '" style="padding:3px 8px;font-size:11px">' + esc(t.name) + '</button>').join('');
    box.querySelectorAll('[data-tag]').forEach(el => el.onclick = () => {
      plTag = el.dataset.tag;
      paintTags();
      loadPlaylists();
    });
  }

  async function loadTags(quiet) {
    const box = $('musPlaylistTags');
    try {
      const d = await api('/api/music/songList/tags?source=' + encodeURIComponent(playlistSource));
      tags = d.list || [];
      paintTags();
      if (!quiet) saveUI();
    } catch (e) { box.innerHTML = ''; }
  }

  function renderPlaylists() {
    const box = $('musPlaylistList');
    if (!playlists.length) {
      box.innerHTML = '<div style="padding:10px;color:var(--dim)">没有歌单</div>';
      return;
    }
    box.innerHTML = playlists.map((p, i) =>
      '<div style="display:flex;align-items:center;gap:8px;padding:7px 0;border-bottom:1px solid #f2f5f9">' +
      (p.pic ? '<img src="' + esc(p.pic) + '" onerror="this.remove()" ' +
        'style="width:36px;height:36px;object-fit:cover;border-radius:4px;flex:none">' : '') +
      '<div style="flex:1;min-width:0">' +
      '<div style="white-space:nowrap;overflow:hidden;text-overflow:ellipsis">' + esc(p.name) + '</div>' +
      '<div class="hint" style="white-space:nowrap;overflow:hidden;text-overflow:ellipsis">' +
      esc(p.author || '') + ' · ' + (p.count || 0) + ' 首 · ' + esc(PLAT[p.__source] || p.__source) + '</div>' +
      '</div><button class="btn' + (i === activePlaylist ? ' on' : '') + '" data-pl="' + i +
      '" style="flex:none;padding:4px 9px">打开</button></div>').join('');
    box.querySelectorAll('[data-pl]').forEach(el => el.onclick = () => {
      activePlaylist = parseInt(el.dataset.pl, 10);
      renderPlaylists();
      loadPlaylistSongs(playlists[activePlaylist]);
    });
  }

  async function loadPlaylists(quiet) {
    const box = $('musPlaylistList');
    box.innerHTML = '<div style="padding:10px;color:var(--dim)">歌单加载中…</div>';
    try {
      const kw = ($('musPlaylistKeyword').value || '').trim();
      let d, src;
      if (kw) {
        // 歌单搜索统一走网易云公开接口，结果要标记成 wy 才能正确取链。
        d = await api('/api/music/songList/search?text=' + encodeURIComponent(kw) + '&page=1&limit=50');
        src = 'wy';
      } else {
        // r41：一屏只给 20 张太少，找不到想听的那类；面板本身可滚动，给 50 张。
        d = await api('/api/music/songList/list?source=' + encodeURIComponent(playlistSource) +
          '&tagId=' + encodeURIComponent(plTag) + '&sortId=' + encodeURIComponent(plSort) +
          '&page=1&limit=50');
        src = d.source || playlistSource;
      }
      if (!d.ok) throw new Error(d.error);
      playlists = (d.list || []).map(p => Object.assign({}, p, { __source: src }));
      activePlaylist = -1;
      renderPlaylists();
      resultTitle(kw ? ('歌单搜索 · ' + playlists.length + ' 张（网易云）')
        : ((PLAT[src] || src) + ' · ' + (d.total || playlists.length) + ' 张歌单，显示前 ' + playlists.length + ' 张'));
      msg('点「打开」加载歌单内歌曲');
      if (!quiet) saveUI();
    } catch (e) {
      box.innerHTML = '<div style="padding:10px;color:var(--dim)">歌单加载失败：' + esc(e.message) + '</div>';
    }
  }

  async function loadPlaylistSongs(p, page) {
    if (!p) return;
    page = page || 1;
    const src = p.__source || playlistSource;
    msg('正在打开歌单《' + p.name + '》…');
    try {
      const d = await api('/api/music/songList/detail?source=' + encodeURIComponent(src) +
        '&id=' + encodeURIComponent(p.id) + '&limit=' + PAGE_SIZE + '&page=' + page);
      if (!d.ok) throw new Error(d.error);
      const list = d.list || [];
      // r22：翻页模式（单页 50 条），不再累加。
      results = list;
      browseKind = 'playlist';
      browseRef = { id: p.id, name: p.name, source: src };
      browsePage = page;
      browseTotal = d.total || results.length;
      browseLoader = pg => loadPlaylistSongs(p, pg);
      renderResults();
      const title = (d.info && d.info.name) || p.name;
      resultTitle('歌单 · ' + (PLAT[src] || src) + ' · ' + title +
        ' · 第 ' + page + ' 页 / 共 ' + browseTotal + ' 首');
      moreVisible(false);
      renderPager();
      msg('《' + title + '》第 ' + page + ' 页 · ' + results.length + ' 首');
      saveUI();
    } catch (e) { msg('歌单加载失败：' + e.message); }
  }

  /* ---------------- 最近播放 / 收藏（M21-r3，数据存在设备端） ---------------- */
  function libraryType() { return mode === 'favorite' ? 'favorite' : 'recent'; }

  async function loadFavKeys() {
    try {
      const d = await api('/api/music/library/keys?type=favorite');
      favKeys = new Set(d.keys || []);
      if (typeof d.lib_rev === 'number') libRev = d.lib_rev;
    } catch (e) { /* 控制页刚打开时静默 */ }
  }

  // quiet=true 表示由别的控制端同步过来后补数据，不回写快照，避免同步来回打乒乓球。
  async function loadLibrary(page, quiet) {
    page = page || 1;
    const type = libraryType();
    const box = $('musResults');
    if (page === 1) box.innerHTML = '<div style="padding:14px;color:var(--dim)">列表加载中…</div>';
    try {
      const d = await api('/api/music/library?type=' + type +
        '&limit=100&offset=' + ((page - 1) * 100));
      if (!d.ok) throw new Error(d.error || '读取失败');
      const list = d.list || [];
      results = page === 1 ? list : results.concat(list);
      libraryTotal = d.total || results.length;
      browseKind = 'library';
      browseRef = { type: type };
      browsePage = page;
      browseTotal = libraryTotal;
      browseLoader = pg => loadLibrary(pg);
      renderResults();
      moreVisible(results.length < libraryTotal);
      renderPager();
      resultTitle((type === 'recent' ? '最近播放' : '我的收藏') + ' · ' + libraryTotal + ' 首' +
        (type === 'recent' ? '（上限 1000）' : '') + ' / 已载入 ' + results.length);
      msg(list.length ? '点「播放」推送到设备，点 ♥ 管理收藏'
        : (type === 'recent' ? '还没有播放记录' : '还没有收藏歌曲'));
      if (!quiet) saveUI();
    } catch (e) {
      box.innerHTML = '<div style="padding:14px;color:var(--dim)">列表加载失败：' +
        esc(e.message) + '</div>';
      msg('列表加载失败：' + e.message);
    }
  }

  async function toggleFav(i) {
    const s = currentList()[i];
    if (!s) return;
    const key = songKey(s);
    const had = favKeys.has(key);
    try {
      const d = await api('/api/music/library/' + (had ? 'remove' : 'add'),
        had ? { type: 'favorite', key } : { type: 'favorite', song: s });
      if (!d.ok) throw new Error(d.error || '操作失败');
      if (had) favKeys.delete(key); else favKeys.add(key);
      if (mode === 'favorite' && had) {
        results.splice(i, 1);
        libraryTotal = Math.max(0, libraryTotal - 1);
        resultTitle('我的收藏 · ' + libraryTotal + ' 首 / 已载入 ' + results.length);
      }
      renderResults();
      msg((had ? '已取消收藏：' : '已收藏：') + s.name);
    } catch (e) { msg('收藏操作失败：' + e.message); }
  }

  /* ---------------- 进度条拖动（M21-r3 / M22-r15） ---------------- */
  function showSeekPreview() {
    seekDragging = true;
    const ratio = Math.max(0, Math.min(1, parseInt($('musSeek').value, 10) / 1000));
    $('musProgress').style.width = (ratio * 100) + '%';
    $('musElapsed').textContent = mmss(ratio * curDuration);
  }
  async function commitSeek() {
    const ratio = Math.max(0, Math.min(1, parseInt($('musSeek').value, 10) / 1000));
    seeking = false;
    seekDragging = false;
    if (seekBusy) return;
    if (!curDuration) { msg('当前歌曲时长未知，无法跳转'); fetchStatus(); return; }
    seekBusy = true;
    const pos = Math.max(0, Math.min(curDuration - 0.5, ratio * curDuration));
    // r15：本地先落位到目标。设备要按新起点重新拉流，1~3 秒才出声；这段时间
    // 时间冻结在目标位置（与设备 buffering 语义一致），不让进度条自己往前跑。
    clockPos = pos; clockDur = curDuration; clockAt = Date.now();
    clockPlaying = true; clockPaused = false; clockBuffering = true;
    seekHoldAt = Date.now(); seekHoldPos = pos;
    renderClock();
    try {
      const d = await api('/api/music/seek', { pos });
      if (!d.ok) throw new Error(d.error || '跳转失败');
      msg('已跳转到 ' + mmss(pos) + '（设备重新拉流，缓冲几秒后出声，进度会先停在新位置）');
    } catch (e) { msg('跳转失败：' + e.message); }
    finally { seekBusy = false; fetchStatus(); }
  }

  /* ---------------- 跨控制端界面状态同步（M21-r4） ---------------- */
  function rebuildLoader() {
    // 别的控制端拿到快照后，「加载更多」要能接着原来的榜单 / 歌单 / 列表翻页。
    if (browseKind === 'board' && browseRef) {
      const b = { bangid: browseRef.bangid, name: browseRef.name };
      return pg => loadBoardSongs(b, pg);
    }
    if (browseKind === 'playlist' && browseRef) {
      const p = { id: browseRef.id, name: browseRef.name, __source: browseRef.source };
      return pg => loadPlaylistSongs(p, pg);
    }
    if (browseKind === 'library') return pg => loadLibrary(pg);
    if (browseKind === 'search' && browseRef) return pg => doSearch(pg);
    return null;
  }

  function collectUI() {
    return {
      mode: mode,
      keyword: $('musKeyword').value,
      platform: curPlatform,
      quality: $('musQuality').value,
      board_source: boardSource,
      playlist_source: playlistSource,
      playlist_keyword: $('musPlaylistKeyword').value,
      pl_tag: plTag,
      pl_sort: plSort,
      boards: boards,
      playlists: playlists,
      tags: tags,
      platforms: platformDefs,
      active_board: activeBoard,
      active_playlist: activePlaylist,
      results: results,
      result_title: $('musResultTitle').textContent,
      browse_kind: browseKind,
      browse_ref: browseRef,
      browse_page: browsePage,
      browse_total: browseTotal,
      scroll_top: Math.round($('musResults').scrollTop || 0),
      lyrics_open: !!$('musLyricsBox').open
    };
  }

  function saveUI() {
    if (applying) return;                 // 正在套用别人的快照，别回写造成来回同步
    clearTimeout(saveTimer);
    saveTimer = setTimeout(async () => {
      const ui = collectUI();
      const json = JSON.stringify(ui);
      if (json === lastSaved) return;    // 状态没变（比如只是轮询刷新）不重复提交
      lastSaved = json;
      const seq = ++saveSeq;
      try {
        const d = await api('/api/music/ui', { client: CLIENT, ui: ui });
        if (d.ok && seq === saveSeq && d.rev > uiRev) uiRev = d.rev;
      } catch (e) { /* 网络抖动时下次状态变化再补 */ }
    }, 250);
  }

  function applyUI(ui) {
    applying = true;
    try {
      mode = ui.mode || 'search';
      curPlatform = ui.platform || 'all';
      boardSource = ui.board_source || 'wy';
      playlistSource = ui.playlist_source || 'wy';
      plTag = ui.pl_tag || '';
      plSort = ui.pl_sort || 'hot';
      $('musKeyword').value = ui.keyword || '';
      $('musPlaylistKeyword').value = ui.playlist_keyword || '';
      $('musPlaylistSort').value = plSort;
      $('musQuality').value = ui.quality || 'master';
      boards = ui.boards || [];
      playlists = ui.playlists || [];
      tags = ui.tags || [];
      platformDefs = ui.platforms || [];
      activeBoard = typeof ui.active_board === 'number' ? ui.active_board : -1;
      activePlaylist = typeof ui.active_playlist === 'number' ? ui.active_playlist : -1;
      results = ui.results || [];
      browseKind = ui.browse_kind || 'none';
      browseRef = ui.browse_ref || null;
      browsePage = ui.browse_page || 1;
      browseTotal = ui.browse_total || 0;
      libraryTotal = isLibraryMode() ? browseTotal : 0;
      browseLoader = rebuildLoader();

      if (isLibraryMode() || mode === 'queue') platformDefs = [];
      paintMode();
      paintPlatforms();
      paintBoards();
      paintTags();
      renderPlaylists();
      resultTitle(ui.result_title || '歌曲列表');
      moreVisible(mode !== 'queue' && browseKind !== 'none' && results.length < browseTotal);
      renderPager();
      renderResults();
      ignoreScrollUntil = Date.now() + 800;
      $('musResults').scrollTop = ui.scroll_top || 0;
      $('musLyricsBox').open = !!ui.lyrics_open;
      // 快照里没带的静态清单（平台 / 榜单 / 分类 / 歌单）补一次，但都不回写，
      // 避免两端互相把同一份数据当成「新状态」来回同步。
      if (!isLibraryMode() && mode !== 'queue' && !platformDefs.length) loadPlatforms(true);
      if (mode === 'board' && !boards.length) loadBoards(true);
      if (mode === 'playlist') {
        if (!tags.length) loadTags(true);
        if (!playlists.length) loadPlaylists(true);
      }
      if (isLibraryMode() && !results.length && browseTotal > 0) loadLibrary(1, true);
      if (mode === 'queue') fetchStatus();
    } finally {
      applying = false;
    }
  }

  async function fetchUI(first) {
    try {
      const d = await api('/api/music/ui?rev=' + uiRev + '&client=' + encodeURIComponent(CLIENT));
      if (!d.ok) return null;
      if (d.rev > uiRev) uiRev = d.rev;
      if (typeof d.lib_rev === 'number') {
        if (first) libRev = d.lib_rev;
        else if (d.lib_rev !== libRev) {
          libRev = d.lib_rev;
          await loadFavKeys();
          if (isLibraryMode()) loadLibrary(1, true);
        }
      }
      if (first) return d.changed && d.ui ? d.ui : null;
      // 自己提交的回显只更新 rev；只有别的控制端改过才整体套用。
      if (d.changed && d.ui && d.by !== CLIENT) applyUI(d.ui);
      return null;
    } catch (e) { return null; }
  }

  /* ---------------- 事件绑定 ---------------- */
  $('musKeyword').addEventListener('keydown', e => { if (e.key === 'Enter') doSearch(); });
  $('musKeyword').addEventListener('input', () => saveUI());
  $('musPlaylistKeyword').addEventListener('input', () => saveUI());
  $('musSearchBtn').onclick = () => doSearch(1);
  // r41：队列为空 / 到头了都要有反馈，不能点了像没反应；到头循环与机身按键一致。
  // 切歌请求还没落地时（pendingSwitch），设备端 playIndex 仍是上一首，
  // 这时要以本地已提交的目标曲 curIndex 为基准，否则连点两下会重复同一首。
  function switchBase() {
    if (pendingSwitch && curIndex >= 0) return curIndex;
    return Math.max(0, playIndex >= 0 ? playIndex : curIndex);
  }
  // r19：下一曲 / 上一曲失败不再停在原来那首，而是按同方向继续找，
  // 直到找到能播的（绕完一整圈仍没有才报错）。
  $('musPrevBtn').onclick = () => {
    if (!queue.length) { msg('播放列表是空的：先搜索或打开歌单'); return; }
    startIndex((switchBase() - 1 + queue.length) % queue.length, undefined, -1);
  };
  $('musNextBtn').onclick = () => {
    if (!queue.length) { msg('播放列表是空的：先搜索或打开歌单'); return; }
    startIndex((switchBase() + 1) % queue.length, undefined, 1);
  };
  $('musPauseBtn').onclick = async () => {
    // r22：播完之后按钮是「继续」——从设备队列当前这首重新解析起播。
    if (!statusPlaying && !pendingSwitch && playQueue.length) {
      const i = playIndex >= 0 && playIndex < playQueue.length ? playIndex : 0;
      startIndex(i, playQueue.slice());
      return;
    }
    try { const d = await api('/api/music/pause', {}); if (!d.ok) msg(d.error); else fetchStatus(); }
    catch (e) { msg('操作失败：' + e.message); }
  };
  $('musStopBtn').onclick = async () => {
    const btn = $('musStopBtn');
    if (btn.dataset.busy === '1') return;   // 连点只发一次请求
    btn.dataset.busy = '1';
    // r40：先把界面切到「已停止」，不等网络返回。
    // 单核设备上停止请求可能被解码线程拖到几百毫秒，等返回再变界面
    // 会让人觉得"点了没反应"，然后再点一次。
    stopEpoch++;
    lastStopAt = Date.now();
    setPending(false);
    statusPlaying = false;
    statusBuffering = false;
    statusCachePct = 0;
    $('musState').textContent = '已停止';
    setPauseBtn(false);
    $('musProgress').style.width = '0%';
    $('musElapsed').textContent = '00:00';
    $('musSeek').value = '0';
    try {
      const d = await api('/api/music/stop', {});
      if (!d.ok) throw new Error(d.error || '停止失败');
    } catch (e) {
      msg('操作失败：' + e.message);
    } finally {
      setTimeout(() => { delete btn.dataset.busy; }, 400);
      fetchStatus();   // 以设备真实状态为准（失败时也靠它把界面纠正回来）
    }
  };
  $('musSourceImportBtn').onclick = async () => {
    const url = $('musSourceUrl').value.trim();
    if (!url) { msg('请填写音源 URL'); return; }
    msg('正在导入音源…');
    try {
      const d = await api('/api/music/sources/import', { url });
      if (!d.ok) throw new Error(d.error);
      $('musSourceUrl').value = '';
      msg('已导入：' + d.source.name);
      await loadSources();
    } catch (e) { msg('导入失败：' + e.message); }
  };
  $('musSourceUploadBtn').onclick = async () => {
    const f = $('musSourceFile').files[0];
    if (!f) { msg('请选择 .js 文件'); return; }
    try {
      const d = await api('/api/music/sources/import', { name: f.name, script: await f.text() });
      if (!d.ok) throw new Error(d.error);
      msg('已导入：' + d.source.name);
      await loadSources();
    } catch (e) { msg('导入失败：' + e.message); }
  };

  $('musRepoLoadBtn').onclick = () => loadRepo();
  $('musRepoImportAllBtn').onclick = async () => {
    const btn = $('musRepoImportAllBtn');
    btn.disabled = true; btn.textContent = '导入中…';
    msg('正在从 ikun 仓库批量导入音源，请稍候…');
    try {
      const d = await api('/api/music/sources/import-repo', {});
      msg('批量导入完成：成功 ' + d.imported + '/' + d.total + '，可在上方按需启用');
      await loadRepo(); await loadSources();
    } catch (e) { msg('批量导入失败：' + e.message); }
    finally { btn.disabled = false; btn.textContent = '一键导入未导入的'; }
  };
  $('musPlaylistSearchBtn').onclick = () => loadPlaylists();
  $('musPlaylistKeyword').addEventListener('keydown', e => { if (e.key === 'Enter') loadPlaylists(); });
  $('musPlaylistSort').onchange = () => { plSort = $('musPlaylistSort').value; loadPlaylists(); };
  // r20：音质选择即时保存；取链仍从所选档位往下找，所以选最高档最省心。
  $('musQuality').onchange = () => {
    clearPrefetch();
    saveUI();
    const sel = $('musQuality');
    const label = (sel.selectedOptions && sel.selectedOptions[0] ? sel.selectedOptions[0].textContent : sel.value);
    msg('音质已设为 ' + label + ' · 音源没有这一档时自动向下找（下一首生效）');
  };
  $('musLyricsBox').addEventListener('toggle', () => {
    // applyUI 里设置 .open 也会异步派发 toggle，别把它当成用户操作回写。
    if (applying || Date.now() < ignoreScrollUntil) return;
    saveUI();
  });
  $('musResults').addEventListener('scroll', () => {
    if (Date.now() < ignoreScrollUntil) return;  // applyUI 恢复滚动位置不算用户操作
    saveUI();
  });
  $('musPlayAllBtn').onclick = () => {
    if (mode === 'queue') {
      if (playQueue.length) startIndex(0);
      else msg('播放队列为空：先搜索 / 打开歌单，再点「播放整列」');
    } else if (results.length) playAt(0);
    else msg('先搜索歌曲，或打开一个榜单 / 歌单');
  };
  $('musMoreBtn').onclick = async () => {
    if (!browseLoader || moreBusy) return;
    moreBusy = true;
    $('musMoreBtn').disabled = true;
    try { await browseLoader(browsePage + 1); }
    finally { moreBusy = false; $('musMoreBtn').disabled = false; }
  };
  // r22：结果区下方翻页（上一页 / 下一页），歌单与搜索都是单页 50 条。
  // 元素可能不存在（浏览器缓存了旧页面）：缺少时静默跳过，不要打断后面的绑定。
  if ($('musPagePrev')) $('musPagePrev').onclick = () => goPage(-1);
  if ($('musPageNext')) $('musPageNext').onclick = () => goPage(1);
  // r22：整列加入播放列表（不打断当前播放），行内「＋」是单曲入队。
  if ($('musQueueAllBtn')) $('musQueueAllBtn').onclick = () => addListToQueue();

  // 进度条：拖动时只本地预览，松手后一次性把目标秒数发给设备，
  // 避免每移动一像素就重启一次播放进程。
  const seekEl = $('musSeek');
  seekEl.addEventListener('input', () => { seeking = true; showSeekPreview(); });
  seekEl.addEventListener('change', commitSeek);
  // 按下就停止本地时钟刷新滑块：range 在「按下但还没移动」时不会派发 input，
  // 5Hz 的插值会把滑块推走半格，手感发飘。
  seekEl.addEventListener('pointerdown', () => { seekDragging = true; });
  seekEl.addEventListener('pointerup', () => {
    // 点了但值没变时浏览器不派发 change，兜底退出预览态。
    setTimeout(() => {
      seekDragging = false;
      if (seeking && !seekBusy) { seeking = false; fetchStatus(); }
    }, 80);
  });
  seekEl.addEventListener('pointercancel', () => { seekDragging = false; seeking = false; fetchStatus(); });

  $('musLibClearBtn').onclick = async () => {
    if (mode === 'queue') { clearQueue(); return; }
    const type = libraryType();
    if (!confirm(type === 'favorite' ? '清空全部收藏？' : '清空最近播放记录？')) return;
    try {
      const d = await api('/api/music/library/clear', { type });
      if (!d.ok) throw new Error(d.error || '清空失败');
      if (type === 'favorite') favKeys.clear();
      results = []; libraryTotal = 0; browseLoader = null; browseTotal = 0;
      renderResults();
      moreVisible(false);
      renderPager();
      resultTitle(type === 'favorite' ? '我的收藏 · 0 首' : '最近播放 · 0 首（上限 1000）');
      msg(type === 'favorite' ? '收藏已清空' : '最近播放已清空');
      saveUI();
    } catch (e) { msg('清空失败：' + e.message); }
  };

  (async () => {
    await loadFavKeys();                 // 先拿到收藏状态，♥ 才不会闪一下
    const shared = await fetchUI(true); // 先看设备端有没有别的控制端留下的界面
    if (shared) applyUI(shared);
    else setMode('search');             // 全新设备：建立第一份快照
    // r38：20 个音源脚本一次性下完是首屏最大的一笔开销，音乐页没打开就先不加载；
    // 用户切到音乐页时再由 __akuMusicWake 补齐（深链接 #music 直接进也照常加载）。
    const ensureLoaded = () => {
      if (musicLoaded) return;
      musicLoaded = true;
      loadSources();
    };
    window.__akuMusicWake = () => { ensureLoaded(); fetchStatus(); fetchUI(false); };
    if (musicTabOn()) ensureLoaded();
    fetchStatus();
    setInterval(() => {
      if (document.hidden) return;
      // r39：音乐页开着时由 WS 每秒推 music；只有 WS 不可用才自己拉。
      if (musicTabOn()) { if (!liveHas('music')) fetchStatus(); return; }
      // r15：大卡在其它页面也看得见，WS 订阅了就直接等推送（1 秒一条），
      // HTTP 只做断线兜底。原来这里固定 3 秒一次，大卡时间就是「三秒一跳」。
      if (!musicActive) return;
      if (liveHas('music')) return;
      if (Date.now() - lastBgSync > 3000) { lastBgSync = Date.now(); fetchStatus(); }
    }, 1000);
    // r15：进度条按本地时钟插值到 5Hz —— 状态快照是锚点，不是最终显示值。
    // 屏幕是 10fps 连续走字，网页也连续走，两边才看着同步；只在音乐大卡
    // 真正可见、且窗口在前台时跑。
    setInterval(() => {
      if (document.hidden || seeking || seekDragging) return;
      if ($('musHero').hidden || $('playerMusCtl').hidden) return;
      renderClock();
    }, 200);
    // 跨端界面同步（滚动位置/音质等）：WS 推「rev 变了」才取一次快照，
    // 原来是每秒发一个 ?rev=N 的空请求。自己提交的改动直接记版本，连快照都不用取。
    window.__akuMusicUI = function (m) {
      if (document.hidden || !musicTabOn()) return;
      if (m && m.by === CLIENT && m.rev > uiRev && m.lib_rev === libRev) { uiRev = m.rev; return; }
      fetchUI(false);
    };
    setInterval(() => {
      if (document.hidden || !musicTabOn() || liveHas('ui')) return;
      fetchUI(false);
    }, 1000);
  })();
})();
