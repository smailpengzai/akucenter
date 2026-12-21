//go:build linux

package render

import (
	"os"
	"syscall"
)

// readFontFile 把字体文件以只读私有 mmap 的方式交给 sfnt 使用。
//
// sfnt.Parse 会直接持有传入的 []byte（source.b），不会复制，因此这里可以
// 用 mmap 替代 os.ReadFile：字体字节从「匿名堆内存」变成「文件映射的干净页」，
// 内核在内存紧张时可直接回收，进程的 Private_Dirty / RSS 会明显下降。
// 映射随进程生命周期保留（字体一直要用），失败则回退到 ReadFile。
func readFontFile(path string) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return nil, err
	}
	n := int(st.Size())
	if n <= 0 || n > 64<<20 {
		return os.ReadFile(path)
	}
	b, err := syscall.Mmap(int(f.Fd()), 0, n, syscall.PROT_READ, syscall.MAP_PRIVATE)
	if err != nil {
		return os.ReadFile(path)
	}
	return b, nil
}
