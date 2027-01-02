// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package remote_test

// client_edges_test.go 补齐 `pkg/remote` 读面的**错误分支与选项**（77.9% 中余下的部分）：
//   - `Open`：404 必须**包装 `os.ErrNotExist`**（项目 not-exist 约定，否则卷账本恒拒写）；
//     非 200/206 ⇒ 报错；`WithOffset(n)` 发 `Range: bytes=n-`（n<=0 不发头）；
//   - `Meta`：404 / 空体 ⇒ 包装 `os.ErrNotExist`；其它非 200 ⇒ 报错；
//   - `Stats`：非 200 / 畸形 JSON ⇒ 报错；
//   - `Probe`：未 pin 的节点 ⇒ fail-closed；
//   - `responseError`（**0 覆盖**）：非 2xx 转成带状态码与对端文案的错误（空体回落到状态文本）；
//   - `WithHandshakeTimeout` / `WithLogger`（**0 覆盖**）可构造。

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"os"
	"strings"
	"testing"

	"github.com/cocomhub/sproxy/pkg/remote"
	"github.com/cocomhub/sproxy/pkg/tunnel"
)

// edgeRef 是测试用远端引用（节点 A + 卷 main + 路径）。
var edgeRef = remote.Ref{Node: testNodeA, Volume: testVol, Path: "a.txt"}

// newEdgeClient 用给定 handler 起假对端并构造客户端（pin 了 testNodeA）。
func newEdgeClient(t *testing.T, handler http.Handler) *remote.Client {
	t.Helper()
	aID, err := tunnel.GenerateIdentity()
	if err != nil {
		t.Fatal(err)
	}
	f := newFakeBEnd(t, aID.Fingerprint(), handler)
	opts := []remote.Option{
		remote.WithIdentity(aID),
		remote.WithPeerPin(testNodeA, f.bFP),
		remote.WithHandshakeTimeout(0),
		remote.WithLogger(slog.New(slog.NewTextHandler(io.Discard, nil))),
	}
	c := remote.New(f.dialer, opts...)
	t.Cleanup(func() { _ = c.Close() })
	return c
}

// statusHandler 恒回指定状态码与响应体。
func statusHandler(code int, body string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(code)
		_, _ = io.WriteString(w, body)
	})
}

// TestClient_Open_ErrorBranches 锁定 Open 的 404 包装与其它非成功状态。
func TestClient_Open_ErrorBranches(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	// ① 404 ⇒ 错误必须包装 os.ErrNotExist（卷账本据此区分缺失与故障）。
	c404 := newEdgeClient(t, statusHandler(http.StatusNotFound, "missing"))
	rc, err := c404.Open(ctx, edgeRef)
	if err == nil {
		_ = rc.Close()
		t.Fatal("404 应报错")
	}
	if !errors.Is(err, os.ErrNotExist) {
		t.Errorf("404 必须包装 os.ErrNotExist，got %v", err)
	}
	if !strings.Contains(err.Error(), "download") {
		t.Errorf("错误应标明 op=download，got %v", err)
	}

	// ② 500 ⇒ 报错（带状态码与对端文案）。
	c500 := newEdgeClient(t, statusHandler(http.StatusInternalServerError, "boom"))
	if _, oerr := c500.Open(ctx, edgeRef); oerr == nil || !strings.Contains(oerr.Error(), "HTTP 500") {
		t.Errorf("500 应报带状态码的错误，got %v", oerr)
	}

	// ③ 206（Range 部分内容）应被接受。
	c206 := newEdgeClient(t, statusHandler(http.StatusPartialContent, "partial"))
	rc2, err2 := c206.Open(ctx, edgeRef)
	if err2 != nil {
		t.Fatalf("206 应接受: %v", err2)
	}
	_ = rc2.Close()
}

// TestClient_Open_WithOffsetRangeHeader 锁定 `WithOffset(>0)` 发 `Range: bytes=n-`；
// `WithOffset(<=0)` 不发 Range 头（避免无意义头）。
func TestClient_Open_WithOffsetRangeHeader(t *testing.T) {
	t.Parallel()
	aID, err := tunnel.GenerateIdentity()
	if err != nil {
		t.Fatal(err)
	}
	var gotRange []string
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotRange = append(gotRange, r.Header.Get("Range"))
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, "body")
	})
	f := newFakeBEnd(t, aID.Fingerprint(), handler)
	c := remote.New(f.dialer, remote.WithIdentity(aID), remote.WithPeerPin(testNodeA, f.bFP))
	t.Cleanup(func() { _ = c.Close() })

	rc, oerr := c.Open(context.Background(), edgeRef, remote.WithOffset(100))
	if oerr != nil {
		t.Fatalf("Open(offset=100): %v", oerr)
	}
	_ = rc.Close()
	rc2, oerr2 := c.Open(context.Background(), edgeRef, remote.WithOffset(0))
	if oerr2 != nil {
		t.Fatalf("Open(offset=0): %v", oerr2)
	}
	_ = rc2.Close()
	if len(gotRange) != 2 {
		t.Fatalf("应记录 2 次请求，got %v", gotRange)
	}
	if gotRange[0] != "bytes=100-" {
		t.Errorf("offset=100 应发 Range: bytes=100-，got %q", gotRange[0])
	}
	if gotRange[1] != "" {
		t.Errorf("offset=0 不应发 Range 头，got %q", gotRange[1])
	}
}

