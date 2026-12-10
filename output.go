package tmlog

import (
	"bytes"
	"errors"
	"io"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
)

// OverflowPolicy 决定异步缓冲区写满时如何处理新日志。
type OverflowPolicy int

// 溢出策略。
const (
	// OverflowBlock 阻塞调用方直到后台写出（默认，不丢日志）。
	OverflowBlock OverflowPolicy = iota
	// OverflowDrop 直接丢弃并计数，业务协程永不阻塞。
	OverflowDrop
	// OverflowDropLow 丢弃 notice/trace/debug，fatal/warning 仍然阻塞等待，保证错误日志不丢。
	OverflowDropLow
)

// FsyncPolicy 决定何时调用 fsync。
type FsyncPolicy int

// fsync 策略（类似 Redis appendfsync）。
const (
	FsyncNone     FsyncPolicy = iota // 不主动 fsync，交给操作系统（默认，性能最好）
	FsyncInterval                    // 最多每秒一次
	FsyncAlways                      // 每批写出后都 fsync（最安全，最慢）
)

// OutputStats 是单个输出的统计。
type OutputStats struct {
	Name        string
	Lines       uint64 // 已接收的行数
	Bytes       uint64 // 已接收的字节数
	Dropped     uint64 // 因缓冲满或已关闭而丢弃的行数
	WriteErrors uint64 // 底层写失败次数
	Flushes     uint64 // 批量写出次数
	Rotations   uint64 // 切割次数（仅文件输出）
	Lost        uint64 // 重试后仍写失败而丢失的行数（已交给 FallbackWriter 的也计入）
	Recovered   uint64 // 启动时从崩溃安全缓冲中补写的行数
}

type outputCounters struct {
	lines, bytes, dropped, writeErrors, flushes, lost, recovered atomic.Uint64
	failUntil                                                    atomic.Int64 // 熔断截止时间（UnixNano）：此前的写入只尝试一次、不退避重试
}

// writeBreakerWindow 是写失败后的熔断时长：底层持续故障（如磁盘损坏）时，
// 避免每条日志都付出完整的重试退避（约 11ms）而拖慢业务。
var writeBreakerWindow = time.Second

// write 带熔断地写出 p：熔断期内只尝试一次；失败则开启熔断，成功则立即解除。
func (c *outputCounters) write(w io.Writer, p []byte, onNoSpace func()) ([]byte, error) {
	now := time.Now().UnixNano()
	retries := len(writeRetryBackoff)
	if now < c.failUntil.Load() {
		retries = 0
	}
	rest, err := writeWithRetryN(w, p, onNoSpace, retries)
	if err != nil {
		c.failUntil.Store(time.Now().Add(writeBreakerWindow).UnixNano())
	} else if c.failUntil.Load() != 0 {
		c.failUntil.Store(0)
	}
	return rest, err
}

// writeRetryBackoff 是写失败后的重试间隔（共重试 len 次）。
var writeRetryBackoff = []time.Duration{time.Millisecond, 10 * time.Millisecond}

// writeWithRetry 写出 p：短写（有进展、无错误）时立即继续写剩余部分，不消耗重试次数；
// 出错时按 writeRetryBackoff 退避重试，磁盘满（ENOSPC）时先触发历史文件清理再重试。
// 返回最终未写出的部分与最后一次错误。
func writeWithRetry(w io.Writer, p []byte, onNoSpace func()) ([]byte, error) {
	return writeWithRetryN(w, p, onNoSpace, len(writeRetryBackoff))
}

// writeWithRetryN 同 writeWithRetry，最多重试 retries 次（不超过 len(writeRetryBackoff)）。
func writeWithRetryN(w io.Writer, p []byte, onNoSpace func(), retries int) ([]byte, error) {
	attempt := 0
	for {
		n, err := w.Write(p)
		if n > 0 {
			p = p[n:]
		}
		if len(p) == 0 {
			return nil, nil
		}
		if err == nil {
			if n > 0 {
				continue
			}
			err = io.ErrShortWrite // 无进展也无错误：视为错误，避免死循环
		}
		if errors.Is(err, ErrClosed) || attempt >= retries || attempt >= len(writeRetryBackoff) {
			return p, err
		}
		if errors.Is(err, syscall.ENOSPC) && onNoSpace != nil {
			onNoSpace()
		}
		time.Sleep(writeRetryBackoff[attempt])
		attempt++
	}
}

