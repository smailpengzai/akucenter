// Package netcfg 采集本机网络信息，并提供配网（扫描 / 连接 / 忘记）能力。
//
// 设备上的 wlan0 由 NetworkManager 托管（wpa_supplicant 只是它的后端），
// 所以这里统一走 nmcli，不再自己拼 wpa_supplicant.conf —— 手写配置容易和
// NM 的 profile 打架，重启后还会被覆盖。采集细节（信号 / 速率 / 信道）
// nmcli 给不了，从 `iw dev wlan0 link` 读。
package netcfg

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Iface 是联网用的无线网卡。这台设备只有这一块（BCM43430）。
const Iface = "wlan0"

// Link 是 `nmcli dev status` 里的一行设备。
type Link struct {
	Name  string `json:"name"`
	Type  string `json:"type"`
	State string `json:"state"`
	Conn  string `json:"conn"`
}

// Status 是「网络」页顶部那张概览卡要用的全部数据。
type Status struct {
	Available bool     `json:"available"`
	Reason    string   `json:"reason,omitempty"`
	Hostname  string   `json:"hostname"`
	Iface     string   `json:"iface"`
	State     string   `json:"state"` // connected / disconnected / unavailable
	SSID      string   `json:"ssid"`
	BSSID     string   `json:"bssid"`
	Security  string   `json:"security"`
	IP        string   `json:"ip"`
	Prefix    int      `json:"prefix"`
	Gateway   string   `json:"gateway"`
	DNS       []string `json:"dns"`
	IPv6      []string `json:"ipv6"`
	MAC       string   `json:"mac"`
	SignalDBM int      `json:"signal_dbm"`
	Quality   int      `json:"quality"` // 0~100
	FreqMHz   int      `json:"freq_mhz"`
	Channel   int      `json:"channel"`
	Band      string   `json:"band"`
	WidthMHz  int      `json:"width_mhz"`
	TxMbps    float64  `json:"tx_mbps"`
	RxMbps    float64  `json:"rx_mbps"`
	RxBytes   uint64   `json:"rx_bytes"`
	TxBytes   uint64   `json:"tx_bytes"`
	RxRate    float64  `json:"rx_rate"` // 字节/秒
	TxRate    float64  `json:"tx_rate"`
	Links     []Link   `json:"links"`
}

// AP 是一条扫描结果。
type AP struct {
	SSID     string `json:"ssid"`
	BSSID    string `json:"bssid"`
	Signal   int    `json:"signal"`
	FreqMHz  int    `json:"freq_mhz"`
	Channel  int    `json:"channel"`
	Band     string `json:"band"`
	Security string `json:"security"`
	Open     bool   `json:"open"`
	Active   bool   `json:"active"`
	Saved    bool   `json:"saved"`
}

// SavedNet 是一条已配置（NM profile）的无线网络。
type SavedNet struct {
	Name        string `json:"name"`
	UUID        string `json:"uuid"`
	SSID        string `json:"ssid"`
	Autoconnect bool   `json:"autoconnect"`
	Active      bool   `json:"active"`
}

/* ---------------- nmcli 调用 ---------------- */

func nmcliPath() string {
	for _, p := range []string{"/usr/bin/nmcli", "/bin/nmcli", "/usr/sbin/nmcli"} {
		if _, err := os.Stat(p); err == nil {
			return p
		}
	}
	return "nmcli"
}

func run(timeout time.Duration, name string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	out, err := exec.CommandContext(ctx, name, args...).CombinedOutput()
	s := string(out)
	if err != nil {
		msg := strings.TrimSpace(s)
		if msg == "" {
			msg = err.Error()
		}
		return s, errors.New(msg)
	}
	return s, nil
}

func nmcli(timeout time.Duration, args ...string) (string, error) {
	return run(timeout, nmcliPath(), args...)
}

