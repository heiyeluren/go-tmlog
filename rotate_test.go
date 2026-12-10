package tmlog

import (
	"compress/gzip"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func newRF(t *testing.T, base string, cfg RotateConfig, clk *fakeClock) *RotatingFile {
	t.Helper()
	cfg.Clock = clk.Now
	cfg.OnError = func(err error) { t.Logf("rotate error: %v", err) }
	r, err := NewRotatingFile(base, cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { r.Close() })
	return r
}

func write(t *testing.T, r *RotatingFile, s string) {
	t.Helper()
	if _, err := r.Write([]byte(s)); err != nil {
		t.Fatal(err)
	}
}

func listDir(t *testing.T, dir string) []string {
	t.Helper()
	es, _ := os.ReadDir(dir)
	var names []string
	for _, e := range es {
		names = append(names, e.Name())
	}
	sort.Strings(names)
	return names
}

func equalNames(t *testing.T, got []string, want ...string) {
	t.Helper()
	sort.Strings(want)
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("files = %v\nwant  %v", got, want)
	}
}

// waitMill 等待后台清理完成（mill 信号合并，循环等待目标状态）。
func waitDir(t *testing.T, dir string, want ...string) {
	t.Helper()
	sort.Strings(want)
	// race 检测器 + 全量并发跑时后台清理可能明显变慢，放宽到 10s；失败时打印当前目录便于定位
	deadline := time.Now().Add(10 * time.Second)
	for {
		got := listDir(t, dir)
		if strings.Join(got, ",") == strings.Join(want, ",") {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("files = %v\nwant  %v", got, want)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// T-ROT-01：目录自动创建
func TestRot_MkdirAll(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "a", "b")
	clk := newClock(time.Date(2026, 12, 8, 10, 0, 0, 0, time.Local))
	r := newRF(t, filepath.Join(dir, "x.log"), RotateConfig{Cron: CronDay}, clk)
	write(t, r, "hi\n")
	if got := readFile(t, filepath.Join(dir, "x.log.20261208")); got != "hi\n" {
		t.Fatal(got)
	}
}

// T-ROT-02 / 16：day/hour/ten 边界，v1 文件名兼容
func TestRot_TimeBoundaries(t *testing.T) {
	cases := []struct {
		cron   string
		start  time.Time
		step   time.Duration
		before string
		after  string
	}{
		{CronDay, time.Date(2026, 12, 8, 23, 59, 59, 0, time.Local), time.Second, "x.log.20261208", "x.log.20261209"},
		{CronHour, time.Date(2026, 12, 8, 10, 59, 59, 0, time.Local), time.Second, "x.log.20261208_10", "x.log.20261208_11"},
		{CronTen, time.Date(2026, 12, 8, 10, 29, 59, 0, time.Local), time.Second, "x.log.20261208_1020", "x.log.20261208_1030"},
		// T-ROT-03：跨月、跨年
		{CronDay, time.Date(2026, 1, 31, 23, 59, 59, 0, time.Local), time.Second, "x.log.20260131", "x.log.20260201"},
		{CronHour, time.Date(2026, 12, 31, 23, 59, 59, 0, time.Local), time.Second, "x.log.20261231_23", "x.log.20270101_00"},
		{CronTen, time.Date(2026, 12, 31, 23, 59, 59, 0, time.Local), time.Second, "x.log.20261231_2350", "x.log.20270101_0000"},
	}
	for _, cs := range cases {
		t.Run(cs.cron+"_"+cs.before, func(t *testing.T) {
			dir := t.TempDir()
			clk := newClock(cs.start)
			r := newRF(t, filepath.Join(dir, "x.log"), RotateConfig{Cron: cs.cron}, clk)
			write(t, r, "old\n")
			clk.Add(cs.step)
			write(t, r, "new\n")
			equalNames(t, listDir(t, dir), cs.before, cs.after)
			if readFile(t, filepath.Join(dir, cs.before)) != "old\n" || readFile(t, filepath.Join(dir, cs.after)) != "new\n" {
				t.Fatal("content misplaced")
			}
		})
	}
}

// T-ROT-04：非整点时区、夏令时
func TestRot_TimezonesAndDST(t *testing.T) {
	kol, err := time.LoadLocation("Asia/Kolkata")
	if err != nil {
		t.Skip("tzdata unavailable")
	}
	spec, _ := parseCron(CronHour)
	t0 := time.Date(2026, 12, 8, 10, 30, 0, 0, kol)
	if n := spec.next(t0); !n.Equal(time.Date(2026, 12, 8, 11, 0, 0, 0, kol)) {
		t.Fatalf("kolkata next = %v", n)
	}
	// Truncate 按 UTC 对齐，在 +5:30 时区会得到 xx:30，证明不能用 Truncate
	if tr := t0.Add(10 * time.Minute).Truncate(time.Hour); tr.Minute() != 30 {
		t.Fatalf("expected Truncate misalignment, got %v", tr)
	}
	ny, err := time.LoadLocation("America/New_York")
	if err != nil {
		t.Skip("tzdata unavailable")
	}
	day, _ := parseCron(CronDay)
	// 2026-03-08 是美国夏令时开始日（当天只有 23 小时）
	d := time.Date(2026, 3, 8, 12, 0, 0, 0, ny)
	if n := day.next(d); !n.Equal(time.Date(2026, 3, 9, 0, 0, 0, 0, ny)) {
		t.Fatalf("dst day next = %v", n)
	}
	// 01:30 EST 的下一个小时边界是 03:00 EDT（02:00 不存在）
	h := time.Date(2026, 3, 8, 1, 30, 0, 0, ny)
	if n := spec.next(h); n.Sub(h) != 30*time.Minute {
		t.Fatalf("dst hour next = %v (%v later)", n, n.Sub(h))
	}
	ten, _ := parseCron(CronTen)
	if n := ten.next(time.Date(2026, 12, 8, 10, 55, 0, 0, kol)); !n.Equal(time.Date(2026, 12, 8, 11, 0, 0, 0, kol)) {
		t.Fatalf("ten next = %v", n)
	}
}

// T-ROT-05：时钟回拨不切回旧文件
func TestRot_ClockBackwards(t *testing.T) {
	dir := t.TempDir()
	clk := newClock(time.Date(2026, 12, 8, 11, 0, 5, 0, time.Local))
	r := newRF(t, filepath.Join(dir, "x.log"), RotateConfig{Cron: CronHour}, clk)
	write(t, r, "a\n")
	clk.Add(-10 * time.Second) // 回到 10:59:55
	write(t, r, "b\n")
	equalNames(t, listDir(t, dir), "x.log.20261208_11")
	if got := readFile(t, filepath.Join(dir, "x.log.20261208_11")); got != "a\nb\n" {
		t.Fatal(got)
	}
}

// T-ROT-06：suffix 模式按大小切割与重启续写
func TestRot_SuffixSize(t *testing.T) {
	dir := t.TempDir()
	base := filepath.Join(dir, "x.log")
	clk := newClock(time.Date(2026, 12, 8, 10, 0, 0, 0, time.Local))
	cfg := RotateConfig{Cron: CronDay, MaxSizeBytes: 10}
	r := newRF(t, base, cfg, clk)
	for i := 0; i < 5; i++ {
		write(t, r, "123456\n") // 7 字节，每文件放 1 条
	}
	equalNames(t, listDir(t, dir), "x.log.20261208", "x.log.20261208.1", "x.log.20261208.2", "x.log.20261208.3", "x.log.20261208.4")
	r.Close()

	r2 := newRF(t, base, cfg, clk) // 重启：从最大序号继续
	write(t, r2, "z\n")
	if got := readFile(t, base+".20261208.4"); got != "123456\nz\n" {
		t.Fatalf("restart did not continue max seq: %q", got)
	}
	write(t, r2, "123456\n")
	if !exists(base + ".20261208.5") {
		t.Fatal("expected seq 5")
	}
}

// T-ROT-07：rename 模式
func TestRot_RenameMode(t *testing.T) {
	dir := t.TempDir()
	base := filepath.Join(dir, "x.log")
	clk := newClock(time.Date(2026, 12, 8, 10, 59, 0, 0, time.Local))
	r := newRF(t, base, RotateConfig{Cron: CronHour, Mode: RotateRename, MaxSizeBytes: 10}, clk)
	write(t, r, "a-10-1\n")
	write(t, r, "a-10-2\n") // 超大小 → x.log.20261208_10
	clk.Add(2 * time.Minute)
	write(t, r, "b-11\n") // 跨小时 → 当前内容归档为 _10.1（内容所属时间段）
	equalNames(t, listDir(t, dir), "x.log", "x.log.20261208_10", "x.log.20261208_10.1")
	if readFile(t, base) != "b-11\n" || readFile(t, base+".20261208_10") != "a-10-1\n" ||
		readFile(t, base+".20261208_10.1") != "a-10-2\n" {
		t.Fatal("rename contents wrong")
	}
	if r.Name() != base {
		t.Fatalf("active name %s", r.Name())
	}
}

// T-ROT-08：rename 模式重启，旧活跃文件属于旧时间段 → 启动即归档
func TestRot_RenameRestartArchivesStale(t *testing.T) {
	dir := t.TempDir()
	base := filepath.Join(dir, "x.log")
	os.WriteFile(base, []byte("stale\n"), 0o644)
	old := time.Date(2026, 12, 8, 9, 30, 0, 0, time.Local)
	os.Chtimes(base, old, old)
	clk := newClock(time.Date(2026, 12, 8, 10, 5, 0, 0, time.Local))
	r := newRF(t, base, RotateConfig{Cron: CronHour, Mode: RotateRename}, clk)
	write(t, r, "fresh\n")
	if readFile(t, base+".20261208_09") != "stale\n" || readFile(t, base) != "fresh\n" {
		t.Fatalf("files %v", listDir(t, dir))
	}
}

// T-ROT-09：单批超过 MaxSize 不丢
func TestRot_OversizeWrite(t *testing.T) {
	dir := t.TempDir()
	clk := newClock(time.Date(2026, 12, 8, 10, 0, 0, 0, time.Local))
	r := newRF(t, filepath.Join(dir, "x.log"), RotateConfig{Cron: CronNone, MaxSizeBytes: 5}, clk)
	big := strings.Repeat("x", 50) + "\n"
	write(t, r, big)
	write(t, r, "y\n")
	if readFile(t, filepath.Join(dir, "x.log")) != big || readFile(t, filepath.Join(dir, "x.log.1")) != "y\n" {
		t.Fatalf("files %v", listDir(t, dir))
	}
}

// T-ROT-10：MaxBackups / MaxAge，且不删除不相关文件
func TestRot_Retention(t *testing.T) {
	dir := t.TempDir()
	base := filepath.Join(dir, "x.log")
	// 不相关文件：不同前缀、非法后缀、同前缀不同用途（v1 的 .wf）
	for _, n := range []string{"x.log.bak", "x.log.wf.20261201", "y.log.20261201", "x.log.2026120", "x.log.20261301"} {
		os.WriteFile(filepath.Join(dir, n), []byte("keep"), 0o644)
	}
	clk := newClock(time.Date(2026, 12, 1, 10, 0, 0, 0, time.Local))
	r := newRF(t, base, RotateConfig{Cron: CronDay, MaxBackups: 2}, clk)
	for d := 0; d < 5; d++ {
		write(t, r, "d\n")
		clk.Add(24 * time.Hour)
	}
	write(t, r, "today\n") // 12-06
	waitDir(t, dir, "x.log.bak", "x.log.wf.20261201", "y.log.20261201", "x.log.2026120", "x.log.20261301",
		"x.log.20261206", "x.log.20261205", "x.log.20261204")
	r.Close()

	// MaxAge：保留 2 天
	dir2 := t.TempDir()
	clk2 := newClock(time.Date(2026, 12, 1, 10, 0, 0, 0, time.Local))
	r2 := newRF(t, filepath.Join(dir2, "x.log"), RotateConfig{Cron: CronDay, MaxAgeDays: 2}, clk2)
	for d := 0; d < 5; d++ {
		write(t, r2, "d\n")
		clk2.Add(24 * time.Hour)
	}
	write(t, r2, "today\n") // 现在 12-06 10:00，截止 12-04 10:00；12-03 文件结束于 12-04 00:00 → 删除
	waitDir(t, dir2, "x.log.20261206", "x.log.20261205", "x.log.20261204")
}

// T-ROT-11：压缩与残留临时文件清理
func TestRot_Compress(t *testing.T) {
	dir := t.TempDir()
	base := filepath.Join(dir, "x.log")
	os.WriteFile(base+".20261201.gz.tmp", []byte("partial"), 0o644) // 模拟上次压缩中断
	clk := newClock(time.Date(2026, 12, 2, 10, 0, 0, 0, time.Local))
	r := newRF(t, base, RotateConfig{Cron: CronDay, Compress: true}, clk)
	payload := strings.Repeat("hello compress\n", 100)
	write(t, r, payload)
	clk.Add(24 * time.Hour)
	write(t, r, "next\n")
	waitDir(t, dir, "x.log.20261202.gz", "x.log.20261203")
	f, _ := os.Open(base + ".20261202.gz")
	defer f.Close()
	zr, err := gzip.NewReader(f)
	if err != nil {
		t.Fatal(err)
	}
	data, _ := io.ReadAll(zr)
	if string(data) != payload {
		t.Fatal("gz content mismatch")
	}
}

// T-ROT-12：Close 后 mill 协程退出
func TestRot_CloseStopsMill(t *testing.T) {
	before := runtime.NumGoroutine()
	for i := 0; i < 20; i++ {
		r, err := NewRotatingFile(filepath.Join(t.TempDir(), "x.log"), RotateConfig{MaxBackups: 1, Compress: true})
		if err != nil {
			t.Fatal(err)
		}
		r.Write([]byte("x\n"))
		r.Close()
	}
	time.Sleep(20 * time.Millisecond)
	if after := runtime.NumGoroutine(); after > before+2 {
		t.Fatalf("goroutine leak: before=%d after=%d", before, after)
	}
}

// T-ROT-13：符号链接
func TestRot_Symlink(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlink needs privilege on windows")
	}
	dir := t.TempDir()
	base := filepath.Join(dir, "x.log")
	clk := newClock(time.Date(2026, 12, 8, 10, 0, 0, 0, time.Local))
	r := newRF(t, base, RotateConfig{Cron: CronHour, Symlink: true}, clk)
	write(t, r, "a\n")
	if target, _ := os.Readlink(base); target != "x.log.20261208_10" {
		t.Fatalf("link -> %q", target)
	}
	clk.Add(time.Hour)
	write(t, r, "b\n")
	if target, _ := os.Readlink(base); target != "x.log.20261208_11" {
		t.Fatalf("link -> %q", target)
	}
	if readFile(t, base) != "b\n" {
		t.Fatal("link content")
	}
}

// T-ROT-14：外部删除后自动重开
func TestRot_ReopenOnInodeChange(t *testing.T) {
	dir := t.TempDir()
	base := filepath.Join(dir, "x.log")
	clk := newClock(time.Date(2026, 12, 8, 10, 0, 0, 0, time.Local))
	r := newRF(t, base, RotateConfig{Cron: CronNone, ReopenCheck: time.Second}, clk)
	write(t, r, "a\n")
	os.Rename(base, base+".moved") // 模拟 logrotate / mv
	clk.Add(2 * time.Second)
	write(t, r, "b\n")
	if readFile(t, base) != "b\n" || readFile(t, base+".moved") != "a\n" {
		t.Fatalf("files %v", listDir(t, dir))
	}
}

// T-ROT-15：手动 Rotate / Reopen
func TestRot_ManualRotateReopen(t *testing.T) {
	dir := t.TempDir()
	base := filepath.Join(dir, "x.log")
	clk := newClock(time.Date(2026, 12, 8, 10, 0, 0, 0, time.Local))
	r := newRF(t, base, RotateConfig{Cron: CronNone, Mode: RotateRename}, clk)
	write(t, r, "a\n")
	if err := r.Rotate(); err != nil {
		t.Fatal(err)
	}
	write(t, r, "b\n")
	equalNames(t, listDir(t, dir), "x.log", "x.log.20261208_100000")
	os.Remove(base)
	if err := r.Reopen(); err != nil {
		t.Fatal(err)
	}
	write(t, r, "c\n")
	if readFile(t, base) != "c\n" {
		t.Fatal("reopen failed")
	}
	r.Close()
	if _, err := r.Write([]byte("x")); err != ErrClosed {
		t.Fatalf("write after close: %v", err)
	}
}

func TestRot_ConfigErrors(t *testing.T) {
	for _, cfg := range []RotateConfig{{Cron: "week"}, {Mode: "copy"}, {MaxBackups: -1}} {
		if _, err := NewRotatingFile(filepath.Join(t.TempDir(), "x.log"), cfg); err == nil {
			t.Errorf("%+v should fail", cfg)
		}
	}
	if _, err := NewRotatingFile("", RotateConfig{}); err == nil {
		t.Error("empty path should fail")
	}
}

// Core 层面的端到端切割：异步写 + 跨时间段
func TestRot_CoreEndToEnd(t *testing.T) {
	dir := t.TempDir()
	clk := newClock(time.Date(2026, 12, 8, 10, 59, 59, 0, time.Local))
	c, err := New(Config{
		Outputs: []Output{{Path: filepath.Join(dir, "app.log")}},
		Rotate:  RotateConfig{Cron: CronHour}, Clock: clk.Now, DisableCaller: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	l := c.Logger("id")
	l.Notice("first")
	c.Flush()
	clk.Add(time.Second)
	l.Notice("second")
	c.Close()
	if !strings.Contains(readFile(t, filepath.Join(dir, "app.log.20261208_10")), "first") ||
		!strings.Contains(readFile(t, filepath.Join(dir, "app.log.20261208_11")), "second") {
		t.Fatalf("files %v", listDir(t, dir))
	}
	if s := c.Stats()[0]; s.Rotations != 1 {
		t.Fatalf("rotations = %d", s.Rotations)
	}
}

// T-ROT-04 补充：全年扫描，任意时区、任意时刻 next 都必须晚于当前且不超过一个周期太多。
func TestRot_NextBoundarySweep(t *testing.T) {
	zones := []string{"UTC", "Asia/Shanghai", "Asia/Kolkata", "America/New_York", "Australia/Lord_Howe", "Europe/London"}
	periods := map[string]time.Duration{CronDay: 25 * time.Hour, CronHour: 2 * time.Hour, CronTen: 70 * time.Minute}
	for _, zn := range zones {
		loc, err := time.LoadLocation(zn)
		if err != nil {
			t.Logf("skip %s: %v", zn, err)
			continue
		}
		for cron, maxGap := range periods {
			spec, _ := parseCron(cron)
			for ts := time.Date(2026, 1, 1, 0, 0, 0, 0, loc); ts.Year() == 2026; ts = ts.Add(7*time.Minute + 13*time.Second) {
				n := spec.next(ts)
				if !n.After(ts) || n.Sub(ts) > maxGap {
					t.Fatalf("%s %s: next(%v) = %v", zn, cron, ts, n)
				}
			}
		}
	}
}

// suffix + none：序号 0 的 base 文件也参与保留与压缩（回归：曾被永久遗留）
func TestRot_SuffixNoneSeqZeroRetention(t *testing.T) {
	dir := t.TempDir()
	base := filepath.Join(dir, "x.log")
	clk := newClock(time.Date(2026, 12, 8, 10, 0, 0, 0, time.Local))
	r := newRF(t, base, RotateConfig{Cron: CronNone, MaxSizeBytes: 5, MaxBackups: 1, Compress: true}, clk)
	for i := 0; i < 4; i++ {
		write(t, r, "abcd\n") // 每次写入切一个新文件：x.log, x.log.1, x.log.2, x.log.3
		clk.Add(time.Second)
	}
	waitDir(t, dir, "x.log.2.gz", "x.log.3")
	r.Close()
	r2 := newRF(t, base, RotateConfig{Cron: CronNone, MaxSizeBytes: 5}, clk) // 重启续写最大序号
	write(t, r2, "z\n")
	if r2.Name() != base+".4" {
		t.Fatalf("restart opened %s", r2.Name())
	}
}

// 压缩后保留原修改时间（回归：.gz 的 mtime 曾为压缩时刻，导致 none 模式下新旧判断颠倒）
func TestRot_CompressKeepsMtime(t *testing.T) {
	p := filepath.Join(t.TempDir(), "a.log.1")
	os.WriteFile(p, []byte("x\n"), 0o644)
	old := time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC)
	os.Chtimes(p, old, old)
	if err := compressFile(p, 0); err != nil {
		t.Fatal(err)
	}
	fi, err := os.Stat(p + ".gz")
	if err != nil || !fi.ModTime().Equal(old) {
		t.Fatalf("mtime %v err %v", fi.ModTime(), err)
	}
}

// 压缩级别 + 并行压缩：多个历史文件全部压缩且内容一致；非法级别报错
func TestRot_CompressLevelWorkers(t *testing.T) {
	dir := t.TempDir()
	base := filepath.Join(dir, "x.log")
	clk := newClock(time.Date(2026, 12, 1, 10, 0, 0, 0, time.Local))
	r := newRF(t, base, RotateConfig{Cron: CronDay, Compress: true, CompressLevel: 1, CompressWorkers: 4}, clk)
	want := map[string]string{}
	for d := 0; d < 8; d++ {
		content := strings.Repeat(fmt.Sprintf("day-%d payload\n", d), 200)
		write(t, r, content)
		want[fmt.Sprintf("x.log.202612%02d.gz", d+1)] = content
		clk.Add(24 * time.Hour)
	}
	write(t, r, "today\n")
	names := []string{"x.log.20261209"}
	for n := range want {
		names = append(names, n)
	}
	waitDir(t, dir, names...)
	for n, content := range want {
		if got := strings.Join(readLogFile(t, filepath.Join(dir, n)), "\n") + "\n"; got != content {
			t.Fatalf("%s content mismatch", n)
		}
	}
	if _, err := NewRotatingFile(filepath.Join(dir, "y.log"), RotateConfig{CompressLevel: 10}); err == nil {
		t.Fatal("level 10 accepted")
	}
}

// DropPageCache / Preallocate：所有平台都能正常读写（Linux 上真实生效，其他平台为空操作）
func TestRot_PageCacheAndPreallocate(t *testing.T) {
	dir := t.TempDir()
	base := filepath.Join(dir, "x.log")
	clk := newClock(time.Date(2026, 12, 8, 10, 0, 0, 0, time.Local))
	r := newRF(t, base, RotateConfig{Cron: CronNone, MaxSizeBytes: 1 << 20, DropPageCache: true, Preallocate: true}, clk)
	payload := strings.Repeat("p", 1000) + "\n"
	for i := 0; i < 3000; i++ { // 约 3MB，切出多个文件
		write(t, r, payload)
	}
	r.Close()
	var total int
	for _, n := range listDir(t, dir) {
		fi, _ := os.Stat(filepath.Join(dir, n))
		if fi.Size() > 1<<20 {
			t.Fatalf("%s size %d: preallocate must not change file length", n, fi.Size())
		}
		total += len(readLogFile(t, filepath.Join(dir, n)))
	}
	if total != 3000 {
		t.Fatalf("lines = %d", total)
	}
}

// 回归：清理过程中发生切割时，不能把新的活跃文件当作历史文件压缩/删除。
// 修复前该场景会删除正在写入的文件，导致之后的日志丢失（在全量测试负载下偶发）。
func TestRot_MillNeverTouchesActiveFile(t *testing.T) {
	dir := t.TempDir()
	base := filepath.Join(dir, "x.log")
	clk := newClock(time.Date(2026, 12, 8, 10, 0, 0, 0, time.Local))
	r := newRF(t, base, RotateConfig{Cron: CronNone, MaxSizeBytes: 5, MaxBackups: 1, Compress: true}, clk)
	write(t, r, "abcd\n")
	var fired atomic.Bool
	hook := func() {
		if fired.CompareAndSwap(false, true) {
			r.Rotate() // 在清理协程列目录前切割：新的活跃文件会出现在列表里
		}
	}
	millBeforeListHook.Store(&hook)
	defer millBeforeListHook.Store(nil)
	write(t, r, "abcd\n") // 触发切割并唤醒清理
	waitFor(t, 5*time.Second, fired.Load)
	time.Sleep(50 * time.Millisecond)
	active := r.Name()
	write(t, r, "z\n")
	if got := readFile(t, active); !strings.HasSuffix(got, "z\n") {
		t.Fatalf("active file %s damaged: %q (files %v)", active, got, listDir(t, dir))
	}
}
