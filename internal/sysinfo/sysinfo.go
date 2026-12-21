// Package sysinfo 读取本机 IP / 音量 / 电量 / CPU 与内存，全部不依赖外部 C 库。
package sysinfo

import (
	"bufio"
	"net"
	"os"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"sync"
)

type State struct {
	IP         string
	Iface      string
	Volume     int // amixer 原始档位 0~63，与 Web 音量条 / aku_volum 完全一致
	VolumeMax  int // 档位上限（通常 63）；-1 表示读不到
	Battery    int
	Charging   bool
	HasBattery bool
	// M18：时钟页「广州」后面显示的 CPU / 内存读数。
	Load Load `json:"load"`
}

// monoRe 取 amixer 的原始档位（Mono: 15），不是方括号里的百分比。
// 机器音量、aku_volum、Web /api/volume 用的都是同一个 0~63 口径；
// M20 之前屏幕误读 "[24%]" 的百分比，导致与机器读数对不上。
var monoRe = regexp.MustCompile(`Mono:\s*(\d+)`)
var limitsRe = regexp.MustCompile(`Limits:\s*\d+\s*-\s*(\d+)`)

// volMu 串行化 amixer 调用：1 秒轮询、Web 改音量、启动 Read() 可能同时来，
// 避免同一瞬间 fork 出一堆 amixer 进程。
var volMu sync.Mutex

// ReadVolume 只读音量，专门给高频轮询用：不读 IP / 电量 / CPU，
// 也不会触发 ReadLoad() 的 400ms 采样兜底。
func ReadVolume() (int, int, bool) {
	volMu.Lock()
	defer volMu.Unlock()
	return readVolumeLocked()
}

func readVolumeLocked() (int, int, bool) {
	out, err := exec.Command("amixer", "get", "Power Amplifier").Output()
	if err != nil {
		return -1, -1, false
	}
	raw, max, have := -1, -1, false
	sc := bufio.NewScanner(strings.NewReader(string(out)))
	for sc.Scan() {
		line := sc.Text()
		// "Limits: 0 - 63" 在 "Mono: 15 [24%]" 之前出现
		if m := limitsRe.FindStringSubmatch(line); len(m) == 2 {
			max, _ = strconv.Atoi(m[1])
		}
		if !strings.Contains(line, "Mono:") {
			continue
		}
		if m := monoRe.FindStringSubmatch(line); len(m) == 2 {
			raw, _ = strconv.Atoi(m[1])
			have = true
			break
		}
	}
	if !have {
		return -1, -1, false
	}
	if max <= 0 {
		max = 63
	}
	return raw, max, true
}

func Read() State {
	s := State{IP: "未连接", Volume: -1, VolumeMax: -1, Battery: -1}
	if name, ip := localIP(); ip != "" {
		s.Iface, s.IP = name, ip
	}
	if v, max, ok := ReadVolume(); ok {
		s.Volume, s.VolumeMax = v, max
	}
	if b, err := os.ReadFile("/sys/class/power_supply/axp20x-battery/capacity"); err == nil {
		if n, err := strconv.Atoi(strings.TrimSpace(string(b))); err == nil {
			s.Battery, s.HasBattery = n, true
		}
	}
	if st, err := os.ReadFile("/sys/class/power_supply/axp20x-battery/status"); err == nil {
		s.Charging = strings.Contains(strings.ToLower(string(st)), "charg")
	}
	s.Load = ReadLoad()
	return s
}

func localIP() (string, string) {
	ifs, err := net.Interfaces()
	if err != nil {
		return "", ""
	}
	pick := func(name string) string {
		for _, f := range ifs {
			if f.Name != name || f.Flags&net.FlagUp == 0 {
				continue
			}
			addrs, _ := f.Addrs()
			for _, a := range addrs {
				if ipnet, ok := a.(*net.IPNet); ok {
					if v4 := ipnet.IP.To4(); v4 != nil && !v4.IsLoopback() {
						return v4.String()
					}
				}
			}
		}
		return ""
	}
	for _, n := range []string{"wlan0", "eth0"} {
		if ip := pick(n); ip != "" {
			return n, ip
		}
	}
	for _, f := range ifs {
		if ip := pick(f.Name); ip != "" {
			return f.Name, ip
		}
	}
	return "", ""
}
