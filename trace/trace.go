// Package trace 提供零依赖的链路追踪上下文提取、注入与传播，兼容主流协议：
//
//   - W3C Trace Context：traceparent / tracestate（OpenTelemetry 默认）
//   - Zipkin B3：b3 单头，以及 X-B3-TraceId / X-B3-SpanId / X-B3-ParentSpanId / X-B3-Sampled / X-B3-Flags
//   - Jaeger：uber-trace-id
//   - AWS X-Ray：X-Amzn-Trace-Id
//   - Datadog：x-datadog-trace-id / x-datadog-parent-id / x-datadog-sampling-priority / x-datadog-tags
//   - Apache SkyWalking：sw8（仅提取）
//   - 通用请求 ID：X-Request-ID / X-Correlation-ID / X-Trace-Id / Request-Id / EagleEye-TraceId / WD_REQUEST_ID
//
// 本包只负责"把 ID 传下去、打到日志里"，不做采样与 span 上报。若业务已接入
// OpenTelemetry SDK，可通过 SetContextExtractor 桥接，以 SDK 的 span 为准。
package trace

import (
	"context"
	"encoding/base64"
	"encoding/hex"
	"math/rand/v2"
	"net/http"
	"net/textproto"
	"strconv"
	"strings"
	"sync/atomic"
)

// Context 是一次请求的链路信息。
type Context struct {
	// TraceID 整条链路的 ID。能转换为 W3C 格式时统一为 32 位小写 hex；
	// 来自 SkyWalking 或非 hex 请求 ID 时为原始字符串（已做字符白名单校验）。
	TraceID string
	// SpanID 本服务的 span，16 位小写 hex。提取时会新生成，表示"本服务这一跳"。
	SpanID string
	// ParentSpanID 上游调用方的 span。
	ParentSpanID string
	// Sampled 采样标记（透传上游决策）。
	Sampled bool
	// Debug B3/Jaeger 的 debug 标记。
	Debug bool
	// TraceState W3C tracestate，原样透传。
	TraceState string
	// RequestID 独立的请求 ID（如网关/nginx 生成的 X-Request-ID），可与 TraceID 不同。
	RequestID string
	// Source 来源格式："w3c" "b3" "jaeger" "xray" "datadog" "sw8" "request-id" "generated"。
	Source string
}

// IsValid 报告是否有 TraceID。
func (c Context) IsValid() bool { return c.TraceID != "" }

// IsW3C 报告 TraceID 与 SpanID 是否满足 W3C 格式（可以生成 traceparent）。
func (c Context) IsW3C() bool {
	return isHexN(c.TraceID, 32) && !allZero(c.TraceID) && isHexN(c.SpanID, 16) && !allZero(c.SpanID)
}

// TraceParent 返回 W3C traceparent 头的值；不满足 W3C 格式时返回空串。
func (c Context) TraceParent() string {
	if !c.IsW3C() {
		return ""
	}
	flags := "00"
	if c.Sampled {
		flags = "01"
	}
	return "00-" + c.TraceID + "-" + c.SpanID + "-" + flags
}

// Child 返回一个新的子 span：TraceID 不变，ParentSpanID 为当前 SpanID。
// 在本服务内部再发起下游调用、希望区分 span 时使用。
func (c Context) Child() Context {
	c.ParentSpanID = c.SpanID
	c.SpanID = NewSpanID()
	return c
}

// New 生成一个新的根链路上下文。Sampled 默认为 true：本服务作为根时，
// 下游使用 ParentBased 采样器的追踪系统会跟随该决策。
func New() Context {
	id := NewTraceID()
	return Context{TraceID: id, SpanID: NewSpanID(), Sampled: true, RequestID: id, Source: "generated"}
}

// NewTraceID 生成 32 位小写 hex 的随机 TraceID（W3C 兼容，非全零）。
func NewTraceID() string {
	var b [16]byte
	for {
		putUint64(b[:8], rand.Uint64())
		putUint64(b[8:], rand.Uint64())
		if b != [16]byte{} {
			return hex.EncodeToString(b[:])
		}
	}
}

