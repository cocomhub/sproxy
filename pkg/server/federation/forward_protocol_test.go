// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package federation

// forward_protocol_test.go 覆盖跨 hub 转发的**协议层**（2026-12 覆盖率核对：本包 32.5%，
// relayForwardWriteRequest / ReadResponse / ReadErrorStatus / CloseWrite 等此前 0%）。
//
// 这些函数的失效后果都不是"报错"而是"错误地成功"或"被注入"：
//   - 写请求头未做头卫生 ⇒ 对端收到注入的额外头（CRLF injection）；
//   - 读响应把非法状态行当 200 ⇒ 调用方把错误响应当数据面；
//   - 半关闭透传失败 ⇒ SSH 等协议 hang。

import (
	"bufio"
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cocomhub/sproxy/pkg/testutil"
	"github.com/cocomhub/sproxy/pkg/tunnel/hub"
)

type fakeAddr string

func (a fakeAddr) Network() string { return "fake" }
func (a fakeAddr) String() string  { return string(a) }

// bufConn 是内存 net.Conn：捕获写入、可注入写错误、记录关闭。
type bufConn struct {
	net.Conn
	out      strings.Builder
	writeErr error
	closed   atomic.Bool
}

func (c *bufConn) Write(p []byte) (int, error) {
	if c.writeErr != nil {
		return 0, c.writeErr
	}
	return c.out.Write(p)
}

func (c *bufConn) Read([]byte) (int, error)         { return 0, io.EOF }
func (c *bufConn) Close() error                     { c.closed.Store(true); return nil }
func (c *bufConn) LocalAddr() net.Addr              { return fakeAddr("local") }
func (c *bufConn) RemoteAddr() net.Addr             { return fakeAddr("remote") }
func (c *bufConn) SetDeadline(time.Time) error      { return nil }
func (c *bufConn) SetReadDeadline(time.Time) error  { return nil }
func (c *bufConn) SetWriteDeadline(time.Time) error { return nil }

// TestValidHeaderField 头卫生：CR/LF 与控制字符必须拒绝（防注入），普通值放行。
func TestValidHeaderField(t *testing.T) {
	t.Parallel()
	cases := []struct {
		k, v string
		ok   bool
		why  string
	}{
		{"X-Loop", "hubA", true, "普通头放行"},
		{"X-Loop", "hub A\t1", true, "SP/HTAB 合法"},
		{"X-Loop", "a\r\nInjected: 1", false, "CRLF 注入必须拒绝"},
		{"X-Loop", "a\nb", false, "裸 LF 拒绝"},
		{"X-Loop", "a\x00b", false, "NUL 控制字符拒绝"},
		{"X-Loop", "a\x7fb", false, "DEL 拒绝"},
		{"", "v", false, "空头名拒绝"},
	}
	for _, tc := range cases {
		if got := validHeaderField(tc.k, tc.v); got != tc.ok {
			t.Fatalf("validHeaderField(%q,%q) = %v, want %v（%s）", tc.k, tc.v, got, tc.ok, tc.why)
		}
	}
}

// TestRelayForwardWriteRequest 写 CONNECT 风格请求：请求行/头/体完整且带签名与防环头。
func TestRelayForwardWriteRequest(t *testing.T) {
	t.Parallel()
	raw := &bufConn{}
	peer := hub.FederationPeer{ID: "peerB", AccessKey: "AK1", AccessKeySecret: "SK1", AccessKeyID: "e1"}
	body := []byte(`{"node":"n1"}`)

	if err := relayForwardWriteRequest(raw, peer, "peer.example:8443", body, map[string]string{"X-Federation-Path": "hubA"}); err != nil {
		t.Fatalf("write request: %v", err)
	}
	got := raw.out.String()
	for _, want := range []string{
		"POST /api/relay/stream HTTP/1.1\r\n",
		"Host: peer.example:8443\r\n",
		fmt.Sprintf("Content-Length: %d\r\n", len(body)),
		"Authorization: ",
		"X-Federation-Path: hubA\r\n",
		"Connection: close\r\n\r\n",
		string(body),
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("请求缺少 %q\n实际:\n%s", want, got)
		}
	}
}

