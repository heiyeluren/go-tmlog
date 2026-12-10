# 参与贡献 / Contributing

## 环境

- Go 1.22 及以上（CI 覆盖 1.22 与最新稳定版，Linux / macOS / Windows）。
- 主模块零第三方依赖；对比基准位于独立 module `benchmarks/`（引入 zap、zerolog），不影响主模块。

> macOS 新版本上，Go 1.22 自带链接器生成的测试二进制缺少 `LC_UUID`，会被系统拒绝运行。
> 本地用 1.22 测试时请加 `-ldflags=-linkmode=external`。

## 常用命令

```bash
make test       # gofmt 检查 + go vet + go test -race ./...
make fuzz       # 编码器 Fuzz 30 秒
make bench      # 主模块微基准
make compare    # 与 zap / zerolog / slog 横向对比（需联网拉依赖）
make loadtest   # 持续压测 + 读回全部文件逐行校验
make cover      # 覆盖率
scripts/soak.sh 24h            # 长稳测试
scripts/benchgate.sh origin/master 5   # 与基线对比，退化超过 5% 失败（需 benchstat）
```

静态检查（建议提交前执行）：

```bash
go install honnef.co/go/tools/cmd/staticcheck@latest
staticcheck ./... && (cd benchmarks && staticcheck ./...)
```

## 提交要求

1. 新功能、缺陷修复必须带测试；并发相关改动需在 `-race` 下重复运行（例如 `-count=50`），并尽量构造确定性复现（参考 `millBeforeListHook` 的做法）。
2. 热路径改动需附 `make bench` 前后对比（benchstat），不得引入新的内存分配。
3. 保持 v1.0 源码兼容：`TestCompat_V1Symbols` 必须通过；不要修改 v1 方法签名。
4. 修改行为或配置项时同步更新 `docs/usage.md`、`CHANGELOG.md`；文档中引用的导出符号必须真实存在。
5. 代码注释、文档使用中文；提交信息使用 Conventional Commits 类型（`feat:`、`fix:` 等），说明可用中文。

## 目录结构

```
*.go            核心：Core / Logger / 编码 / 异步输出 / 切割 / 崩溃缓冲 / 采样 / 脱敏 / 指标
trace/          链路追踪 ID 提取、注入、中间件
sink/           扩展输出（网络）
tmlogtest/      测试断言工具
tmconfig/       简单配置文件解析
example/        可运行示例
benchmarks/     独立 module：横向对比与持续压测工具
docs/           使用、设计、性能、迁移文档与开发记录
scripts/        基准门禁与长稳脚本
```
