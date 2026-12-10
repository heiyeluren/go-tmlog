package tmlog

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"time"
)

// FlushMode 是异步输出的刷盘模式。
type FlushMode int

// 刷盘模式。三种模式下，缓冲写满都会立即刷盘（不会因为模式而阻塞写入）。
const (
	// FlushByInterval 按时间刷盘（默认）：每 FlushInterval（默认 1000ms）刷一次；
	// 缓冲达到 FlushSize（默认缓冲区的一半）时提前刷。
	FlushByInterval FlushMode = iota
	// FlushBySize 按容量刷盘：缓冲达到 FlushSize（默认 100KB）时刷；
	// 流量很小时由 FlushInterval（默认 1000ms）兜底，避免日志长时间停留在内存。
	FlushBySize
	// FlushImmediate 实时刷盘：每条日志直接写入文件（一次 write 系统调用），不经过异步缓冲。
	// 进程崩溃不丢日志，但吞吐明显下降；如需防断电再配合 FsyncAlways。
	FlushImmediate
)

// String 返回模式名称。
func (m FlushMode) String() string {
	switch m {
	case FlushBySize:
		return "size"
	case FlushImmediate:
		return "immediate"
	}
	return "interval"
}

// 刷盘相关默认值与建议值（详见 docs/usage.md）。
const (
	DefaultFlushInterval = time.Second // 默认刷盘间隔
	DefaultFlushSize     = 100 << 10   // size 模式默认阈值：100KB
	defaultBufferSize    = 256 << 10   // 默认每段缓冲：256KB
	defaultMaxMsg        = 1 << 20
)

// Output 描述一个输出目标：文件路径或任意 io.Writer 二选一。
type Output struct {
	// Levels 该输出接收的级别掩码，0 表示全部。
	Levels Level
	// Path 文件路径，使用 Config.Rotate（或本项 Rotate）切割。
	Path string
	// Writer 任意 Writer（如 os.Stdout、sink.NetWriter）。Core 不会关闭外部传入的 Writer。
	Writer io.Writer
	// Sync 为 true 时该输出实时写（等同于该输出使用 FlushImmediate）。
	Sync bool
	// Rotate 覆盖 Config.Rotate。
	Rotate *RotateConfig
	// Overflow 覆盖 Config.Overflow。网络等可能变慢的输出建议设为 OverflowDrop，避免拖累业务。
	Overflow *OverflowPolicy
}

// Config 是 Core 的配置。零值可用：输出到 stderr、text 编码、全部级别。
type Config struct {
	Outputs []Output
	// Level 输出的级别掩码，0 表示 LevelAll。需要完全关闭时设置 Disabled。
	Level    Level
	Disabled bool

	Encoding        string     // text（默认）/ logfmt / json
	Encoder         Encoder    // 自定义编码器，设置后忽略 Encoding
	TimeFormat      TimeFormat // 默认随编码器
	MaxMessageBytes int        // 单条消息上限，0 表示 1MB，<0 表示不限

	DisableCaller bool  // 关闭 file/no/call 输出
	CallerLevels  Level // 输出调用位置的级别，0 表示全部级别（如只给 fatal|warning 可明显提速）
	CallerSkip    int   // 额外跳过的栈帧数，用于自行封装的日志函数
	StackLevels   Level // 这些级别自动附加 stack 字段（调用栈），0 表示不附加

	Fields []Field // 每条日志都附带的静态字段（如 app、host）

	// 刷盘
	FlushMode     FlushMode     // 默认 FlushByInterval
	FlushInterval time.Duration // interval 模式的刷盘间隔 / size 模式的最长延迟，0 表示 1000ms
	FlushSize     int           // 达到该字节数立即刷盘；size 模式默认 100KB，interval 模式默认缓冲的一半
	BufferSize    int           // 每段缓冲字节数，0 表示 256KB；会自动保证不小于 2×FlushSize
	Overflow      OverflowPolicy
	Fsync         FsyncPolicy
	AsyncFatal    bool // 默认 Fatal 返回前同步落盘；为 true 时改为异步

	// CrashSafe 为 true 时，文件输出的异步缓冲映射到 <日志>.mmbuf，进程崩溃（kill -9、panic、OOM）后
	// 下次启动自动补写未落盘的日志。仅 unix；其他平台回退为普通内存并告警。
	CrashSafe bool

	// FallbackWriter 接收重试后仍写失败的日志（如 os.Stderr），nil 表示丢弃并计数。
	FallbackWriter io.Writer

	Sampling *SamplingConfig // 采样限流，nil 表示不采样
	Redact   *RedactConfig   // 敏感信息脱敏，nil 表示不脱敏

	Rotate RotateConfig // 文件输出的默认切割配置

	// ErrorHandler 接收运行期错误（写失败、切割失败等），nil 表示写 stderr 并限频。
	// 由独立协程异步调用（不在任何内部锁内），因此可以安全地在其中再写日志；
	// 待处理错误超过 1024 条时新错误被丢弃并计入 Core.ErrorsDropped()。
	ErrorHandler func(error)
	// Debug 为 true 时库内部事件（启动配置、崩溃恢复等）也会通过 ErrorHandler 输出。
	Debug bool

	// LogIDStyle 自动生成 logid 的格式："hex"（默认，32 位 W3C TraceID）或 "legacy"（v1 的纳秒+随机数）。
	LogIDStyle string

	// Clock 测试用时间源，nil 表示 time.Now。
	Clock func() time.Time
}

