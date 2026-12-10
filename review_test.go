package tmlog

import (
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// 独立代码审查发现的问题的回归测试。

// 审查#1：Close 与并发写入竞争。每次调用要么写出、要么计入 Dropped，不能丢失、不能崩溃
// （CrashSafe 下曾可能写入已解除映射的内存导致进程崩溃）。
func TestReview_CloseRacesWithWriters(t *testing.T) {
	for _, crash := range []bool{false, true} {
		if crash && !mmapSupported {
			continue
		}
		for round := 0; round < 20; round++ {
			p := filepath.Join(t.TempDir(), "c.log")
			c, err := New(Config{Outputs: []Output{{Path: p}}, Rotate: RotateConfig{Cron: CronNone},
				CrashSafe: crash, BufferSize: 4096, DisableCaller: true, ErrorHandler: func(error) {}})
			if err != nil {
				t.Fatal(err)
			}
			var calls atomic.Int64
			var wg sync.WaitGroup
			start := make(chan struct{})
			for g := 0; g < 16; g++ {
				wg.Add(1)
				go func() {
					defer wg.Done()
					l := c.Logger("id")
					<-start
					for i := 0; i < 300; i++ {
						l.Notice("close-race")
						calls.Add(1)
					}
				}()
			}
			close(start)
			time.Sleep(time.Duration(round%5) * 100 * time.Microsecond)
			c.Close()
			wg.Wait()
			s := c.Stats()[0]
			data, _ := os.ReadFile(p)
			onDisk := uint64(strings.Count(string(data), "\n"))
			if onDisk != s.Lines || s.Lines+s.Dropped != uint64(calls.Load()) {
				t.Fatalf("crash=%v round %d: disk=%d lines=%d dropped=%d calls=%d",
					crash, round, onDisk, s.Lines, s.Dropped, calls.Load())
			}
		}
	}
}

// 审查#2：启动时清理不能处理尚未打开的当前文件（同一时段内重启续写）。
func TestReview_StartupMillKeepsCurrentFile(t *testing.T) {
	dir := t.TempDir()
	base := filepath.Join(dir, "x.log")
	cur := base + ".20261208_10"
	os.WriteFile(cur, []byte("before-restart\n"), 0o644)
	os.WriteFile(base+".20261208_08", []byte("old\n"), 0o644)
	clk := newClock(time.Date(2026, 12, 8, 10, 30, 0, 0, time.Local))
	r := newRF(t, base, RotateConfig{Cron: CronHour, Compress: true, MaxBackups: 5}, clk)
	time.Sleep(50 * time.Millisecond) // 旧实现：此时清理协程已在压缩当前文件
	if _, err := os.Stat(cur + ".gz"); err == nil {
		t.Fatal("current file compressed before being opened")
	}
	write(t, r, "after-restart\n")
	waitDir(t, dir, "x.log.20261208_10", "x.log.20261208_08.gz")
	if got := readFile(t, cur); got != "before-restart\nafter-restart\n" {
		t.Fatalf("current file content %q", got)
	}
}

// 审查#3：补写失败时保留遗留数据（改名为 .mmbuf.failed.*），不清空。
func TestReview_CrashRecoveryDeliverFailureKeepsData(t *testing.T) {
	if !mmapSupported {
		t.Skip("unix only")
	}
	dir := t.TempDir()
	path := filepath.Join(dir, "a.log.mmbuf")
	// 构造一个"崩溃遗留"的缓冲：段 0 活跃、含两行数据，不经过 close（不标记空闲）
	cb, _, err := openCrashBuffer(path, 4096, func([]byte) error { return nil })
	if err != nil {
		t.Fatal(err)
	}
	seg := cb.segment(0, 4096)
	seg.reset()
	copy(seg.buf, "line-1\nline-2\n")
	unmapFile(cb.mem)
	cb.f.Close()

	_, _, err = openCrashBuffer(path, 4096, func([]byte) error { return errors.New("disk full") })
	if err == nil {
		t.Fatal("deliver failure should be reported")
	}
	matches, _ := filepath.Glob(path + ".failed.*")
	if len(matches) != 1 {
		t.Fatalf("failed buffer not kept: %v", listDir(t, dir))
	}
	kept, _ := os.ReadFile(matches[0])
	if string(recoverCrashData(kept)) != "line-1\nline-2\n" {
		t.Fatal("kept buffer lost its data")
	}
	// 成功补写后才重置
	var got string
	cb2, n, err := openCrashBuffer(matches[0], 4096, func(b []byte) error { got = string(b); return nil })
	if err != nil || n != 2 || got != "line-1\nline-2\n" {
		t.Fatalf("recover from kept file: n=%d got=%q err=%v", n, got, err)
	}
	cb2.close()
}

// 审查#4：同一日志文件的 .mmbuf 只能被一个实例使用；第二个实例禁用 CrashSafe 并告警，数据不互相破坏。
func TestReview_CrashBufferExclusive(t *testing.T) {
	if !mmapSupported {
		t.Skip("unix only")
	}
	p := filepath.Join(t.TempDir(), "a.log")
	var warned atomic.Value
	c1, err := New(Config{Outputs: []Output{{Path: p}}, Rotate: RotateConfig{Cron: CronNone}, CrashSafe: true, DisableCaller: true})
	if err != nil {
		t.Fatal(err)
	}
	c2, err := New(Config{Outputs: []Output{{Path: p}}, Rotate: RotateConfig{Cron: CronNone}, CrashSafe: true, DisableCaller: true,
		ErrorHandler: func(e error) { warned.Store(e) }})
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 1000; i++ {
		c1.Logger("a").Notice("from-c1")
		c2.Logger("b").Notice("from-c2")
	}
	c2.Close()
	c1.Close()
	if e, _ := warned.Load().(error); e == nil || !errors.Is(e, errCrashLocked) {
		t.Fatalf("second instance should be warned, got %v", warned.Load())
	}
	data, _ := os.ReadFile(p)
	s := string(data)
	if strings.Count(s, "from-c1") != 1000 || strings.Count(s, "from-c2") != 1000 || strings.ContainsRune(s, 0) {
		t.Fatalf("c1=%d c2=%d nul=%v", strings.Count(s, "from-c1"), strings.Count(s, "from-c2"), strings.ContainsRune(s, 0))
	}
}

// 审查#5：ErrorHandler 里再写同一个 Core 不能死锁（同步输出与异步输出 + 阻塞策略）。
func TestReview_ErrorHandlerReentrancy(t *testing.T) {
	for _, sync := range []bool{true, false} {
		fw := &faultWriter{err: errors.New("broken")}
		fw.failing.Store(true)
		var c *Core
		var handled atomic.Int32
		c, err := New(Config{
			Outputs: []Output{{Writer: fw, Sync: sync}}, BufferSize: 4096, DisableCaller: true,
			ErrorHandler: func(e error) {
				handled.Add(1)
				c.Logger("h").Warning("handler saw: " + e.Error()) // 重入同一个 Core
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		done := make(chan struct{})
		go func() {
			for i := 0; i < 2000; i++ {
				c.Logger("id").Notice("trigger-error")
			}
			c.Close()
			close(done)
		}()
		select {
		case <-done:
		case <-time.After(20 * time.Second):
			t.Fatalf("sync=%v: deadlock with re-entrant ErrorHandler", sync)
		}
		if handled.Load() == 0 {
			t.Fatalf("sync=%v: handler never called", sync)
		}
	}
}

// 审查（低危）：关闭后同步输出的写入计入 Dropped；超大 MaxAgeDays 不误删；脱敏模式缺省 Mask 不 panic。
func TestReview_LowSeverity(t *testing.T) {
	c, w := memCore(t, Config{DisableCaller: true})
	c.Close()
	c.Logger("id").Notice("after-close")
	if c.Stats()[0].Dropped != 1 || strings.Contains(w.String(), "after-close") {
		t.Fatalf("sync output after close: %+v", c.Stats()[0])
	}

	dir := t.TempDir()
	base := filepath.Join(dir, "x.log")
	clk := newClock(time.Date(2026, 12, 2, 10, 0, 0, 0, time.Local))
	os.WriteFile(base+".20261201", []byte("y\n"), 0o644)
	r := newRF(t, base, RotateConfig{Cron: CronDay, MaxAgeDays: 1 << 30}, clk)
	write(t, r, "x\n")
	time.Sleep(50 * time.Millisecond)
	if !exists(base + ".20261201") {
		t.Fatal("huge MaxAgeDays deleted history")
	}

	c2, w2 := memCore(t, Config{DisableCaller: true, Redact: &RedactConfig{Patterns: []RedactPattern{
		{Name: "nomask", Re: regexp.MustCompile(`secret\d+`)}, {Name: "nore"}}}})
	c2.Logger("id").Notice("token secret42 here")
	if !strings.Contains(w2.String(), "token ****** here") {
		t.Fatalf("nil mask fallback: %q", w2.String())
	}
}

// 采样窗口切换在并发下计数准确：每个窗口恰好放行 First 条。
func TestReview_SamplerWindowConcurrent(t *testing.T) {
	s := newSampler(&SamplingConfig{Tick: time.Second, First: 50})
	base := time.Unix(1_800_000_000, 0)
	for w := 0; w < 5; w++ {
		now := base.Add(time.Duration(w) * time.Second)
		var allowed atomic.Int32
		var wg sync.WaitGroup
		for g := 0; g < runtime.NumCPU()*2; g++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				for i := 0; i < 200; i++ {
					if s.allow(LevelNotice, "m", now) {
						allowed.Add(1)
					}
				}
			}()
		}
		wg.Wait()
		if allowed.Load() != 50 {
			t.Fatalf("window %d allowed %d, want 50", w, allowed.Load())
		}
	}
}

// 熔断：底层持续失败时，后续写入不再每条付出完整重试退避；恢复后立即正常。
func TestReview_WriteBreaker(t *testing.T) {
	fw := &faultWriter{err: errors.New("broken")}
	fw.failing.Store(true)
	c, err := New(Config{Outputs: []Output{{Writer: fw, Sync: true}}, DisableCaller: true, ErrorHandler: func(error) {}})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	l := c.Logger("id")
	l.Notice("first") // 完整重试后失败，开启熔断
	start := time.Now()
	for i := 0; i < 1000; i++ {
		l.Notice("during-outage")
	}
	if d := time.Since(start); d > 500*time.Millisecond {
		t.Fatalf("1000 writes during outage took %v (breaker not effective)", d)
	}
	fw.failing.Store(false)
	l.Notice("recovered")
	if !strings.Contains(fw.String(), "recovered") || c.Stats()[0].Lost != 1001 {
		t.Fatalf("after recovery: lost=%d out=%q", c.Stats()[0].Lost, fw.String())
	}
}
