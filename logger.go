package tmlog

import (
	"context"
	"fmt"
	"math/rand/v2"
	"strconv"
	"sync/atomic"
	"time"

	"github.com/heiyeluren/go-tmlog/trace"
)

// Logger 是带请求上下文（logid、span、预编码字段）的日志句柄。并发安全，派生操作返回新对象。
//
// 零值或通过 NewLogger 创建的 Logger 会在每次打印时使用 Default()，
// 因此可以在 Log_Run 之前创建；通过 Core.Logger / With 创建的 Logger 绑定到具体 Core。
type Logger struct {
	// Logid 即链路 TraceID（v1 字段名保留）。
	Logid string

	core      *Core
	spanID    string
	requestID string
	pre       []byte
	hasPre    bool
	skip      int
	mod       *atomic.Uint32 // 模块级别（Named），nil 表示使用 Core 级别
	name      string
}

// NewLogger 创建 Logger（v1 API）。logid 为空时生成一次 32 位 hex ID 并在该 Logger 上复用。
func NewLogger(logid string) *Logger {
	if logid == "" {
		logid = Default().genLogID()
	}
	return &Logger{Logid: logid}
}

func (l *Logger) c() *Core {
	if l.core != nil {
		return l.core
	}
	return Default()
}

// Enabled 报告级别 lv 是否会被输出（考虑模块级别）。
func (l *Logger) Enabled(lv Level) bool { return l.enabled(l.c(), lv) }

// enabled 先看模块级别（Named 设置），未覆盖时用 Core 级别。
func (l *Logger) enabled(c *Core, lv Level) bool {
	if l.mod != nil {
		if v := l.mod.Load(); v&moduleInherit == 0 {
			return Level(v)&lv != 0
		}
	}
	return Level(c.level.Load())&lv != 0
}

// Fatal 打印 FATAL 级别日志（不退出进程，与 v1 一致）。默认返回前已同步落盘。签名与 v1 完全一致。
func (l *Logger) Fatal(msg string) {
	if c := l.c(); l.enabled(c, LevelFatal) {
		l.log(c, LevelFatal, msg, nil)
	}
}

// Fatalw 打印带强类型字段的 FATAL 级别日志（w 即 with）。
func (l *Logger) Fatalw(msg string, fields ...Field) {
	if c := l.c(); l.enabled(c, LevelFatal) {
		l.log(c, LevelFatal, msg, fields)
	}
}

// Warning 打印 WARNING 级别日志。签名与 v1 完全一致。
func (l *Logger) Warning(msg string) {
	if c := l.c(); l.enabled(c, LevelWarning) {
		l.log(c, LevelWarning, msg, nil)
	}
}

// Warningw 打印带强类型字段的 WARNING 级别日志（w 即 with）。
func (l *Logger) Warningw(msg string, fields ...Field) {
	if c := l.c(); l.enabled(c, LevelWarning) {
		l.log(c, LevelWarning, msg, fields)
	}
}

// Notice 打印 NOTICE 级别日志。签名与 v1 完全一致。
func (l *Logger) Notice(msg string) {
	if c := l.c(); l.enabled(c, LevelNotice) {
		l.log(c, LevelNotice, msg, nil)
	}
}

// Noticew 打印带强类型字段的 NOTICE 级别日志（w 即 with）。
func (l *Logger) Noticew(msg string, fields ...Field) {
	if c := l.c(); l.enabled(c, LevelNotice) {
		l.log(c, LevelNotice, msg, fields)
	}
}

// Trace 打印 TRACE 级别日志。签名与 v1 完全一致。
func (l *Logger) Trace(msg string) {
	if c := l.c(); l.enabled(c, LevelTrace) {
		l.log(c, LevelTrace, msg, nil)
	}
}

// Tracew 打印带强类型字段的 TRACE 级别日志（w 即 with）。
func (l *Logger) Tracew(msg string, fields ...Field) {
	if c := l.c(); l.enabled(c, LevelTrace) {
		l.log(c, LevelTrace, msg, fields)
	}
}

// Debug 打印 DEBUG 级别日志。签名与 v1 完全一致。
func (l *Logger) Debug(msg string) {
	if c := l.c(); l.enabled(c, LevelDebug) {
		l.log(c, LevelDebug, msg, nil)
	}
}

// Debugw 打印带强类型字段的 DEBUG 级别日志（w 即 with）。
func (l *Logger) Debugw(msg string, fields ...Field) {
	if c := l.c(); l.enabled(c, LevelDebug) {
		l.log(c, LevelDebug, msg, fields)
	}
}

// Log 按指定级别打印，可带字段。
func (l *Logger) Log(lv Level, msg string, fields ...Field) {
	if c := l.c(); l.enabled(c, lv) {
		l.log(c, lv, msg, fields)
	}
}

// Fatalf 格式化打印 FATAL 日志；级别关闭时不会执行格式化。
func (l *Logger) Fatalf(format string, args ...any) {
	if c := l.c(); l.enabled(c, LevelFatal) {
		l.log(c, LevelFatal, fmt.Sprintf(format, args...), nil)
	}
}

