# 第二阶段 TODO 与测试计划（v1.1.0）

> 版本策略：**不使用 `/v2` module 路径**，以 v1.1.0 发布。因此必须对 v1.0.0 严格源码兼容：
> v1 的方法签名、导出类型、变量、常量、函数全部保留（含 v1 的内部导出符号，作为 Deprecated 兼容层）。
> 第一阶段记录见 [phase1-todo.md](phase1-todo.md)。

---

## 一、TODO

### P0 可靠性

| ID | 任务 | 验收 |
|----|------|------|
| R1 | **刷盘模式**：`interval`（默认 1000ms）/ `size`（默认 100KB，附带最长延迟兜底）/ `immediate`（每条直接写） | T-FLUSH-* + 三种模式性能对比 |
| R2 | `FlushOnPanic()`：panic 时记录 FATAL（含 panic 值与调用栈）并刷盘，再继续 panic | T-CRASH-01 |
| R3 | `CloseOnSignal(...)` / `ReopenOnSignal(...)`：SIGTERM 刷盘退出并保持原退出语义；SIGHUP 重开文件配合外部 logrotate | T-CRASH-02/03 |
| R4 | **崩溃安全缓冲（mmap）**：`CrashSafe` 开启后异步缓冲映射到 `<日志>.mmbuf`，进程被 kill -9 后，下次启动自动补写未落盘日志（unix；Windows 回退堆内存并告警） | T-CRASH-04 子进程 kill -9 实测 |
| R5 | 写失败处理：短写重试、退避重试、ENOSPC 触发清理、可选 `FallbackWriter` 兜底、丢失行数计入 Stats | T-FAULT-* 故障注入 |
| R6 | v1 **严格兼容**：恢复 v1 方法签名；结构化字段改用 `Noticew` 等；补回 v1 内部导出符号 | T-COMPAT 编译级核对全部 v1 符号 |
| R7 | CI：GitHub Actions（Linux/macOS/Windows × Go 1.22/stable，vet、race、fuzz、基准门禁） | 工作流文件 + 门禁脚本 |
| R8 | Linux 实测 + 长稳脚本（本地 10 分钟长稳，24 小时脚本交付） | 结果写入 docs/performance.md |

### P1 性能与核心能力

| ID | 任务 | 验收 |
|----|------|------|
| F1 | 抗抢占改造（完成标记 / CPU 分片）：**先评估再决定** | 评估结论写入 docs/design.md |
| F2 | 调用位置按级别开启 `CallerLevels`（如只给 warning 及以上） | T-FUNC-CALLER |
| F3 | 采样限流：每个时间窗口内同级别同消息前 N 条照写，之后每 M 条写 1 条；采样计数进入 Stats / 指标 | T-SAMPLE-* |
| F4 | 敏感信息脱敏：按字段名脱敏 + 消息正则脱敏，内置手机号、身份证、邮箱、银行卡 | T-REDACT-* |
| F5 | 按模块设置级别：`Named("db")`、`SetModuleLevel`、HTTP 接口支持 `module` 参数 | T-MODULE-* |

### P2 生态与体验

| ID | 任务 | 验收 |
|----|------|------|
| E1 | Prometheus 指标：`MetricsHandler()`（无第三方依赖） | T-METRICS |
| E2 | 网络输出 `sink.NetWriter`（TCP/UDP，断线重连、写超时）；每个 Output 可单独设置溢出策略，网络慢不拖累文件输出 | T-SINK-* |
| E3 | 错误增强：error 实现 `%+v` 时额外输出 `<key>_verbose`；`Stack()` 字段；`StackLevels` 自动附加调用栈 | T-ERR-* |
| E4 | Linux 写盘优化：`DropPageCache`（切割关闭时释放 page cache）、`Preallocate`（fallocate 预分配） | Linux 实测 |
| E5 | 压缩：`CompressLevel`、`CompressWorkers` 并行压缩 | T-ROT-COMPRESS-* |
| E6 | 测试工具 `tmlogtest` 子包（类似 zap observer） | T-OBS-* |
| E7 | godoc 示例（example_test.go）、从 v1 / zap / logrus 迁移指南、设计文档、性能文档、CHANGELOG | 文档与代码一致性检查 |

