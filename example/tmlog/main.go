// tmlog v1 兼容用法 + v2 新用法示例。
//
// 运行：go run ./example/tmlog
package main

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"time"

	tmlog "github.com/heiyeluren/go-tmlog"
	"github.com/heiyeluren/go-tmlog/trace"
)

func main() {
	// ---------------- v1 用法：代码不用改 ----------------
	logConf := map[string]string{
		"log_notice_file_path":  "log/heiyeluren.log",
		"log_debug_file_path":   "log/heiyeluren.log",
		"log_trace_file_path":   "log/heiyeluren.log",
		"log_fatal_file_path":   "log/heiyeluren.log.wf",
		"log_warning_file_path": "log/heiyeluren.log.wf",
		"log_cron_time":         "day",
		"log_chan_buff_size":    "1024",
		"log_flush_timer":       "1000",
		"log_debug_open":        "0",
		"log_level":             "31",
		// v2 新增（可选）
		"log_max_backups": "7",
		"log_compress":    "1",
	}
	// v2 推荐 Log_Start 拿到错误；Log_Run 仍可用。
	if err := tmlog.Log_Start(logConf); err != nil {
		panic(err)
	}
	defer tmlog.Log_Close() // 退出前刷盘

	l1 := tmlog.NewLogger("") // 自动生成一次 logid，后续每行一致
	l1.Notice("[logger=l1 msg='The notice message is test']")
	l1.Warning("[logger=l1 msg='The warning message is test']")

	// ---------------- v2 用法：强类型字段 ----------------
	l2 := tmlog.NewLogger("123456789").With(tmlog.String("app", "demo"))
	l2.Noticew("request done",
		tmlog.String("uri", "/api/user"),
		tmlog.Int("errno", 0),
		tmlog.Duration("cost", 12*time.Millisecond))
	l2.Fatalw("db failed", tmlog.Err(errors.New("connection refused"))) // 返回时已落盘

	// ---------------- 链路追踪：HTTP 中间件 ----------------
	h := trace.Middleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		log := tmlog.FromContext(r.Context()) // 自动带 trace_id / span_id
		log.Noticew("handle request", tmlog.String("path", r.URL.Path))

		// 调用下游时透传
		req, _ := http.NewRequestWithContext(r.Context(), http.MethodGet, "http://downstream/", nil)
		if tc, ok := trace.FromContext(r.Context()); ok {
			trace.Inject(trace.HeaderCarrier(req.Header), tc, trace.FormatDefault)
		}
	}))
	req := httptest.NewRequest(http.MethodGet, "/api/order", nil)
	req.Header.Set("traceparent", "00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01")
	h.ServeHTTP(httptest.NewRecorder(), req)

	// ---------------- slog ----------------
	sl := tmlog.Default().NewSlog()
	sl.InfoContext(trace.WithContext(context.Background(), trace.New()), "from slog", "user", 42)
}
