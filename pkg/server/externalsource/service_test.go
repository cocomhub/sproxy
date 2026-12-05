// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package externalsource

import "testing"

// TestDeps_NilSafe 全部 Deps 为 nil 时访问器不得 panic（未装配路径）。
//
// 为什么必须有这条：`Deps` 全是**函数类型**，未注入时字段本身为 nil，直接调用 panic
// （本会话第 4 次遇到：metaaudit / hubview / backends / 本包）。
func TestDeps_NilSafe(t *testing.T) {
	t.Parallel()
	s := New(Deps{})
	if s.volSet() != nil {
		t.Fatal("nil VolSet 应返回 nil")
	}
	if s.verifySkipped() {
		t.Fatal("nil VerifySkipped 应返回 false（默认校验开启）")
	}
	if opts := s.trustedWrap(); opts.ChunkSize != 0 {
		t.Fatalf("nil TrustedWrap 应返回零值，got %+v", opts)
	}
	if s.logger() == nil {
		t.Fatal("nil Logger 应回落 slog.Default")
	}
}

// TestService_HasNoSharedState 每个 Service 实例的状态互相隔离（领域数据领域自持）。
func TestService_HasNoSharedState(t *testing.T) {
	t.Parallel()
	a, b := New(Deps{}), New(Deps{})
	a.directLinkWarned.Store("vol1", struct{}{})
	if _, ok := b.directLinkWarned.Load("vol1"); ok {
		t.Fatal("两个 Service 的 directLinkWarned 共享 ⇒ 告警去重跨实例污染")
	}
}
