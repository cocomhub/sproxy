// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package metaaudit

// 具体审计作业类型（同一 asyncjob 实现的类型实例）。
// 从装配根 `audit_job.go` 迁入（P3 下放）—— 类型是**本域自有**概念，无需根包提供。

import (
	"github.com/cocomhub/sproxy/pkg/server/asyncjob"
	syncpkg "github.com/cocomhub/sproxy/pkg/sync"
)

type (
	orphanAuditJob = asyncjob.Job[syncpkg.OrphanReport]
	metaAuditJob   = asyncjob.Job[syncpkg.MetaAuditReport]
)
