// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package verify

import "testing"

// TestDeps_NilSafe 全部 Deps 为 nil 时访问器不得 panic。
//
// 为什么必须有（2026-12-05 补覆盖时发现）：本包搬迁时写了访问器但**调用点未用**。
func TestDeps_NilSafe(t *testing.T) {
	t.Parallel()
	s := New(Deps{})
	s.hook() // 不得 panic
	if s.tenantFor("alice") != nil {
		t.Fatal("nil TenantFor 应返回 nil")
	}
	if s.checksumStoreFor("alice") != nil {
		t.Fatal("nil ChecksumStoreFor 应返回 nil")
	}
}