// splitTerse 切 nmcli -t 的输出行。值里的 ':' 会被转义成 "\:"，这里按转义还原，
// 否则 SSID / BSSID 里的冒号会把一行的字段数搞乱（BSSID 天生带 5 个冒号）。
func splitTerse(line string) []string {
	var out []string
	var b strings.Builder
	esc := false
	for _, r := range line {
		switch {
		case esc:
			b.WriteRune(r)
			esc = false
		case r == '\\':
			esc = true
		case r == ':':
			out = append(out, b.String())
			b.Reset()
		default:
			b.WriteRune(r)
		}
	}
	out = append(out, b.String())
	return out
}

/* ---------------- 采集 ---------------- */

var (
	rateMu   sync.Mutex
	lastAt   time.Time
	lastRx   uint64
	lastTx   uint64
	lastRxRt float64
	lastTxRt float64
)

// Collect 采一次网络状态。任何一步失败都只让对应字段为空，不会整页报错。
func Collect() Status {
	st := Status{Iface: Iface, DNS: []string{}, IPv6: []string{}, Links: []Link{}}
	st.Hostname, _ = os.Hostname()

	out, err := nmcli(4*time.Second, "-t", "-f", "DEVICE,TYPE,STATE,CONNECTION", "dev", "status")
	if err != nil {
		st.Reason = "NetworkManager 不可用：" + err.Error()
		return st
	}
	st.Available = true
	for _, line := range strings.Split(strings.TrimSpace(out), "\n") {
		f := splitTerse(strings.TrimSpace(line))
		if len(f) < 4 {
			continue
		}
		st.Links = append(st.Links, Link{Name: f[0], Type: f[1], State: f[2], Conn: f[3]})
		if f[0] == Iface {
			st.State = f[2]
		}
	}
	if st.State == "" {
		st.State = "unavailable"
	}

	if out, err := nmcli(4*time.Second, "-t", "-f", "IP4.ADDRESS,IP4.GATEWAY,IP4.DNS", "dev", "show", Iface); err == nil {
		for _, line := range strings.Split(strings.TrimSpace(out), "\n") {
			k, v, ok := strings.Cut(strings.TrimSpace(line), ":")
			if !ok {
				continue
			}
			switch {
			case strings.HasPrefix(k, "IP4.ADDRESS"):
				ip, pfx, _ := strings.Cut(v, "/")
				st.IP = ip
				st.Prefix, _ = strconv.Atoi(pfx)
			case k == "IP4.GATEWAY":
				st.Gateway = v
			case strings.HasPrefix(k, "IP4.DNS"):
				if v != "" && !contains(st.DNS, v) {
					st.DNS = append(st.DNS, v)
				}
			}
		}
	}
	// IPv6：nmcli 在部分版本上不返回，直接问内核
	if out, err := run(2*time.Second, "ip", "-o", "-6", "addr", "show", "dev", Iface, "scope", "global"); err == nil {
		for _, line := range strings.Split(strings.TrimSpace(out), "\n") {
			f := strings.Fields(line)
			for i, x := range f {
				if x == "inet6" && i+1 < len(f) {
					ip, _, _ := strings.Cut(f[i+1], "/")
					st.IPv6 = append(st.IPv6, ip)
				}
			}
		}
	}

	if b, err := os.ReadFile("/sys/class/net/" + Iface + "/address"); err == nil {
		st.MAC = strings.TrimSpace(string(b))
	}
	st.RxBytes, _ = readUint("/sys/class/net/" + Iface + "/statistics/rx_bytes")
	st.TxBytes, _ = readUint("/sys/class/net/" + Iface + "/statistics/tx_bytes")

	// 链路明细：信号 / 速率 / 信道 / 加密方式
	sysRx, sysTx := st.RxBytes, st.TxBytes
	if out, err := run(3*time.Second, "iw", "dev", Iface, "link"); err == nil {
		parseIwLink(&st, out)
	}
	// 流量计数优先用 iw（固件计数）；sysfs 那颗 brcmfmac 会下溢成 2^64-14M。
	st.RxBytes = pickBytes(st.RxBytes, sysRx)
	st.TxBytes = pickBytes(st.TxBytes, sysTx)
	// 速率：两次读数间隔正常就直接算；首次 / 距上次超过 15 秒（手动刷新的常态）
	// 就现场再采一次 250ms，免得把十分钟的平均值当成「实时速率」。
	st.RxRate, st.TxRate = rates(st.RxBytes, st.TxBytes, func() (uint64, uint64) {
		if out, err := run(2*time.Second, "iw", "dev", Iface, "link"); err == nil {
			var tmp Status
			parseIwLink(&tmp, out)
			if tmp.RxBytes > 0 || tmp.TxBytes > 0 {
				return tmp.RxBytes, tmp.TxBytes
			}
		}
		return 0, 0
	})
	if out, err := run(3*time.Second, "iw", "dev", Iface, "info"); err == nil {
		for _, line := range strings.Split(out, "\n") {
			line = strings.TrimSpace(line)
			if strings.HasPrefix(line, "channel ") {
				// channel 11 (2462 MHz), width: 20 MHz, center1: 2462 MHz
				f := strings.Fields(line)
				if len(f) >= 2 {
					st.Channel, _ = strconv.Atoi(f[1])
				}
				if i := strings.Index(line, "width:"); i >= 0 {
					w := strings.Fields(line[i+len("width:"):])
					if len(w) > 0 {
						st.WidthMHz, _ = strconv.Atoi(strings.TrimSuffix(w[0], "MHz"))
					}
				}
			}
		}
	}
	if st.FreqMHz > 0 {
		if st.Channel == 0 {
			st.Channel = freqToChannel(st.FreqMHz)
		}
		st.Band = bandName(st.FreqMHz)
	}
	if st.Security == "" && st.State == "connected" && st.SSID != "" {
		st.Security = securityOf(st.SSID)
	}
	return st
}

