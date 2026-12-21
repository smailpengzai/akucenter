//go:build !linux

package xiaozhi

import "errors"

// Windows / macOS 本机预览没有 /dev/input，也没有小智的三个二进制。
// HTTP 那条路仍然可以指向任意 mock 服务，直接启停则明确报错。
func procRunning() bool { return false }

func startDirect() error {
	return errors.New("非 Linux 平台无法直接拉起小智（本机预览只能走 :80 接口）")
}

func killDirect() error { return nil }
