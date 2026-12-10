//go:build !(linux && (amd64 || arm64 || riscv64 || loong64 || ppc64le || s390x))

package tmlog

import "os"

// 非 Linux 平台：DropPageCache / Preallocate 为空操作。
func dropPageCache(*os.File) error { return nil }

func preallocate(*os.File, int64) error { return nil }
