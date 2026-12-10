#!/usr/bin/env bash
# 长稳测试：持续压测并每 5 秒打印 QPS、内存、协程、句柄、文件数，结束后读回校验保留的文件。
# 用法：scripts/soak.sh 24h [协程数] [输出目录]
# 观察要点：heap/sys 不持续增长、goroutines 与 fds 恒定、files 不超过保留数 + 压缩积压、verify: PASS。
set -euo pipefail
DUR=${1:-10m}
G=${2:-64}
DIR=${3:-$(mktemp -d)}
cd "$(dirname "$0")/../benchmarks"
go run ./cmd/loadtest -lib tmlog -g "$G" -d "$DUR" -rotate-mb 64 -backups 10 -compress -soak -verify -dir "$DIR" -keep \
  2>&1 | tee "soak-$(date +%Y%m%d-%H%M%S).log"