// TestClient_Meta_ErrorBranches 锁定 Meta 的三种失败：404 / 空体 ⇒ 包装 os.ErrNotExist；
// 其它非 200 ⇒ 报错。
func TestClient_Meta_ErrorBranches(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	c404 := newEdgeClient(t, statusHandler(http.StatusNotFound, ""))
	if _, err := c404.Meta(ctx, edgeRef); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("Meta 404 应包装 os.ErrNotExist，got %v", err)
	}
	cEmpty := newEdgeClient(t, statusHandler(http.StatusOK, ""))
	if _, err := cEmpty.Meta(ctx, edgeRef); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("Meta 空响应应包装 os.ErrNotExist，got %v", err)
	}
	c500 := newEdgeClient(t, statusHandler(http.StatusInternalServerError, "boom"))
	if _, err := c500.Meta(ctx, edgeRef); err == nil || !strings.Contains(err.Error(), "HTTP 500") {
		t.Errorf("Meta 500 应报带状态码的错误，got %v", err)
	}
	cOK := newEdgeClient(t, statusHandler(http.StatusOK, `{"size":3}`))
	if raw, err := cOK.Meta(ctx, edgeRef); err != nil || string(raw) != `{"size":3}` {
		t.Errorf("Meta 200 应返回原始 JSON，got %q / %v", raw, err)
	}
}

// TestClient_Stats_ErrorBranches 锁定 Stats 的非 200 与畸形 JSON 两条失败分支。
func TestClient_Stats_ErrorBranches(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	c500 := newEdgeClient(t, statusHandler(http.StatusInternalServerError, "boom"))
	if _, err := c500.Stats(ctx, edgeRef); err == nil || !strings.Contains(err.Error(), "stats") {
		t.Errorf("Stats 非 200 应报错，got %v", err)
	}
	cBad := newEdgeClient(t, statusHandler(http.StatusOK, "{not-json"))
	if _, err := cBad.Stats(ctx, edgeRef); err == nil || !strings.Contains(err.Error(), "解析") {
		t.Errorf("Stats 畸形 JSON 应报解析错误，got %v", err)
	}
	// 合法但 max_bytes<=0 ⇒ Quota 为 nil（无配额卷语义）。
	cNoQuota := newEdgeClient(t, statusHandler(http.StatusOK, `{"usage":10,"max_bytes":0,"watermark":0}`))
	st, err := cNoQuota.Stats(ctx, edgeRef)
	if err != nil || st == nil || st.Quota != nil {
		t.Errorf("max_bytes<=0 应返回 Quota=nil，got %+v / %v", st, err)
	}
}

// TestClient_Probe_ReachableAndFailClosed 锁定 Probe：已 pin 节点可达 ⇒ nil；
// **未 pin 节点 ⇒ fail-closed 报错**（不发起连接）。
func TestClient_Probe_ReachableAndFailClosed(t *testing.T) {
	t.Parallel()
	c := newEdgeClient(t, statusHandler(http.StatusOK, `{"success":true}`))
	if err := c.Probe(context.Background(), testNodeA); err != nil {
		t.Errorf("已 pin 节点应可达: %v", err)
	}
	if err := c.Probe(context.Background(), "node-without-pin"); err == nil {
		t.Error("未 pin 节点必须 fail-closed（必须报错）")
	}
	if err := c.Probe(context.Background(), ""); err == nil {
		t.Error("空节点名必须报错")
	}
}

// TestResponseError_Fallbacks 通过 List 触发 responseError 的两条分支：
// 空响应体 ⇒ 回落 StatusText；有体 ⇒ 用对端文案（并带状态码）。
func TestResponseError_Fallbacks(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	cEmpty := newEdgeClient(t, statusHandler(http.StatusBadGateway, ""))
	_, err := cEmpty.List(ctx, edgeRef)
	if err == nil || !strings.Contains(err.Error(), "HTTP 502") || !strings.Contains(err.Error(), "Bad Gateway") {
		t.Errorf("空体应回落状态文本，got %v", err)
	}
	cBody := newEdgeClient(t, statusHandler(http.StatusForbidden, "  denied-by-peer  "))
	_, err2 := cBody.List(ctx, edgeRef)
	if err2 == nil || !strings.Contains(err2.Error(), "denied-by-peer") || strings.Contains(err2.Error(), "  denied") {
		t.Errorf("有体应使用（裁剪后）对端文案，got %v", err2)
	}
}
