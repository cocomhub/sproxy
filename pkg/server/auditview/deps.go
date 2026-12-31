// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// Package auditview 承载审计读面的 **HTTP 面**（`/api/audit`、`/api/audit/export`、
// `/api/audit/cold/seg`）与读路径实现（热段 journal + 冷段归档归并）。
//
// 为什么独立成包：审计能力的唯一提供方是 `pkg/audit`（服务/段族/冷读），而服务端的
// 读面（权限裁决 / 参数解析 / 热冷归并 / 响应契约）一直留在装配根 `audit_handler.go`。
// 按 Phase 6 判据 52（域 HTTP 面可静态判定），把读面归位到本包；装配层只注入窄能力。
//
// 读面契约（迁移逐字保留，判据 32）：
//   - 只读；`/api/audit` 默认按时间倒序 + `limit`（默认 100，>500 clamp），多读 1 条判定
//     `truncated`；
//   - **历史不完整必须可见**：热段/冷段读取失败被跳过 ⇒ `partial` + `partial_reasons`
//     （导出端点用 `X-Audit-Partial: 1` 头）；
//   - 冷段区间读走 `audit.OpenRange`（→ `sync.RangeReader`），远端卷也只传所需区间。
package auditview

import (
	"log/slog"
	"net/http"

	"github.com/cocomhub/sproxy/pkg/audit"
	syncpkg "github.com/cocomhub/sproxy/pkg/sync"
)

// Deps 是本域的能力注入（惰性访问器 + 窄回调，判据 51）。
type Deps struct {
	// Journal 返回热段段族（nil = 未装配 ⇒ 回落内存索引）。
	Journal func() *audit.FileJournal
	// Service 返回审计服务（内存索引 / 冷段元数据缓存来源）。
	Service func() *audit.Service
	// ColdFS 返回冷段归档存储（nil = 未启用归档）。
	ColdFS func() syncpkg.FS
	// ReadAllowed 是审计读面的权限裁决（装配层：主体 admin 或 AK 查环）。
	ReadAllowed func(*http.Request) bool
	// Warn 记录读面告警（读失败不中断，但必须留痕）。
	Warn func(msg string, err error)
	// Logger 是业务日志器（nil → slog.Default）。
	Logger *slog.Logger
}

// Service 是审计读面的载体。
type Service struct{ d Deps }

// New 构造审计读面。
func New(d Deps) *Service { return &Service{d: d} }

func (s *Service) journal() *audit.FileJournal {
	if s == nil || s.d.Journal == nil {
		return nil
	}
	return s.d.Journal()
}

func (s *Service) auditService() *audit.Service {
	if s == nil || s.d.Service == nil {
		return nil
	}
	return s.d.Service()
}

func (s *Service) coldFS() syncpkg.FS {
	if s == nil || s.d.ColdFS == nil {
		return nil
	}
	return s.d.ColdFS()
}

func (s *Service) readAllowed(r *http.Request) bool {
	if s == nil || s.d.ReadAllowed == nil {
		return false
	}
	return s.d.ReadAllowed(r)
}

// warn 记录读面告警（Deps.Warn 未注入 ⇒ 退化为 Logger）。
func (s *Service) warn(msg string, err error) {
	if s != nil && s.d.Warn != nil {
		s.d.Warn(msg, err)
		return
	}
	lg := slog.Default()
	if s != nil && s.d.Logger != nil {
		lg = s.d.Logger
	}
	if err != nil {
		lg.Warn(msg, "error", err.Error())
		return
	}
	lg.Warn(msg)
}