---

## 二、测试计划

所有测试：`go test -race -count=3 ./...` 全绿；Linux 机器上同样执行。

| 组 | 用例 |
|----|------|
| T-FLUSH | 01 interval：未满时间隔到即可见；02 size：达到阈值立即刷、未达阈值由最长延迟兜底；03 immediate：每条调用返回即在文件中；04 BufferSize 自动不小于 2×FlushSize；05 v1 map 配置 `log_flush_mode` / `log_flush_size`（支持 KB/MB 单位）；06 三种模式的吞吐与延迟基准 |
| T-CRASH | 01 FlushOnPanic 记录 panic 与栈并重新 panic；02 CloseOnSignal 收到信号后已刷盘；03 ReopenOnSignal 重开；04 **子进程写入后 kill -9（不刷盘），重启后日志一条不少、顺序正确**；05 部分已刷盘后 kill -9，不重复不丢失；06 mmbuf 损坏/版本不符时安全忽略 |
| T-FAULT | 01 短写重试成功；02 持续 EIO：计数、ErrorHandler、FallbackWriter 收到数据；03 ENOSPC 触发清理；04 慢 Writer 不死锁；05 写失败后恢复继续写 |
| T-COMPAT | 编译级引用 v1.0.0 全部导出符号并核对类型（方法值、函数签名、变量类型），满足 `interface{ Notice(string) }` |
| T-SAMPLE | 01 窗口内前 N 条 + 每 M 条；02 跨窗口重置；03 Fatal 不采样；04 计数准确 |
| T-REDACT | 01 字段名脱敏（大小写不敏感）；02 消息内手机号/身份证/邮箱/银行卡；03 With 预编码字段也脱敏；04 未开启时零开销 |
| T-MODULE | 01 模块级别覆盖与继承；02 运行时修改；03 HTTP 接口；04 嵌套名称 |
| T-METRICS | 输出符合 Prometheus 文本格式、计数与 Stats 一致 |
| T-SINK | 01 TCP 收到全部行；02 服务端断开后自动重连；03 网络输出阻塞时文件输出不受影响（drop 策略） |
| T-ERR | 01 `_verbose` 字段；02 Stack 字段；03 StackLevels |
| T-OBS | 断言级别、消息、字段、过滤 |
| T-PERF | 刷盘模式对比、新功能开销（脱敏、采样、模块级别）、回归门禁；持续压测与长稳 |

---

## 三、执行结果（2026-12-08）

| ID | 状态 | 说明 |
|----|------|------|
| R1 刷盘模式 | ✅ | interval / size / immediate，默认 1000ms，size 默认 100KB；建议值见 usage.md 第二节 |
| R2 FlushOnPanic | ✅ | |
| R3 信号 | ✅ | CloseOnSignal 子进程实测：SIGTERM 退出前已刷盘、退出信号不变 |
| R4 崩溃安全缓冲 | ✅ | 子进程 kill -9 实测：5000 条全部补回、顺序正确、二次启动不重复；Windows 回退 |
| R5 写失败处理 | ✅ | 故障注入测试中发现并修复"短写计入重试导致半行丢失" |
| R6 v1 严格兼容 | ✅ | 恢复 v1 签名，结构化改用 `...w`；补回 v1 内部符号；编译级核对 |
| R7 CI | ✅ | 工作流 + 基准门禁（已用合成 20% 退化验证能拦截）+ 长稳脚本 |
| R8 Linux 实测 | ⚠️ 未完成 | 测试机 172.27.29.162:2222 不可达（防火墙 / WSL2 NAT）；Linux 交叉编译与 vet 通过 |
| F1 抗抢占改造 | ⏸ 评估后不做 | 理由见 design.md 第二节 |
| F2 CallerLevels | ✅ | notice 调用 226ns → 67ns |
| F3 采样 | ✅ | |
| F4 脱敏 | ✅ | 正则加入预检查，未命中 1633ns → 121ns |
| F5 模块级别 | ✅ | |
| E1 指标 | ✅ | |
| E2 网络输出 | ✅ | 网络阻塞时文件输出 5 万条全部写入、业务不被拖慢 |
| E3 错误增强 | ✅ | |
| E4 Linux 写盘优化 | ✅（未实机验证） | 代码与交叉编译通过，待 Linux 实测 |
| E5 压缩 | ✅ | |
| E6 tmlogtest | ✅ | |
| E7 文档 | ✅ | usage / design / performance / migration / CHANGELOG / README / 示例，文档引用的符号自动核对存在 |

