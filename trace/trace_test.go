package trace

import (
	"context"
	"encoding/base64"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func extract(h map[string]string) (Context, bool) {
	hdr := http.Header{}
	for k, v := range h {
		if strings.Contains(k, "_") { // 带下划线的旧式头名，保持原样
			hdr[k] = []string{v}
		} else {
			hdr.Set(k, v)
		}
	}
	return Extract(HeaderCarrier(hdr))
}

const (
	tid = "4bf92f3577b34da6a3ce929d0e0e4736"
	sid = "00f067aa0ba902b7"
)

func mustOK(t *testing.T, h map[string]string) Context {
	t.Helper()
	tc, ok := extract(h)
	if !ok {
		t.Fatalf("extract %v failed", h)
	}
	if !isHexN(tc.SpanID, 16) || tc.SpanID == tc.ParentSpanID {
		t.Fatalf("new span not generated: %+v", tc)
	}
	return tc
}

// T-TRACE-01
func TestW3C(t *testing.T) {
	tc := mustOK(t, map[string]string{"traceparent": "00-" + tid + "-" + sid + "-01", "tracestate": "rojo=00f067aa0ba902b7"})
	if tc.TraceID != tid || tc.ParentSpanID != sid || !tc.Sampled || tc.TraceState != "rojo=00f067aa0ba902b7" || tc.Source != "w3c" {
		t.Fatalf("%+v", tc)
	}
	// 未来版本允许追加字段
	if tc, ok := extract(map[string]string{"traceparent": "01-" + tid + "-" + sid + "-00-extra"}); !ok || tc.Sampled {
		t.Fatalf("future version: %+v %v", tc, ok)
	}
	bad := []string{
		"00-00000000000000000000000000000000-" + sid + "-01", // trace id 全 0
		"00-" + tid + "-0000000000000000-01",                 // span id 全 0
		"ff-" + tid + "-" + sid + "-01",                      // 非法版本
		"00-" + tid + "-" + sid + "-01-extra",                // 00 版本不允许多余字段
		"00-" + tid[:31] + "g-" + sid + "-01",                // 非 hex
		"00-" + tid + "-" + sid,                              // 缺 flags
	}
	for _, v := range bad {
		if _, ok := extractW3C(MapCarrier{"traceparent": v}); ok {
			t.Errorf("should reject %q", v)
		}
	}
	// tracestate 含控制字符时丢弃
	if tc, _ := extract(map[string]string{"traceparent": "00-" + tid + "-" + sid + "-01", "tracestate": "a=b\x01"}); tc.TraceState != "" {
		t.Error("bad tracestate accepted")
	}
}

// T-TRACE-02
func TestB3(t *testing.T) {
	tc := mustOK(t, map[string]string{"b3": tid + "-" + sid + "-1-05e3ac9a4f6e3b90"})
	if tc.TraceID != tid || tc.ParentSpanID != sid || !tc.Sampled || tc.Source != "b3" {
		t.Fatalf("%+v", tc)
	}
	tc = mustOK(t, map[string]string{"b3": "a3ce929d0e0e4736-" + sid + "-d"})
	if tc.TraceID != "0000000000000000a3ce929d0e0e4736" || !tc.Debug {
		t.Fatalf("64-bit pad / debug: %+v", tc)
	}
	if _, ok := extract(map[string]string{"b3": "0"}); ok {
		t.Fatal("b3: 0 carries no ids")
	}
	if _, ok := extract(map[string]string{"b3": tid + "-" + sid + "-x"}); ok {
		t.Fatal("bad sampling state")
	}
	tc = mustOK(t, map[string]string{"X-B3-TraceId": tid, "X-B3-SpanId": sid, "X-B3-Sampled": "true"})
	if tc.TraceID != tid || !tc.Sampled {
		t.Fatalf("multi: %+v", tc)
	}
	tc = mustOK(t, map[string]string{"X-B3-TraceId": "A3CE929D0E0E4736", "X-B3-SpanId": sid, "X-B3-Flags": "1"})
	if tc.TraceID != "0000000000000000a3ce929d0e0e4736" || !tc.Debug {
		t.Fatalf("multi 64: %+v", tc)
	}
}

// T-TRACE-03
func TestJaeger(t *testing.T) {
	tc := mustOK(t, map[string]string{"uber-trace-id": "a3ce929d0e0e4736%3A" + sid + "%3A0%3A3"})
	if tc.TraceID != "0000000000000000a3ce929d0e0e4736" || tc.ParentSpanID != sid || !tc.Sampled || !tc.Debug {
		t.Fatalf("%+v", tc)
	}
	tc = mustOK(t, map[string]string{"uber-trace-id": "abc:def:0:0"}) // 短 ID 左补零
	if tc.TraceID != strings.Repeat("0", 29)+"abc" || tc.ParentSpanID != strings.Repeat("0", 13)+"def" || tc.Sampled {
		t.Fatalf("short: %+v", tc)
	}
	for _, v := range []string{"abc:def:0", "xyz:def:0:1", "0:def:0:1"} {
		if _, ok := extract(map[string]string{"uber-trace-id": v}); ok {
			t.Errorf("should reject %q", v)
		}
	}
}

// T-TRACE-04
func TestXRay(t *testing.T) {
	tc := mustOK(t, map[string]string{"X-Amzn-Trace-Id": "Root=1-5759e988-bd862e3fe1be46a994272793;Parent=53995c3f42cd8ad8;Sampled=1"})
	if tc.TraceID != "5759e988bd862e3fe1be46a994272793" || tc.ParentSpanID != "53995c3f42cd8ad8" || !tc.Sampled {
		t.Fatalf("%+v", tc)
	}
	tc, ok := extract(map[string]string{"X-Amzn-Trace-Id": "Root=1-5759e988-bd862e3fe1be46a994272793"})
	if !ok || tc.TraceID == "" {
		t.Fatal("root only")
	}
	if _, ok := extract(map[string]string{"X-Amzn-Trace-Id": "Root=2-5759e988-bd862e3fe1be46a994272793"}); ok {
		t.Fatal("bad version")
	}
}

// T-TRACE-05
func TestDatadog(t *testing.T) {
	tc := mustOK(t, map[string]string{
		"x-datadog-trace-id": "11803532876627986230", "x-datadog-parent-id": "67667974448284343",
		"x-datadog-sampling-priority": "1", "x-datadog-tags": "_dd.p.dm=-1,_dd.p.tid=640cfd8d00000000",
	})
	if tc.TraceID != "640cfd8d00000000a3ce929d0e0e4736" || tc.ParentSpanID != "00f067aa0ba902b7" || !tc.Sampled {
		t.Fatalf("%+v", tc)
	}
	tc = mustOK(t, map[string]string{"x-datadog-trace-id": "11803532876627986230"})
	if tc.TraceID != "0000000000000000a3ce929d0e0e4736" || tc.Sampled {
		t.Fatalf("64-bit: %+v", tc)
	}
}

// T-TRACE-06
func TestSW8(t *testing.T) {
	b := func(s string) string { return base64.StdEncoding.EncodeToString([]byte(s)) }
	v := strings.Join([]string{"1", b("a.b.c123"), b("seg-1"), "3", b("svc"), b("inst"), b("/ep"), b("host:80")}, "-")
	tc := mustOK(t, map[string]string{"sw8": v})
	if tc.TraceID != "a.b.c123" || tc.ParentSpanID != "seg-1.3" || !tc.Sampled || tc.Source != "sw8" {
		t.Fatalf("%+v", tc)
	}
	evil := strings.Join([]string{"1", b("x\ny"), b("s"), "3", b("a"), b("b"), b("c"), b("d")}, "-")
	if _, ok := extract(map[string]string{"sw8": evil}); ok {
		t.Fatal("newline in sw8 trace id accepted")
	}
}

// T-TRACE-07 / 09
func TestRequestIDs(t *testing.T) {
	tc := mustOK(t, map[string]string{"X-Request-ID": "0af7651916cd43dd8448eb211c80319c"})
	if tc.TraceID != "0af7651916cd43dd8448eb211c80319c" || tc.RequestID != tc.TraceID {
		t.Fatalf("hex32: %+v", tc)
	}
	tc = mustOK(t, map[string]string{"X-Correlation-ID": "123e4567-e89b-12d3-a456-426614174000"})
	if tc.TraceID != "123e4567e89b12d3a456426614174000" || tc.RequestID != "123e4567-e89b-12d3-a456-426614174000" {
		t.Fatalf("uuid: %+v", tc)
	}
	tc = mustOK(t, map[string]string{"EagleEye-TraceId": "0bd3e5c2167123456789012345d1a2"})
	if tc.TraceID != "0bd3e5c2167123456789012345d1a2" {
		t.Fatalf("eagleeye: %+v", tc)
	}
	tc = mustOK(t, map[string]string{"WD_REQUEST_ID": "legacy-123"})
	if tc.TraceID != "legacy-123" {
		t.Fatalf("legacy header: %+v", tc)
	}
	for _, evil := range []string{"a\nb", "a b", strings.Repeat("x", 200), "<script>"} {
		if _, ok := extract(map[string]string{"X-Request-ID": evil}); ok {
			t.Errorf("accepted malicious %q", evil)
		}
	}
	if _, ok := extract(map[string]string{}); ok {
		t.Fatal("empty carrier")
	}
}

// T-TRACE-08：优先级，且请求 ID 独立保留
func TestPriority(t *testing.T) {
	tc := mustOK(t, map[string]string{
		"traceparent": "00-" + tid + "-" + sid + "-01", "b3": "1111111111111111-2222222222222222-1",
		"uber-trace-id": "3:4:0:1", "X-Request-ID": "req-42",
	})
	if tc.Source != "w3c" || tc.TraceID != tid || tc.RequestID != "req-42" {
		t.Fatalf("%+v", tc)
	}
	tc = mustOK(t, map[string]string{"b3": "1111111111111111-2222222222222222-1", "uber-trace-id": "3:4:0:1"})
	if tc.Source != "b3" {
		t.Fatalf("%+v", tc)
	}
}

// T-TRACE-10：注入后再提取一致
func TestInjectRoundTrip(t *testing.T) {
	src := Context{TraceID: tid, SpanID: sid, ParentSpanID: "1111111111111111", Sampled: true, TraceState: "k=v", RequestID: "r1"}
	for _, f := range []Format{FormatW3C, FormatB3Single, FormatB3Multi, FormatJaeger} {
		m := MapCarrier{}
		Inject(m, src, f|FormatRequestID)
		got, ok := Extract(m)
		if !ok || got.TraceID != tid || got.ParentSpanID != sid || !got.Sampled || got.RequestID != "r1" {
			t.Errorf("format %d: %+v from %v", f, got, m)
		}
	}
	m := MapCarrier{}
	Inject(m, Context{TraceID: "a.b.c", SpanID: "seg.1", RequestID: "r"}, 0)
	if _, ok := m["traceparent"]; ok || m["x-request-id"] != "r" {
		t.Fatalf("non-w3c inject: %v", m)
	}
	if New().TraceParent() == "" {
		t.Fatal("new context must be w3c")
	}
}

// T-TRACE-11：中间件
func TestMiddleware(t *testing.T) {
	var seen Context
	h := Middleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen, _ = FromContext(r.Context())
	}))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("GET", "/", nil))
	if !seen.IsW3C() || seen.Source != "generated" || rec.Header().Get("X-Request-ID") != seen.TraceID {
		t.Fatalf("generated: %+v %v", seen, rec.Header())
	}
	req := httptest.NewRequest("GET", "/", nil)
	req.Header.Set("traceparent", "00-"+tid+"-"+sid+"-01")
	req.Header.Set("X-Request-ID", "gw-1")
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if seen.TraceID != tid || seen.ParentSpanID != sid || seen.SpanID == sid || rec.Header().Get("X-Request-ID") != "gw-1" {
		t.Fatalf("inherited: %+v %v", seen, rec.Header())
	}
}

