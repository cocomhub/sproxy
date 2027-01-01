// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// Package volumehealth 是外部卷健康探测结果的短时缓存（stale-while-revalidate + 单飞）。
//
// 从装配根下放（R78 瘦身）：逻辑只依赖标准库与一个 `Probe` 窄接口，不含任何装配态；
// 装配层只注入 TTL/超时与告警回调。
package volumehealth

import (
	"context"
	"errors"
	"sync"
	"time"

	syncpkg "github.com/cocomhub/sproxy/pkg/sync"
)

// 健康状态字面量（与既有 API 输出保持一致）。
const (
	Healthy  = "healthy"
	Degraded = "degraded"
	Unknown  = "unknown"
)

// ErrUnsupported 是「探针未实现」哨兵（复用 pkg/sync 的单一实现，避免错误语义漂移）。
var ErrUnsupported = syncpkg.ErrUnsupported

// Probe 是单次健康探测（拨号/握手由调用方实现，必须有界）。
type Probe interface {
	Ping(ctx context.Context) error
}

// Options 是缓存参数与告警挂点。
type Options struct {
	TTL      time.Duration
	StaleTTL time.Duration
	Timeout  time.Duration
	// OnDegraded/OnRecovered 可为 nil（未装配告警）。
	OnDegraded  func(ctx context.Context, name, msg string)
	OnRecovered func(ctx context.Context, name string)
}

// Prober 是并发安全的健康探测缓存（零值不可用，须 New）。
type Prober struct {
	opts Options

	mu         sync.Mutex
	entries    map[string]entry
	refreshing map[string]bool
}

type entry struct {
	state string
	at    time.Time
}

// New 构造 Prober；TTL<=0 用 30s，StaleTTL<TTL 用 5×TTL，Timeout<=0 用 5s。
func New(opts Options) *Prober {
	if opts.TTL <= 0 {
		opts.TTL = 30 * time.Second
	}
	if opts.StaleTTL <= opts.TTL {
		opts.StaleTTL = 5 * opts.TTL
	}
	if opts.Timeout <= 0 {
		opts.Timeout = 5 * time.Second
	}
	return &Prober{opts: opts, entries: make(map[string]entry), refreshing: make(map[string]bool)}
}

// State 返回卷状态（缓存键与告警卷名同为 name）。
func (p *Prober) State(name string, probe Probe) string {
	return p.StateFor(name, name, probe)
}

// StateFor 按独立缓存键 key 缓存状态，告警回调使用展示名 label（同名用户卷按
// owner+卷名为 key，避免跨 owner 共享健康缓存）。
func (p *Prober) StateFor(key, label string, probe Probe) string {
	if p == nil || probe == nil {
		return Unknown
	}
	p.mu.Lock()
	e, hit := p.entries[key]
	p.mu.Unlock()
	if hit {
		age := time.Since(e.at)
		if age < p.opts.TTL {
			return e.state
		}
		if age < p.opts.StaleTTL {
			p.refresh(key, label, probe)
			return e.state
		}
	}
	return p.probe(key, label, probe)
}

func (p *Prober) refresh(key, label string, probe Probe) {
	p.mu.Lock()
	if p.refreshing[key] {
		p.mu.Unlock()
		return
	}
	p.refreshing[key] = true
	p.mu.Unlock()
	go func() {
		defer func() {
			p.mu.Lock()
			delete(p.refreshing, key)
			p.mu.Unlock()
		}()
		_ = p.probe(key, label, probe)
	}()
}

func (p *Prober) probe(key, label string, probe Probe) string {
	ctx, cancel := context.WithTimeout(context.Background(), p.opts.Timeout)
	defer cancel()
	state := Healthy
	if err := probe.Ping(ctx); err != nil {
		if errors.Is(err, ErrUnsupported) {
			// 「探针未实现」是**稳定态**，同样写入短时缓存：否则每次 State 都重探（缓存永不命中，
			// SWR/单飞契约失效——如封装无探测能力内层的 enclosure 卷每次列表 API 都重复探测）。
			// 不触发告警（无可探测的健康信号，既非 degraded 也非 recovered）。
			state = Unknown
		} else {
			state = Degraded
			if p.opts.OnDegraded != nil {
				p.opts.OnDegraded(ctx, label, err.Error())
			}
		}
	} else if p.opts.OnRecovered != nil {
		p.opts.OnRecovered(ctx, label)
	}
	p.mu.Lock()
	p.entries[key] = entry{state: state, at: time.Now()}
	p.mu.Unlock()
	return state
}
