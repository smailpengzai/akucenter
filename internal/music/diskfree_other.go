//go:build !linux

package music

// cacheDiskFreeBytes 非 Linux（本地编译/单测）不检查磁盘余量。
func cacheDiskFreeBytes(dir string) int64 { return -1 }
