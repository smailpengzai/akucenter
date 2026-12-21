// M22-r26：网络页的解析逻辑回归。nmcli -t 的转义、频段换算、dBm 转百分比
// 这几处最容易被上游输出格式的细节坑到（BSSID 自带 5 个冒号）。
package netcfg

import (
	"strings"
	"testing"
)

func TestSplitTerse(t *testing.T) {
	// 真机 `nmcli -t -f IN-USE,SSID,BSSID,SIGNAL,FREQ,SECURITY dev wifi list` 的原样输出
	line := `*:xiaopeng-5G:F4\:84\:8D\:8A\:D6\:E7:100:2462 MHz:WPA1 WPA2`
	f := splitTerse(line)
	if len(f) != 6 {
		t.Fatalf("字段数应为 6，实际 %d：%q", len(f), f)
	}
	if f[0] != "*" || f[1] != "xiaopeng-5G" {
		t.Fatalf("前两列解析错：%q", f[:2])
	}
	if f[2] != "F4:84:8D:8A:D6:E7" {
		t.Fatalf("BSSID 转义还原错：%q", f[2])
	}
	if f[3] != "100" || f[5] != "WPA1 WPA2" {
		t.Fatalf("信号/加密解析错：%q %q", f[3], f[5])
	}
}

func TestSplitTerseOpenAndEmptySSID(t *testing.T) {
	// 开放网络（SECURITY 为空）与隐藏 SSID（第二列为空）都要保住列数
	f := splitTerse(`:ChinaNet-jMcT:6C\:38\:45\:84\:1F\:9D:88:2437 MHz:`)
	if len(f) != 6 {
		t.Fatalf("字段数应为 6，实际 %d：%q", len(f), f)
	}
	if f[1] != "ChinaNet-jMcT" || f[5] != "" {
		t.Fatalf("解析错：%q", f)
	}
	if f := splitTerse(`::0A\:67\:61\:9D\:16\:26:77:2432 MHz:`); f[1] != "" {
		t.Fatalf("隐藏 SSID 应解析为空串：%q", f[1])
	}
}

func TestFreqToChannel(t *testing.T) {
	cases := map[int]int{2412: 1, 2437: 6, 2462: 11, 2472: 13, 2484: 14, 5180: 36, 5745: 149, 100: 0}
	for freq, want := range cases {
		if got := freqToChannel(freq); got != want {
			t.Fatalf("freq %d：期望 %d，实际 %d", freq, want, got)
		}
	}
	if bandName(2462) != "2.4 GHz" || bandName(5180) != "5 GHz" {
		t.Fatal("频段名不对")
	}
}

func TestQualityFromDBM(t *testing.T) {
	cases := map[int]int{-36: 100, -50: 100, -70: 60, -100: 0, -110: 0, 0: 0}
	for dbm, want := range cases {
		if got := dbmToQuality(dbm); got != want {
			t.Fatalf("dBm %d：期望 %d，实际 %d", dbm, want, got)
		}
	}
}

func TestParseIwLink(t *testing.T) {
	out := `Connected to f4:84:8d:8a:d6:e7 (on wlan0)
	SSID: xiaopeng-5G
	freq: 2462
	RX: 99890075 bytes (144193 packets)
	TX: 206146755 bytes (162084 packets)
	signal: -36 dBm
	rx bitrate: 57.7 MBit/s
	tx bitrate: 58.5 MBit/s`
	var st Status
	parseIwLink(&st, out)
	if st.SSID != "xiaopeng-5G" || st.BSSID != "f4:84:8d:8a:d6:e7" {
		t.Fatalf("SSID/BSSID 解析错：%q %q", st.SSID, st.BSSID)
	}
	if st.FreqMHz != 2462 || st.SignalDBM != -36 || st.Quality != 100 {
		t.Fatalf("频率/信号解析错：%d %d %d", st.FreqMHz, st.SignalDBM, st.Quality)
	}
	if st.TxMbps != 58.5 || st.RxMbps != 57.7 {
		t.Fatalf("速率解析错：%v %v", st.TxMbps, st.RxMbps)
	}
}

func TestParseIwLinkDisconnected(t *testing.T) {
	var st Status
	parseIwLink(&st, "Not connected.")
	if st.SSID != "" || st.SignalDBM != 0 {
		t.Fatalf("未连接时应全空：%q %d", st.SSID, st.SignalDBM)
	}
}