// TestRelayForwardWriteRequest_RejectsDirtyHeader 脏头 ⇒ 502 且关闭连接（不让注入流出）。
func TestRelayForwardWriteRequest_RejectsDirtyHeader(t *testing.T) {
	t.Parallel()
	raw := &bufConn{}
	err := relayForwardWriteRequest(raw, hub.FederationPeer{ID: "p"}, "h:1", nil,
		map[string]string{"X-Bad": "a\r\nInjected: evil"})
	var se *StatusError
	if !errors.As(err, &se) || se.Status != 502 {
		t.Fatalf("脏头应 502, got %v", err)
	}
	if !raw.closed.Load() {
		t.Fatal("脏头必须关闭底层连接")
	}
	if strings.Contains(raw.out.String(), "Injected") {
		t.Fatal("注入内容不得写出")
	}
}

// TestRelayForwardWriteRequest_WriteError 写失败 ⇒ 502 且关闭连接。
func TestRelayForwardWriteRequest_WriteError(t *testing.T) {
	t.Parallel()
	raw := &bufConn{writeErr: errors.New("boom")}
	err := relayForwardWriteRequest(raw, hub.FederationPeer{ID: "p"}, "h:1", nil, nil)
	var se *StatusError
	if !errors.As(err, &se) || se.Status != 502 {
		t.Fatalf("写失败应 502, got %v", err)
	}
	if !raw.closed.Load() {
		t.Fatal("写失败必须关闭连接")
	}
}

// TestRelayForwardReadResponse_OK 200：读完头到空行，且**预读的数据面字节仍可读**。
func TestRelayForwardReadResponse_OK(t *testing.T) {
	t.Parallel()
	raw := &bufConn{}
	br := bufio.NewReader(strings.NewReader("HTTP/1.1 200 OK\r\nX-A: 1\r\n\r\nDATAPLANE"))

	se, err := relayForwardReadResponse(br, raw)
	if se != nil || err != nil {
		t.Fatalf("200 应成功, got se=%v err=%v", se, err)
	}
	rest, rerr := io.ReadAll(br)
	if rerr != nil {
		t.Fatalf("读数据面: %v", rerr)
	}
	if string(rest) != "DATAPLANE" {
		t.Fatalf("预读的数据面字节应保留, got %q", rest)
	}
}

// TestRelayForwardReadResponse_NonOK 非 200：归一为 *StatusError（状态码 + body 里的原因）。
func TestRelayForwardReadResponse_NonOK(t *testing.T) {
	t.Parallel()
	raw := &bufConn{}
	br := bufio.NewReader(strings.NewReader("HTTP/1.1 403 Forbidden\r\n\r\npeer rejects"))

	se, err := relayForwardReadResponse(br, raw)
	if err != nil {
		t.Fatalf("非 200 不应返回 IO 错误: %v", err)
	}
	if se == nil || se.Status != 403 {
		t.Fatalf("应得 403 StatusError, got %+v", se)
	}
	if !strings.Contains(se.Message, "peer rejects") {
		t.Fatalf("原因应取自响应体, got %q", se.Message)
	}
	if !raw.closed.Load() {
		t.Fatal("非 200 必须关闭连接")
	}
}

// TestRelayForwardReadResponse_InvalidStatusLine 非法状态行 ⇒ 502（不得当作 200 或 status=0）。
func TestRelayForwardReadResponse_InvalidStatusLine(t *testing.T) {
	t.Parallel()
	raw := &bufConn{}
	br := bufio.NewReader(strings.NewReader("GARBAGE\r\n\r\n"))
	se, err := relayForwardReadResponse(br, raw)
	if err != nil {
		t.Fatalf("不应返回 IO 错误: %v", err)
	}
	if se == nil || se.Status != 502 {
		t.Fatalf("非法状态行应归一为 502, got %+v", se)
	}
}

