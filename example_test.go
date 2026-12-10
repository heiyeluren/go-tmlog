package tmlog_test

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	tmlog "github.com/heiyeluren/go-tmlog"
	"github.com/heiyeluren/go-tmlog/trace"
)

// v1 写法：配置 map 启动，代码无需修改。
func Example_v1() {
	dir, _ := os.MkdirTemp("", "tmlog-example")
	defer os.RemoveAll(dir)
	p := filepath.Join(dir, "app.log")
	conf := map[string]string{
		"log_notice_file_path": p, "log_debug_file_path": p, "log_trace_file_path": p,
		"log_fatal_file_path": p + ".wf", "log_warning_file_path": p + ".wf",
		"log_cron_time": "day", "log_level": "31",
	}
	if err := tmlog.Log_Start(conf); err != nil {
		fmt.Println(err)
		return
	}
	defer tmlog.Log_Close()
	tmlog.NewLogger("").Notice("[clientip=10.5.0.108 errno=0]")
	fmt.Println("ok")
	// Output: ok
}

// 结构化字段、With 预编码、模块级别。
func ExampleLogger_Noticew() {
	c, _ := tmlog.New(tmlog.Config{
		Outputs:       []tmlog.Output{{Writer: os.Stdout, Sync: true}},
		Encoding:      tmlog.EncodingLogfmt,
		DisableCaller: true,
		Clock:         func() time.Time { return time.Date(2026, 12, 8, 10, 0, 0, 0, time.UTC) },
	})
	defer c.Close()
	l := c.Logger("4bf92f3577b34da6a3ce929d0e0e4736").Named("order").With(tmlog.String("uid", "42"))
	l.Noticew("created", tmlog.Int("id", 7), tmlog.Duration("cost", 12*time.Millisecond))
	l.Warningw("payment failed", tmlog.Err(errors.New("timeout")))
	// Output:
	// time=2026-12-08T10:00:00.000Z level=notice msg=created trace_id=4bf92f3577b34da6a3ce929d0e0e4736 logger=order uid=42 id=7 cost=12ms
	// time=2026-12-08T10:00:00.000Z level=warning msg="payment failed" trace_id=4bf92f3577b34da6a3ce929d0e0e4736 logger=order uid=42 error=timeout
}

// 刷盘模式：按容量刷盘（推荐 100KB），流量小时 1s 兜底。
func ExampleConfig_flushBySize() {
	c, err := tmlog.New(tmlog.Config{
		Outputs:   []tmlog.Output{{Path: filepath.Join(os.TempDir(), "tmlog-example-size.log")}},
		FlushMode: tmlog.FlushBySize,
		FlushSize: 100 << 10,
	})
	if err != nil {
		fmt.Println(err)
		return
	}
	defer c.Close()
	fmt.Println("buffered until 100KB or 1s")
	// Output: buffered until 100KB or 1s
}

// 脱敏：字段名 + 消息中的手机号。
func ExampleRedactConfig() {
	c, _ := tmlog.New(tmlog.Config{
		Outputs:       []tmlog.Output{{Writer: os.Stdout, Sync: true}},
		DisableCaller: true,
		Clock:         func() time.Time { return time.Date(2026, 12, 8, 10, 0, 0, 0, time.UTC) },
		Redact: &tmlog.RedactConfig{
			Keys:     map[string]tmlog.Masker{"password": nil},
			Patterns: []tmlog.RedactPattern{tmlog.RedactPhone},
		},
	})
	defer c.Close()
	c.Logger("id").Noticew("login phone=13812345678", tmlog.String("password", "p@ss"))
	// Output: NOTICE: 2026-12-08 10:00:00 [logid=id] login phone=138****5678 password=******
}

// 链路追踪：从 ctx 取带 trace_id 的 Logger。
func ExampleFromContext() {
	c, _ := tmlog.New(tmlog.Config{
		Outputs: []tmlog.Output{{Writer: os.Stdout, Sync: true}}, DisableCaller: true,
		Clock: func() time.Time { return time.Date(2026, 12, 8, 10, 0, 0, 0, time.UTC) },
	})
	defer c.Close()
	tmlog.SetDefault(c)
	ctx := trace.WithContext(context.Background(), trace.Context{TraceID: "4bf92f3577b34da6a3ce929d0e0e4736", SpanID: "00f067aa0ba902b7"})
	tmlog.FromContext(ctx).Notice("handled")
	// Output: NOTICE: 2026-12-08 10:00:00 [logid=4bf92f3577b34da6a3ce929d0e0e4736 span_id=00f067aa0ba902b7] handled
}
