package tmlog

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"
)

// ---------------------------------------------------------------------------
// 测试辅助
// ---------------------------------------------------------------------------

type fakeClock struct {
	mu sync.Mutex
	t  time.Time
}

func newClock(t time.Time) *fakeClock    { return &fakeClock{t: t} }
func (c *fakeClock) Now() time.Time      { c.mu.Lock(); defer c.mu.Unlock(); return c.t }
func (c *fakeClock) Set(t time.Time)     { c.mu.Lock(); c.t = t; c.mu.Unlock() }
func (c *fakeClock) Add(d time.Duration) { c.mu.Lock(); c.t = c.t.Add(d); c.mu.Unlock() }

var fixedTime = time.Date(2026, 12, 8, 10, 0, 0, 123_000_000, time.Local)

// memCore 创建写内存的同步 Core。
func memCore(t testing.TB, cfg Config) (*Core, *MemoryWriter) {
	t.Helper()
	w := &MemoryWriter{}
	cfg.Outputs = append(cfg.Outputs, Output{Writer: w, Sync: true})
	if cfg.Clock == nil {
		cfg.Clock = func() time.Time { return fixedTime }
	}
	c, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Close() })
	return c, w
}

// ---------------------------------------------------------------------------
// T-ENC
// ---------------------------------------------------------------------------

// T-ENC-01：text 编码与 v1 格式一致
func TestEncText_V1Format(t *testing.T) {
	c, w := memCore(t, Config{DisableCaller: true})
	c.Logger("1234").Notice("clientip=10.5.0.108 errno=0")
	want := "NOTICE: 2026-12-08 10:00:00 [logid=1234] clientip=10.5.0.108 errno=0\n"
	if got := w.String(); got != want {
		t.Fatalf("got  %q\nwant %q", got, want)
	}
}

func TestEncText_FieldsAndTrace(t *testing.T) {
	c, w := memCore(t, Config{DisableCaller: true})
	l := c.Logger("t1")
	l.spanID, l.requestID = "s1", "r1"
	l.Warningw("msg", String("k", "a b"), Int("n", 3), Bool("ok", true))
	want := `WARNING: 2026-12-08 10:00:00 [logid=t1 span_id=s1 request_id=r1] msg k="a b" n=3 ok=true` + "\n"
	if got := w.String(); got != want {
		t.Fatalf("got  %q\nwant %q", got, want)
	}
}

// T-ENC-02：logfmt 引号规则
func TestEncLogfmt_Quoting(t *testing.T) {
	c, w := memCore(t, Config{DisableCaller: true, Encoding: EncodingLogfmt})
	c.Logger("id").Noticew("hello world",
		String("plain", "abc"), String("space", "a b"), String("eq", "a=b"),
		String("quote", `a"b`), String("empty", ""), String("cn", "中文"), String("bad key", "x"))
	want := `time=2026-12-08T10:00:00.123` + fixedTime.Format("Z07:00") +
		` level=notice msg="hello world" trace_id=id plain=abc space="a b" eq="a=b" quote="a\"b" empty="" cn=中文 bad_key=x` + "\n"
	if got := w.String(); got != want {
		t.Fatalf("got  %q\nwant %q", got, want)
	}
}

// T-ENC-03：json 合法且字段类型正确
func TestEncJSON_TypesValid(t *testing.T) {
	c, w := memCore(t, Config{Encoding: EncodingJSON})
	ts := time.Date(2026, 1, 2, 3, 4, 5, 6, time.UTC)
	c.Logger("tid").Noticew("m",
		String("s", "v"), Int("i", -1), Uint64("u", math.MaxUint64), Float64("f", 1.5),
		Bool("b", true), Duration("d", 1500*time.Millisecond), Time("t", ts),
		Err(errors.New("boom")), Any("any", map[string]int{"x": 1}), Any("nil", nil))
	line := w.String()
	var m map[string]any
	if err := json.Unmarshal([]byte(line), &m); err != nil {
		t.Fatalf("invalid json %q: %v", line, err)
	}
	checks := map[string]any{
		"level": "NOTICE", "msg": "m", "trace_id": "tid", "s": "v", "i": -1.0, "f": 1.5, "b": true,
		"d": "1.5s", "t": "2026-01-02T03:04:05.000000006Z", "error": "boom",
	}
	for k, v := range checks {
		if m[k] != v {
			t.Errorf("%s = %#v, want %#v", k, m[k], v)
		}
	}
	if !strings.Contains(line, `"u":18446744073709551615`) {
		t.Errorf("uint64 not exact: %s", line)
	}
	if fmt.Sprint(m["any"]) != "map[x:1]" || m["nil"] != nil {
		t.Errorf("any/nil wrong: %v %v", m["any"], m["nil"])
	}
	if _, ok := m["caller"]; !ok {
		t.Error("caller missing")
	}
}

// T-ENC-04：控制字符被转义，一条日志只占一行
func TestEnc_NoLogInjection(t *testing.T) {
	for _, enc := range []string{EncodingText, EncodingLogfmt, EncodingJSON} {
		c, w := memCore(t, Config{Encoding: enc, DisableCaller: true})
		c.Logger("x").Noticew("a\nNOTICE: fake\r\x00b", String("k", "v\nw"))
		if n := len(w.Lines()); n != 1 {
			t.Errorf("%s: %d lines: %q", enc, n, w.String())
		}
	}
}

// T-ENC-05：非法 UTF-8 → U+FFFD
func TestEncJSON_InvalidUTF8(t *testing.T) {
	c, w := memCore(t, Config{Encoding: EncodingJSON, DisableCaller: true})
	c.Logger("x").Noticew("a\xffb", String("k", "\xc3"))
	var m map[string]string
	if err := json.Unmarshal([]byte(w.String()), &m); err != nil {
		t.Fatal(err)
	}
	if m["msg"] != "a�b" || m["k"] != "�" {
		t.Fatalf("got %q %q", m["msg"], m["k"])
	}
}

