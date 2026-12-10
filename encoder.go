package tmlog

import (
	"encoding/json"
	"fmt"
	"math"
	"strconv"
	"time"
	"unicode/utf8"
)

// Entry 是一条待编码的日志。
type Entry struct {
	Time      time.Time // 为零值时不输出时间
	Level     Level
	Msg       string
	TraceID   string // v1 中的 logid
	SpanID    string
	RequestID string
	Caller    *Caller

	// Pre 是已由同一 Encoder 预编码好的字段（来自 Logger.With 或 slog）。
	Pre []byte
	// Fields 是本次调用携带的字段。
	Fields []Field
	// OpenGroups 是 Pre/Fields 中尚未闭合的分组数量（仅嵌套编码器使用）。
	OpenGroups int
}

// Encoder 把 Entry 编码成一行日志。实现必须是并发安全的，且只能 append 到 buf。
type Encoder interface {
	// EncodeEntry 编码整行（包括结尾换行）。
	EncodeEntry(buf []byte, e *Entry) []byte
	// AppendField 追加一个字段，用于预编码。
	AppendField(buf []byte, f Field) []byte
	// BeginGroup 开启一个嵌套分组；扁平编码器原样返回 buf。
	BeginGroup(buf []byte, key string) []byte
	// NestedGroups 报告是否支持嵌套分组；不支持时调用方应使用 "group.key" 形式的 key。
	NestedGroups() bool
}

// 内置编码器名称。
const (
	EncodingText   = "text"   // v1 兼容格式
	EncodingLogfmt = "logfmt" // key=value
	EncodingJSON   = "json"   // 每行一个 JSON 对象
)

type encoderKind uint8

const (
	encText encoderKind = iota
	encLogfmt
	encJSON
)

// stdEncoder 是内置编码器。Core 直接持有具体类型调用，避免接口调用导致参数逃逸。
type stdEncoder struct {
	kind   encoderKind
	te     timeEncoder
	maxMsg int
	red    *redactor // 非 nil 时对字段与消息脱敏
}

// NewEncoder 创建内置编码器：encoding 取 "text" / "logfmt" / "json"。
// maxMsg 为单条消息最大字节数，<=0 表示不限制。
func NewEncoder(encoding string, tf TimeFormat, maxMsg int) (Encoder, error) {
	return newStdEncoder(encoding, tf, maxMsg)
}

func newStdEncoder(encoding string, tf TimeFormat, maxMsg int) (*stdEncoder, error) {
	e := &stdEncoder{maxMsg: maxMsg}
	switch encoding {
	case "", EncodingText:
		e.kind = encText
		if tf == TimeDefault {
			tf = TimeV1
		}
	case EncodingLogfmt:
		e.kind = encLogfmt
	case EncodingJSON:
		e.kind = encJSON
	default:
		return nil, errorf("unknown encoding %q (want text, logfmt or json)", encoding)
	}
	if tf == TimeDefault {
		tf = TimeRFC3339Milli
	}
	e.te.format = tf
	return e, nil
}

func (e *stdEncoder) NestedGroups() bool { return e.kind == encJSON }

func (e *stdEncoder) BeginGroup(buf []byte, key string) []byte {
	if e.kind != encJSON {
		return buf
	}
	buf = jsonComma(buf)
	buf = appendJSONString(buf, key)
	return append(buf, ':', '{')
}

func (e *stdEncoder) AppendField(buf []byte, f Field) []byte {
	if f.Type == skipType {
		return buf
	}
	if e.red != nil {
		f = e.red.field(f)
	}
	buf = e.appendOne(buf, f)
	if f.Type == ErrorType {
		if v, ok := verboseError(f.Iface); ok {
			buf = e.appendOne(buf, String(f.Key+"_verbose", v))
		}
	}
	return buf
}

// verboseError 对实现了 fmt.Formatter 的 error（如 pkg/errors）取 %+v，
// 结果与 Error() 不同时返回（通常包含调用栈）。
func verboseError(v any) (s string, ok bool) {
	err, isErr := v.(error)
	if !isErr {
		return "", false
	}
	if _, isF := err.(fmt.Formatter); !isF {
		return "", false
	}
	defer func() {
		if recover() != nil {
			s, ok = "", false
		}
	}()
	s = fmt.Sprintf("%+v", err)
	return s, s != err.Error()
}

