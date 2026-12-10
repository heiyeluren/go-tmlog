package tmlog

import (
	"fmt"
	"os"
	"os/signal"
	"syscall"
)

// FlushOnPanic 用于 defer：发生 panic 时先记录一条 FATAL（含 panic 值与调用栈）并把默认 Core
// 的缓冲刷到底层，再继续向上 panic（进程照常崩溃，退出码与堆栈输出不变）。
//
//	func main() {
//		defer tmlog.FlushOnPanic()
//		...
//	}
//
// 业务协程同样需要在协程入口 defer，panic 不会跨协程传递。
func FlushOnPanic() {
	if r := recover(); r != nil {
		c := Default()
		c.Logger("").Fatalw("panic", String("panic", fmt.Sprint(r)), String("stack", captureStack(1)))
		_ = c.Flush()
		panic(r)
	}
}

// CloseOnSignal 在收到指定信号（默认 SIGTERM、SIGINT）时关闭默认 Core（刷盘），
// 然后恢复该信号的默认处理并重新发给自己，使进程按原语义退出（退出码不变）。
// 返回的函数用于取消监听。适合容器优雅退出。
func CloseOnSignal(sigs ...os.Signal) (stop func()) {
	if len(sigs) == 0 {
		sigs = []os.Signal{syscall.SIGTERM, os.Interrupt}
	}
	ch := make(chan os.Signal, 1)
	done := make(chan struct{})
	signal.Notify(ch, sigs...)
	go func() {
		select {
		case sig := <-ch:
			_ = Default().Close()
			signal.Reset(sig)
			if p, err := os.FindProcess(os.Getpid()); err == nil {
				if p.Signal(sig) == nil {
					return
				}
			}
			os.Exit(1)
		case <-done:
		}
	}()
	return func() {
		signal.Stop(ch)
		close(done)
	}
}

// ReopenOnSignal 在收到指定信号（默认 SIGHUP）时重新打开默认 Core 的所有日志文件，
// 用于配合外部 logrotate 的 create 模式或 mv。返回的函数用于取消监听。
func ReopenOnSignal(sigs ...os.Signal) (stop func()) {
	if len(sigs) == 0 {
		sigs = []os.Signal{syscall.SIGHUP}
	}
	ch := make(chan os.Signal, 4)
	done := make(chan struct{})
	signal.Notify(ch, sigs...)
	go func() {
		for {
			select {
			case <-ch:
				if err := Default().Reopen(); err != nil {
					Default().onErr(err)
				}
			case <-done:
				return
			}
		}
	}()
	return func() {
		signal.Stop(ch)
		close(done)
	}
}
