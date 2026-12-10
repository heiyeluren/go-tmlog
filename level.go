package tmlog

import (
	"fmt"
	"math/bits"
	"strconv"
	"strings"
)

// Level 是日志级别。单个级别是一个二进制位，多个级别可以按位或组成掩码，
// 与 v1 的 log_level 配置语义一致（fatal:1, warning:2, notice:4, trace:8, debug:16）。
type Level uint32

// 日志级别常量。
const (
	LevelFatal   Level = 1 << iota // 1，错误/致命，v1 中写入 .wf 文件
	LevelWarning                   // 2
	LevelNotice                    // 4，常规请求日志
	LevelTrace                     // 8
	LevelDebug                     // 16

	LevelNone Level = 0
	LevelAll  Level = LevelFatal | LevelWarning | LevelNotice | LevelTrace | LevelDebug
)

// numLevels 是单个级别的数量，用于按级别索引的数组。
const numLevels = 5

var levelNames = [numLevels]string{"FATAL", "WARNING", "NOTICE", "TRACE", "DEBUG"}
var levelLowerNames = [numLevels]string{"fatal", "warning", "notice", "trace", "debug"}

// levelIndex 返回单个级别在数组中的下标；非单个级别返回 -1。
func levelIndex(l Level) int {
	if l == 0 || l&(l-1) != 0 || l > LevelDebug {
		return -1
	}
	return bits.TrailingZeros32(uint32(l))
}

// String 返回级别名称；掩码返回用 "|" 连接的名称。
func (l Level) String() string {
	if i := levelIndex(l); i >= 0 {
		return levelNames[i]
	}
	if l == LevelNone {
		return "NONE"
	}
	var parts []string
	for i := 0; i < numLevels; i++ {
		if l&(1<<i) != 0 {
			parts = append(parts, levelNames[i])
		}
	}
	if l&^LevelAll != 0 {
		parts = append(parts, fmt.Sprintf("0x%x", uint32(l&^LevelAll)))
	}
	return strings.Join(parts, "|")
}

// Enabled 报告掩码 l 是否包含级别 lv。
func (l Level) Enabled(lv Level) bool { return l&lv != 0 }

// ParseLevel 解析级别掩码。支持：
//   - 数字："31"、"7"（v1 语义）；
//   - 名称："fatal|warning|notice"、"fatal,warning"；
//   - 别名："all"、"none"、"error"(=fatal)、"warn"(=warning)、"info"(=notice)；
//   - 阈值写法：">=notice" 表示 notice 及更严重（fatal|warning|notice）。
func ParseLevel(s string) (Level, error) {
	s = strings.TrimSpace(strings.ToLower(s))
	if s == "" {
		return LevelNone, fmt.Errorf("tmlog: empty level")
	}
	if n, err := strconv.ParseUint(s, 10, 32); err == nil {
		if Level(n)&^LevelAll != 0 {
			return LevelNone, fmt.Errorf("tmlog: level %d out of range 0-31", n)
		}
		return Level(n), nil
	}
	if strings.HasPrefix(s, ">=") {
		one, err := parseOneLevel(strings.TrimSpace(s[2:]))
		if err != nil {
			return LevelNone, err
		}
		// 级别越严重数值越小，">=x" 即 x 及所有更小的位。
		return (one << 1) - 1, nil
	}
	var mask Level
	for _, p := range strings.FieldsFunc(s, func(r rune) bool { return r == '|' || r == ',' || r == ' ' }) {
		one, err := parseOneLevel(p)
		if err != nil {
			return LevelNone, err
		}
		mask |= one
	}
	return mask, nil
}

func parseOneLevel(s string) (Level, error) {
	switch s {
	case "fatal", "error", "err":
		return LevelFatal, nil
	case "warning", "warn":
		return LevelWarning, nil
	case "notice", "info":
		return LevelNotice, nil
	case "trace":
		return LevelTrace, nil
	case "debug":
		return LevelDebug, nil
	case "all":
		return LevelAll, nil
	case "none":
		return LevelNone, nil
	}
	return LevelNone, fmt.Errorf("tmlog: unknown level %q", s)
}