func parseIwLink(st *Status, out string) {
	for _, line := range strings.Split(out, "\n") {
		line = strings.TrimSpace(line)
		switch {
		case strings.HasPrefix(line, "Connected to "):
			f := strings.Fields(line)
			if len(f) >= 3 {
				st.BSSID = f[2]
			}
		case strings.HasPrefix(line, "SSID: "):
			st.SSID = strings.TrimPrefix(line, "SSID: ")
		case strings.HasPrefix(line, "freq: "):
			st.FreqMHz, _ = strconv.Atoi(strings.TrimPrefix(line, "freq: "))
		case strings.HasPrefix(line, "RX: "):
			st.RxBytes = parseBytes(line)
		case strings.HasPrefix(line, "TX: "):
			st.TxBytes = parseBytes(line)
		case strings.HasPrefix(line, "signal: "):
			f := strings.Fields(strings.TrimPrefix(line, "signal: "))
			if len(f) > 0 {
				st.SignalDBM, _ = strconv.Atoi(f[0])
			}
		case strings.HasPrefix(line, "tx bitrate: "):
			st.TxMbps = parseMbps(strings.TrimPrefix(line, "tx bitrate: "))
		case strings.HasPrefix(line, "rx bitrate: "):
			st.RxMbps = parseMbps(strings.TrimPrefix(line, "rx bitrate: "))
		case strings.HasPrefix(line, "Not connected"):
			st.SSID, st.BSSID = "", ""
		}
	}
	st.Quality = dbmToQuality(st.SignalDBM)
}

// parseBytes 读 iw 的 "RX: 115526482 bytes (170394 packets)"。
// 不用 /sys/class/net/*/statistics：这颗 brcmfmac 的 rx_bytes 会下溢成
// 18446744072090706787（2^64 附近），iw 读的是固件计数，反而准。
func parseBytes(s string) uint64 {
	f := strings.Fields(s)
	if len(f) < 2 {
		return 0
	}
	v, err := strconv.ParseUint(f[1], 10, 64)
	if err != nil || v > 1<<44 {
		return 0
	}
	return v
}

func parseMbps(s string) float64 {
	f := strings.Fields(s)
	if len(f) == 0 {
		return 0
	}
	v, _ := strconv.ParseFloat(f[0], 64)
	return v
}

// dbmToQuality 把 dBm 映射到 0~100：-50 以上算满，-100 归零。
func dbmToQuality(dbm int) int {
	if dbm >= 0 {
		return 0
	}
	q := 2 * (dbm + 100)
	if q < 0 {
		q = 0
	}
	if q > 100 {
		q = 100
	}
	return q
}

