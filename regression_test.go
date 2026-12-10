package tmlog

import (
	"bufio"
	"compress/gzip"
	"errors"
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
	"testing"
	"time"
)

// 本文件是端到端回归测试：异步写 + 真实切割 + 高并发下的数据完整性与资源稳定性。

var stressLine = regexp.MustCompile(`^NOTICE: \S+ \S+ \[logid=id\] stress g=(\d+) i=(\d+)$`)

// readLogFile 读取普通或 .gz 文件的全部行。
func readLogFile(t *testing.T, p string) []string {
	t.Helper()
	f, err := os.Open(p)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	var r io.Reader = f
	if strings.HasSuffix(p, ".gz") {
		zr, err := gzip.NewReader(f)
		if err != nil {
			t.Fatalf("%s: %v", p, err)
		}
		r = zr
	}
	var lines []string
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 1<<20), 1<<20)
	for sc.Scan() {
		lines = append(lines, sc.Text())
	}
	return lines
}

// orderedFiles 按写入先后返回切割产生的文件：先历史文件（按时间段、序号），活跃文件最后。
func orderedFiles(t *testing.T, dir, base string, rename bool) []string {
	t.Helper()
	type item struct {
		name   string
		bucket string
		seq    int
	}
	var items []item
	for _, n := range listDir(t, dir) {
		full := filepath.Join(dir, n)
		if n == base || n == base+".gz" {
			continue
		}
		if !strings.HasPrefix(n, base+".") {
			continue
		}
		rest := strings.TrimSuffix(strings.TrimPrefix(n, base+"."), ".gz")
		it := item{name: full}
		if rename {
			b, s, has := strings.Cut(rest, ".")
			it.bucket = b
			if has {
				it.seq, _ = strconv.Atoi(s)
			}
		} else {
			it.seq, _ = strconv.Atoi(rest)
		}
		items = append(items, it)
	}
	sort.Slice(items, func(i, j int) bool {
		if items[i].bucket != items[j].bucket {
			return items[i].bucket < items[j].bucket
		}
		return items[i].seq < items[j].seq
	})
	var out []string
	if !rename {
		// suffix+none：序号 0 即 base 本身（或已压缩的 base.gz），最早
		for _, b := range []string{base, base + ".gz"} {
			if exists(filepath.Join(dir, b)) {
				out = append(out, filepath.Join(dir, b))
			}
		}
	}
	for _, it := range items {
		out = append(out, it.name)
	}
	if rename && exists(filepath.Join(dir, base)) {
		out = append(out, filepath.Join(dir, base)) // rename：活跃文件最新
	}
	return out
}

// checkStream 校验行格式，以及每个协程的序号严格递增。strictStart 为 true 时要求从 0 开始且无缺口。
func checkStream(t *testing.T, lines []string, G, N int, strictStart bool) {
	t.Helper()
	last := make([]int, G)
	for i := range last {
		last[i] = -1
	}
	for _, ln := range lines {
		m := stressLine.FindStringSubmatch(ln)
		if m == nil {
			t.Fatalf("broken line: %q", ln)
		}
		g, _ := strconv.Atoi(m[1])
		i, _ := strconv.Atoi(m[2])
		if last[g] == -1 && !strictStart {
			last[g] = i
			continue
		}
		if i != last[g]+1 {
			t.Fatalf("g=%d: seq %d after %d (lost or reordered across files)", g, i, last[g])
		}
		last[g] = i
	}
	if strictStart {
		for g, v := range last {
			if v != N-1 {
				t.Fatalf("g=%d ended at %d, want %d", g, v, N-1)
			}
		}
	}
}

func stressWrite(c *Core, G, N int) {
	var wg sync.WaitGroup
	for g := 0; g < G; g++ {
		wg.Add(1)
		go func(g int) {
			defer wg.Done()
			l := c.Logger("id")
			for i := 0; i < N; i++ {
				l.Noticew("stress", Int("g", g), Int("i", i))
			}
		}(g)
	}
	wg.Wait()
}