// TestRelayForwardReadResponse_HeaderReadError 头读到一半断流 ⇒ 502 且关闭连接。
func TestRelayForwardReadResponse_HeaderReadError(t *testing.T) {
	t.Parallel()
	raw := &bufConn{}
	br := bufio.NewReader(strings.NewReader("HTTP/1.1 200 OK\r\nX-A: 1\r\n")) // 缺空行即 EOF
	_, err := relayForwardReadResponse(br, raw)
	var se *StatusError
	if !errors.As(err, &se) || se.Status != 502 {
		t.Fatalf("头读失败应 502, got %v", err)
	}
	if !raw.closed.Load() {
		t.Fatal("头读失败必须关闭连接")
	}
}

// TestRelayForwardReadErrorStatus_ReasonFallbacks 原因取自 body；body 空时回落到状态行 reason。
func TestRelayForwardReadErrorStatus_ReasonFallbacks(t *testing.T) {
	t.Parallel()
	raw := &bufConn{}
	br := bufio.NewReader(strings.NewReader(""))
	se := relayForwardReadErrorStatus(br, raw, "HTTP/1.1 502 Bad Gateway", []string{"HTTP/1.1", "502", "Bad Gateway"}, 502)
	if se.Status != 502 || !strings.Contains(se.Message, "Bad Gateway") {
		t.Fatalf("body 空时应回落到状态行 reason, got %+v", se)
	}
}

// TestRelayForwardReadErrorStatus_SkipsHeaderBlock：非 200 响应带头部块时，原因必须取
// **响应体**或**状态行 reason**，绝不能把 `Content-Length: 0` 这类头文本当消息透传。
func TestRelayForwardReadErrorStatus_SkipsHeaderBlock(t *testing.T) {
	t.Parallel()
	// 标准头 + 空 body ⇒ 回落到状态行 reason（旧实现会把 `Content-Length: 0` 当原因）。
	raw := &bufConn{}
	br := bufio.NewReader(strings.NewReader("Content-Length: 0\r\n\r\n"))
	se := relayForwardReadErrorStatus(br, raw, "HTTP/1.1 508 Loop Detected", []string{"HTTP/1.1", "508", "Loop Detected"}, 508)
	if se.Status != 508 || !strings.Contains(se.Message, "Loop Detected") || strings.Contains(se.Message, "Content-Length") {
		t.Fatalf("应回落到状态行 reason 且不含头文本，got %+v", se)
	}
	// 标准头 + 有 body ⇒ 原因取 body。
	raw2 := &bufConn{}
	br2 := bufio.NewReader(strings.NewReader("Content-Type: text/plain\r\nContent-Length: 9\r\n\r\nbody-9-by"))
	se2 := relayForwardReadErrorStatus(br2, raw2, "HTTP/1.1 502 Bad Gateway", []string{"HTTP/1.1", "502", "Bad Gateway"}, 502)
	if se2.Message != "body-9-by" {
		t.Fatalf("应取响应体为原因，got %q", se2.Message)
	}
	// 无头块的旧式对端（首行即 body）⇒ 整段作原因。
	raw3 := &bufConn{}
	br3 := bufio.NewReader(strings.NewReader("plain-body-line"))
	se3 := relayForwardReadErrorStatus(br3, raw3, "HTTP/1.1 502 Bad Gateway", []string{"HTTP/1.1", "502", "Bad Gateway"}, 502)
	if se3.Message != "plain-body-line" {
		t.Fatalf("无头块应整段作 body，got %q", se3.Message)
	}
}

