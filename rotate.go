package tmlog

import (
	"compress/gzip"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// 切割周期。
const (
	CronDay  = "day"  // 文件后缀 20060102
	CronHour = "hour" // 文件后缀 20060102_15（v1 缺省）
	CronTen  = "ten"  // 文件后缀 20060102_1530（10 分钟）
	CronNone = "none" // 不按时间切割，只按大小
)

// 切割模式。
const (
	// RotateSuffix 直接写入带时间后缀的文件（v1 行为）：x.log.20261208、x.log.20261208.1 ...
	RotateSuffix = "suffix"
	// RotateRename 始终写固定文件名 x.log，切割时改名为 x.log.<时间段>[.序号]（lumberjack 风格）。
	RotateRename = "rename"
)

// RotateConfig 是文件切割配置。
type RotateConfig struct {
	Cron         string // day / hour / ten / none，空值为 hour
	Mode         string // suffix / rename，空值为 suffix
	MaxSizeMB    int    // 单文件最大 MB，0 表示不按大小切割
	MaxSizeBytes int64  // 精确的字节上限，>0 时覆盖 MaxSizeMB
	MaxBackups   int    // 最多保留的历史文件数，0 表示不限
	MaxAgeDays   int    // 历史文件最多保留天数，0 表示不限
	Compress     bool   // 历史文件 gzip 压缩
	// CompressLevel gzip 压缩级别（1 最快 ~ 9 最小），0 表示默认级别 6；日志量大时建议 1。
	CompressLevel int
	// CompressWorkers 并行压缩的协程数，0 表示 1。
	CompressWorkers int
	// DropPageCache（仅 Linux）切割关闭旧文件时 fdatasync 并通知内核丢弃其页缓存，避免日志挤占业务缓存。
	DropPageCache bool
	// Preallocate（仅 Linux，需 MaxSize）打开新文件时用 fallocate 预分配 MaxSize 空间，减少碎片与扩展开销。
	Preallocate bool
	Symlink     bool        // suffix 模式下维护 base → 当前文件 的符号链接
	Perm        os.FileMode // 新文件权限，0 表示 0644
	// ReopenCheck 大于 0 时，每隔该时长检查一次当前文件是否被外部删除或改名，是则重新打开。
	ReopenCheck time.Duration
	// Clock 用于测试注入时间，nil 表示 time.Now。
	Clock func() time.Time
	// OnError 接收后台清理/压缩等异步错误，nil 表示写 stderr。
	OnError func(error)
}

const noneBucketLayout = "20060102_150405"

type cronSpec struct {
	name   string
	layout string
}

func parseCron(s string) (cronSpec, error) {
	switch s {
	case CronDay:
		return cronSpec{CronDay, "20060102"}, nil
	case "", CronHour:
		return cronSpec{CronHour, "20060102_15"}, nil
	case CronTen:
		return cronSpec{CronTen, "20060102_1504"}, nil
	case CronNone:
		return cronSpec{CronNone, noneBucketLayout}, nil
	}
	return cronSpec{}, fmt.Errorf("tmlog: unknown cron %q (want day, hour, ten or none)", s)
}

// bucket 返回时间 t 所属时间段的文件后缀；none 返回空串。
func (c cronSpec) bucket(t time.Time) string {
	switch c.name {
	case CronDay, CronHour:
		return t.Format(c.layout)
	case CronTen:
		b := t.AppendFormat(make([]byte, 0, 13), "20060102_15")
		return string(append(b, byte('0'+t.Minute()/10), '0'))
	}
	return ""
}

// next 返回 t 之后下一个时间段的起点。none 返回零值。
//
// 时间段起点用 time.Date 构造（不用 Truncate，Truncate 按 UTC 对齐，在 +5:30 等非整点时区会错位）；
// 小时与 10 分钟再加绝对时长，避免夏令时跳过的本地时间（如美东 02:00）被 time.Date 归一化到更早时刻。
// 最后保证结果一定晚于 t，否则会导致每次写入都触发切割。
func (c cronSpec) next(t time.Time) time.Time {
	y, m, d := t.Date()
	var n time.Time
	switch c.name {
	case CronDay:
		n = time.Date(y, m, d+1, 0, 0, 0, 0, t.Location())
	case CronHour:
		n = time.Date(y, m, d, t.Hour(), 0, 0, 0, t.Location()).Add(time.Hour)
	case CronTen:
		n = time.Date(y, m, d, t.Hour(), t.Minute()/10*10, 0, 0, t.Location()).Add(10 * time.Minute)
	default:
		return time.Time{}
	}
	if !n.After(t) {
		n = t.Add(time.Minute)
	}
	return n
}

// ErrClosed 表示对象已关闭。
var ErrClosed = errors.New("tmlog: closed")

// RotatingFile 是支持按时间 + 大小切割、保留与压缩的文件 Writer，并发安全。
// 它可以单独使用（实现 io.WriteCloser），也是 Core 文件输出的底层。
type RotatingFile struct {
	mu       sync.Mutex
	base     string
	dir      string
	baseName string
	cfg      RotateConfig
	cron     cronSpec
	rename   bool
	maxSize  int64
	now      func() time.Time
	onErr    func(error)

	f         *os.File
	fi        os.FileInfo
	name      string
	size      int64
	bucket    string
	next      time.Time
	seq       int
	lastCheck time.Time
	closed    bool
	symErr    bool

	millCh    chan struct{}
	done      chan struct{}
	wg        sync.WaitGroup
	rotations atomic.Uint64
	realClock bool // 使用真实时钟时才启用提前刷盘定时器（测试注入的假时钟不能与真实定时器混用）
}

// NewRotatingFile 创建切割文件。目录不存在会自动创建；文件在第一次写入（或调用 Reopen）时打开。
// 历史文件的清理与压缩在文件首次打开之后才开始（此前无法判断哪个是当前文件，过早清理可能误删续写中的文件）。
func NewRotatingFile(path string, cfg RotateConfig) (*RotatingFile, error) {
	if path == "" {
		return nil, errors.New("tmlog: empty log file path")
	}
	cron, err := parseCron(cfg.Cron)
	if err != nil {
		return nil, err
	}
	switch cfg.Mode {
	case "", RotateSuffix, RotateRename:
	default:
		return nil, fmt.Errorf("tmlog: unknown rotate mode %q (want suffix or rename)", cfg.Mode)
	}
	if cfg.MaxSizeMB < 0 || cfg.MaxSizeBytes < 0 || cfg.MaxBackups < 0 || cfg.MaxAgeDays < 0 || cfg.CompressWorkers < 0 {
		return nil, errors.New("tmlog: negative rotate limit")
	}
	if cfg.CompressLevel < 0 || cfg.CompressLevel > 9 {
		return nil, fmt.Errorf("tmlog: CompressLevel %d out of range 0-9", cfg.CompressLevel)
	}
	base := filepath.Clean(path)
	r := &RotatingFile{
		base: base, dir: filepath.Dir(base), baseName: filepath.Base(base),
		cfg: cfg, cron: cron, rename: cfg.Mode == RotateRename,
		now: cfg.Clock, onErr: cfg.OnError,
		millCh: make(chan struct{}, 1), done: make(chan struct{}),
	}
	if r.now == nil {
		r.now = time.Now
		r.realClock = true
	}
	if r.onErr == nil {
		r.onErr = stderrError
	}
	if r.cfg.Perm == 0 {
		r.cfg.Perm = 0o644
	}
	r.maxSize = cfg.MaxSizeBytes
	if r.maxSize == 0 {
		r.maxSize = int64(cfg.MaxSizeMB) << 20
	}
	if err := os.MkdirAll(r.dir, 0o755); err != nil {
		return nil, fmt.Errorf("tmlog: create log dir: %w", err)
	}
	if cfg.MaxBackups > 0 || cfg.MaxAgeDays > 0 || cfg.Compress {
		r.wg.Add(1)
		go r.millLoop()
		// 启动时的补做清理在首次打开文件后触发（见 openLocked）：文件未打开时不知道哪个是活跃文件，
		// 此时清理可能把即将续写的当前文件当作历史文件压缩并删除。
	}
	return r, nil
}

// Name 返回当前正在写入的文件路径（尚未打开时为空）。
func (r *RotatingFile) Name() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.name
}

