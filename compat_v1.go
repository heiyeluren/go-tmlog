package tmlog

import (
	"os"
	"sync"
	"time"
)

// 本文件保留 v1.0.0 中导出但属于实现细节的符号，使引用了它们的旧代码在 v1.1 下仍能编译。
// 这些符号不再反映日志库的运行状态，新代码请勿使用。

// LOG_CONF_TYPE_STR / LOG_CONF_TYPE_NUM 是 v1 配置项的值类型。
//
// Deprecated: 仅为兼容保留。
const (
	LOG_CONF_TYPE_STR = 1
	LOG_CONF_TYPE_NUM = 2
)

// G_Conf_Item_Map 是 v1 的配置项类型表。
//
// Deprecated: 仅为兼容保留。
var G_Conf_Item_Map map[string]int = map[string]int{
	LOG_CONF_NOTICE_FILE_PATH:  LOG_CONF_TYPE_STR,
	LOG_CONF_DEBUG_FILE_PATH:   LOG_CONF_TYPE_STR,
	LOG_CONF_TRACE_FILE_PATH:   LOG_CONF_TYPE_STR,
	LOG_CONF_FATAL_FILE_PATH:   LOG_CONF_TYPE_STR,
	LOG_CONF_WARNING_FILE_PATH: LOG_CONF_TYPE_STR,
	LOG_CONF_CRON_TIME:         LOG_CONF_TYPE_STR,
	LOG_CONF_CHAN_BUFFSIZE:     LOG_CONF_TYPE_NUM,
	LOG_CONF_FLUSH_TIMER:       LOG_CONF_TYPE_NUM,
	LOG_CONF_DEBUG_OPEN:        LOG_CONF_TYPE_NUM,
	LOG_CONF_LEVEL:             LOG_CONF_TYPE_NUM,
}

// G_Conf_FileToType_Map 是 v1 的文件配置项与级别的映射。
//
// Deprecated: 仅为兼容保留。
var G_Conf_FileToType_Map map[string]int = map[string]int{
	LOG_CONF_NOTICE_FILE_PATH:  LOG_TYPE_NOTICE,
	LOG_CONF_DEBUG_FILE_PATH:   LOG_TYPE_DEBUG,
	LOG_CONF_TRACE_FILE_PATH:   LOG_TYPE_TRACE,
	LOG_CONF_FATAL_FILE_PATH:   LOG_TYPE_FATAL,
	LOG_CONF_WARNING_FILE_PATH: LOG_TYPE_WARNING,
}

// Log_Msg_T 是 v1 的单条日志结构。
//
// Deprecated: 仅为兼容保留。
type Log_Msg_T struct {
	LogType int
	LogData string
}

// Log_T 是 v1 的全局运行状态结构。
//
// Deprecated: 仅为兼容保留，v1.1 中不再反映运行状态。
type Log_T struct {
	LogChan           chan Log_Msg_T
	FlushLogChan      chan bool
	LogFilePath       map[int]string
	LogNoticeFilePath string
	LogErrorFilePath  string
	LogCronTime       string
	LogChanBuffSize   int
	LogFlushTimer     int
	MergeLogFile      map[string]string
	MergeLogFd        map[string]*os.File
	RunConfigMap      map[string]string
	LogDebugOpen      bool
	LogLevel          int
}

// v1 的全局变量。
//
// Deprecated: 仅为兼容保留。
var (
	G_Log_V          *Log_T      = &Log_T{}
	G_Once_V         sync.Once   //nolint
	G_Flush_Log_Flag bool        = false
	G_Flush_Lock     *sync.Mutex = &sync.Mutex{}
)

// Log_Init 在 v1 中做初始化；v1.1 中初始化由 Log_Start / New 完成，本函数为空操作。
//
// Deprecated: 使用 Log_Start。
func Log_Init() {}

// Log_Write_File 按 v1 语义写一条日志（转发给默认 Core）。
//
// Deprecated: 使用 Logger 的方法。
func Log_Write_File(log_msg Log_Msg_T) {
	NewLogger("").Log(Level(log_msg.LogType), log_msg.LogData)
}

// Log_Open_File 在 v1 中打开/切割文件；v1.1 中由 RotatingFile 自动完成，本函数为空操作。
//
// Deprecated: 不再需要。
func Log_Open_File() error { return nil }

// Log_Get_File_Suffix 返回 v1 风格的小时级文件后缀（v1 的缺省切割周期）。
//
// Deprecated: 文件名由 RotatingFile 生成。
func Log_Get_File_Suffix() string { return time.Now().Format("20060102_15") }