// TestRelayForwardConn_ReadAndCloseWrite 包装连接：读走 bufio；CloseWrite 透传或不 panic 回落。
func TestRelayForwardConn_ReadAndCloseWrite(t *testing.T) {
	t.Parallel()
	cw := &closeWriterConn{}
	c := &relayForwardConn{Conn: cw, reader: bufio.NewReader(strings.NewReader("payload"))}
	buf := make([]byte, 7)
	if _, err := io.ReadFull(c, buf); err != nil {
		t.Fatalf("Read: %v", err)
	}
	if string(buf) != "payload" {
		t.Fatalf("读内容 = %q", buf)
	}
	if err := c.CloseWrite(); err != nil {
		t.Fatalf("CloseWrite: %v", err)
	}
	if !cw.closeWriteCalled.Load() {
		t.Fatal("CloseWrite 应透传到底层")
	}

	// 底层不支持 CloseWrite ⇒ 回落 Close（不 panic）。
	plain := &bufConn{}
	c2 := &relayForwardConn{Conn: plain, reader: bufio.NewReader(strings.NewReader(""))}
	if err := c2.CloseWrite(); err != nil {
		t.Fatalf("回落 Close 应成功: %v", err)
	}
	if !plain.closed.Load() {
		t.Fatal("不支持 CloseWrite 时应关闭连接")
	}
}

type closeWriterConn struct {
	bufConn
	closeWriteCalled atomic.Bool
}

func (c *closeWriterConn) CloseWrite() error {
	c.closeWriteCalled.Store(true)
	return nil
}

// TestRelayForwardTLSConfig 三种分支：CA 文件缺失/无 PEM ⇒ fail-fast；跳过校验 ⇒ 透传；
// 默认 ⇒ 系统根 + 最低 TLS1.2。
func TestRelayForwardTLSConfig(t *testing.T) {
	t.Parallel()
	if _, err := relayForwardTLSConfig(hub.FederationPeer{CAFile: filepath.Join(t.TempDir(), "nope.pem")}, "h"); err == nil {
		t.Fatal("CA 文件缺失应报错（不得静默回落系统根）")
	}

	badPem := filepath.Join(t.TempDir(), "bad.pem")
	if err := os.WriteFile(badPem, []byte("not a pem"), 0o600); err != nil {
		t.Fatalf("write: %v", err)
	}
	if _, err := relayForwardTLSConfig(hub.FederationPeer{CAFile: badPem}, "h"); err == nil {
		t.Fatal("无有效 PEM 应报错")
	}

	skip, err := relayForwardTLSConfig(hub.FederationPeer{InsecureSkipVerify: true}, "h")
	if err != nil {
		t.Fatalf("跳过校验分支: %v", err)
	}
	if !skip.InsecureSkipVerify {
		t.Fatal("InsecureSkipVerify 应透传")
	}

	def, err := relayForwardTLSConfig(hub.FederationPeer{}, "peer.example")
	if err != nil {
		t.Fatalf("默认分支: %v", err)
	}
	if def.RootCAs != nil || def.InsecureSkipVerify {
		t.Fatal("默认应使用系统根并严格校验")
	}
	if def.MinVersion != tls.VersionTLS12 {
		t.Fatalf("最低版本应为 TLS1.2, got %x", def.MinVersion)
	}
	if def.ServerName != "peer.example" {
		t.Fatalf("ServerName = %q", def.ServerName)
	}
}

// TestRelayForwardWatchdog ctx 取消 ⇒ 立即关闭连接；cleanup 停狗且幂等。
func TestRelayForwardWatchdog(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(context.Background())
	raw := &bufConn{}
	cleanup := relayForwardWatchdog(ctx, raw)
	cancel()

	testutil.WaitFor(t, testutil.ScaleTimeout(2*time.Second), raw.closed.Load, "ctx 取消后应关闭底层连接（防在途请求悬挂）")
	cleanup()
	cleanup() // 幂等：重复调用不得 panic / 重复 close
}

// TestStatusErrorAndMaxHops 小接口语义：错误文案含状态码；nil 接收者安全。
func TestStatusErrorAndMaxHops(t *testing.T) {
	t.Parallel()
	se := &StatusError{Status: 508, Message: "loop"}
	if !strings.Contains(se.Error(), "508") || !strings.Contains(se.Error(), "loop") {
		t.Fatalf("Error() = %q", se.Error())
	}
	var nilFwd *FederationForwarder
	if got := nilFwd.MaxHops(); got != 0 {
		t.Fatalf("nil forwarder MaxHops = %d, want 0", got)
	}
}