// Write 实现 io.Writer。写入前按需切割；单次写入超过 MaxSize 也会完整写入。
func (r *RotatingFile) Write(p []byte) (int, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed {
		return 0, ErrClosed
	}
	now := r.now()
	switch {
	case r.f == nil:
		if err := r.openLocked(now); err != nil {
			return 0, err
		}
	case !r.next.IsZero() && !now.Before(r.next):
		if err := r.rotateLocked(now, true); err != nil {
			return 0, err
		}
	case r.maxSize > 0 && r.size > 0 && r.size+int64(len(p)) > r.maxSize:
		if err := r.rotateLocked(now, false); err != nil {
			return 0, err
		}
	case r.cfg.ReopenCheck > 0 && now.Sub(r.lastCheck) >= r.cfg.ReopenCheck:
		r.lastCheck = now
		if r.changedLocked() {
			if err := r.reopenLocked(); err != nil {
				return 0, err
			}
		}
	}
	n, err := r.f.Write(p)
	r.size += int64(n)
	return n, err
}

// realNextBoundary 返回下一个时间切割边界；未打开、不按时间切割或使用假时钟时返回 false。
func (r *RotatingFile) realNextBoundary() (time.Time, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if !r.realClock || r.f == nil || r.next.IsZero() {
		return time.Time{}, false
	}
	return r.next, true
}

