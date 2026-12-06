// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package metaaudit

import (
	"testing"
)

// TestDeps_NilSafe 全部 Deps 为 nil 时**所有访问器**不得 panic。
//
// 为什么必须有（2026-12-05 补覆盖时发现）：本包搬迁时写了访问器但**调用点未用**
// （直接 `s.d.VolSet()` 等），`Deps` 字段为函数类型 ⇒ 未注入时调用 nil panic。
// 本用例逐个触碰访问器，保证「访问器存在且 nil 安全」。
func TestDeps_NilSafe(t *testing.T) {
	t.Parallel()
	s := New(Deps{})
	if s.volSet() != nil || s.issueCenter() != nil || s.scheduler() != nil {
		t.Fatal("nil Deps 的访问器应返回 nil")
	}
	if s.logger() == nil {
		t.Fatal("logger 应回落到 slog.Default")
	}
	// handler 未装配路径：不得 panic，且必须写响应。
	if err := s.RegisterMetaAuditTask(0); err != nil {
		t.Fatalf("间隔 0 应返回 nil，got %v", err)
	}
}
