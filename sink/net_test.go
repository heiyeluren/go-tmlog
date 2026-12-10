package sink

import (
	"bufio"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	tmlog "github.com/heiyeluren/go-tmlog"
)

// lineServer 是测试用 TCP 行接收端。
type lineServer struct {
	ln    net.Listener
	mu    sync.Mutex
	lines []string
	conns []net.Conn
}

func newLineServer(t *testing.T, addr string) *lineServer {
	t.Helper()
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	s := &lineServer{ln: ln}
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			s.mu.Lock()
			s.conns = append(s.conns, c)
			s.mu.Unlock()
			go func() {
				sc := bufio.NewScanner(c)
				for sc.Scan() {
					s.mu.Lock()
					s.lines = append(s.lines, sc.Text())
					s.mu.Unlock()
				}
			}()
		}
	}()
	return s
}

func (s *lineServer) count(sub string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := 0
	for _, l := range s.lines {
		if strings.Contains(l, sub) {
			n++
		}
	}
	return n
}

func (s *lineServer) close() {
	s.ln.Close()
	s.mu.Lock()
	for _, c := range s.conns {
		c.Close()
	}
	s.mu.Unlock()
}

func waitFor(t *testing.T, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatal("timeout")
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// T-SINK-01 / 02：全部到达；服务端重启后自动重连
func TestNetWriter_DeliverAndReconnect(t *testing.T) {
	srv := newLineServer(t, "127.0.0.1:0")
	addr := srv.ln.Addr().String()
	w := NewNetWriter("tcp", addr)
	c, err := tmlog.New(tmlog.Config{Outputs: []tmlog.Output{{Writer: w}}, DisableCaller: true, FlushInterval: 10 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	l := c.Logger("id")
	for i := 0; i < 1000; i++ {
		l.Notice("first-batch")
	}
	waitFor(t, func() bool { return srv.count("first-batch") == 1000 })

	srv.close()
	srv2 := newLineServer(t, addr) // 同地址重启
	defer srv2.close()
	waitFor(t, func() bool {
		l.Notice("after-restart")
		c.Flush()
		return srv2.count("after-restart") > 0
	})
}

// T-SINK-03：网络不可用时，文件输出与业务协程不受影响（网络输出使用 drop 策略）
func TestNetWriter_IsolatedFromFileOutput(t *testing.T) {
	// 一个只接受连接、从不读取的服务端：TCP 缓冲写满后写入会超时
	ln, _ := net.Listen("tcp", "127.0.0.1:0")
	defer ln.Close()
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			defer c.Close()
		}
	}()
	dir := t.TempDir()
	drop := tmlog.OverflowDrop
	c, err := tmlog.New(tmlog.Config{
		Outputs: []tmlog.Output{
			{Path: filepath.Join(dir, "app.log")},
			{Writer: NewNetWriter("tcp", ln.Addr().String(), NetOptions{WriteTimeout: 50 * time.Millisecond}), Overflow: &drop},
		},
		Rotate: tmlog.RotateConfig{Cron: tmlog.CronNone}, DisableCaller: true, BufferSize: 64 << 10,
		ErrorHandler: func(error) {},
	})
	if err != nil {
		t.Fatal(err)
	}
	l := c.Logger("id")
	start := time.Now()
	const n = 50000
	for i := 0; i < n; i++ {
		l.Notice("isolation-test-line-with-some-padding-to-fill-buffers")
	}
	elapsed := time.Since(start)
	c.Close()
	data, _ := os.ReadFile(filepath.Join(dir, "app.log"))
	if got := strings.Count(string(data), "\n"); got != n {
		t.Fatalf("file output lost lines: %d/%d", got, n)
	}
	if elapsed > 5*time.Second {
		t.Fatalf("producers were blocked by the slow network output: %v", elapsed)
	}
	s := c.Stats()[1]
	if s.Dropped+s.Lost == 0 {
		t.Fatalf("network output should have dropped/lost data: %+v", s)
	}
}

func TestNetWriter_UDPSplitsByLine(t *testing.T) {
	pc, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer pc.Close()
	w := NewNetWriter("udp", pc.LocalAddr().String(), NetOptions{MaxDatagram: 100})
	defer w.Close()
	payload := strings.Repeat("0123456789012345678901234567890123456789\n", 10) // 410 字节
	if _, err := w.Write([]byte(payload)); err != nil {
		t.Fatal(err)
	}
	buf := make([]byte, 1000)
	got := ""
	pc.SetReadDeadline(time.Now().Add(2 * time.Second))
	for len(got) < len(payload) {
		n, _, err := pc.ReadFrom(buf)
		if err != nil {
			t.Fatal(err)
		}
		if n > 100 || buf[n-1] != '\n' {
			t.Fatalf("datagram %d bytes, last=%q", n, buf[n-1])
		}
		got += string(buf[:n])
	}
	if got != payload {
		t.Fatal("payload mismatch")
	}
}