// NewSpanID 生成 16 位小写 hex 的随机 SpanID（非全零）。
func NewSpanID() string {
	var b [8]byte
	for {
		putUint64(b[:], rand.Uint64())
		if b != [8]byte{} {
			return hex.EncodeToString(b[:])
		}
	}
}

func putUint64(b []byte, v uint64) {
	for i := 7; i >= 0; i-- {
		b[i] = byte(v)
		v >>= 8
	}
}

// ---------------------------------------------------------------------------
// Carrier
// ---------------------------------------------------------------------------

// Carrier 抽象了请求头、gRPC metadata、消息队列 header 等键值载体（与 OpenTelemetry TextMapCarrier 同形）。
type Carrier interface {
	Get(key string) string
	Set(key, value string)
}

// HeaderCarrier 适配 http.Header。
type HeaderCarrier http.Header

// Get 读取头（大小写不敏感；带下划线的旧式头名按原样查找）。
func (h HeaderCarrier) Get(key string) string {
	if v := http.Header(h).Get(key); v != "" {
		return v
	}
	if vs := h[key]; len(vs) > 0 {
		return vs[0]
	}
	return ""
}

// Set 写入头。
func (h HeaderCarrier) Set(key, value string) { http.Header(h).Set(key, value) }

// MapCarrier 适配 map[string]string（如 Kafka header、gRPC metadata 转换后的 map），键大小写不敏感。
type MapCarrier map[string]string

// Get 读取键（先精确匹配，再按小写匹配，再按规范化头名匹配）。
func (m MapCarrier) Get(key string) string {
	if v, ok := m[key]; ok {
		return v
	}
	if v, ok := m[strings.ToLower(key)]; ok {
		return v
	}
	return m[textproto.CanonicalMIMEHeaderKey(key)]
}

// Set 以小写键写入（与 HTTP/2、gRPC metadata 惯例一致）。
func (m MapCarrier) Set(key, value string) { m[strings.ToLower(key)] = value }

// ---------------------------------------------------------------------------
// Extract
// ---------------------------------------------------------------------------

// 头名常量。
const (
	HeaderTraceParent   = "traceparent"
	HeaderTraceState    = "tracestate"
	HeaderB3            = "b3"
	HeaderB3TraceID     = "X-B3-TraceId"
	HeaderB3SpanID      = "X-B3-SpanId"
	HeaderB3ParentID    = "X-B3-ParentSpanId"
	HeaderB3Sampled     = "X-B3-Sampled"
	HeaderB3Flags       = "X-B3-Flags"
	HeaderJaeger        = "uber-trace-id"
	HeaderXRay          = "X-Amzn-Trace-Id"
	HeaderDDTraceID     = "x-datadog-trace-id"
	HeaderDDParentID    = "x-datadog-parent-id"
	HeaderDDPriority    = "x-datadog-sampling-priority"
	HeaderDDTags        = "x-datadog-tags"
	HeaderSW8           = "sw8"
	HeaderRequestID     = "X-Request-ID"
	HeaderCorrelationID = "X-Correlation-ID"
)

// RequestIDHeaders 是按优先级查找的通用请求 ID 头。可以在初始化时追加自定义头名。
var RequestIDHeaders = []string{
	HeaderRequestID, HeaderCorrelationID, "X-Trace-Id", "Request-Id", "EagleEye-TraceId", "WD_REQUEST_ID",
}

// maxOpaqueLen 是非 hex ID 的最大长度。
const maxOpaqueLen = 128

// Extract 从载体中提取链路信息。优先级：
// W3C > B3 单头 > B3 多头 > Jaeger > X-Ray > Datadog > SkyWalking > 通用请求 ID。
// 提取成功时会为本服务生成新的 SpanID，上游 span 存入 ParentSpanID。
func Extract(c Carrier) (Context, bool) {
	reqID := extractRequestID(c)
	for _, fn := range extractors {
		if tc, ok := fn(c); ok {
			tc.ParentSpanID, tc.SpanID = tc.SpanID, NewSpanID()
			tc.RequestID = reqID
			if tc.RequestID == "" {
				tc.RequestID = tc.TraceID
			}
			return tc, true
		}
	}
	if reqID == "" {
		return Context{}, false
	}
	tc := Context{RequestID: reqID, SpanID: NewSpanID(), Sampled: true, Source: "request-id"}
	if isHexN(reqID, 32) && !allZero(reqID) {
		tc.TraceID = strings.ToLower(reqID) // nginx $request_id 等 32 位 hex 可直接作为 W3C TraceID
	} else if norm, ok := normalizeUUID(reqID); ok {
		tc.TraceID = norm // UUID 去掉连字符即为 32 位 hex
	} else {
		tc.TraceID = reqID
	}
	return tc, true
}

