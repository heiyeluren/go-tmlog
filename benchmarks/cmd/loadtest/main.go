// loadtest 是持续压测工具：测 QPS、写入吞吐、调用延迟分位数，并在结束后把落盘文件（含 .gz）
// 全部读回逐行校验（行数、格式、每个协程的顺序），同时观察内存、协程与文件句柄是否稳定。
//
//	go run ./cmd/loadtest -lib tmlog -g 64 -d 3s -rotate-mb 64 -verify
//	go run ./cmd/loadtest -lib zapbuf -g 64 -d 3s
//	go run ./cmd/loadtest -lib tmlog -g 64 -d 60s -rotate-mb 16 -backups 5 -compress -soak   # 长稳
package main

import (
	"bufio"
	"compress/gzip"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	tmlog "github.com/heiyeluren/go-tmlog"
	"github.com/rs/zerolog"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
)

var (
	lib      = flag.String("lib", "tmlog", "tmlog | zap | zapbuf | zerolog")
	gor      = flag.Int("g", 64, "并发协程数")
	dur      = flag.Duration("d", 3*time.Second, "压测时长")
	enc      = flag.String("enc", "json", "tmlog 编码：json | text")
	caller   = flag.Bool("caller", false, "tmlog 输出调用位置")
	dir      = flag.String("dir", "", "输出目录，默认临时目录（结束后删除）")
	rotateMB = flag.Int("rotate-mb", 0, "tmlog 按大小切割（MB）")
	backups  = flag.Int("backups", 0, "tmlog 保留历史文件数")
	compress = flag.Bool("compress", false, "tmlog 压缩历史文件")
	overflow = flag.String("overflow", "block", "tmlog 溢出策略：block | drop")
	verify   = flag.Bool("verify", false, "结束后读回全部文件逐行校验")
	soak     = flag.Bool("soak", false, "每 5 秒打印一次区间 QPS、内存、协程、句柄、文件数")
	sample   = flag.Int("sample", 16, "每 N 次调用采样一次延迟")
	keep     = flag.Bool("keep", false, "保留输出目录")
	flushM   = flag.String("flush", "interval", "tmlog 刷盘模式：interval | size | immediate")
	flushMS  = flag.Int("flush-ms", 1000, "tmlog 刷盘间隔（毫秒），size 模式为最长延迟")
	flushSz  = flag.String("flush-size", "", "tmlog 容量刷盘阈值，如 100KB")
	crash    = flag.Bool("crashsafe", false, "tmlog 开启崩溃安全缓冲")
)

type logFn func(g, i int)

func main() {
	flag.Parse()
	out := *dir
	if out == "" {
		var err error
		if out, err = os.MkdirTemp("", "tmlog-loadtest-"); err != nil {
			panic(err)
		}
	}
	os.MkdirAll(out, 0o755)
	if !*keep {
		defer os.RemoveAll(out)
	}
	path := filepath.Join(out, "app.log")
	fn, closeFn, stats := build(path)

	var stop atomic.Bool
	var total atomic.Int64
	counts := make([]int64, *gor)
	lats := make([][]time.Duration, *gor)
	var ms0 runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&ms0)
	g0, fd0 := runtime.NumGoroutine(), openFDs()

	start := time.Now()
	var wg sync.WaitGroup
	for g := 0; g < *gor; g++ {
		wg.Add(1)
		go func(g int) {
			defer wg.Done()
			l := make([]time.Duration, 0, 1<<16)
			i := 0
			for !stop.Load() {
				if i%*sample == 0 {
					t0 := time.Now()
					fn(g, i)
					if len(l) < cap(l) {
						l = append(l, time.Since(t0))
					}
				} else {
					fn(g, i)
				}
				i++
				if i&1023 == 0 {
					total.Add(1024)
				}
			}
			counts[g] = int64(i)
			lats[g] = l
		}(g)
	}

	if *soak {
		go func() {
			var last int64
			tk := time.NewTicker(5 * time.Second)
			defer tk.Stop()
			for range tk.C {
				if stop.Load() {
					return
				}
				var ms runtime.MemStats
				runtime.ReadMemStats(&ms)
				cur := total.Load()
				fmt.Printf("  [%5.0fs] qps=%-10.0f heap=%6.1fMB sys=%6.1fMB goroutines=%d fds=%d files=%d\n",
					time.Since(start).Seconds(), float64(cur-last)/5, mb(ms.HeapInuse), mb(ms.Sys),
					runtime.NumGoroutine(), openFDs(), countFiles(out))
				last = cur
			}
		}()
	}

	time.Sleep(*dur)
	stop.Store(true)
	wg.Wait()
	elapsed := time.Since(start)
	t1 := time.Now()
	closeFn()
	drain := time.Since(t1)

	var n int64
	var all []time.Duration
	for g := range counts {
		n += counts[g]
		all = append(all, lats[g]...)
	}
	sort.Slice(all, func(i, j int) bool { return all[i] < all[j] })
	var ms1 runtime.MemStats
	runtime.ReadMemStats(&ms1)
	size, files := dirSize(out)

	fmt.Printf("lib=%-8s g=%-4d enc=%-4s caller=%-5v rotate=%dMB overflow=%s flush=%s/%dms/%s crashsafe=%v\n",
		*lib, *gor, *enc, *caller, *rotateMB, *overflow, *flushM, *flushMS, *flushSz, *crash)
	fmt.Printf("  calls=%d  QPS=%.0f  disk=%.1fMB (%.0f MB/s, %d files)  drain=%v\n",
		n, float64(n)/elapsed.Seconds(), mb(uint64(size)), mb(uint64(size))/elapsed.Seconds(), files, drain.Round(time.Millisecond))
	fmt.Printf("  latency p50=%v p90=%v p99=%v p999=%v max=%v\n", pct(all, .50), pct(all, .90), pct(all, .99), pct(all, .999), pct(all, 1))
	fmt.Printf("  gc=%d pauseTotal=%v allocs/call=%.3f  goroutines %d->%d  fds %d->%d\n",
		ms1.NumGC-ms0.NumGC, time.Duration(ms1.PauseTotalNs-ms0.PauseTotalNs).Round(time.Microsecond),
		float64(ms1.Mallocs-ms0.Mallocs)/float64(n), g0, runtime.NumGoroutine(), fd0, openFDs())
	if stats != nil {
		fmt.Printf("  tmlog stats: %s\n", stats())
	}
	if *verify {
		verifyDir(out, n, counts)
	}
}