// T-ROT-17：高并发 + 按大小频繁切割：总行数精确、无半行、跨文件后每个协程的顺序不乱、单文件不超上限。
func TestRegress_ConcurrentSizeRotation(t *testing.T) {
	for _, mode := range []string{RotateSuffix, RotateRename} {
		t.Run(mode, func(t *testing.T) {
			dir := t.TempDir()
			const G, N, max = 32, 2000, 32 << 10
			c, err := New(Config{
				Outputs:    []Output{{Path: filepath.Join(dir, "x.log")}},
				Rotate:     RotateConfig{Cron: CronNone, Mode: mode, MaxSizeBytes: max},
				BufferSize: 16 << 10, FlushInterval: 2 * time.Millisecond, DisableCaller: true,
			})
			if err != nil {
				t.Fatal(err)
			}
			stressWrite(c, G, N)
			if err := c.Close(); err != nil {
				t.Fatal(err)
			}
			files := orderedFiles(t, dir, "x.log", mode == RotateRename)
			if len(files) < 20 {
				t.Fatalf("expected many rotations, got %d files", len(files))
			}
			var all []string
			for _, f := range files {
				fi, _ := os.Stat(f)
				if fi.Size() > max {
					t.Fatalf("%s size %d > max %d", f, fi.Size(), max)
				}
				all = append(all, readLogFile(t, f)...)
			}
			if len(all) != G*N {
				t.Fatalf("lines = %d, want %d", len(all), G*N)
			}
			checkStream(t, all, G, N, true)
			if s := c.Stats()[0]; s.Rotations != uint64(len(files)-1) || s.Lines != G*N || s.Dropped != 0 {
				t.Fatalf("stats %+v files=%d", s, len(files))
			}
		})
	}
}

// T-ROT-18：压力下保留 + 压缩：重启后清理收敛，保留的数据可解压且连续。
func TestRegress_RetentionCompressUnderLoad(t *testing.T) {
	dir := t.TempDir()
	base := filepath.Join(dir, "x.log")
	rc := RotateConfig{Cron: CronNone, MaxSizeBytes: 16 << 10, MaxBackups: 3, Compress: true}
	c, err := New(Config{Outputs: []Output{{Path: base}}, Rotate: rc, BufferSize: 8 << 10,
		FlushInterval: 2 * time.Millisecond, DisableCaller: true})
	if err != nil {
		t.Fatal(err)
	}
	stressWrite(c, 8, 3000)
	c.Close()

	// 重启：启动时补做清理与压缩，等待收敛
	r, err := NewRotatingFile(base, rc)
	if err != nil {
		t.Fatal(err)
	}
	if err := r.Reopen(); err != nil { // 与 Core 一致：创建后立即打开，打开后触发启动清理
		t.Fatal(err)
	}
	deadline := time.Now().Add(5 * time.Second)
	active := filepath.Base(r.Name()) // 重启后续写的当前文件，不属于历史文件
	for {
		names := listDir(t, dir)
		raw, gz := 0, 0
		for _, n := range names {
			switch {
			case strings.HasSuffix(n, ".gz"):
				gz++
			case strings.HasSuffix(n, ".tmp"), n == active, n == "x.log.mmbuf":
			default:
				raw++
			}
		}
		if raw == 0 && gz <= 3 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("retention did not converge: %v", names)
		}
		time.Sleep(10 * time.Millisecond)
	}
	r.Close()
	var all []string
	for _, f := range orderedFiles(t, dir, "x.log", false) {
		all = append(all, readLogFile(t, f)...)
	}
	if len(all) == 0 {
		t.Fatal("nothing retained")
	}
	checkStream(t, all, 8, 3000, false) // 早期文件已删除，只要求保留部分连续
}

