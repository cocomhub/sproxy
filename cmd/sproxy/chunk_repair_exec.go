// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package main

// chunk_repair_exec.go：把「缺失分块自动修复」执行器接到事项引擎（2026-12-06）。
//
// 决策与执行逻辑在 `pkg/server/chunkrepair`（与 HTTP 面 `repair-chunks` 共用同一套源优先级）；
// 这里只做装配：把卷集合与配置以窄依赖注入，供 `issues.ExecutorDeps.RepairChunkMissing` 使用。

import (
	"context"

	"github.com/cocomhub/sproxy/pkg/server"
	"github.com/cocomhub/sproxy/pkg/server/chunkrepair"
	"github.com/cocomhub/sproxy/pkg/volume/registry"
)

// chunkRepairExecutor 构造事项执行器（parity → meta 来源逐级回退，失败按类别转人工）。
func chunkRepairExecutor(h *server.Handlers, cfg func() *server.Config) func(ctx context.Context, volume, rel string) error {
	deps := chunkrepair.Deps{
		VolSet: func() *registry.Set { return h.Volumes() },
		Cfg:    cfg,
	}
	return func(ctx context.Context, volume, rel string) error {
		return chunkrepair.Execute(ctx, deps, volume, rel)
	}
}
