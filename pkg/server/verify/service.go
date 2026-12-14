// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// Package verify 是**全仓 checksum 巡检**（server 作用域）：重算 SHA-256 比对 per-tenant
// 台账、坏文件隔离、周期调度与告警联动。依赖经 Deps 注入，不反向依赖 pkg/server（R6）。
package verify

import (
	"context"
	"log/slog"
	"sync/atomic"

	"github.com/cocomhub/sproxy/pkg/checksum"
	"github.com/cocomhub/sproxy/pkg/storage"
	"github.com/cocomhub/sproxy/pkg/volume"
)

// Deps 是巡检的装配依赖。
type Deps struct {
	// Logger 是业务日志器（nil → slog.Default）。
	Logger *slog.Logger
	// TenantFor 解析 owner 的默认卷租户。
	TenantFor func(owner string) *storage.Tenant
	// ListTenantIDs 返回全部租户 ID（空 = 磁盘扫描兜底）。
	ListTenantIDs func() []string
	// Locate 定位 rel 实际所在卷（唯一实现在 pkg/volume.Resolver）：返回卷名 + 该卷上
	// owner 的租户。卷名用于按卷过滤巡检，Tenant 用于读校验和。
	//
	// 收敛史（Phase 4 / P2-3）：此前是 `LocateOwnerFile func(...) (*storage.Tenant, string, bool)`
	// —— 装配根为它专门写了一个窄签名适配器（`locateOwnerFileForDeps`），而该适配器又被
	// versioning 逐字复用。改收 `volume.Resolution` 后，装配根直接传 `volumeResolver().Locate`，
	// 适配器消失（判据 43/44）。
	Locate func(owner, rel string) (volume.Resolution, bool)
	// ChecksumStoreFor 返回 owner 的 checksum 台账。
	ChecksumStoreFor func(owner string) checksum.ChecksumStoreIface
	// Audit 记录巡检动作。
	Audit func(ctx context.Context, action, objectType, object, result, detail string)
	// Alert 是告警联动出口（source=checksum_mismatch）；nil = 不联动。
	// 装配层注入 alertEngine.OnChecksumMismatch 的窄包装（域不依赖 alerts 包）。
	Alert func(ctx context.Context, owner string, count int, detail string)
	// Busy 是单飞标记（并发巡检时跳过）。
	Busy *atomic.Bool
	// Hook 是测试注入钩子（生产恒 nil）。
	Hook func()
}

// Service 是 checksum 巡检器。
type Service struct{ d Deps }

// New 构造巡检器。
func New(d Deps) *Service { return &Service{d: d} }

// hook / tenantFor / checksumStoreFor 是 **nil 安全访问器**（Deps 字段为函数类型，
// 未注入时字段本身为 nil，直接调用会 panic）。
func (s *Service) hook() {
	if s.d.Hook == nil {
		return
	}
	s.d.Hook()
}

func (s *Service) tenantFor(owner string) *storage.Tenant {
	if s.d.TenantFor == nil {
		return nil
	}
	return s.d.TenantFor(owner)
}

func (s *Service) checksumStoreFor(owner string) checksum.ChecksumStoreIface {
	if s.d.ChecksumStoreFor == nil {
		return nil
	}
	return s.d.ChecksumStoreFor(owner)
}
