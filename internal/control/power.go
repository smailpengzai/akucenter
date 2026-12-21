package control

// power.go —— M21-r31：设备关机 / 重启，以及运行状态页要用的整机负载读数。
//
// 为什么要「先回 HTTP 响应再执行」：
//   systemctl reboot / poweroff 会立刻终止本进程（akucenter 的 systemd 单元
//   被停），浏览器那条连接随之断开。前端只会看到 "Failed to fetch"，
//   用户以为按钮没反应，再点一次；如果这时系统已经在下电，页面就永远停在
//   「下发中」。所以先把 200 回出去，延迟 800ms 再执行，前端能明确收到「指令已下发」。

import (
	"context"
	"log"
	"net/http"
	"os/exec"
	"strings"
	"time"

	"akucenter/internal/sysinfo"
)

const (
	// powerDelay 是「回完响应」到「真正执行」之间的间隔。
	// 800ms 足够浏览器把 JSON 解析完并把按钮置灰，又不会让用户等得以为没反应。
	powerDelay = 800 * time.Millisecond
	// powerCmdTimeout 单条命令的超时：systemctl reboot 正常几十毫秒就返回，
	// 卡住说明 D-Bus 有问题，交给下一条兜底命令。
	powerCmdTimeout = 6 * time.Second
)

// powerCommands 返回按优先级排列的命令。先走 systemctl（正常关机流程：
// 服务收到 SIGTERM、文件系统正常 unmount），不行再退回 BSD 风格的 reboot / poweroff。
func powerCommands(action string) [][]string {
	switch action {
	case "reboot":
		return [][]string{
			{"systemctl", "reboot"},
			{"reboot"},
		}
	case "poweroff":
		return [][]string{
			{"systemctl", "poweroff"},
			{"poweroff"},
		}
	}
	return nil
}

// runPower 异步执行关机 / 重启。调用方已经校验过 action。
func runPower(action string) {
	cmds := powerCommands(action)
	if len(cmds) == 0 {
		return
	}
	go func() {
		time.Sleep(powerDelay)
		for _, args := range cmds {
			ctx, cancel := context.WithTimeout(context.Background(), powerCmdTimeout)
			err := exec.CommandContext(ctx, args[0], args[1:]...).Run()
			cancel()
			if err == nil {
				log.Printf("[power] 已执行: %s", strings.Join(args, " "))
				return
			}
			// 正常关机时 systemctl 往往会「成功但本进程被 SIGTERM 杀掉」，
			// 走不到这里；真到这里说明这条命令失败，记一条再试下一条。
			log.Printf("[power] %s 失败: %v", strings.Join(args, " "), err)
		}
		log.Printf("[power] 关机/重启命令全部失败，请检查 systemd / rootfs")
	}()
}

// runPowerFn 是 runPower 的间接层：单元测试替换成桩函数，
// 免得跑一次 `go test` 就把开发机重启了。
var runPowerFn = runPower

// registerPower 挂上电源与负载两个接口。
func (c *Controller) registerPower(m *http.ServeMux) {
	// 整机负载：CPU 占用 / 1 分钟 load / 内存。与时钟页读数同一份实现
	// （sysinfo.ReadLoad 只读 /proc，不 fork 命令），屏幕和控制台不会各说各话。
	m.HandleFunc("GET /api/sysload", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, sysinfo.ReadLoad())
	})

	m.HandleFunc("POST /api/power", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Action string `json:"action"`
		}
		if err := decodeBody(r, &body); err != nil {
			http.Error(w, "请求解析失败", http.StatusBadRequest)
			return
		}
		action := strings.ToLower(strings.TrimSpace(body.Action))
		if action != "reboot" && action != "poweroff" {
			// 这里必须严格拒绝：拼错一个字母就下电，排查起来非常麻烦。
			http.Error(w, "action 只支持 reboot / poweroff", http.StatusBadRequest)
			return
		}
		if c.OnPower != nil {
			if err := c.OnPower(action); err != nil {
				fail(w, err)
				return
			}
		}
		label := "重启"
		if action == "poweroff" {
			label = "关机"
		}
		runPowerFn(action)
		writeJSON(w, map[string]string{"message": label + "指令已下发", "action": action})
	})
}
