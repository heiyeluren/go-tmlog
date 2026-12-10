// Package sink 提供 tmlog 的扩展输出。
//
// NetWriter 把日志按行发送到 TCP / UDP / Unix socket（如 Logstash、Vector、Fluent Bit 的行协议输入），
// 断线自动重连（指数退避）、写超时保护。配合 tmlog.Output 使用，并建议把该输出的溢出策略设为
// OverflowDrop，这样网络变慢或中断时只丢网络这一路，文件输出与业务协程不受影响：
//
//	drop := tmlog.OverflowDrop
//	tmlog.New(tmlog.Config{Outputs: []tmlog.Output{
//		{Path: "log/app.log"},
//		{Writer: sink.NewNetWriter("tcp", "127.0.0.1:5170"), Overflow: &drop},
//	}})
package sink

import (
	"bytes"
	"errors"
	"net"
	"strings"
	"sync"
	"time"
)

// ErrUnavailable 表示连接断开且处于重连退避期，本次写入未发送。
var ErrUnavailable = errors.New("sink: connection unavailable (backing off)")

// NetOptions 是 NetWriter 的参数。
type NetOptions struct {
	DialTimeout  time.Duration // 连接超时，默认 1s
	WriteTimeout time.Duration // 写超时，默认 1s
	MaxBackoff   time.Duration // 重连最大退避，默认 5s
	MaxDatagram  int           // UDP 单个数据报上限，默认 60000 字节（按行切分）
}

// NetWriter 是并发安全的网络行输出。
type NetWriter struct {
	network, addr string
	opt           NetOptions

	mu       sync.Mutex
	conn     net.Conn
	nextDial time.Time
	backoff  time.Duration
	closed   bool
}

// NewNetWriter 创建网络输出，连接在第一次写入时建立。network 取 "tcp"、"udp"、"unix" 等。
func NewNetWriter(network, addr string, opts ...NetOptions) *NetWriter {
	w := &NetWriter{network: network, addr: addr}
	if len(opts) > 0 {
		w.opt = opts[0]
	}
	if w.opt.DialTimeout <= 0 {
		w.opt.DialTimeout = time.Second
	}
	if w.opt.WriteTimeout <= 0 {
		w.opt.WriteTimeout = time.Second
	}
	if w.opt.MaxBackoff <= 0 {
		w.opt.MaxBackoff = 5 * time.Second
	}
	if w.opt.MaxDatagram <= 0 {
		w.opt.MaxDatagram = 60000
	}
	return w
}

func (w *NetWriter) connect() error {
	if w.conn != nil {
		return nil
	}
	if time.Now().Before(w.nextDial) {
		return ErrUnavailable
	}
	c, err := net.DialTimeout(w.network, w.addr, w.opt.DialTimeout)
	if err != nil {
		w.fail()
		return err
	}
	w.conn, w.backoff = c, 0
	return nil
}

// fail 关闭连接并安排退避重连。
func (w *NetWriter) fail() {
	if w.conn != nil {
		_ = w.conn.Close()
		w.conn = nil
	}
	if w.backoff == 0 {
		w.backoff = 100 * time.Millisecond
	} else if w.backoff *= 2; w.backoff > w.opt.MaxBackoff {
		w.backoff = w.opt.MaxBackoff
	}
	w.nextDial = time.Now().Add(w.backoff)
}

// Write 发送 p（一批完整的日志行）。失败时返回错误，由 tmlog 计数并交给 FallbackWriter。
func (w *NetWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.closed {
		return 0, net.ErrClosed
	}
	if err := w.connect(); err != nil {
		return 0, err
	}
	if strings.HasPrefix(w.network, "udp") || w.network == "unixgram" {
		return w.writeDatagrams(p)
	}
	_ = w.conn.SetWriteDeadline(time.Now().Add(w.opt.WriteTimeout))
	n, err := w.conn.Write(p)
	if err != nil {
		w.fail()
	}
	return n, err
}

// writeDatagrams 按行切分为不超过 MaxDatagram 的数据报，不拆开单行。
func (w *NetWriter) writeDatagrams(p []byte) (int, error) {
	written := 0
	for len(p) > 0 {
		end := len(p)
		if end > w.opt.MaxDatagram {
			end = bytes.LastIndexByte(p[:w.opt.MaxDatagram], '\n') + 1
			if end <= 0 { // 单行超过上限，截断发送
				end = w.opt.MaxDatagram
			}
		}
		_ = w.conn.SetWriteDeadline(time.Now().Add(w.opt.WriteTimeout))
		n, err := w.conn.Write(p[:end])
		written += n
		if err != nil {
			w.fail()
			return written, err
		}
		p = p[end:]
	}
	return written, nil
}

// Close 关闭连接。
func (w *NetWriter) Close() error {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.closed = true
	if w.conn != nil {
		err := w.conn.Close()
		w.conn = nil
		return err
	}
	return nil
}