// writeFailure 处理重试后仍未写出的数据：计数、交给兜底 Writer、报告错误。
func (c *outputCounters) writeFailure(rest []byte, err error, fallback io.Writer, onErr func(error)) {
	c.writeErrors.Add(1)
	c.lost.Add(uint64(bytes.Count(rest, []byte{'\n'})))
	if fallback != nil {
		_, _ = fallback.Write(rest)
	}
	onErr(err)
}

// output 是 Core 内部的输出端。
type output interface {
	write(p []byte, lv Level)
	flush() error
	close() error
	stats() OutputStats
}

type syncer interface{ Sync() error }

func syncWriter(w io.Writer) error {
	if s, ok := w.(syncer); ok {
		return s.Sync()
	}
	return nil
}

// ---------------------------------------------------------------------------
// 同步输出：每条日志直接写底层 Writer（适合 stdout、测试）
// ---------------------------------------------------------------------------

type syncOutput struct {
	mu       sync.Mutex
	closed   bool
	name     string
	w        io.Writer
	owned    bool // 由 Core 创建，Close 时一并关闭
	fsync    FsyncPolicy
	onErr    func(error)
	fallback io.Writer
	c        outputCounters
	rot      *RotatingFile
}

func (o *syncOutput) write(p []byte, _ Level) {
	o.mu.Lock()
	if o.closed {
		o.mu.Unlock()
		o.c.dropped.Add(1)
		return
	}
	rest, err := o.c.write(o.w, p, o.noSpace)
	if err == nil && o.fsync == FsyncAlways {
		if serr := syncWriter(o.w); serr != nil {
			o.onErr(serr)
		}
	}
	o.mu.Unlock()
	o.c.lines.Add(1)
	o.c.bytes.Add(uint64(len(p)))
	o.c.flushes.Add(1)
	if err != nil {
		o.c.writeFailure(rest, err, o.fallback, o.onErr)
	}
}

func (o *syncOutput) noSpace() {
	if o.rot != nil {
		o.rot.kickMill()
	}
}

func (o *syncOutput) flush() error {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.fsync == FsyncNone {
		return nil
	}
	return syncWriter(o.w)
}

func (o *syncOutput) close() error {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.closed {
		return nil
	}
	o.closed = true
	if c, ok := o.w.(io.Closer); ok && o.owned {
		return c.Close()
	}
	return syncWriter(o.w)
}

func (o *syncOutput) stats() OutputStats { return o.c.snapshot(o.name, o.rot) }

func (c *outputCounters) snapshot(name string, rot *RotatingFile) OutputStats {
	s := OutputStats{
		Name: name, Lines: c.lines.Load(), Bytes: c.bytes.Load(), Dropped: c.dropped.Load(),
		WriteErrors: c.writeErrors.Load(), Flushes: c.flushes.Load(), Lost: c.lost.Load(),
		Recovered: c.recovered.Load(),
	}
	if rot != nil {
		s.Rotations = rot.rotations.Load()
	}
	return s
}

// ---------------------------------------------------------------------------
// 异步输出：无锁预留 + 双缓冲段
//
// 业务协程（热路径，无锁）：
//   1. 原子地在活跃段上预留 len(p) 字节（reserved.Add）；
//   2. 把日志拷贝到预留区间；
//   3. 原子地登记完成（settled.Add）。
// 同一协程的日志按预留顺序落位，顺序不变；只有段写满时才进入带锁的慢路径。
//
// 后台协程（定时 / 半满 / 显式 flush）：
//   1. 把备用段重置后设为活跃段；
//   2. 给旧段"封口"：reserved 加上 sealMark，此后在旧段上的预留都会失败并转到新段；
//   3. 等封口前的预留全部登记完成（settled == 封口前 reserved），整段一次写出。
// ---------------------------------------------------------------------------

const sealMark = int64(1) << 40