// Sync 把当前文件 fsync 到磁盘。
func (r *RotatingFile) Sync() error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.f == nil {
		return nil
	}
	return r.f.Sync()
}

// Rotate 立即切割（suffix 模式新开序号文件，rename 模式归档当前文件）。可配合 SIGHUP 使用。
func (r *RotatingFile) Rotate() error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed {
		return ErrClosed
	}
	if r.f == nil {
		return r.openLocked(r.now())
	}
	return r.rotateLocked(r.now(), false)
}

// Reopen 关闭并重新打开当前文件，用于配合外部 logrotate（create 模式）或 mv。
func (r *RotatingFile) Reopen() error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed {
		return ErrClosed
	}
	if r.f == nil {
		return r.openLocked(r.now())
	}
	return r.reopenLocked()
}

// Close 关闭文件并停止后台清理协程。可重复调用。
func (r *RotatingFile) Close() error {
	r.mu.Lock()
	if r.closed {
		r.mu.Unlock()
		return nil
	}
	r.closed = true
	err := r.closeFileLocked()
	r.mu.Unlock()
	close(r.done)
	r.wg.Wait()
	return err
}

// ---------------------------------------------------------------------------
// 打开 / 切割
// ---------------------------------------------------------------------------

func (r *RotatingFile) suffixName(bucket string, seq int) string {
	name := r.base
	if bucket != "" {
		name += "." + bucket
	}
	if seq > 0 {
		name += "." + strconv.Itoa(seq)
	}
	return name
}

func (r *RotatingFile) openLocked(now time.Time) error {
	if err := r.openLockedInner(now); err != nil {
		return err
	}
	r.kickMill() // 首次打开（含重启续写）后补做一次清理
	return nil
}

