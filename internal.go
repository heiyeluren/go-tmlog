package tmlog

import (
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// ---------------------------------------------------------------------------
// 缓冲池
// ---------------------------------------------------------------------------

const (
	initBufSize = 1024
	maxPoolBuf  = 64 << 10 // 超过 64KB 的缓冲不放回池中，避免池膨胀
)

var bufPool = sync.Pool{New: func() any {
	b := make([]byte, 0, initBufSize)
	return &b
}}

func getBuf() *[]byte { return bufPool.Get().(*[]byte) }

func putBuf(b *[]byte) {
	if cap(*b) > maxPoolBuf {
		return
	}
	*b = (*b)[:0]
	bufPool.Put(b)
}

// ---------------------------------------------------------------------------
// 时间格式化（按秒缓存）
// ---------------------------------------------------------------------------

// TimeFormat 选择日志时间的输出格式。
type TimeFormat int

// 时间格式。
const (
	TimeDefault      TimeFormat = iota // text 编码 → TimeV1，其他编码 → TimeRFC3339Milli
	TimeV1                             // 2006-01-02 15:04:05（v1 格式）
	TimeMilli                          // 2006-01-02 15:04:05.000
	TimeRFC3339Milli                   // 2006-01-02T15:04:05.000+08:00
	TimeUnixMilli                      // 1733650000123
)

type timeCacheEntry struct {
	sec    int64
	loc    *time.Location
	prefix []byte // 秒及以前部分
	suffix []byte // 时区部分（仅 RFC3339）
}

// timeEncoder 在同一秒内复用已格式化的前缀，只手工追加毫秒。
type timeEncoder struct {
	format TimeFormat
	cache  atomic.Pointer[timeCacheEntry]
}

func (te *timeEncoder) append(buf []byte, t time.Time) []byte {
	if te.format == TimeUnixMilli {
		return strconv.AppendInt(buf, t.UnixMilli(), 10)
	}
	sec := t.Unix()
	loc := t.Location()
	c := te.cache.Load()
	if c == nil || c.sec != sec || c.loc != loc {
		c = &timeCacheEntry{sec: sec, loc: loc}
		switch te.format {
		case TimeRFC3339Milli:
			c.prefix = t.AppendFormat(nil, "2006-01-02T15:04:05")
			c.suffix = t.AppendFormat(nil, "Z07:00")
		default:
			c.prefix = t.AppendFormat(nil, "2006-01-02 15:04:05")
		}
		te.cache.Store(c)
	}
	buf = append(buf, c.prefix...)
	if te.format == TimeMilli || te.format == TimeRFC3339Milli {
		ms := t.Nanosecond() / int(time.Millisecond)
		buf = append(buf, '.', byte('0'+ms/100), byte('0'+ms/10%10), byte('0'+ms%10))
	}
	return append(buf, c.suffix...)
}

// ---------------------------------------------------------------------------
// 调用位置（PC 缓存）
// ---------------------------------------------------------------------------

// Caller 是一条日志的调用位置。
type Caller struct {
	File     string // 末两级路径，如 "service/user.go"
	Line     int
	Function string // 完整函数名，如 "main.handle"
}

var callerCache sync.Map // pc -> *Caller

// captureCaller 返回 captureCaller 的调用方往上 skip 层的位置。
// skip=0 表示直接调用 captureCaller 的函数。
func captureCaller(skip int) *Caller {
	var pcs [1]uintptr
	if runtime.Callers(skip+2, pcs[:]) < 1 {
		return nil
	}
	return callerForPC(pcs[0])
}

// callerForPC 解析 PC 对应的位置，结果按 PC 缓存，命中后零分配。
func callerForPC(pc uintptr) *Caller {
	if pc == 0 {
		return nil
	}
	if v, ok := callerCache.Load(pc); ok {
		return v.(*Caller)
	}
	frames := runtime.CallersFrames([]uintptr{pc})
	f, _ := frames.Next()
	c := &Caller{File: shortPath(f.File), Line: f.Line, Function: f.Function}
	v, _ := callerCache.LoadOrStore(pc, c)
	return v.(*Caller)
}

// shortPath 保留路径最后两段。runtime 返回的路径在所有平台都使用 '/'。
func shortPath(p string) string {
	i := strings.LastIndexByte(p, '/')
	if i < 0 {
		return p
	}
	if j := strings.LastIndexByte(p[:i], '/'); j >= 0 {
		return p[j+1:]
	}
	return p
}