type segment struct {
	buf       []byte
	reserved  atomic.Int64
	_         [56]byte // 隔开缓存行，减少 reserved 与 settled 之间的伪共享
	settled   atomic.Int64
	firstFail atomic.Int64 // 首个越界预留的起始偏移，-1 表示没有

	// 崩溃安全模式下，buf 位于 mmap 文件中，state/gen 指向文件头里该段的状态与代号。
	crash *crashBuffer
	idx   int
}

func newSegment(limit int) *segment {
	s := &segment{buf: make([]byte, limit)}
	s.reset()
	return s
}

// reset 把段重置为可用状态（用于首次启用；交换时使用 prepare + open 两步）。
func (s *segment) reset() {
	s.prepare()
	s.open()
}

// prepare 在段仍处于封口状态时清理计数（崩溃安全模式下还会清零数据区并标记为活跃段）。
// 封口期间任何写入方的预留都会失败，因此这里的清理不会与写入并发。
func (s *segment) prepare() {
	if s.crash != nil {
		clear(s.buf)
		s.crash.activate(s.idx)
	}
	s.settled.Store(0)
	s.firstFail.Store(-1)
}

// open 解除封口（reserved 清零），此后的预留才有效。
// 必须在段发布为活跃段之后调用：若先解封再发布，持有该段旧指针的写入方可能在发布前写入成功，
// 而它的下一条日志读到的活跃段仍是即将刷出的旧段，导致同一协程的日志先后颠倒。
//
// 用 CAS 只做"封口 → 0"的转换，绝不抹掉合法预留：若段意外处于未封口状态（例如初始备用段漏封），
// 直接 Store(0) 会把发布后已发生的合法预留清零，之后的写入覆盖已写数据，且登记数永远大于预留数，
// 刷盘方会永久等待。
func (s *segment) open() {
	for {
		v := s.reserved.Load()
		if v < sealMark || s.reserved.CompareAndSwap(v, 0) {
			return
		}
	}
}

// seal 把从未发布过的段置为封口状态（用作初始备用段）。
func (s *segment) seal() { s.reserved.Store(sealMark) }

// release 在段数据已写出后调用：崩溃安全模式下标记为空闲，重启时不再补写。
func (s *segment) release() {
	if s.crash != nil {
		s.crash.release(s.idx)
	}
}

type bigReq struct {
	p    []byte
	done chan struct{}
}

type asyncOutput struct {
	active atomic.Pointer[segment]
	swaps  atomic.Uint64 // 段交换次数，单调递增；写满等待以它为条件，避免段被换出又换回时的 ABA 唤醒丢失
	spare  *segment      // 仅后台协程访问
	limit  int64
	kickAt int64 // 缓冲达到该字节数时立即唤醒后台刷盘（size 模式即 FlushSize，否则为缓冲一半）
	closed atomic.Bool

	mu      sync.Mutex // 只用于缓冲写满时的等待
	notFull *sync.Cond
	// flushMu 串行化"交换段 + 写出"。后台协程与写满时帮忙刷盘的业务协程都要先持有它；
	// spare、lastSync 只在持有 flushMu 时访问。
	flushMu sync.Mutex

	name     string
	w        io.Writer
	owned    bool
	policy   OverflowPolicy
	fsync    FsyncPolicy
	interval time.Duration
	onErr    func(error)
	fallback io.Writer
	rot      *RotatingFile
	crash    *crashBuffer

	kick     chan struct{}
	bigCh    chan bigReq
	flushReq chan chan error
	done     chan struct{}
	stopped  chan struct{}
	lastSync time.Time
	c        outputCounters
}

// asyncOptions 是异步输出的参数。
type asyncOptions struct {
	name     string
	w        io.Writer
	owned    bool
	limit    int           // 每段缓冲字节数
	kickAt   int           // 达到该字节数立即刷盘，<=0 表示 limit/2
	interval time.Duration // 定时刷盘间隔（size 模式下为最长延迟兜底）
	policy   OverflowPolicy
	fsync    FsyncPolicy
	onErr    func(error)
	fallback io.Writer
	crash    *crashBuffer // 非 nil 时两段缓冲位于 mmap 文件中
}