var extractors = []func(Carrier) (Context, bool){
	extractW3C, extractB3Single, extractB3Multi, extractJaeger, extractXRay, extractDatadog, extractSW8,
}

func extractRequestID(c Carrier) string {
	for _, h := range RequestIDHeaders {
		if v := strings.TrimSpace(c.Get(h)); v != "" && safeOpaque(v) {
			return v
		}
	}
	return ""
}

// extractW3C 解析 traceparent：version-traceid-parentid-flags。
func extractW3C(c Carrier) (Context, bool) {
	v := strings.ToLower(strings.TrimSpace(c.Get(HeaderTraceParent)))
	if len(v) < 55 {
		return Context{}, false
	}
	ver, rest, _ := strings.Cut(v, "-")
	if !isHexN(ver, 2) || ver == "ff" {
		return Context{}, false
	}
	parts := strings.SplitN(rest, "-", 4)
	if len(parts) < 3 {
		return Context{}, false
	}
	tid, sid, flags := parts[0], parts[1], parts[2]
	if ver == "00" && (len(parts) != 3 || len(v) != 55) {
		return Context{}, false
	}
	if !isHexN(tid, 32) || allZero(tid) || !isHexN(sid, 16) || allZero(sid) || !isHexN(flags, 2) {
		return Context{}, false
	}
	f, _ := strconv.ParseUint(flags, 16, 8)
	tc := Context{TraceID: tid, SpanID: sid, Sampled: f&1 == 1, Source: "w3c"}
	if ts := strings.TrimSpace(c.Get(HeaderTraceState)); ts != "" && len(ts) <= 512 && safeOpaqueLoose(ts) {
		tc.TraceState = ts
	}
	return tc, true
}

// extractB3Single 解析 b3: {TraceId}-{SpanId}-{SamplingState}-{ParentSpanId}。
func extractB3Single(c Carrier) (Context, bool) {
	v := strings.ToLower(strings.TrimSpace(c.Get(HeaderB3)))
	if v == "" {
		return Context{}, false
	}
	parts := strings.Split(v, "-")
	if len(parts) < 2 || len(parts) > 4 {
		return Context{}, false // 包括 "b3: 0"（只携带采样决策、没有 ID）
	}
	tid, ok1 := padHex(parts[0], 32)
	sid, ok2 := padHex(parts[1], 16)
	if !ok1 || !ok2 || len(parts[0]) != 16 && len(parts[0]) != 32 || len(parts[1]) != 16 {
		return Context{}, false
	}
	tc := Context{TraceID: tid, SpanID: sid, Source: "b3"}
	if len(parts) >= 3 {
		switch parts[2] {
		case "1":
			tc.Sampled = true
		case "d":
			tc.Sampled, tc.Debug = true, true
		case "0":
		default:
			return Context{}, false
		}
	}
	return tc, true
}

func extractB3Multi(c Carrier) (Context, bool) {
	t := strings.ToLower(strings.TrimSpace(c.Get(HeaderB3TraceID)))
	s := strings.ToLower(strings.TrimSpace(c.Get(HeaderB3SpanID)))
	if t == "" || s == "" || len(t) != 16 && len(t) != 32 || len(s) != 16 {
		return Context{}, false
	}
	tid, ok1 := padHex(t, 32)
	sid, ok2 := padHex(s, 16)
	if !ok1 || !ok2 {
		return Context{}, false
	}
	tc := Context{TraceID: tid, SpanID: sid, Source: "b3"}
	switch strings.ToLower(c.Get(HeaderB3Sampled)) {
	case "1", "true":
		tc.Sampled = true
	}
	if c.Get(HeaderB3Flags) == "1" {
		tc.Sampled, tc.Debug = true, true
	}
	return tc, true
}

