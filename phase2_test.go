package tmlog

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
)

// 第二阶段功能测试：刷盘模式、崩溃安全、故障注入、v1 兼容、采样、脱敏、模块级别、指标、错误增强。

// ---------------------------------------------------------------------------
// T-FLUSH 刷盘模式
// ---------------------------------------------------------------------------

func fileCore(t *testing.T, cfg Config) (*Core, string) {
	t.Helper()
	p := filepath.Join(t.TempDir(), "f.log")
	cfg.Outputs = []Output{{Path: p}}
	cfg.Rotate.Cron = CronNone
	cfg.DisableCaller = true
	c, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Close() })
	return c, p
}

func fileHas(p, s string) bool {
	b, _ := os.ReadFile(p)
	return strings.Contains(string(b), s)
}

// T-FLUSH-01：interval 模式按间隔刷盘
func TestFlush_IntervalMode(t *testing.T) {
	c, p := fileCore(t, Config{FlushMode: FlushByInterval, FlushInterval: 50 * time.Millisecond})
	c.Logger("id").Notice("interval-line")
	if fileHas(p, "interval-line") {
		t.Fatal("should still be buffered right after logging")
	}
	waitFor(t, time.Second, func() bool { return fileHas(p, "interval-line") })
}

// T-FLUSH-02：size 模式达到阈值立即刷盘；未达阈值时由最长延迟兜底
func TestFlush_SizeMode(t *testing.T) {
	c, p := fileCore(t, Config{FlushMode: FlushBySize, FlushSize: 4 << 10, FlushInterval: time.Hour})
	l := c.Logger("id")
	l.Notice("small-line")
	time.Sleep(50 * time.Millisecond)
	if fileHas(p, "small-line") {
		t.Fatal("below threshold should stay buffered")
	}
	for i := 0; i < 100; i++ { // 约 6KB，超过 4KB 阈值
		l.Notice(strings.Repeat("x", 40))
	}
	waitFor(t, time.Second, func() bool { return fileHas(p, "small-line") })

	c2, p2 := fileCore(t, Config{FlushMode: FlushBySize, FlushInterval: 50 * time.Millisecond})
	c2.Logger("id").Notice("fallback-delay")
	waitFor(t, time.Second, func() bool { return fileHas(p2, "fallback-delay") })
}

// T-FLUSH-03：immediate 模式调用返回即在文件中
func TestFlush_ImmediateMode(t *testing.T) {
	c, p := fileCore(t, Config{FlushMode: FlushImmediate, FlushInterval: time.Hour})
	l := c.Logger("id")
	for i := 0; i < 50; i++ {
		l.Notice("imm-" + strconv.Itoa(i))
		if !fileHas(p, "imm-"+strconv.Itoa(i)) {
			t.Fatalf("line %d not written immediately", i)
		}
	}
	if _, ok := c.outputs[0].(*syncOutput); !ok {
		t.Fatal("immediate mode should use sync output")
	}
}

// T-FLUSH-04：参数解析
func TestFlush_Resolve(t *testing.T) {
	cases := []struct {
		cfg       Config
		kick, buf int
		interval  time.Duration
	}{
		{Config{}, 128 << 10, 256 << 10, time.Second},
		{Config{FlushMode: FlushBySize}, 100 << 10, 256 << 10, time.Second},
		{Config{FlushMode: FlushBySize, FlushSize: 1 << 20}, 1 << 20, 2 << 20, time.Second},
		{Config{FlushSize: 32 << 10, BufferSize: 16 << 10, FlushInterval: 200 * time.Millisecond}, 32 << 10, 64 << 10, 200 * time.Millisecond},
	}
	for i, cs := range cases {
		fo := resolveFlush(cs.cfg)
		if fo.kickAt != cs.kick || fo.bufSize != cs.buf || fo.interval != cs.interval {
			t.Errorf("case %d: %+v", i, fo)
		}
	}
	if _, err := New(Config{FlushMode: FlushMode(9)}); err == nil {
		t.Error("bad mode accepted")
	}
}

