// Package tmlogtest 提供在单元测试中断言日志内容的工具（类似 zap 的 observer）。
//
//	core, obs := tmlogtest.New(tmlog.Config{})
//	svc := NewService(core.Logger(""))
//	svc.Do()
//	if obs.FilterMessage("order created").Len() != 1 { t.Fatal("missing log") }
package tmlogtest

import (
	"encoding/json"
	"fmt"
	"strings"
	"sync"

	tmlog "github.com/heiyeluren/go-tmlog"
)

// Entry 是一条被记录的日志。
type Entry struct {
	Level     string // FATAL / WARNING / NOTICE / TRACE / DEBUG
	Msg       string
	TraceID   string
	SpanID    string
	RequestID string
	Caller    string
	Fields    map[string]any // 其余字段（JSON 解码结果，数字为 float64）
	Raw       string
}

// Observer 记录日志供断言，并发安全。
type Observer struct {
	mu  sync.Mutex
	buf []byte
}

// Write 实现 io.Writer。
func (o *Observer) Write(p []byte) (int, error) {
	o.mu.Lock()
	o.buf = append(o.buf, p...)
	o.mu.Unlock()
	return len(p), nil
}

// New 创建一个写入 Observer 的 Core。cfg 中的 Outputs、Encoding、Encoder、FlushMode 会被覆盖为
// 同步 JSON 输出，其余配置（级别、脱敏、采样、字段等）保持，便于连同这些功能一起测试。
func New(cfg tmlog.Config) (*tmlog.Core, *Observer) {
	o := &Observer{}
	cfg.Outputs = []tmlog.Output{{Writer: o, Sync: true}}
	cfg.Encoding, cfg.Encoder, cfg.FlushMode = tmlog.EncodingJSON, nil, tmlog.FlushImmediate
	c, err := tmlog.New(cfg)
	if err != nil {
		panic(fmt.Sprintf("tmlogtest: %v", err))
	}
	return c, o
}

// Entries 是一组日志，支持链式过滤。
type Entries []Entry

// All 返回目前记录的全部日志。
func (o *Observer) All() Entries {
	o.mu.Lock()
	data := string(o.buf)
	o.mu.Unlock()
	var out Entries
	for _, line := range strings.Split(strings.TrimSuffix(data, "\n"), "\n") {
		if line == "" {
			continue
		}
		out = append(out, parse(line))
	}
	return out
}

// Len 返回记录的条数。
func (o *Observer) Len() int { return len(o.All()) }

// Reset 清空记录。
func (o *Observer) Reset() {
	o.mu.Lock()
	o.buf = o.buf[:0]
	o.mu.Unlock()
}

// FilterMessage 按消息全文过滤。
func (o *Observer) FilterMessage(msg string) Entries { return o.All().FilterMessage(msg) }

// FilterLevel 按级别过滤（不区分大小写，如 "warning"）。
func (o *Observer) FilterLevel(level string) Entries { return o.All().FilterLevel(level) }

// FilterField 按字段过滤（值按 fmt.Sprint 比较，数字 1 与 "1" 视为相等）。
func (o *Observer) FilterField(key string, val any) Entries { return o.All().FilterField(key, val) }

// Len 返回条数。
func (es Entries) Len() int { return len(es) }

// Filter 按条件过滤。
func (es Entries) Filter(fn func(Entry) bool) Entries {
	var out Entries
	for _, e := range es {
		if fn(e) {
			out = append(out, e)
		}
	}
	return out
}

// FilterMessage 按消息全文过滤。
func (es Entries) FilterMessage(msg string) Entries {
	return es.Filter(func(e Entry) bool { return e.Msg == msg })
}

// FilterMessageContains 按消息子串过滤。
func (es Entries) FilterMessageContains(sub string) Entries {
	return es.Filter(func(e Entry) bool { return strings.Contains(e.Msg, sub) })
}

// FilterLevel 按级别过滤。
func (es Entries) FilterLevel(level string) Entries {
	return es.Filter(func(e Entry) bool { return strings.EqualFold(e.Level, level) })
}

// FilterField 按字段过滤。
func (es Entries) FilterField(key string, val any) Entries {
	want := fmt.Sprint(val)
	return es.Filter(func(e Entry) bool {
		v, ok := e.Fields[key]
		return ok && fmt.Sprint(v) == want
	})
}

func parse(line string) Entry {
	e := Entry{Raw: line, Fields: map[string]any{}}
	var m map[string]any
	if json.Unmarshal([]byte(line), &m) != nil {
		e.Msg = line
		return e
	}
	str := func(k string) string {
		s, _ := m[k].(string)
		delete(m, k)
		return s
	}
	e.Level, e.Msg, e.TraceID = str("level"), str("msg"), str("trace_id")
	e.SpanID, e.RequestID, e.Caller = str("span_id"), str("request_id"), str("caller")
	delete(m, "time")
	delete(m, "func")
	e.Fields = m
	return e
}