func freqToChannel(f int) int {
	switch {
	case f == 2484:
		return 14
	case f >= 2412 && f <= 2472:
		return (f - 2407) / 5
	case f >= 5000 && f < 5925:
		return (f - 5000) / 5
	}
	return 0
}

func bandName(f int) string {
	switch {
	case f >= 2400 && f < 2500:
		return "2.4 GHz"
	case f >= 4900 && f < 5925:
		return "5 GHz"
	case f >= 5925 && f < 7125:
		return "6 GHz"
	}
	return ""
}

// rates 用「上一次采样」算瞬时速率。手动刷新间隔一般 >1 秒，误差可接受；
// 间隔太短（<0.4s）就沿用上次的速率，免得两次读同一份计数算出 0 或暴涨。
func rates(rx, tx uint64, resample func() (uint64, uint64)) (float64, float64) {
	rateMu.Lock()
	defer rateMu.Unlock()
	ok := false
	if !lastAt.IsZero() {
		dt := time.Since(lastAt).Seconds()
		if dt >= 0.4 && dt <= 15 && rx >= lastRx && tx >= lastTx {
			lastRxRt = float64(rx-lastRx) / dt
			lastTxRt = float64(tx-lastTx) / dt
			ok = true
		}
	}
	if !ok && resample != nil {
		const win = 250 * time.Millisecond
		time.Sleep(win)
		if rx2, tx2 := resample(); rx2 >= rx && tx2 >= tx && (rx2 > rx || tx2 > tx) {
			lastRxRt = float64(rx2-rx) / win.Seconds()
			lastTxRt = float64(tx2-tx) / win.Seconds()
			rx, tx = rx2, tx2
		} else {
			lastRxRt, lastTxRt = 0, 0
		}
	}
	lastAt, lastRx, lastTx = time.Now(), rx, tx
	return lastRxRt, lastTxRt
}

// pickBytes 选一个可信的计数器：>1TB 视为坏值（32 位计数器回绕 / 驱动 bug）。
func pickBytes(iw, sys uint64) uint64 {
	if iw > 0 && iw <= 1<<40 {
		return iw
	}
	if sys > 0 && sys <= 1<<40 {
		return sys
	}
	return 0
}

func readUint(path string) (uint64, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return 0, err
	}
	return strconv.ParseUint(strings.TrimSpace(string(b)), 10, 64)
}

func contains(list []string, v string) bool {
	for _, x := range list {
		if x == v {
			return true
		}
	}
	return false
}

/* ---------------- 扫描 / 已配置 ---------------- */

// Scan 触发一次扫描并返回去重后的 AP 列表（同名取最强）。
// 扫描期间连接会短暂受影响（约 1~3 秒），所以只在用户点「扫描」时调用。
func Scan() ([]AP, error) {
	out, err := nmcli(25*time.Second, "-t", "-f", "IN-USE,SSID,BSSID,SIGNAL,FREQ,SECURITY",
		"dev", "wifi", "list", "--rescan", "yes")
	if err != nil {
		return nil, err
	}
	saved := map[string]bool{}
	for _, s := range mustSaved() {
		saved[s.SSID] = true
	}
	best := map[string]AP{}
	for _, line := range strings.Split(strings.TrimSpace(out), "\n") {
		f := splitTerse(line)
		if len(f) < 6 {
			continue
		}
		ap := AP{
			Active:   strings.TrimSpace(f[0]) == "*",
			SSID:     strings.TrimSpace(f[1]),
			BSSID:    f[2],
			Security: strings.TrimSpace(f[5]),
		}
		ap.Signal, _ = strconv.Atoi(strings.TrimSpace(f[3]))
		ap.FreqMHz, _ = strconv.Atoi(strings.Fields(strings.TrimSpace(f[4]))[0])
		if ap.SSID == "" { // 隐藏 SSID 的 beacon，列出来也没法点
			continue
		}
		ap.Channel = freqToChannel(ap.FreqMHz)
		ap.Band = bandName(ap.FreqMHz)
		ap.Open = ap.Security == "" || ap.Security == "--"
		ap.Saved = saved[ap.SSID]
		if old, ok := best[ap.SSID]; ok {
			if old.Active || (!ap.Active && old.Signal >= ap.Signal) {
				continue
			}
		}
		best[ap.SSID] = ap
	}
	list := make([]AP, 0, len(best))
	for _, ap := range best {
		list = append(list, ap)
	}
	sort.Slice(list, func(i, j int) bool {
		if list[i].Active != list[j].Active {
			return list[i].Active
		}
		if list[i].Signal != list[j].Signal {
			return list[i].Signal > list[j].Signal
		}
		return list[i].SSID < list[j].SSID
	})
	return list, nil
}