// Core 是日志核心：持有编码器、输出与级别。并发安全。
type Core struct {
	level        atomic.Uint32
	std          *stdEncoder
	custom       Encoder
	red          *redactor
	pre          []byte
	routes       [numLevels][]output
	outputs      []output
	rots         []*RotatingFile
	callerLevels Level
	stackLevels  Level
	skip         int
	sync         bool // Fatal 同步落盘
	legacy       bool
	now          func() time.Time
	onErr        func(error)
	debug        bool
	sampler      *sampler
	modules      sync.Map // 模块名 → *atomic.Uint32
	errCh        chan error
	errDone      chan struct{}
	errDropped   atomic.Uint64
	stopDispatch func()
	closed       atomic.Bool
	once         sync.Once
	cerr         error
}

// New 根据配置创建 Core。所有配置错误与文件打开错误都会直接返回。
func New(cfg Config) (*Core, error) {
	c := &Core{skip: cfg.CallerSkip, sync: !cfg.AsyncFatal, stackLevels: cfg.StackLevels,
		legacy: cfg.LogIDStyle == "legacy", now: cfg.Clock, debug: cfg.Debug}
	switch cfg.LogIDStyle {
	case "", "hex", "legacy":
	default:
		return nil, errorf("unknown LogIDStyle %q (want hex or legacy)", cfg.LogIDStyle)
	}
	switch cfg.FlushMode {
	case FlushByInterval, FlushBySize, FlushImmediate:
	default:
		return nil, errorf("unknown FlushMode %d", cfg.FlushMode)
	}
	if cfg.FlushSize < 0 || cfg.BufferSize < 0 || cfg.FlushInterval < 0 {
		return nil, errorf("negative FlushSize / BufferSize / FlushInterval")
	}
	if !cfg.DisableCaller {
		c.callerLevels = cfg.CallerLevels
		if c.callerLevels == 0 {
			c.callerLevels = LevelAll
		}
	}
	if c.now == nil {
		c.now = time.Now
	}
	handler := cfg.ErrorHandler
	if handler == nil {
		handler = stderrError
	}
	c.startErrorDispatcher(handler)
	ok := false
	defer func() {
		if !ok { // New 失败：停止错误回调协程，避免泄漏
			c.stopErrorDispatcher()
		}
	}()
	lv := cfg.Level
	if lv == 0 {
		lv = LevelAll
	}
	if cfg.Disabled {
		lv = LevelNone
	}
	c.level.Store(uint32(lv))
	if cfg.Sampling != nil {
		c.sampler = newSampler(cfg.Sampling)
	}

	maxMsg := cfg.MaxMessageBytes
	if maxMsg == 0 {
		maxMsg = defaultMaxMsg
	}
	c.red = newRedactor(cfg.Redact)
	if cfg.Encoder != nil {
		c.custom = cfg.Encoder
	} else {
		enc, err := newStdEncoder(cfg.Encoding, cfg.TimeFormat, maxMsg)
		if err != nil {
			return nil, err
		}
		enc.red = c.red
		c.std = enc
	}
	for _, f := range cfg.Fields {
		c.pre = c.appendField(c.pre, f)
	}

	fo := resolveFlush(cfg)
	outs := cfg.Outputs
	if len(outs) == 0 {
		outs = []Output{{Writer: os.Stderr, Sync: true}}
	}

	byPath := map[string]output{}
	for i, o := range outs {
		if (o.Path == "") == (o.Writer == nil) {
			c.closeOutputs()
			return nil, errorf("Outputs[%d]: exactly one of Path or Writer must be set", i)
		}
		levels := o.Levels
		if levels == 0 {
			levels = LevelAll
		}
		var out output
		if o.Path != "" {
			key, _ := filepath.Abs(o.Path)
			if existing, ok := byPath[key]; ok {
				out = existing // 同一路径共享一个输出（v1 中多个级别配置同一文件的场景）
			} else {
				var err error
				if out, err = c.newFileOutput(o, cfg, fo); err != nil {
					c.closeOutputs()
					return nil, err
				}
				byPath[key] = out
				c.outputs = append(c.outputs, out)
			}
		} else {
			out = c.newOutput(fmt.Sprintf("writer#%d", i), o.Writer, false, o, cfg, fo, nil)
			c.outputs = append(c.outputs, out)
		}
		for idx := 0; idx < numLevels; idx++ {
			if levels&(1<<idx) != 0 && !containsOutput(c.routes[idx], out) {
				c.routes[idx] = append(c.routes[idx], out)
			}
		}
	}
	if c.debug {
		c.onErr(fmt.Errorf("tmlog: started, level=%s outputs=%d flush=%s/%v/%dB buffer=%dB crashSafe=%v",
			Level(c.level.Load()), len(c.outputs), cfg.FlushMode, fo.interval, fo.kickAt, fo.bufSize, cfg.CrashSafe))
	}
	ok = true
	return c, nil
}