func (r *RotatingFile) openLockedInner(now time.Time) error {
	r.bucket = r.cron.bucket(now)
	r.next = r.cron.next(now)
	r.lastCheck = now
	if !r.rename {
		r.seq = r.maxSeq(r.bucket, now.Location())
		if exists(r.suffixName(r.bucket, r.seq) + ".gz") {
			r.seq++
		}
		return r.openSuffixLocked()
	}
	// rename 模式：已有的活跃文件若属于旧时间段或已满，先归档再新建。
	if fi, err := os.Stat(r.base); err == nil && fi.Mode().IsRegular() && fi.Size() > 0 {
		old := r.bucket
		if r.cron.name != CronNone {
			old = r.cron.bucket(fi.ModTime().In(now.Location()))
		}
		if old != r.bucket || (r.maxSize > 0 && fi.Size() >= r.maxSize) {
			if err := r.archiveLocked(old, now); err != nil {
				return err
			}
		}
	}
	return r.openFileLocked(r.base, r.cfg.Perm)
}

// openSuffixLocked 打开 suffix 模式的当前序号文件；已满则递增序号。
func (r *RotatingFile) openSuffixLocked() error {
	for {
		if err := r.openFileLocked(r.suffixName(r.bucket, r.seq), r.cfg.Perm); err != nil {
			return err
		}
		if r.maxSize > 0 && r.size >= r.maxSize {
			_ = r.closeFileLocked()
			r.seq++
			continue
		}
		r.updateSymlinkLocked()
		return nil
	}
}

func (r *RotatingFile) openFileLocked(name string, perm os.FileMode) error {
	if err := os.MkdirAll(r.dir, 0o755); err != nil {
		return fmt.Errorf("tmlog: create log dir: %w", err)
	}
	f, err := os.OpenFile(name, os.O_CREATE|os.O_WRONLY|os.O_APPEND, perm)
	if err != nil {
		return fmt.Errorf("tmlog: open log file: %w", err)
	}
	fi, err := f.Stat()
	if err != nil {
		f.Close()
		return fmt.Errorf("tmlog: stat log file: %w", err)
	}
	r.f, r.fi, r.name, r.size = f, fi, name, fi.Size()
	if r.cfg.Preallocate && r.maxSize > 0 && r.size < r.maxSize {
		if err := preallocate(f, r.maxSize); err != nil {
			r.onErr(fmt.Errorf("tmlog: preallocate: %w", err))
		}
	}
	return nil
}

func (r *RotatingFile) closeFileLocked() error {
	if r.f == nil {
		return nil
	}
	if r.cfg.DropPageCache {
		if err := dropPageCache(r.f); err != nil {
			r.onErr(fmt.Errorf("tmlog: drop page cache: %w", err))
		}
	}
	err := r.f.Close()
	r.f = nil
	return err
}

func (r *RotatingFile) rotateLocked(now time.Time, byTime bool) error {
	if !r.rename {
		_ = r.closeFileLocked()
		if byTime {
			r.bucket = r.cron.bucket(now)
			r.next = r.cron.next(now)
			r.seq = r.maxSeq(r.bucket, now.Location())
			if exists(r.suffixName(r.bucket, r.seq) + ".gz") {
				r.seq++
			}
		} else {
			r.seq++
		}
		err := r.openSuffixLocked()
		r.afterRotate()
		return err
	}

	perm := r.cfg.Perm
	var oldFi os.FileInfo
	if r.fi != nil {
		perm = r.fi.Mode().Perm()
		oldFi = r.fi
	}
	_ = r.closeFileLocked()
	if err := r.archiveLocked(r.bucket, now); err != nil {
		r.onErr(err) // 归档失败时继续追加写当前文件，不丢日志
	}
	if byTime {
		r.bucket = r.cron.bucket(now)
		r.next = r.cron.next(now)
	}
	err := r.openFileLocked(r.base, perm)
	if err == nil && oldFi != nil {
		if cerr := chownLike(r.base, oldFi); cerr != nil {
			r.onErr(cerr)
		}
	}
	r.afterRotate()
	return err
}

func (r *RotatingFile) afterRotate() {
	r.rotations.Add(1)
	r.kickMill()
}

