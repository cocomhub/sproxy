// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package server

import (
	"context"
	"log/slog"
	"time"

	"github.com/cocomhub/sproxy/pkg/server/scheduler"
	"github.com/cocomhub/sproxy/pkg/server/volumecache"
)

// registerCacheRecoverTask 注册缓存 `awaiting_upload` 的周期补传任务。
//
// 与启动恢复（`CacheRecoverLegacies` → `recovery.Legacy`）共用同一构造，
// 不存在第二套；`Run` 每轮重新快照池集合 ⇒ 运行期新建的池也会被补传。
func registerCacheRecoverTask(h *Handlers, cachePools *volumecache.Service, log *slog.Logger) {
	if h == nil || cachePools == nil || log == nil {
		return
	}
	if h.scheduler == nil {
		h.scheduler = scheduler.NewScheduler(log.With("component", "scheduler"))
	}
	if err := h.scheduler.Register(scheduler.Task{
		Name:     "cache-recover",
		Interval: 10 * time.Minute,
		Run: func(ctx context.Context) {
			cachePools.RunCacheRecover(ctx)
		},
	}); err != nil {
		log.Warn("缓存补传任务注册失败", "error", err)
	}
}
