/**
 * @file: tmconfig.go
 * @package: tmconfig
 * @author: heiyeluren
 * @desc: config parse
 * @date: 2013/6/24
 * @history:
 *     2013/6/24 created file
 *     2026/12   v2 审计修复：include 循环检测、filepath、错误带文件与行号、GetAll 返回副本、并发安全
 */

// Package tmconfig 解析 key = value 形式的简单配置文件，支持 # 注释与 include 子文件。
package tmconfig

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
)

// maxIncludeDepth 是 include 的最大嵌套层数。
const maxIncludeDepth = 16

// Config 保存解析后的配置，并发安全。
type Config struct {
	mu   sync.RWMutex
	data map[string]string
}

// NewConfig 创建空配置。
func NewConfig() *Config {
	return &Config{data: make(map[string]string)}
}

const emptyRunes = " \r\t\v"

// Load 加载配置文件。同名 key 后出现的覆盖先出现的；include 路径相对于当前文件所在目录。
// 错误信息包含文件名与行号；include 循环或嵌套过深会返回错误。
func (c *Config) Load(configFile string) error {
	return c.load(configFile, nil)
}

func (c *Config) load(configFile string, stack []string) error {
	abs, err := filepath.Abs(configFile)
	if err != nil {
		abs = filepath.Clean(configFile)
	}
	for _, s := range stack {
		if s == abs {
			return fmt.Errorf("tmconfig: include cycle: %s -> %s", strings.Join(stack, " -> "), abs)
		}
	}
	if len(stack) >= maxIncludeDepth {
		return fmt.Errorf("tmconfig: include depth exceeds %d at %s", maxIncludeDepth, abs)
	}
	stack = append(stack, abs)

	stream, err := os.ReadFile(configFile)
	if err != nil {
		return fmt.Errorf("tmconfig: cannot load config file: %w", err)
	}
	for i, line := range strings.Split(string(stream), "\n") {
		line = strings.Trim(line, emptyRunes)
		if line == "" || line[0] == '#' {
			continue
		}
		if k, v, ok := strings.Cut(line, "="); ok {
			k = strings.Trim(k, emptyRunes)
			if k == "" {
				return fmt.Errorf("tmconfig: %s:%d: empty key", configFile, i+1)
			}
			c.mu.Lock()
			c.data[k] = strings.Trim(v, emptyRunes)
			c.mu.Unlock()
			continue
		}
		// include 子文件：关键字与路径之间允许空格或制表符
		fields := strings.Fields(line)
		if len(fields) == 2 && strings.EqualFold(fields[0], "include") {
			sub := fields[1]
			if !filepath.IsAbs(sub) {
				sub = filepath.Join(filepath.Dir(configFile), sub)
			}
			if err := c.load(sub, stack); err != nil {
				return fmt.Errorf("tmconfig: %s:%d: include %s: %w", configFile, i+1, fields[1], err)
			}
			continue
		}
		return fmt.Errorf("tmconfig: %s:%d: invalid config syntax: %q", configFile, i+1, line)
	}
	return nil
}

// GetAll 返回全部配置的副本。
func (c *Config) GetAll() map[string]string {
	c.mu.RLock()
	defer c.mu.RUnlock()
	m := make(map[string]string, len(c.data))
	for k, v := range c.data {
		m[k] = v
	}
	return m
}

// Get 读取字符串，不存在返回空串。
func (c *Config) Get(key string) string {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.data[key]
}

// Lookup 读取字符串，并报告 key 是否存在。
func (c *Config) Lookup(key string) (string, bool) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	v, ok := c.data[key]
	return v, ok
}

// GetInt 读取 int，不存在或非法返回 0。
func (c *Config) GetInt(key string) int {
	result, err := strconv.Atoi(c.Get(key))
	if err != nil {
		return 0
	}
	return result
}

// GetInt64 读取 int64，不存在或非法返回 0。
func (c *Config) GetInt64(key string) int64 {
	result, err := strconv.ParseInt(c.Get(key), 10, 64)
	if err != nil {
		return 0
	}
	return result
}

// GetSlice 按分隔符切分并去除首尾空白。
func (c *Config) GetSlice(key string, separator string) []string {
	slice := []string{}
	if value := c.Get(key); value != "" {
		for _, part := range strings.Split(value, separator) {
			slice = append(slice, strings.Trim(part, emptyRunes))
		}
	}
	return slice
}

// GetSliceInt 按分隔符切分为 int，非法项跳过。
func (c *Config) GetSliceInt(key string, separator string) []int {
	results := []int{}
	for _, part := range c.GetSlice(key, separator) {
		if result, err := strconv.Atoi(part); err == nil {
			results = append(results, result)
		}
	}
	return results
}
