// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// handlers_endpoints.go 是**基础端点与自愈循环**：Handler（返回装配好的 http.Handler）、
// readinessCheck（就绪检查实现；公开探针端点 `/livez`/`/readyz`/`/healthz`/`/version`/
// `/` 已随 Phase 6 归域 `pkg/server/health`），以及上传残留文件的周期清理
// （cleanupUploadingFilesPass 等 Pass 函数）。
//
// 拆分说明见 handlers.go 顶部。

package server

import (
	"net/http"
	"strings"

	"github.com/cocomhub/sproxy/pkg/files"
)

// Handler 返回包装了 metricsMiddleware 的 HTTP handler，用于 http.Server.Handler。
func (h *Handlers) Handler() http.Handler {
	return h.handler
}

// readinessCheck 执行就绪检查：探活 per-tenant UploadStore，任一已创建的 store 停止
// 即判定不健康。返回 (healthy bool, detail string)。
func (h *Handlers) readinessCheck() (bool, string) {
	h.uploadMu.Lock()
	stores := make([]*files.UploadStore, 0, len(h.uploadStores))
	for _, us := range h.uploadStores {
		if us != nil {
			stores = append(stores, us)
		}
	}
	h.uploadMu.Unlock()
	for _, us := range stores {
		if err := us.Health(); err != nil {
			return false, "UploadStore: " + err.Error()
		}
	}
	return true, "OK"
}

// 周期清理的 Pass 函数（cleanupUploadingFilesPass / trashGCLoop / versionGCLoop
// 已收敛到统一调度器 pkg/server/scheduler.go，RegisterRoutes 装配；本文件保留
// 三个 Pass 的**单次执行体**供测试直调与调度器复用）。
// cleanupUploadingFilesPass 执行一轮 uploadingFiles 过期清理。
// 锁标记条目（upload/move/txn，见 isUploadingLockMarker）都无对应 session，直接跳过
// （若把 "move" 当 upload_id 查 GetSession("move")==nil 会误删锁条目：超 10 分钟的长
// move/delete/restore/complete 持锁被清理 → 同 rel 并发操作越过锁，T6c 修复轮建议 1）。
func (h *Handlers) cleanupUploadingFilesPass() {
	h.uploadingFiles.Range(func(key, value any) bool {
		filename, ok := key.(string)
		if !ok {
			return true
		}
		uploadID, ok := value.(string)
		if !ok {
			return true
		}
		if isUploadingLockMarker(uploadID) {
			// 锁标记：优先按 TTL 回收超龄条目（持锁者异常退出 → 该 rel 永久 409，评审 P2）；
			// 未超龄照旧跳过（长事务持锁期间不得误删，否则锁形同虚设）。
			h.reclaimStaleLock(filename)
			return true
		}
		// 分块上传条目 value 为 upload_id（裸 id）。uploadingFiles key 为
		// <tnt.ID>\x00<rel>（chunked init 与 upload handler 同格式），从 key 解析
		// 租户名取 per-tenant store 判断会话是否已不存在（则清理过期条目）。
		owner := ""
		if before, _, ok0 := strings.Cut(filename, "\x00"); ok0 {
			owner = before
		}
		if us := h.uploadStoreFor(owner); us != nil && us.GetSession(uploadID) == nil {
			h.uploadingFiles.Delete(filename)
		}
		return true
	})
}
