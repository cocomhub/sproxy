// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package tunnel

import (
	"context"
	"net/http"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cocomhub/sproxy/pkg/testutil"
	"github.com/cocomhub/sproxy/pkg/tunnel/mux"
	"github.com/cocomhub/sproxy/pkg/tunnel/xfer/xfertest"
)

// TestTunnelServe_BoundsConcurrentStreams 锁定 Serve 的并发流上限（DoS 背压）：
// 每流 = 一个 goroutine + 窗口缓冲，单连接无限开流会放大资源；超过上限时暂停 Accept
// （而不是起无限 goroutine）。
func TestTunnelServe_BoundsConcurrentStreams(t *testing.T) {
	t.Parallel()

	const limit = 4
	const total = 12

	a, b := xfertest.Pipe()
	mA := mux.New(a, mux.RoleDialer)
	mB := mux.New(b, mux.RoleListener)
	defer mA.Close()
	defer mB.Close()

	var active, maxActive atomic.Int64
	release := make(chan struct{})
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		cur := active.Add(1)
		for {
			old := maxActive.Load()
			if cur <= old || maxActive.CompareAndSwap(old, cur) {
				break
			}
		}
		<-release
		active.Add(-1)
		w.WriteHeader(http.StatusOK)
	})

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	tunB := NewTunnel(mB, nil, WithMaxConcurrentStreams(limit))
	srvErr := make(chan error, 1)
	go func() { srvErr <- tunB.Serve(ctx, handler) }()

	tunA := NewTunnel(mA, nil)
	var wg sync.WaitGroup
	errs := make(chan error, total)
	for range total {
		wg.Go(func() {
			req, _ := http.NewRequestWithContext(ctx, http.MethodGet, "/bounded", nil)
			resp, err := tunA.Do(req)
			if err == nil {
				resp.Body.Close()
			}
			errs <- err
		})
	}

	// 无限流时：12 个 handler 都会在 release 前启动 ⇒ maxActive 很快 > limit。
	// 有上限时：最多 limit 个启动，其余阻塞在 Accept 背压。
	if testutil.WaitForBool(testutil.ScaleTimeout(500*time.Millisecond), func() bool { return maxActive.Load() > limit }) {
		t.Fatalf("并发 handler 峰值 %d > 上限 %d（Serve 未做并发流限流）", maxActive.Load(), limit)
	}
	close(release)
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatalf("请求失败: %v", err)
		}
	}
	if got := maxActive.Load(); got > limit {
		t.Fatalf("并发 handler 峰值 %d > 上限 %d", got, limit)
	}
	cancel()
	<-srvErr
}
