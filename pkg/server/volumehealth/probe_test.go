// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package volumehealth

import (
	"context"
	"errors"
	"runtime"
	"sync/atomic"
	"testing"
	"time"
)

type fakeProbe struct {
	calls   atomic.Int64
	started chan struct{}
	release chan struct{}
	err     error
}

func (p *fakeProbe) Ping(ctx context.Context) error {
	p.calls.Add(1)
	p.started <- struct{}{}
	select {
	case <-p.release:
		return p.err
	case <-ctx.Done():
		return ctx.Err()
	}
}

// TestProber_FreshDoesNotProbe 锁定 TTL 内不探测。
func TestProber_FreshDoesNotProbe(t *testing.T) {
	t.Parallel()
	p := New(Options{TTL: time.Minute, StaleTTL: time.Hour, Timeout: time.Second})
	p.entries["v"] = entry{state: Healthy, at: time.Now()}
	fp := &fakeProbe{started: make(chan struct{}, 1), release: make(chan struct{})}
	if got := p.State("v", fp); got != Healthy {
		t.Fatalf("state=%q，want healthy", got)
	}
	if fp.calls.Load() != 0 {
		t.Fatalf("TTL 内不得探测，calls=%d", fp.calls.Load())
	}
}

// TestProber_StaleServesAndRefreshes 锁定 stale-while-revalidate + 后台单飞刷新。
func TestProber_StaleServesAndRefreshes(t *testing.T) {
	t.Parallel()
	p := New(Options{TTL: time.Second, StaleTTL: time.Minute, Timeout: time.Second})
	p.entries["v"] = entry{state: Healthy, at: time.Now().Add(-2 * time.Second)}
	fp := &fakeProbe{started: make(chan struct{}, 1), release: make(chan struct{})}
	begin := time.Now()
	if got := p.State("v", fp); got != Healthy {
		t.Fatalf("stale 应返回旧状态，got %q", got)
	}
	if elapsed := time.Since(begin); elapsed > time.Second {
		t.Fatalf("stale 必须立即返回，实际 %v", elapsed)
	}
	<-fp.started
	close(fp.release)
	for range 100000 {
		p.mu.Lock()
		busy := p.refreshing["v"]
		p.mu.Unlock()
		if !busy {
			return
		}
		runtime.Gosched()
	}
	t.Fatal("后台刷新未完成")
}

// TestProber_UnsupportedIsUnknown 锁定「探针未实现 ⇒ unknown」（不误报 degraded）。
func TestProber_UnsupportedIsUnknown(t *testing.T) {
	t.Parallel()
	fp := &fakeProbe{started: make(chan struct{}, 1), release: make(chan struct{}), err: ErrUnsupported}
	close(fp.release)
	p := New(Options{TTL: time.Minute, Timeout: time.Second})
	if got := p.State("v", fp); got != Unknown {
		t.Fatalf("state=%q，want unknown", got)
	}
	if errors.Is(ErrUnsupported, context.Canceled) {
		t.Fatal("哨兵定义异常")
	}
}

// countingProbe 记录 Ping 次数并可返回固定错误（无 channel 握手，便于断言「不再重探」）。
type countingProbe struct {
	calls atomic.Int64
	err   error
}

func (p *countingProbe) Ping(context.Context) error {
	p.calls.Add(1)
	return p.err
}

// TestProber_UnsupportedIsCached 锁定「探针未实现」也进短时缓存：TTL 内二次 State 不再重探
// （否则 unsupported 卷每次列表 API 都重探，SWR/单飞契约失效），且不误触发 degraded 告警。
func TestProber_UnsupportedIsCached(t *testing.T) {
	t.Parallel()
	var degraded atomic.Int64
	p := New(Options{
		TTL: time.Minute, StaleTTL: time.Hour, Timeout: time.Second,
		OnDegraded: func(context.Context, string, string) { degraded.Add(1) },
	})
	cp := &countingProbe{err: ErrUnsupported}
	if got := p.State("v", cp); got != Unknown {
		t.Fatalf("首次 state=%q，want unknown", got)
	}
	if n := cp.calls.Load(); n != 1 {
		t.Fatalf("首次应探测一次，calls=%d", n)
	}
	if got := p.State("v", cp); got != Unknown {
		t.Fatalf("TTL 内二次 state=%q，want unknown", got)
	}
	if n := cp.calls.Load(); n != 1 {
		t.Fatalf("未实现探测须进缓存（TTL 内不得重探），calls=%d", n)
	}
	if n := degraded.Load(); n != 0 {
		t.Fatalf("「未实现」不得触发 degraded 告警，calls=%d", n)
	}
}