func mustSaved() []SavedNet {
	list, err := Saved()
	if err != nil {
		return nil
	}
	return list
}

// Saved 返回已配置的无线网络（NM profile）。
func Saved() ([]SavedNet, error) {
	out, err := nmcli(5*time.Second, "-t", "-f", "NAME,UUID,TYPE,AUTOCONNECT,ACTIVE", "con", "show")
	if err != nil {
		return nil, err
	}
	var list []SavedNet
	for _, line := range strings.Split(strings.TrimSpace(out), "\n") {
		f := splitTerse(line)
		if len(f) < 5 || f[2] != "802-11-wireless" {
			continue
		}
		n := SavedNet{Name: f[0], UUID: f[1], SSID: f[0], Autoconnect: f[3] == "yes", Active: f[4] == "yes"}
		if v, err := nmcli(3*time.Second, "-g", "802-11-wireless.ssid", "con", "show", f[1]); err == nil {
			if s := strings.TrimSpace(v); s != "" {
				n.SSID = s
			}
		}
		list = append(list, n)
	}
	sort.SliceStable(list, func(i, j int) bool {
		if list[i].Active != list[j].Active {
			return list[i].Active
		}
		return list[i].SSID < list[j].SSID
	})
	if list == nil {
		list = []SavedNet{}
	}
	return list, nil
}

func securityOf(ssid string) string {
	out, err := nmcli(4*time.Second, "-t", "-f", "IN-USE,SSID,SECURITY", "dev", "wifi", "list")
	if err != nil {
		return ""
	}
	for _, line := range strings.Split(strings.TrimSpace(out), "\n") {
		f := splitTerse(line)
		if len(f) >= 3 && strings.TrimSpace(f[1]) == ssid {
			return strings.TrimSpace(f[2])
		}
	}
	return ""
}

/* ---------------- 配网动作 ---------------- */