// flushOpts 是解析后的刷盘参数。
type flushOpts struct {
	immediate bool
	interval  time.Duration
	kickAt    int
	bufSize   int
}

// resolveFlush 计算刷盘参数：缓冲不小于 2×FlushSize，保证达到阈值刷盘时另一段仍有空间继续写。
func resolveFlush(cfg Config) flushOpts {
	fo := flushOpts{immediate: cfg.FlushMode == FlushImmediate, interval: cfg.FlushInterval,
		kickAt: cfg.FlushSize, bufSize: cfg.BufferSize}
	if fo.interval <= 0 {
		fo.interval = DefaultFlushInterval
	}
	if fo.kickAt <= 0 && cfg.FlushMode == FlushBySize {
		fo.kickAt = DefaultFlushSize
	}
	if fo.bufSize <= 0 {
		fo.bufSize = defaultBufferSize
	}
	if fo.kickAt > 0 && fo.bufSize < 2*fo.kickAt {
		fo.bufSize = 2 * fo.kickAt
	}
	if fo.kickAt <= 0 {
		fo.kickAt = fo.bufSize / 2
	}
	return fo
}

func (c *Core) newFileOutput(o Output, cfg Config, fo flushOpts) (output, error) {
	rc := cfg.Rotate
	if o.Rotate != nil {
		rc = *o.Rotate
	}
	if rc.Clock == nil {
		rc.Clock = cfg.Clock
	}
	if rc.OnError == nil {
		rc.OnError = c.onErr
	}
	rf, err := NewRotatingFile(o.Path, rc)
	if err != nil {
		return nil, err
	}
	// 立即打开一次，尽早暴露权限等错误。
	if err := rf.Reopen(); err != nil {
		rf.Close()
		return nil, err
	}
	var crash *crashBuffer
	var recoveredLines uint64
	if cfg.CrashSafe && !fo.immediate && !o.Sync {
		deliver := func(b []byte) error { // 恢复的数据先写入日志并落盘，成功后才会重置缓冲
			if rest, err := writeWithRetry(rf, b, nil); err != nil {
				return fmt.Errorf("%w (%d bytes unwritten)", err, len(rest))
			}
			return rf.Sync()
		}
		cb, n, err := openCrashBuffer(o.Path+".mmbuf", fo.bufSize, deliver)
		if err != nil {
			c.onErr(fmt.Errorf("tmlog: CrashSafe disabled for %s: %w", o.Path, err))
		} else {
			crash, recoveredLines = cb, uint64(n)
			if n > 0 && c.debug {
				c.onErr(fmt.Errorf("tmlog: recovered %d lines from %s.mmbuf", n, o.Path))
			}
		}
	}
	c.rots = append(c.rots, rf)
	out := c.newOutput(o.Path, rf, true, o, cfg, fo, crash)
	if ao, ok := out.(*asyncOutput); ok {
		ao.c.recovered.Add(recoveredLines)
	}
	return out, nil
}