// T-FLUSH-05：v1 map 配置
func TestFlush_ConfigMap(t *testing.T) {
	base := map[string]string{"log_notice_file_path": "a", "log_debug_file_path": "a", "log_trace_file_path": "a",
		"log_fatal_file_path": "b", "log_warning_file_path": "b"}
	with := func(kv ...string) map[string]string {
		m := map[string]string{}
		for k, v := range base {
			m[k] = v
		}
		for i := 0; i < len(kv); i += 2 {
			m[kv[i]] = kv[i+1]
		}
		return m
	}
	cfg, err := ParseConfigMap(with("log_flush_mode", "size", "log_flush_size", "100KB", "log_crash_safe", "1",
		"log_caller_levels", "fatal|warning", "log_stack_levels", "fatal", "log_sample_first", "10",
		"log_sample_thereafter", "100", "log_redact_keys", "password, token", "log_redact_patterns", "phone,idcard",
		"log_fallback", "stderr", "log_compress_level", "1", "log_compress_workers", "2",
		"log_drop_page_cache", "1", "log_preallocate", "1"))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.FlushMode != FlushBySize || cfg.FlushSize != 100<<10 || !cfg.CrashSafe ||
		cfg.CallerLevels != LevelFatal|LevelWarning || cfg.StackLevels != LevelFatal ||
		cfg.Sampling == nil || cfg.Sampling.First != 10 || cfg.Sampling.Thereafter != 100 ||
		cfg.Redact == nil || len(cfg.Redact.Keys) != 2 || len(cfg.Redact.Patterns) != 2 ||
		cfg.FallbackWriter != os.Stderr || cfg.Rotate.CompressLevel != 1 || cfg.Rotate.CompressWorkers != 2 ||
		!cfg.Rotate.DropPageCache || !cfg.Rotate.Preallocate {
		t.Fatalf("parsed %+v", cfg)
	}
	for _, bad := range [][]string{{"log_flush_mode", "sometimes"}, {"log_flush_size", "10XB"},
		{"log_redact_patterns", "phone,ssn"}, {"log_compress_level", "abc"}} {
		if _, err := ParseConfigMap(with(bad...)); err == nil || !strings.Contains(err.Error(), bad[0]) {
			t.Errorf("%v: %v", bad, err)
		}
	}
	for in, want := range map[string]int{"100KB": 100 << 10, "1mb": 1 << 20, "64k": 64 << 10, "4096": 4096, "1G": 1 << 30} {
		if got, err := ParseSize(in); err != nil || got != want {
			t.Errorf("ParseSize(%q) = %d, %v", in, got, err)
		}
	}
}

// ---------------------------------------------------------------------------
// T-CRASH 崩溃安全
// ---------------------------------------------------------------------------

// T-CRASH-01：FlushOnPanic 记录 panic 与栈、刷盘并继续 panic
func TestCrash_FlushOnPanic(t *testing.T) {
	c, p := fileCore(t, Config{FlushInterval: time.Hour})
	SetDefault(c)
	defer defaultCore.Store(nil)
	var repanicked any
	func() {
		defer func() { repanicked = recover() }()
		func() {
			defer FlushOnPanic()
			c.Logger("id").Notice("before-panic")
			panic("boom-value")
		}()
	}()
	if repanicked != "boom-value" {
		t.Fatalf("panic not propagated: %v", repanicked)
	}
	data, _ := os.ReadFile(p)
	s := string(data)
	if !strings.Contains(s, "before-panic") || !strings.Contains(s, "FATAL") || !strings.Contains(s, "panic=boom-value") ||
		!strings.Contains(s, "TestCrash_FlushOnPanic") {
		t.Fatalf("panic not logged with stack: %q", s)
	}
}

// T-CRASH-06：mmbuf 损坏 / 版本不符时安全忽略；NUL 间隙与半行处理
func TestCrash_RecoverParsing(t *testing.T) {
	if recoverCrashData([]byte("garbage")) != nil || recoverCrashData(make([]byte, 8192)) != nil {
		t.Fatal("corrupt buffer should be ignored")
	}
	data := []byte("a1\na2\n\x00\x00\x00b1\nb-partial\x00\x00c1\nc2\nc-partial")
	if got := string(appendCompleteLines(nil, data)); got != "a1\na2\nb1\nc1\nc2\n" {
		t.Fatalf("got %q", got)
	}
}

// ---------------------------------------------------------------------------
// T-FAULT 故障注入
// ---------------------------------------------------------------------------

