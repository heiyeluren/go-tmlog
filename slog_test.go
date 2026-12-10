package tmlog

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"strings"
	"testing"
	"testing/slogtest"

	"github.com/heiyeluren/go-tmlog/trace"
)

// T-SLOG-01：官方 slogtest 一致性测试
func TestSlog_Conformance(t *testing.T) {
	var buf bytes.Buffer
	c, err := New(Config{Outputs: []Output{{Writer: &buf, Sync: true}}, Encoding: EncodingJSON, DisableCaller: true})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	results := func() []map[string]any {
		var ms []map[string]any
		for _, line := range bytes.Split(bytes.TrimSpace(buf.Bytes()), []byte("\n")) {
			if len(line) == 0 {
				continue
			}
			var m map[string]any
			if err := json.Unmarshal(line, &m); err != nil {
				t.Fatalf("invalid json %q: %v", line, err)
			}
			ms = append(ms, m)
		}
		return ms
	}
	if err := slogtest.TestHandler(c.SlogHandler(), results); err != nil {
		t.Fatal(err)
	}
}

// T-SLOG-02：级别映射
func TestSlog_LevelMapping(t *testing.T) {
	cases := map[slog.Level]Level{
		slog.LevelError + 4: LevelFatal, slog.LevelError: LevelFatal, slog.LevelWarn: LevelWarning,
		slog.LevelInfo: LevelNotice, slog.Level(-2): LevelTrace, slog.LevelDebug: LevelDebug, slog.Level(-8): LevelDebug,
	}
	for in, want := range cases {
		if got := SlogLevel(in); got != want {
			t.Errorf("SlogLevel(%v) = %v, want %v", in, got, want)
		}
	}
}

// T-SLOG-03：text 编码下分组展开为 g.k=v，并带链路与调用位置
func TestSlog_TextGroupsAndTrace(t *testing.T) {
	c, w := memCore(t, Config{})
	sl := slog.New(c.SlogHandler()).With("app", "demo").WithGroup("req")
	ctx := trace.WithContext(context.Background(), trace.Context{TraceID: "abc", SpanID: "def"})
	sl.InfoContext(ctx, "hello", "id", 7, slog.Group("user", "name", "bob"))
	got := w.String()
	for _, s := range []string{"NOTICE: ", "[logid=abc span_id=def file=", "slog_test.go", "] hello app=demo req.id=7 req.user.name=bob"} {
		if !strings.Contains(got, s) {
			t.Errorf("missing %q in %q", s, got)
		}
	}
}

func TestSlog_JSONNested(t *testing.T) {
	c, w := memCore(t, Config{Encoding: EncodingJSON, DisableCaller: true})
	sl := slog.New(c.SlogHandler()).WithGroup("a").With("x", 1).WithGroup("b")
	sl.Info("m", "y", 2, slog.Group("empty"))
	var m map[string]any
	if err := json.Unmarshal([]byte(w.String()), &m); err != nil {
		t.Fatalf("%v: %s", err, w.String())
	}
	a, _ := m["a"].(map[string]any)
	b, _ := a["b"].(map[string]any)
	if a["x"] != 1.0 || b["y"] != 2.0 {
		t.Fatalf("nested wrong: %s", w.String())
	}
	if _, ok := b["empty"]; ok {
		t.Fatal("empty group should be omitted")
	}
}
