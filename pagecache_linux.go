//go:build linux && (amd64 || arm64 || riscv64 || loong64 || ppc64le || s390x)

package tmlog

import (
	"os"
	"syscall"
)

const fadvDontNeed = 4 // POSIX_FADV_DONTNEED

// dropPageCache 先把文件数据写回磁盘（脏页无法被丢弃），再建议内核丢弃该文件的页缓存。
func dropPageCache(f *os.File) error {
	fd := int(f.Fd())
	if err := syscall.Fdatasync(fd); err != nil {
		return err
	}
	if _, _, e := syscall.Syscall6(syscall.SYS_FADVISE64, uintptr(fd), 0, 0, fadvDontNeed, 0, 0); e != 0 {
		return e
	}
	return nil
}

const fallocKeepSize = 1 // FALLOC_FL_KEEP_SIZE：只分配空间，不改变文件长度

// preallocate 为文件预分配 size 字节磁盘空间（文件长度不变，不影响追加写与读取）。
func preallocate(f *os.File, size int64) error {
	err := syscall.Fallocate(int(f.Fd()), fallocKeepSize, 0, size)
	if err == syscall.EOPNOTSUPP || err == syscall.ENOSYS {
		return nil // 文件系统不支持时静默跳过
	}
	return err
}
