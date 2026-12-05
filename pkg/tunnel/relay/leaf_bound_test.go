// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package relay

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"net/http"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cocomhub/sproxy/pkg/testutil"
	"github.com/cocomhub/sproxy/pkg/tunnel/hub"
	"github.com/cocomhub/sproxy/pkg/tunnel/mux"
	"github.com/cocomhub/sproxy/pkg/tunnel/xfer/xfertest"
)

// TestServe_BoundsConcurrentStreams 锁定叶子侧 Serve 的并发流上限（DoS 背压）：
// 每流 = goroutine + 出口连接/窗口缓冲；超过上限暂停 Accept，而不是无限起 goroutine。
func TestServe_BoundsConcurrentStreams(t *testing.T) {
	t.Parallel()

	const limit = 4
	const total = 12

	pipeA, pipeB := xfertest.Pipe()
	serverMux := mux.New(pipeA, mux.RoleListener)
	clientMux := mux.New(pipeB, mux.RoleDialer)
	defer serverMux.Close()
	defer clientMux.Close()

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	var active, maxActive atomic.Int64
	release := make(chan struct{})
	// 策略在每流被调用的位置阻塞，等价于「handler 占用一个流槽」。
	policy := func(string) (string, bool) {
		cur := active.Add(1)
		for {
			old := maxActive.Load()
			if cur <= old || maxActive.CompareAndSwap(old, cur) {
				break
			}
		}
		<-release
		active.Add(-1)
		return "", false // 拒绝拨号，避免真实出站
	}

	srvErr := make(chan error, 1)
	go func() {
		srvErr <- Serve(ctx, serverMux, "http://127.0.0.1:1", true,
			&http.Client{Timeout: 5 * time.Second}, testLogger(),
			ServeOptions{DialPolicy: policy, MaxConcurrentStreams: limit})
	}()

	for range total {
		s, err := clientMux.Open(ctx)
		if err != nil {
			t.Fatalf("Open: %v", err)
		}
		meta, _ := json.Marshal(hub.DialRequest{Dial: "127.0.0.1:1"})
		var lb [4]byte
		binary.BigEndian.PutUint32(lb[:], uint32(len(meta)))
		if _, err := s.Write(lb[:]); err != nil {
			t.Fatalf("写长度前缀: %v", err)
		}
		if _, err := s.Write(meta); err != nil {
			t.Fatalf("写 dial 帧: %v", err)
		}
		// 不 CloseWrite：保持流打开，让 Serve 的 per-stream goroutine 停在策略里。
	}

	// 无限流时：12 个 handler 都会在 release 前启动 ⇒ maxActive 很快 > limit。
	if testutil.WaitForBool(testutil.ScaleTimeout(500*time.Millisecond), func() bool {
		return maxActive.Load() > limit
	}) {
		t.Fatalf("并发流峰值 %d > 上限 %d（Serve 未做并发流限流）", maxActive.Load(), limit)
	}
	close(release)
	if got := maxActive.Load(); got > limit {
		t.Fatalf("并发流峰值 %d > 上限 %d", got, limit)
	}

	cancel()
	if err := <-srvErr; err != nil {
		t.Fatalf("Serve 正常关闭应返回 nil，got %v", err)
	}
}