func (e *stdEncoder) appendOne(buf []byte, f Field) []byte {
	if e.kind == encJSON {
		buf = jsonComma(buf)
		buf = appendJSONString(buf, f.Key)
		buf = append(buf, ':')
		return appendJSONValue(buf, f)
	}
	buf = append(buf, ' ')
	buf = appendKVKey(buf, f.Key)
	buf = append(buf, '=')
	return appendKVValue(buf, f)
}

const truncMark = "...(truncated)"

// prepMsg 对消息脱敏并按上限截断，返回处理后的消息与是否被截断。
func (e *stdEncoder) prepMsg(m string) (string, bool) {
	if e.red != nil && len(e.red.patterns) > 0 {
		m = e.red.text(m)
	}
	if e.maxMsg <= 0 || len(m) <= e.maxMsg {
		return m, false
	}
	cut := e.maxMsg
	for cut > 0 && !utf8.RuneStart(m[cut]) {
		cut--
	}
	return m[:cut], true
}

func (e *stdEncoder) EncodeEntry(buf []byte, en *Entry) []byte {
	return e.encode(buf, en, en.Fields)
}

// encode 的 fields 与 Entry 分开传递：Go 逃逸分析不区分结构体字段，
// 分开后调用方的可变参数切片可以留在栈上，实现带字段调用零分配。
func (e *stdEncoder) encode(buf []byte, en *Entry, fields []Field) []byte {
	switch e.kind {
	case encJSON:
		return e.encodeJSON(buf, en, fields)
	case encLogfmt:
		return e.encodeLogfmt(buf, en, fields)
	}
	return e.encodeText(buf, en, fields)
}

// encodeText 输出 v1 兼容格式：
//
//	NOTICE: 2006-01-02 15:04:05 [logid=xxx file=a/b.go no=12 call=pkg.Func] message k=v
func (e *stdEncoder) encodeText(buf []byte, en *Entry, fields []Field) []byte {
	buf = append(buf, levelName(en.Level)...)
	buf = append(buf, ':', ' ')
	if !en.Time.IsZero() {
		buf = e.te.append(buf, en.Time)
		buf = append(buf, ' ')
	}
	buf = append(buf, "[logid="...)
	if en.TraceID == "" {
		buf = append(buf, '-')
	} else {
		buf = appendSafeText(buf, en.TraceID)
	}
	if en.SpanID != "" {
		buf = append(buf, " span_id="...)
		buf = appendSafeText(buf, en.SpanID)
	}
	if en.RequestID != "" && en.RequestID != en.TraceID {
		buf = append(buf, " request_id="...)
		buf = appendSafeText(buf, en.RequestID)
	}
	if c := en.Caller; c != nil {
		buf = append(buf, " file="...)
		buf = append(buf, c.File...)
		buf = append(buf, " no="...)
		buf = strconv.AppendInt(buf, int64(c.Line), 10)
		buf = append(buf, " call="...)
		buf = append(buf, c.Function...)
	}
	buf = append(buf, ']', ' ')
	m, trunc := e.prepMsg(en.Msg)
	buf = appendSafeText(buf, m)
	if trunc {
		buf = append(buf, truncMark...)
	}
	buf = append(buf, en.Pre...)
	for i := range fields {
		buf = e.AppendField(buf, fields[i])
	}
	return append(buf, '\n')
}

func (e *stdEncoder) encodeLogfmt(buf []byte, en *Entry, fields []Field) []byte {
	if !en.Time.IsZero() {
		buf = append(buf, "time="...)
		buf = e.te.append(buf, en.Time)
		buf = append(buf, ' ')
	}
	buf = append(buf, "level="...)
	buf = append(buf, levelLowerName(en.Level)...)
	buf = append(buf, " msg="...)
	m, trunc := e.prepMsg(en.Msg)
	if trunc {
		buf = strconv.AppendQuote(buf, m+truncMark)
	} else {
		buf = appendKVString(buf, m)
	}
	if en.TraceID != "" {
		buf = append(buf, " trace_id="...)
		buf = appendKVString(buf, en.TraceID)
	}
	if en.SpanID != "" {
		buf = append(buf, " span_id="...)
		buf = appendKVString(buf, en.SpanID)
	}
	if en.RequestID != "" && en.RequestID != en.TraceID {
		buf = append(buf, " request_id="...)
		buf = appendKVString(buf, en.RequestID)
	}
	if c := en.Caller; c != nil {
		buf = append(buf, " caller="...)
		buf = append(buf, c.File...)
		buf = append(buf, ':')
		buf = strconv.AppendInt(buf, int64(c.Line), 10)
		buf = append(buf, " func="...)
		buf = appendKVString(buf, c.Function)
	}
	buf = append(buf, en.Pre...)
	for i := range fields {
		buf = e.AppendField(buf, fields[i])
	}
	return append(buf, '\n')
}

