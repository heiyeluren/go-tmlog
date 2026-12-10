package tmlog

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/heiyeluren/go-tmlog/trace"
)

func readFile(t testing.TB, p string) string {
	t.Helper()
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// T-FUNC-01：New + 5 个级别
func TestFunc_AllLevels(t *testing.T) {
	c, w := memCore(t, Config{DisableCaller: true})
	l := c.Logger("id")
	l.Fatal("f")
	l.Warning("w")
	l.Notice("n")
	l.Trace("t")
	l.Debug("d")
	got := w.Lines()
	want := []string{"FATAL", "WARNING", "NOTICE", "TRACE", "DEBUG"}
	if len(got) != 5 {
		t.Fatalf("lines: %q", got)
	}
	for i, p := range want {
		if !strings.HasPrefix(got[i], p+": ") {
			t.Errorf("line %d = %q", i, got[i])
		}
	}
}

// T-FUNC-02 / 03：按级别路由、同路径去重
func TestFunc_RoutingAndDedupe(t *testing.T) {
	dir := t.TempDir()
	a, b := filepath.Join(dir, "a.log"), filepath.Join(dir, "a.log.wf")
	c, err := New(Config{
		Outputs: []Output{
			{Path: a, Levels: LevelNotice}, {Path: a, Levels: LevelTrace | LevelDebug},
			{Path: b, Levels: LevelFatal | LevelWarning},
		},
		Rotate: RotateConfig{Cron: CronNone}, DisableCaller: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(c.outputs) != 2 {
		t.Fatalf("outputs = %d, want 2 (same path deduped)", len(c.outputs))
	}
	l := c.Logger("id")
	l.Notice("n1")
	l.Debug("d1")
	l.Trace("t1")
	l.Warning("w1")
	l.Fatal("f1")
	if err := c.Close(); err != nil {
		t.Fatal(err)
	}
	ca, cb := readFile(t, a), readFile(t, b)
	for _, s := range []string{"n1", "d1", "t1"} {
		if !strings.Contains(ca, s) || strings.Contains(cb, s) {
			t.Errorf("%s misrouted", s)
		}
	}
	for _, s := range []string{"w1", "f1"} {
		if !strings.Contains(cb, s) || strings.Contains(ca, s) {
			t.Errorf("%s misrouted", s)
		}
	}
	if strings.Index(ca, "n1") > strings.Index(ca, "d1") || strings.Index(ca, "d1") > strings.Index(ca, "t1") {
		t.Errorf("order broken: %q", ca)
	}
}

// T-FUNC-04：With 预编码不影响原 Logger
func TestFunc_With(t *testing.T) {
	c, w := memCore(t, Config{DisableCaller: true, Fields: []Field{String("app", "demo")}})
	base := c.Logger("id")
	child := base.With(String("uid", "7")).With(Int("n", 1))
	child.Noticew("c", String("k", "v"))
	base.Notice("b")
	lines := w.Lines()
	if !strings.HasSuffix(lines[0], "] c app=demo uid=7 n=1 k=v") {
		t.Errorf("child: %q", lines[0])
	}
	if !strings.HasSuffix(lines[1], "] b app=demo") {
		t.Errorf("base: %q", lines[1])
	}
}

// T-FUNC-05：logid 只生成一次
func TestFunc_LogIDStable(t *testing.T) {
	c, w := memCore(t, Config{DisableCaller: true})
	l := c.Logger("")
	l.Notice("a")
	l.Notice("b")
	re := regexp.MustCompile(`logid=([0-9a-f]{32})\]`)
	lines := w.Lines()
	m1, m2 := re.FindStringSubmatch(lines[0]), re.FindStringSubmatch(lines[1])
	if m1 == nil || m2 == nil || m1[1] != m2[1] {
		t.Fatalf("logid unstable: %q", lines)
	}
	lc, lw := memCore(t, Config{DisableCaller: true, LogIDStyle: "legacy"})
	lc.Logger("").Notice("x")
	if !regexp.MustCompile(`logid=\d{19,25}\]`).MatchString(lw.String()) {
		t.Errorf("legacy logid: %q", lw.String())
	}
}

type countStringer struct{ n *atomic.Int32 }

func (s countStringer) String() string { s.n.Add(1); return "x" }

// T-FUNC-06：关闭的级别不做格式化
func TestFunc_DisabledNoFormat(t *testing.T) {
	c, w := memCore(t, Config{Level: LevelFatal})
	var n atomic.Int32
	l := c.Logger("id")
	l.Noticef("%v", countStringer{&n})
	l.Noticew("x", Stringer("s", countStringer{&n}))
	if n.Load() != 0 || w.String() != "" {
		t.Fatalf("formatted %d times, out=%q", n.Load(), w.String())
	}
	l.Fatalf("%v", countStringer{&n})
	if n.Load() != 1 {
		t.Fatalf("enabled level not formatted")
	}
}

func wrapperLog(l *Logger, msg string) { l.WithCallerSkip(1).Notice(msg) }

// T-FUNC-07：调用位置正确
func TestFunc_Caller(t *testing.T) {
	c, w := memCore(t, Config{})
	l := c.Logger("id")
	_, _, line, _ := runtime.Caller(0)
	l.Notice("direct")       // line+1
	wrapperLog(l, "wrapped") // line+2
	l.Noticef("fmt %d", 1)   // line+3
	lines := w.Lines()
	for i, off := range []int{1, 2, 3} {
		want := fmt.Sprintf("logger_test.go no=%d call=github.com/heiyeluren/go-tmlog.TestFunc_Caller]", line+off)
		if !strings.Contains(lines[i], want) {
			t.Errorf("line %d: %q\nwant contains %q", i, lines[i], want)
		}
	}
}

// T-FUNC-08：关闭 caller
func TestFunc_DisableCaller(t *testing.T) {
	c, w := memCore(t, Config{DisableCaller: true})
	c.Logger("id").Notice("x")
	if strings.Contains(w.String(), "file=") {
		t.Fatal(w.String())
	}
}

// T-FUNC-09：SetLevel 与 LevelHandler
func TestFunc_LevelHandler(t *testing.T) {
	c, w := memCore(t, Config{DisableCaller: true})
	srv := httptest.NewServer(c.LevelHandler())
	defer srv.Close()

	req, _ := http.NewRequest(http.MethodPut, srv.URL+"?level=fatal|warning", nil)
	resp, err := http.DefaultClient.Do(req)
	if err != nil || resp.StatusCode != 200 {
		t.Fatal(err, resp.Status)
	}
	resp.Body.Close()
	c.Logger("id").Notice("hidden")
	c.Logger("id").Warning("shown")
	if strings.Contains(w.String(), "hidden") || !strings.Contains(w.String(), "shown") {
		t.Fatalf("level not applied: %q", w.String())
	}
	req, _ = http.NewRequest(http.MethodPut, srv.URL, strings.NewReader(`{"level":"31"}`))
	resp, _ = http.DefaultClient.Do(req)
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if c.Level() != LevelAll || !strings.Contains(string(body), `"mask":31`) {
		t.Fatalf("json put: %s", body)
	}
	req, _ = http.NewRequest(http.MethodPut, srv.URL+"?level=bogus", nil)
	resp, _ = http.DefaultClient.Do(req)
	resp.Body.Close()
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("bad level status %d", resp.StatusCode)
	}
}

// T-FUNC-10：stdout 无污染
func TestFunc_NoStdoutPollution(t *testing.T) {
	old := os.Stdout
	r, wr, _ := os.Pipe()
	os.Stdout = wr
	c, _ := memCore(t, Config{})
	for i := 0; i < 10; i++ {
		c.Logger("id").Notice("x")
	}
	c.Close()
	wr.Close()
	os.Stdout = old
	out, _ := io.ReadAll(r)
	if len(out) != 0 {
		t.Fatalf("stdout polluted: %q", out)
	}
}

// T-FUNC-11：打开失败返回错误
func TestFunc_OpenErrorReturned(t *testing.T) {
	if os.Getuid() == 0 {
		t.Skip("root ignores permissions")
	}
	dir := t.TempDir()
	ro := filepath.Join(dir, "ro")
	os.Mkdir(ro, 0o555)
	_, err := New(Config{Outputs: []Output{{Path: filepath.Join(ro, "sub", "a.log")}}})
	if err == nil {
		t.Fatal("expected error for unwritable dir")
	}
}

type failWriter struct{}

func (failWriter) Write([]byte) (int, error) { return 0, errors.New("disk full") }

// T-FUNC-12：运行期写失败走 ErrorHandler
func TestFunc_WriteErrorHandler(t *testing.T) {
	var got atomic.Value
	c, err := New(Config{Outputs: []Output{{Writer: failWriter{}}}, ErrorHandler: func(e error) { got.Store(e) }})
	if err != nil {
		t.Fatal(err)
	}
	c.Logger("id").Notice("x")
	c.Close()
	if e, _ := got.Load().(error); e == nil || !strings.Contains(e.Error(), "disk full") {
		t.Fatalf("handler got %v", got.Load())
	}
	if s := c.Stats()[0]; s.WriteErrors != 1 {
		t.Fatalf("stats %+v", s)
	}
}

// T-FUNC-13：未初始化不 panic
func TestFunc_UseBeforeInit(t *testing.T) {
	l := &Logger{Logid: "x"} // v1 允许直接构造
	l.Debug("before init")   // 走回退 Core（stderr），不 panic
	NewLogger("").Trace("ok")
}

// T-FUNC-14 / 15：v1 兼容，重复启动
func TestFunc_V1Compat(t *testing.T) {
	dir := t.TempDir()
	conf := map[string]string{
		"log_notice_file_path":  dir + "/log/heiyeluren.log",
		"log_debug_file_path":   dir + "/log/heiyeluren.log",
		"log_trace_file_path":   dir + "/log/heiyeluren.log",
		"log_fatal_file_path":   dir + "/log/heiyeluren.log.wf",
		"log_warning_file_path": dir + "/log/heiyeluren.log.wf",
		"log_cron_time":         "day",
		"log_chan_buff_size":    "16",
		"log_flush_timer":       "0",
		"log_debug_open":        "0",
		"log_level":             "31",
	}
	startMu.Lock()
	started = nil
	startMu.Unlock()
	if err := Log_Start(conf); err != nil {
		t.Fatal(err)
	}
	defer func() {
		Log_Close()
		startMu.Lock()
		started = nil
		startMu.Unlock()
		defaultCore.Store(nil)
	}()
	if err := Log_Start(conf); !errors.Is(err, ErrAlreadyStarted) {
		t.Fatalf("second start: %v", err)
	}
	Log_Run(conf) // 不 panic、不重复启动

	var wg sync.WaitGroup
	for g := 0; g < 8; g++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			l := NewLogger("")
			for i := 0; i < 200; i++ { // 远超 v1 的 chan 16，v1 会挂死
				l.Notice("[msg='notice']")
				l.Warning("[msg='warning']")
			}
		}()
	}
	wg.Wait()
	if err := Log_Close(); err != nil {
		t.Fatal(err)
	}
	day := time.Now().Format("20060102")
	notice := readFile(t, dir+"/log/heiyeluren.log."+day)
	wf := readFile(t, dir+"/log/heiyeluren.log.wf."+day)
	if n := strings.Count(notice, "\n"); n != 1600 {
		t.Errorf("notice lines = %d", n)
	}
	if n := strings.Count(wf, "\n"); n != 1600 {
		t.Errorf("wf lines = %d", n)
	}
	re := regexp.MustCompile(`^NOTICE: \d{4}-\d\d-\d\d \d\d:\d\d:\d\d \[logid=[0-9a-f]{32} file=\S+ no=\d+ call=\S+\] \[msg='notice'\]$`)
	if first := strings.SplitN(notice, "\n", 2)[0]; !re.MatchString(first) {
		t.Errorf("v1 line format: %q", first)
	}
}