func newAsyncOutput(name string, w io.Writer, owned bool, limit int, interval time.Duration,
	policy OverflowPolicy, fsync FsyncPolicy, onErr func(error)) *asyncOutput {
	return newAsyncOutputOpts(asyncOptions{name: name, w: w, owned: owned, limit: limit,
		interval: interval, policy: policy, fsync: fsync, onErr: onErr})
}

func newAsyncOutputOpts(op asyncOptions) *asyncOutput {
	kickAt := op.kickAt
	if kickAt <= 0 || kickAt > op.limit {
		kickAt = op.limit / 2
	}
	o := &asyncOutput{
		limit: int64(op.limit), kickAt: int64(kickAt),
		name: op.name, w: op.w, owned: op.owned, policy: op.policy, fsync: op.fsync,
		interval: op.interval, onErr: op.onErr, fallback: op.fallback, crash: op.crash,
		kick: make(chan struct{}, 1), bigCh: make(chan bigReq), flushReq: make(chan chan error),
		done: make(chan struct{}), stopped: make(chan struct{}),
	}
	if op.crash != nil {
		a, b := op.crash.segment(0, op.limit), op.crash.segment(1, op.limit)
		a.reset()
		o.active.Store(a)
		o.spare = b
	} else {
		o.active.Store(newSegment(op.limit))
		o.spare = newSegment(op.limit)
	}
	o.spare.seal() // 不变量：备用段在发布前始终封口（见 segment.open）
	o.notFull = sync.NewCond(&o.mu)
	if rf, ok := op.w.(*RotatingFile); ok {
		o.rot = rf
	}
	go o.loop()
	return o
}

func (o *asyncOutput) wake() {
	select {
	case o.kick <- struct{}{}:
	default:
	}
}

func (o *asyncOutput) write(p []byte, lv Level) {
	n := int64(len(p))
	if n > o.limit {
		o.writeBig(p)
		return
	}
	spins := 0
	for {
		if o.closed.Load() {
			o.c.dropped.Add(1)
			return
		}
		sw := o.swaps.Load() // 先读计数再读活跃段
		s := o.active.Load()
		r := s.reserved.Add(n)
		off := r - n
		if off >= sealMark {
			// 该段处于封口状态，分两种情况：
			// 1. 持有的是旧段指针（活跃段已更换）：新段在旧段封口之前就已发布，立即重读即可；
			// 2. 当前活跃段本身仍封口：刷盘方处于"已发布、未解封"的瞬间。若刷盘方此时被系统切走，
			//    原地空转会占满 CPU 使它迟迟调度不到，因此短暂自旋后改为睡眠让出 CPU。
			// 注意不能用 runtime.Gosched：它会把协程放进全局队列，CPU 饱和时可能被饿上百毫秒。
			if o.active.Load() == s {
				if spins++; spins > 64 {
					time.Sleep(time.Microsecond)
				}
			}
			continue
		}
		if r <= o.limit { // 快路径
			copy(s.buf[off:r], p)
			s.settled.Add(n)
			if off < o.kickAt && r >= o.kickAt { // 恰好跨过刷盘阈值的那一条负责唤醒后台
				o.wake()
			}
			return
		}
		// 段已满：越界的这次预留作废，但必须登记，后台才能判断封口前的写入已全部完成。
		if off < o.limit {
			s.firstFail.Store(off)
		}
		s.settled.Add(n)
		// 生产者帮忙刷盘：后台协程可能因 CPU 饱和迟迟得不到调度，抢到刷盘权的业务协程直接交换并写出，
		// 保证写满时刷盘始终有进展；抢不到说明已有人在刷，再按溢出策略处理。
		if o.flushMu.TryLock() {
			// 关闭后后台协程已退出、缓冲可能已解除映射，不能再交换；回到循环顶部按已关闭计为丢弃。
			if !o.closed.Load() && o.swaps.Load() == sw {
				o.flushLocked(false)
			}
			o.flushMu.Unlock()
			continue
		}
		o.wake()
		if o.policy == OverflowDrop || (o.policy == OverflowDropLow && lv&(LevelFatal|LevelWarning) == 0) {
			// 丢弃前最多等待 dropWait：等待期间休眠让出 CPU，让拷贝途中被抢占的写入方完成登记，
			// 刷盘才能继续。否则 CPU 饱和时丢弃方持续空转，刷盘会被饿住，几乎所有日志都被丢弃。
			if o.waitSwap(sw, dropWait) {
				continue
			}
			o.c.dropped.Add(1)
			return
		}
		o.mu.Lock()
		for o.swaps.Load() == sw && !o.closed.Load() {
			o.notFull.Wait()
		}
		o.mu.Unlock()
	}
}

