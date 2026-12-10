// Package tmlog 是一个轻量、高性能、零第三方依赖的 Go 异步日志库。
//
// tmlog is a lightweight, high-performance, dependency-free asynchronous logging library for Go:
// zero-allocation structured logging, lock-free asynchronous buffering with selectable flush modes,
// built-in rotation/retention/compression, crash-safe buffering, trace-ID propagation and a log/slog handler.
//
// # 快速开始
//
//	c, err := tmlog.New(tmlog.Config{
//		Outputs: []tmlog.Output{
//			{Path: "log/app.log", Levels: tmlog.LevelNotice | tmlog.LevelTrace | tmlog.LevelDebug},
//			{Path: "log/app.log.wf", Levels: tmlog.LevelFatal | tmlog.LevelWarning},
//		},
//		Rotate: tmlog.RotateConfig{Cron: tmlog.CronDay, MaxBackups: 7, Compress: true},
//	})
//	if err != nil {
//		panic(err)
//	}
//	defer c.Close()
//	tmlog.SetDefault(c)
//
//	log := c.Logger("") // 自动生成一次 logid（32 位 hex，W3C TraceID 格式）
//	log.Notice("plain message")
//	log.Noticew("request done", tmlog.String("uri", "/api"), tmlog.Duration("cost", d))
//
// v1.0 的写法（Log_Start / Log_Run + NewLogger + Notice(string)）保持源码兼容。
//
// # 刷盘模式
//
// 日志先进入内存缓冲，再由后台批量写入文件：
//
//   - FlushByInterval（默认）：每 FlushInterval（默认 1000ms）刷一次，缓冲达到 FlushSize 时提前刷；
//   - FlushBySize：缓冲达到 FlushSize（默认 100KB）时刷，FlushInterval 兜底；
//   - FlushImmediate：每条日志直接写入文件（吞吐约为异步模式的 1/25）。
//
// 开启 Config.CrashSafe 后缓冲映射到 <日志>.mmbuf，进程被 kill -9 后重启自动补写（unix）。
//
// # 主要能力
//
//   - 级别：位掩码（与 v1 log_level 一致），运行时可调；Logger.Named + Core.SetModuleLevel 按模块设置。
//   - 编码：text（v1 格式）/ logfmt / json；强类型 Field，常用调用零分配。
//   - 可靠性：缓冲满策略（阻塞 / 丢弃 / 只丢低级别）、Fatal 同步落盘、写失败重试与熔断、FallbackWriter、
//     FlushOnPanic、CloseOnSignal、ReopenOnSignal。
//   - 切割：RotateConfig（天 / 小时 / 10 分钟 + 大小、保留、压缩），也可单独使用 RotatingFile。
//   - 运维：LevelHandler、MetricsHandler（Prometheus）、SamplingConfig、RedactConfig（脱敏）。
//   - 生态：子包 trace（链路 ID 兼容 W3C / B3 / Jaeger / X-Ray / Datadog / SkyWalking / X-Request-ID）、
//     sink（网络输出）、tmlogtest（测试断言）；Core.SlogHandler 适配标准库 log/slog。
//
// 完整说明见仓库 docs/usage.md，设计见 docs/design.md，性能见 docs/performance.md。
package tmlog
