package tmlog

import (
	"fmt"
	"math"
	"runtime"
	"strconv"
	"strings"
	"time"
)

// FieldType 是字段值的类型标记。
type FieldType uint8

// 字段类型。
const (
	skipType FieldType = iota
	StringType
	Int64Type
	Uint64Type
	Float64Type
	BoolType
	DurationType
	TimeType
	ErrorType
	StringerType
	AnyType
)

// Field 是一个强类型的 key/value。值按类型放在不同字段里，
// 常见类型（字符串、整数、浮点、布尔、时长、时间）构造与编码均不分配内存。
type Field struct {
	Key   string
	Type  FieldType
	Int   int64
	Str   string
	Iface any
}

// String 构造字符串字段。
func String(key, val string) Field { return Field{Key: key, Type: StringType, Str: val} }

// Int 构造 int 字段。
func Int(key string, val int) Field { return Field{Key: key, Type: Int64Type, Int: int64(val)} }

// Int64 构造 int64 字段。
func Int64(key string, val int64) Field { return Field{Key: key, Type: Int64Type, Int: val} }

// Uint64 构造 uint64 字段。
func Uint64(key string, val uint64) Field {
	return Field{Key: key, Type: Uint64Type, Int: int64(val)}
}

// Float64 构造 float64 字段。
func Float64(key string, val float64) Field {
	return Field{Key: key, Type: Float64Type, Int: int64(math.Float64bits(val))}
}

// Bool 构造布尔字段。
func Bool(key string, val bool) Field {
	var i int64
	if val {
		i = 1
	}
	return Field{Key: key, Type: BoolType, Int: i}
}

// Duration 构造时长字段，输出为 time.Duration.String() 形式（如 "1.5s"）。
func Duration(key string, val time.Duration) Field {
	return Field{Key: key, Type: DurationType, Int: int64(val)}
}

// Time 构造时间字段，输出 RFC3339Nano。时区指针放在 Iface 中，不产生分配。
func Time(key string, val time.Time) Field {
	if val.IsZero() {
		return Field{Key: key, Type: TimeType, Int: math.MinInt64}
	}
	return Field{Key: key, Type: TimeType, Int: val.UnixNano(), Iface: val.Location()}
}

// Err 构造 key 为 "error" 的错误字段；err 为 nil 时该字段被忽略。
func Err(err error) Field { return NamedErr("error", err) }

// NamedErr 构造指定 key 的错误字段；err 为 nil 时该字段被忽略。
func NamedErr(key string, err error) Field {
	if err == nil {
		return Field{Type: skipType}
	}
	return Field{Key: key, Type: ErrorType, Iface: err}
}

// Stringer 构造延迟求值的字段：只有日志真正输出时才调用 String()。
func Stringer(key string, val fmt.Stringer) Field {
	return Field{Key: key, Type: StringerType, Iface: val}
}

// Any 根据值的具体类型选择最合适的字段构造方式；未知类型在编码时
// 使用 fmt（text/logfmt）或 encoding/json（json）输出，走慢路径。
func Any(key string, val any) Field {
	switch v := val.(type) {
	case nil:
		return Field{Key: key, Type: AnyType}
	case string:
		return String(key, v)
	case int:
		return Int(key, v)
	case int64:
		return Int64(key, v)
	case int32:
		return Int64(key, int64(v))
	case int16:
		return Int64(key, int64(v))
	case int8:
		return Int64(key, int64(v))
	case uint:
		return Uint64(key, uint64(v))
	case uint64:
		return Uint64(key, v)
	case uint32:
		return Uint64(key, uint64(v))
	case uint16:
		return Uint64(key, uint64(v))
	case uint8:
		return Uint64(key, uint64(v))
	case float64:
		return Float64(key, v)
	case float32:
		return Float64(key, float64(v))
	case bool:
		return Bool(key, v)
	case time.Duration:
		return Duration(key, v)
	case time.Time:
		return Time(key, v)
	case error:
		return NamedErr(key, v)
	case fmt.Stringer:
		return Stringer(key, v)
	}
	return Field{Key: key, Type: AnyType, Iface: val}
}

// Stack 构造当前调用栈字段（每帧 "函数\n\t文件:行号"），会分配内存，只在需要时使用。
func Stack(key string) Field { return String(key, captureStack(1)) }

// captureStack 返回调用方往上 skip 层开始的调用栈文本（skip=0 表示 captureStack 的调用方）。
func captureStack(skip int) string {
	var pcs [64]uintptr
	n := runtime.Callers(skip+2, pcs[:])
	frames := runtime.CallersFrames(pcs[:n])
	var b strings.Builder
	for {
		f, more := frames.Next()
		if b.Len() > 0 {
			b.WriteByte('\n')
		}
		b.WriteString(f.Function)
		b.WriteString("\n\t")
		b.WriteString(f.File)
		b.WriteByte(':')
		b.WriteString(strconv.Itoa(f.Line))
		if !more {
			break
		}
	}
	return b.String()
}

// timeValue 还原 Time 字段的时间值。
func (f Field) timeValue() (time.Time, bool) {
	if f.Int == math.MinInt64 {
		return time.Time{}, false
	}
	t := time.Unix(0, f.Int)
	if loc, ok := f.Iface.(*time.Location); ok && loc != nil {
		t = t.In(loc)
	}
	return t, true
}

// safeString 调用 Stringer / error，并把 panic（常见于 nil 指针接收者）转成文本。
func safeString(f Field) (s string) {
	defer func() {
		if r := recover(); r != nil {
			s = fmt.Sprintf("<PANIC=%v>", r)
		}
	}()
	switch v := f.Iface.(type) {
	case error:
		return v.Error()
	case fmt.Stringer:
		return v.String()
	case nil:
		return "<nil>"
	}
	return fmt.Sprintf("%+v", f.Iface)
}