func (e *stdEncoder) encodeJSON(buf []byte, en *Entry, fields []Field) []byte {
	buf = append(buf, '{')
	if !en.Time.IsZero() {
		if e.te.format == TimeUnixMilli {
			buf = append(buf, `"time":`...)
			buf = e.te.append(buf, en.Time)
			buf = append(buf, ',')
		} else {
			buf = append(buf, `"time":"`...)
			buf = e.te.append(buf, en.Time)
			buf = append(buf, '"', ',')
		}
	}
	buf = append(buf, `"level":"`...)
	buf = append(buf, levelName(en.Level)...)
	buf = append(buf, `","msg":`...)
	m, trunc := e.prepMsg(en.Msg)
	if trunc {
		buf = appendJSONString(buf, m+truncMark)
	} else {
		buf = appendJSONString(buf, m)
	}
	if en.TraceID != "" {
		buf = append(buf, `,"trace_id":`...)
		buf = appendJSONString(buf, en.TraceID)
	}
	if en.SpanID != "" {
		buf = append(buf, `,"span_id":`...)
		buf = appendJSONString(buf, en.SpanID)
	}
	if en.RequestID != "" && en.RequestID != en.TraceID {
		buf = append(buf, `,"request_id":`...)
		buf = appendJSONString(buf, en.RequestID)
	}
	if c := en.Caller; c != nil {
		buf = append(buf, `,"caller":"`...)
		buf = appendJSONStringBody(buf, c.File)
		buf = append(buf, ':')
		buf = strconv.AppendInt(buf, int64(c.Line), 10)
		buf = append(buf, `","func":`...)
		buf = appendJSONString(buf, c.Function)
	}
	buf = append(buf, en.Pre...)
	for i := range fields {
		buf = e.AppendField(buf, fields[i])
	}
	for i := 0; i < en.OpenGroups; i++ {
		buf = append(buf, '}')
	}
	return append(buf, '}', '\n')
}

func levelName(l Level) string {
	if i := levelIndex(l); i >= 0 {
		return levelNames[i]
	}
	return "UNKNOWN"
}

func levelLowerName(l Level) string {
	if i := levelIndex(l); i >= 0 {
		return levelLowerNames[i]
	}
	return "unknown"
}

// ---------------------------------------------------------------------------
// text / logfmt 辅助
// ---------------------------------------------------------------------------

const hexDigits = "0123456789abcdef"

// appendSafeText 原样追加文本，但把换行、回车等控制字符转义，保证一条日志只占一行（防日志注入）。
func appendSafeText(buf []byte, s string) []byte {
	start := 0
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c >= 0x20 && c != 0x7f || c == '\t' {
			continue
		}
		buf = append(buf, s[start:i]...)
		switch c {
		case '\n':
			buf = append(buf, '\\', 'n')
		case '\r':
			buf = append(buf, '\\', 'r')
		default:
			buf = append(buf, '\\', 'x', hexDigits[c>>4], hexDigits[c&0xf])
		}
		start = i + 1
	}
	return append(buf, s[start:]...)
}

// needsQuote 判断 logfmt 值是否需要加引号。
func needsQuote(s string) bool {
	if s == "" {
		return true
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c <= ' ' || c == '=' || c == '"' || c == 0x7f {
			return true
		}
		if c >= utf8.RuneSelf {
			return !utf8.ValidString(s[i:]) || containsNonPrint(s[i:])
		}
	}
	return false
}

func containsNonPrint(s string) bool {
	for _, r := range s {
		if !strconv.IsPrint(r) {
			return true
		}
	}
	return false
}

func appendKVString(buf []byte, s string) []byte {
	if needsQuote(s) {
		return strconv.AppendQuote(buf, s)
	}
	return append(buf, s...)
}

// appendKVKey 输出 key；key 中的空白、等号、引号替换为下划线。
func appendKVKey(buf []byte, k string) []byte {
	if k == "" {
		return append(buf, '_')
	}
	for i := 0; i < len(k); i++ {
		c := k[i]
		if c <= ' ' || c == '=' || c == '"' || c == 0x7f {
			buf = append(buf, '_')
		} else {
			buf = append(buf, c)
		}
	}
	return buf
}

