//go:build linux

package music

import "syscall"

// cacheDiskFreeBytes 返回 dir 所在分区普通用户可用字节数（r61：判断大曲磁盘池
// 是否还有空间）。失败返回 -1，调用方按「未知」放行。
func cacheDiskFreeBytes(dir string) int64 {
	var st syscall.Statfs_t
	if err := syscall.Statfs(dir, &st); err != nil {
		return -1
	}
	return int64(st.Bavail) * int64(st.Bsize)
}