// dropWait 是丢弃策略下缓冲写满时的最长等待时间。
var dropWait = time.Millisecond

// waitSwap 以休眠退避等待段交换（交换计数变化），最多等待 d，返回是否等到。
func (o *asyncOutput) waitSwap(sw uint64, d time.Duration) bool {
	deadline := time.Now().Add(d)
	backoff := 10 * time.Microsecond
	for {
		if o.swaps.Load() != sw || o.closed.Load() {
			return true
		}
		if time.Now().After(deadline) {
			return false
		}
		time.Sleep(backoff)
		if backoff < 200*time.Microsecond {
			backoff *= 2
		}
	}
}

// writeBig 处理大于整段缓冲的单条日志：交给后台协程，先刷出之前的日志再写它，保证顺序。
func (o *asyncOutput) writeBig(p []byte) {
	req := bigReq{p: append([]byte(nil), p...), done: make(chan struct{})}
	select {
	case o.bigCh <- req:
		<-req.done
	case <-o.stopped:
		o.c.dropped.Add(1)
	}
}

// preBoundaryFlush 是在时间切割边界之前提前刷盘的余量。
// 日志在后台刷盘时才写入文件，若不提前刷，边界前最后一个刷盘周期（默认 1s）内的日志会落到下一个时间段的文件；
// 提前刷盘后，越界只剩边界前约 preBoundaryFlush 内产生的日志。
var preBoundaryFlush = 10 * time.Millisecond

func (o *asyncOutput) loop() {
	t := time.NewTicker(o.interval)
	defer t.Stop()

	var bt *time.Timer
	var btC <-chan time.Time
	var armedFor time.Time
	arm := func() { // 为下一个切割边界设置提前刷盘定时器（只在边界变化时重设）
		if o.rot == nil {
			return
		}
		next, ok := o.rot.realNextBoundary()
		if !ok || next.Equal(armedFor) {
			return
		}
		armedFor = next
		d := time.Until(next) - preBoundaryFlush
		if d < 0 {
			d = 0
		}
		if bt == nil {
			bt = time.NewTimer(d)
		} else {
			if !bt.Stop() {
				select {
				case <-bt.C:
				default:
				}
			}
			bt.Reset(d)
		}
		btC = bt.C
	}
	defer func() {
		if bt != nil {
			bt.Stop()
		}
	}()

	arm()
	for {
		select {
		case <-o.kick:
			o.flushOnce(false)
		case <-t.C:
			o.flushOnce(false)
		case <-btC:
			btC = nil
			o.flushOnce(false)
		case req := <-o.bigCh:
			o.flushMu.Lock()
			o.flushLocked(false)
			o.writeOut(req.p)
			o.flushMu.Unlock()
			close(req.done)
		case ch := <-o.flushReq:
			ch <- o.flushOnce(true)
		case <-o.done:
			o.flushOnce(true)
			o.finalFlush()
			close(o.stopped)
			return
		}
		arm()
	}
}

// swap 交换活跃段并封口旧段，返回旧段及其中的有效数据。调用方必须持有 flushMu。
func (o *asyncOutput) swap() ([]byte, *segment) {
	old := o.active.Load()
	if old.reserved.Load() == 0 {
		return nil, nil
	}
	ns := o.spare // 备用段此时处于封口状态（上次交换时封口）
	ns.prepare()
	o.active.Store(ns) // 先发布……
	ns.open()          // ……再解封（顺序原因见 segment.open）
	pre := old.reserved.Add(sealMark) - sealMark
	// 等待封口前的写入全部登记（若有写入方在拷贝途中被抢占，需要等它重新被调度）。
	o.waitSettled(old, pre)
	valid := pre
	if ff := old.firstFail.Load(); ff >= 0 {
		valid = ff
	}
	if valid > o.limit {
		valid = o.limit
	}
	o.spare = old
	o.swaps.Add(1)
	o.mu.Lock()
	o.notFull.Broadcast()
	o.mu.Unlock()
	return old.buf[:valid], old
}