// archiveLocked 把 rename 模式的活跃文件改名为 base.<bucket>[.seq]。
func (r *RotatingFile) archiveLocked(bucket string, now time.Time) error {
	if _, err := os.Stat(r.base); err != nil {
		return nil
	}
	if bucket == "" {
		bucket = now.Format(noneBucketLayout)
	}
	for seq := 0; ; seq++ {
		target := r.suffixName(bucket, seq)
		if !exists(target) && !exists(target+".gz") {
			if err := os.Rename(r.base, target); err != nil {
				return fmt.Errorf("tmlog: archive log file: %w", err)
			}
			return nil
		}
	}
}

func (r *RotatingFile) reopenLocked() error {
	name := r.name
	_ = r.closeFileLocked()
	if name == "" {
		return r.openLocked(r.now())
	}
	return r.openFileLocked(name, r.cfg.Perm)
}

// changedLocked 报告当前文件是否已被外部删除或替换。
func (r *RotatingFile) changedLocked() bool {
	fi, err := os.Stat(r.name)
	if err != nil {
		return true
	}
	return r.fi != nil && !os.SameFile(fi, r.fi)
}

// updateSymlinkLocked 原子地把 base 指向当前文件（先建临时链接再 rename 覆盖）。
func (r *RotatingFile) updateSymlinkLocked() {
	if !r.cfg.Symlink || r.rename || r.name == r.base {
		return
	}
	if fi, err := os.Lstat(r.base); err == nil && fi.Mode()&os.ModeSymlink == 0 {
		if !r.symErr {
			r.symErr = true
			r.onErr(fmt.Errorf("tmlog: %s exists and is not a symlink, skip symlink", r.base))
		}
		return
	}
	tmp := r.base + ".tmplink"
	_ = os.Remove(tmp)
	if err := os.Symlink(filepath.Base(r.name), tmp); err != nil {
		r.onErr(fmt.Errorf("tmlog: symlink: %w", err))
		return
	}
	if err := os.Rename(tmp, r.base); err != nil {
		_ = os.Remove(tmp)
		r.onErr(fmt.Errorf("tmlog: symlink: %w", err))
	}
}

// maxSeq 返回某时间段已存在的最大序号（含已压缩文件）。
func (r *RotatingFile) maxSeq(bucket string, loc *time.Location) int {
	entries, err := os.ReadDir(r.dir)
	if err != nil {
		return 0
	}
	max := 0
	for _, e := range entries {
		if bi, ok := r.parseName(e.Name(), loc); ok && !bi.tmp && bi.bucket == bucket && bi.seq > max {
			max = bi.seq
		}
	}
	return max
}

// ---------------------------------------------------------------------------
// 清理与压缩（后台 mill 协程）
// ---------------------------------------------------------------------------

type backupInfo struct {
	bucket string
	seq    int
	gz     bool
	tmp    bool
	t      time.Time // 时间段结束时间，用于 MaxAge 判断
}

// parseName 严格解析历史文件名：base.<bucket>[.<seq>][.gz|.gz.tmp]。
// 不符合规则的文件（如 x.log.bak、x.log.wf.20261208）一律不处理，避免误删。
func (r *RotatingFile) parseName(name string, loc *time.Location) (bi backupInfo, ok bool) {
	// suffix + none 模式下，序号 0 的文件就是 base 本身（及其压缩产物 base.gz / base.gz.tmp）。
	if !r.rename && r.cron.name == CronNone {
		switch name {
		case r.baseName:
			return backupInfo{}, true
		case r.baseName + ".gz":
			return backupInfo{gz: true}, true
		case r.baseName + ".gz.tmp":
			return backupInfo{gz: true, tmp: true}, true
		}
	}
	prefix := r.baseName + "."
	if !strings.HasPrefix(name, prefix) {
		return bi, false
	}
	rest := name[len(prefix):]
	switch {
	case strings.HasSuffix(rest, ".gz.tmp"):
		bi.tmp, bi.gz = true, true
		rest = strings.TrimSuffix(rest, ".gz.tmp")
	case strings.HasSuffix(rest, ".gz"):
		bi.gz = true
		rest = strings.TrimSuffix(rest, ".gz")
	}
	if !r.rename && r.cron.name == CronNone {
		seq, good := parseSeq(rest)
		return backupInfo{seq: seq, gz: bi.gz, tmp: bi.tmp}, good
	}
	bucket, seqStr, hasSeq := strings.Cut(rest, ".")
	t, err := time.ParseInLocation(r.cron.layout, bucket, loc)
	if err != nil || t.Format(r.cron.layout) != bucket {
		return bi, false
	}
	if r.cron.name == CronTen && t.Minute()%10 != 0 {
		return bi, false
	}
	if hasSeq {
		if bi.seq, ok = parseSeq(seqStr); !ok {
			return bi, false
		}
	}
	bi.bucket = bucket
	if end := r.cron.next(t); !end.IsZero() {
		bi.t = end
	} else {
		bi.t = t
	}
	return bi, true
}

