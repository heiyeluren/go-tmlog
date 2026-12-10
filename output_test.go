package tmlog

import (
	"io"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// slowWriter 每次写入前等待 gate，用来制造背压。
type slowWriter struct {
	MemoryWriter
	delay  time.Duration
	writes atomic.Int32
	syncs  atomic.Int32
}

func (s *slowWriter) Write(p []byte) (int, error) {
	time.Sleep(s.delay)
	s.writes.Add(1)
	return s.MemoryWriter.Write(p)
}

func (s *slowWriter) Sync() error { s.syncs.Add(1); return nil }

func asyncCore(t testing.TB, w *slowWriter, cfg Config) *Core {
	t.Helper()
	cfg.Outputs = []Output{{Writer: w}}
	cfg.DisableCaller = true
	c, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Close() })
	return c
}

func waitFor(t *testing.T, d time.Duration, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(d)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(2 * time.Millisecond)
	}
	t.Fatal("condition not met in time")
}

// T-ASYNC-01：定时刷盘
func TestAsync_IntervalFlush(t *testing.T) {
	w := &slowWriter{}
	c := asyncCore(t, w, Config{FlushInterval: 20 * time.Millisecond})
	c.Logger("id").Notice("tick")
	waitFor(t, time.Second, func() bool { return strings.Contains(w.String(), "tick") })
}

// T-ASYNC-02：半满提前刷盘
func TestAsync_HalfFullKick(t *testing.T) {
	w := &slowWriter{}
	c := asyncCore(t, w, Config{FlushInterval: time.Hour, BufferSize: 4096})
	l := c.Logger("id")
	for i := 0; i < 60; i++ { // 约 60*50 字节 > 2048
		l.Notice("0123456789")
	}
	waitFor(t, time.Second, func() bool { return w.writes.Load() > 0 })
}

// T-ASYNC-03：阻塞策略下慢 Writer 不死锁且不丢
func TestAsync_BlockNoDeadlock(t *testing.T) {
	w := &slowWriter{delay: time.Millisecond}
	c := asyncCore(t, w, Config{BufferSize: 1024, FlushInterval: time.Hour, Overflow: OverflowBlock})
	var wg sync.WaitGroup
	for g := 0; g < 8; g++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			l := c.Logger("id")
			for i := 0; i < 200; i++ {
				l.Notice("block-test-message")
			}
		}()
	}
	done := make(chan struct{})
	go func() { wg.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("producers deadlocked")
	}
	c.Close()
	if n := len(w.Lines()); n != 1600 {
		t.Fatalf("lines = %d", n)
	}
	if s := c.Stats()[0]; s.Dropped != 0 || s.Lines != 1600 {
		t.Fatalf("stats %+v", s)
	}
}

// T-ASYNC-04：drop 计数准确；drop_low 保留 fatal/warning
func TestAsync_DropPolicies(t *testing.T) {
	w := &slowWriter{delay: 20 * time.Millisecond}
	c := asyncCore(t, w, Config{BufferSize: 512, FlushInterval: time.Hour, Overflow: OverflowDrop})
	l := c.Logger("id")
	for i := 0; i < 200; i++ {
		l.Notice("drop-test-message")
	}
	c.Close()
	s := c.Stats()[0]
	if s.Dropped == 0 || int(s.Lines)+int(s.Dropped) != 200 || len(w.Lines()) != int(s.Lines) {
		t.Fatalf("drop stats %+v written=%d", s, len(w.Lines()))
	}

	w2 := &slowWriter{delay: 5 * time.Millisecond}
	c2 := asyncCore(t, w2, Config{BufferSize: 512, FlushInterval: time.Hour, Overflow: OverflowDropLow, AsyncFatal: true})
	l2 := c2.Logger("id")
	for i := 0; i < 100; i++ {
		l2.Debug("low")
		l2.Warning("important")
	}
	c2.Close()
	if n := strings.Count(w2.String(), "important"); n != 100 {
		t.Fatalf("warning dropped: %d/100", n)
	}
	if c2.Stats()[0].Dropped == 0 {
		t.Fatal("expected low-level drops")
	}
}

// T-ASYNC-05：Close 刷盘、幂等、关闭后写入计入丢弃
func TestAsync_CloseFlushes(t *testing.T) {
	w := &slowWriter{}
	c := asyncCore(t, w, Config{FlushInterval: time.Hour})
	l := c.Logger("id")
	for i := 0; i < 100; i++ {
		l.Notice("m")
	}
	if err := c.Close(); err != nil {
		t.Fatal(err)
	}
	if err := c.Close(); err != nil {
		t.Fatal(err)
	}
	if n := len(w.Lines()); n != 100 {
		t.Fatalf("lines after close = %d", n)
	}
	l.Notice("after close")
	if c.Stats()[0].Dropped != 1 {
		t.Fatal("write after close should be counted as dropped")
	}
	if err := c.Flush(); err != nil {
		t.Fatal(err)
	}
}

// T-ASYNC-06：Fatal 返回时已写出
func TestAsync_FatalSync(t *testing.T) {
	w := &slowWriter{}
	c := asyncCore(t, w, Config{FlushInterval: time.Hour})
	c.Logger("id").Fatal("now")
	if !strings.Contains(w.String(), "now") {
		t.Fatal("fatal not synchronously flushed")
	}
}

