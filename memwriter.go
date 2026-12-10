package tmlog

import (
	"bytes"
	"strings"
	"sync"
)

// MemoryWriter 是并发安全的内存 Writer，便于在业务单元测试中断言日志内容。
type MemoryWriter struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

// Write 实现 io.Writer。
func (m *MemoryWriter) Write(p []byte) (int, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.buf.Write(p)
}

// String 返回全部内容。
func (m *MemoryWriter) String() string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.buf.String()
}

// Lines 返回按行切分的内容（不含结尾空行）。
func (m *MemoryWriter) Lines() []string {
	s := strings.TrimSuffix(m.String(), "\n")
	if s == "" {
		return nil
	}
	return strings.Split(s, "\n")
}

// Reset 清空内容。
func (m *MemoryWriter) Reset() {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.buf.Reset()
}