// faultWriter 按规则注入故障。
type faultWriter struct {
	mu      sync.Mutex
	buf     bytes.Buffer
	short   int   // 前 short 次写入只写一半且不报错（违反 io.Writer 约定的短写）
	fail    int   // 接下来 fail 次写入返回 err
	err     error // 注入的错误
	failing atomic.Bool
	calls   int
}

func (f *faultWriter) Write(p []byte) (int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls++
	if f.failing.Load() {
		return 0, f.err
	}
	if f.fail > 0 {
		f.fail--
		return 0, f.err
	}
	if f.short > 0 && len(p) > 1 {
		f.short--
		h := len(p) / 2
		f.buf.Write(p[:h])
		return h, nil
	}
	return f.buf.Write(p)
}

func (f *faultWriter) String() string { f.mu.Lock(); defer f.mu.Unlock(); return f.buf.String() }

// T-FAULT-01：短写与瞬时错误重试后成功
func TestFault_RetrySucceeds(t *testing.T) {
	fw := &faultWriter{short: 3, fail: 1, err: errors.New("transient")}
	var errs atomic.Int32
	c, err := New(Config{Outputs: []Output{{Writer: fw}}, DisableCaller: true, ErrorHandler: func(error) { errs.Add(1) }})
	if err != nil {
		t.Fatal(err)
	}
	l := c.Logger("id")
	for i := 0; i < 20; i++ {
		l.Notice("retry-" + strconv.Itoa(i))
		c.Flush()
	}
	c.Close()
	for i := 0; i < 20; i++ {
		if !strings.Contains(fw.String(), "retry-"+strconv.Itoa(i)+"\n") {
			t.Fatalf("line %d lost: %q", i, fw.String())
		}
	}
	if s := c.Stats()[0]; s.Lost != 0 || s.WriteErrors != 0 || errs.Load() != 0 {
		t.Fatalf("retries should hide transient faults: %+v errs=%d", s, errs.Load())
	}
}

// T-FAULT-02 / 05：持续 EIO：计数、兜底 Writer 收到数据；恢复后继续写
func TestFault_PersistentErrorFallbackAndRecover(t *testing.T) {
	fw := &faultWriter{err: syscall.EIO}
	fb := &MemoryWriter{}
	var errs atomic.Int32
	c, err := New(Config{Outputs: []Output{{Writer: fw}}, DisableCaller: true, FallbackWriter: fb,
		ErrorHandler: func(error) { errs.Add(1) }})
	if err != nil {
		t.Fatal(err)
	}
	l := c.Logger("id")
	fw.failing.Store(true)
	for i := 0; i < 10; i++ {
		l.Notice("during-eio")
	}
	c.Flush()
	fw.failing.Store(false)
	l.Notice("after-recover")
	c.Close()
	s := c.Stats()[0]
	if s.WriteErrors == 0 || s.Lost != 10 || errs.Load() == 0 {
		t.Fatalf("stats %+v errs=%d", s, errs.Load())
	}
	if strings.Count(fb.String(), "during-eio") != 10 {
		t.Fatalf("fallback got %q", fb.String())
	}
	if !strings.Contains(fw.String(), "after-recover") {
		t.Fatal("did not recover")
	}
}

// T-FAULT-03：ENOSPC 触发清理回调
func TestFault_NoSpaceTriggersCleanup(t *testing.T) {
	var cleaned atomic.Int32
	fw := &faultWriter{fail: 2, err: fmt.Errorf("write: %w", syscall.ENOSPC)}
	rest, err := writeWithRetry(fw, []byte("x\n"), func() { cleaned.Add(1) })
	if err != nil || len(rest) != 0 || cleaned.Load() != 2 {
		t.Fatalf("rest=%q err=%v cleaned=%d", rest, err, cleaned.Load())
	}
}

