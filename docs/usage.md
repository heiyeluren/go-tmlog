# go-tmlog v1.1 使用说明

> 适用版本：v1.1.0（module 路径不变：`github.com/heiyeluren/go-tmlog`）。
> v1.0.0 的代码无需修改即可升级；行为变化见[第十一节](#十一升级到-v11-的行为变化)。
> 设计原理见 [design.md](design.md)，性能数据见 [performance.md](performance.md)，迁移指南见 [migration.md](migration.md)。

## 一、快速开始

### 1.1 v1 写法（照常可用）

```go
conf := map[string]string{
    "log_notice_file_path":  "log/app.log",
    "log_debug_file_path":   "log/app.log",
    "log_trace_file_path":   "log/app.log",
    "log_fatal_file_path":   "log/app.log.wf",
    "log_warning_file_path": "log/app.log.wf",
    "log_cron_time":         "day",
    "log_level":             "31",
}
if err := tmlog.Log_Start(conf); err != nil { // 能拿到配置 / 文件错误；Log_Run 仍可用
    panic(err)
}
defer tmlog.Log_Close()       // 退出前刷盘
defer tmlog.FlushOnPanic()    // panic 时先记录并刷盘

l := tmlog.NewLogger("")      // logid 自动生成一次，后续每行一致
l.Notice("[clientip=10.5.0.108 errno=0]")
```

### 1.2 v1.1 写法

```go
c, err := tmlog.New(tmlog.Config{
    Outputs: []tmlog.Output{
        {Path: "log/app.log", Levels: tmlog.LevelNotice | tmlog.LevelTrace | tmlog.LevelDebug},
        {Path: "log/app.log.wf", Levels: tmlog.LevelFatal | tmlog.LevelWarning},
    },
    Encoding:  "json",
    FlushMode: tmlog.FlushBySize, FlushSize: 100 << 10, // 见第二节
    CrashSafe: true,                                    // 进程崩溃不丢缓冲中的日志
    Rotate:    tmlog.RotateConfig{Cron: tmlog.CronHour, MaxSizeMB: 512, MaxBackups: 72, Compress: true},
    Fields:    []tmlog.Field{tmlog.String("app", "user-svc")},
})
if err != nil {
    panic(err)
}
defer c.Close()
tmlog.SetDefault(c)

log := c.Logger("").With(tmlog.String("uid", "42"))            // With 预编码
log.Noticew("login", tmlog.Duration("cost", d), tmlog.Err(err)) // 带字段用 ...w 方法，零分配
log.Notice("plain message")                                      // v1 签名不变
log.Noticef("legacy %s", s)                                      // 级别关闭时不格式化
```

日志方法：

| 方法 | 说明 |
|---|---|
| `Fatal/Warning/Notice/Trace/Debug(msg string)` | v1 签名，完全兼容 |
| `Fatalw/Warningw/Noticew/Tracew/Debugw(msg string, fields ...Field)` | 带强类型字段（w = with） |
| `Fatalf/Warningf/Noticef/Tracef/Debugf(format, args...)` | 格式化 |
| `Log(level, msg, fields...)` | 指定级别 |

> Fatal 不会退出进程（与 v1 一致），默认在返回前同步落盘。

## 二、刷盘模式（重点）

日志先写入内存缓冲，再由后台批量写入文件。三种模式：

| 模式 | 什么时候写入文件 | 适用场景 | 性能（14 核，64 协程，写文件） |
|---|---|---|---|
| **`FlushByInterval`（默认）** | 每 `FlushInterval`（默认 **1000ms**）一次；缓冲达到 `FlushSize`（默认缓冲的一半，即 128KB）时提前写 | 绝大多数服务 | ≈460–590 万条/秒 |
| `FlushBySize` | 缓冲达到 `FlushSize`（默认 **100KB**）时写；流量很小时由 `FlushInterval`（默认 1000ms）兜底 | 流量大、希望按批写盘 | ≈500–510 万条/秒 |
| `FlushImmediate` | 每条日志直接写入文件（一次 write 系统调用） | 低流量的审计日志、必须实时可见的场景 | ≈21 万条/秒（**慢约 25 倍**） |

无论哪种模式，缓冲写满都会立即刷盘，不会因为模式而卡住写入。

### 建议值

| 参数 | 默认 | 建议 | 说明 |
|---|---|---|---|
| `FlushInterval` | 1000ms | 200ms–1000ms | 越小，日志越快可见、进程崩溃时丢得越少（若未开 CrashSafe）；太小会增加系统调用次数 |
| `FlushSize` | interval：缓冲一半（128KB）；size：100KB | **100KB**；高吞吐 256KB–1MB | 越大批量越大、吞吐越高；1MB 时 p99 延迟最低 |
| `BufferSize` | 256KB | ≥ 2×FlushSize；高吞吐 1MB–4MB | 自动保证不小于 2×FlushSize；每个输出占用 2×BufferSize 内存 |
| `Fsync` | `FsyncNone` | 一般不改；防断电用 `FsyncInterval` | `FsyncAlways` 每批 fsync，最安全也最慢 |
| `CrashSafe` | 关 | 建议生产开启 | 开启几乎无性能损失，见第三节 |

不同需求的推荐组合：

| 需求 | 配置 |
|---|---|
| 通用服务（默认） | `FlushByInterval` + 1000ms |
| 日志尽快可见 | `FlushByInterval` + `FlushInterval: 200ms` |
| 高吞吐（每秒数十万条以上） | `FlushBySize` + `FlushSize: 1MB` + `BufferSize: 4MB` |
| 进程崩溃不丢 | 任一异步模式 + `CrashSafe: true`（推荐），或 `FlushImmediate` |
| 机器断电不丢 | `FlushImmediate` + `FsyncAlways`（极慢，仅限审计等极低流量） |

配置文件写法：

```ini
log_flush_mode  = size      # interval（默认）| size | immediate
log_flush_size  = 100KB     # 支持 KB / MB / 字节数
log_flush_timer = 1000      # 毫秒
log_buffer_size = 262144    # 字节
```

## 三、可靠性

| 能力 | 用法 | 说明 |
|---|---|---|
| 退出刷盘 | `defer c.Close()` / `defer tmlog.Log_Close()` | 把缓冲全部写出 |
| panic 刷盘 | `defer tmlog.FlushOnPanic()` | 记录一条 FATAL（含 panic 值与调用栈）并刷盘，再继续 panic；每个协程入口都需要 defer |
| 信号刷盘 | `stop := tmlog.CloseOnSignal()` | 收到 SIGTERM / SIGINT 时刷盘关闭，再按原信号退出（退出码不变），适合容器 |
| 配合外部 logrotate | `tmlog.ReopenOnSignal()` 或 `c.Reopen()` | 收到 SIGHUP 时重开文件 |
| **崩溃安全缓冲** | `CrashSafe: true` | 缓冲映射到 `<日志>.mmbuf`；进程被 kill -9、OOM、未恢复的 panic 后，下次启动自动补写。只防进程崩溃，不防断电；语义为"至少一次"；仅 unix，Windows 自动回退并告警。详见下文 |
| 写失败重试 | 自动 | 短写继续写；出错重试 2 次（1ms、10ms）；ENOSPC 先清理历史文件再重试 |
| 写失败熔断 | 自动 | 一次写失败后的 1 秒内，后续写入只尝试一次、不再退避，避免磁盘故障时每条日志都卡约 11ms；写成功后立即恢复 |
| 兜底输出 | `FallbackWriter: os.Stderr` | 重试后仍失败的日志写到这里；计入 `Stats().Lost` |
| 缓冲满策略 | `Overflow` | `OverflowBlock`（默认，不丢）/ `OverflowDrop`（最多等 1ms 后丢弃并计数）/ `OverflowDropLow`（只丢 notice/trace/debug） |
| Fatal 同步落盘 | 默认开 | `AsyncFatal: true` 关闭 |
| 错误回调 | `ErrorHandler` | 由独立协程异步调用，可以在回调里再写日志（不会死锁）；积压超过 1024 条时丢弃并计入 `c.ErrorsDropped()`；`Close` 会等已投递的回调执行完 |

### 崩溃安全缓冲的细节

- 每个文件输出一个 `.mmbuf` 文件（例如 `app.log.mmbuf`、`app.log.wf.mmbuf`），大小约 2×BufferSize + 4KB，与日志放在同一目录，**不要删除或纳入日志采集**。清理逻辑不会处理它。
- 一个 `.mmbuf` 同一时刻只能被一个实例使用（加了文件锁）：同一进程里对同一路径创建第二个 Core、或多个进程写同一日志文件时，后来者会自动禁用 CrashSafe，并通过 ErrorHandler 告警。
- 启动时先把遗留数据写入日志并 fsync，成功后才重置缓冲；若补写失败，原文件改名为 `.mmbuf.failed.<时间戳>` 保留，可在修复磁盘问题后用同一路径的 Core 手动恢复（把该文件改回 `.mmbuf` 后启动即可）。
- `Stats().Recovered` 为启动时补写的行数，`Debug: true` 时还会通过 ErrorHandler 输出一条恢复提示。

### 关闭语义

`Close()` 先把缓冲中的日志全部写出并关闭文件，之后的写入计入 `Stats().Dropped`。与 `Close()` 并发进行的写入，要么被写出、要么计入 Dropped，不会出现无记录的丢失。

## 四、日志切割

```go
Rotate: tmlog.RotateConfig{
    Cron:          tmlog.CronHour,  // day / hour / ten（10 分钟）/ none（只按大小）
    Mode:          tmlog.RotateSuffix, // suffix（v1 行为）/ rename（固定写 x.log，切割时改名）
    MaxSizeMB:     512,             // 同一时间段内超过则切出 .1 .2
    MaxBackups:    72,              // 保留历史文件数
    MaxAgeDays:    7,               // 保留天数
    Compress:      true,            // gzip
    CompressLevel: 1,               // 1 最快 ~ 9 最小，0 为默认 6；日志量大时建议 1
    CompressWorkers: 2,             // 并行压缩
    Symlink:       true,            // suffix 模式：x.log → 当前文件
    ReopenCheck:   5 * time.Second, // 文件被外部删除/改名后自动重开
    DropPageCache: true,            // Linux：切割时释放旧文件页缓存
    Preallocate:   true,            // Linux：预分配 MaxSize 空间
}
```

| 文件名 | suffix 模式 | rename 模式 |
|---|---|---|
| day | `x.log.20261208` | 写 `x.log`，切割为 `x.log.20261208` |
| hour | `x.log.20261208_15` | `x.log.20261208_15` |
| ten | `x.log.20261208_1530` | `x.log.20261208_1530` |
| none | `x.log`、`x.log.1`、`x.log.2`…（序号越大越新） | `x.log.20261208_153005` |

语义：

- 时间边界用本地时区计算，非整点时区与夏令时均正确；时钟回拨不会切回旧文件。
- 日志在刷盘时写入文件；每个时间边界前约 10ms 会主动刷盘，因此只有边界前约 10ms 内的日志可能落入下一时间段（只会延后、不会提前）。
- 清理只处理严格符合命名规则的文件，不会误删 `x.log.bak`、`x.log.wf.*`、`*.mmbuf` 等。
- 历史文件清理在文件首次打开后才开始（单独使用 `RotatingFile` 时，即第一次 Write 或 Reopen 之后）。
- **一个日志文件只能由一个进程写入**。多个进程写同一路径时，各自的切割与清理会互相干扰；请为每个进程使用不同的文件名（例如带上 pid 或实例名）。
- gzip 单协程约 100–200MB/s；日志量超过压缩速度时，超出保留数的文件会在压缩前被删除。

## 五、结构化、编码与调用位置

| 配置 | 说明 |
|---|---|
| `Encoding` | `text`（v1 格式，默认）/ `logfmt` / `json` |
| `TimeFormat` | `TimeV1` / `TimeMilli` / `TimeRFC3339Milli` / `TimeUnixMilli` |
| `DisableCaller` | 关闭 `file/no/call` |
| `CallerLevels` | 只给这些级别输出调用位置，如 `LevelFatal\|LevelWarning`（取调用位置约 +160ns/条） |
| `StackLevels` | 这些级别自动附加 `stack` 字段 |
| `MaxMessageBytes` | 单条消息上限（默认 1MB），超出截断并标记 |

字段：`String Int Int64 Uint64 Float64 Bool Duration Time Err NamedErr Stringer Any Stack`。
实现了 `%+v` 的 error（如 pkg/errors）会额外输出 `<key>_verbose`（通常含调用栈）。
消息中的换行等控制字符会被转义，一条日志只占一行。

## 六、运维能力

### 6.1 模块级别

```go
db := log.Named("db")                    // 附带 logger=db
c.SetModuleLevel("db", tmlog.LevelAll)   // 只给 db 开 debug
c.ResetModuleLevel("db")                 // 恢复沿用全局级别
```

按完整名称精确匹配（`db.query` 不继承 `db` 的设置）。

### 6.2 运行时调级别（内网管理端口）

```go
mux.Handle("/debug/loglevel", c.LevelHandler())
// curl -X PUT 'host/debug/loglevel?level=fatal|warning'
// curl -X PUT 'host/debug/loglevel?module=db&level=debug'
// curl -X PUT 'host/debug/loglevel?module=db&level=inherit'
```

### 6.3 Prometheus 指标

```go
mux.Handle("/metrics/tmlog", c.MetricsHandler())
```

`tmlog_lines_total`、`tmlog_bytes_total`、`tmlog_dropped_total`、`tmlog_lost_total`、`tmlog_write_errors_total`、`tmlog_flushes_total`、`tmlog_rotations_total`、`tmlog_recovered_total`、`tmlog_sampled_total`、`tmlog_level_mask`、`tmlog_module_level_mask`。建议对 dropped / lost / write_errors 的增长告警。程序内也可用 `c.Stats()`、`c.Sampled()`。

### 6.4 采样限流

```go
Sampling: &tmlog.SamplingConfig{Tick: time.Second, First: 100, Thereafter: 100},
```

每秒内同级别同消息前 100 条照写，之后每 100 条写 1 条；默认只对 notice/trace/debug 生效，fatal/warning 不采样。窗口按 Tick 的整数倍对齐（如每个整秒）。

### 6.5 敏感信息脱敏

```go
Redact: &tmlog.RedactConfig{
    Keys:     map[string]tmlog.Masker{"password": nil, "phone": tmlog.MaskPhone}, // 按字段名，nil 即 ******
    Patterns: []tmlog.RedactPattern{tmlog.RedactPhone, tmlog.RedactIDCard, tmlog.RedactEmail},
},
```

- 字段名脱敏不区分大小写，同样作用于 `With` 预编码字段与 slog 属性。
- 模式脱敏作用于消息和字符串字段值，适合 v1 把 kv 拼在消息里的写法；内置手机号（138\*\*\*\*5678）、身份证（110101\*\*\*\*\*\*\*\*1234）、邮箱（a\*\*\*@x.com）、银行卡（`RedactBankCard`，可能误伤 16–19 位的长数字，按需开启）。
- 自定义：`tmlog.MaskMiddle(保留前, 保留后)`，或自定义 `RedactPattern{Re, Mask, Quick}`。

### 6.6 网络输出

```go
drop := tmlog.OverflowDrop
Outputs: []tmlog.Output{
    {Path: "log/app.log"},
    {Writer: sink.NewNetWriter("tcp", "127.0.0.1:5170"), Overflow: &drop}, // 网络慢只丢这一路
},
```

`sink.NetWriter` 支持 tcp / udp / unix，断线指数退避重连、写超时；UDP 按行切分数据报。Kafka、Loki 需要第三方客户端，未内置。

## 七、链路追踪与 slog

- 链路追踪：`trace.Middleware`、`tmlog.FromContext(ctx)`、`trace.Inject`，兼容 W3C / B3 / Jaeger / X-Ray / Datadog / SkyWalking / X-Request-ID，详见 [trace-compat.md](trace-compat.md)。
- slog：`slog.SetDefault(c.NewSlog())`，通过官方 `slogtest`。级别映射：Error→FATAL、Warn→WARNING、Info→NOTICE、(-4,0)→TRACE、≤-4→DEBUG。

## 八、单独使用 RotatingFile

`RotatingFile` 实现了 `io.WriteCloser`，可以作为任何库（包括标准库 `log`、zap、zerolog）的输出：

```go
rf, err := tmlog.NewRotatingFile("log/app.log", tmlog.RotateConfig{Cron: tmlog.CronDay, MaxBackups: 7, Compress: true})
if err != nil { panic(err) }
defer rf.Close()
log.SetOutput(rf)
```

注意：单独使用时，`RotateConfig.OnError` 在切割文件的内部锁内被同步调用，回调里不要再写同一个 `RotatingFile`（经由 Core 使用时没有此限制）。

## 九、单元测试中断言日志

```go
core, obs := tmlogtest.New(tmlog.Config{})
svc := NewService(core.Logger(""))
svc.Do()
if obs.FilterMessage("order created").FilterField("id", 7).Len() != 1 {
    t.Fatal("missing log")
}
```

## 十、配置项一览（v1 map / tmconfig 文件）

| key | 取值 | 默认 |
|---|---|---|
| `log_notice/debug/trace/fatal/warning_file_path` | 路径（必填，同一路径自动合并） | — |
| `log_cron_time` | day / hour / ten / none | hour |
| `log_rotate_mode` | suffix / rename | suffix |
| `log_max_size_mb` / `log_max_backups` / `log_max_age_days` | 整数 | 0（不限） |
| `log_compress` / `log_compress_level` / `log_compress_workers` | 0/1、1–9、整数 | 0、6、1 |
| `log_symlink` / `log_reopen_check_ms` | 0/1、毫秒 | 0 |
| `log_drop_page_cache` / `log_preallocate` | 0/1（Linux） | 0 |
| `log_level` | 掩码或名称：`31`、`fatal\|warning`、`>=notice` | 31 |
| `log_encoding` / `log_time_format` | text/logfmt/json、v1/ms/rfc3339ms/unixms | text、随编码 |
| `log_flush_mode` / `log_flush_timer` / `log_flush_size` | interval/size/immediate、毫秒、容量 | interval、1000、见第二节 |
| `log_buffer_size` / `log_chan_buff_size` | 字节 / v1 条数（×256 换算为字节） | 262144 |
| `log_overflow` / `log_fsync` | block/drop/drop_low、none/interval/always | block、none |
| `log_crash_safe` / `log_fallback` | 0/1、stderr/none | 0、none |
| `log_add_caller` / `log_caller_levels` / `log_stack_levels` | 0/1、级别、级别 | 1、全部、无 |
| `log_sample_first` / `log_sample_thereafter` / `log_sample_tick_ms` / `log_sample_levels` | 整数（first>0 开启） | 关 |
| `log_redact_keys` / `log_redact_patterns` | 逗号分隔字段名 / phone,idcard,email,bankcard | 关 |
| `log_async_fatal` / `log_max_msg_bytes` / `log_id_style` / `log_debug_open` | 0/1、字节、hex/legacy、0/1 | 0、1MB、hex、0 |

## 十一、升级到 v1.1 的行为变化

| 项 | v1.0 | v1.1 |
|---|---|---|
| 缓冲写满 | 业务协程永久卡死 | 默认等待写出；可配丢弃策略 |
| 调试输出 | 每条日志都往 stdout 打调试块 | 只在 `log_debug_open=1` 时输出库内部事件到 stderr |
| 文件打不开 / 目录不存在 | 静默丢日志 | 自动创建目录；仍失败则返回错误 |
| 未调用 Log_Run 就打日志 | panic | 回退输出到 stderr |
| `NewLogger("")` 的 logid | 每行重新生成，十进制 | 只生成一次，32 位 hex；`log_id_style=legacy` 保持旧格式 |
| 缺少数值配置 | 当作 0（`log_level` 缺失则什么都不打） | 使用默认值 |
| 配置值非法 | 静默使用错误值 | 返回带 key 名的错误 |
| `log_flush_timer=0` | CPU 空转 100% | 使用默认 1000ms |
| 消息中的换行 | 原样写入 | 转义为 `\n`（防日志注入） |
| Fatal | 异步 | 默认同步落盘 |
| 写文件方式 | `O_WRONLY + Seek` | `O_APPEND` |
| v1 内部符号（`G_Log_V`、`Log_Init` 等） | 实际状态 | 保留为兼容层，不再反映运行状态 |
| 文件名、text 行格式 | — | 不变 |