func appendKVValue(buf []byte, f Field) []byte {
	switch f.Type {
	case StringType:
		return appendKVString(buf, f.Str)
	case Int64Type:
		return strconv.AppendInt(buf, f.Int, 10)
	case Uint64Type:
		return strconv.AppendUint(buf, uint64(f.Int), 10)
	case Float64Type:
		return strconv.AppendFloat(buf, math.Float64frombits(uint64(f.Int)), 'g', -1, 64)
	case BoolType:
		return strconv.AppendBool(buf, f.Int == 1)
	case DurationType:
		return append(buf, time.Duration(f.Int).String()...)
	case TimeType:
		t, ok := f.timeValue()
		if !ok {
			return append(buf, `""`...)
		}
		return t.AppendFormat(buf, time.RFC3339Nano)
	case AnyType:
		if f.Iface == nil {
			return append(buf, "<nil>"...)
		}
	}
	return appendKVString(buf, safeString(f))
}

// ---------------------------------------------------------------------------
// JSON 辅助
// ---------------------------------------------------------------------------

// jsonComma 在字段前补逗号；紧跟在 '{' 之后（分组第一个字段）不补。
func jsonComma(buf []byte) []byte {
	if n := len(buf); n > 0 && buf[n-1] == '{' {
		return buf
	}
	return append(buf, ',')
}

// jsonSafe[c] 为 true 表示 ASCII 字符 c 在 JSON 字符串中无需转义。
var jsonSafe = func() (t [utf8.RuneSelf]bool) {
	for i := 0x20; i < utf8.RuneSelf; i++ {
		t[i] = i != '"' && i != '\\'
	}
	return
}()

func appendJSONString(buf []byte, s string) []byte {
	buf = append(buf, '"')
	buf = appendJSONStringBody(buf, s)
	return append(buf, '"')
}

// appendJSONStringBody 转义 JSON 字符串内容；非法 UTF-8 替换为 U+FFFD。
func appendJSONStringBody(buf []byte, s string) []byte {
	start := 0
	for i := 0; i < len(s); {
		c := s[i]
		if c < utf8.RuneSelf {
			if jsonSafe[c] {
				i++
				continue
			}
			buf = append(buf, s[start:i]...)
			switch c {
			case '"', '\\':
				buf = append(buf, '\\', c)
			case '\n':
				buf = append(buf, '\\', 'n')
			case '\r':
				buf = append(buf, '\\', 'r')
			case '\t':
				buf = append(buf, '\\', 't')
			default:
				buf = append(buf, '\\', 'u', '0', '0', hexDigits[c>>4], hexDigits[c&0xf])
			}
			i++
			start = i
			continue
		}
		r, size := utf8.DecodeRuneInString(s[i:])
		if r == utf8.RuneError && size == 1 {
			buf = append(buf, s[start:i]...)
			buf = append(buf, "\ufffd"...)
			i++
			start = i
			continue
		}
		// U+2028/U+2029 在部分 JS 环境中被当作换行，按 encoding/json 的做法转义。
		if r == '\u2028' || r == '\u2029' {
			buf = append(buf, s[start:i]...)
			buf = append(buf, '\\', 'u', '2', '0', '2', hexDigits[r&0xf])
			i += size
			start = i
			continue
		}
		i += size
	}
	return append(buf, s[start:]...)
}

func appendJSONValue(buf []byte, f Field) []byte {
	switch f.Type {
	case StringType:
		return appendJSONString(buf, f.Str)
	case Int64Type:
		return strconv.AppendInt(buf, f.Int, 10)
	case Uint64Type:
		return strconv.AppendUint(buf, uint64(f.Int), 10)
	case Float64Type:
		v := math.Float64frombits(uint64(f.Int))
		if math.IsNaN(v) || math.IsInf(v, 0) {
			return appendJSONString(buf, strconv.FormatFloat(v, 'g', -1, 64))
		}
		return strconv.AppendFloat(buf, v, 'g', -1, 64)
	case BoolType:
		return strconv.AppendBool(buf, f.Int == 1)
	case DurationType:
		return appendJSONString(buf, time.Duration(f.Int).String())
	case TimeType:
		t, ok := f.timeValue()
		if !ok {
			return append(buf, "null"...)
		}
		buf = append(buf, '"')
		buf = t.AppendFormat(buf, time.RFC3339Nano)
		return append(buf, '"')
	case AnyType:
		if f.Iface == nil {
			return append(buf, "null"...)
		}
		if b, err := json.Marshal(f.Iface); err == nil {
			return append(buf, b...)
		}
	}
	return appendJSONString(buf, safeString(f))
}