// Connect 让设备接入 ssid。psk 为空表示「不给新密码」：
// 已经存过这个网络就用旧密码直接激活，没存过就按开放网络试连。
// 切换 SSID 会让本机 IP 变化，控制台可能当场断开 —— 这是预期行为。
//
// M22-r28：连不上就不要留下配置。
// `nmcli dev wifi connect` 是先落盘再激活：密码错了 profile 照样留在系统里
// （autoconnect 默认还开着），下次点这个网络只会拿旧密码重试，永远连不上，
// 界面里也没有地方改密码。所以改成「先建配置、再验证」：
//   - psk 为空且已有 profile：直接激活旧 profile，不动配置
//   - 否则按 SSID 新建一条（autoconnect no）→ con up
//     失败 → 把这次新建的删掉，旧 profile 的名字/自动连接原样还回去
//     成功 → 打开自动连接，删掉同 SSID 的旧 profile（密码可能是错的）
func Connect(ssid, psk string, hidden bool) error {
	ssid = strings.TrimSpace(ssid)
	if ssid == "" {
		return errors.New("SSID 不能为空")
	}
	olds := profilesForSSID(ssid)

	if psk == "" && len(olds) > 0 {
		if err := Activate(olds[0].UUID); err != nil {
			return err
		}
		_, _ = nmcli(6*time.Second, "con", "mod", olds[0].UUID, "connection.autoconnect", "yes")
		return nil
	}

	// 已有的同名 profile 先让位：只改 id，uuid 和密码都不动。
	// 不直接删——万这次密码错了，用户还得靠它继续上网。
	var displaced string
	for _, o := range olds {
		if o.Name != ssid {
			continue
		}
		if out, err := nmcli(10*time.Second, "con", "mod", o.UUID,
			"connection.id", "aku-old-"+randSuffix()); err != nil {
			return fmt.Errorf("连接失败：%s", tidyNMCliErr(err.Error(), out))
		}
		displaced = o.UUID
		break
	}
	// 试连期间旧 profile 一律不许自动连接：否则 NM 会在失败后挑中旧密码
	// 那条反复重试，也可能抢走这次激活。
	var reenable []string
	for _, o := range olds {
		if o.Autoconnect && nmcliOK(10*time.Second, "con", "mod", o.UUID, "connection.autoconnect", "no") {
			reenable = append(reenable, o.UUID)
		}
	}

	before := wifiUUIDs()
	prev := strings.TrimSpace(currentUUID()) // 失败后要退回去的那条
	committed := false
	defer func() {
		if committed {
			return
		}
		// 回滚：删掉这次新建的配置，旧 profile 的名字与自动连接恢复原状
		for u := range wifiUUIDs() {
			if !before[u] {
				_, _ = nmcli(10*time.Second, "con", "delete", u)
			}
		}
		if displaced != "" {
			_, _ = nmcli(10*time.Second, "con", "mod", displaced, "connection.id", ssid)
		}
		for _, u := range reenable {
			_, _ = nmcli(10*time.Second, "con", "mod", u, "connection.autoconnect", "yes")
		}
		// 关键一步：把原来那条网络接回来。
		// `con up` 一失败，wlan0 就停在 disconnected，NM 的自动连接要等
		// 一阵子（实测 40s）才动手；这段空窗足够让热点起来，设备看起来像
		// 「配完网就失联」。主动 up 一次把空窗压到几秒。
		if prev != "" {
			_, _ = nmcli(20*time.Second, "--wait", "15", "con", "up", prev)
		}
	}()

	if out, err := nmcli(20*time.Second, profileAddArgs(ssid, ssid, psk, hidden)...); err != nil {
		return fmt.Errorf("连接失败：%s", tidyNMCliErr(err.Error(), out))
	}
	uuid := newUUID(before)
	if uuid == "" {
		return errors.New("连接失败：新建的网络配置没有认出来")
	}
	if out, err := nmcli(60*time.Second, "--wait", "45", "con", "up", uuid); err != nil {
		return fmt.Errorf("连接失败：%s", tidyNMCliErr(err.Error(), out))
	}
	committed = true // 已经能上网了，下面都是让配置更整齐

	_, _ = nmcli(10*time.Second, "con", "mod", uuid, "connection.autoconnect", "yes")
	// 同一个 SSID 只留一条：旧 profile 的密码可能是错的，留着只会互相打架
	for _, o := range olds {
		_, _ = nmcli(15*time.Second, "con", "delete", o.UUID)
	}
	return nil
}

// profileAddArgs 拼新建 profile 的参数。con-name 直接用 SSID ——
// 配置文件因此叫 <ssid>.nmconnection，与用户看到的名字一致。
// autoconnect 必须是 no：这条还没验证过，不能自己跑出来抢连接。
func profileAddArgs(name, ssid, psk string, hidden bool) []string {
	args := []string{"con", "add", "type", "wifi", "ifname", Iface,
		"con-name", name, "ssid", ssid, "connection.autoconnect", "no"}
	if hidden {
		args = append(args, "wifi.hidden", "yes")
	}
	if psk != "" {
		args = append(args, "wifi-sec.key-mgmt", "wpa-psk", "wifi-sec.psk", psk)
	}
	return args
}

// wifiUUIDs 是一次 UUID 快照：新建前后各取一次，差集里就是这次加的那条。
// 走 UUID 而不是名字，是因为试连期间可能短暂出现同名 profile。
func wifiUUIDs() map[string]bool {
	out, err := nmcli(5*time.Second, "-t", "-f", "UUID,TYPE", "con", "show")
	if err != nil {
		return map[string]bool{}
	}
	m := map[string]bool{}
	for _, line := range strings.Split(strings.TrimSpace(out), "\n") {
		f := splitTerse(line)
		if len(f) >= 2 && f[1] == "802-11-wireless" {
			m[f[0]] = true
		}
	}
	return m
}