// T-FAULT-04：慢 Writer + 小缓冲 + 并发不死锁（含同步 / 异步两种输出）
func TestFault_SlowWriterNoDeadlock(t *testing.T) {
	for _, mode := range []FlushMode{FlushByInterval, FlushImmediate} {
		w := &slowWriter{delay: 200 * time.Microsecond}
		c, _ := New(Config{Outputs: []Output{{Writer: w}}, FlushMode: mode, BufferSize: 4096, DisableCaller: true})
		var wg sync.WaitGroup
		for g := 0; g < 16; g++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				for i := 0; i < 100; i++ {
					c.Logger("id").Notice("slow")
				}
			}()
		}
		done := make(chan struct{})
		go func() { wg.Wait(); close(done) }()
		select {
		case <-done:
		case <-time.After(20 * time.Second):
			t.Fatalf("mode %v deadlocked", mode)
		}
		c.Close()
		if n := len(w.Lines()); n != 1600 {
			t.Fatalf("mode %v lines=%d", mode, n)
		}
	}
}

// ---------------------------------------------------------------------------
// T-COMPAT v1.0.0 全部导出符号的编译级核对
// ---------------------------------------------------------------------------

func TestCompat_V1Symbols(t *testing.T) {
	// 方法签名与 v1 完全一致：*Logger 满足只含 v1 方法的接口
	type v1Logger interface {
		Notice(string)
		Trace(string)
		Debug(string)
		Fatal(string)
		Warning(string)
	}
	var _ v1Logger = NewLogger("x")
	var (
		_ func(string) *Logger      = NewLogger
		_ func(map[string]string)   = Log_Run
		_ func()                    = Log_Init
		_ func(Log_Msg_T)           = Log_Write_File
		_ func() error              = Log_Open_File
		_ func() string             = Log_Get_File_Suffix
		_ func() bool               = Log_Is_Debug
		_ func(string, interface{}) = Log_Debug_Print
		_ func(string) string       = Log_Get_Os_Separator
		_ map[int]string            = G_Log_Type_Map
		_ map[string]int            = G_Conf_Item_Map
		_ map[string]int            = G_Conf_FileToType_Map
		_ *Log_T                    = G_Log_V
		_ *sync.Mutex               = G_Flush_Lock
		_ bool                      = G_Flush_Log_Flag
		_ string                    = (&Logger{}).Logid
		_ *sync.Once                = &G_Once_V
		_                           = Log_T{LogChan: make(chan Log_Msg_T), FlushLogChan: make(chan bool), LogFilePath: map[int]string{},
			LogNoticeFilePath: "", LogErrorFilePath: "", LogCronTime: "", LogChanBuffSize: 0, LogFlushTimer: 0,
			MergeLogFile: map[string]string{}, MergeLogFd: map[string]*os.File{}, RunConfigMap: map[string]string{},
			LogDebugOpen: false, LogLevel: 0}
		_ = Log_Msg_T{LogType: 1, LogData: ""}
	)
	consts := []int{LOG_TYPE_FATAL, LOG_TYPE_WARNING, LOG_TYPE_NOTICE, LOG_TYPE_TRACE, LOG_TYPE_DEBUG,
		LOG_CONF_TYPE_STR, LOG_CONF_TYPE_NUM}
	if fmt.Sprint(consts) != "[1 2 4 8 16 1 2]" {
		t.Fatal(consts)
	}
	strs := []string{LOG_TYPE_FATAL_STR, LOG_TYPE_WARNING_STR, LOG_TYPE_NOTICE_STR, LOG_TYPE_TRACE_STR, LOG_TYPE_DEBUG_STR,
		LOG_CONF_NOTICE_FILE_PATH, LOG_CONF_DEBUG_FILE_PATH, LOG_CONF_TRACE_FILE_PATH, LOG_CONF_FATAL_FILE_PATH,
		LOG_CONF_WARNING_FILE_PATH, LOG_CONF_CRON_TIME, LOG_CONF_CHAN_BUFFSIZE, LOG_CONF_FLUSH_TIMER,
		LOG_CONF_DEBUG_OPEN, LOG_CONF_LEVEL}
	if len(strs) != 15 || Log_Get_File_Suffix() == "" || Log_Open_File() != nil {
		t.Fatal("compat")
	}
	c, w := memCore(t, Config{DisableCaller: true})
	SetDefault(c)
	defer defaultCore.Store(nil)
	Log_Write_File(Log_Msg_T{LogType: LOG_TYPE_WARNING, LogData: "via-v1-write"})
	if !strings.Contains(w.String(), "WARNING: ") || !strings.Contains(w.String(), "via-v1-write") {
		t.Fatal(w.String())
	}
}

