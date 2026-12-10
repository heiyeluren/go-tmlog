package tmlog

import (
	"context"
	"log/slog"

	"github.com/heiyeluren/go-tmlog/trace"
)

// SlogLevel 把 slog 级别映射到 tmlog 级别：
//
//	>= Error → FATAL（v1 中 fatal 即错误日志，写入 .wf 文件，不退出进程）
//	>= Warn  → WARNING
//	>= Info  → NOTICE
//	>  Debug → TRACE（如 slog.Level(-2)）
//	其余     → DEBUG
func SlogLevel(l slog.Level) Level {
	switch {
	case l >= slog.LevelError:
		return LevelFatal
	case l >= slog.LevelWarn:
		return LevelWarning
	case l >= slog.LevelInfo:
		return LevelNotice
	case l > slog.LevelDebug:
		return LevelTrace
	}
	return LevelDebug
}

// SlogHandler 返回以该 Core 为后端的 slog.Handler。
// ctx 中的链路信息（trace 包）会输出为 trace_id / span_id / request_id。
func (c *Core) SlogHandler() slog.Handler {
	h := &slogHandler{core: c}
	h.pre = append([]byte(nil), c.pre...)
	return h
}

// NewSlog 返回以该 Core 为后端的 *slog.Logger。
func (c *Core) NewSlog() *slog.Logger { return slog.New(c.SlogHandler()) }

type slogHandler struct {
	core    *Core
	pre     []byte   // 预编码的属性（嵌套编码器下包含已开启的分组）
	open    int      // pre 中已开启未闭合的分组数
	pending []string // 已声明但尚未出现属性的分组（空分组按 slog 规范不输出）
	prefix  string   // 扁平编码器的 key 前缀，如 "req."
}

func (h *slogHandler) nested() bool {
	if h.core.custom != nil {
		return h.core.custom.NestedGroups()
	}
	return h.core.std.NestedGroups()
}

func (h *slogHandler) Enabled(_ context.Context, l slog.Level) bool {
	return h.core.Enabled(SlogLevel(l))
}

func (h *slogHandler) Handle(ctx context.Context, r slog.Record) error {
	lv := SlogLevel(r.Level)
	if !h.core.Enabled(lv) {
		return nil
	}
	bp := getBuf()
	buf := append((*bp)[:0], h.pre...)
	open, pending := h.open, h.pending
	r.Attrs(func(a slog.Attr) bool {
		buf, open, pending = h.appendAttr(buf, a, h.prefix, open, pending)
		return true
	})
	e := Entry{Time: r.Time, Level: lv, Msg: r.Message, Pre: buf, OpenGroups: open}
	if tc, ok := trace.FromContext(ctx); ok {
		e.TraceID, e.SpanID, e.RequestID = tc.TraceID, tc.SpanID, tc.RequestID
	}
	if h.core.callerLevels&lv != 0 && r.PC != 0 {
		e.Caller = callerForPC(r.PC)
	}
	h.core.write(lv, &e, nil, -1)
	*bp = buf
	putBuf(bp)
	return nil
}

func (h *slogHandler) clone() *slogHandler {
	nh := *h
	nh.pre = append(make([]byte, 0, len(h.pre)+64), h.pre...)
	nh.pending = append([]string(nil), h.pending...)
	return &nh
}

func (h *slogHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	if len(attrs) == 0 {
		return h
	}
	nh := h.clone()
	for _, a := range attrs {
		nh.pre, nh.open, nh.pending = nh.appendAttr(nh.pre, a, nh.prefix, nh.open, nh.pending)
	}
	return nh
}

func (h *slogHandler) WithGroup(name string) slog.Handler {
	if name == "" {
		return h
	}
	nh := h.clone()
	if nh.nested() {
		nh.pending = append(nh.pending, name)
	} else {
		nh.prefix += name + "."
	}
	return nh
}

// appendAttr 按 slog 规范编码一个属性：忽略空属性、空分组；key 为空的分组内联展开。
func (h *slogHandler) appendAttr(buf []byte, a slog.Attr, prefix string, open int, pending []string) ([]byte, int, []string) {
	a.Value = a.Value.Resolve()
	if a.Equal(slog.Attr{}) {
		return buf, open, pending
	}
	if a.Value.Kind() == slog.KindGroup {
		attrs := a.Value.Group()
		if len(attrs) == 0 {
			return buf, open, pending
		}
		if a.Key == "" {
			for _, x := range attrs {
				buf, open, pending = h.appendAttr(buf, x, prefix, open, pending)
			}
			return buf, open, pending
		}
		if !h.nested() {
			for _, x := range attrs {
				buf, open, pending = h.appendAttr(buf, x, prefix+a.Key+".", open, pending)
			}
			return buf, open, pending
		}
		inner := append(pending[:len(pending):len(pending)], a.Key)
		for _, x := range attrs {
			buf, open, inner = h.appendAttr(buf, x, prefix, open, inner)
		}
		if len(inner) == 0 { // 本分组已开启：闭合它，外层分组也已全部开启
			buf = append(buf, '}')
			return buf, open - 1, nil
		}
		return buf, open, pending
	}
	if h.nested() && len(pending) > 0 {
		for _, g := range pending {
			buf = h.beginGroup(buf, g)
			open++
		}
		pending = nil
	}
	key := a.Key
	if !h.nested() {
		key = prefix + a.Key
	}
	return h.core.appendField(buf, slogField(key, a.Value)), open, pending
}

func (h *slogHandler) beginGroup(buf []byte, key string) []byte {
	if h.core.custom != nil {
		return h.core.custom.BeginGroup(buf, key)
	}
	return h.core.std.BeginGroup(buf, key)
}

func slogField(key string, v slog.Value) Field {
	switch v.Kind() {
	case slog.KindString:
		return String(key, v.String())
	case slog.KindInt64:
		return Int64(key, v.Int64())
	case slog.KindUint64:
		return Uint64(key, v.Uint64())
	case slog.KindFloat64:
		return Float64(key, v.Float64())
	case slog.KindBool:
		return Bool(key, v.Bool())
	case slog.KindDuration:
		return Duration(key, v.Duration())
	case slog.KindTime:
		return Time(key, v.Time())
	}
	if err, ok := v.Any().(error); ok {
		return Field{Key: key, Type: ErrorType, Iface: err}
	}
	return Any(key, v.Any())
}