// 开发机（Windows / 无 nmcli）上 Collect 不能 panic，得给前端一个可读的原因。
func TestCollectNoNetworkManager(t *testing.T) {
	st := Collect()
	if st.Available {
		t.Skip("本机装了 NetworkManager，跳过无 nmcli 分支")
	}
	if st.Reason == "" {
		t.Fatal("不可用时要给出 reason")
	}
	if st.Links == nil || st.DNS == nil || st.IPv6 == nil {
		t.Fatal("空列表也要序列化成 []，不能是 null")
	}
}

// 真机这颗 brcmfmac 的 sysfs rx_bytes 会下溢成 18446744072090706787，
// 所以流量必须优先用 iw 的固件计数。
func TestParseIwLinkCounters(t *testing.T) {
	out := `Connected to f4:84:8d:8a:d6:e7 (on wlan0)
	SSID: xiaopeng-5G
	RX: 115526482 bytes (170394 packets)
	TX: 276744658 bytes (214166 packets)`
	var st Status
	parseIwLink(&st, out)
	if st.RxBytes != 115526482 || st.TxBytes != 276744658 {
		t.Fatalf("iw 计数解析错：%d %d", st.RxBytes, st.TxBytes)
	}
}

func TestPickBytesRejectsUnderflow(t *testing.T) {
	if got := pickBytes(115526482, 18446744072090706787); got != 115526482 {
		t.Fatalf("应选 iw 的计数，实际 %d", got)
	}
	if got := pickBytes(0, 531426489); got != 531426489 {
		t.Fatalf("iw 缺失时应退回 sysfs，实际 %d", got)
	}
	if got := pickBytes(0, 18446744072090706787); got != 0 {
		t.Fatalf("坏值应被丢掉，实际 %d", got)
	}
}

// M22-r28：密码输错时不能留下配置，所以配网走「一次性 profile」。
// 这里守住两个前提：试连期间不自动连接、开放网络不写安全段。
func TestProfileAddArgs(t *testing.T) {
	args := strings.Join(profileAddArgs("xiaopeng-5G", "xiaopeng-5G", "secret", false), " ")
	if !strings.Contains(args, "connection.autoconnect no") {
		t.Fatalf("新建的 profile 必须 autoconnect no：%s", args)
	}
	if strings.Contains(args, "wifi.hidden") {
		t.Fatalf("非隐藏网络不该带 hidden：%s", args)
	}
	if !strings.Contains(args, "wifi-sec.key-mgmt wpa-psk") || !strings.Contains(args, "wifi-sec.psk secret") {
		t.Fatalf("有密码时缺安全参数：%s", args)
	}

	open := strings.Join(profileAddArgs("ChinaNet-jMcT", "ChinaNet-jMcT", "", false), " ")
	if strings.Contains(open, "wifi-sec") {
		t.Fatalf("开放网络不该写 wifi-sec：%s", open)
	}

	hidden := strings.Join(profileAddArgs("hidden-ap", "hidden-ap", "pw", true), " ")
	if !strings.Contains(hidden, "wifi.hidden yes") {
		t.Fatalf("隐藏网络缺 hidden：%s", hidden)
	}
}

func TestRandSuffix(t *testing.T) {
	seen := map[string]bool{}
	for i := 0; i < 50; i++ {
		s := randSuffix()
		if len(s) < 6 {
			t.Fatalf("临时 profile 后缀太短：%q", s)
		}
		if seen[s] {
			t.Fatalf("后缀重复：%q", s)
		}
		seen[s] = true
	}
}

// M22-r28：删除已保存网络前的第二道保险靠 iw 的实时 SSID。
func TestParseSSID(t *testing.T) {
	link := `Connected to f4:84:8d:8a:d6:e7 (on wlan0)
	SSID: xiaopeng-5G
	freq: 2462
	signal: -38 dBm`
	if got := parseSSID(link); got != "xiaopeng-5G" {
		t.Fatalf("应解析出 SSID，实际 %q", got)
	}
	if got := parseSSID("Not connected."); got != "" {
		t.Fatalf("未连接时应为空，实际 %q", got)
	}
}
