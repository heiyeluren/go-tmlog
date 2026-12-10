> 版本说明：本文档中的"v2"是第一阶段的内部代号。最终发布策略为**不改 module 路径、以 v1.1.0 发布**，见 [phase2-todo.md](phase2-todo.md)。
> 第一阶段使用的 `Notice(msg, fields...)` 变参写法已在第二阶段改为 `Noticew`，以保持 v1 签名兼容。

# go-tmlog v2（审计版）TODO 与测试计划

> 范围：一次性实现路线图 v1.1 → v2.0；v2.x（采样、指标导出、OTel 独立模块等）不在本版范围。
> 原则：核心零第三方依赖、零反射热路径；v1 API 源码级兼容（`Log_Run` / `NewLogger` / `Notice` 等照常编译运行）。
> 分支：`v2-audit`

---

## 一、TODO 清单

### A. v1.1 —— P0/P1 缺陷修复（兼容）

| ID | 任务 | 验收 |
|----|------|------|
| A1 | 删除 nil `FlushLogChan` 及 90% 阈值机制（死锁根因） | T-ASYNC-03 满载不挂死 |
| A2 | 热路径不再无条件 `Log_Debug_Print`；debug 只输出库内部事件 | T-FUNC-10 stdout 无污染 |
| A3 | 所有错误不再丢弃：`Log_Start` 返回 error，运行期错误走 `ErrorHandler`（默认 stderr 限频） | T-FUNC-11/12 |
| A4 | 未初始化即打日志不 panic（回退 stderr 默认 Core）；重复 `Log_Run` 安全 | T-FUNC-13/14 |
| A5 | 日志目录自动 `MkdirAll`；文件 `O_APPEND` 打开 | T-ROT-01 |
| A6 | 配置解析：数值非法报错、缺必填路径报错、`log_flush_timer=0` 不再空转 | T-CONF-01~05 |
| A7 | `NewLogger("")` 只生成一次 logid；去掉每次 `rand.New(NewSource)` | T-FUNC-05 |
| A8 | 新增 `Close()` / `Flush()` / `Log_Close()`，退出不丢日志 | T-ASYNC-05 |
| A9 | 修 tmconfig：include 循环检测、`filepath`、错误带文件与行号、`GetAll` 返回副本 | T-CONF-10~14 |
| A10 | 修示例与构建：示例拆目录可编译；废弃 GOPATH 脚本，换 `Makefile`；补 `go.mod` | `go vet ./...` 通过 |

### B. v1.2 —— 性能内核

| ID | 任务 | 验收 |
|----|------|------|
| B1 | 级别判断前置（`atomic` 存级别掩码），关闭级别零分配 | BenchmarkDisabled 0 allocs |
| B2 | `sync.Pool` 复用 `[]byte`，全链路 `append` 编码，不用 `fmt.Sprintf` | BenchmarkNotice 0 allocs |
| B3 | 时间按秒缓存（毫秒手工追加） | pprof 无 `time.Format` 热点 |
| B4 | 调用位置 `runtime.Callers` + PC 缓存，可关闭 | T-FUNC-07 行号正确 |
| B5 | 按输出文件双缓冲异步写：前台只做 memcpy，后台定时/半满交换批量写 | T-ASYNC-01/02 |
| B6 | 溢出策略：`block`（默认）/ `drop` / `drop_low`（保留 fatal/warning） | T-ASYNC-03/04 |
| B7 | fsync 策略：`none`（默认）/ `interval`（每秒）/ `always`（每批） | T-ASYNC-07 |
| B8 | Fatal 级别同步落盘（默认开） | T-ASYNC-06 |
| B9 | 日志切割重写：时间 + 大小、`suffix`/`rename` 两种模式、MaxBackups/MaxAge/Compress、符号链接、`Rotate()`/`Reopen()`、inode 变化自动重开 | T-ROT 全部 |

### C. v2.0 —— API / 编码 / 输出 / 生态

