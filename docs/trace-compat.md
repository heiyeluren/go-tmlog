# 链路追踪 ID 兼容说明（trace 子包）

## 一、v1.0 的 logid 够不够用？

不够。v1 只有一个 `logid`，而且格式是“纳秒时间 + 随机数”的十进制串，存在以下问题：

| 缺口 | 影响 | v1.1 处理 |
|------|------|---------|
| 只有一个 ID，没有 span | 同一请求在多个服务、多次下游调用之间无法区分“哪一跳” | 新增 `span_id`（本服务这一跳）、`ParentSpanID`（上游那一跳） |
| 格式与任何追踪系统都不兼容 | 日志无法与 Jaeger / Zipkin / SkyWalking / 云厂商 APM 的链路关联 | 默认生成 32 位 hex，即 W3C / OpenTelemetry 标准 TraceID |
| 只能“从头里读”，不会“往下游传” | 链路在本服务断掉 | `Inject` 支持 W3C / B3 / Jaeger / X-Request-ID |
| 没有采样标记 | 下游追踪系统无法继承采样决策 | `Sampled` / `Debug` 透传 |
| 网关请求 ID 与链路 ID 混用 | nginx `$request_id`、API 网关 ID 被覆盖 | 独立的 `request_id` 字段 |
| 不校验头内容 | 恶意头（含换行）可伪造日志行 | hex 严格校验，其他 ID 字符白名单 + 长度上限 128 |
| 每行重新生成 logid | 同一请求的多行日志 logid 不一致 | `NewLogger("")` 只生成一次 |

## 二、支持的格式（Extract 优先级从高到低）

| 优先级 | 协议 | 头 | 说明 |
|---|---|---|---|
| 1 | **W3C Trace Context** | `traceparent`、`tracestate` | OpenTelemetry 默认；严格校验版本、全零、长度；`tracestate` 原样透传 |
| 2 | Zipkin B3 单头 | `b3: {trace}-{span}-{sampled}-{parent}` | 64 位 TraceID 左补零成 128 位；`b3: 0` 视为无 ID |
| 3 | Zipkin B3 多头 | `X-B3-TraceId` / `X-B3-SpanId` / `X-B3-ParentSpanId` / `X-B3-Sampled` / `X-B3-Flags` | Istio / Envoy 默认 |
| 4 | Jaeger | `uber-trace-id: {trace}:{span}:{parent}:{flags}` | 兼容 URL 编码的 `%3A`；短 ID 左补零 |
| 5 | AWS X-Ray | `X-Amzn-Trace-Id: Root=1-{8hex}-{24hex};Parent=…;Sampled=…` | Root 拼接为 32 位 hex |
| 6 | Datadog | `x-datadog-trace-id` / `x-datadog-parent-id` / `x-datadog-sampling-priority` / `x-datadog-tags` | 十进制 ID 转 hex；`_dd.p.tid` 提供高 64 位 |
| 7 | Apache SkyWalking | `sw8` | base64 解码，TraceID 不是 hex，原样保留（白名单校验），只提取不注入 |
| 8 | 通用请求 ID | `X-Request-ID`、`X-Correlation-ID`、`X-Trace-Id`、`Request-Id`、`EagleEye-TraceId`（阿里鹰眼）、`WD_REQUEST_ID`（v1 注释中的旧头） | 32 位 hex 直接作 TraceID；UUID 去掉连字符；其他按原样 |

> `WD_REQUEST_ID` 这类带下划线的头名会被 nginx 默认丢弃（`underscores_in_headers off`），新系统建议改用 `X-Request-ID`。
> 头名列表可以通过 `trace.RequestIDHeaders` 追加。

## 三、ID 语义

- **TraceID**：整条链路不变。
- **SpanID**：`Extract` 成功后**为本服务新生成**；上游的 span 放入 `ParentSpanID`。这与 OpenTelemetry 的“每个服务一个 server span”语义一致，下游看到的 parent 就是本服务。
- **RequestID**：优先取 `X-Request-ID` 等头；没有则等于 TraceID。
- **Sampled**：透传上游；本服务作为根（无任何头）时默认 `true`，让使用 ParentBased 采样器的下游跟随。

## 四、日志字段名

| 编码 | 字段 |
|---|---|
| text（v1 兼容） | `[logid=<trace_id> span_id=<span_id> request_id=<request_id> file=… no=… call=…]`，`logid` 名称保持不变 |
| logfmt / json | `trace_id`、`span_id`、`request_id`（与 OpenTelemetry 日志数据模型同名，可被 Loki / ES / 各家 APM 直接关联） |

`request_id` 与 `trace_id` 相同时不重复输出。

## 五、用法

```go
// 入口：HTTP 中间件（提取或生成，并在响应头写回 X-Request-ID）
http.Handle("/", trace.Middleware(handler))

// 业务：从 ctx 取带链路信息的 Logger
log := tmlog.FromContext(r.Context())
log.Noticew("handle", tmlog.String("uri", r.URL.Path))

// 下游 HTTP 调用：透传
tc, _ := trace.FromContext(ctx)
trace.Inject(trace.HeaderCarrier(req.Header), tc, trace.FormatDefault) // W3C + X-Request-ID
// 对接 Zipkin/Istio：trace.FormatW3C|trace.FormatB3Multi

// gRPC metadata / Kafka header：用 trace.MapCarrier
```

### 已接入 OpenTelemetry SDK 的服务

以 SDK 的 span 为准，注册一个桥接钩子即可（tmlog 本身不依赖 OTel）：

```go
trace.SetContextExtractor(func(ctx context.Context) (trace.Context, bool) {
	sc := oteltrace.SpanContextFromContext(ctx)
	if !sc.IsValid() {
		return trace.Context{}, false
	}
	return trace.Context{TraceID: sc.TraceID().String(), SpanID: sc.SpanID().String(),
		Sampled: sc.IsSampled(), Source: "otel"}, true
})
```

## 六、边界

- 本包只负责**ID 的提取、生成、传播与打印**，不做 span 计时、上报和采样计算；需要完整追踪请使用 OpenTelemetry SDK，再用钩子桥接。
- SkyWalking 只提取不注入（`sw8` 需要服务名、实例名等上下文）。
- W3C `baggage` 头暂未处理（属于业务上下文，不是链路 ID）。
