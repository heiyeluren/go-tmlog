//go:build !unix

package tmlog

import (
	"errors"
	"os"
)

// Windows 等平台暂不支持崩溃安全缓冲，Core 会回退为堆内存并通过 ErrorHandler 告警。
const mmapSupported = false

func mapFile(*os.File, int) ([]byte, error) { return nil, errors.New("mmap not supported") }

func unmapFile([]byte) error { return nil }

func lockFile(*os.File) error { return nil }
