package tmlog

import (
	"errors"
	"fmt"
	"math"
	"os"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// 本文件保留 v1 的公开 API，使旧代码无需修改即可编译运行。
//
// v1 中的内部实现符号（G_Log_V、Log_T、Log_Msg_T、Log_Init、Log_Write_File、
// Log_Open_File、G_Once_V、G_Flush_Log_Flag、G_Flush_Lock、Log_Get_File_Suffix）已移除。

// v1 日志级别常量。
//
// Deprecated: 使用 LevelFatal 等类型化常量。
const (
	LOG_TYPE_FATAL   = 1
	LOG_TYPE_WARNING = 2
	LOG_TYPE_NOTICE  = 4
	LOG_TYPE_TRACE   = 8
	LOG_TYPE_DEBUG   = 16
)

// v1 日志级别名称。
//
// Deprecated: 使用 Level.String()。
const (
	LOG_TYPE_FATAL_STR   = "FATAL"
	LOG_TYPE_WARNING_STR = "WARNING"
	LOG_TYPE_NOTICE_STR  = "NOTICE"
	LOG_TYPE_TRACE_STR   = "TRACE"
	LOG_TYPE_DEBUG_STR   = "DEBUG"
)

// G_Log_Type_Map 是 v1 的级别名称表。
//
// Deprecated: 使用 Level.String()。
var G_Log_Type_Map = map[int]string{
	LOG_TYPE_FATAL:   LOG_TYPE_FATAL_STR,
	LOG_TYPE_WARNING: LOG_TYPE_WARNING_STR,
	LOG_TYPE_NOTICE:  LOG_TYPE_NOTICE_STR,
	LOG_TYPE_TRACE:   LOG_TYPE_TRACE_STR,
	LOG_TYPE_DEBUG:   LOG_TYPE_DEBUG_STR,
}

// 配置项 key（v1 + v2 新增）。
const (
	LOG_CONF_NOTICE_FILE_PATH  = "log_notice_file_path"
	LOG_CONF_DEBUG_FILE_PATH   = "log_debug_file_path"
	LOG_CONF_TRACE_FILE_PATH   = "log_trace_file_path"
	LOG_CONF_FATAL_FILE_PATH   = "log_fatal_file_path"
	LOG_CONF_WARNING_FILE_PATH = "log_warning_file_path"

	LOG_CONF_CRON_TIME     = "log_cron_time"
	LOG_CONF_CHAN_BUFFSIZE = "log_chan_buff_size"
	LOG_CONF_FLUSH_TIMER   = "log_flush_timer"
	LOG_CONF_DEBUG_OPEN    = "log_debug_open"
	LOG_CONF_LEVEL         = "log_level"

	// v2 新增
	LOG_CONF_ROTATE_MODE   = "log_rotate_mode"     // suffix | rename
	LOG_CONF_MAX_SIZE_MB   = "log_max_size_mb"     // 单文件上限（MB）
	LOG_CONF_MAX_BACKUPS   = "log_max_backups"     // 保留历史文件数
	LOG_CONF_MAX_AGE_DAYS  = "log_max_age_days"    // 保留天数
	LOG_CONF_COMPRESS      = "log_compress"        // 1 开启 gzip
	LOG_CONF_SYMLINK       = "log_symlink"         // 1 开启符号链接
	LOG_CONF_REOPEN_MS     = "log_reopen_check_ms" // inode 检测间隔（毫秒）
	LOG_CONF_ENCODING      = "log_encoding"        // text | logfmt | json
	LOG_CONF_TIME_FORMAT   = "log_time_format"     // v1 | ms | rfc3339ms | unixms
	LOG_CONF_OVERFLOW      = "log_overflow"        // block | drop | drop_low
	LOG_CONF_FSYNC         = "log_fsync"           // none | interval | always
	LOG_CONF_ADD_CALLER    = "log_add_caller"      // 1（默认）| 0
	LOG_CONF_BUFFER_SIZE   = "log_buffer_size"     // 每个输出的缓冲字节数，优先于 log_chan_buff_size
	LOG_CONF_ID_STYLE      = "log_id_style"        // hex | legacy
	LOG_CONF_ASYNC_FATAL   = "log_async_fatal"     // 1 关闭 Fatal 同步落盘
	LOG_CONF_MAX_MSG_BYTES = "log_max_msg_bytes"   // 单条消息上限

	// v1.1 第二阶段新增
	LOG_CONF_FLUSH_MODE       = "log_flush_mode"        // interval（默认）| size | immediate
	LOG_CONF_FLUSH_SIZE       = "log_flush_size"        // 容量刷盘阈值，支持 100KB / 1MB / 字节数
	LOG_CONF_CRASH_SAFE       = "log_crash_safe"        // 1 开启崩溃安全缓冲（mmap）
	LOG_CONF_CALLER_LEVELS    = "log_caller_levels"     // 输出调用位置的级别，如 fatal|warning
	LOG_CONF_STACK_LEVELS     = "log_stack_levels"      // 自动附加调用栈的级别，如 fatal
	LOG_CONF_SAMPLE_FIRST     = "log_sample_first"      // 采样：窗口内前 N 条照写（>0 开启采样）
	LOG_CONF_SAMPLE_AFTER     = "log_sample_thereafter" // 采样：之后每 M 条写 1 条
	LOG_CONF_SAMPLE_TICK_MS   = "log_sample_tick_ms"    // 采样窗口（毫秒），默认 1000
	LOG_CONF_SAMPLE_LEVELS    = "log_sample_levels"     // 参与采样的级别，默认 notice|trace|debug
	LOG_CONF_REDACT_KEYS      = "log_redact_keys"       // 按字段名脱敏，逗号分隔，如 password,token
	LOG_CONF_REDACT_PATTERNS  = "log_redact_patterns"   // 内置模式脱敏：phone,idcard,email,bankcard
	LOG_CONF_FALLBACK         = "log_fallback"          // 写失败兜底：stderr | none
	LOG_CONF_COMPRESS_LEVEL   = "log_compress_level"    // gzip 级别 1-9
	LOG_CONF_COMPRESS_WORKERS = "log_compress_workers"  // 并行压缩协程数
	LOG_CONF_DROP_PAGE_CACHE  = "log_drop_page_cache"   // 1 切割时释放页缓存（Linux）
	LOG_CONF_PREALLOCATE      = "log_preallocate"       // 1 预分配文件空间（Linux，需 max_size）
)

// ParseSize 解析容量配置："100KB"、"1MB"、"64k"、"4096"（字节），不区分大小写。
func ParseSize(s string) (int, error) {
	t := strings.ToUpper(strings.TrimSpace(s))
	mul := 1
	for _, u := range []struct {
		suffix string
		mul    int
	}{{"KB", 1 << 10}, {"MB", 1 << 20}, {"GB", 1 << 30}, {"K", 1 << 10}, {"M", 1 << 20}, {"G", 1 << 30}, {"B", 1}} {
		if strings.HasSuffix(t, u.suffix) {
			t, mul = strings.TrimSpace(strings.TrimSuffix(t, u.suffix)), u.mul
			break
		}
	}
	n, err := strconv.Atoi(t)
	if err != nil || n < 0 {
		return 0, fmt.Errorf("invalid size %q", s)
	}
	if n > math.MaxInt/mul {
		return 0, fmt.Errorf("size %q overflows int on this platform", s)
	}
	return n * mul, nil
}

// v1 的 log_chan_buff_size 是"消息条数"，v2 改为字节缓冲：按每条约 256 字节换算并限定范围。
const (
	legacyBytesPerMsg = 256
	minBufferSize     = 64 << 10
	maxBufferSize     = 64 << 20
)

var levelFileKeys = []struct {
	key   string
	level Level
}{
	{LOG_CONF_FATAL_FILE_PATH, LevelFatal},
	{LOG_CONF_WARNING_FILE_PATH, LevelWarning},
	{LOG_CONF_NOTICE_FILE_PATH, LevelNotice},
	{LOG_CONF_TRACE_FILE_PATH, LevelTrace},
	{LOG_CONF_DEBUG_FILE_PATH, LevelDebug},
}

// ParseConfigMap 把 v1 风格的配置 map（或 tmconfig 读取的结果）转换为 Config。
// 五个文件路径为必填；数值非法、取值非法都会返回带 key 名的错误；未知 key 被忽略。
func ParseConfigMap(m map[string]string) (Config, error) {
	var cfg Config
	get := func(k string) (string, bool) {
		v, ok := m[k]
		return strings.TrimSpace(v), ok && strings.TrimSpace(v) != ""
	}
	var missing []string
	paths := map[string]Level{}
	var order []string
	for _, lk := range levelFileKeys {
		p, ok := get(lk.key)
		if !ok {
			missing = append(missing, lk.key)
			continue
		}
		if _, seen := paths[p]; !seen {
			order = append(order, p)
		}
		paths[p] |= lk.level
	}
	if len(missing) > 0 {
		sort.Strings(missing)
		return cfg, errorf("missing config item(s): %s", strings.Join(missing, ", "))
	}
	for _, p := range order {
		cfg.Outputs = append(cfg.Outputs, Output{Path: p, Levels: paths[p]})
	}

	var err error
	intVal := func(k string, def int) int {
		v, ok := get(k)
		if !ok || err != nil {
			return def
		}
		n, e := strconv.Atoi(v)
		if e != nil || n < 0 {
			err = errorf("config %s=%q: want a non-negative integer", k, v)
			return def
		}
		return n
	}
	boolVal := func(k string, def bool) bool {
		v, ok := get(k)
		if !ok || err != nil {
			return def
		}
		switch strings.ToLower(v) {
		case "1", "true", "on", "yes":
			return true
		case "0", "false", "off", "no":
			return false
		}
		err = errorf("config %s=%q: want 0 or 1", k, v)
		return def
	}
	enumVal := func(k string, allowed ...string) string {
		v, ok := get(k)
		if !ok || err != nil {
			return ""
		}
		v = strings.ToLower(v)
		for _, a := range allowed {
			if v == a {
				return v
			}
		}
		err = errorf("config %s=%q: want one of %s", k, v, strings.Join(allowed, ", "))
		return ""
	}

	cfg.Rotate.Cron = enumVal(LOG_CONF_CRON_TIME, CronDay, CronHour, CronTen, CronNone)
	cfg.Rotate.Mode = enumVal(LOG_CONF_ROTATE_MODE, RotateSuffix, RotateRename)
	cfg.Rotate.MaxSizeMB = intVal(LOG_CONF_MAX_SIZE_MB, 0)
	cfg.Rotate.MaxBackups = intVal(LOG_CONF_MAX_BACKUPS, 0)
	cfg.Rotate.MaxAgeDays = intVal(LOG_CONF_MAX_AGE_DAYS, 0)
	cfg.Rotate.Compress = boolVal(LOG_CONF_COMPRESS, false)
	cfg.Rotate.Symlink = boolVal(LOG_CONF_SYMLINK, false)
	cfg.Rotate.ReopenCheck = time.Duration(intVal(LOG_CONF_REOPEN_MS, 0)) * time.Millisecond

	if n := intVal(LOG_CONF_CHAN_BUFFSIZE, 0); n > 0 {
		cfg.BufferSize = clampInt(n*legacyBytesPerMsg, minBufferSize, maxBufferSize)
	}
	if n := intVal(LOG_CONF_BUFFER_SIZE, 0); n > 0 {
		cfg.BufferSize = clampInt(n, 4<<10, maxBufferSize)
	}
	cfg.FlushInterval = time.Duration(intVal(LOG_CONF_FLUSH_TIMER, 0)) * time.Millisecond
	cfg.Debug = boolVal(LOG_CONF_DEBUG_OPEN, false)
	cfg.DisableCaller = !boolVal(LOG_CONF_ADD_CALLER, true)
	cfg.AsyncFatal = boolVal(LOG_CONF_ASYNC_FATAL, false)
	cfg.MaxMessageBytes = intVal(LOG_CONF_MAX_MSG_BYTES, 0)
	cfg.Encoding = enumVal(LOG_CONF_ENCODING, EncodingText, EncodingLogfmt, EncodingJSON)
	switch enumVal(LOG_CONF_FLUSH_MODE, "interval", "size", "immediate") {
	case "size":
		cfg.FlushMode = FlushBySize
	case "immediate":
		cfg.FlushMode = FlushImmediate
	}
	if v, ok := get(LOG_CONF_FLUSH_SIZE); ok && err == nil {
		n, serr := ParseSize(v)
		if serr != nil {
			err = errorf("config %s=%q: %v", LOG_CONF_FLUSH_SIZE, v, serr)
		}
		cfg.FlushSize = n
	}
	cfg.CrashSafe = boolVal(LOG_CONF_CRASH_SAFE, false)
	cfg.Rotate.CompressLevel = intVal(LOG_CONF_COMPRESS_LEVEL, 0)
	cfg.Rotate.CompressWorkers = intVal(LOG_CONF_COMPRESS_WORKERS, 0)
	cfg.Rotate.DropPageCache = boolVal(LOG_CONF_DROP_PAGE_CACHE, false)
	cfg.Rotate.Preallocate = boolVal(LOG_CONF_PREALLOCATE, false)
	levelVal := func(k string) Level {
		v, ok := get(k)
		if !ok || err != nil {
			return 0
		}
		lv, perr := ParseLevel(v)
		if perr != nil {
			err = errorf("config %s=%q: %v", k, v, perr)
		}
		return lv
	}
	cfg.CallerLevels = levelVal(LOG_CONF_CALLER_LEVELS)
	cfg.StackLevels = levelVal(LOG_CONF_STACK_LEVELS)
	if first := intVal(LOG_CONF_SAMPLE_FIRST, 0); first > 0 {
		cfg.Sampling = &SamplingConfig{First: first, Thereafter: intVal(LOG_CONF_SAMPLE_AFTER, 0),
			Tick:   time.Duration(intVal(LOG_CONF_SAMPLE_TICK_MS, 0)) * time.Millisecond,
			Levels: levelVal(LOG_CONF_SAMPLE_LEVELS)}
	}
	var red RedactConfig
	if v, ok := get(LOG_CONF_REDACT_KEYS); ok {
		red.Keys = map[string]Masker{}
		for _, k := range strings.Split(v, ",") {
			if k = strings.TrimSpace(k); k != "" {
				red.Keys[k] = nil
			}
		}
	}
	if v, ok := get(LOG_CONF_REDACT_PATTERNS); ok && err == nil {
		for _, n := range strings.Split(v, ",") {
			p, found := BuiltinRedactPattern(n)
			if !found {
				err = errorf("config %s: unknown pattern %q (want phone, idcard, email, bankcard)", LOG_CONF_REDACT_PATTERNS, n)
				break
			}
			red.Patterns = append(red.Patterns, p)
		}
	}
	if len(red.Keys) > 0 || len(red.Patterns) > 0 {
		cfg.Redact = &red
	}
	if enumVal(LOG_CONF_FALLBACK, "stderr", "none") == "stderr" {
		cfg.FallbackWriter = os.Stderr
	}
	cfg.LogIDStyle = enumVal(LOG_CONF_ID_STYLE, "hex", "legacy")

	switch enumVal(LOG_CONF_TIME_FORMAT, "v1", "ms", "rfc3339ms", "unixms") {
	case "v1":
		cfg.TimeFormat = TimeV1
	case "ms":
		cfg.TimeFormat = TimeMilli
	case "rfc3339ms":
		cfg.TimeFormat = TimeRFC3339Milli
	case "unixms":
		cfg.TimeFormat = TimeUnixMilli
	}
	switch enumVal(LOG_CONF_OVERFLOW, "block", "drop", "drop_low") {
	case "drop":
		cfg.Overflow = OverflowDrop
	case "drop_low":
		cfg.Overflow = OverflowDropLow
	}
	switch enumVal(LOG_CONF_FSYNC, "none", "interval", "always") {
	case "interval":
		cfg.Fsync = FsyncInterval
	case "always":
		cfg.Fsync = FsyncAlways
	}
	if err != nil {
		return cfg, err
	}

	if v, ok := get(LOG_CONF_LEVEL); ok {
		lv, perr := ParseLevel(v)
		if perr != nil {
			return cfg, errorf("config %s=%q: %v", LOG_CONF_LEVEL, v, perr)
		}
		if lv == LevelNone {
			cfg.Disabled = true
		}
		cfg.Level = lv
	}
	return cfg, nil
}

func clampInt(v, lo, hi int) int {
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}

// ErrAlreadyStarted 表示 Log_Start / Log_Run 已经调用过。
var ErrAlreadyStarted = errors.New("tmlog: already started")

var (
	startMu sync.Mutex
	started *Core
)

// Log_Start 解析 v1 配置 map，创建 Core 并设为默认。返回所有配置与文件错误。
func Log_Start(conf map[string]string) error {
	startMu.Lock()
	defer startMu.Unlock()
	if started != nil {
		return ErrAlreadyStarted
	}
	cfg, err := ParseConfigMap(conf)
	if err != nil {
		return err
	}
	c, err := New(cfg)
	if err != nil {
		return err
	}
	started = c
	SetDefault(c)
	return nil
}

// Log_Run 启动日志库（v1 API）。与 v1 不同，它不再需要在单独协程中调用，
// 也不会静默吞掉错误：失败时错误写到 stderr，日志回退到 stderr 输出。
// 需要拿到错误请使用 Log_Start。
func Log_Run(conf map[string]string) {
	if err := Log_Start(conf); err != nil {
		stderrError(err)
	}
}

// Log_Flush 刷出默认 Core 的全部缓冲。
func Log_Flush() error { return Default().Flush() }

// Log_Close 刷出并关闭默认 Core，建议在 main 退出前 defer 调用。
func Log_Close() error { return Default().Close() }

// Log_Is_Debug 报告默认 Core 是否开启调试。
//
// Deprecated: 保留用于兼容。
func Log_Is_Debug() bool { return Default().debug }

// Log_Debug_Print 向 stderr 打印调试信息。v2 中库内部不再调用它。
//
// Deprecated: 保留用于兼容。
func Log_Debug_Print(msg string, v interface{}) {
	if c := captureCaller(1); c != nil {
		fmt.Fprintf(os.Stderr, "[tmlog debug call=%s file=%s line=%d] %s %v\n", c.Function, c.File, c.Line, msg, v)
		return
	}
	fmt.Fprintf(os.Stderr, "[tmlog debug] %s %v\n", msg, v)
}

// Log_Get_Os_Separator 返回路径中使用的分隔符。
//
// Deprecated: 使用 path/filepath。
func Log_Get_Os_Separator(path_name string) string {
	if strings.ContainsRune(path_name, '\\') {
		return "\\"
	}
	return "/"
}
