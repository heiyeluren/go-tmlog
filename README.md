中文 | [English](README.en.md)

【目录】

 - 高性能Go日志库 - go-tmlog
 - 高性能配置文件解析库 - tmconfig



<br />

# 高性能Go日志库 - go-tmlog


### go-tmlog是什么
tmlog 是一个使用 Go 语言开发的轻量、高性能、零第三方依赖的异步日志库。当前版本 **v1.1.0**（module 路径不变，对 v1.0.0 源码兼容）。

- **高性能**：级别前置、sync.Pool + append 编码、无锁预留式异步缓冲，常用调用零分配；14 核写文件持续 500 万–790 万条/秒（受磁盘上限约束）
- **刷盘模式**：按时间（默认 1000ms）/ 按容量（推荐 100KB）/ 实时，详见 [docs/usage.md](docs/usage.md#二刷盘模式重点)
- **可靠**：缓冲满不卡死、错误不静默、Fatal 同步落盘、`FlushOnPanic`、信号刷盘、**崩溃安全缓冲（kill -9 后重启补写）**、写失败重试与兜底输出
- **日志切割**：天/小时/10 分钟 + 按大小、suffix / rename 模式、保留份数/天数、gzip（级别与并行可配）、符号链接、外部删除自动重开
- **结构化**：强类型字段、`With` 预编码、text（v1 格式）/ logfmt / json，防日志注入
- **运维**：模块级别、运行时调级别、Prometheus 指标、采样限流、敏感信息脱敏
- **生态**：链路追踪（W3C / B3 / Jaeger / X-Ray / Datadog / SkyWalking / X-Request-ID）、`log/slog`、网络输出、`tmlogtest` 测试工具

<br />

### Go版本要求
Go >= 1.22

<br />

### go-tmlog 使用

v1 写法照常可用：

```go
conf := map[string]string{
    "log_notice_file_path":  "log/heiyeluren.log",
    "log_debug_file_path":   "log/heiyeluren.log",
    "log_trace_file_path":   "log/heiyeluren.log",
    "log_fatal_file_path":   "log/heiyeluren.log.wf",
    "log_warning_file_path": "log/heiyeluren.log.wf",
    "log_cron_time":         "day",
    "log_level":             "31",
    "log_flush_mode":        "size",   // 可选：按容量刷盘
    "log_flush_size":        "100KB",
}
if err := tmlog.Log_Start(conf); err != nil {
    panic(err)
}
defer tmlog.Log_Close()
defer tmlog.FlushOnPanic()

l := tmlog.NewLogger("")
l.Notice("[clientip=10.5.0.108 errno=0]")
l.Warningw("slow request", tmlog.Duration("cost", cost), tmlog.String("uri", uri))
```

### 文档

| 文档 | 内容 |
|---|---|
| [docs/usage.md](docs/usage.md) | 使用说明、刷盘模式与建议值、配置项、行为变化 |
| [docs/design.md](docs/design.md) | 设计原理、关键取舍 |
| [docs/performance.md](docs/performance.md) | 性能数据与对比 |
| [docs/migration.md](docs/migration.md) | 从 v1.0 / zap / logrus 迁移 |
| [docs/trace-compat.md](docs/trace-compat.md) | 链路追踪兼容 |
| [CHANGELOG.md](CHANGELOG.md) | 更新日志 |
| [CONTRIBUTING.md](CONTRIBUTING.md) | 构建、测试、基准与提交要求 |
| [README.en.md](README.en.md) | English README |
| [example/tmlog/main.go](example/tmlog/main.go) | 完整示例 |

<br />

## go-tmlog 详细说明

### - [go-tmlog使用说明](https://github.com/heiyeluren/go-tmlog/blob/master/docs/tmlog-usage.md)


<br />

# 高性能配置文件解析库 - tmconfig

### [tmconfig使用说明文档](https://github.com/heiyeluren/go-tmlog/blob/master/docs/tmconfig-usage.md)

### [tmconfig源码](https://github.com/heiyeluren/go-tmlog/blob/master/tmconfig/tmconfig.go)


<br />
<br />

## 问题反馈和联系

- go-tmlog 技术交流

go-tmlog 目前在360公司部分线上项目在使用，当然多多稍稍也少不了一些问题和 bug，欢迎大家一起共创，或者直接提交 PR 等等。
有问题或者想要交流可以添加如下微信：
（如无法看到图片，请手工添加微信： xiehualiang）

<img src=https://raw.githubusercontent.com/heiyeluren/XMM/main/docs/img/xmm-wx.png width=30% />