// extractJaeger 解析 uber-trace-id: {trace-id}:{span-id}:{parent-span-id}:{flags}。
func extractJaeger(c Carrier) (Context, bool) {
	v := strings.TrimSpace(c.Get(HeaderJaeger))
	if v == "" {
		return Context{}, false
	}
	v = strings.ReplaceAll(strings.ReplaceAll(v, "%3A", ":"), "%3a", ":")
	parts := strings.Split(strings.ToLower(v), ":")
	if len(parts) != 4 {
		return Context{}, false
	}
	tid, ok1 := padHex(parts[0], 32)
	sid, ok2 := padHex(parts[1], 16)
	if !ok1 || !ok2 {
		return Context{}, false
	}
	flags, err := strconv.ParseUint(parts[3], 16, 8)
	if err != nil {
		return Context{}, false
	}
	return Context{TraceID: tid, SpanID: sid, Sampled: flags&1 == 1, Debug: flags&2 == 2, Source: "jaeger"}, true
}

// extractXRay 解析 X-Amzn-Trace-Id: Root=1-{8hex}-{24hex};Parent={16hex};Sampled={0|1}。
func extractXRay(c Carrier) (Context, bool) {
	v := strings.TrimSpace(c.Get(HeaderXRay))
	if v == "" {
		return Context{}, false
	}
	var tc Context
	for _, kv := range strings.Split(v, ";") {
		k, val, _ := strings.Cut(strings.TrimSpace(kv), "=")
		switch k {
		case "Root":
			p := strings.Split(strings.ToLower(val), "-")
			if len(p) != 3 || p[0] != "1" || !isHexN(p[1], 8) || !isHexN(p[2], 24) {
				return Context{}, false
			}
			tc.TraceID = p[1] + p[2]
		case "Parent":
			if !isHexN(val, 16) {
				return Context{}, false
			}
			tc.SpanID = strings.ToLower(val)
		case "Sampled":
			tc.Sampled = val == "1"
		}
	}
	if tc.TraceID == "" || allZero(tc.TraceID) {
		return Context{}, false
	}
	if tc.SpanID == "" { // 只有 Root 时（链路入口），由本服务生成
		tc.SpanID = NewSpanID()
	}
	tc.Source = "xray"
	return tc, true
}

// extractDatadog 解析十进制 64 位 ID；128 位 ID 的高 64 位在 x-datadog-tags 的 _dd.p.tid 中。
func extractDatadog(c Carrier) (Context, bool) {
	t := strings.TrimSpace(c.Get(HeaderDDTraceID))
	if t == "" {
		return Context{}, false
	}
	lo, err := strconv.ParseUint(t, 10, 64)
	if err != nil || lo == 0 {
		return Context{}, false
	}
	hi := "0000000000000000"
	for _, kv := range strings.Split(c.Get(HeaderDDTags), ",") {
		if k, v, _ := strings.Cut(kv, "="); k == "_dd.p.tid" && isHexN(v, 16) {
			hi = strings.ToLower(v)
		}
	}
	tc := Context{TraceID: hi + fmtHex64(lo), Source: "datadog"}
	if p, err := strconv.ParseUint(strings.TrimSpace(c.Get(HeaderDDParentID)), 10, 64); err == nil && p != 0 {
		tc.SpanID = fmtHex64(p)
	} else {
		tc.SpanID = NewSpanID()
	}
	if pr, err := strconv.Atoi(strings.TrimSpace(c.Get(HeaderDDPriority))); err == nil && pr > 0 {
		tc.Sampled = true
	}
	return tc, true
}

// extractSW8 解析 sw8: {sample}-{traceId}-{segmentId}-{spanId}-{service}-{instance}-{endpoint}-{target}，
// 其中 traceId/segmentId 为 base64。SkyWalking 的 TraceID 不是 hex，按原样（白名单校验后）保留。
func extractSW8(c Carrier) (Context, bool) {
	v := strings.TrimSpace(c.Get(HeaderSW8))
	if v == "" {
		return Context{}, false
	}
	p := strings.Split(v, "-")
	if len(p) != 8 || (p[0] != "0" && p[0] != "1") {
		return Context{}, false
	}
	tid, err := base64.StdEncoding.DecodeString(p[1])
	if err != nil || len(tid) == 0 || len(tid) > maxOpaqueLen || !safeOpaque(string(tid)) {
		return Context{}, false
	}
	seg, err := base64.StdEncoding.DecodeString(p[2])
	if err != nil || !safeOpaque(string(seg)) {
		return Context{}, false
	}
	if _, err := strconv.Atoi(p[3]); err != nil {
		return Context{}, false
	}
	return Context{TraceID: string(tid), SpanID: string(seg) + "." + p[3], Sampled: p[0] == "1", Source: "sw8"}, true
}