// ---------------------------------------------------------------------------
// T-SAMPLE 采样
// ---------------------------------------------------------------------------

func TestSample_Basic(t *testing.T) {
	clk := newClock(fixedTime)
	c, w := memCore(t, Config{DisableCaller: true, Clock: clk.Now,
		Sampling: &SamplingConfig{Tick: time.Second, First: 3, Thereafter: 10}})
	l := c.Logger("id")
	for i := 0; i < 33; i++ {
		l.Notice("same")
	}
	// 前 3 条 + 第 13、23、33 条
	if n := strings.Count(w.String(), "same"); n != 6 {
		t.Fatalf("sampled output %d, want 6", n)
	}
	for i := 0; i < 5; i++ {
		l.Fatal("fatal-never-sampled")
	}
	if strings.Count(w.String(), "fatal-never-sampled") != 5 {
		t.Fatal("fatal should not be sampled")
	}
	clk.Add(time.Second) // 新窗口
	l.Notice("same")
	if n := strings.Count(w.String(), "same"); n != 7 {
		t.Fatalf("window not reset: %d", n)
	}
	if got := c.Sampled()[LevelNotice]; got != 27 {
		t.Fatalf("Sampled = %d, want 27", got)
	}
	l.Notice("other-message") // 不同消息互不影响
	if !strings.Contains(w.String(), "other-message") {
		t.Fatal("different message sampled")
	}
}

// ---------------------------------------------------------------------------
// T-REDACT 脱敏
// ---------------------------------------------------------------------------

func TestRedact(t *testing.T) {
	for _, enc := range []string{EncodingText, EncodingJSON} {
		c, w := memCore(t, Config{DisableCaller: true, Encoding: enc, Redact: &RedactConfig{
			Keys:     map[string]Masker{"Password": nil, "phone": MaskPhone},
			Patterns: []RedactPattern{RedactPhone, RedactIDCard, RedactEmail},
		}})
		l := c.Logger("id").With(String("password", "p@ss"))
		l.Noticew("user 13812345678 idcard 110101199003071234 mail alice@example.com",
			String("PHONE", "13900001111"), String("note", "call 13711112222"), Int("age", 30))
		out := w.String()
		for _, bad := range []string{"p@ss", "13812345678", "110101199003071234", "alice@example.com", "13900001111", "13711112222"} {
			if strings.Contains(out, bad) {
				t.Errorf("%s: %q leaked in %q", enc, bad, out)
			}
		}
		for _, good := range []string{"******", "138****5678", "110101********1234", "a***@example.com", "139****1111", "137****2222", "30"} {
			if !strings.Contains(out, good) {
				t.Errorf("%s: missing %q in %q", enc, good, out)
			}
		}
	}
	if got := MaskMiddle(1, 1)("张三丰"); got != "张*丰" {
		t.Errorf("rune-aware mask: %q", got)
	}
	if got := MaskPhone("123"); got != "***" {
		t.Errorf("short value: %q", got)
	}
	// 未配置时不改变内容
	c, w := memCore(t, Config{DisableCaller: true})
	c.Logger("id").Notice("13812345678")
	if !strings.Contains(w.String(), "13812345678") {
		t.Fatal("redaction applied without config")
	}
}

// ---------------------------------------------------------------------------
// T-MODULE 模块级别
// ---------------------------------------------------------------------------

func TestModuleLevels(t *testing.T) {
	c, w := memCore(t, Config{DisableCaller: true, Level: LevelFatal | LevelWarning | LevelNotice})
	root := c.Logger("id")
	db := root.Named("db")
	q := db.Named("query")
	db.Debug("db-debug-1") // 沿用 Core 级别：debug 关闭
	c.SetModuleLevel("db", LevelAll)
	db.Debug("db-debug-2")
	q.Debug("query-debug") // 精确匹配：db.query 未设置，仍沿用 Core
	root.Debug("root-debug")
	c.SetModuleLevel("db.query", LevelFatal)
	q.Notice("query-notice")
	c.ResetModuleLevel("db")
	db.Debug("db-debug-3")
	out := w.String()
	for s, want := range map[string]bool{"db-debug-1": false, "db-debug-2": true, "query-debug": false,
		"root-debug": false, "query-notice": false, "db-debug-3": false} {
		if strings.Contains(out, s) != want {
			t.Errorf("%s present=%v want %v", s, !want, want)
		}
	}
	if !strings.Contains(out, "db-debug-2 logger=db") {
		t.Errorf("logger field missing: %q", out)
	}

	srv := httptest.NewServer(c.LevelHandler())
	defer srv.Close()
	req, _ := http.NewRequest(http.MethodPut, srv.URL+"?module=cache&level=debug", nil)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if c.ModuleLevels()["cache"] != LevelDebug || !strings.Contains(string(body), `"cache":"DEBUG"`) {
		t.Fatalf("http module: %s", body)
	}
	req, _ = http.NewRequest(http.MethodPut, srv.URL+"?module=cache&level=inherit", nil)
	resp, _ = http.DefaultClient.Do(req)
	resp.Body.Close()
	if _, ok := c.ModuleLevels()["cache"]; ok {
		t.Fatal("inherit not applied")
	}
}

