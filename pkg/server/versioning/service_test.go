// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package versioning

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
)

// TestService_NilSafe 锁定 nil Service 的全部直调入口不 panic。
//
// 判据 16：装配层以 `h.versionSvc.X(...)` 直调，部分测试/降级路径未装配 ⇒
// 不判 nil 就是 panic（E2E 曾以 `EOF` 暴露 —— 判据 24）。
func TestService_NilSafe(t *testing.T) {
	t.Parallel()
	var nils *Service
	nils.SetDeps(nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil)

	if nils.tenant("a") != nil {
		t.Fatal("nil Service 的 tenant 应为 nil")
	}
	if _, ok := nils.locateSource(context.Background(), "a", "r", ""); ok {
		t.Fatal("nil Service 的 locateSource 应 ok=false")
	}
	if _, ok := nils.checksums(context.Background(), "a", ""); ok {
		t.Fatal("nil Service 的 checksums 应 ok=false")
	}
	if nils.poolForTenant(nil) != nil {
		t.Fatal("nil Service 的 poolForTenant 应为 nil")
	}
	if !nils.allowsDefaultVolume("a") {
		t.Fatal("未装配时应默认放行（fail-open，与原实现一致）")
	}
	nils.audit(context.Background(), Record{})
	nils.emitVersionEvent(context.Background(), "k", "o", "r", 0)
	nils.GCOnce()
	if err := nils.FilesMetaWriteAfterRestore(nil, "o", "r"); err != nil {
		t.Fatalf("nil Service 的 meta 重算应返回 nil，得到 %v", err)
	}

	// handler 面：nil ⇒ 503（**不是** 501「未启用」—— 两者语义不同）。
	for _, fn := range []http.HandlerFunc{nils.HandleList, nils.HandleRestore, nils.HandleDelete} {
		rec := httptest.NewRecorder()
		fn(rec, httptest.NewRequest(http.MethodGet, "/api/versions?filename=a.txt", nil))
		if rec.Code != http.StatusServiceUnavailable {
			t.Fatalf("nil Service handler = %d, want 503", rec.Code)
		}
	}
}

// TestPageVersions_Bounds 锁定分页语义（随实现迁入，判据 27）。
func TestPageVersions_Bounds(t *testing.T) {
	t.Parallel()
	all := make([]VersionInfo, 5)
	// limit=2 offset=1 ⇒ 取 [1,3)，后面还有 2 条 ⇒ truncated=true（读实现后修正的断言）。
	page, total, truncated, offset := pageVersions(all, "2", "1")
	if len(page) != 2 || total != 5 || !truncated || offset != 1 {
		t.Fatalf("page=%d total=%d truncated=%v offset=%d", len(page), total, truncated, offset)
	}
	// 越界 offset：不 panic、返回空页，且 offset **原样回显**（调用方据此判断越界）。
	if page, _, truncated, off := pageVersions(all, "10", "99"); len(page) != 0 || truncated || off != 99 {
		t.Fatalf("越界 offset 应回空页并回显 99，得到 page=%d truncated=%v off=%d", len(page), truncated, off)
	}
}
