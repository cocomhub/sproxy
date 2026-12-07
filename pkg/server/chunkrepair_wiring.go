// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package server

import (
	"context"
	"fmt"
	"net/http"

	"github.com/cocomhub/sproxy/pkg/server/chunkrepair"
	"github.com/cocomhub/sproxy/pkg/server/issues"
)

// chunkRepairRoute 把「以 chunkrepair.Service 为接收者」的 handler 适配成路由表
// 要求的 `func(*Handlers, http.ResponseWriter, *http.Request)`（与 cacheSvcRoute 同形）。
func chunkRepairRoute(fn func(*chunkrepair.Service, http.ResponseWriter, *http.Request)) func(*Handlers, http.ResponseWriter, *http.Request) {
	return func(h *Handlers, w http.ResponseWriter, r *http.Request) {
		fn(h.chunkRepair, w, r)
	}
}

// chunkMissingAutoRepairEnabled 是卷级自动修复能力判定（事项执行器用）。
func (h *Handlers) chunkMissingAutoRepairEnabled(volumeName string) bool {
	if h == nil || h.chunkRepair == nil {
		return false
	}
	return h.chunkRepair.ChunkMissingAutoRepairEnabled(volumeName)
}

// RepairChunkMissing 执行一次缺失分块修复（事项执行器入口）。
func (h *Handlers) RepairChunkMissing(ctx context.Context, volumeName, rel string) error {
	if h == nil || h.chunkRepair == nil {
		return fmt.Errorf("%w: 执行器未装配", issues.ErrNotApplicable)
	}
	return h.chunkRepair.RepairChunkMissing(ctx, volumeName, rel)
}
