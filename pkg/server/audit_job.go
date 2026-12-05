// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package server

// audit_job.go：后台任务状态的**装配根别名**（实现已上移到 `pkg/server/asyncjob`，
// 见 docs/designs/2026-12-05-server-assembly-slimming.md；装配根只保留别名与超时常量）。

import (
	"github.com/cocomhub/sproxy/pkg/server/asyncjob"
	syncpkg "github.com/cocomhub/sproxy/pkg/sync"
)

// 具体审计类型（同一实现的类型实例，避免重复代码）。
type (
	orphanAuditJob = asyncjob.Job[syncpkg.OrphanReport]
	metaAuditJob   = asyncjob.Job[syncpkg.MetaAuditReport]
)