// T-TRACE-13：桥接钩子优先
func TestContextExtractorHook(t *testing.T) {
	defer SetContextExtractor(nil)
	ctx := WithContext(context.Background(), Context{TraceID: "own", SpanID: "s", RequestID: "r"})
	SetContextExtractor(func(context.Context) (Context, bool) {
		return Context{TraceID: tid, SpanID: sid, Source: "otel"}, true
	})
	tc, ok := FromContext(ctx)
	if !ok || tc.Source != "otel" || tc.RequestID != "r" {
		t.Fatalf("%+v", tc)
	}
	SetContextExtractor(nil)
	if tc, _ := FromContext(ctx); tc.TraceID != "own" {
		t.Fatalf("%+v", tc)
	}
	if _, ok := FromContext(context.Background()); ok {
		t.Fatal("empty ctx")
	}
}

func TestIDGeneration(t *testing.T) {
	seen := map[string]bool{}
	for i := 0; i < 1000; i++ {
		id := NewTraceID()
		if !isHexN(id, 32) || allZero(id) || seen[id] {
			t.Fatalf("bad id %q", id)
		}
		seen[id] = true
		if s := NewSpanID(); !isHexN(s, 16) {
			t.Fatalf("bad span %q", s)
		}
	}
	c := New().Child()
	if c.ParentSpanID == "" || c.ParentSpanID == c.SpanID {
		t.Fatalf("child: %+v", c)
	}
}

func BenchmarkExtractW3C(b *testing.B) {
	h := http.Header{}
	h.Set("traceparent", "00-"+tid+"-"+sid+"-01")
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		Extract(HeaderCarrier(h))
	}
}