// newUUID 找出 before 之后新出现的无线 profile。
func newUUID(before map[string]bool) string {
	for u := range wifiUUIDs() {
		if !before[u] {
			return u
		}
	}
	return ""
}

func nmcliOK(timeout time.Duration, args ...string) bool {
	_, err := nmcli(timeout, args...)
	return err == nil
}

// profilesForSSID 返回这个 SSID 已经存在的所有 NM profile。
func profilesForSSID(ssid string) []SavedNet {
	list, err := Saved()
	if err != nil {
		return nil
	}
	var out []SavedNet
	for _, s := range list {
		if s.SSID == ssid {
			out = append(out, s)
		}
	}
	return out
}

// randSuffix 给临时 profile 一个不会撞车的名字。
func randSuffix() string {
	var b [3]byte
	if _, err := rand.Read(b[:]); err != nil {
		return strconv.FormatInt(time.Now().UnixNano()%1e6, 10)
	}
	return hex.EncodeToString(b[:])
}

// tidyNMCliErr 把 nmcli 的英文报错压成一句能看懂的话。
func tidyNMCliErr(msg, out string) string {
	low := strings.ToLower(msg + " " + out)
	switch {
	case strings.Contains(low, "secrets were required"), strings.Contains(low, "no secrets"):
		return "密码不对或该网络需要企业认证"
	case strings.Contains(low, "not found"), strings.Contains(low, "no network with ssid"),
		strings.Contains(low, "could not be found"):
		return "没扫到这个 SSID（确认名称、靠近路由器，或勾选「隐藏网络」）"
	case strings.Contains(low, "timeout"), strings.Contains(low, "timed out"):
		return "连接超时，可能是密码错误或信号太弱"
	case strings.Contains(low, "already active"):
		return "已经连在这个网络上了"
	}
	// 原样返回时只留第一行：nmcli 后面跟的 Hint / 用法提示不该占满弹窗
	s := strings.TrimSpace(msg)
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		s = strings.TrimSpace(s[:i])
	}
	for _, p := range []string{"Error: ", "Connection activation failed: "} {
		s = strings.TrimPrefix(s, p)
	}
	if s != "" {
		return s
	}
	return "未知错误"
}

// Activate 切到一条已配置的网络。
func Activate(uuid string) error {
	if uuid == "" {
		return errors.New("缺少网络 UUID")
	}
	if out, err := nmcli(60*time.Second, "--wait", "45", "con", "up", uuid); err != nil {
		return fmt.Errorf("切换失败：%s", tidyNMCliErr(err.Error(), out))
	}
	return nil
}

// Forget 删除一条已配置的网络。
func Forget(uuid string) error {
	if uuid == "" {
		return errors.New("缺少网络 UUID")
	}
	if strings.TrimSpace(uuid) == currentUUID() {
		return errors.New("当前正在使用这条网络，先连到别的网络再删")
	}
	// 双保险：`con show --active` 在重连瞬间会有空窗，这时候删掉正在用的
	// 那条，设备就当场失联（实测发生过）。再用 iw 的实时链路对一次 SSID。
	if ssid := profileSSID(uuid); ssid != "" && ssid == liveSSID() {
		return errors.New("设备现在就连在这个网络上，先连到别的网络再删")
	}
	if out, err := nmcli(15*time.Second, "con", "delete", uuid); err != nil {
		return fmt.Errorf("删除失败：%s", strings.TrimSpace(err.Error()+" "+out))
	}
	return nil
}

// profileSSID 读一条 profile 里配的 SSID。
func profileSSID(uuid string) string {
	out, err := nmcli(4*time.Second, "-g", "802-11-wireless.ssid", "con", "show", uuid)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(out)
}

// liveSSID 读 wlan0 实际连着的 SSID —— 只看内核/固件，不问 NetworkManager。
func liveSSID() string {
	out, err := run(3*time.Second, "iw", "dev", Iface, "link")
	if err != nil {
		return ""
	}
	return parseSSID(out)
}

