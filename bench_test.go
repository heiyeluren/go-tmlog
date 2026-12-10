package tmlog

import (
	"io"
	"path/filepath"
	"testing"
	"time"
)

// 性能基准（T-PERF）。统一输出到 io.Discard 的异步输出，测量日志库自身开销。
//
//	go test -run=^$ -bench=. -benchmem -count=6 | tee new.txt
//	benchstat old.txt new.txt

func benchCore(b *testing.B, cfg Config) *Core {
	b.Helper()
	if len(cfg.Outputs) == 0 {
		cfg.Outputs = []Output{{Writer: io.Discard}}
	}
	c, err := New(cfg)
	if err != nil {
		b.Fatal(err)
	}
	b.Cleanup(func() { c.Close() })
	return c
}

func BenchmarkDisabledLevel(b *testing.B) {
	l := benchCore(b, Config{Level: LevelFatal}).Logger("id")
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		l.Debugw("disabled", String("k", "v"), Int("n", i))
	}
}

func BenchmarkNoticeNoCaller(b *testing.B) {
	l := benchCore(b, Config{DisableCaller: true}).Logger("id")
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		l.Notice("request done")
	}
}

func BenchmarkNoticeWithCaller(b *testing.B) {
	l := benchCore(b, Config{}).Logger("id")
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		l.Notice("request done")
	}
}

func fiveFields(i int) (Field, Field, Field, Field, Field) {
	return String("uri", "/api/v1/user"), Int("errno", i), Duration("cost", 12*time.Millisecond),
		Bool("cache", true), Float64("ratio", 0.75)
}

func BenchmarkNotice5Fields(b *testing.B) {
	l := benchCore(b, Config{DisableCaller: true}).Logger("id")
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		f1, f2, f3, f4, f5 := fiveFields(i)
		l.Noticew("request done", f1, f2, f3, f4, f5)
	}
}

func BenchmarkWithPreFields(b *testing.B) {
	l := benchCore(b, Config{DisableCaller: true}).Logger("id").With(
		String("app", "demo"), String("host", "web-01"), Int("pid", 1234), String("region", "bj"),
		String("idc", "a"), String("ver", "1.2.3"), Bool("canary", false), Int("shard", 7),
		String("env", "prod"), String("svc", "user"))
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		l.Notice("request done")
	}
}

func BenchmarkNoticef(b *testing.B) {
	l := benchCore(b, Config{DisableCaller: true}).Logger("id")
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		l.Noticef("uri=%s errno=%d", "/api/v1/user", 0)
	}
}

func BenchmarkJSON5Fields(b *testing.B) {
	l := benchCore(b, Config{DisableCaller: true, Encoding: EncodingJSON}).Logger("id")
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		f1, f2, f3, f4, f5 := fiveFields(i)
		l.Noticew("request done", f1, f2, f3, f4, f5)
	}
}

func BenchmarkLogfmt5Fields(b *testing.B) {
	l := benchCore(b, Config{DisableCaller: true, Encoding: EncodingLogfmt}).Logger("id")
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		f1, f2, f3, f4, f5 := fiveFields(i)
		l.Noticew("request done", f1, f2, f3, f4, f5)
	}
}

func BenchmarkParallel(b *testing.B) {
	l := benchCore(b, Config{DisableCaller: true}).Logger("id")
	b.ReportAllocs()
	b.ResetTimer()
	b.RunParallel(func(pb *testing.PB) {
		i := 0
		for pb.Next() {
			l.Noticew("request done", Int("i", i))
			i++
		}
	})
}

func BenchmarkSlogHandler(b *testing.B) {
	sl := benchCore(b, Config{DisableCaller: true}).NewSlog()
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		sl.Info("request done", "uri", "/api/v1/user", "errno", i)
	}
}

// BenchmarkFileEndToEnd 写真实文件（异步 + 切割检查），衡量端到端吞吐。
func BenchmarkFileEndToEnd(b *testing.B) {
	p := filepath.Join(b.TempDir(), "bench.log")
	c := benchCore(b, Config{Outputs: []Output{{Path: p}}, Rotate: RotateConfig{Cron: CronHour}, DisableCaller: true})
	l := c.Logger("id")
	b.ReportAllocs()
	b.SetBytes(100)
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		l.Noticew("request done", String("uri", "/api/v1/user"), Int("errno", i))
	}
	c.Flush()
}

// ---------------- 第二阶段：刷盘模式与新功能开销 ----------------

func benchFileMode(b *testing.B, cfg Config) {
	cfg.Outputs = []Output{{Path: filepath.Join(b.TempDir(), "m.log")}}
	cfg.Rotate = RotateConfig{Cron: CronNone}
	cfg.DisableCaller = true
	c := benchCore(b, cfg)
	l := c.Logger("id")
	b.ReportAllocs()
	b.SetBytes(110)
	b.ResetTimer()
	b.RunParallel(func(pb *testing.PB) {
		for pb.Next() {
			l.Noticew("request done", String("uri", "/api/v1/user"), Int("errno", 0))
		}
	})
	c.Flush()
}

func BenchmarkFlushInterval1s(b *testing.B) { benchFileMode(b, Config{}) }
func BenchmarkFlushInterval100ms(b *testing.B) {
	benchFileMode(b, Config{FlushInterval: 100 * time.Millisecond})
}
func BenchmarkFlushSize100KB(b *testing.B) { benchFileMode(b, Config{FlushMode: FlushBySize}) }
func BenchmarkFlushSize1MB(b *testing.B) {
	benchFileMode(b, Config{FlushMode: FlushBySize, FlushSize: 1 << 20})
}
func BenchmarkFlushImmediate(b *testing.B) { benchFileMode(b, Config{FlushMode: FlushImmediate}) }
func BenchmarkFlushImmediateFsync(b *testing.B) {
	benchFileMode(b, Config{FlushMode: FlushImmediate, Fsync: FsyncAlways})
}
func BenchmarkFlushCrashSafe(b *testing.B) { benchFileMode(b, Config{CrashSafe: true}) }

func BenchmarkRedactKeys(b *testing.B) {
	l := benchCore(b, Config{DisableCaller: true, Redact: &RedactConfig{Keys: map[string]Masker{"password": nil, "token": nil}}}).Logger("id")
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		l.Noticew("login", String("user", "bob"), Int("age", 30))
	}
}

func BenchmarkRedactPatternsNoMatch(b *testing.B) {
	l := benchCore(b, Config{DisableCaller: true, Redact: &RedactConfig{Patterns: []RedactPattern{RedactPhone, RedactIDCard, RedactEmail}}}).Logger("id")
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		l.Notice("request done uri=/api/v1/user errno=0")
	}
}

func BenchmarkSampling(b *testing.B) {
	l := benchCore(b, Config{DisableCaller: true, Sampling: &SamplingConfig{First: 100, Thereafter: 100}}).Logger("id")
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		l.Notice("request done")
	}
}

func BenchmarkNamedModuleLevel(b *testing.B) {
	c := benchCore(b, Config{DisableCaller: true})
	l := c.Logger("id").Named("db")
	c.SetModuleLevel("db", LevelAll)
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		l.Notice("query done")
	}
}

func BenchmarkCallerLevelsWarnOnly(b *testing.B) {
	l := benchCore(b, Config{CallerLevels: LevelFatal | LevelWarning}).Logger("id")
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		l.Notice("request done")
	}
}
