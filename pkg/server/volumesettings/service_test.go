// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package volumesettings

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
)

// TestService_NilSafe 锁定 nil/零值 Service 的全部直调入口不 panic。
//
// 判据 16：装配层以 `h.volumeSettings.X(...)` 直调，部分测试/降级路径未装配 ⇒
// 不判 nil 就是 panic（`EOF` 是典型症状）。
func TestService_NilSafe(t *testing.T) {
	t.Parallel()
	var nils *Service
	nils.SetDeps(nil, nil, nil, nil, nil, nil, nil, nil, nil)

	if nils.set() != nil || nils.StateStoreFn() != nil || nils.storeOrLocal() != nil {
		t.Fatal("nil Service 的能力访问器应返回 nil")
	}
	if got := nils.StateDir(); got != "" {
		t.Fatalf("nil Service 的 StateDir 应为空串，得到 %q", got)
	}
	nils.audit(context.Background(), "v", "s", "success", "")
	nils.Forget(context.Background(), "v")
	if err := nils.Refresh(context.Background(), "v"); err != nil {
		t.Fatalf("nil Service 的 Refresh 应返回 nil，得到 %v", err)
	}
	if o, err := nils.RefreshOutcome(context.Background(), "v", nil); err != nil || o != ReloadNotSupported {
		t.Fatalf("nil Service 的 RefreshOutcome = %v/%v, want ReloadNotSupported/nil", o, err)
	}
	nils.EnsureStoreInjected("v", nil)

	// handler 面：nil ⇒ 503（不是 panic、也不是 500）。
	for _, fn := range []http.HandlerFunc{nils.HandleDetail, nils.HandleGet, nils.HandlePut} {
		rec := httptest.NewRecorder()
		fn(rec, httptest.NewRequest(http.MethodGet, "/api/volumes/x/detail", nil))
		if rec.Code != http.StatusServiceUnavailable {
			t.Fatalf("nil Service handler = %d, want 503", rec.Code)
		}
	}
}

// TestService_ZeroValueStateDirUsesCwd 锁定零值 Service 的 stateDir 回落 "."（不 panic）。
func TestService_ZeroValueStateDirUsesCwd(t *testing.T) {
	t.Parallel()
	z := &Service{}
	if got := z.StateDir(); got == "" {
		t.Fatal("零值 Service 的 StateDir 不应为空（回落 . 目录）")
	}
}

// TestReloadOutcome_String 锁定三态文案（可观测性：日志/UI 直接展示）。
func TestReloadOutcome_String(t *testing.T) {
	t.Parallel()
	if Reloaded.String() == "" || ReloadNotSupported.String() == "" || ReloadFailed.String() == "" {
		t.Fatal("三态都必须有可读文案")
	}
	if Reloaded.String() == ReloadFailed.String() {
		t.Fatal("成功与失败文案不得相同")
	}
}