// T-FUNC-16：并发写入行数精确、无半行
func TestFunc_ConcurrentIntegrity(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "c.log")
	c, err := New(Config{Outputs: []Output{{Path: p}}, Rotate: RotateConfig{Cron: CronNone},
		BufferSize: 8 << 10, FlushInterval: 5 * time.Millisecond, DisableCaller: true})
	if err != nil {
		t.Fatal(err)
	}
	const G, N = 64, 1000
	var wg sync.WaitGroup
	for g := 0; g < G; g++ {
		wg.Add(1)
		go func(g int) {
			defer wg.Done()
			l := c.Logger(fmt.Sprintf("g%d", g))
			for i := 0; i < N; i++ {
				l.Noticew("payload", Int("i", i))
			}
		}(g)
	}
	wg.Wait()
	c.Close()
	data := readFile(t, p)
	lines := strings.Split(strings.TrimSuffix(data, "\n"), "\n")
	if len(lines) != G*N {
		t.Fatalf("lines = %d, want %d", len(lines), G*N)
	}
	last := map[string]int{}
	re := regexp.MustCompile(`^NOTICE: \S+ \S+ \[logid=(g\d+)\] payload i=(\d+)$`)
	for _, ln := range lines {
		m := re.FindStringSubmatch(ln)
		if m == nil {
			t.Fatalf("broken line %q", ln)
		}
		var i int
		fmt.Sscan(m[2], &i)
		if prev, ok := last[m[1]]; ok && i != prev+1 {
			t.Fatalf("%s out of order: %d after %d", m[1], i, prev)
		}
		last[m[1]] = i
	}
}