| ID | 任务 | 验收 |
|----|------|------|
| C1 | 实例化 `New(Config) (*Core, error)`；全局 `SetDefault/Default` | T-FUNC-01 |
| C2 | 强类型 Field：`String/Int/Int64/Uint64/Float64/Bool/Duration/Time/Err/Stringer/Any` | T-ENC-* |
| C3 | `Logger.With(fields...)` 预编码；`Noticef` 等延迟格式化 | T-FUNC-04/06 |
| C4 | Encoder：`text`（v1 兼容格式）/ `logfmt` / `json`；转义防注入；单条长度上限 | T-ENC-01~09 + Fuzz |
| C5 | 输出抽象：文件（切割）、任意 `io.Writer`（stdout）、按级别路由、同路径去重、内存 Writer（测试用） | T-FUNC-02/03 |
| C6 | `slog.Handler` 适配（含 group / WithAttrs / LogValuer） | `testing/slogtest` 通过 |
| C7 | 链路追踪：`trace` 子包，兼容 W3C / B3 / Jaeger / X-Ray / Datadog / SkyWalking / X-Request-ID；Extract/Inject/Middleware；context 透传；OTel 桥接钩子 | T-TRACE 全部 |
| C8 | 动态级别：`SetLevel` + `LevelHandler`（HTTP GET/PUT） | T-FUNC-09 |
| C9 | `Stats()`：写入行数/字节、丢弃数、写错误、切割次数 | 各测试断言计数 |

### D. 文档与工程

| ID | 任务 |
|----|------|
| D1 | `docs/tmlog-v2-usage.md` 使用与迁移说明（含行为变更清单） |
| D2 | `docs/trace-compat.md` 链路追踪兼容说明 |
| D3 | README 更新 |
| D4 | `benchmarks/` 独立 module：与 zap / zerolog / slog 同条件对比（不污染主模块依赖） |

---

## 二、测试计划

统一要求：所有测试 `go test -race -count=1 ./...` 通过；切割相关测试使用注入时钟 + `t.TempDir()`，不依赖真实时间与 sleep 拼运气。

### 2.1 功能测试（T-FUNC）

| ID | 场景 | 断言 |
|----|------|------|
| 01 | `New` + 内存 Writer 写 5 级日志 | 每级一行，格式正确 |
| 02 | 级别路由：notice/trace/debug→a，fatal/warning→b | 文件归属正确 |
| 03 | 两级别配置同一路径 | 只打开一个 fd，内容合并有序 |
| 04 | `With` 预编码字段 + 调用时字段 | 字段顺序与值正确，原 Logger 不受影响 |
| 05 | `NewLogger("")` 多次打印 | logid 一致且为 32 位 hex |
| 06 | 关闭级别下 `Noticef` 参数为计数 Stringer | Stringer 未被调用 |
| 07 | 调用位置 | file/行号指向调用方；`WithCallerSkip(1)` 包装函数正确 |
| 08 | `DisableCaller` | 无 file/no/call |
| 09 | `SetLevel` 运行时切换 + `LevelHandler` GET/PUT | 生效；非法值 400 |
| 10 | `Debug=false` | stdout 无任何输出 |
| 11 | 打开失败（目录无权限） | `New` 返回 error |
| 12 | 运行期写失败 | `ErrorHandler` 被调用，`Stats.WriteErrors` 增加 |
| 13 | 未初始化直接 `NewLogger().Notice` | 不 panic，写到 stderr 回退 Core |
| 14 | `Log_Run` 调用两次 | 第二次返回 `ErrAlreadyStarted`，无数据竞争 |
| 15 | v1 兼容：原示例配置 map 跑通 | 文件名 `x.log.YYYYMMDD`，行格式 `NOTICE: ... [logid=...]` |
| 16 | 并发 64 协程 × 1000 条 | 行数精确、无半行、-race 通过 |

### 2.2 编码测试（T-ENC）