func parseSeq(s string) (int, bool) {
	if s == "" || len(s) > 9 {
		return 0, false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return 0, false
		}
	}
	n, _ := strconv.Atoi(s)
	return n, n >= 1
}

func (r *RotatingFile) kickMill() {
	if r.cfg.MaxBackups == 0 && r.cfg.MaxAgeDays == 0 && !r.cfg.Compress {
		return
	}
	select {
	case r.millCh <- struct{}{}:
	default:
	}
}

func (r *RotatingFile) millLoop() {
	defer r.wg.Done()
	for {
		select {
		case <-r.millCh:
			r.millOnce()
		case <-r.done:
			return
		}
	}
}

type backupGroup struct {
	raw, gz string
	bi      backupInfo
}

// millBeforeListHook 仅供测试：在列出目录之前调用，用于构造"清理过程中发生切割"的并发场景。
var millBeforeListHook atomic.Pointer[func()]

func (r *RotatingFile) millOnce() {
	if h := millBeforeListHook.Load(); h != nil {
		(*h)()
	}
	entries, err := os.ReadDir(r.dir)
	if err != nil {
		r.onErr(fmt.Errorf("tmlog: list log dir: %w", err))
		return
	}
	// 必须在列目录之后读取活跃文件名：目录中出现的文件都是在此之前切割产生的，
	// 读到的活跃文件一定不早于列表中的任何文件，因此不会把正在写入的文件当作历史文件删除或压缩。
	// （曾经先读活跃名再列目录：两者之间发生切割时，新的活跃文件会被压缩并删除，导致后续日志丢失。）
	r.mu.Lock()
	active := r.name
	now := r.now()
	r.mu.Unlock()
	if active == "" { // 文件尚未打开（或已关闭）：无法判断活跃文件，跳过本轮
		return
	}
	groups := map[string]*backupGroup{}
	for _, e := range entries {
		if !e.Type().IsRegular() {
			continue
		}
		bi, ok := r.parseName(e.Name(), now.Location())
		if !ok {
			continue
		}
		full := filepath.Join(r.dir, e.Name())
		if bi.tmp { // 上次压缩中断留下的临时文件
			_ = os.Remove(full)
			continue
		}
		if full == active {
			continue
		}
		if bi.t.IsZero() { // none + suffix：用修改时间
			if info, err := e.Info(); err == nil {
				bi.t = info.ModTime()
			}
		}
		key := bi.bucket + "#" + strconv.Itoa(bi.seq)
		g := groups[key]
		if g == nil {
			g = &backupGroup{bi: bi}
			groups[key] = g
		}
		if bi.gz {
			g.gz = full
		} else {
			g.raw = full
		}
	}
	list := make([]*backupGroup, 0, len(groups))
	for _, g := range groups {
		list = append(list, g)
	}
	sort.Slice(list, func(i, j int) bool {
		a, b := list[i].bi, list[j].bi
		// suffix + none 没有时间段，序号单调递增即先后顺序（不能用 mtime：压缩会产生新文件）。
		if !r.rename && r.cron.name == CronNone {
			return a.seq > b.seq
		}
		if !a.t.Equal(b.t) {
			return a.t.After(b.t)
		}
		return a.seq > b.seq
	})

	keep := list[:0]
	cutoff := now.AddDate(0, 0, -r.cfg.MaxAgeDays) // 不用 Duration 乘法：天数过大时会溢出成未来时间，误删全部
	for i, g := range list {
		expired := (r.cfg.MaxBackups > 0 && i >= r.cfg.MaxBackups) ||
			(r.cfg.MaxAgeDays > 0 && g.bi.t.Before(cutoff))
		if !expired {
			keep = append(keep, g)
			continue
		}
		for _, p := range []string{g.raw, g.gz} {
			if p != "" {
				if err := os.Remove(p); err != nil && !os.IsNotExist(err) {
					r.onErr(fmt.Errorf("tmlog: remove old log: %w", err))
				}
			}
		}
	}
	if !r.cfg.Compress {
		return
	}
	var todo []string
	for _, g := range keep {
		if g.raw == "" {
			continue
		}
		if g.gz != "" { // 已有压缩版本（例如上次压缩后删除原文件失败）
			_ = os.Remove(g.raw)
			continue
		}
		todo = append(todo, g.raw)
	}
	workers := r.cfg.CompressWorkers
	if workers <= 0 {
		workers = 1
	}
	if workers > len(todo) {
		workers = len(todo)
	}
	ch := make(chan string)
	var wg sync.WaitGroup
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for src := range ch {
				if err := compressFile(src, r.cfg.CompressLevel); err != nil {
					r.onErr(err)
				}
			}
		}()
	}
	for _, src := range todo {
		select {
		case ch <- src:
		case <-r.done: // 正在关闭：停止派发新的压缩任务
			close(ch)
			wg.Wait()
			return
		}
	}
	close(ch)
	wg.Wait()
}