// T-TRACE-12：Logger.WithContext / FromContext
func TestFunc_ContextTrace(t *testing.T) {
	c, w := memCore(t, Config{DisableCaller: true, Encoding: EncodingJSON})
	tc := trace.Context{TraceID: "4bf92f3577b34da6a3ce929d0e0e4736", SpanID: "00f067aa0ba902b7", RequestID: "req-1"}
	ctx := trace.WithContext(context.Background(), tc)
	c.Logger("").WithContext(ctx).Notice("x")
	SetDefault(c)
	defer defaultCore.Store(nil)
	FromContext(ctx).Notice("y")
	l := c.Logger("own")
	if FromContext(NewContext(ctx, l)) != l {
		t.Error("NewContext/FromContext roundtrip")
	}
	for _, ln := range w.Lines() {
		for _, s := range []string{`"trace_id":"4bf92f3577b34da6a3ce929d0e0e4736"`, `"span_id":"00f067aa0ba902b7"`, `"request_id":"req-1"`} {
			if !strings.Contains(ln, s) {
				t.Errorf("%q missing %s", ln, s)
			}
		}
	}
}

// T-CONF-01~05
func TestConf_ParseConfigMap(t *testing.T) {
	full := map[string]string{
		"log_notice_file_path": "a.log", "log_debug_file_path": "a.log", "log_trace_file_path": "a.log",
		"log_fatal_file_path": "a.log.wf", "log_warning_file_path": "a.log.wf",
		"log_cron_time": "ten", "log_chan_buff_size": "1024000", "log_flush_timer": "500",
		"log_level": "fatal|warning|notice", "log_rotate_mode": "rename", "log_max_size_mb": "100",
		"log_max_backups": "3", "log_max_age_days": "7", "log_compress": "1", "log_encoding": "json",
		"log_overflow": "drop_low", "log_fsync": "interval", "log_add_caller": "0", "unrelated_key": "x",
	}
	cfg, err := ParseConfigMap(full)
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.Outputs) != 2 || cfg.Outputs[0].Levels != LevelNotice|LevelTrace|LevelDebug &&
		cfg.Outputs[0].Levels != LevelFatal|LevelWarning {
		t.Errorf("outputs %+v", cfg.Outputs)
	}
	if cfg.Rotate.Cron != CronTen || cfg.Rotate.Mode != RotateRename || cfg.Rotate.MaxSizeMB != 100 ||
		cfg.Rotate.MaxBackups != 3 || cfg.Rotate.MaxAgeDays != 7 || !cfg.Rotate.Compress {
		t.Errorf("rotate %+v", cfg.Rotate)
	}
	if cfg.BufferSize != maxBufferSize || cfg.FlushInterval != 500*time.Millisecond ||
		cfg.Level != LevelFatal|LevelWarning|LevelNotice || cfg.Encoding != "json" ||
		cfg.Overflow != OverflowDropLow || cfg.Fsync != FsyncInterval || !cfg.DisableCaller {
		t.Errorf("cfg %+v", cfg)
	}

	missing := map[string]string{"log_notice_file_path": "a.log"}
	if _, err := ParseConfigMap(missing); err == nil || !strings.Contains(err.Error(), "log_fatal_file_path") {
		t.Errorf("missing: %v", err)
	}
	for k, v := range map[string]string{"log_flush_timer": "abc", "log_level": "99", "log_cron_time": "week",
		"log_compress": "maybe", "log_max_backups": "-1"} {
		bad := map[string]string{}
		for kk, vv := range full {
			bad[kk] = vv
		}
		bad[k] = v
		if _, err := ParseConfigMap(bad); err == nil || !strings.Contains(err.Error(), k) {
			t.Errorf("%s=%s: %v", k, v, err)
		}
	}
	zero := map[string]string{}
	for k, v := range full {
		zero[k] = v
	}
	zero["log_level"] = "0"
	if cfg, _ := ParseConfigMap(zero); !cfg.Disabled {
		t.Error("log_level=0 should disable")
	}
}

