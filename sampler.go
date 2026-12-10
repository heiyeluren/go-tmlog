package tmlog

import (
	"sync/atomic"
	"time"
)

// SamplingConfig 是采样限流配置：在每个时间窗口（Tick，按 Tick 整数倍对齐）内，同一级别、同一消息的日志
// 前 First 条照常输出，之后每 Thereafter 条输出 1 条；Thereafter 为 0 时窗口内其余全部丢弃。
// 用于防止故障时同一条日志刷爆磁盘。被采样掉的条数计入 Core.Sampled() 与指标。
//
// 判断"同一消息"按消息内容的哈希分桶（每个级别 4096 桶），不同消息偶尔会落到同一桶，
// 这只会让采样略微提前，不会多输出。
type SamplingConfig struct {
	Tick       time.Duration // 窗口长度，默认 1s
	First      int           // 窗口内前 First 条照常输出，默认 100
	Thereafter int           // 之后每 Thereafter 条输出 1 条，0 表示全部丢弃
	Levels     Level         // 参与采样的级别，0 表示 notice|trace|debug（fatal/warning 默认不采样）
}

const sampleBuckets = 4096

// sampleCounter 把"窗口编号（高 32 位）+ 窗口内计数（低 32 位）"打包在一个原子变量里，
// 窗口切换与计数用同一次 CAS 完成，避免拆成两个变量时重置与计数交错造成误判。
type sampleCounter struct {
	v atomic.Uint64
}

type sampler struct {
	tick       int64
	first      uint64
	thereafter uint64
	levels     Level
	counters   [numLevels][sampleBuckets]sampleCounter
	sampled    [numLevels]atomic.Uint64
}

func newSampler(cfg *SamplingConfig) *sampler {
	s := &sampler{tick: int64(cfg.Tick), first: uint64(cfg.First), thereafter: uint64(cfg.Thereafter), levels: cfg.Levels}
	if s.tick <= 0 {
		s.tick = int64(time.Second)
	}
	if cfg.First <= 0 {
		s.first = 100
	}
	if s.levels == 0 {
		s.levels = LevelNotice | LevelTrace | LevelDebug
	}
	return s
}

// allow 报告该条日志是否应输出。
func (s *sampler) allow(lv Level, msg string, now time.Time) bool {
	if s.levels&lv == 0 {
		return true
	}
	idx := levelIndex(lv)
	c := &s.counters[idx][fnv32a(msg)%sampleBuckets]
	n := c.inc(uint32(now.UnixNano() / s.tick))
	if n <= s.first || (s.thereafter > 0 && (n-s.first)%s.thereafter == 0) {
		return true
	}
	s.sampled[idx].Add(1)
	return false
}

// inc 在窗口 win 内计数加一并返回计数；进入新窗口时从 1 开始。窗口按 Tick 对齐。
func (c *sampleCounter) inc(win uint32) uint64 {
	for {
		old := c.v.Load()
		var nv uint64
		if uint32(old>>32) == win {
			if uint32(old) == ^uint32(0) {
				return uint64(^uint32(0)) // 计数饱和，不再增长
			}
			nv = old + 1
		} else {
			nv = uint64(win)<<32 | 1
		}
		if c.v.CompareAndSwap(old, nv) {
			return nv & 0xffffffff
		}
	}
}

func fnv32a(s string) uint32 {
	h := uint32(2166136261)
	for i := 0; i < len(s); i++ {
		h ^= uint32(s[i])
		h *= 16777619
	}
	return h
}
