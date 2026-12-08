// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package iostream

import (
	"bytes"
	"errors"
	"io"
	"net"
	"strings"
	"sync"
	"testing"
	"testing/iotest"
	"time"
)

func TestNormalizeListenAddr(t *testing.T) {
	// 并行化：本测试不依赖 t.Setenv/全局可变状态。
	t.Parallel()
	cases := []struct{ in, want string }{
		{":2222", "127.0.0.1:2222"},
		{"127.0.0.1:2222", "127.0.0.1:2222"},
		{"0.0.0.0:2222", "0.0.0.0:2222"},
		{"10.0.0.1:2222", "10.0.0.1:2222"},
		{"", ""},
	}
	for _, tc := range cases {
		if got := NormalizeListenAddr(tc.in); got != tc.want {
			t.Fatalf("NormalizeListenAddr(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

// TestWriteFull_LoopsOnShortWrite 钉住「写足」语义（2026-12-08 由 pkg/tunnel 两份副本
// 收敛到本函数后，判据一并迁来）：
//   - 无论 w 单次只吃多少字节，最终必须写足全部输入；
//   - `(0, nil)` 这种违约写入 ⇒ io.ErrShortWrite（不得死循环）；
//   - `n > len(p)` 同样违约 ⇒ io.ErrShortWrite（不得切片越界 panic）。
func TestWriteFull_LoopsOnShortWrite(t *testing.T) {
	t.Parallel()
	payload := bytes.Repeat([]byte("abc"), 5000) // 15000 B
	for _, limit := range []int{1, 7, 4096} {
		var buf bytes.Buffer
		if err := WriteFull(&shortWriter{w: &buf, limit: limit}, payload); err != nil {
			t.Fatalf("limit=%d WriteFull: %v", limit, err)
		}
		if !bytes.Equal(buf.Bytes(), payload) {
			t.Fatalf("limit=%d 字节不完整: got %d want %d", limit, buf.Len(), len(payload))
		}
	}
	if err := WriteFull(zeroWriter{}, []byte("x")); err != io.ErrShortWrite {
		t.Fatalf("(0,nil) 违约写入应返回 io.ErrShortWrite, got %v", err)
	}
	if err := WriteFull(overWriter{}, []byte("xy")); err != io.ErrShortWrite {
		t.Fatalf("n>len(p) 违约写入应返回 io.ErrShortWrite, got %v", err)
	}
}

type zeroWriter struct{}

func (zeroWriter) Write(p []byte) (int, error) { return 0, nil }

// overWriter 违反「n ≤ len(p)」契约（返回比输入更多的字节数）。
type overWriter struct{}

func (overWriter) Write(p []byte) (int, error) { return len(p) + 1, nil }

func TestWriteFullPartialWrite(t *testing.T) {
	// 并行化：本测试不依赖 t.Setenv/全局可变状态。
	t.Parallel()
	var buf bytes.Buffer
	short := &shortWriter{w: &buf, limit: 3}
	if err := WriteFull(short, []byte("hello world")); err != nil {
		t.Fatalf("WriteFull: %v", err)
	}
	if buf.String() != "hello world" {
		t.Fatalf("WriteFull 部分写未写满: %q", buf.String())
	}
	shortErr := &shortWriter{w: &buf, limit: 0, err: io.ErrShortWrite}
	if err := WriteFull(shortErr, []byte("x")); err != io.ErrShortWrite {
		t.Fatalf("应传播 ErrShortWrite, got %v", err)
	}
}

type shortWriter struct {
	w     *bytes.Buffer
	limit int
	err   error
}

func (s *shortWriter) Write(p []byte) (int, error) {
	if s.err != nil {
		return 0, s.err
	}
	if len(p) > s.limit {
		p = p[:s.limit]
	}
	return s.w.Write(p)
}

// TestCopyFullShortWriteNotTruncated 钉住 CopyFull 对短写目标必须写足全部输入。
// 回归背景：io.Copy 的通用循环遇到 (n<len(p), nil) 的短写会返回 io.ErrShortWrite 并
// **提前结束**——这正是 tunnel 明文响应体、leaf 转发 body、中继泵送与 Pump 在 >64 KB
// 载荷上静默截断的根因（见 CopyFull 文档的实测量值）。
func TestCopyFullShortWriteNotTruncated(t *testing.T) {
	// 并行化：本测试不依赖 t.Setenv/全局可变状态。
	t.Parallel()
	payload := bytes.Repeat([]byte("payload-"), 25000) // 200000 B，远超窗口
	for _, limit := range []int{1, 4096, 32768} {
		var buf bytes.Buffer
		dst := &shortWriter{w: &buf, limit: limit}
		n, err := CopyFull(dst, bytes.NewReader(payload))
		if err != nil {
			t.Fatalf("limit=%d CopyFull: %v", limit, err)
		}
		if n != int64(len(payload)) {
			t.Fatalf("limit=%d 计数不符: got %d want %d", limit, n, len(payload))
		}
		if !bytes.Equal(buf.Bytes(), payload) {
			t.Fatalf("limit=%d 短写目标被截断: got %d bytes want %d", limit, buf.Len(), len(payload))
		}
	}

	// 读源错误必须原样返回（不得被当正常结束）。
	sentinel := errors.New("read boom")
	var sink bytes.Buffer
	if _, err := CopyFull(&sink, iotest.ErrReader(sentinel)); !errors.Is(err, sentinel) {
		t.Fatalf("读源错误应原样返回, got %v", err)
	}
	// 违反 io.Writer 契约（0, nil）必须报错而非死循环。
	if _, err := CopyFull(zeroWriter{}, strings.NewReader("x")); !errors.Is(err, io.ErrShortWrite) {
		t.Fatalf("(0,nil) 违约写入应返回 io.ErrShortWrite, got %v", err)
	}
}

func TestPumpHalfCloseKeepsInFlight(t *testing.T) {
	// 并行化：本测试不依赖 t.Setenv/全局可变状态。
	t.Parallel()
	a, b := netPipePair(t)
	defer a.Close()
	defer b.Close()

	// a 写半段后 CloseWrite（半关闭）；pump 应传播，b 读到完整数据。
	go func() {
		_, _ = a.Write([]byte("ping"))
		_ = a.(*netTCPConn).CloseWrite()
	}()
	got := make(chan string, 1)
	go func() {
		buf, _ := io.ReadAll(b)
		got <- string(buf)
	}()
	select {
	case s := <-got:
		if s != "ping" {
			t.Fatalf("pump 读侧数据 = %q, want ping", s)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("pump 未读到数据")
	}
}

func TestPumpNonCooperativeForceClose(t *testing.T) {
	// 并行化：本测试不依赖 t.Setenv/全局可变状态。
	t.Parallel()
	// a 是真实 TCP 端：测试向对端写"ping"+CloseWrite 后 a 读到数据+EOF（g1 方向完成）。
	ls, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ls.Close()
	serverCh := make(chan net.Conn, 1)
	go func() {
		c, aerr := ls.Accept()
		if aerr != nil {
			return
		}
		serverCh <- c
	}()
	client, derr := net.Dial("tcp", ls.Addr().String())
	if derr != nil {
		t.Fatal(derr)
	}
	defer client.Close()
	server := <-serverCh
	defer server.Close()

	// b 是非合作端：Read 永久阻塞直到 Close，且 CloseWrite 是 no-op（不解读阻塞）——
	// 使 g2 方向在宽限期内持续阻塞，验证 Pump 超时路径强制关闭两端。
	b := &blockingEnd{closed: make(chan struct{})}
	defer b.Close()

	go func() {
		_, _ = server.Write([]byte("ping"))
		_ = server.(*net.TCPConn).CloseWrite()
	}()

	done := make(chan struct{})
	go func() {
		Pump(client, b, 100*time.Millisecond)
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("Pump 未在宽限期后强制关闭返回（非合作对端应被强制释放）")
	}
}

// abortableEnd 实现 ReadWriteCloser + Abort（模拟 mux.Stream 的强制关闭路径）。
type abortableEnd struct {
	closed  bool
	aborted bool
}

func (e *abortableEnd) Read([]byte) (int, error)    { return 0, io.EOF }
func (e *abortableEnd) Write(p []byte) (int, error) { return len(p), nil }
func (e *abortableEnd) Close() error                { e.closed = true; return nil }
func (e *abortableEnd) Abort() error                { e.aborted = true; return nil }

// TestForceClose_UsesAbortPreferentially（P0-3 回归）：
// 强制关闭优先用 Abort()（mux.Stream 在 writeCh 打满时 Close 会永久阻塞），
// 无 Abort 的类型退化为 Close。
func TestForceClose_UsesAbortPreferentially(t *testing.T) {
	// 并行化：本测试不依赖 t.Setenv/全局可变状态。
	t.Parallel()
	end := &abortableEnd{}
	ForceClose(end)
	if !end.aborted || end.closed {
		t.Fatalf("ForceClose 应优先 Abort, aborted=%v closed=%v", end.aborted, end.closed)
	}
	// 无 Abort 的类型退化为 Close。
	plain := &blockingEnd{closed: make(chan struct{})}
	ForceClose(plain)
	select {
	case <-plain.closed:
	default:
		t.Fatal("无 Abort 的 ForceClose 应调用 Close")
	}
}

// blockingEnd 是阻塞读、可写、CloseWrite no-op 的流端（构造非合作对端）。
type blockingEnd struct {
	mu      sync.Mutex
	written bytes.Buffer
	closed  chan struct{}
	once    sync.Once
}

func (e *blockingEnd) Read(_ []byte) (int, error) {
	<-e.closed
	return 0, io.EOF
}
func (e *blockingEnd) Write(p []byte) (int, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.written.Write(p)
}
func (e *blockingEnd) Close() error {
	e.once.Do(func() { close(e.closed) })
	return nil
}
func (e *blockingEnd) CloseWrite() error { return nil }

// netTCPConn 包装 *net.TCPConn，暴露 CloseWrite（本包测试用最小类型）。
type netTCPConn struct {
	net.Conn
}

func (c *netTCPConn) CloseWrite() error {
	if tc, ok := c.Conn.(interface{ CloseWrite() error }); ok {
		return tc.CloseWrite()
	}
	return nil
}

func netPipePair(t *testing.T) (io.ReadWriteCloser, io.ReadWriteCloser) {
	t.Helper()
	ls, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ls.Close()
	cc, err := net.Dial("tcp", ls.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	sc, err := ls.Accept()
	if err != nil {
		t.Fatal(err)
	}
	return &netTCPConn{Conn: cc}, &netTCPConn{Conn: sc}
}
