//go:build linux

package xiaozhi

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"syscall"
	"time"
)

const (
	xiaozhiScript = "/opt/aku/xiaozhi/xiaozhi.sh"
	xiaozhiDir    = "/opt/aku/xiaozhi"
	commPrefix    = "XIAOZHI_AI_"
)

// procPIDs 按 comm 前缀找小智的三个进程。/proc/*/comm 只有 15 字节，
// XIAOZHI_AI_SOUND 会被截成 XIAOZHI_AI_SOUN，所以只匹配公共前缀。
// 读文件而不是 pgrep：单核 A13 上 fork 一次要几十毫秒。
func procPIDs() []int {
	ents, err := os.ReadDir("/proc")
	if err != nil {
		return nil
	}
	out := make([]int, 0, 3)
	for _, e := range ents {
		if !e.IsDir() {
			continue
		}
		pid, err := strconv.Atoi(e.Name())
		if err != nil {
			continue
		}
		b, err := os.ReadFile("/proc/" + e.Name() + "/comm")
		if err != nil {
			continue
		}
		if strings.HasPrefix(strings.TrimSpace(string(b)), commPrefix) {
			out = append(out, pid)
		}
	}
	return out
}

func procRunning() bool { return len(procPIDs()) > 0 }

// startDirect 是老控制台不在时的兜底：原厂脚本把 MAIN / SOUND / GUI
// 三个进程按绝对路径拉起并各自重定向日志，脚本本身立即返回。
func startDirect() error {
	if _, err := os.Stat(xiaozhiScript); err != nil {
		return fmt.Errorf("小智启动脚本不可用: %w", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "/bin/bash", xiaozhiScript)
	cmd.Dir = xiaozhiDir
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("执行 %s 失败: %w (%s)", xiaozhiScript, err, strings.TrimSpace(string(out)))
	}
	return nil
}

// killDirect 先 TERM 再 KILL，确保不会留一份小智在后台占着屏幕和喇叭。
func killDirect() error {
	pids := procPIDs()
	for _, pid := range pids {
		_ = syscall.Kill(pid, syscall.SIGTERM)
	}
	if len(pids) == 0 {
		return nil
	}
	deadline := time.Now().Add(800 * time.Millisecond)
	for time.Now().Before(deadline) {
		if !procRunning() {
			return nil
		}
		time.Sleep(100 * time.Millisecond)
	}
	for _, pid := range procPIDs() {
		_ = syscall.Kill(pid, syscall.SIGKILL)
	}
	return nil
}