type panicStringer struct{ p *int }

func (s *panicStringer) String() string { return fmt.Sprint(*s.p) }

// T-ENC-06：特殊值
func TestEnc_SpecialValues(t *testing.T) {
	c, w := memCore(t, Config{Encoding: EncodingJSON, DisableCaller: true})
	var nilStringer *panicStringer
	c.Logger("x").Noticew("m", Float64("nan", math.NaN()), Float64("inf", math.Inf(1)),
		Err(nil), Stringer("ps", &panicStringer{}), Stringer("nilp", nilStringer))
	var m map[string]any
	if err := json.Unmarshal([]byte(w.String()), &m); err != nil {
		t.Fatalf("%v: %s", err, w.String())
	}
	if m["nan"] != "NaN" || m["inf"] != "+Inf" {
		t.Errorf("nan/inf: %v %v", m["nan"], m["inf"])
	}
	if _, ok := m["error"]; ok {
		t.Error("nil error should be skipped")
	}
	if !strings.HasPrefix(fmt.Sprint(m["ps"]), "<PANIC=") || !strings.HasPrefix(fmt.Sprint(m["nilp"]), "<PANIC=") {
		t.Errorf("panic stringer: %v %v", m["ps"], m["nilp"])
	}
}

// T-ENC-07：时间格式与秒缓存刷新
func TestEnc_TimeFormats(t *testing.T) {
	loc := time.FixedZone("X", 8*3600)
	t0 := time.Date(2026, 12, 8, 10, 0, 59, 999_000_000, loc)
	cases := []struct {
		tf   TimeFormat
		want string
	}{
		{TimeV1, "2026-12-08 10:00:59"},
		{TimeMilli, "2026-12-08 10:00:59.999"},
		{TimeRFC3339Milli, "2026-12-08T10:00:59.999+08:00"},
		{TimeUnixMilli, "1796695259999"},
	}
	for _, cs := range cases {
		te := &timeEncoder{format: cs.tf}
		if got := string(te.append(nil, t0)); got != cs.want {
			t.Errorf("%v: got %s want %s", cs.tf, got, cs.want)
		}
		// 下一秒必须刷新缓存
		next := t0.Add(2 * time.Millisecond)
		if got := string(te.append(nil, next)); got == cs.want || !strings.Contains(got, "1") {
			t.Errorf("%v: cache not refreshed: %s", cs.tf, got)
		}
	}
	te := &timeEncoder{format: TimeRFC3339Milli}
	if got := string(te.append(nil, time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC))); got != "2026-01-01T00:00:00.000Z" {
		t.Errorf("utc: %s", got)
	}
}

// T-ENC-08：超长消息截断
func TestEnc_Truncate(t *testing.T) {
	c, w := memCore(t, Config{MaxMessageBytes: 10, DisableCaller: true})
	c.Logger("x").Notice(strings.Repeat("中", 10)) // 30 字节
	got := w.String()
	if !strings.Contains(got, "中中中"+truncMark) || strings.Contains(got, "中中中中") {
		t.Fatalf("got %q", got)
	}
	if !utf8.ValidString(got) {
		t.Fatal("truncation broke utf-8")
	}
}

// T-ENC-09：Fuzz——任意输入 JSON 合法、text 单行
func FuzzEncoders(f *testing.F) {
	f.Add("msg", "key", "value")
	f.Add("a\nb", "k\"=", "\xff\x00 ")
	f.Fuzz(func(t *testing.T, msg, key, val string) {
		je, _ := newStdEncoder(EncodingJSON, TimeDefault, 0)
		te, _ := newStdEncoder(EncodingText, TimeDefault, 0)
		le, _ := newStdEncoder(EncodingLogfmt, TimeDefault, 0)
		e := &Entry{Time: fixedTime, Level: LevelNotice, Msg: msg, TraceID: val,
			Fields: []Field{String(key, val), Any(key, val)}}
		j := je.EncodeEntry(nil, e)
		if !json.Valid(j) {
			t.Fatalf("invalid json: %q", j)
		}
		for _, enc := range []*stdEncoder{te, le} {
			out := enc.EncodeEntry(nil, e)
			if strings.Count(string(out), "\n") != 1 || out[len(out)-1] != '\n' {
				t.Fatalf("not single line: %q", out)
			}
		}
	})
}

// ---------------------------------------------------------------------------
// Level
// ---------------------------------------------------------------------------

func TestParseLevel(t *testing.T) {
	cases := map[string]Level{
		"31": LevelAll, "7": LevelFatal | LevelWarning | LevelNotice, "0": LevelNone,
		"fatal|warning": LevelFatal | LevelWarning, "error,info": LevelFatal | LevelNotice,
		"all": LevelAll, ">=notice": LevelFatal | LevelWarning | LevelNotice, ">=debug": LevelAll,
		" Debug ": LevelDebug,
	}
	for in, want := range cases {
		got, err := ParseLevel(in)
		if err != nil || got != want {
			t.Errorf("ParseLevel(%q) = %v, %v; want %v", in, got, err, want)
		}
	}
	for _, bad := range []string{"", "32", "foo", "fatal|bar", "-1"} {
		if _, err := ParseLevel(bad); err == nil {
			t.Errorf("ParseLevel(%q) should fail", bad)
		}
	}
	if s := (LevelFatal | LevelNotice).String(); s != "FATAL|NOTICE" {
		t.Errorf("String() = %s", s)
	}
}
