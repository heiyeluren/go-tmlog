# go-tmlog

[中文](README.md) | English

A lightweight, high-performance, dependency-free asynchronous logging library for Go.

- **Fast**: zero-allocation hot path (level check, pooled `append` encoding, lock-free reservation into double buffers). On a 14-core machine it sustains roughly 5–8 million lines/s to a real file, which is the disk's limit. In the same file-writing test that is about 2× `zap` with `BufferedWriteSyncer`.
- **Flush modes**: by interval (default 1000 ms), by size (recommended 100 KB), or immediate.
- **Reliable**:
  - a full buffer never deadlocks, and errors are never silently dropped;
  - `Fatal` is flushed synchronously before it returns;
  - `FlushOnPanic`, plus a flush on signal;
  - **crash-safe mmap buffer**: after a `kill -9`, the next start replays the buffered lines;
  - write retries, a circuit breaker and a fallback writer.
- **Rotation**: day, hour or 10-minute periods, combined with a size limit; suffix or rename naming; retention by count and by age; gzip with configurable level and worker count; a symlink to the current file; automatic reopen if the file is removed externally.
- **Ops**: per-module levels, a runtime level HTTP handler, Prometheus metrics, sampling, and redaction of sensitive data (phone, ID card, email, bank card).
- **Ecosystem**: trace-ID propagation compatible with W3C, B3, Jaeger, X-Ray, Datadog, SkyWalking and X-Request-ID; a `log/slog` handler that passes `slogtest`; a network sink; a test observer.
- **Compatible**: source-compatible with v1.0 (`Log_Run`, `NewLogger`, `Notice(string)`). The module path is unchanged.

Requires Go 1.22+.

## Install

```bash
go get github.com/heiyeluren/go-tmlog@latest
```

## Quick start

```go
c, err := tmlog.New(tmlog.Config{
    Outputs: []tmlog.Output{
        {Path: "log/app.log", Levels: tmlog.LevelNotice | tmlog.LevelTrace | tmlog.LevelDebug},
        {Path: "log/app.log.wf", Levels: tmlog.LevelFatal | tmlog.LevelWarning},
    },
    Encoding:  "json",
    FlushMode: tmlog.FlushBySize, FlushSize: 100 << 10,
    CrashSafe: true,
    Rotate:    tmlog.RotateConfig{Cron: tmlog.CronHour, MaxSizeMB: 512, MaxBackups: 72, Compress: true},
})
if err != nil {
    panic(err)
}
defer c.Close()
defer tmlog.FlushOnPanic()
tmlog.SetDefault(c)

log := c.Logger("")                       // a 32-hex trace id is generated once per logger
log.Notice("plain message")
log.Noticew("request done",               // structured fields, zero allocations
    tmlog.String("uri", "/api/v1/user"),
    tmlog.Int("errno", 0),
    tmlog.Duration("cost", 12*time.Millisecond))
```

Levels (bit mask, compatible with v1 `log_level`): `FATAL=1 WARNING=2 NOTICE=4 TRACE=8 DEBUG=16`.
Methods: `Notice(msg)` (v1 signature), `Noticew(msg, fields...)`, `Noticef(format, args...)`, and the same for `Fatal`, `Warning`, `Trace` and `Debug`.
`Fatal` does **not** exit the process.

### With `log/slog`

```go
slog.SetDefault(c.NewSlog())
```

### Tracing

```go
http.Handle("/", trace.Middleware(handler))   // extract or generate trace ids
tmlog.FromContext(r.Context()).Notice("handled") // logs trace_id / span_id
trace.Inject(trace.HeaderCarrier(req.Header), tc, trace.FormatDefault) // propagate downstream
```

### Tests

```go
core, obs := tmlogtest.New(tmlog.Config{})
// ... code under test logs via core ...
if obs.FilterMessage("order created").Len() != 1 { t.Fatal("missing log") }
```

## Flush modes

| Mode | When lines reach the file | Throughput (14 cores, 64 goroutines) |
|---|---|---|
| `FlushByInterval` (default) | every `FlushInterval` (1000 ms), or earlier once `FlushSize` is buffered | ~4.6–5.9 M lines/s |
| `FlushBySize` | once `FlushSize` (100 KB) is buffered; `FlushInterval` acts as a maximum delay | ~5.0 M lines/s |
| `FlushImmediate` | one `write` syscall per line | ~0.21–0.26 M lines/s |

Recommended values:
- `FlushInterval`: 200–1000 ms.
- `FlushSize`: 100 KB, or 256 KB–1 MB for high throughput.
- `BufferSize`: at least 2×`FlushSize`.
- Turn on `CrashSafe` in production.

## Documentation

All of these are in Chinese:

| | |
|---|---|
| [docs/usage.md](docs/usage.md) | Usage, flush modes, configuration keys, behavior changes since v1.0 |
| [docs/design.md](docs/design.md) | Architecture and design decisions |
| [docs/performance.md](docs/performance.md) | Benchmarks and comparisons |
| [docs/migration.md](docs/migration.md) | Migrating from v1.0, zap, logrus |
| [docs/trace-compat.md](docs/trace-compat.md) | Trace ID compatibility |
| [CHANGELOG.md](CHANGELOG.md) | Changes |
| [CONTRIBUTING.md](CONTRIBUTING.md) | How to build, test and benchmark |

API reference: `go doc github.com/heiyeluren/go-tmlog`, or browse the package on pkg.go.dev.

## License

See [LICENSE](LICENSE).
