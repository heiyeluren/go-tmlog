#!/usr/bin/env bash
# 基准回归门禁：比较 <基线 ref> 与当前工作区的微基准，任一基准 ns/op 退化超过 <阈值%> 即失败。
# 用法：scripts/benchgate.sh origin/master 5
set -euo pipefail
BASE=${1:-origin/master}
THRESHOLD=${2:-5}
BENCH='DisabledLevel|NoticeNoCaller|NoticeWithCaller|Notice5Fields|WithPreFields|JSON5Fields|Parallel'
WORK=$(mktemp -d)
trap 'git worktree remove --force "$WORK/base" >/dev/null 2>&1 || true; rm -rf "$WORK"' EXIT

git worktree add --detach "$WORK/base" "$BASE" >/dev/null
if ! (cd "$WORK/base" && go test -run=^$ -bench="$BENCH" -count=8 -benchtime=200ms . > "$WORK/old.txt" 2>/dev/null); then
  echo "基线没有可比较的基准，跳过门禁"; exit 0
fi
go test -run=^$ -bench="$BENCH" -count=8 -benchtime=200ms . > "$WORK/new.txt"
benchstat "$WORK/old.txt" "$WORK/new.txt" | tee "$WORK/diff.txt"

# 只看统计显著（p<0.05）的 sec/op 变化
FAIL=$(awk -v th="$THRESHOLD" '
  /sec\/op/ {sec=1; next} /B\/op|allocs\/op/ {sec=0}
  sec && $0 ~ /%/ && $0 !~ /~/ {
    for (i=1;i<=NF;i++) if ($i ~ /^[+-][0-9.]+%$/) { v=$i; sub("%","",v); if (v+0 > th) print $1, $i }
  }' "$WORK/diff.txt")
if [ -n "$FAIL" ]; then
  echo "性能退化超过 ${THRESHOLD}%："; echo "$FAIL"; exit 1
fi
echo "基准门禁通过"
