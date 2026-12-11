// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package server

import (
	"context"

	"github.com/cocomhub/sproxy/pkg/server/verify"
)

// verifyService 构造 checksum 巡检器（依赖倒置，R6）。
func (h *Handlers) verifyService() *verify.Service {
	return verify.New(verify.Deps{
		Logger:           h.logger,
		TenantFor:        h.tenantFor,
		ListTenantIDs:    h.listTenantIDs,
		Locate:           h.volumeResolver().Locate,
		ChecksumStoreFor: h.checksumStoreFor,
		Audit: func(ctx context.Context, action, objectType, object, result, detail string) {
			h.RecordAudit(ctx, AuditEvent{Action: action, ObjectType: objectType, Object: object, Result: result, Detail: detail})
		},
		Busy: &h.verifyBusy,
		Hook: h.verifyHook,
	})
}
