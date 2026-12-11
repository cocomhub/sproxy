// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package audit

// Input 是**业务侧产生的审计事件输入**（尚未附加身份/请求维度）。
//
// 归属决策（2026-12-09，契约归属优先级 = 能力包优先）：这个 6 字段形状此前在 7 个服务端
// 领域包里各定义一份（`notify.Record` / `backupview.Record` / `credentials.AuditRecord` /
// `uiprefs.Event` / `chunkrepair.Event` / `volumecache.Event` / `secretsview.Event`），
// 字段完全相同 —— 加一个维度要改 7 处，漏一处就在该域的审计里**静默丢失**该维度。
//
// 装配层（`pkg/server/audit.go`）把它映射为 `AuditEvent`（补齐 Actor/Mesh/Owner/
// RequestID/SourceIP 等身份维度）后写入审计。
type Input struct {
	Action     string
	Volume     string
	ObjectType string
	Object     string
	Result     string
	Detail     string
}