| ID | 场景 |
|----|------|
| 01 | text 编码与 v1 格式逐字节一致（固定时钟、固定 caller） |
| 02 | logfmt：含空格/等号/引号/空值的 value 正确加引号 |
| 03 | json：每行 `json.Valid` 且可 `Unmarshal`，字段类型正确 |
| 04 | 消息含 `\n` `\r` 控制字符 → 被转义，日志不换行（防注入） |
| 05 | 非法 UTF-8 → JSON 中替换为 `�` |
| 06 | Float NaN/Inf、nil error、nil Stringer、panic 的 Stringer |
| 07 | 时间格式：v1 / 毫秒 / RFC3339 毫秒 / unix 毫秒；跨秒缓存刷新 |
| 08 | 超长消息截断并带标记 |
| 09 | Fuzz：任意 msg/key/value → JSON 合法、text 单行 |

### 2.3 异步写测试（T-ASYNC）

| ID | 场景 |
|----|------|
| 01 | 定时刷盘：不满时 FlushInterval 后可见 |
| 02 | 半满触发提前刷盘 |
| 03 | 慢 Writer + 小缓冲 + `block`：生产者阻塞但不死锁，全部写入 |
| 04 | `drop` 计数准确；`drop_low` 下 fatal/warning 不丢 |
| 05 | `Close` 后缓冲全部落盘；`Close` 幂等；Close 后写入计入丢弃不 panic |
| 06 | Fatal 返回时内容已在文件中 |
| 07 | fsync 策略 always/interval 调用次数 |
| 08 | 单条大于缓冲区的日志完整写入 |

### 2.4 日志切割测试（T-ROT）

| ID | 场景 |
|----|------|
| 01 | 目录不存在自动创建 |
| 02 | day/hour/ten 跨边界：文件名与内容归属正确 |
| 03 | 跨月、跨年 |
| 04 | Asia/Kolkata（+5:30）小时边界；America/New_York 夏令时切换日 |
| 05 | 时钟回拨不切回旧文件 |
| 06 | suffix 模式按大小切出 `.1` `.2`；重启后续写最大序号 |
| 07 | rename 模式：活跃名固定，备份名为内容所属时间段；同段多次切割加序号 |
| 08 | rename 模式重启：旧活跃文件 mtime 属于旧时间段 → 启动即归档 |
| 09 | 单批超过 MaxSize 不丢 |
| 10 | MaxBackups / MaxAge 生效；不删除不匹配命名规则的文件 |
| 11 | Compress：生成 `.gz` 可解压且内容一致；残留 `.gz.tmp` 被清理 |
| 12 | `Close` 后 mill 协程退出（协程数回落） |
| 13 | 符号链接指向当前文件，切割后更新 |
| 14 | 外部删除/改名活跃文件 → inode 检测后自动重开 |
| 15 | `Rotate()` 手动切割、`Reopen()` 重开 |
| 16 | v1 文件名兼容：`x.log.20261208`、`x.log.20261208_15`、`x.log.20261208_1530` |

### 2.5 链路追踪测试（T-TRACE）

| ID | 场景 |
|----|------|
| 01 | W3C `traceparent` 合法/非法（全 0、长度错、版本 ff、非 hex）+ `tracestate` 透传 |
| 02 | B3 单头（含 `b3: 0`、带/不带 parent）与多头；16 位 traceId 左补 0 |
| 03 | Jaeger `uber-trace-id`（含 URL 编码 `%3A`、短 id 补零、flags） |
| 04 | AWS X-Ray `Root=1-xxxxxxxx-yyyy…;Parent=…;Sampled=1` |
| 05 | Datadog 十进制 id + `_dd.p.tid` 高 64 位 |
| 06 | SkyWalking `sw8` base64 traceId |
| 07 | X-Request-ID / X-Correlation-ID / EagleEye-TraceId；32 位 hex 直接作 traceId |
| 08 | 多格式同时存在的优先级 |
| 09 | 恶意值（换行、超长、特殊字符）被拒绝 |
| 10 | Inject 各格式 → 再 Extract 回环一致 |
| 11 | Middleware：无头生成、有头继承并生成新 span、响应写回 X-Request-ID |
| 12 | `Logger.WithContext` / slog Handler 从 ctx 取 trace 输出 trace_id/span_id |
| 13 | `SetContextExtractor` 桥接钩子优先 |