// Warningf 格式化打印 WARNING 日志。
func (l *Logger) Warningf(format string, args ...any) {
	if c := l.c(); l.enabled(c, LevelWarning) {
		l.log(c, LevelWarning, fmt.Sprintf(format, args...), nil)
	}
}

// Noticef 格式化打印 NOTICE 日志。
func (l *Logger) Noticef(format string, args ...any) {
	if c := l.c(); l.enabled(c, LevelNotice) {
		l.log(c, LevelNotice, fmt.Sprintf(format, args...), nil)
	}
}

// Tracef 格式化打印 TRACE 日志。
func (l *Logger) Tracef(format string, args ...any) {
	if c := l.c(); l.enabled(c, LevelTrace) {
		l.log(c, LevelTrace, fmt.Sprintf(format, args...), nil)
	}
}

// Debugf 格式化打印 DEBUG 日志。
func (l *Logger) Debugf(format string, args ...any) {
	if c := l.c(); l.enabled(c, LevelDebug) {
		l.log(c, LevelDebug, fmt.Sprintf(format, args...), nil)
	}
}

// log 由各级别方法直接调用，栈深固定：用户 → Notice → log → Core.write。
func (l *Logger) log(c *Core, lv Level, msg string, fields []Field) {
	e := Entry{Level: lv, Msg: msg, TraceID: l.Logid, SpanID: l.spanID, RequestID: l.requestID}
	if l.hasPre {
		e.Pre = l.pre
	} else {
		e.Pre = c.pre
	}
	c.write(lv, &e, fields, 2+l.skip)
}

// With 返回附带预编码字段的新 Logger；字段只编码一次，后续每条日志直接拷贝字节。
func (l *Logger) With(fields ...Field) *Logger {
	c := l.c()
	nl := *l
	nl.core = c
	base := c.pre
	if l.hasPre {
		base = l.pre
	}
	pre := make([]byte, len(base), len(base)+64*len(fields))
	copy(pre, base)
	for _, f := range fields {
		pre = c.appendField(pre, f)
	}
	nl.pre, nl.hasPre = pre, true
	return &nl
}

// Named 返回一个模块日志器：附带 logger=<名称> 字段，并可通过 Core.SetModuleLevel(名称, 级别)
// 单独设置级别（运行时生效，未设置时沿用 Core 级别）。嵌套调用名称以 "." 连接，如 db.query。
// 模块级别按完整名称精确匹配，不会自动继承父模块的设置。
func (l *Logger) Named(name string) *Logger {
	full := name
	if l.name != "" {
		full = l.name + "." + name
	}
	nl := l.With(String("logger", full))
	nl.name = full
	nl.mod = nl.core.moduleLevel(full)
	return nl
}

// WithLogID 返回使用指定 logid 的新 Logger。
func (l *Logger) WithLogID(logid string) *Logger {
	nl := *l
	nl.Logid = logid
	return &nl
}

// WithCallerSkip 返回额外跳过 n 层栈帧的新 Logger，用于自行封装日志函数时定位真实调用方。
func (l *Logger) WithCallerSkip(n int) *Logger {
	nl := *l
	nl.skip += n
	return &nl
}

// WithContext 返回带上 ctx 中链路信息（trace_id/span_id/request_id）的新 Logger。
// ctx 中没有链路信息时返回原 Logger。
func (l *Logger) WithContext(ctx context.Context) *Logger {
	tc, ok := trace.FromContext(ctx)
	if !ok {
		return l
	}
	nl := *l
	nl.Logid, nl.spanID, nl.requestID = tc.TraceID, tc.SpanID, tc.RequestID
	return &nl
}

// WithTrace 返回带上指定链路信息的新 Logger。
func (l *Logger) WithTrace(tc trace.Context) *Logger {
	nl := *l
	nl.Logid, nl.spanID, nl.requestID = tc.TraceID, tc.SpanID, tc.RequestID
	return &nl
}

// ---------------------------------------------------------------------------
// context 集成
// ---------------------------------------------------------------------------

type loggerCtxKey struct{}

// NewContext 把 Logger 放入 ctx。
func NewContext(ctx context.Context, l *Logger) context.Context {
	return context.WithValue(ctx, loggerCtxKey{}, l)
}

// FromContext 取出 ctx 中的 Logger；没有时基于 Default() 创建，并带上 ctx 中的链路信息。
// 链路信息也不存在时生成新的 logid。
func FromContext(ctx context.Context) *Logger {
	if ctx != nil {
		if l, ok := ctx.Value(loggerCtxKey{}).(*Logger); ok && l != nil {
			return l
		}
		if tc, ok := trace.FromContext(ctx); ok {
			return (&Logger{}).WithTrace(tc)
		}
	}
	return NewLogger("")
}

// ---------------------------------------------------------------------------
// logid 生成
// ---------------------------------------------------------------------------

func newTraceID() string { return trace.NewTraceID() }

// legacyLogID 生成 v1 风格的 logid：纳秒时间 + 5 位以内随机数（不再每次新建随机源）。
func legacyLogID() string {
	b := make([]byte, 0, 26)
	b = strconv.AppendInt(b, time.Now().UnixNano(), 10)
	b = strconv.AppendInt(b, int64(rand.IntN(100000)), 10)
	return string(b)
}
