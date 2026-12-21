//go:build linux

package music

import (
	"fmt"
	"syscall"
)

// pauseProcess / resumeProcess 用 SIGSTOP / SIGCONT 控制 GStreamer 进程。
// 设备是 Linux/ARMv7；非 Linux 平台只用于本地编译校验，见 pause_other.go。
func pauseProcess(pid int) error {
	if err := syscall.Kill(pid, syscall.SIGSTOP); err != nil {
		return fmt.Errorf("暂停播放失败: %w", err)
	}
	return nil
}

func resumeProcess(pid int) error {
	if err := syscall.Kill(pid, syscall.SIGCONT); err != nil {
		return fmt.Errorf("恢复播放失败: %w", err)
	}
	return nil
}
