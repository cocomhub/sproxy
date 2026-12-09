// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package metaaudit

// maintenance_lock.go：**卷级维护作业互斥**（gc / reclaim-stray / reclaim-orphans）。
//
// 为什么需要（2026-12-09）：三个端点都是「全卷扫描 + 可能删除」的重作业，彼此独立地跑会：
//   - 双重扫描同一卷（远端 1091 容器 ≈ 90s~3 分钟/次），白烧网盘配额与限流；
//   - **交叉判定**：一个在删无引用块、另一个正在算「哪些块无引用」⇒ 后者可能把前者**已删**的
//     块当成「缺失」或反之，产生误导性报告（危险的是同卷 GC 的墓碑重确认与 reclaim 的引用收集并发）。
//
// 语义：同卷**同一时刻只允许一个维护作业**；已有其它类型在跑 ⇒ 调用方返回 409 并说明是谁在跑
// （同类型重复触发仍由 `asyncjob` 的 running 判定返回 202，幂等）。

import (
	"context"
	"fmt"
	"sync"
)

// maintenanceLock 记录每卷当前运行的维护作业类型（卷名 → "gc"/"reclaim-stray"/"reclaim-orphans"）。
type maintenanceLock struct {
	mu sync.Mutex
	by map[string]string
}

// begin 尝试为该卷登记一次维护作业；已有**其它类型**在跑 ⇒ 返回错误（含占用者）。
func (m *maintenanceLock) begin(volume, kind string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.by == nil {
		m.by = map[string]string{}
	}
	if cur, ok := m.by[volume]; ok && cur != kind {
		return fmt.Errorf("该卷正在执行 %s，请等它完成后再执行 %s", cur, kind)
	}
	m.by[volume] = kind
	return nil
}

// end 释放该卷的维护占位（**必须**在后台作业的 defer 里调用）。
func (m *maintenanceLock) end(volume string) {
	m.mu.Lock()
	delete(m.by, volume)
	m.mu.Unlock()
}

// wrap 包一层「执行结束即释放占位」（泛型：与 asyncjob.Job[T] 的 run 签名一致）。
func wrapMaintenance[T any](m *maintenanceLock, volume string, run func(context.Context) (T, error)) func(context.Context) (T, error) {
	return func(ctx context.Context) (T, error) {
		defer m.end(volume)
		return run(ctx)
	}
}
