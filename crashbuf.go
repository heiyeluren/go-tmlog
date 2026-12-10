package tmlog

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"os"
	"sort"
	"sync/atomic"
	"time"
	"unsafe"
)

// 崩溃安全缓冲（CrashSafe）。
//
// 异步输出的两段缓冲不放在堆上，而是映射到日志文件旁的 <日志>.mmbuf（MAP_SHARED）。
// 写入方把日志拷贝进映射内存后，即使进程随后被 kill -9、panic 退出或 OOM，
// 这些字节仍保留在操作系统的页缓存里并最终落到 .mmbuf 文件；下次启动时自动补写进日志文件。
//
// 能防：进程崩溃。不能防：机器断电 / 内核崩溃（页缓存尚未写回磁盘），这需要 FsyncAlways。
//
// 文件布局：
//
//	[0, 4096)        文件头：magic(8) version(8) segSize(8) | seg0 state(8) gen(8) | seg1 state(8) gen(8)
//	[4096, +segSize) 段 0 数据
//	[...,  +segSize) 段 1 数据
//
// 段状态：0 空闲（已写出或未使用）、1 活跃（正在接收写入）。
// 每次激活分配递增的代号 gen，恢复时按 gen 从小到大补写，保证先后顺序。
// 数据区在激活时清零；恢复时以 NUL 区分"未写完/未写"的区域，只保留完整的行。
// 语义为"至少一次"：若崩溃恰好发生在一段已写出、尚未标记空闲之间，该段可能被重复补写。

const (
	crashMagic      = "TMLOGMB1"
	crashVersion    = 1
	crashHeaderSize = 4096
	segFree         = 0
	segActive       = 1
)

type crashBuffer struct {
	f       *os.File
	mem     []byte
	segSize int
	nextGen atomic.Uint64
}

func (cb *crashBuffer) u64(off int) *uint64 {
	return (*uint64)(unsafe.Pointer(&cb.mem[off]))
}

func (cb *crashBuffer) stateOf(i int) *uint64 { return cb.u64(24 + i*16) }
func (cb *crashBuffer) genOf(i int) *uint64   { return cb.u64(32 + i*16) }

// segment 返回第 i 段（数据位于映射内存中）。
func (cb *crashBuffer) segment(i, limit int) *segment {
	off := crashHeaderSize + i*cb.segSize
	s := &segment{buf: cb.mem[off : off+limit : off+limit], crash: cb, idx: i}
	s.settled.Store(0)
	s.firstFail.Store(-1)
	s.reserved.Store(0)
	return s
}

func (cb *crashBuffer) activate(i int) {
	atomic.StoreUint64(cb.genOf(i), cb.nextGen.Add(1))
	atomic.StoreUint64(cb.stateOf(i), segActive)
}

func (cb *crashBuffer) release(i int) {
	atomic.StoreUint64(cb.stateOf(i), segFree)
}

// close 在正常关闭（缓冲已全部写出）后调用：两段都标记空闲，解除映射。
func (cb *crashBuffer) close() error {
	cb.release(0)
	cb.release(1)
	err := unmapFile(cb.mem)
	if cerr := cb.f.Close(); err == nil {
		err = cerr
	}
	return err
}

func pageAlign(n int) int { return (n + 4095) &^ 4095 }

// errCrashLocked 表示 .mmbuf 已被另一个实例（本进程的另一个 Core 或其他进程）占用。
var errCrashLocked = errors.New("tmlog: crash buffer is in use by another logger instance (one .mmbuf per log file)")