// T-ROT-19：切割失败（目录不可写）时报告错误、计数，恢复权限后自动恢复写入。
func TestRegress_RecoverAfterRotateFailure(t *testing.T) {
	if os.Getuid() == 0 || runtime.GOOS == "windows" {
		t.Skip("needs non-root unix")
	}
	dir := filepath.Join(t.TempDir(), "logs")
	var errs atomic.Int32
	c, err := New(Config{
		Outputs: []Output{{Path: filepath.Join(dir, "x.log"), Sync: true}},
		Rotate:  RotateConfig{Cron: CronNone, MaxSizeBytes: 200}, DisableCaller: true,
		ErrorHandler: func(error) { errs.Add(1) },
	})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	l := c.Logger("id")
	l.Notice("before-1")
	os.Chmod(dir, 0o555)
	for i := 0; i < 10; i++ {
		l.Notice("during-failure")
	}
	os.Chmod(dir, 0o755)
	l.Notice("after-recover")
	if errs.Load() == 0 || c.Stats()[0].WriteErrors == 0 {
		t.Fatalf("failure not reported: errs=%d stats=%+v", errs.Load(), c.Stats()[0])
	}
	var all string
	for _, f := range listDir(t, dir) {
		all += readFile(t, filepath.Join(dir, f))
	}
	if !strings.Contains(all, "before-1") || !strings.Contains(all, "after-recover") {
		t.Fatalf("did not recover: %v", listDir(t, dir))
	}
}

// T-ROT-20：同步输出 + 切割
func TestRegress_SyncOutputRotation(t *testing.T) {
	dir := t.TempDir()
	c, err := New(Config{Outputs: []Output{{Path: filepath.Join(dir, "x.log"), Sync: true}},
		Rotate: RotateConfig{Cron: CronNone, MaxSizeBytes: 1 << 10}, DisableCaller: true})
	if err != nil {
		t.Fatal(err)
	}
	stressWrite(c, 4, 200)
	c.Close()
	var all []string
	for _, f := range orderedFiles(t, dir, "x.log", false) {
		all = append(all, readLogFile(t, f)...)
	}
	if len(all) != 800 {
		t.Fatalf("lines = %d", len(all))
	}
	checkStream(t, all, 4, 200, true)
}

// 资源泄漏：反复创建/关闭 Core，协程数与文件句柄数回落。
func TestRegress_NoLeaks(t *testing.T) {
	runtime.GC()
	g0, fd0 := runtime.NumGoroutine(), openFDs()
	for i := 0; i < 50; i++ {
		dir := t.TempDir()
		c, err := New(Config{
			Outputs: []Output{{Path: filepath.Join(dir, "a.log")}, {Path: filepath.Join(dir, "b.log"), Levels: LevelFatal}},
			Rotate:  RotateConfig{Cron: CronHour, MaxBackups: 2, Compress: true},
		})
		if err != nil {
			t.Fatal(err)
		}
		c.Logger("id").Notice("x")
		c.Logger("id").Fatal("y")
		c.Close()
	}
	time.Sleep(50 * time.Millisecond)
	g1, fd1 := runtime.NumGoroutine(), openFDs()
	if g1 > g0+3 {
		t.Fatalf("goroutine leak: %d -> %d", g0, g1)
	}
	if fd0 >= 0 && fd1 > fd0+3 {
		t.Fatalf("fd leak: %d -> %d", fd0, fd1)
	}
}

// 时间边界提前刷盘：刷盘间隔 1 小时、缓冲未满，日志仍应在边界到来之前写入文件。
func TestRegress_PreBoundaryFlush(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "x.log")
	rf, err := NewRotatingFile(p, RotateConfig{Cron: CronHour})
	if err != nil {
		t.Fatal(err)
	}
	if err := rf.Reopen(); err != nil {
		t.Fatal(err)
	}
	boundary := time.Now().Add(150 * time.Millisecond)
	rf.mu.Lock()
	rf.next = boundary // 白盒：把下一个边界拉近，避免测试等待整点
	name := rf.name
	rf.mu.Unlock()
	o := newAsyncOutput("t", rf, true, 1<<20, time.Hour, OverflowBlock, FsyncNone, func(error) {})
	defer o.close()
	o.write([]byte("must-land-before-boundary\n"), LevelNotice)
	for time.Now().Before(boundary.Add(200 * time.Millisecond)) {
		if b, _ := os.ReadFile(name); strings.Contains(string(b), "must-land") {
			if seen := time.Now(); !seen.Before(boundary) {
				t.Fatalf("flushed %v after boundary", seen.Sub(boundary))
			}
			return
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatal("not flushed around boundary")
}

var _ = errors.New
var _ = fmt.Sprint
