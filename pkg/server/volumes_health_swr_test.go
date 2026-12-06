// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package server

import (
	"context"
	"runtime"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cocomhub/sproxy/pkg/volume/registry"
)

type healthProbeFake struct {
	calls   atomic.Int64
	started chan struct{}
	release chan struct{}
	err     error
}

func (p *healthProbeFake) Ping(ctx context.Context) error {
	p.calls.Add(1)
	p.started <- struct{}{}
	select {
	case <-p.release:
		return p.err
	case <-ctx.Done():
		return ctx.Err()
	}
}

// fakeBackend 用嵌入接口满足 registry.ExternalBackend（只用到 Ping）。
type fakeBackend struct {
	registry.ExternalBackend
	probe *healthProbeFake
}

func (b fakeBackend) Ping(ctx context.Context) error { return b.probe.Ping(ctx) }

// TestExternalVolumeState_FreshDoesNotProbe 锁定 TTL 内不探测（列表零额外 RTT）。
func TestExternalVolumeState_FreshDoesNotProbe(t *testing.T) {
	t.Parallel()
	h := &Handlers{}
	h.externalHealth = map[string]externalHealthEntry{
		"v": {state: volumeStateHealthy, at: time.Now()},
	}
	p := &healthProbeFake{started: make(chan struct{}, 1), release: make(chan struct{})}
	if got := h.externalVolumeState("v", fakeBackend{probe: p}); got != volumeStateHealthy {
		t.Fatalf("state=%q，want healthy", got)
	}
	if p.calls.Load() != 0 {
		t.Fatalf("TTL 内不得探测，calls=%d", p.calls.Load())
	}
}

// TestExternalVolumeState_StaleServesAndRefreshes 锁定 stale-while-revalidate：
// 过期但未超 maxStale ⇒ 立即返回旧状态，后台单飞刷新并写回新状态。
func TestExternalVolumeState_StaleServesAndRefreshes(t *testing.T) {
	t.Parallel()
	h := &Handlers{}
	h.externalHealth = map[string]externalHealthEntry{
		"v": {state: volumeStateHealthy, at: time.Now().Add(-externalHealthTTL - time.Second)},
	}
	p := &healthProbeFake{started: make(chan struct{}, 1), release: make(chan struct{})}
	begin := time.Now()
	if got := h.externalVolumeState("v", fakeBackend{probe: p}); got != volumeStateHealthy {
		t.Fatalf("stale 应返回旧状态 healthy，got %q", got)
	}
	if elapsed := time.Since(begin); elapsed > time.Second {
		t.Fatalf("stale 必须立即返回，实际 %v", elapsed)
	}
	<-p.started // 后台探测已启动
	close(p.release)

	// 等后台探测写回缓存（defer 清 refreshing 在写缓存之后 ⇒ 以 refreshing 清空为完成信号）。
	for range 100000 {
		h.healthMu.Lock()
		busy := h.healthRefreshing["v"]
		h.healthMu.Unlock()
		if !busy {
			return
		}
		runtime.Gosched()
	}
	t.Fatal("后台刷新未完成")
}
