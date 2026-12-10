package benchmarks

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	tmlog "github.com/heiyeluren/go-tmlog"
	"github.com/rs/zerolog"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
)

// 写真实文件（生产场景）：14 核并发，JSON，5 个字段，不取调用位置。
//   - tmlog：默认异步双缓冲 + 按小时切割检查
//   - zap：官方 zapcore.Lock(file)，每条一次 write 系统调用
//   - zap-buffered：zapcore.BufferedWriteSyncer（256KB / 30s，带锁）
//   - zerolog：直接写 *os.File，每条一次 write 系统调用

func openFile(b *testing.B) *os.File {
	f, err := os.OpenFile(filepath.Join(b.TempDir(), "bench.log"), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		b.Fatal(err)
	}
	b.Cleanup(func() { f.Close() })
	return f
}

func BenchmarkFile_Tmlog(b *testing.B) {
	c, err := tmlog.New(tmlog.Config{Outputs: []tmlog.Output{{Path: filepath.Join(b.TempDir(), "bench.log")}},
		Encoding: "json", DisableCaller: true})
	if err != nil {
		b.Fatal(err)
	}
	defer c.Close()
	l := c.Logger("4bf92f3577b34da6a3ce929d0e0e4736")
	b.ReportAllocs()
	b.RunParallel(func(pb *testing.PB) {
		for pb.Next() {
			l.Noticew(msg, tmlog.String("uri", "/api/v1/user"), tmlog.Int("errno", 0),
				tmlog.Duration("cost", 12*time.Millisecond), tmlog.Bool("cache", true), tmlog.Float64("ratio", 0.75))
		}
	})
	c.Flush()
}

func zapFile(ws zapcore.WriteSyncer) *zap.Logger {
	enc := zap.NewProductionEncoderConfig()
	enc.EncodeTime = zapcore.ISO8601TimeEncoder
	return zap.New(zapcore.NewCore(zapcore.NewJSONEncoder(enc), ws, zapcore.DebugLevel))
}

func benchZap(b *testing.B, l *zap.Logger) {
	b.ReportAllocs()
	b.RunParallel(func(pb *testing.PB) {
		for pb.Next() {
			l.Info(msg, zap.String("uri", "/api/v1/user"), zap.Int("errno", 0),
				zap.Duration("cost", 12*time.Millisecond), zap.Bool("cache", true), zap.Float64("ratio", 0.75))
		}
	})
}

func BenchmarkFile_Zap(b *testing.B) { benchZap(b, zapFile(zapcore.Lock(openFile(b)))) }

func BenchmarkFile_ZapBuffered(b *testing.B) {
	ws := &zapcore.BufferedWriteSyncer{WS: zapcore.AddSync(openFile(b))}
	defer ws.Stop()
	benchZap(b, zapFile(ws))
}

func BenchmarkFile_Zerolog(b *testing.B) {
	l := zerolog.New(openFile(b)).With().Timestamp().Logger()
	b.ReportAllocs()
	b.RunParallel(func(pb *testing.PB) {
		for pb.Next() {
			l.Info().Str("uri", "/api/v1/user").Int("errno", 0).Dur("cost", 12*time.Millisecond).
				Bool("cache", true).Float64("ratio", 0.75).Msg(msg)
		}
	})
}