func build(path string) (logFn, func(), func() string) {
	switch *lib {
	case "tmlog":
		ov := tmlog.OverflowBlock
		if *overflow == "drop" {
			ov = tmlog.OverflowDrop
		}
		fm := tmlog.FlushByInterval
		switch *flushM {
		case "size":
			fm = tmlog.FlushBySize
		case "immediate":
			fm = tmlog.FlushImmediate
		}
		fs := 0
		if *flushSz != "" {
			var err error
			if fs, err = tmlog.ParseSize(*flushSz); err != nil {
				panic(err)
			}
		}
		c, err := tmlog.New(tmlog.Config{
			Outputs:   []tmlog.Output{{Path: path}},
			FlushMode: fm, FlushInterval: time.Duration(*flushMS) * time.Millisecond, FlushSize: fs, CrashSafe: *crash,
			Encoding: *enc, DisableCaller: !*caller, Overflow: ov,
			Rotate: tmlog.RotateConfig{Cron: tmlog.CronNone, MaxSizeMB: *rotateMB, MaxBackups: *backups, Compress: *compress},
		})
		if err != nil {
			panic(err)
		}
		l := c.Logger("4bf92f3577b34da6a3ce929d0e0e4736")
		return func(g, i int) {
				l.Noticew("request done", tmlog.String("uri", "/api/v1/user"), tmlog.Int("errno", 0),
					tmlog.Duration("cost", 12*time.Millisecond), tmlog.Int("g", g), tmlog.Int("i", i))
			}, func() { c.Close() }, func() string {
				var parts []string
				for _, s := range c.Stats() {
					parts = append(parts, fmt.Sprintf("lines=%d dropped=%d flushes=%d rotations=%d writeErrors=%d",
						s.Lines, s.Dropped, s.Flushes, s.Rotations, s.WriteErrors))
				}
				return strings.Join(parts, "; ")
			}
	case "zap", "zapbuf":
		f := mustOpen(path)
		var ws zapcore.WriteSyncer = zapcore.Lock(f)
		var stopBuf func() error
		if *lib == "zapbuf" {
			bw := &zapcore.BufferedWriteSyncer{WS: zapcore.AddSync(f)}
			ws, stopBuf = bw, bw.Stop
		}
		ec := zap.NewProductionEncoderConfig()
		ec.EncodeTime = zapcore.ISO8601TimeEncoder
		l := zap.New(zapcore.NewCore(zapcore.NewJSONEncoder(ec), ws, zapcore.DebugLevel))
		return func(g, i int) {
				l.Info("request done", zap.String("uri", "/api/v1/user"), zap.Int("errno", 0),
					zap.Duration("cost", 12*time.Millisecond), zap.Int("g", g), zap.Int("i", i))
			}, func() {
				if stopBuf != nil {
					stopBuf()
				}
				f.Close()
			}, nil
	case "zerolog":
		f := mustOpen(path)
		l := zerolog.New(f).With().Timestamp().Logger()
		return func(g, i int) {
			l.Info().Str("uri", "/api/v1/user").Int("errno", 0).Dur("cost", 12*time.Millisecond).
				Int("g", g).Int("i", i).Msg("request done")
		}, func() { f.Close() }, nil
	}
	panic("unknown -lib " + *lib)
}

