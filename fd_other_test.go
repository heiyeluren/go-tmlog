//go:build !unix

package tmlog

func openFDs() int { return -1 }
