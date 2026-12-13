// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package relaystream

// dial_result_test.go 锁定「叶子拨号结果」的**状态码契约**（此前该函数 50%：
// 失败/读错/超时/取消四条分支全无覆盖）。
//
// 为什么重要：状态码直接决定客户端行为 —— 502 = 目标侧拨号失败（换目标或修对端），
// **504 = 叶子不回结果帧**（旧版本叶子 / webrtc 直连 / 对端不合作，重试无用），
// 两者混用会让用户在两件事之间反复试错。请求取消（客户端已走）则**不得**再写响应。

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cocomhub/sproxy/pkg/testutil"
	"github.com/cocomhub/sproxy/pkg/tunnel/hub"
	"github.com/cocomhub/sproxy/pkg/tunnel/mux"
)

// fakeDialStream 是最小 mux.Stream 替身：Read 由脚本驱动（返回预置字节/错误/永久阻塞）。
type fakeDialStream struct {
	mu      sync.Mutex
	data    []byte
	readErr error
	block   bool          // true ⇒ Read 阻塞到 Abort
	aborted chan struct{} // Abort 时关闭
	closed  bool
	abortN  int
}

func newFakeDialStream(data []byte, readErr error, block bool) *fakeDialStream {
	return &fakeDialStream{data: data, readErr: readErr, block: block, aborted: make(chan struct{})}
}

func (f *fakeDialStream) Read(p []byte) (int, error) {
	f.mu.Lock()
	if f.closed {
		f.mu.Unlock()
		return 0, io.EOF
	}
	if f.block {
		f.mu.Unlock()
		<-f.aborted
		return 0, io.EOF
	}
	if len(f.data) == 0 {
		err := f.readErr
		f.mu.Unlock()
		if err == nil {
			err = io.EOF
		}
		return 0, err
	}
	n := copy(p, f.data)
	f.data = f.data[n:]
	f.mu.Unlock()
	return n, nil
}

func (f *fakeDialStream) Write(p []byte) (int, error) { return len(p), nil }

func (f *fakeDialStream) Close() error {
	f.mu.Lock()
	f.closed = true
	f.mu.Unlock()
	return nil
}

func (f *fakeDialStream) ID() mux.StreamID { return 1 }

func (f *fakeDialStream) CloseWrite() error { return nil }

func (f *fakeDialStream) Abort() error {
	f.mu.Lock()
	f.abortN++
	first := f.abortN == 1
	f.mu.Unlock()
	if first {
		close(f.aborted)
	}
	return nil
}

// dialResultBytes 构造一条叶子结果帧（4B 长度前缀 + JSON）。
func dialResultBytes(t *testing.T, r hub.DialResultFrame) []byte {
	t.Helper()
	b, err := json.Marshal(r)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	out := make([]byte, 4+len(b))
	binary.BigEndian.PutUint32(out[:4], uint32(len(b)))
	copy(out[4:], b)
	return out
}

// TestAwaitRelayDialResult_OK：叶子回 OK ⇒ 继续（不写响应）。
func TestAwaitRelayDialResult_OK(t *testing.T) {
	t.Parallel()
	h := New(hub.NewMeshRouteTable(), testutil.DiscardLogger())
	stream := newFakeDialStream(dialResultBytes(t, hub.DialResultFrame{DialResult: hub.DialResultOK}), nil, false)
	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/relay/stream", strings.NewReader("{}"))
	if !h.awaitRelayDialResult(w, req, stream, RelayStreamRequest{Target: "leaf"}) {
		t.Fatal("OK 结果应返回 true（数据面就绪）")
	}
	if w.Code != http.StatusOK || w.Body.Len() != 0 {
		t.Fatalf("OK 路径不得写响应，got %d / %q", w.Code, w.Body.String())
	}
}

// TestAwaitRelayDialResult_FailIs502：叶子回失败 ⇒ 502 + 叶子给出的原因。
func TestAwaitRelayDialResult_FailIs502(t *testing.T) {
	t.Parallel()
	h := New(hub.NewMeshRouteTable(), testutil.DiscardLogger())
	stream := newFakeDialStream(dialResultBytes(t, hub.DialResultFrame{
		DialResult: hub.DialResultError, Message: "connection refused",
	}), nil, false)
	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/relay/stream", strings.NewReader("{}"))
	if h.awaitRelayDialResult(w, req, stream, RelayStreamRequest{Target: "leaf"}) {
		t.Fatal("失败结果应返回 false")
	}
	if w.Code != http.StatusBadGateway {
		t.Fatalf("拨号失败应 502，got %d", w.Code)
	}
	if !strings.Contains(w.Body.String(), "connection refused") {
		t.Fatalf("必须透出叶子原因（否则用户无从下手），got %q", w.Body.String())
	}
	if stream.abortN == 0 {
		t.Fatal("失败路径必须 Abort 释放 mux 流（否则额度泄漏）")
	}
}