### 2.6 slog 兼容（T-SLOG）

| ID | 场景 |
|----|------|
| 01 | `testing/slogtest.TestHandler` 全部通过 |
| 02 | slog 级别映射：Error→FATAL、Warn→WARNING、Info→NOTICE、(-4,0)→TRACE、≤-4→DEBUG |
| 03 | text 编码下 group 展开为 `g.k=v` |

### 2.7 配置（T-CONF）

| ID | 场景 |
|----|------|
| 01 | v1 全量 map 解析 |
| 02 | 缺少路径项报错（带 key 名） |
| 03 | 数值非法报错（带 key 名与值） |
| 04 | `log_level` 支持数字与名称（`fatal|warning|notice`） |
| 05 | 新增项：rotate_mode/max_size_mb/max_backups/max_age_days/compress/encoding/overflow/fsync |
| 10 | tmconfig include 正常加载 |
| 11 | tmconfig include 循环 → 报错不爆栈 |
| 12 | tmconfig 语法错误带文件名与行号 |
| 13 | `GetAll` 返回副本 |
| 14 | 行内 `=` 出现在值中保留 |

### 2.8 性能测试（T-PERF）

基准（`b.ReportAllocs()`，`-benchtime=1s -count=6`，benchstat 汇总）：

| 名称 | 目标 |
|------|------|
| BenchmarkDisabledLevel | 0 allocs，个位数 ns |
| BenchmarkNoticeNoCaller（Discard） | 0 allocs |
| BenchmarkNoticeWithCaller | 0 allocs（PC 缓存命中后） |
| BenchmarkNotice5Fields | 0 allocs |
| BenchmarkWithPreFields（10 个预编码字段） | 0 allocs |
| BenchmarkNoticef | ≤ 1 alloc（fmt 自身） |
| BenchmarkParallel（RunParallel） | 无明显锁竞争退化 |
| BenchmarkJSON / BenchmarkLogfmt | 0 allocs |
| BenchmarkFileEndToEnd（真实文件 + 切割） | 吞吐 MB/s 记录 |
| benchmarks/ 对比 zap、zerolog、slog | 同场景横向表 |

执行命令：

```bash
make test        # go vet + go test -race ./...
make bench       # 主模块基准
make compare     # benchmarks/ 横向对比（需联网拉 zap/zerolog）
```

---

## 三、执行结果（2026-12-08）

**状态：A1–A10、B1–B9、C1–C9、D1–D4 全部完成。** `go vet ./...` 通过，`go test -race -count=3 ./...` 全绿，Fuzz 约 93 万次输入无失败。

| 包 | 覆盖率 |
|---|---|
| tmlog | 83.9% |
| trace | 92.6% |
| tmconfig | 92.5% |

### 测试中发现并修复的问题

| 问题 | 发现方式 | 修复 |
|---|---|---|
| 夏令时开始日（美东 02:00 不存在），`time.Date` 把下一小时边界归一化到 01:00，早于当前时间，会导致该小时内每次写入都触发切割 | T-ROT-04 | 时间段起点 + 绝对时长；并保证下一边界一定晚于当前时间；新增全年 × 6 时区扫描测试 |
| 可变参数 fields 因逃逸分析字段不敏感而逃逸到堆（每次调用 1 次分配，关闭的级别也分配） | 基准 allocs/op | fields 与 Entry 分开传递；自定义编码器路径单独复制 |
| 单把锁的双缓冲在 14 核下严重争用（≈215ns/条，CPU 主要耗在线程挂起/唤醒） | 并发基准 + CPU/mutex profile | 改为无锁预留写入 + 段交换，降至 ≈83–155ns（写 Discard）/≈190ns（写文件） |
| 段被换出又换回时，写满等待的协程以“活跃段是否变化”为条件，出现 ABA 唤醒丢失，只能等定时器兜底（实测卡 1–2 秒） | 重复跑并发基准 + 协程栈 | 改用单调递增的交换计数作为等待条件；新增 T-ASYNC-09（定时器设 1 小时，丢一次唤醒即超时失败） |
| 段重置时先清 reserved 再清 settled，存在写入登记被清零吞掉的竞态窗口 | 代码自查 | 调整为最后清零 reserved |

