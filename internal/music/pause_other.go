//go:build !linux

package music

import "errors"

// Windows / macOS 上仅保证可编译（本地 go build / go vet 用），
// 真机运行的是 linux 版本。
func pauseProcess(int) error  { return errors.New("暂停仅在 Linux 设备上可用") }
func resumeProcess(int) error { return nil }
