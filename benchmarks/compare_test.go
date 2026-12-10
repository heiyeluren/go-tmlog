// Package benchmarks 横向对比 tmlog 与主流日志库。独立 module，不给主模块引入依赖。
//
//	cd benchmarks && go test -run=^$ -bench=. -benchmem -count=6 | tee result.txt
//
// 所有库统一：输出到 io.Discard、JSON 编码（tmlog 另测 text）、不取调用位置、同样的 5 个字段。
// tmlog 使用异步双缓冲输出，zap/zerolog/slog 为同步写 io.Discard。
package benchmarks

import (
	"context"
	"io"
	"log/slog"
	"testing"
	"time"

	tmlog "github.com/heiyeluren/go-tmlog"
	"github.com/rs/zerolog"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
)

const msg = "request done"

func newTmlog(b *testing.B, enc string) *tmlog.Logger {
	c, err := tmlog.New(tmlog.Config{Outputs: []tmlog.Output{{Writer: io.Discard}}, Encoding: enc, DisableCaller: true})
	if err != nil {
		b.Fatal(err)
	}
	b.Cleanup(func() { c.Close() })
	return c.Logger("4bf92f3577b34da6a3ce929d0e0e4736")
}

func newZap() *zap.Logger {
	enc := zap.NewProductionEncoderConfig()
	enc.EncodeTime = zapcore.ISO8601TimeEncoder
	return zap.New(zapcore.NewCore(zapcore.NewJSONEncoder(enc), zapcore.AddSync(io.Discard), zapcore.DebugLevel))
}

func newZerolog() zerolog.Logger {
	return zerolog.New(io.Discard).With().Timestamp().Logger()
}

func newSlog() *slog.Logger { return slog.New(slog.NewJSONHandler(io.Discard, nil)) }

// ---------------- 无字段 ----------------

func BenchmarkNoFields_TmlogText(b *testing.B) {
	l := newTmlog(b, "text")
	b.ReportAllocs()
	b.RunParallel(func(pb *testing.PB) {
		for pb.Next() {
			l.Notice(msg)
		}
	})
}

func BenchmarkNoFields_TmlogJSON(b *testing.B) {
	l := newTmlog(b, "json")
	b.ReportAllocs()
	b.RunParallel(func(pb *testing.PB) {
		for pb.Next() {
			l.Notice(msg)
		}
	})
}

func BenchmarkNoFields_Zap(b *testing.B) {
	l := newZap()
	b.ReportAllocs()
	b.RunParallel(func(pb *testing.PB) {
		for pb.Next() {
			l.Info(msg)
		}
	})
}

func BenchmarkNoFields_Zerolog(b *testing.B) {
	l := newZerolog()
	b.ReportAllocs()
	b.RunParallel(func(pb *testing.PB) {
		for pb.Next() {
			l.Info().Msg(msg)
		}
	})
}

func BenchmarkNoFields_Slog(b *testing.B) {
	l := newSlog()
	b.ReportAllocs()
	b.RunParallel(func(pb *testing.PB) {
		for pb.Next() {
			l.Info(msg)
		}
	})
}

// ---------------- 5 个字段 ----------------

func BenchmarkFiveFields_TmlogJSON(b *testing.B) {
	l := newTmlog(b, "json")
	b.ReportAllocs()
	b.RunParallel(func(pb *testing.PB) {
		for pb.Next() {
			l.Noticew(msg, tmlog.String("uri", "/api/v1/user"), tmlog.Int("errno", 0),
				tmlog.Duration("cost", 12*time.Millisecond), tmlog.Bool("cache", true), tmlog.Float64("ratio", 0.75))
		}
	})
}

func BenchmarkFiveFields_Zap(b *testing.B) {
	l := newZap()
	b.ReportAllocs()
	b.RunParallel(func(pb *testing.PB) {
		for pb.Next() {
			l.Info(msg, zap.String("uri", "/api/v1/user"), zap.Int("errno", 0),
				zap.Duration("cost", 12*time.Millisecond), zap.Bool("cache", true), zap.Float64("ratio", 0.75))
		}
	})
}

func BenchmarkFiveFields_Zerolog(b *testing.B) {
	l := newZerolog()
	b.ReportAllocs()
	b.RunParallel(func(pb *testing.PB) {
		for pb.Next() {
			l.Info().Str("uri", "/api/v1/user").Int("errno", 0).Dur("cost", 12*time.Millisecond).
				Bool("cache", true).Float64("ratio", 0.75).Msg(msg)
		}
	})
}

func BenchmarkFiveFields_Slog(b *testing.B) {
	l := newSlog()
	b.ReportAllocs()
	b.RunParallel(func(pb *testing.PB) {
		for pb.Next() {
			l.LogAttrs(context.Background(), slog.LevelInfo, msg, slog.String("uri", "/api/v1/user"), slog.Int("errno", 0),
				slog.Duration("cost", 12*time.Millisecond), slog.Bool("cache", true), slog.Float64("ratio", 0.75))
		}
	})
}

// ---------------- 关闭的级别 ----------------

func BenchmarkDisabled_Tmlog(b *testing.B) {
	c, _ := tmlog.New(tmlog.Config{Outputs: []tmlog.Output{{Writer: io.Discard}}, Level: tmlog.LevelFatal})
	defer c.Close()
	l := c.Logger("id")
	b.ReportAllocs()
	b.RunParallel(func(pb *testing.PB) {
		for pb.Next() {
			l.Debugw(msg, tmlog.String("uri", "/api/v1/user"))
		}
	})
}

func BenchmarkDisabled_Zap(b *testing.B) {
	l := newZap().WithOptions(zap.IncreaseLevel(zapcore.ErrorLevel))
	b.ReportAllocs()
	b.RunParallel(func(pb *testing.PB) {
		for pb.Next() {
			l.Debug(msg, zap.String("uri", "/api/v1/user"))
		}
	})
}

func BenchmarkDisabled_Zerolog(b *testing.B) {
	l := newZerolog().Level(zerolog.ErrorLevel)
	b.ReportAllocs()
	b.RunParallel(func(pb *testing.PB) {
		for pb.Next() {
			l.Debug().Str("uri", "/api/v1/user").Msg(msg)
		}
	})
}
