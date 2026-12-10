//go:build linux

package tmlog

import (
	"os"
	"syscall"
)

// chownLike 把 name 的属主设置为与 fi 相同（进程以 root 启动后降权时保持日志属主一致）。
func chownLike(name string, fi os.FileInfo) error {
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok {
		return nil
	}
	if err := os.Chown(name, int(st.Uid), int(st.Gid)); err != nil && !os.IsPermission(err) {
		return err
	}
	return nil
}