### 已知边界

- `Close()` 与并发写入同时发生时，关闭瞬间的少量写入可能被丢弃（计入 `Stats().Dropped`）；正常用法是在 main 退出前 `defer Close()`。
- 跨协程的日志先后顺序以“预留缓冲的先后”为准，同一协程内严格有序。
- 写 `io.Discard` 的纯编码基准中 zerolog / zap 无字段场景更快（它们不做同步）；写真实文件的生产场景 tmlog 最快，数据见 `docs/tmlog-v2-usage.md`。

---

## 四、第二轮补测（压测、端到端切割、v1 回归）

### 新增测试

| ID | 内容 |
|---|---|
| T-ROT-17 | 32 协程 × 2000 条，32KB 频繁切割（suffix / rename），读回全部文件：总数、无半行、跨文件每协程顺序、单文件不超上限、Stats 与文件数一致 |
| T-ROT-18 | 压力下保留 3 份 + 压缩，重启后清理收敛，保留数据可解压且连续 |
| T-ROT-19 | 切割时目录变为只读 → 报错并计数；恢复权限后自动恢复写入 |
| T-ROT-20 | 同步输出 + 切割 |
| T-ROT-21 | suffix + none 下序号 0 文件参与保留与压缩；重启续写最大序号 |
| T-ROT-22 | 压缩保留原 mtime |
| T-ASYNC-10 | 丢弃策略 + 协程数为核数 8 倍，丢弃率 < 5% |
| 泄漏 | 反复创建关闭 50 个 Core：协程数、文件句柄数回落（修正了 macOS 下句柄统计无效的问题） |
| 边界刷盘 | 刷盘间隔 1 小时时，日志仍在切割边界前写入 |
| loadtest | `benchmarks/cmd/loadtest`：持续压测 QPS / MB/s / p50–p999，读回校验，60 秒长稳观测内存、协程、句柄 |

### 本轮发现并修复

| 问题 | 发现方式 | 修复 |
|---|---|---|
| suffix + none 模式的首个文件 `x.log` 永远不被清理或压缩 | T-ROT-18 | 解析规则把 base（及 base.gz）识别为序号 0 |
| none 模式按 mtime 排序，压缩产生的 .gz 更"新"，导致删掉最新文件、保留旧文件（数据缺口） | T-ROT-18 | none + suffix 改按序号排序；压缩保留原 mtime |
| 丢弃策略 + CPU 饱和时刷盘被饿住：3 秒只写出 7349 行、丢弃 2200 万行，单次调用最长 2.7 秒 | loadtest + 埋点（1 秒内等待被抢占写入方 993ms，单次 200ms） | 去掉热路径 Gosched；交换等待改为自旋 + 睡眠退避；写满时生产者帮刷；丢弃前最多等 1ms → 丢弃率 0.0003%，吞吐恢复 1GB/s |
| 时间切割边界前最后一个刷盘周期（默认 1s）的日志会落入下一时间段文件 | 代码审查 | 边界前 10ms 提前刷盘 |
| 泄漏测试中句柄统计在 macOS 上恒为 -1，检查形同虚设 | 压测输出 fds=-1 | 改为逐个 Fstat 统计 |

### 压测结论

见 `docs/tmlog-v2-usage.md` 第五节。要点：持续 590–790 万 QPS、约 1–1.4 GB/s（磁盘上限）、0 分配；同条件为 zap 带缓冲的 2.2 倍、zap/zerolog 直写的约 25 倍；v1 同机约 460 条/秒且在高并发下死锁。