// 确认 Fatal 同步落盘（T-ASYNC-06 的文件版本）
func TestFunc_FatalSyncToFile(t *testing.T) {
	p := filepath.Join(t.TempDir(), "f.log")
	c, err := New(Config{Outputs: []Output{{Path: p}}, Rotate: RotateConfig{Cron: CronNone},
		FlushInterval: time.Hour, DisableCaller: true})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	l := c.Logger("id")
	l.Notice("before")
	l.Fatal("boom")
	data := readFile(t, p)
	if !strings.Contains(data, "before") || !strings.Contains(data, "boom") {
		t.Fatalf("fatal not flushed: %q", data)
	}
}

func TestFunc_DefaultStderrFallback(t *testing.T) {
	var buf bytes.Buffer
	c, err := New(Config{Outputs: []Output{{Writer: &buf, Sync: true}}, DisableCaller: true})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := New(Config{Outputs: []Output{{}}}); err == nil {
		t.Error("empty output should fail")
	}
	if _, err := New(Config{Encoding: "xml"}); err == nil {
		t.Error("bad encoding should fail")
	}
	c.Logger("id").Notice("ok")
	if !strings.Contains(buf.String(), "ok") {
		t.Fatal(buf.String())
	}
}

// 自定义 Encoder 路径（接口调用）
func TestFunc_CustomEncoder(t *testing.T) {
	enc, err := NewEncoder(EncodingJSON, TimeUnixMilli, 0)
	if err != nil {
		t.Fatal(err)
	}
	c, w := memCore(t, Config{Encoder: enc, DisableCaller: true})
	c.Logger("id").With(String("app", "x")).Noticew("m", Int("n", 1))
	want := `{"time":` + strconv.FormatInt(fixedTime.UnixMilli(), 10) + `,"level":"NOTICE","msg":"m","trace_id":"id","app":"x","n":1}` + "\n"
	if got := w.String(); got != want {
		t.Fatalf("got  %q\nwant %q", got, want)
	}
}
