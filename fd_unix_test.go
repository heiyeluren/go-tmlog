//go:build unix

package tmlog

import "syscall"

// openFDs 统计当前进程打开的文件描述符数（逐个 Fstat，macOS/Linux 通用）。
func openFDs() int {
	n := 0
	var st syscall.Stat_t
	for fd := 0; fd < 4096; fd++ {
		if syscall.Fstat(fd, &st) == nil {
			n++
		}
	}
	return n
}
