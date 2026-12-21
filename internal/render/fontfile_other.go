//go:build !linux

package render

import "os"

// 非 Linux（本机 Windows 预览）直接读文件；只有 ARM/Linux 设备才走 mmap。
func readFontFile(path string) ([]byte, error) { return os.ReadFile(path) }