func (c *Core) newOutput(name string, w io.Writer, owned bool, o Output, cfg Config, fo flushOpts, crash *crashBuffer) output {
	if o.Sync || fo.immediate {
		so := &syncOutput{name: name, w: w, owned: owned, fsync: cfg.Fsync, onErr: c.onErr, fallback: cfg.FallbackWriter}
		if rf, ok := w.(*RotatingFile); ok {
			so.rot = rf
		}
		return so
	}
	policy := cfg.Overflow
	if o.Overflow != nil {
		policy = *o.Overflow
	}
	return newAsyncOutputOpts(asyncOptions{name: name, w: w, owned: owned, limit: fo.bufSize, kickAt: fo.kickAt,
		interval: fo.interval, policy: policy, fsync: cfg.Fsync, onErr: c.onErr, fallback: cfg.FallbackWriter, crash: crash})
}

func containsOutput(list []output, o output) bool {
	for _, x := range list {
		if x == o {
			return true
		}
	}
	return false
}

func (c *Core) closeOutputs() {
	for _, o := range c.outputs {
		_ = o.close()
	}
}

// Enabled 报告级别 lv 是否会被输出（Core 级别，不含模块级别）。
func (c *Core) Enabled(lv Level) bool { return Level(c.level.Load())&lv != 0 }

// Level 返回当前级别掩码。
func (c *Core) Level() Level { return Level(c.level.Load()) }

// SetLevel 运行时修改级别掩码，并发安全。
func (c *Core) SetLevel(l Level) { c.level.Store(uint32(l & LevelAll)) }

// moduleInherit 标记模块未单独设置级别，沿用 Core 级别。
const moduleInherit = uint32(1) << 31

func (c *Core) moduleLevel(name string) *atomic.Uint32 {
	if v, ok := c.modules.Load(name); ok {
		return v.(*atomic.Uint32)
	}
	a := new(atomic.Uint32)
	a.Store(moduleInherit)
	v, _ := c.modules.LoadOrStore(name, a)
	return v.(*atomic.Uint32)
}

// SetModuleLevel 设置模块（Logger.Named 的名称，精确匹配）的级别掩码，运行时生效。
func (c *Core) SetModuleLevel(name string, l Level) { c.moduleLevel(name).Store(uint32(l & LevelAll)) }

// ResetModuleLevel 取消模块的单独级别，恢复沿用 Core 级别。
func (c *Core) ResetModuleLevel(name string) { c.moduleLevel(name).Store(moduleInherit) }

// ModuleLevels 返回已单独设置级别的模块。
func (c *Core) ModuleLevels() map[string]Level {
	m := map[string]Level{}
	c.modules.Range(func(k, v any) bool {
		if x := v.(*atomic.Uint32).Load(); x&moduleInherit == 0 {
			m[k.(string)] = Level(x)
		}
		return true
	})
	return m
}

