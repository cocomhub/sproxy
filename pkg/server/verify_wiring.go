// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package server

import (
	"context"

	"github.com/cocomhub/sproxy/pkg/server/verify"
	"github.com/cocomhub/sproxy/pkg/storage"
)

// verifyService 构造 checksum 巡检器（依赖倒置，R6）。
func (h *Handlers) verifyService() *verify.Service {
	return verify.New(verify.Deps{
		Logger:           h.logger,
		TenantFor:        h.tenantFor,
		ListTenantIDs:    h.listTenantIDs,
		LocateOwnerFile:  h.locateOwnerFileForDeps,
		ChecksumStoreFor: h.checksumStoreFor,
		Audit: func(ctx context.Context, action, objectType, object, result, detail string) {
			h.RecordAudit(ctx, AuditEvent{Action: action, ObjectType: objectType, Object: object, Result: result, Detail: detail})
		},
		Busy: &h.verifyBusy,
		Hook: h.verifyHook,
	})
}

// locateOwnerFileForDeps 把 locateOwnerFile 适配为「(租户, 卷名, 命中)」窄签名。
//
// **单一适配器**（Phase 4 / P2-2）：此前 `ForVerify` 与 `ForVersioning` 是两个函数，后者
// **逐字委托**前者（判据 43 的典型卡点信号）—— 现合并为一个，两个域共用。
func (h *Handlers) locateOwnerFileForDeps(owner, rel string) (*storage.Tenant, string, bool) {
	loc, ok := h.locateOwnerFile(owner, rel)
	if !ok {
		return nil, "", false
	}
	return loc.Tenant, loc.VolumeName, true
}
