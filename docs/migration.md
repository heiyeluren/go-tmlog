# 迁移指南

## 一、从 tmlog v1.0 升级到 v1.1

1. 升级依赖：`go get github.com/heiyeluren/go-tmlog@v1.1.0`（module 路径不变）。
2. 代码无需修改即可编译运行。建议的小改动：

```go
if err := tmlog.Log_Start(conf); err != nil { panic(err) } // 原 Log_Run(conf) 也可用
defer tmlog.Log_Close()
defer tmlog.FlushOnPanic()
```

3. 新写法：带字段用 `Noticew` 等方法；配置文件可直接加入新 key（见 [usage.md](usage.md) 第十节）。
4. 升级前确认[行为变化](usage.md#十一升级到-v11-的行为变化)，重点：logid 默认改为 32 位 hex（`log_id_style=legacy` 保持旧格式）；消息中的换行会被转义。

## 二、从 zap 迁移

| zap | tmlog |
|---|---|
| `zap.NewProduction()` | `tmlog.New(tmlog.Config{Encoding: "json"})` |
| `logger.Info(msg, zap.String("k", v))` | `log.Noticew(msg, tmlog.String("k", v))` |
| `logger.Warn` / `Error` | `Warningw` / `Fatalw`（tmlog 的 Fatal 不退出进程） |
| `logger.Fatal`（会 `os.Exit`） | `log.Fatalw(...)` 后自行 `os.Exit(1)` |
| `logger.With(fields...)` | `log.With(fields...)` |
| `logger.Named("db")` | `log.Named("db")` + `c.SetModuleLevel("db", ...)` |
| `zap.AtomicLevel` + `ServeHTTP` | `c.SetLevel` / `c.LevelHandler()` |
| `zapcore.NewSamplerWithOptions` | `Config.Sampling` |
| `zap.AddCaller()` / `AddStacktrace(lvl)` | 默认开启 / `Config.StackLevels` |
| `zapcore.BufferedWriteSyncer` | 默认即异步缓冲（`FlushMode` / `FlushSize` / `FlushInterval`） |
| lumberjack | 内置 `Config.Rotate` |
| `zaptest/observer` | `tmlogtest.New` |
| `zap.Error(err)` | `tmlog.Err(err)`（`%+v` 不同时额外输出 `error_verbose`） |
| `logger.Sync()` | `c.Flush()` / `c.Close()` |

级别映射：Debug→Debug、Info→Notice、Warn→Warning、Error/DPanic/Panic/Fatal→Fatal。tmlog 还有 Trace 级别（介于 Notice 与 Debug 之间）。

## 三、从 logrus 迁移

| logrus | tmlog |
|---|---|
| `logrus.WithFields(logrus.Fields{"k": v}).Info(msg)` | `log.Noticew(msg, tmlog.Any("k", v))`（已知类型请用 `tmlog.String` 等强类型构造，零分配） |
| `logrus.SetLevel(logrus.DebugLevel)` | `c.SetLevel(tmlog.LevelAll)` |
| `logrus.SetFormatter(&logrus.JSONFormatter{})` | `Config{Encoding: "json"}` |
| Hooks | 自定义 `Output.Writer` 或 `Encoder` |
| `logrus.Infof` | `log.Noticef` |

## 四、使用标准库 slog 的项目

无需改业务代码：`slog.SetDefault(c.NewSlog())`，即可获得 tmlog 的异步写、切割、脱敏、采样与链路字段。