### 本阶段测试发现并修复的问题

| 问题 | 发现方式 |
|------|----------|
| 短写被计入重试次数，连续短写导致半行丢失 | T-FAULT-01 |
| 消息正则脱敏未命中时 1633ns | 基准 |
| `ParseSize` 在 32 位平台整数溢出 | linux/386 交叉 vet |
| **清理协程先读活跃文件名再列目录，期间发生切割会压缩/删除正在写入的文件（数据丢失）** | 全量测试偶发超时 → 时序推演 → 钩子构造确定性复现（修复前稳定失败、修复后稳定通过） |
| **交换缓冲时先解封再发布，持有旧指针的写入方可能使同一协程两条日志先后颠倒** | 全量测试 10 遍中 1 次顺序校验失败 → 时序推演 → 不变量单测 |

---

## 四、发布前完整验证（2026-12-08）

| 项 | 结果 |
|---|---|
| gofmt / go vet（linux amd64·arm64·386、windows amd64·arm64、darwin amd64·arm64、freebsd） | ✅ |
| staticcheck（主模块 + benchmarks） | ✅ 0 问题（修复 4 处） |
| 导出符号文档注释 | ✅ 全部具备 |
| `go test -race ./...` 连续 10 遍 | ✅ 0 失败 |
| 重度并发 / 切割 / 崩溃 / 审查回归测试 `-race -count=50` | ✅ |
| `TestAsync_NoLostWakeup` 500 遍 | ✅ |
| Fuzz 30 秒 | ✅ |
| Go 1.22 最低版本（外部链接器）全量 race 测试 | ✅ |
| 持续压测 10 个场景读回校验 | ✅ |
| 示例程序实际运行 | ✅ |
| 覆盖率 | 主包约 86%，子包 86–95% |

### 本轮发现并修复

| 问题 | 来源 |
|---|---|
| 初始备用段未封口：首次交换时合法写入被清零，数据覆盖并导致刷盘永久等待 | 500 遍压力测试卡死 → 诊断计数（登记 5456 > 预留 5394） |
| 发布中的活跃段封口时写入方空转，刷盘方被饿住 | 同上 |
| Close 与写入并发：日志静默丢失；CrashSafe 下写入已解除映射内存导致进程崩溃 | 独立代码审查 |
| 启动清理压缩续写中的当前文件 | 独立代码审查 |
| 崩溃恢复补写成功前清空缓冲；`.mmbuf` 无互斥 | 独立代码审查 |
| ErrorHandler 在内部锁内调用导致重入死锁 | 独立代码审查 |
| 写入持续失败时每条日志卡约 11ms | 重入测试超时 → 新增熔断 |
| 采样窗口重置竞态、MaxAgeDays 溢出、脱敏缺省 Mask panic、关闭后同步输出计数 | 独立代码审查 |

### 仍未完成

- Linux 实机验证（测试机不可达）、24 小时长稳（脚本已提供）、GitHub Actions 实际运行（需推送后触发）。