// Logger 创建一个绑定到该 Core 的 Logger。logid 为空时自动生成一次并在该 Logger 上复用。
func (c *Core) Logger(logid string) *Logger {
	if logid == "" {
		logid = c.genLogID()
	}
	return &Logger{Logid: logid, core: c}
}

// Flush 等待所有已接收的日志写到底层（并按 Fsync 策略落盘）。
func (c *Core) Flush() error {
	var errs []error
	for _, o := range c.outputs {
		if err := o.flush(); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// Reopen 重新打开所有日志文件，用于配合外部 logrotate（create 模式）或 mv；可在 SIGHUP 时调用。
func (c *Core) Reopen() error {
	var errs []error
	for _, r := range c.rots {
		if err := r.Reopen(); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// Rotate 立即切割所有日志文件。
func (c *Core) Rotate() error {
	_ = c.Flush()
	var errs []error
	for _, r := range c.rots {
		if err := r.Rotate(); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// Close 刷出所有缓冲并关闭文件，并等待已投递的错误回调执行完毕。可重复调用；关闭后的日志计入 Dropped。
func (c *Core) Close() error {
	c.once.Do(func() {
		c.closed.Store(true)
		var errs []error
		for _, o := range c.outputs {
			if err := o.close(); err != nil {
				errs = append(errs, err)
			}
		}
		c.cerr = errors.Join(errs...)
		c.stopErrorDispatcher()
	})
	return c.cerr
}

// startErrorDispatcher 启动错误回调协程。内部各处（可能持有输出、切割文件等锁）只做非阻塞投递，
// 避免用户回调中再写同一个 Core 时发生重入死锁。
func (c *Core) startErrorDispatcher(handler func(error)) {
	c.errCh = make(chan error, 1024)
	c.errDone = make(chan struct{})
	var mu sync.RWMutex // 投递持读锁、关闭持写锁：保证不会向已关闭的 channel 发送
	closing := false
	c.onErr = func(err error) {
		mu.RLock()
		defer mu.RUnlock()
		if closing {
			return
		}
		select {
		case c.errCh <- err:
		default:
			c.errDropped.Add(1)
		}
	}
	go func() {
		defer close(c.errDone)
		for err := range c.errCh {
			func() {
				defer func() { _ = recover() }() // 用户回调 panic 不影响日志库
				handler(err)
			}()
		}
	}()
	var once sync.Once
	c.stopDispatch = func() {
		once.Do(func() {
			mu.Lock()
			closing = true
			close(c.errCh)
			mu.Unlock()
			<-c.errDone
		})
	}
}

func (c *Core) stopErrorDispatcher() {
	if c.stopDispatch != nil {
		c.stopDispatch()
	}
}

// ErrorsDropped 返回因错误回调积压而未投递的错误数。
func (c *Core) ErrorsDropped() uint64 { return c.errDropped.Load() }

// Stats 返回每个输出的统计信息。
func (c *Core) Stats() []OutputStats {
	s := make([]OutputStats, 0, len(c.outputs))
	for _, o := range c.outputs {
		s = append(s, o.stats())
	}
	return s
}

// Sampled 返回各级别被采样丢弃的条数（未开启采样时全为 0）。
func (c *Core) Sampled() map[Level]uint64 {
	m := map[Level]uint64{}
	if c.sampler == nil {
		return m
	}
	for i := 0; i < numLevels; i++ {
		if n := c.sampler.sampled[i].Load(); n > 0 {
			m[Level(1)<<i] = n
		}
	}
	return m
}

func (c *Core) appendField(buf []byte, f Field) []byte {
	if c.custom != nil {
		if c.red != nil {
			f = c.red.field(f)
		}
		return c.custom.AppendField(buf, f)
	}
	return c.std.AppendField(buf, f)
}

func (c *Core) genLogID() string {
	if c.legacy {
		return legacyLogID()
	}
	return newTraceID()
}

// write 编码一条日志并分发到该级别的所有输出。
// skip 为用户代码相对 write 调用方的栈帧数；skip < 0 表示 Entry 已完整（不取调用位置、不补时间，slog 使用）。
func (c *Core) write(lv Level, e *Entry, fields []Field, skip int) {
	idx := levelIndex(lv)
	if idx < 0 {
		return
	}
	routes := c.routes[idx]
	if len(routes) == 0 {
		return
	}
	if skip >= 0 {
		if e.Time.IsZero() {
			e.Time = c.now()
		}
	}
	if c.sampler != nil && !c.sampler.allow(lv, e.Msg, e.Time) {
		return
	}
	if skip >= 0 {
		if c.callerLevels&lv != 0 && e.Caller == nil {
			e.Caller = captureCaller(skip + 1 + c.skip)
		}
		if c.stackLevels&lv != 0 {
			fields = withStack(fields, captureStack(skip+1+c.skip))
		}
	}
	bp := getBuf()
	var b []byte
	if c.custom != nil {
		b = c.encodeCustom((*bp)[:0], e, fields)
	} else {
		b = c.std.encode((*bp)[:0], e, fields)
	}
	for _, o := range routes {
		o.write(b, lv)
	}
	*bp = b
	putBuf(bp)
	if lv == LevelFatal && c.sync {
		for _, o := range routes {
			_ = o.flush()
		}
	}
}

// withStack 复制字段并追加 stack 字段（只在 StackLevels 命中时分配）。
func withStack(fields []Field, stack string) []Field {
	fs := make([]Field, len(fields), len(fields)+1)
	copy(fs, fields)
	return append(fs, String("stack", stack))
}

// encodeCustom 走自定义编码器（接口调用会让 Entry 逃逸到堆）。fields 复制一份再放入，
// 使调用方的可变参数切片不随之逃逸，内置编码器路径保持零分配。
func (c *Core) encodeCustom(buf []byte, e *Entry, fields []Field) []byte {
	ec := *e
	ec.Fields = make([]Field, len(fields))
	copy(ec.Fields, fields)
	if c.red != nil {
		for i := range ec.Fields {
			ec.Fields[i] = c.red.field(ec.Fields[i])
		}
		if len(c.red.patterns) > 0 {
			ec.Msg = c.red.text(ec.Msg)
		}
	}
	return c.custom.EncodeEntry(buf, &ec)
}

// ---------------------------------------------------------------------------
// 默认 Core 与错误处理
// ---------------------------------------------------------------------------

var (
	defaultCore  atomic.Pointer[Core]
	fallbackOnce sync.Once
	fallbackCore *Core
)

// SetDefault 设置全局默认 Core（NewLogger / 包级函数使用）。
func SetDefault(c *Core) {
	if c != nil {
		defaultCore.Store(c)
	}
}

// Default 返回全局默认 Core；尚未设置时返回一个写 stderr 的回退 Core，保证不会 panic。
func Default() *Core {
	if c := defaultCore.Load(); c != nil {
		return c
	}
	fallbackOnce.Do(func() {
		fallbackCore, _ = New(Config{})
	})
	return fallbackCore
}

func errorf(format string, args ...any) error {
	return fmt.Errorf("tmlog: "+format, args...)
}

var (
	errMu       sync.Mutex
	errLast     time.Time
	errSuppress int
)

// stderrError 是默认的错误处理：写 stderr，每秒最多 10 条，超出部分汇总计数。
func stderrError(err error) {
	errMu.Lock()
	defer errMu.Unlock()
	now := time.Now()
	if now.Sub(errLast) < 100*time.Millisecond {
		errSuppress++
		return
	}
	if errSuppress > 0 {
		fmt.Fprintf(os.Stderr, "%s tmlog: %d errors suppressed\n", now.Format(time.RFC3339), errSuppress)
		errSuppress = 0
	}
	errLast = now
	fmt.Fprintf(os.Stderr, "%s %v\n", now.Format(time.RFC3339), err)
}
