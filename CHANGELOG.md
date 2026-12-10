# 更新日志

## v1.1.0（2026-12-10）

module 路径不变，对 v1.0.0 源码兼容。

### 新增

- **刷盘模式**：`FlushByInterval`（默认 1000ms）/ `FlushBySize`（默认 100KB，1s 兜底）/ `FlushImmediate`；配置 `log_flush_mode`、`log_flush_size`（支持 KB/MB）。
- **崩溃安全缓冲** `CrashSafe`：mmap 缓冲，kill -9 后重启自动补写（unix）。
- `FlushOnPanic`、`CloseOnSignal`、`ReopenOnSignal`、`Core.Reopen`、`Core.Rotate`。
- ErrorHandler 改为异步调用（可在回调中写日志）、`Core.ErrorsDropped`；写失败熔断。
- 写失败重试（短写续写、退避重试、ENOSPC 触发清理）、`FallbackWriter`、`Stats().Lost` / `Recovered`。
- 强类型字段与 `Noticew` 等 `...w` 方法、`With` 预编码、`Noticef` 等延迟格式化。
- 编码：text（v1 格式）/ logfmt / json，防日志注入，超长截断。
- `Logger.Named` 与按模块设置级别、`LevelHandler`（支持 module 参数）。
- 采样限流 `Sampling`、敏感信息脱敏 `Redact`（字段名 + 内置手机号/身份证/邮箱/银行卡模式）。
- `CallerLevels`、`StackLevels`、`Stack` 字段、error `%+v` 的 `_verbose` 字段。
- Prometheus 指标 `MetricsHandler`。
- 日志切割重写：时间 + 大小、suffix / rename 模式、保留数 / 天数、gzip（级别、并行）、符号链接、inode 检测重开、Linux `DropPageCache` / `Preallocate`。
- `trace` 子包：W3C / B3 / Jaeger / X-Ray / Datadog / SkyWalking / X-Request-ID 提取与注入、HTTP 中间件、OpenTelemetry 桥接。
- `slog.Handler` 适配（通过 slogtest）。
- `sink.NetWriter`（TCP/UDP/unix，断线重连）；`Output.Overflow` 按输出设置溢出策略。
- `tmlogtest` 测试工具；godoc 示例。
- `benchmarks/`：横向对比与 `cmd/loadtest` 持续压测（读回校验）；CI 工作流、基准门禁与长稳脚本。

### 开发过程中由测试发现并修复（未发布版本内）

- 异步缓冲：段换出又换回的 ABA 唤醒丢失；段重置顺序竞态；交换时"先解封再发布"导致同一协程日志偶发颠倒；丢弃策略在 CPU 饱和时刷盘被饿住。
- 切割：夏令时下一小时边界早于当前时间；`cron=none` 首文件不清理；压缩改变 mtime 导致删错文件；**清理与切割并发时可能压缩/删除正在写入的文件**。
- 写入：短写被计入重试次数导致半行丢失；`ParseSize` 在 32 位平台溢出。
- 独立代码审查发现：`Close` 与写入并发时日志静默丢失（CrashSafe 下可能写入已解除映射的内存导致崩溃）；启动清理可能压缩续写中的当前文件；崩溃恢复在补写成功前清空缓冲；`.mmbuf` 无互斥；ErrorHandler 在内部锁内调用导致重入死锁；采样窗口重置竞态；`MaxAgeDays` 溢出；脱敏模式缺省 Mask 时 panic；关闭后同步输出计数不准。
- 初始备用段未封口：首次交换时的合法写入被清零，导致数据覆盖与刷盘永久等待。
- 写入持续失败时每条日志卡约 11ms（新增 1 秒熔断）。

### 修复（v1.0.0 中的缺陷）

- 队列达到 90% 时业务协程永久卡死（nil channel）。
- 每条日志无条件向 stdout 打印调试信息。
- 错误全部被丢弃：目录不存在时静默丢日志、配置非法时使用错误值。
- 未调用 `Log_Run` 打日志 panic；重复调用 `Log_Run` 并发写 map 崩溃。
- `log_flush_timer=0` 时 CPU 空转；每 ≤2 条 fsync 一次导致吞吐极低。
- logid 每行重新生成、每次新建随机源。
- tmconfig：include 循环导致栈溢出、`path` 换为 `filepath`、错误不带位置、`GetAll` 暴露内部 map。

### 行为变化

见 [docs/usage.md 第十一节](docs/usage.md#十一升级到-v11-的行为变化)。

## v1.0.0

初始版本。