// ---------------------------------------------------------------------------
// T-METRICS
// ---------------------------------------------------------------------------

func TestMetrics(t *testing.T) {
	c, _ := memCore(t, Config{DisableCaller: true, Sampling: &SamplingConfig{First: 1}})
	c.SetModuleLevel("db", LevelDebug)
	l := c.Logger("id")
	for i := 0; i < 5; i++ {
		l.Notice("m")
	}
	rec := httptest.NewRecorder()
	c.MetricsHandler().ServeHTTP(rec, httptest.NewRequest("GET", "/metrics", nil))
	out := rec.Body.String()
	for _, want := range []string{
		"# TYPE tmlog_lines_total counter", `tmlog_lines_total{output="writer#0"} 1`,
		`tmlog_sampled_total{level="notice"} 4`, "tmlog_level_mask 31", `tmlog_module_level_mask{module="db"} 16`,
		`tmlog_dropped_total{output="writer#0"} 0`,
	} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in\n%s", want, out)
		}
	}
	line := regexp.MustCompile(`^(# (HELP|TYPE) .+|[a-z_]+(\{[a-z]+="[^"]*"\})? \d+)$`)
	for _, ln := range strings.Split(strings.TrimSpace(out), "\n") {
		if !line.MatchString(ln) {
			t.Errorf("bad exposition line %q", ln)
		}
	}
}

// ---------------------------------------------------------------------------
// T-ERR 错误增强、调用位置按级别
// ---------------------------------------------------------------------------

type stackErr struct{ msg string }

func (e stackErr) Error() string { return e.msg }
func (e stackErr) Format(s fmt.State, verb rune) {
	if verb == 'v' && s.Flag('+') {
		io.WriteString(s, e.msg+"\nmain.handler\n\tmain.go:42")
		return
	}
	io.WriteString(s, e.msg)
}

func TestErrors_VerboseAndStack(t *testing.T) {
	c, w := memCore(t, Config{DisableCaller: true, Encoding: EncodingJSON, StackLevels: LevelFatal})
	l := c.Logger("id")
	l.Warningw("w", Err(stackErr{"boom"}), Err(errors.New("plain")))
	l.Fatal("f")
	l.Noticew("n", Stack("here"))
	lines := w.Lines()
	if !strings.Contains(lines[0], `"error":"boom","error_verbose":"boom\nmain.handler\n\tmain.go:42"`) ||
		strings.Count(lines[0], "_verbose") != 1 {
		t.Errorf("verbose: %s", lines[0])
	}
	if !strings.Contains(lines[1], `"stack":"`) || !strings.Contains(lines[1], "TestErrors_VerboseAndStack") {
		t.Errorf("StackLevels: %s", lines[1])
	}
	if !strings.Contains(lines[2], `"here":"`) || !strings.Contains(lines[2], "TestErrors_VerboseAndStack") {
		t.Errorf("Stack field: %s", lines[2])
	}
}

func TestCallerLevels(t *testing.T) {
	c, w := memCore(t, Config{CallerLevels: LevelFatal | LevelWarning})
	l := c.Logger("id")
	l.Notice("no-caller")
	l.Warning("with-caller")
	lines := w.Lines()
	if strings.Contains(lines[0], "file=") || !strings.Contains(lines[1], "phase2_test.go") {
		t.Fatalf("%q", lines)
	}
}