// ---------------------------------------------------------------------------
// Inject
// ---------------------------------------------------------------------------

// Format 是注入格式位掩码。
type Format uint32

// 注入格式。
const (
	FormatW3C Format = 1 << iota
	FormatB3Single
	FormatB3Multi
	FormatJaeger
	FormatRequestID
	FormatDefault = FormatW3C | FormatRequestID
)

// Inject 把链路信息写入载体，供下游调用使用。formats 为 0 时使用 FormatDefault。
// TraceID 不是 W3C 格式（如 SkyWalking 或非 hex 请求 ID）时跳过 W3C/B3/Jaeger，仅透传请求 ID。
func Inject(c Carrier, tc Context, formats Format) {
	if formats == 0 {
		formats = FormatDefault
	}
	if tc.IsW3C() {
		sampled := "0"
		if tc.Sampled {
			sampled = "1"
		}
		if formats&FormatW3C != 0 {
			c.Set(HeaderTraceParent, tc.TraceParent())
			if tc.TraceState != "" {
				c.Set(HeaderTraceState, tc.TraceState)
			}
		}
		if formats&FormatB3Single != 0 {
			s := sampled
			if tc.Debug {
				s = "d"
			}
			c.Set(HeaderB3, tc.TraceID+"-"+tc.SpanID+"-"+s)
		}
		if formats&FormatB3Multi != 0 {
			c.Set(HeaderB3TraceID, tc.TraceID)
			c.Set(HeaderB3SpanID, tc.SpanID)
			if tc.ParentSpanID != "" && isHexN(tc.ParentSpanID, 16) {
				c.Set(HeaderB3ParentID, tc.ParentSpanID)
			}
			c.Set(HeaderB3Sampled, sampled)
			if tc.Debug {
				c.Set(HeaderB3Flags, "1")
			}
		}
		if formats&FormatJaeger != 0 {
			var flags uint64
			if tc.Sampled {
				flags |= 1
			}
			if tc.Debug {
				flags |= 2
			}
			parent := "0"
			if isHexN(tc.ParentSpanID, 16) {
				parent = tc.ParentSpanID
			}
			c.Set(HeaderJaeger, tc.TraceID+":"+tc.SpanID+":"+parent+":"+strconv.FormatUint(flags, 16))
		}
	}
	if formats&FormatRequestID != 0 {
		id := tc.RequestID
		if id == "" {
			id = tc.TraceID
		}
		if id != "" {
			c.Set(HeaderRequestID, id)
		}
	}
}

// ---------------------------------------------------------------------------
// context 传播
// ---------------------------------------------------------------------------

type ctxKey struct{}

// WithContext 把链路信息放入 ctx。
func WithContext(ctx context.Context, tc Context) context.Context {
	return context.WithValue(ctx, ctxKey{}, tc)
}

// ContextExtractor 从 ctx 中取链路信息的钩子，用于桥接 OpenTelemetry 等追踪 SDK。
type ContextExtractor func(ctx context.Context) (Context, bool)

var extractorHook atomic.Pointer[ContextExtractor]

// SetContextExtractor 注册桥接钩子；钩子返回 ok=true 时优先于本包存入 ctx 的信息。
// 例如桥接 OpenTelemetry：
//
//	trace.SetContextExtractor(func(ctx context.Context) (trace.Context, bool) {
//		sc := oteltrace.SpanContextFromContext(ctx)
//		if !sc.IsValid() { return trace.Context{}, false }
//		return trace.Context{TraceID: sc.TraceID().String(), SpanID: sc.SpanID().String(),
//			Sampled: sc.IsSampled(), Source: "otel"}, true
//	})
func SetContextExtractor(fn ContextExtractor) {
	if fn == nil {
		extractorHook.Store(nil)
		return
	}
	extractorHook.Store(&fn)
}

