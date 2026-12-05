// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package tunnel

import (
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

// TestClientDo_BodyCloseCancelsOuterRequest 钉住传统 /tunnel 客户端的响应体收尾：
// 调用方 Close 响应体时必须同时关闭外层 HTTP 响应体。
//
// 否则解密 goroutine 阻塞在 httpResp.Body.Read（服务端慢/停发）时仅关闭本地管道
// 不会解除该阻塞——goroutine 与连接要挂到外层请求超时（默认 300s）。
func TestClientDo_BodyCloseCancelsOuterRequest(t *testing.T) {
	t.Parallel()

	ctxDone := make(chan struct{})
	chunk := make([]byte, DefaultChunkSize) // 写满一个加密块，确保外层 header/body 已发出
	local := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(chunk)
		// 保持响应不结束：等待外层请求被客户端 Close 取消。
		<-r.Context().Done()
		close(ctxDone)
	})
	ts := httptest.NewServer(withTunnelKey(testKey, NewLocalHandler(nil, local, nil)))
	defer ts.Close()

	client, err := NewClient(testHexKey, ts.URL, 5*time.Second, nil)
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	req, _ := http.NewRequest(http.MethodGet, "/stream", nil)
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("Do: %v", err)
	}
	// 读满首个加密块：解密 goroutine 把该块交给管道后会继续读下一块（此处对端已停发，
	// goroutine 阻塞在 httpResp.Body.Read）。只有此时 Close 才能暴露「只关本地管道」的泄漏。
	if _, rerr := io.ReadFull(resp.Body, make([]byte, DefaultChunkSize)); rerr != nil {
		t.Fatalf("读首个加密块: %v", rerr)
	}
	_ = resp.Body.Close()

	select {
	case <-ctxDone:
	case <-time.After(3 * time.Second):
		t.Fatal("Close 响应体后外层请求未被取消（解密 goroutine 仍阻塞在 httpResp.Body.Read）")
	}
}
