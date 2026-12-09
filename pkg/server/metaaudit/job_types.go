// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package metaaudit

// 具体审计作业类型（同一 asyncjob 实现的类型实例）。
// 从装配根 `audit_job.go` 迁入（P3 下放）—— 类型是**本域自有**概念，无需根包提供。

import (
	"github.com/cocomhub/sproxy/pkg/server/asyncjob"
	syncpkg "github.com/cocomhub/sproxy/pkg/sync"
	"github.com/cocomhub/sproxy/pkg/volume/registry"
)

type (
	orphanAuditJob = asyncjob.Job[syncpkg.OrphanReport]
	metaAuditJob   = asyncjob.Job[syncpkg.MetaAuditReport]
	// gcJob 的 T=int：完成的「结果」就是删除的条目数（GC 是重操作，必须异步）。
	gcJob = asyncjob.Job[int]
	// 回收（索引外 meta / 孤儿块）同样是重操作：全卷扫描在真机实测 90s~数分钟，
	// 同步响应会撞客户端 300s 超时（与 GC 同一教训）⇒ 一律异步 + 轮询。
	strayReclaimJob  = asyncjob.Job[registry.StrayReclaimReport]
	orphanReclaimJob = asyncjob.Job[registry.OrphanReclaimReport]
)