func (o *asyncOutput) writeOut(batch []byte) error {
	if len(batch) == 0 {
		return nil
	}
	o.c.flushes.Add(1)
	o.c.lines.Add(uint64(bytes.Count(batch, []byte{'\n'})))
	o.c.bytes.Add(uint64(len(batch)))
	rest, err := o.c.write(o.w, batch, o.noSpace)
	if err != nil {
		o.c.writeFailure(rest, err, o.fallback, o.onErr)
	}
	return err
}

func (o *asyncOutput) noSpace() {
	if o.rot != nil {
		o.rot.kickMill()
	}
}

// finalFlush 在关闭时调用（closed 已置位）：只封口当前活跃段、不再发布新段，
// 等封口前的写入全部登记后写出。此后所有预留都会失败，写入方回到循环顶部按已关闭计为丢弃，
// 不会再有数据写进缓冲（崩溃安全模式下缓冲随后被解除映射）。
func (o *asyncOutput) finalFlush() {
	o.flushMu.Lock()
	defer o.flushMu.Unlock()
	old := o.active.Load()
	pre := old.reserved.Add(sealMark) - sealMark
	if pre >= sealMark { // 已封口（不应发生）
		return
	}
	o.waitSettled(old, pre)
	valid := pre
	if ff := old.firstFail.Load(); ff >= 0 {
		valid = ff
	}
	if valid > o.limit {
		valid = o.limit
	}
	_ = o.writeOut(old.buf[:valid])
	old.release()
	if o.fsync != FsyncNone {
		if err := syncWriter(o.w); err != nil {
			o.onErr(err)
		}
	}
	o.mu.Lock()
	o.notFull.Broadcast()
	o.mu.Unlock()
}

// waitSettled 等待封口前的写入全部登记：先短暂自旋，再指数退避睡眠
// （定时器唤醒会进入本地队列，比 Gosched 进全局队列更快被调度）。
func (o *asyncOutput) waitSettled(seg *segment, pre int64) {
	backoff := time.Microsecond
	for spins := 0; seg.settled.Load() != pre; spins++ {
		if spins < 128 {
			continue
		}
		time.Sleep(backoff)
		if backoff < time.Millisecond {
			backoff *= 2
		}
	}
}

func (o *asyncOutput) flushOnce(force bool) error {
	o.flushMu.Lock()
	defer o.flushMu.Unlock()
	return o.flushLocked(force)
}

// flushLocked 交换并写出当前段，按 fsync 策略落盘。调用方必须持有 flushMu。
func (o *asyncOutput) flushLocked(force bool) error {
	batch, seg := o.swap()
	err := o.writeOut(batch)
	if seg != nil {
		seg.release()
	}
	switch {
	case o.fsync == FsyncAlways && len(batch) > 0,
		o.fsync == FsyncInterval && time.Since(o.lastSync) >= time.Second,
		force && o.fsync != FsyncNone:
		if serr := syncWriter(o.w); serr != nil && err == nil {
			err = serr
			o.onErr(serr)
		}
		o.lastSync = time.Now()
	}
	return err
}

// flush 同步等待当前已接收的日志全部写到底层 Writer。
func (o *asyncOutput) flush() error {
	ch := make(chan error, 1)
	select {
	case o.flushReq <- ch:
		return <-ch
	case <-o.stopped:
		return nil
	}
}

func (o *asyncOutput) close() error {
	if o.closed.Swap(true) {
		<-o.stopped
		return nil
	}
	o.mu.Lock()
	o.notFull.Broadcast()
	o.mu.Unlock()
	close(o.done)
	<-o.stopped
	var err error
	if o.crash != nil {
		err = o.crash.close()
	}
	if c, ok := o.w.(io.Closer); ok && o.owned {
		if cerr := c.Close(); cerr != nil {
			err = cerr
		}
	}
	return err
}

func (o *asyncOutput) stats() OutputStats { return o.c.snapshot(o.name, o.rot) }