var giRe = regexp.MustCompile(`"g":(\d+),"i":(\d+)`)
var giText = regexp.MustCompile(` g=(\d+) i=(\d+)$`)

// verifyDir 读回全部文件（含 .gz），按文件序号顺序检查：总行数、每个协程序号连续递增。
func verifyDir(out string, want int64, counts []int64) {
	names := logFiles(out)
	last := make([]int64, len(counts))
	for i := range last {
		last[i] = -1
	}
	var lines, bad, disorder int64
	firstSeen := make([]bool, len(counts))
	for _, name := range names {
		r, closeFn := openMaybeGz(filepath.Join(out, name))
		sc := bufio.NewScanner(r)
		sc.Buffer(make([]byte, 1<<20), 1<<20)
		for sc.Scan() {
			lines++
			m := giRe.FindSubmatch(sc.Bytes())
			if m == nil {
				m = giText.FindSubmatch(sc.Bytes())
			}
			if m == nil {
				bad++
				continue
			}
			g, _ := strconv.Atoi(string(m[1]))
			i, _ := strconv.ParseInt(string(m[2]), 10, 64)
			if !firstSeen[g] {
				firstSeen[g] = true
				if *backups == 0 && *overflow != "drop" && i != 0 {
					disorder++
				}
			} else if i != last[g]+1 && !(*overflow == "drop" && i > last[g]) { // drop 模式允许缺口，不允许乱序
				disorder++
			}
			last[g] = i
		}
		closeFn()
	}
	status := "PASS"
	if bad > 0 || disorder > 0 || (*backups == 0 && *overflow == "block" && lines != want) {
		status = "FAIL"
	}
	fmt.Printf("  verify: %s files=%d lines=%d want=%d brokenLines=%d orderErrors=%d\n", status, len(names), lines, want, bad, disorder)
}

// logFiles 按写入顺序返回日志文件：app.log(.gz)、app.log.1(.gz)、app.log.2 ...
func logFiles(out string) []string {
	es, _ := os.ReadDir(out)
	type it struct {
		name string
		seq  int
	}
	var items []it
	for _, e := range es {
		n := e.Name()
		if !strings.HasPrefix(n, "app.log") || strings.HasSuffix(n, ".tmp") || strings.HasSuffix(n, ".mmbuf") {
			continue
		}
		rest := strings.TrimSuffix(strings.TrimPrefix(strings.TrimPrefix(n, "app.log"), "."), ".gz")
		rest = strings.TrimSuffix(rest, "gz")
		seq, _ := strconv.Atoi(rest)
		items = append(items, it{n, seq})
	}
	sort.Slice(items, func(i, j int) bool { return items[i].seq < items[j].seq })
	var names []string
	for _, x := range items {
		names = append(names, x.name)
	}
	return names
}

func openMaybeGz(p string) (io.Reader, func()) {
	f, err := os.Open(p)
	if err != nil {
		panic(err)
	}
	if strings.HasSuffix(p, ".gz") {
		zr, err := gzip.NewReader(f)
		if err != nil {
			panic(err)
		}
		return zr, func() { f.Close() }
	}
	return f, func() { f.Close() }
}

func mustOpen(p string) *os.File {
	f, err := os.OpenFile(p, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		panic(err)
	}
	return f
}

func dirSize(d string) (int64, int) {
	es, _ := os.ReadDir(d)
	var s int64
	for _, e := range es {
		if fi, err := e.Info(); err == nil {
			s += fi.Size()
		}
	}
	return s, len(es)
}

func countFiles(d string) int { es, _ := os.ReadDir(d); return len(es) }

func openFDs() int {
	n := 0
	var st syscall.Stat_t
	for fd := 0; fd < 4096; fd++ {
		if syscall.Fstat(fd, &st) == nil {
			n++
		}
	}
	return n
}

func mb(b uint64) float64 { return float64(b) / (1 << 20) }

func pct(s []time.Duration, p float64) time.Duration {
	if len(s) == 0 {
		return 0
	}
	i := int(float64(len(s)-1) * p)
	return s[i]
}
