//go:build unix

package tmlog

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// 依赖 kill / 信号的崩溃安全测试（仅 unix）。

// 子进程入口：根据环境变量执行崩溃场景（由父测试启动）。
func TestCrashChild(t *testing.T) {
	mode := os.Getenv("TMLOG_CRASH_CHILD")
	if mode == "" {
		t.Skip("child process only")
	}
	path := os.Getenv("TMLOG_CRASH_PATH")
	n, _ := strconv.Atoi(os.Getenv("TMLOG_CRASH_N"))
	c, err := New(Config{Outputs: []Output{{Path: path}}, Rotate: RotateConfig{Cron: CronNone},
		CrashSafe: true, FlushInterval: time.Hour, BufferSize: 1 << 20, DisableCaller: true})
	if err != nil {
		fmt.Println("ERR", err)
		os.Exit(2)
	}
	switch mode {
	case "kill":
		l := c.Logger("id")
		for i := 0; i < n; i++ {
			l.Noticew("crash", Int("i", i))
		}
		syscall.Kill(os.Getpid(), syscall.SIGKILL)
	case "kill-partial": // 先刷出前一半，再写后一半后被杀
		l := c.Logger("id")
		for i := 0; i < n/2; i++ {
			l.Noticew("crash", Int("i", i))
		}
		c.Flush()
		for i := n / 2; i < n; i++ {
			l.Noticew("crash", Int("i", i))
		}
		syscall.Kill(os.Getpid(), syscall.SIGKILL)
	case "sigterm":
		SetDefault(c)
		CloseOnSignal()
		l := c.Logger("id")
		for i := 0; i < n; i++ {
			l.Noticew("crash", Int("i", i))
		}
		syscall.Kill(os.Getpid(), syscall.SIGTERM)
		time.Sleep(5 * time.Second)
		os.Exit(3) // 不应走到这里
	}
}

func runCrashChild(t *testing.T, mode, path string, n int) *exec.ExitError {
	t.Helper()
	cmd := exec.Command(os.Args[0], "-test.run=^TestCrashChild$", "-test.count=1")
	cmd.Env = append(os.Environ(), "TMLOG_CRASH_CHILD="+mode, "TMLOG_CRASH_PATH="+path, "TMLOG_CRASH_N="+strconv.Itoa(n))
	out, err := cmd.CombinedOutput()
	var ee *exec.ExitError
	if !errors.As(err, &ee) {
		t.Fatalf("child should die by signal, err=%v out=%s", err, out)
	}
	return ee
}

var crashLine = regexp.MustCompile(`\] crash i=(\d+)$`)

func checkCrashLines(t *testing.T, path string, n int) {
	t.Helper()
	data, _ := os.ReadFile(path)
	lines := strings.Split(strings.TrimSuffix(string(data), "\n"), "\n")
	if len(lines) != n {
		t.Fatalf("lines = %d, want %d", len(lines), n)
	}
	for i, ln := range lines {
		m := crashLine.FindStringSubmatch(ln)
		if m == nil || m[1] != strconv.Itoa(i) {
			t.Fatalf("line %d = %q", i, ln)
		}
	}
}

// T-CRASH-04 / 05：kill -9 后重启补写，不丢不重
func TestCrash_KillRecovery(t *testing.T) {
	for _, mode := range []string{"kill", "kill-partial"} {
		t.Run(mode, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "app.log")
			const n = 5000
			ee := runCrashChild(t, mode, path, n)
			if ws, ok := ee.Sys().(syscall.WaitStatus); !ok || ws.Signal() != syscall.SIGKILL {
				t.Fatalf("child not killed by SIGKILL: %v", ee)
			}
			before, _ := os.ReadFile(path)
			if mode == "kill" && len(before) != 0 {
				t.Fatalf("nothing should be on disk before recovery, got %d bytes", len(before))
			}
			// 重启：自动补写
			c, err := New(Config{Outputs: []Output{{Path: path}}, Rotate: RotateConfig{Cron: CronNone},
				CrashSafe: true, BufferSize: 1 << 20, DisableCaller: true})
			if err != nil {
				t.Fatal(err)
			}
			if s := c.Stats()[0]; mode == "kill" && s.Recovered != n {
				t.Errorf("Recovered = %d, want %d", s.Recovered, n)
			}
			c.Close()
			checkCrashLines(t, path, n)
			// 再次启动不应重复补写
			c2, _ := New(Config{Outputs: []Output{{Path: path}}, Rotate: RotateConfig{Cron: CronNone}, CrashSafe: true, BufferSize: 1 << 20})
			c2.Close()
			checkCrashLines(t, path, n)
		})
	}
}

// T-CRASH-02：SIGTERM 时刷盘并按原信号退出
func TestCrash_CloseOnSignal(t *testing.T) {
	path := filepath.Join(t.TempDir(), "app.log")
	ee := runCrashChild(t, "sigterm", path, 1000)
	if ws, ok := ee.Sys().(syscall.WaitStatus); !ok || ws.Signal() != syscall.SIGTERM {
		t.Fatalf("child should exit by SIGTERM: %v", ee)
	}
	os.Remove(path + ".mmbuf") // 正常关闭后 mmbuf 为空闲状态，这里只校验日志文件
	checkCrashLines(t, path, 1000)
}

// T-CRASH-03：SIGHUP 重开文件
func TestCrash_ReopenOnSignal(t *testing.T) {
	c, p := fileCore(t, Config{FlushMode: FlushImmediate})
	SetDefault(c)
	defer defaultCore.Store(nil)
	stop := ReopenOnSignal()
	defer stop()
	l := c.Logger("id")
	l.Notice("old-file")
	os.Rename(p, p+".rotated")
	syscall.Kill(os.Getpid(), syscall.SIGHUP)
	waitFor(t, 2*time.Second, func() bool {
		l.Notice("new-file")
		return fileHas(p, "new-file")
	})
	if !fileHas(p+".rotated", "old-file") {
		t.Fatal("old content lost")
	}
}
