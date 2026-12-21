//go:build !linux

package input

import "log"

// Windows / macOS 本机预览没有 /dev/input，按键模块只保留 Web 模拟链路。
func (m *Manager) startDevices() {
	log.Printf("物理按键: 当前平台无 evdev，仅提供 Web 模拟")
}

func (m *Manager) applyGrab() {}