// openCrashBuffer 打开（或创建）崩溃安全缓冲文件：
//  1. 先加独占锁（flock），防止两个实例共用同一个 .mmbuf 互相破坏；
//  2. 读取上次遗留的数据，交给 deliver 写入日志（应已落盘）；
//  3. 只有 deliver 成功后才重新初始化缓冲。deliver 失败时把原文件改名为 .mmbuf.failed.<时间戳> 保留，
//     并返回错误（本次运行不启用 CrashSafe），保证遗留数据不会因补写失败或再次崩溃而丢失。
func openCrashBuffer(path string, limit int, deliver func([]byte) error) (cb *crashBuffer, recoveredLines int, err error) {
	if !mmapSupported {
		return nil, 0, errors.New("tmlog: CrashSafe is not supported on this platform")
	}
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0o644)
	if err != nil {
		return nil, 0, fmt.Errorf("tmlog: open crash buffer: %w", err)
	}
	if err := lockFile(f); err != nil {
		f.Close()
		return nil, 0, errCrashLocked
	}
	fail := func(e error) (*crashBuffer, int, error) {
		f.Close() // 关闭即释放锁
		return nil, 0, e
	}
	old, err := io.ReadAll(f)
	if err != nil {
		return fail(fmt.Errorf("tmlog: read crash buffer: %w", err))
	}
	if recovered := recoverCrashData(old); len(recovered) > 0 {
		if derr := deliver(recovered); derr != nil {
			kept := fmt.Sprintf("%s.failed.%d", path, time.Now().UnixNano())
			_ = os.Rename(path, kept)
			return fail(fmt.Errorf("tmlog: write recovered logs failed, kept in %s: %w", kept, derr))
		}
		recoveredLines = bytes.Count(recovered, []byte{'\n'})
	}
	segSize := pageAlign(limit)
	size := crashHeaderSize + 2*segSize
	if err := f.Truncate(int64(size)); err != nil {
		return fail(fmt.Errorf("tmlog: size crash buffer: %w", err))
	}
	mem, err := mapFile(f, size)
	if err != nil {
		return fail(fmt.Errorf("tmlog: mmap crash buffer: %w", err))
	}
	clear(mem[:crashHeaderSize]) // 数据区在段激活时清零
	copy(mem, crashMagic)
	binary.LittleEndian.PutUint64(mem[8:], crashVersion)
	binary.LittleEndian.PutUint64(mem[16:], uint64(segSize))
	return &crashBuffer{f: f, mem: mem, segSize: segSize}, recoveredLines, nil
}

// recoverCrashData 从上次遗留的缓冲文件中取出未写出的完整日志行，按代号顺序拼接。
// 文件损坏、版本不符时返回 nil（安全忽略）。
func recoverCrashData(b []byte) []byte {
	if len(b) < crashHeaderSize || string(b[:8]) != crashMagic ||
		binary.LittleEndian.Uint64(b[8:]) != crashVersion {
		return nil
	}
	segSize := int(binary.LittleEndian.Uint64(b[16:]))
	if segSize <= 0 || segSize%4096 != 0 || len(b) < crashHeaderSize+2*segSize {
		return nil
	}
	type seg struct {
		gen  uint64
		data []byte
	}
	var segs []seg
	for i := 0; i < 2; i++ {
		if binary.LittleEndian.Uint64(b[24+i*16:]) != segActive {
			continue
		}
		off := crashHeaderSize + i*segSize
		segs = append(segs, seg{binary.LittleEndian.Uint64(b[32+i*16:]), b[off : off+segSize]})
	}
	sort.Slice(segs, func(i, j int) bool { return segs[i].gen < segs[j].gen })
	var out []byte
	for _, s := range segs {
		out = appendCompleteLines(out, s.data)
	}
	return out
}

// appendCompleteLines 把以 NUL 分隔的若干数据块中的完整行（以 '\n' 结尾）追加到 out。
// NUL 区域是预留后未写入或写了一半的部分：每块末尾不完整的行被丢弃，块与块之间互不拼接。
func appendCompleteLines(out, data []byte) []byte {
	for len(data) > 0 {
		// 跳过 NUL
		i := 0
		for i < len(data) && data[i] == 0 {
			i++
		}
		data = data[i:]
		if len(data) == 0 {
			break
		}
		end := bytes.IndexByte(data, 0)
		chunk := data
		if end >= 0 {
			chunk, data = data[:end], data[end:]
		} else {
			data = nil
		}
		if nl := bytes.LastIndexByte(chunk, '\n'); nl >= 0 {
			out = append(out, chunk[:nl+1]...)
		}
	}
	return out
}