// TestAwaitRelayDialResult_ReadErrorIs502：读帧出错（对端半途关闭）⇒ 502。
func TestAwaitRelayDialResult_ReadErrorIs502(t *testing.T) {
	t.Parallel()
	h := New(hub.NewMeshRouteTable(), testutil.DiscardLogger())
	stream := newFakeDialStream(nil, io.ErrUnexpectedEOF, false)
	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/relay/stream", strings.NewReader("{}"))
	if h.awaitRelayDialResult(w, req, stream, RelayStreamRequest{Target: "leaf"}) {
		t.Fatal("读帧失败应返回 false")
	}
	if w.Code != http.StatusBadGateway {
		t.Fatalf("读结果帧失败应 502，got %d", w.Code)
	}
	if stream.abortN == 0 {
		t.Fatal("读失败路径必须 Abort")
	}
}

// TestAwaitRelayDialResult_TimeoutIs504：叶子不回结果帧（旧叶子/webrtc）⇒ **504**。
//
// 504 与 502 的区分是契约：504 表示「对端不合作，重试无用」，502 表示「目标拨号失败」。
func TestAwaitRelayDialResult_TimeoutIs504(t *testing.T) {
	t.Parallel()
	h := New(hub.NewMeshRouteTable(), testutil.DiscardLogger())
	h.dialResultTimeout = testutil.ScaleTimeout(20 * time.Millisecond) // 构造期注入短时限
	stream := newFakeDialStream(nil, nil, true)                        // Read 永久阻塞
	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/relay/stream", strings.NewReader("{}"))
	if h.awaitRelayDialResult(w, req, stream, RelayStreamRequest{Target: "leaf", Addr: "127.0.0.1:22"}) {
		t.Fatal("超时应返回 false")
	}
	if w.Code != http.StatusGatewayTimeout {
		t.Fatalf("等待结果帧超时应 504，got %d（%s）", w.Code, w.Body.String())
	}
	if stream.abortN == 0 {
		t.Fatal("超时路径必须 Abort 解除阻塞读（mux.Stream 无 deadline）")
	}
}

// TestAwaitRelayDialResult_CancelWritesNothing：客户端取消 ⇒ 不写响应（连接已走）。
func TestAwaitRelayDialResult_CancelWritesNothing(t *testing.T) {
	t.Parallel()
	h := New(hub.NewMeshRouteTable(), testutil.DiscardLogger())
	h.dialResultTimeout = testutil.ScaleTimeout(10 * time.Second)
	stream := newFakeDialStream(nil, nil, true)
	w := httptest.NewRecorder()
	ctx, cancel := context.WithCancel(context.Background())
	req := httptest.NewRequest(http.MethodPost, "/api/relay/stream", strings.NewReader("{}")).WithContext(ctx)
	cancel() // 请求已取消
	if h.awaitRelayDialResult(w, req, stream, RelayStreamRequest{Target: "leaf"}) {
		t.Fatal("取消应返回 false")
	}
	if w.Body.Len() != 0 {
		t.Fatalf("取消路径不得写响应体，got %q", w.Body.String())
	}
	if stream.abortN == 0 {
		t.Fatal("取消路径必须 Abort")
	}
}

// TestDialResultTimeoutOrDefault：零值 ⇒ 内置默认（否则注入失败会退化成「永不超时」）。
func TestDialResultTimeoutOrDefault(t *testing.T) {
	t.Parallel()
	h := New(hub.NewMeshRouteTable(), nil)
	if got := h.dialResultTimeoutOrDefault(); got != relayStreamDialResultTimeout {
		t.Fatalf("默认时限应为 %v，got %v", relayStreamDialResultTimeout, got)
	}
	h.dialResultTimeout = time.Second
	if got := h.dialResultTimeoutOrDefault(); got != time.Second {
		t.Fatalf("注入时限应生效，got %v", got)
	}
	var zero RelayStreamHandler
	if got := zero.dialResultTimeoutOrDefault(); got != relayStreamDialResultTimeout {
		t.Fatalf("零值 Handler 应回落默认，got %v", got)
	}
}
