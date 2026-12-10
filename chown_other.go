//go:build !linux

package tmlog

import "os"

func chownLike(string, os.FileInfo) error { return nil }