// T-ASYNC-07：fsync 策略
func TestAsync_FsyncPolicies(t *testing.T) {
	w := &slowWriter{}
	c := asyncCore(t, w, Config{FlushInterval: time.Hour, Fsync: FsyncAlways})
	l := c.Logger("id")
	for i := 0; i < 3; i++ {
		l.Notice("x")
		c.Flush()
	}
	if w.syncs.Load() < 3 {
		t.Fatalf("always: syncs = %d", w.syncs.Load())
	}
	w2 := &slowWriter{}
	c2 := asyncCore(t, w2, Config{FlushInterval: time.Hour})
	c2.Logger("id").Notice("x")
	c2.Flush()
	if w2.syncs.Load() != 0 {
		t.Fatalf("none: syncs = %d", w2.syncs.Load())
	}
}

// T-ASYNC-08：单条大于缓冲区
func TestAsync_OversizeEntry(t *testing.T) {
	w := &slowWriter{}
	c := asyncCore(t, w, Config{BufferSize: 4096, FlushInterval: time.Hour})
	big := strings.Repeat("x", 20000)
	l := c.Logger("id")
	l.Notice("small")
	l.Notice(big)
	l.Notice("after")
	c.Close()
	lines := w.Lines()
	if len(lines) != 3 || !strings.HasSuffix(lines[1], big) {
		t.Fatalf("oversize entry broken: %d lines", len(lines))
	}
}

// T-ASYNC-09：高并发 + 小缓冲反复写满，FlushInterval=1h 使定时器无法兜底，
// 任何一次唤醒丢失（如段换出又换回的 ABA）都会表现为超时。
func TestAsync_NoLostWakeup(t *testing.T) {
	for round := 0; round < 30; round++ {
		w := &slowWriter{}
		c := asyncCore(t, w, Config{BufferSize: 4096, FlushInterval: time.Hour})
		l := c.Logger("id")
		var wg sync.WaitGroup
		for g := 0; g < 16; g++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				for i := 0; i < 500; i++ {
					l.Notice("lost-wakeup-regression")
				}
			}()
		}
		done := make(chan struct{})
		go func() { wg.Wait(); close(done) }()
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Fatalf("round %d: producers stalled (lost wakeup)", round)
		}
		c.Close()
		if n := len(w.Lines()); n != 16*500 {
			t.Fatalf("round %d: lines = %d", round, n)
		}
	}
}

// T-ASYNC-10：丢弃策略 + CPU 超订（协程数远多于核数、只打日志）时，刷盘不能被饿住。
// 回归：曾因等待"拷贝途中被抢占的写入方"而几乎停摆，丢弃率接近 100%。
func TestAsync_DropUnderCPUOversubscription(t *testing.T) {
	c, err := New(Config{Outputs: []Output{{Writer: io.Discard}}, DisableCaller: true, Overflow: OverflowDrop})
	if err != nil {
		t.Fatal(err)
	}
	l := c.Logger("id")
	var stop atomic.Bool
	var calls atomic.Int64
	var wg sync.WaitGroup
	for g := 0; g < 8*runtime.NumCPU(); g++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			var n int64
			for !stop.Load() {
				l.Noticew("oversubscribed", Int("n", int(n)))
				n++
			}
			calls.Add(n)
		}()
	}
	time.Sleep(500 * time.Millisecond)
	stop.Store(true)
	wg.Wait()
	c.Close()
	s := c.Stats()[0]
	if ratio := float64(s.Dropped) / float64(calls.Load()); ratio > 0.05 {
		t.Fatalf("drop ratio %.1f%% (dropped=%d calls=%d): flusher starved", ratio*100, s.Dropped, calls.Load())
	}
}

// 不变量：备用段从被换下到再次发布之前一直处于封口状态，持有旧指针的写入方无法写入。
// 回归：曾在交换时先解封再发布，旧指针写入方的两条日志可能分属两段且先后颠倒。
func TestAsync_SpareStaysSealedUntilPublished(t *testing.T) {
	o := newAsyncOutput("t", io.Discard, false, 4096, time.Hour, OverflowBlock, FsyncNone, func(error) {})
	defer o.close()
	o.write([]byte("x\n"), LevelNotice)
	first := o.active.Load()
	o.flushOnce(false) // first 被换下成为备用段
	if o.spare != first || first.reserved.Load() < sealMark {
		t.Fatal("swapped-out segment must stay sealed")
	}
	first.prepare() // 交换的第一步：清理计数，但仍应封口
	if first.reserved.Add(2)-2 < sealMark {
		t.Fatal("prepare must not unseal the spare segment")
	}
	o.write([]byte("y\n"), LevelNotice)
	o.flushOnce(false) // 再次交换：first 发布并解封
	if o.active.Load() != first || first.reserved.Load() >= sealMark {
		t.Fatal("published segment should be open")
	}
}

// 回归：初始备用段必须封口；open 不能抹掉发布后的合法预留。
// 曾因初始备用段未封口，首次交换时"发布后、解封前"的合法写入被清零，导致数据覆盖与刷盘永久等待。
func TestAsync_InitialSpareSealedAndOpenIsCAS(t *testing.T) {
	o := newAsyncOutput("t", io.Discard, false, 4096, time.Hour, OverflowBlock, FsyncNone, func(error) {})
	defer o.close()
	if o.spare.reserved.Load() < sealMark {
		t.Fatal("initial spare must be sealed")
	}
	s := newSegment(64) // 未封口的段：open 不得清零已有预留
	s.reserved.Add(10)
	s.open()
	if s.reserved.Load() != 10 {
		t.Fatal("open wiped a valid reservation")
	}
	s.seal()
	s.reserved.Add(3) // 封口期间失败的预留
	s.open()
	if s.reserved.Load() != 0 {
		t.Fatal("open should reset a sealed segment")
	}
}