// compressFile 把 src 压缩为 src.gz：先写 src.gz.tmp，完成后 rename，最后删除 src。
func compressFile(src string, level int) (err error) {
	in, err := os.Open(src)
	if err != nil {
		return fmt.Errorf("tmlog: compress: %w", err)
	}
	defer in.Close()
	fi, err := in.Stat()
	if err != nil {
		return fmt.Errorf("tmlog: compress: %w", err)
	}
	dst := src + ".gz"
	tmp := dst + ".tmp"
	out, err := os.OpenFile(tmp, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, fi.Mode().Perm())
	if err != nil {
		return fmt.Errorf("tmlog: compress: %w", err)
	}
	defer func() {
		if err != nil {
			out.Close()
			_ = os.Remove(tmp)
		}
	}()
	if level == 0 {
		level = gzip.DefaultCompression
	}
	gz, err := gzip.NewWriterLevel(out, level)
	if err != nil {
		return fmt.Errorf("tmlog: compress: %w", err)
	}
	if _, err = io.Copy(gz, in); err != nil {
		return fmt.Errorf("tmlog: compress: %w", err)
	}
	if err = gz.Close(); err != nil {
		return fmt.Errorf("tmlog: compress: %w", err)
	}
	if err = out.Sync(); err != nil {
		return fmt.Errorf("tmlog: compress: %w", err)
	}
	if err = out.Close(); err != nil {
		return fmt.Errorf("tmlog: compress: %w", err)
	}
	if err = os.Rename(tmp, dst); err != nil {
		return fmt.Errorf("tmlog: compress: %w", err)
	}
	_ = chownLike(dst, fi)
	_ = os.Chtimes(dst, fi.ModTime(), fi.ModTime()) // 保留原修改时间，MaxAge 判断不受压缩时间影响
	if err = os.Remove(src); err != nil {
		return fmt.Errorf("tmlog: compress: remove source: %w", err)
	}
	return nil
}

func exists(name string) bool {
	_, err := os.Lstat(name)
	return err == nil
}