// FromContext 取出链路信息：先走桥接钩子，再取本包存入的值。
func FromContext(ctx context.Context) (Context, bool) {
	if ctx == nil {
		return Context{}, false
	}
	if p := extractorHook.Load(); p != nil {
		if tc, ok := (*p)(ctx); ok && tc.IsValid() {
			if own, ok2 := ctx.Value(ctxKey{}).(Context); ok2 && tc.RequestID == "" {
				tc.RequestID = own.RequestID
			}
			return tc, true
		}
	}
	tc, ok := ctx.Value(ctxKey{}).(Context)
	return tc, ok && tc.IsValid()
}

// ---------------------------------------------------------------------------
// HTTP 中间件
// ---------------------------------------------------------------------------

// MiddlewareOptions 配置 HTTP 中间件。
type MiddlewareOptions struct {
	// ResponseHeaders 为 true 时在响应中写回 X-Request-ID（默认 true，通过 DisableResponseHeader 关闭）。
	DisableResponseHeader bool
}

// Middleware 从请求头提取链路信息（没有则生成），放入 r.Context()，并在响应头写回 X-Request-ID。
func Middleware(next http.Handler, opts ...MiddlewareOptions) http.Handler {
	var o MiddlewareOptions
	if len(opts) > 0 {
		o = opts[0]
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		tc, ok := Extract(HeaderCarrier(r.Header))
		if !ok {
			tc = New()
		}
		if !o.DisableResponseHeader {
			id := tc.RequestID
			if id == "" {
				id = tc.TraceID
			}
			w.Header().Set(HeaderRequestID, id)
		}
		next.ServeHTTP(w, r.WithContext(WithContext(r.Context(), tc)))
	})
}

// ---------------------------------------------------------------------------
// 校验辅助
// ---------------------------------------------------------------------------

func isHexN(s string, n int) bool {
	if len(s) != n {
		return false
	}
	for i := 0; i < len(s); i++ {
		if !isHex(s[i]) {
			return false
		}
	}
	return true
}

func isHex(c byte) bool { return c >= '0' && c <= '9' || c >= 'a' && c <= 'f' || c >= 'A' && c <= 'F' }

func allZero(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] != '0' {
			return false
		}
	}
	return true
}

// padHex 校验 hex 并左补 0 到 n 位（B3 64 位 TraceID、Jaeger 短 ID 转 W3C 时使用）。
func padHex(s string, n int) (string, bool) {
	if s == "" || len(s) > n {
		return "", false
	}
	for i := 0; i < len(s); i++ {
		if !isHex(s[i]) {
			return "", false
		}
	}
	s = strings.ToLower(s)
	if len(s) < n {
		s = strings.Repeat("0", n-len(s)) + s
	}
	if allZero(s) {
		return "", false
	}
	return s, true
}

func fmtHex64(v uint64) string {
	s := strconv.FormatUint(v, 16)
	return strings.Repeat("0", 16-len(s)) + s
}

// safeOpaque 是非 hex ID 的字符白名单：防止换行、空格等造成日志注入。
func safeOpaque(s string) bool {
	if s == "" || len(s) > maxOpaqueLen {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' ||
			c == '-' || c == '_' || c == '.' || c == ':' || c == '/' || c == '+' || c == '=' || c == '@') {
			return false
		}
	}
	return true
}

// safeOpaqueLoose 用于 tracestate：允许可见 ASCII，拒绝控制字符。
func safeOpaqueLoose(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] < 0x20 || s[i] > 0x7e {
			return false
		}
	}
	return true
}

// normalizeUUID 把 8-4-4-4-12 形式的 UUID 转为 32 位小写 hex。
func normalizeUUID(s string) (string, bool) {
	if len(s) != 36 || s[8] != '-' || s[13] != '-' || s[18] != '-' || s[23] != '-' {
		return "", false
	}
	h := strings.ToLower(strings.ReplaceAll(s, "-", ""))
	if !isHexN(h, 32) || allZero(h) {
		return "", false
	}
	return h, true
}
