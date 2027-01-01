// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// Package dedupview 承载重复文件发现的**只读报告 HTTP 面**（`GET /api/dedup/report`）。
//
// 为什么独立成包：重复文件的领域实现早就在 `pkg/files`（`ReportFromLedger` 台账快照 /
// `ScanVolume` / `ScanFS` 全量扫描），但 HTTP 入口一直留在装配根（`dup_report_api.go`）。
// 按 Phase 6 判据 52（域 HTTP 面可静态判定：域有 `Routes()` + 根无该域 handler 文件），
// 把这层只读视图归位到本包 —— 它只依赖「去重台账 / 卷解析 / 指标 / 日志」四个窄能力。
//
// 只读语义（迁移逐字保留，判据 32）：不改文件、不动台账；跨租户扫描仅 admin。
package dedupview

import (
	"log/slog"

	"github.com/cocomhub/sproxy/pkg/files"
	"github.com/cocomhub/sproxy/pkg/storage"
	syncpkg "github.com/cocomhub/sproxy/pkg/sync"
	"github.com/cocomhub/sproxy/pkg/volume"
)

// Metrics 是本域用到的**指标窄面**（2 个方法，避免整包依赖）。
type Metrics interface {
	// RecordDedupScan 记一次扫描结果（ok / truncated / error）。
	RecordDedupScan(result string)
	// SetDedupDuplicateBytes 设置最近一次扫描的可回收字节 gauge。
	SetDedupDuplicateBytes(n int64)
}

// Deps 是本域的能力注入（惰性访问器 + 窄接口，判据 51）。
type Deps struct {
	// Store 返回 owner 的去重台账（nil = 去重未启用 ⇒ 空报告）。
	Store func(owner string) *files.DedupStore
	// Metrics 记扫描指标（nil = 不记）。
	Metrics Metrics
	// Logger 是业务日志器（nil → slog.Default）。
	Logger *slog.Logger
	// TenantFor 解析 owner 的默认卷租户（nil = 租户根不可用）。
	TenantFor func(owner string) *storage.Tenant
	// ExternalFS 返回外部卷的 FS（ok=false ⇒ 走本地路径/404）。
	ExternalFS func(volName string) (syncpkg.FS, bool)
	// ExternalFSFor 按 (owner, name) 返回外部卷 FS（同名用户卷按 owner 区分）。
	ExternalFSFor func(owner, name string) (syncpkg.FS, bool)
	// VolumeByName 按名字查卷（owner ACL 由 ResolveUserLocation 判定）。
	VolumeByName func(owner, name string) (volume.Volume, bool)
}

// Service 是重复文件报告 HTTP 面的载体。
type Service struct{ d Deps }

// New 构造本域服务。
func New(d Deps) *Service { return &Service{d: d} }

func (s *Service) logger() *slog.Logger {
	if s == nil || s.d.Logger == nil {
		return slog.Default()
	}
	return s.d.Logger
}

func (s *Service) metrics() Metrics {
	if s == nil {
		return nil
	}
	return s.d.Metrics
}

func (s *Service) store(owner string) *files.DedupStore {
	if s == nil || s.d.Store == nil {
		return nil
	}
	return s.d.Store(owner)
}

func (s *Service) tenantFor(owner string) *storage.Tenant {
	if s == nil || s.d.TenantFor == nil {
		return nil
	}
	return s.d.TenantFor(owner)
}

func (s *Service) externalFS(volName string) (syncpkg.FS, bool) {
	if s == nil || s.d.ExternalFS == nil {
		return nil, false
	}
	return s.d.ExternalFS(volName)
}

// externalFSFor 按 (owner, name) 取外部 FS；未注入 owner 维度时回落旧卷名接口。
func (s *Service) externalFSFor(owner, name string) (syncpkg.FS, bool) {
	if s == nil {
		return nil, false
	}
	if s.d.ExternalFSFor != nil {
		return s.d.ExternalFSFor(owner, name)
	}
	return s.externalFS(name)
}

func (s *Service) volumeByName(owner, name string) (volume.Volume, bool) {
	if s == nil || s.d.VolumeByName == nil {
		return volume.Volume{}, false
	}
	return s.d.VolumeByName(owner, name)
}