// parseSSID 从 `iw dev wlan0 link` 里抠 SSID；没连上时返回空串。
func parseSSID(out string) string {
	for _, line := range strings.Split(out, "\n") {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "SSID: ") {
			return strings.TrimPrefix(line, "SSID: ")
		}
	}
	return ""
}

func currentUUID() string {
	out, err := nmcli(5*time.Second, "-t", "-f", "NAME,UUID,DEVICE", "con", "show", "--active")
	if err != nil {
		return ""
	}
	for _, line := range strings.Split(strings.TrimSpace(out), "\n") {
		f := splitTerse(line)
		if len(f) >= 3 && f[2] == Iface {
			return f[1]
		}
	}
	return ""
}

// Disconnect 断开当前连接（不断开 profile，之后还能一键连回）。
func Disconnect() error {
	if out, err := nmcli(20*time.Second, "dev", "disconnect", Iface); err != nil {
		return fmt.Errorf("断开失败：%s", strings.TrimSpace(err.Error()+" "+out))
	}
	return nil
}

/* ---------------- HTTP ---------------- */

// Register 挂上 /api/net/* 一组接口。
func Register(m *http.ServeMux) {
	writeJSON := func(w http.ResponseWriter, v any) {
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		_ = json.NewEncoder(w).Encode(v)
	}
	m.HandleFunc("GET /api/net/status", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, map[string]any{"ok": true, "status": Collect()})
	})
	m.HandleFunc("GET /api/net/saved", func(w http.ResponseWriter, r *http.Request) {
		list, err := Saved()
		if err != nil {
			writeJSON(w, map[string]any{"ok": false, "error": tidyNMCliErr(err.Error(), "")})
			return
		}
		writeJSON(w, map[string]any{"ok": true, "list": list})
	})
	m.HandleFunc("GET /api/net/scan", func(w http.ResponseWriter, r *http.Request) {
		list, err := Scan()
		if err != nil {
			writeJSON(w, map[string]any{"ok": false, "error": tidyNMCliErr(err.Error(), "")})
			return
		}
		writeJSON(w, map[string]any{"ok": true, "list": list})
	})
	m.HandleFunc("POST /api/net/connect", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			SSID     string `json:"ssid"`
			Password string `json:"password"`
			Hidden   bool   `json:"hidden"`
		}
		if err := decode(r, &body); err != nil {
			writeJSON(w, map[string]any{"ok": false, "error": err.Error()})
			return
		}
		if err := Connect(body.SSID, body.Password, body.Hidden); err != nil {
			writeJSON(w, map[string]any{"ok": false, "error": err.Error()})
			return
		}
		writeJSON(w, map[string]any{"ok": true, "status": Collect()})
	})
	m.HandleFunc("POST /api/net/activate", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			UUID string `json:"uuid"`
		}
		if err := decode(r, &body); err != nil {
			writeJSON(w, map[string]any{"ok": false, "error": err.Error()})
			return
		}
		if err := Activate(body.UUID); err != nil {
			writeJSON(w, map[string]any{"ok": false, "error": err.Error()})
			return
		}
		writeJSON(w, map[string]any{"ok": true, "status": Collect()})
	})
	m.HandleFunc("POST /api/net/forget", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			UUID string `json:"uuid"`
		}
		if err := decode(r, &body); err != nil {
			writeJSON(w, map[string]any{"ok": false, "error": err.Error()})
			return
		}
		if err := Forget(body.UUID); err != nil {
			writeJSON(w, map[string]any{"ok": false, "error": err.Error()})
			return
		}
		writeJSON(w, map[string]any{"ok": true})
	})
	m.HandleFunc("POST /api/net/disconnect", func(w http.ResponseWriter, r *http.Request) {
		if err := Disconnect(); err != nil {
			writeJSON(w, map[string]any{"ok": false, "error": err.Error()})
			return
		}
		writeJSON(w, map[string]any{"ok": true, "status": Collect()})
	})
}

func decode(r *http.Request, v any) error {
	defer r.Body.Close()
	dec := json.NewDecoder(r.Body)
	if err := dec.Decode(v); err != nil {
		return fmt.Errorf("参数解析失败：%w", err)
	}
	return nil
}
